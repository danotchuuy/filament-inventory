package server

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PrinterZone is one climate zone of a filament unit.
type PrinterZone struct {
	Slots       []string `json:"slots"`
	HumidityPct *float64 `json:"humidity_pct"`
	TempC       *float64 `json:"temp_c"`
	Drying      bool     `json:"drying"`
}

// PrinterNow is what the printer is doing, read out of its latest report.
type PrinterNow struct {
	PrinterStatus
	State         string        `json:"state"` // RUNNING, PAUSE, FINISH, FAILED, IDLE, PREPARE...
	Job           string        `json:"job"`
	Percent       int           `json:"percent"`
	RemainingMin  int           `json:"remaining_min"`
	Layer         int           `json:"layer"`
	Layers        int           `json:"layers"`
	NozzleC       *float64      `json:"nozzle_c"`
	NozzleTargetC *float64      `json:"nozzle_target_c"`
	BedC          *float64      `json:"bed_c"`
	BedTargetC    *float64      `json:"bed_target_c"`
	ChamberC      *float64      `json:"chamber_c"`
	Speed         string        `json:"speed"`
	Nozzle        string        `json:"nozzle"`
	Wifi          string        `json:"wifi"`
	ActiveSlot    string        `json:"active_slot"`
	Errors        []string      `json:"errors"`
	Zones         []PrinterZone `json:"zones"`
	Storage       string        `json:"storage"`
	Camera        string        `json:"camera"` // what the printer says about a local video stream
}

func floatOf(v any) *float64 {
	switch x := v.(type) {
	case float64:
		return &x
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
			return &f
		}
	}
	return nil
}

func dig(m map[string]any, path ...string) any {
	var v any = m
	for _, k := range path {
		mm, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = mm[k]
	}
	return v
}

var speedNames = map[int64]string{1: "Silent", 2: "Standard", 3: "Sport", 4: "Ludicrous"}

// now reads the merged report. The caller holds p.mu.
func (p *printerLink) now() PrinterNow {
	p.countTrays()
	n := PrinterNow{PrinterStatus: p.status, Errors: []string{}, Zones: []PrinterZone{}}
	pr, _ := p.state["print"].(map[string]any)
	if pr == nil {
		return n
	}
	n.State, _ = pr["gcode_state"].(string)
	n.Job, _ = pr["subtask_name"].(string)
	n.Percent = int(numOf(pr["mc_percent"]))
	n.RemainingMin = int(numOf(pr["mc_remaining_time"]))
	n.Layer, n.Layers = int(numOf(pr["layer_num"])), int(numOf(pr["total_layer_num"]))
	n.NozzleC, n.NozzleTargetC = floatOf(pr["nozzle_temper"]), floatOf(pr["nozzle_target_temper"])
	n.BedC, n.BedTargetC = floatOf(pr["bed_temper"]), floatOf(pr["bed_target_temper"])
	if c := floatOf(pr["chamber_temper"]); c != nil {
		n.ChamberC = c
	} else if c := floatOf(dig(pr, "device", "ctc", "info", "temp")); c != nil {
		// Newer models pack the target into the high half.
		v := float64(int64(*c) & 0xffff)
		n.ChamberC = &v
	}
	n.Speed = speedNames[numOf(pr["spd_lvl"])]
	if d, _ := pr["nozzle_diameter"].(string); d != "" {
		n.Nozzle = d + " mm"
	}
	n.Wifi, _ = pr["wifi_signal"].(string)
	// The slot feeding the nozzle, by the same code a job's mapping uses.
	if ex, _ := dig(pr, "device", "extruder", "info").([]any); len(ex) > 0 {
		if e, _ := ex[0].(map[string]any); e != nil && e["snow"] != nil {
			if key := slotKey(int(numOf(e["snow"])), p.slots); key != "" {
				unit, tray, _ := strings.Cut(key, "/")
				n.ActiveSlot = slotName(unit, tray)
			}
		}
	}
	if hms, _ := pr["hms"].([]any); hms != nil {
		for _, h := range hms {
			if m, _ := h.(map[string]any); m != nil {
				a, c := uint32(numOf(m["attr"])), uint32(numOf(m["code"]))
				n.Errors = append(n.Errors, fmt.Sprintf("HMS_%04X_%04X_%04X_%04X", a>>16, a&0xffff, c>>16, c&0xffff))
			}
		}
	}
	if e := numOf(pr["print_error"]); e != 0 {
		n.Errors = append(n.Errors, fmt.Sprintf("Print error %04X_%04X", uint32(e)>>16, uint32(e)&0xffff))
	}
	if units, _ := dig(pr, "ams", "ams").([]any); units != nil {
		for _, u := range units {
			um, _ := u.(map[string]any)
			if um == nil {
				continue
			}
			unit := idOf(um["id"])
			if zones, _ := um["zone_info"].([]any); len(zones) > 0 {
				for _, z := range zones {
					zm, _ := z.(map[string]any)
					if zm == nil {
						continue
					}
					zone := PrinterZone{Slots: []string{}, HumidityPct: floatOf(zm["humidity_raw"]), TempC: floatOf(zm["temp"]), Drying: numOf(zm["dry_time"]) > 0}
					if sl, _ := zm["zone_slots"].([]any); sl != nil {
						for _, t := range sl {
							zone.Slots = append(zone.Slots, slotName(unit, fmt.Sprint(numOf(t))))
						}
					}
					n.Zones = append(n.Zones, zone)
				}
				continue
			}
			if h := floatOf(um["humidity_raw"]); h != nil || floatOf(um["temp"]) != nil {
				n.Zones = append(n.Zones, PrinterZone{Slots: []string{strings.TrimSuffix(slotName(unit, "0"), " / Slot 1")},
					HumidityPct: h, TempC: floatOf(um["temp"]), Drying: numOf(um["dry_time"]) > 0})
			}
		}
	}
	if st, _ := dig(pr, "device", "storage").([]any); len(st) > 0 {
		if m, _ := st[0].(map[string]any); m != nil {
			total, used := numOf(m["total"]), numOf(m["used"])
			if total > 0 {
				n.Storage = fmt.Sprintf("%s drive, %.1f of %.1f GB used", idOf(m["name"]), float64(used)/1048576, float64(total)/1048576)
			}
		}
	}
	n.Camera, _ = dig(pr, "ipcam", "rtsp_url").(string)
	return n
}

