package server

import (
	"bufio"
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
	Damp        bool     `json:"damp"` // at or above the humidity set for changing the desiccant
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
	Short         []string      `json:"short"` // loaded rolls that will not last the print that is running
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
	n := PrinterNow{PrinterStatus: p.status, Errors: []string{}, Zones: []PrinterZone{}, Short: []string{}}
	if p.job != nil && len(p.job.Short) > 0 {
		n.Short = p.job.Short
	}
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
	if st, err := s.store.Settings(); err == nil {
		markDamp(n.Zones, st.AmsHumidPct)
	}
	writeJSON(w, http.StatusOK, n)
}

// With "LAN Only Liveview" switched on, the printer serves its chamber
// camera as an RTSP stream inside TLS and names the address in its report.
// A browser cannot play that, so while someone is watching, one ffmpeg
// process turns the stream into JPEG pictures and the page fetches the
// latest, or takes them one after another as a stream. The process stops
// when nobody has asked for a while.
//
// The printer sends its video in clumps of a few frames with a gap after
// each, which shows as stutter if every picture is passed on the moment it
// is ready. So pictures wait in a short queue and leave it at an even pace.

const (
	cameraIdle  = 30 * time.Second
	cameraStale = 10 * time.Second
	cameraFPS   = 30 // the printer's own rate
	cameraQueue = 8  // pictures held to even out the pace: about a quarter of a second
)

type cameraFeed struct {
	mu      sync.Mutex
	cancel  context.CancelFunc // set while ffmpeg runs
	frame   []byte             // the picture on show
	at      time.Time
	seq     uint64        // counts the pictures shown
	wake    chan struct{} // closed when the next picture is on show
	queue   [][]byte      // pictures waiting their turn
	started time.Time     // when ffmpeg was last started
	got     int           // pictures from this run of ffmpeg
	log     *tailBuffer   // what this run of ffmpeg has said
	asked   time.Time
	problem string // why the last run ended
	ffmpeg  string // the program to run; "ffmpeg" when empty
}

// tailBuffer keeps the end of what is written to it, and can be read
// while it is still being written.
type tailBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 4000 {
		t.b = t.b[len(t.b)-3000:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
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
	// It says what it found in the stream, and gives up with a reason if
	// the printer goes quiet for ten seconds.
	cmd := exec.CommandContext(ctx, prog, "-hide_banner", "-nostats", "-loglevel", "info", "-rtsp_transport", "tcp",
		"-timeout", "10000000", "-i", streamURL,
		"-an", "-vf", fmt.Sprintf("fps=%d", cameraFPS), "-q:v", "6", "-f", "mjpeg", "pipe:1")
	stderr := &tailBuffer{}
	cmd.Stderr = stderr
	c.mu.Lock()
	c.started, c.got, c.log = time.Now(), 0, stderr
	c.mu.Unlock()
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
		go c.pace(ctx)
		r := bufio.NewReaderSize(out, 1<<20)
		for {
			frame, ferr := nextJPEG(r)
			if ferr != nil {
				break
			}
			c.mu.Lock()
			c.got++
			c.queue = append(c.queue, frame)
			if len(c.queue) > 2*cameraQueue { // fallen behind: skip ahead, do not lag
				c.queue = c.queue[len(c.queue)-cameraQueue:]
			}
			c.mu.Unlock()
		}
		err = cmd.Wait()
	}
	cancel()
	c.mu.Lock()
	c.cancel = nil
	c.queue = nil
	c.problem = ""
	if errors.Is(err, exec.ErrNotFound) {
		c.problem = "ffmpeg is not installed on the server"
	} else if err != nil && ctx.Err() == nil { // it stopped by itself
		// Its last line says why; before that it lists what it found.
		lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
		c.problem = strings.TrimSpace(lines[len(lines)-1])
		if c.problem == "" {
			c.problem = err.Error()
		}
		if len(c.problem) > 300 {
			c.problem = c.problem[len(c.problem)-300:]
		}
	}
	c.mu.Unlock()
}

// pace puts the waiting pictures on show one at a time, evenly. It runs a
// little fast while the queue is long and a little slow while it is short,
// so it follows the camera's own rate without emptying or overflowing.
func (c *cameraFeed) pace(ctx context.Context) {
	const step = time.Second / cameraFPS
	started := false
	next := time.Now() // when the next picture is due, so that the work in between does not slow the pace
	for {
		c.mu.Lock()
		n := len(c.queue)
		if !started && n >= cameraQueue/2+1 {
			started = true
		}
		if started && n > 0 {
			c.frame, c.at, c.queue = c.queue[0], time.Now(), c.queue[1:]
			c.seq++
			if c.wake != nil {
				close(c.wake)
			}
			c.wake = make(chan struct{})
		} else if n == 0 {
			started = false // ran dry: let a few gather again
		}
		c.mu.Unlock()
		wait := step
		switch {
		case n > cameraQueue:
			wait = step * 85 / 100
		case n < cameraQueue/2:
			wait = step * 115 / 100
		}
		if next = next.Add(wait); time.Until(next) < 0 {
			next = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
	}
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

// handlePrinterStream serves the camera's pictures one after another in a
// single answer, which a browser shows as moving video in an <img>.
func (s *Server) handlePrinterStream(w http.ResponseWriter, r *http.Request) {
	if _, err := s.cameraFrame(); err != nil {
		writeResult(w, nil, err)
		return
	}
	fl, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
	w.Header().Set("Cache-Control", "no-store")
	c := &s.camera
	var last uint64
	sent := time.Now()
	for {
		c.mu.Lock()
		c.asked = time.Now()
		frame, seq, wake, running := c.frame, c.seq, c.wake, c.cancel != nil
		c.mu.Unlock()
		if seq != last && frame != nil {
			last, sent = seq, time.Now()
			if _, err := fmt.Fprintf(w, "--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame)); err != nil {
				return
			}
			if _, err := w.Write(append(frame, '\r', '\n')); err != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
		}
		// A stream that has stopped is started again, for as long as
		// someone is watching.
		if !running || time.Since(sent) > cameraStale {
			c.mu.Lock()
			if c.cancel != nil {
				c.cancel()
			}
			c.mu.Unlock()
			for {
				select {
				case <-time.After(3 * time.Second):
				case <-r.Context().Done():
					return
				}
				if _, err := s.cameraFrame(); err == nil {
					break
				}
			}
			sent = time.Now()
			continue
		}
		if wake == nil {
			wake = make(chan struct{})
		}
		select {
		case <-wake:
		case <-time.After(time.Second):
		case <-r.Context().Done():
			return
		}
	}
}

// handleCameraStatus says how the conversion of the camera's video is
// going, for finding out why there is no picture.
func (s *Server) handleCameraStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.store.Settings()
	if err != nil {
		failErr(w, err)
		return
	}
	c := &s.camera
	c.mu.Lock()
	out := map[string]any{"running": c.cancel != nil, "pictures": c.got, "waiting": len(c.queue), "shown": c.seq, "problem": c.problem}
	if !c.started.IsZero() {
		out["started_s_ago"] = int(time.Since(c.started).Seconds())
	}
	if !c.at.IsZero() {
		out["last_picture_s_ago"] = int(time.Since(c.at).Seconds())
	}
	said := c.log.String()
	c.mu.Unlock()
	// Never hand the access code back.
	if st.PrinterCode != "" {
		said = strings.ReplaceAll(said, st.PrinterCode, "…")
		out["problem"] = strings.ReplaceAll(out["problem"].(string), st.PrinterCode, "…")
	}
	out["ffmpeg"] = said
	writeJSON(w, http.StatusOK, out)
}
