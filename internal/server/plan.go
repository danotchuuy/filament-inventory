package server

import (
	"encoding/hex"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/danotchuuy/filament-inventory/internal/makerworld"
)

// Colour differences (CIE76 delta E) up to these count as a match. A model's
// colours are whatever the designer picked in the slicer, so stock is matched
// by nearness, never by equality.
const (
	deltaClose   = 10.0
	deltaSimilar = 25.0
)

func lab(rgbHex string) (l, a, b float64, ok bool) {
	raw, err := hex.DecodeString(rgbHex)
	if err != nil || len(raw) < 3 {
		return 0, 0, 0, false
	}
	lin := func(c byte) float64 {
		v := float64(c) / 255
		if v <= 0.04045 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	r, g, bl := lin(raw[0]), lin(raw[1]), lin(raw[2])
	f := func(t float64) float64 {
		if t > 0.008856 {
			return math.Cbrt(t)
		}
		return 7.787*t + 16.0/116
	}
	x := f((0.4124*r + 0.3576*g + 0.1805*bl) / 0.95047)
	y := f(0.2126*r + 0.7152*g + 0.0722*bl)
	z := f((0.0193*r + 0.1192*g + 0.9505*bl) / 1.08883)
	return 116*y - 16, 500 * (x - y), 200 * (y - z), true
}

// colorDelta is the perceptual distance between two hex colours; ok is false
// when either is not a colour.
func colorDelta(h1, h2 string) (float64, bool) {
	l1, a1, b1, ok1 := lab(h1)
	l2, a2, b2, ok2 := lab(h2)
	if !ok1 || !ok2 {
		return 0, false
	}
	return math.Sqrt((l1-l2)*(l1-l2) + (a1-a2)*(a1-a2) + (b1-b2)*(b1-b2)), true
}

// StockMatch is one filament in stock that could stand in for a required one.
type StockMatch struct {
	Detail    string  `json:"detail"`
	ColorHex  string  `json:"color_hex"`
	ColorName string  `json:"color_name"`
	DeltaE    int     `json:"delta_e"`
	Closeness string  `json:"closeness"` // close | similar
	Status    string  `json:"status"`    // yes | refill | split | short | unweighed
	HaveG     int     `json:"have_g"`    // weighed stock of this filament
	Use       *Spool  `json:"use"`       // the roll to fetch, when one covers the job
	Rolls     []Spool `json:"rolls"`
}

type Requirement struct {
	Type      string       `json:"type"`
	ColorHex  string       `json:"color_hex"`
	ColorName string       `json:"color_name"`
	Grams     int          `json:"grams"`
	Status    string       `json:"status"` // best match's status, or "missing"
	ShortG    int          `json:"short_g"`
	Matches   []StockMatch `json:"matches"`
}

var statusRank = map[string]int{"yes": 0, "refill": 1, "split": 2, "short": 3, "unweighed": 4}

func typeMatches(sp *Spool, typ string) bool {
	return strings.EqualFold(sp.Material, typ) || strings.EqualFold(sp.Detail, typ) ||
		strings.HasPrefix(strings.ToLower(sp.Detail), strings.ToLower(typ)+" ")
}

// planRequirement finds stock for one required filament.
func planRequirement(typ, colorHex string, grams int, stock []Spool) Requirement {
	req := Requirement{Type: typ, ColorHex: colorHex, ColorName: ColorName(colorHex + "ff"), Grams: grams,
		Status: "missing", ShortG: grams, Matches: []StockMatch{}}
	groups := map[string]*StockMatch{}
	for _, sp := range stock {
		if len(sp.ColorHex) < 6 || !typeMatches(&sp, typ) {
			continue
		}
		d, ok := colorDelta(colorHex, sp.ColorHex[:6])
		if !ok || d > deltaSimilar {
			continue
		}
		k := strings.ToLower(sp.Detail) + "|" + sp.ColorHex
		g := groups[k]
		if g == nil {
			g = &StockMatch{Detail: sp.Detail, ColorHex: sp.ColorHex, ColorName: sp.ColorName,
				DeltaE: int(d + 0.5), Closeness: "similar"}
			if d <= deltaClose {
				g.Closeness = "close"
			}
			groups[k] = g
		}
		g.Rolls = append(g.Rolls, sp)
	}
	for _, g := range groups {
		var spoolOK, refillOK *Spool
		weighed := false
		for i := range g.Rolls {
			r := &g.Rolls[i]
			if r.RemainingG == nil {
				continue
			}
			weighed = true
			g.HaveG += *r.RemainingG
			if *r.RemainingG < grams {
				continue
			}
			// Prefer the emptiest roll that still covers the job.
			if r.Form == "spool" && (spoolOK == nil || *r.RemainingG < *spoolOK.RemainingG) {
				spoolOK = r
			}
			if r.Form == "refill" && (refillOK == nil || *r.RemainingG < *refillOK.RemainingG) {
				refillOK = r
			}
		}
		switch {
		case spoolOK != nil:
			g.Status, g.Use = "yes", spoolOK
		case refillOK != nil:
			g.Status, g.Use = "refill", refillOK
		case g.HaveG >= grams && grams > 0:
			g.Status = "split"
		case weighed:
			g.Status = "short"
		default:
			g.Status = "unweighed"
		}
		req.Matches = append(req.Matches, *g)
	}
	sort.Slice(req.Matches, func(i, j int) bool {
		a, b := req.Matches[i], req.Matches[j]
		if statusRank[a.Status] != statusRank[b.Status] {
			return statusRank[a.Status] < statusRank[b.Status]
		}
		if a.DeltaE != b.DeltaE {
			return a.DeltaE < b.DeltaE
		}
		return a.Detail+a.ColorHex < b.Detail+b.ColorHex
	})
	if len(req.Matches) > 0 {
		best := req.Matches[0]
		req.Status = best.Status
		req.ShortG = 0
		if best.Status == "short" {
			req.ShortG = grams - best.HaveG
		}
	}
	return req
}

var partRe = regexp.MustCompile(`(?:^|[^\d.])(\d{1,2})\s*/\s*(\d{1,2})(?:[^\d.]|$)`)

// partSet returns the profiles that have to be printed together with pick.
// Designers split big models into profiles titled "1/2 ...", "2/2 ..."; the
// whole model then needs every part made for the same printer. A profile
// without such a marker stands alone.
func partSet(profiles []makerworld.Profile, pick int64) []int64 {
	marker := func(p makerworld.Profile) (n, of string) {
		if m := partRe.FindStringSubmatch(p.Title); m != nil && m[2] != "1" {
			return m[1], m[2]
		}
		return "", ""
	}
	set := []int64{pick}
	for _, p := range profiles {
		if p.ID != pick {
			continue
		}
		_, of := marker(p)
		if of == "" {
			break
		}
		seen := map[string]bool{}
		for _, q := range profiles {
			n, qOf := marker(q)
			if q.ID == pick {
				seen[n] = true
			}
			if q.ID != pick && qOf == of && q.Printer == p.Printer && !seen[n] {
				seen[n] = true
				set = append(set, q.ID)
			}
		}
	}
	return set
}

type planProfile struct {
	makerworld.Profile
	Selected bool `json:"selected"`
}

// handleMakerworld reads a MakerWorld model, adds up the filament its
// selected print profiles need, and checks each against the stock.
//
// Profiles are chosen by ?profiles=1,2; failing that the one named in the
// link; failing that the model's default; failing that the first. A profile
// that is one part of a set brings the rest of its set with it.
func (s *Server) handleMakerworld(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	designID, linkProfile, err := makerworld.ParseURL(q.Get("url"))
	if err != nil {
		fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	design, err := s.mw.Design(r.Context(), designID)
	if err != nil {
		fail(w, http.StatusBadGateway, "%v", err)
		return
	}
	selected := map[int64]bool{}
	for _, p := range strings.Split(q.Get("profiles"), ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err == nil {
			selected[id] = true
		}
	}
	if _, explicit := q["profiles"]; !explicit && len(design.Profiles) > 0 {
		pick := design.Profiles[0].ID
		for _, p := range design.Profiles {
			if p.Default {
				pick = p.ID
				break
			}
		}
		for _, p := range design.Profiles {
			if p.ID == linkProfile {
				pick = p.ID
			}
		}
		for _, id := range partSet(design.Profiles, pick) {
			selected[id] = true
		}
	}

	stock, err := s.store.Spools(`WHERE p.archived = 0`)
	if err != nil {
		failErr(w, err)
		return
	}
	// The same filament often appears in several profiles (a model split
	// into "part 1" and "part 2"), so add them up before matching.
	type key struct{ typ, color string }
	need := map[key]float64{}
	order := []key{}
	profiles := []planProfile{}
	for _, p := range design.Profiles {
		profiles = append(profiles, planProfile{p, selected[p.ID]})
		if !selected[p.ID] {
			continue
		}
		for _, f := range p.Filaments {
			k := key{strings.ToUpper(f.Type), f.ColorHex}
			if _, seen := need[k]; !seen {
				order = append(order, k)
			}
			need[k] += f.UsedG
		}
	}
	reqs := []Requirement{}
	for _, k := range order {
		reqs = append(reqs, planRequirement(k.typ, k.color, int(math.Ceil(need[k])), stock))
	}
	sort.SliceStable(reqs, func(i, j int) bool { return reqs[i].Grams > reqs[j].Grams })
	writeJSON(w, http.StatusOK, map[string]any{
		"design":       map[string]any{"id": design.ID, "title": design.Title, "url": design.URL},
		"profiles":     profiles,
		"requirements": reqs,
	})
}
