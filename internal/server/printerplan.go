package server

import (
	"archive/zip"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// What a print file on the printer needs loaded: for each plate, each
// filament it uses, the roll that would serve and where that roll is. The
// kiosk shows it, so the right rolls can be fetched before starting.

// project is what is kept of one print file after reading it.
type project struct {
	plates []SlicePlate
	lines  []string       // filament line by project slot - 1, like "PLA Basic"; "" when not a Bambu Lab one
	thumbs map[int][]byte // plate number -> PNG
}

// projectCache holds the last few files read, since fetching one from the
// printer takes a while. A file that changes on the printer changes its
// size or date, and so its key.
type projectCache struct {
	fetch sync.Mutex // one transfer from the printer at a time
	mu    sync.Mutex
	keys  []string
	byKey map[string]*project
}

const projectsKept = 12

func (c *projectCache) get(key string) *project {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byKey[key]
}

func (c *projectCache) put(key string, p *project) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byKey == nil {
		c.byKey = map[string]*project{}
	}
	if _, ok := c.byKey[key]; !ok {
		c.keys = append(c.keys, key)
	}
	c.byKey[key] = p
	for len(c.keys) > projectsKept {
		delete(c.byKey, c.keys[0])
		c.keys = c.keys[1:]
	}
}

var (
	thumbRe = regexp.MustCompile(`(?i)^Metadata/plate_(\d+)(_small)?\.png$`)
	lineRe  = regexp.MustCompile(`^Bambu (.+?)(?: @.*)?$`)
)

// readProject reads the plates, the filament lines and the plate pictures
// of a sliced project.
func readProject(f io.ReaderAt, n int64) (*project, error) {
	plates, err := sliceFromZip(f, n)
	if err != nil {
		return nil, err
	}
	p := &project{plates: plates, thumbs: map[int][]byte{}}
	zr, err := zip.NewReader(f, n)
	if err != nil {
		return nil, err
	}
	read := func(zf *zip.File, limit int64) []byte {
		rc, err := zf.Open()
		if err != nil {
			return nil
		}
		defer rc.Close()
		b, err := io.ReadAll(io.LimitReader(rc, limit+1))
		if err != nil || int64(len(b)) > limit {
			return nil
		}
		return b
	}
	small := map[int]bool{}
	for _, zf := range zr.File {
		if strings.EqualFold(zf.Name, "Metadata/project_settings.config") {
			var cfg struct {
				Names []string `json:"filament_settings_id"`
			}
			if json.Unmarshal(read(zf, 8<<20), &cfg) == nil {
				for _, name := range cfg.Names {
					line := ""
					if m := lineRe.FindStringSubmatch(strings.TrimSpace(name)); m != nil {
						line = m[1]
					}
					p.lines = append(p.lines, line)
				}
			}
		}
		if m := thumbRe.FindStringSubmatch(zf.Name); m != nil {
			i, _ := strconv.Atoi(m[1])
			if small[i] { // the small picture is enough, and is kept over the full one
				continue
			}
			if b := read(zf, 2<<20); b != nil {
				p.thumbs[i], small[i] = b, m[2] != ""
			}
		}
	}
	return p, nil
}

