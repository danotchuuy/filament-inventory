package server

import (
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"
)

// The kiosk is a full-screen page for a monitor beside the station. It
// shows the last scan in large type and lets the mode and the roll's state
// be set by touch, which the station's own knob does on a 2" screen.

// stationMode is the mode chosen on the kiosk. It applies to scans from a
// station that names no mode of its own, and lapses after a while so that
// it is not left on by mistake.
type stationMode struct {
	mu   sync.Mutex
	mode string // "", "receive" or "checkout"
	at   time.Time
}

const modeTimeout = 15 * time.Minute

func (m *stationMode) get() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.mode != "" && time.Since(m.at) > modeTimeout {
		m.mode = ""
	}
	return m.mode
}

func (m *stationMode) set(mode string) {
	m.mu.Lock()
	m.mode, m.at = mode, time.Now()
	m.mu.Unlock()
}

// effective is the mode a scan runs in: the station's own if it names one,
// else the kiosk's. A scan keeps the kiosk's mode alive.
func (m *stationMode) effective(fromStation string) string {
	if fromStation != "" {
		return fromStation
	}
	mode := m.get()
	if mode != "" {
		m.set(mode)
	}
	return mode
}

// stationScale is the station's latest reading of its scale, which it sends
// whenever the weight changes and every few seconds besides. It is kept in
// memory only and counts as unknown once the station has gone quiet.
type stationScale struct {
	mu sync.Mutex
	g  int
	at time.Time

	zeroAt time.Time // when the kiosk last asked for the scale to be zeroed; zero once passed on
}

// askZero notes that the kiosk wants the scale zeroed. The station hears of
// it in the answer to its next reading.
func (c *stationScale) askZero() {
	c.mu.Lock()
	c.zeroAt = time.Now()
	c.mu.Unlock()
}

// takeZero tells, once, whether a recent request to zero is waiting.
func (c *stationScale) takeZero() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	asked := !c.zeroAt.IsZero() && time.Since(c.zeroAt) < 30*time.Second
	c.zeroAt = time.Time{}
	return asked
}

func (s *Server) handleStationZero(w http.ResponseWriter, r *http.Request) {
	if s.scale.get() == nil {
		fail(w, http.StatusConflict, "the station is not reporting its scale")
		return
	}
	s.scale.askZero()
	writeJSON(w, http.StatusOK, map[string]bool{"zero": true})
}

const scaleTimeout = 15 * time.Second

func (c *stationScale) set(g int) {
	c.mu.Lock()
	c.g, c.at = g, time.Now()
	c.mu.Unlock()
}

func (c *stationScale) get() *int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at.IsZero() || time.Since(c.at) > scaleTimeout {
		return nil
	}
	g := c.g
	return &g
}

