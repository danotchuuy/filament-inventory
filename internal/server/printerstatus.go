package server

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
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

// With "LAN Only Liveview" switched on, the printer serves its chamber
// camera as an RTSP stream inside TLS and names the address in its report.
// A browser cannot play that, so while someone is watching, one ffmpeg
// process turns the stream into JPEG pictures and the page fetches the
// latest. The process stops when nobody has asked for a while.

const (
	cameraIdle  = 30 * time.Second
	cameraStale = 10 * time.Second
)

type cameraFeed struct {
	mu      sync.Mutex
	cancel  context.CancelFunc // set while ffmpeg runs
	frame   []byte
	at      time.Time
	asked   time.Time
	problem string // why the last run ended
	ffmpeg  string // the program to run; "ffmpeg" when empty
}

// nextJPEG reads one picture from a run of them.
func nextJPEG(r *bufio.Reader) ([]byte, error) {
	// Skip to the start marker.
	for {
		b, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		if b != 0xff {
			continue
		}
		if n, err := r.Peek(1); err != nil {
			return nil, err
		} else if n[0] == 0xd8 {
			r.ReadByte()
			break
		}
	}
	frame := []byte{0xff, 0xd8}
	for {
		chunk, err := r.ReadSlice(0xd9)
		frame = append(frame, chunk...)
		if err != nil && err != bufio.ErrBufferFull {
			return nil, err
		}
		if len(frame) > 16<<20 {
			return nil, errors.New("picture too large")
		}
		// The end marker; inside the picture data an ff is never followed by d9.
		if err == nil && len(frame) >= 4 && frame[len(frame)-2] == 0xff {
			return frame, nil
		}
	}
}

// run converts the stream until it ends, is cancelled or goes unwatched.
func (c *cameraFeed) run(ctx context.Context, cancel context.CancelFunc, streamURL string) {
	prog := c.ffmpeg
	if prog == "" {
		prog = "ffmpeg"
	}
	cmd := exec.CommandContext(ctx, prog, "-hide_banner", "-loglevel", "error", "-rtsp_transport", "tcp", "-i", streamURL,
		"-an", "-vf", "fps=4,scale=1280:-2", "-q:v", "6", "-f", "mjpeg", "pipe:1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err == nil {
		go func() { // stop when nobody is watching
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					c.mu.Lock()
					idle := time.Since(c.asked) > cameraIdle
					c.mu.Unlock()
					if idle {
						cancel()
						return
					}
				}
			}
		}()
		r := bufio.NewReaderSize(out, 1<<20)
		for {
			frame, ferr := nextJPEG(r)
			if ferr != nil {
				break
			}
			c.mu.Lock()
			c.frame, c.at = frame, time.Now()
			c.mu.Unlock()
		}
		err = cmd.Wait()
	}
	cancel()
	c.mu.Lock()
	c.cancel = nil
	c.problem = ""
	if errors.Is(err, exec.ErrNotFound) {
		c.problem = "ffmpeg is not installed on the server"
	} else if msg := strings.TrimSpace(stderr.String()); msg != "" {
		if len(msg) > 300 {
			msg = msg[len(msg)-300:]
		}
		c.problem = msg
	} else if err != nil && ctx.Err() == nil {
		c.problem = err.Error()
	}
	c.mu.Unlock()
}

func (s *Server) cameraFrame() ([]byte, error) {
	st, err := s.store.Settings()
	if err != nil {
		return nil, err
	}
	s.printer.mu.Lock()
	stream, _ := dig(s.printer.state, "print", "ipcam", "rtsp_url").(string)
	s.printer.mu.Unlock()
	u, err := url.Parse(stream)
	if st.PrinterCode == "" || err != nil || !strings.HasPrefix(u.Scheme, "rtsp") {
		return nil, badRequest{errors.New("the printer offers no video stream: switch on LAN Only Liveview in its settings")}
	}
	u.User = url.UserPassword("bblp", st.PrinterCode)
	c := &s.camera
	c.mu.Lock()
	c.asked = time.Now()
	if c.cancel == nil {
		ctx, cancel := context.WithCancel(context.Background())
		c.cancel, c.problem = cancel, ""
		go c.run(ctx, cancel, u.String())
	}
	c.mu.Unlock()
	// The first picture takes a moment after the stream opens.
	for deadline := time.Now().Add(12 * time.Second); ; {
		c.mu.Lock()
		frame, fresh, running, problem := c.frame, time.Since(c.at) < cameraStale, c.cancel != nil, c.problem
		c.mu.Unlock()
		switch {
		case fresh && frame != nil:
			return frame, nil
		case !running:
			if problem == "" {
				problem = "the stream ended"
			}
			// Never hand the access code back in an error.
			return nil, fmt.Errorf("printer camera: %s", strings.ReplaceAll(problem, st.PrinterCode, "…"))
		case time.Now().After(deadline):
			return nil, errors.New("printer camera: no picture yet")
		}
		time.Sleep(150 * time.Millisecond)
	}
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