// printerProject reads a print file from the printer, or recalls it. v
// tells one version of the file from the next: its size and date.
func (s *Server) printerProject(path, v string) (*project, error) {
	key := path + "|" + v
	if p := s.projects.get(key); p != nil {
		return p, nil
	}
	s.projects.fetch.Lock()
	defer s.projects.fetch.Unlock()
	if p := s.projects.get(key); p != nil {
		return p, nil
	}
	var p *project
	err := s.printerFetch(path, func(f *os.File, n int64) (err error) {
		p, err = readProject(f, n)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.projects.put(key, p)
	return p, nil
}

// LoadRoll is a roll named in a plate's list, with only what the kiosk shows.
type LoadRoll struct {
	ID         int64  `json:"id"`
	Detail     string `json:"detail"`
	ColorName  string `json:"color_name"`
	ColorHex   string `json:"color_hex"`
	Form       string `json:"form"`
	RemainingG *int   `json:"remaining_g"`
	Location   string `json:"location"`
}

func loadRoll(sp *Spool) *LoadRoll {
	if sp == nil {
		return nil
	}
	return &LoadRoll{ID: sp.ID, Detail: sp.Detail, ColorName: sp.ColorName, ColorHex: sp.ColorHex, Form: sp.Form,
		RemainingG: sp.RemainingG, Location: sp.Location}
}

// LoadNeed is one filament a plate uses and what to do about it.
type LoadNeed struct {
	Slot      int    `json:"slot"` // the filament's number in the project
	Type      string `json:"type"` // the line when the file names one, like "PLA Basic", else the material
	ColorHex  string `json:"color_hex"`
	ColorName string `json:"color_name"`
	Grams     int    `json:"grams"`
	// loaded: Roll is in the printer and has enough.
	// low:    Roll is in the printer without enough; Fetch, if any, is one that has.
	// fetch:  Fetch is on a rack and has enough.
	// short:  the filament is in stock, but no one roll has enough; Fetch is the fullest.
	// missing: nothing in stock will do.
	Status string    `json:"status"`
	Roll   *LoadRoll `json:"roll"`
	Fetch  *LoadRoll `json:"fetch"`
	// The roll named is not the filament the file asks for, only the
	// nearest in stock: another line, or a colour that is merely similar.
	Substitute bool `json:"substitute"`
}

type LoadPlate struct {
	Index   int        `json:"index"`
	WeightG float64    `json:"weight_g"`
	Seconds int        `json:"seconds"`
	Thumb   bool       `json:"thumb"`
	Needs   []LoadNeed `json:"needs"`
	ToLoad  int        `json:"to_load"` // filaments not in the printer, or not enough of them there
}

// pickRoll chooses among rolls that may all stand for the needed filament.
func pickRoll(rolls []Spool, grams int) (status string, roll, fetch *Spool) {
	has := func(r *Spool) bool { return r.RemainingG == nil || *r.RemainingG >= grams }
	left := func(r *Spool) int {
		if r.RemainingG == nil {
			return r.NominalG
		}
		return *r.RemainingG
	}
	var loaded, low, onRack, fullest *Spool
	for i := range rolls {
		r := &rolls[i]
		switch {
		case r.InPrinter && has(r):
			if loaded == nil || left(r) < left(loaded) {
				loaded = r
			}
		case r.InPrinter:
			if low == nil || left(r) > left(low) {
				low = r
			}
		case has(r):
			// An opened roll before a sealed one, a spool before a bare
			// refill, then the emptiest that still has enough.
			better := onRack == nil || r.Sealed != onRack.Sealed && onRack.Sealed ||
				r.Sealed == onRack.Sealed && (r.Form != onRack.Form && r.Form == "spool" ||
					r.Form == onRack.Form && left(r) < left(onRack))
			if better {
				onRack = r
			}
		default:
			if fullest == nil || left(r) > left(fullest) {
				fullest = r
			}
		}
	}
	switch {
	case loaded != nil:
		return "loaded", loaded, nil
	case low != nil:
		return "low", low, onRack
	case onRack != nil:
		return "fetch", nil, onRack
	case fullest != nil:
		return "short", nil, fullest
	}
	return "", nil, nil
}

// planLoad works out what one filament of a plate needs. The filament the
// file asks for comes first: its line in a close colour. Failing that, the
// nearest thing in stock is offered as a substitute.
func planLoad(f SliceFilament, line string, stock []Spool) LoadNeed {
	grams := int(math.Ceil(f.UsedG))
	need := LoadNeed{Slot: f.Slot, Type: f.Type, ColorHex: f.ColorHex, ColorName: ColorName(f.ColorHex + "ff"),
		Grams: grams, Status: "missing"}
	if line != "" {
		need.Type = line
	}
	groups := func(typ string, closeness string) []Spool {
		var rolls []Spool
		for _, m := range planRequirement(typ, f.ColorHex, grams, nil, stock, false).Matches {
			if m.Closeness == closeness {
				rolls = append(rolls, m.Rolls...)
			}
		}
		return rolls
	}
	tries := []struct {
		rolls      []Spool
		substitute bool
	}{{groups(need.Type, "close"), false}, {groups(f.Type, "close"), need.Type != f.Type},
		{groups(need.Type, "similar"), true}, {groups(f.Type, "similar"), true}}
	for _, t := range tries {
		if status, roll, fetch := pickRoll(t.rolls, grams); status != "" {
			need.Status, need.Roll, need.Fetch, need.Substitute = status, loadRoll(roll), loadRoll(fetch), t.substitute
			break
		}
	}
	return need
}

// handlePrinterPlan answers what each plate of a print file on the printer
// needs loaded.
func (s *Server) handlePrinterPlan(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if !strings.HasSuffix(strings.ToLower(path), ".3mf") {
		fail(w, http.StatusUnprocessableEntity, "give the path of a .3mf file")
		return
	}
	p, err := s.printerProject(path, r.URL.Query().Get("v"))
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	stock, err := s.store.Spools(`WHERE p.archived = 0`)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	out := []LoadPlate{}
	for _, pl := range p.plates {
		lp := LoadPlate{Index: pl.Index, WeightG: pl.WeightG, Seconds: pl.Seconds, Thumb: p.thumbs[pl.Index] != nil, Needs: []LoadNeed{}}
		for _, f := range pl.Filaments {
			line := ""
			if f.Slot >= 1 && f.Slot <= len(p.lines) {
				line = p.lines[f.Slot-1]
			}
			need := planLoad(f, line, stock)
			if need.Status != "loaded" {
				lp.ToLoad++
			}
			lp.Needs = append(lp.Needs, need)
		}
		out = append(out, lp)
	}
	writeJSON(w, http.StatusOK, out)
}

// handlePrinterThumb serves a plate's picture from a print file already
// read by handlePrinterPlan.
func (s *Server) handlePrinterThumb(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	plate, _ := strconv.Atoi(q.Get("plate"))
	p := s.projects.get(q.Get("path") + "|" + q.Get("v"))
	if p == nil || p.thumbs[plate] == nil {
		fail(w, http.StatusNotFound, "no picture of plate %d", plate)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Write(p.thumbs[plate])
}