func (s *Server) handleStationWeight(w http.ResponseWriter, r *http.Request) {
	if !s.fromStation(w, r) {
		return
	}
	var req struct {
		WeightG *float64 `json:"weight_g"` // what is on the platform now, in grams
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.WeightG == nil || *req.WeightG < -20000 || *req.WeightG > 20000 {
		fail(w, http.StatusBadRequest, "weight_g is missing or out of range")
		return
	}
	g := int(math.Round(*req.WeightG))
	s.scale.set(g)
	writeJSON(w, http.StatusOK, map[string]any{"weight_g": g, "zero": s.scale.takeZero()})
}

// KioskPrint is the print that is running, for the kiosk's idle screen.
type KioskPrint struct {
	State        string   `json:"state"` // RUNNING, PREPARE or PAUSE
	Job          string   `json:"job"`
	Percent      int      `json:"percent"`
	RemainingMin int      `json:"remaining_min"`
	Layer        int      `json:"layer"`
	Layers       int      `json:"layers"`
	Short        []string `json:"short"` // loaded rolls that will not last it
}

type Kiosk struct {
	Scan        *ScanResult `json:"scan"`    // the last scan, with the roll as it is now; null before the first
	Version     string      `json:"version"` // the server's; the page reloads itself when this changes
	Mode        string      `json:"mode"`
	ScaleG      *int        `json:"scale_g"` // what is on the station's scale now; null when the station is not reporting
	States      []State     `json:"states"`
	Waiting     int         `json:"waiting"`      // rolls on order, not yet scanned
	OpenBoxes   int         `json:"open_boxes"`   // packs and mystery boxes still being unpacked
	ToOrder     int         `json:"to_order"`     // filaments below their minimum
	NeedsDry    int         `json:"needs_dry"`    // open rolls due for drying
	InPrinter   int         `json:"in_printer"`   // rolls checked out
	EmptySpools int         `json:"empty_spools"` // empty reusable spools on hand
	Print       *KioskPrint `json:"print"`        // the print that is running; null when none is
	Damp        []string    `json:"damp"`         // filament units damp enough to want their desiccant changed
}

func (s *Server) handleKiosk(w http.ResponseWriter, r *http.Request) {
	k := Kiosk{Version: s.version, Mode: s.mode.get(), ScaleG: s.scale.get()}
	s.mu.Lock()
	if s.last != nil {
		scan := *s.last
		k.Scan = &scan
	}
	s.mu.Unlock()
	if k.Scan != nil {
		// The roll may have been changed since, here or on the web page.
		sp, err := s.store.Spool(k.Scan.Spool.ID)
		if err != nil {
			k.Scan = nil
		} else {
			k.Scan.Spool, k.Scan.Location = sp, sp.Location
			k.Scan.Empty = sp.Empty && !sp.Archived
		}
	}
	var err error
	if k.States, err = s.store.States(); err != nil {
		failErr(w, err)
		return
	}
	orders, err := s.store.Orders()
	if err != nil {
		failErr(w, err)
		return
	}
	for _, o := range orders {
		for _, it := range o.Items {
			if it.Box && it.Open {
				k.OpenBoxes++
			} else if !it.Box {
				k.Waiting += it.Pending
			}
		}
	}
	reorders, err := s.store.Reorders()
	if err != nil {
		failErr(w, err)
		return
	}
	for _, ro := range reorders {
		if ro.ShortG > 0 {
			k.ToOrder++
		}
	}
	spools, err := s.store.Spools(`WHERE p.archived = 0`)
	if err != nil {
		failErr(w, err)
		return
	}
	for _, sp := range spools {
		if sp.NeedsDry {
			k.NeedsDry++
		}
		if sp.InPrinter {
			k.InPrinter++
		}
	}
	st, err := s.store.Settings()
	if err != nil {
		failErr(w, err)
		return
	}
	k.EmptySpools = st.EmptySpools
	s.printer.mu.Lock()
	n := s.printer.now()
	s.printer.mu.Unlock()
	k.Damp = []string{}
	if n.Connected {
		switch n.State {
		case "RUNNING", "PREPARE", "PAUSE":
			k.Print = &KioskPrint{State: n.State, Job: n.Job, Percent: n.Percent, RemainingMin: n.RemainingMin, Layer: n.Layer, Layers: n.Layers, Short: n.Short}
		}
		markDamp(n.Zones, st.AmsHumidPct)
		for _, z := range n.Zones {
			if z.Damp {
				k.Damp = append(k.Damp, fmt.Sprintf("%s is at %.0f%% humidity: change the desiccant", zoneLabel(z), *z.HumidityPct))
			}
		}
	}
	writeJSON(w, http.StatusOK, k)
}

func (s *Server) handleSetMode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode string `json:"mode"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Mode != "" && req.Mode != "receive" && req.Mode != "checkout" {
		fail(w, http.StatusBadRequest, "mode must be empty, receive or checkout")
		return
	}
	s.mode.set(req.Mode)
	writeJSON(w, http.StatusOK, map[string]string{"mode": req.Mode})
}