func (s *Server) handlePrinterNow(w http.ResponseWriter, r *http.Request) {
	s.printer.mu.Lock()
	n := s.printer.now()
	s.printer.mu.Unlock()
	writeJSON(w, http.StatusOK, n)
}

// Some Bambu Lab printers hand out their chamber camera as a run of JPEG
// pictures on port 6000, inside TLS, after an 80-byte sign-in with the same
// user and access code as the status feed. Others offer only an RTSP
// stream, which a browser cannot show without converting it.

type cameraCache struct {
	mu    sync.Mutex
	at    time.Time
	frame []byte
}

func (s *Server) cameraFrame() ([]byte, error) {
	s.camera.mu.Lock()
	defer s.camera.mu.Unlock()
	if time.Since(s.camera.at) < time.Second && s.camera.frame != nil {
		return s.camera.frame, nil
	}
	st, err := s.store.Settings()
	if err != nil {
		return nil, err
	}
	if st.PrinterHost == "" || st.PrinterCode == "" {
		return nil, badRequest{errors.New("the printer link is not set up")}
	}
	host, _, _ := strings.Cut(st.PrinterHost, ":")
	d := &net.Dialer{Timeout: 5 * time.Second}
	// The printer signs its own certificate.
	conn, err := tls.DialWithDialer(d, "tcp", host+":6000", &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		return nil, fmt.Errorf("printer camera: %w", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	auth := make([]byte, 80)
	binary.LittleEndian.PutUint32(auth[0:], 0x40)
	binary.LittleEndian.PutUint32(auth[4:], 0x3000)
	copy(auth[16:48], "bblp")
	copy(auth[48:80], st.PrinterCode)
	if _, err := conn.Write(auth); err != nil {
		return nil, fmt.Errorf("printer camera: %w", err)
	}
	head := make([]byte, 16)
	if _, err := io.ReadFull(conn, head); err != nil {
		return nil, fmt.Errorf("printer camera: no picture after signing in (%w); this model may not offer its camera this way", err)
	}
	size := binary.LittleEndian.Uint32(head)
	if size < 4 || size > 8<<20 {
		return nil, fmt.Errorf("printer camera: unexpected reply % x", head)
	}
	frame := make([]byte, size)
	if _, err := io.ReadFull(conn, frame); err != nil {
		return nil, fmt.Errorf("printer camera: %w", err)
	}
	if !bytes.HasPrefix(frame, []byte{0xff, 0xd8}) {
		return nil, fmt.Errorf("printer camera: reply is not a picture (% x)", frame[:min(len(frame), 16)])
	}
	s.camera.frame, s.camera.at = frame, time.Now()
	return frame, nil
}

// handlePrinterCamera serves the camera's latest picture.
func (s *Server) handlePrinterCamera(w http.ResponseWriter, r *http.Request) {
	frame, err := s.cameraFrame()
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(frame)
}
