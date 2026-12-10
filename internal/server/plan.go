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

// StockMatch is one filament in stock that could serve for a required one.
type StockMatch struct {
	Detail    string  `json:"detail"`
	ColorHex  string  `json:"color_hex"`
	ColorName string  `json:"color_name"`
	DeltaE    int     `json:"delta_e"`
	Closeness string  `json:"closeness"` // exact (the kit's own filament) | close | similar
	Status    string  `json:"status"`    // yes | refill | split | short | unweighed
	HaveG     int     `json:"have_g"`    // weighed stock of this filament
	Use       *Spool  `json:"use"`       // the roll to fetch, when one covers the job
	Rolls     []Spool `json:"rolls"`
}

// KitRef ties a requirement to the store filament the model's kit names.
type KitRef struct {
	makerworld.KitFilament
	PairedBy string `json:"paired_by"` // tag | name | elimination
}

type Requirement struct {
	Type      string       `json:"type"`
	ColorHex  string       `json:"color_hex"`
	ColorName string       `json:"color_name"`
	Grams     int          `json:"grams"`
	Kit       *KitRef      `json:"kit"`
	Status    string       `json:"status"`  // best match's status, "incoming", or "missing"
	ShortG    int          `json:"short_g"` // still to buy, after stock and rolls already on order
	Matches   []StockMatch `json:"matches"`
	Near      []StockMatch `json:"near"` // exact matching only: near colours in stock that were not counted
	Incoming  []Incoming   `json:"incoming"`

	// What the filament this print needs cost, when the price of the roll
	// it would come from is known: a roll in stock, else one on order.
	CostCents *int   `json:"cost_cents"`
	CostFrom  string `json:"cost_from"` // stock | order
}

// costOf is the price of grams of filament from rolls bought at the given
// costs: their average price per gram. ok is false when none has a price.
func costOf(grams int, rolls []Spool) (int, bool) {
	paid, weight := 0, 0
	for _, sp := range rolls {
		if sp.CostCents != nil && sp.NominalG > 0 {
			paid, weight = paid+*sp.CostCents, weight+sp.NominalG
		}
	}
	if weight == 0 {
		return 0, false
	}
	return (paid*grams + weight/2) / weight, true
}

// Incoming is a purchased roll that has not been scanned in yet and would
// serve a requirement.
type Incoming struct {
	Product       string `json:"product"`
	Name          string `json:"name"`
	ColorCode     string `json:"color_code"`
	Code          string `json:"code"`
	Rolls         int    `json:"rolls"`
	Grams         int    `json:"grams"`
	OrderNo       string `json:"order_no"`
	OrderedAt     string `json:"ordered_at"`
	UnitCostCents int    `json:"unit_cost_cents"` // paid per roll; 0 when not known, unless a gift
	Gift          bool   `json:"gift"`
	NominalG      int    `json:"nominal_g"`
	// Exact means the purchase is the kit's own filament, matched by code.
	// Otherwise it is a guess from the purchase's product and colour name,
	// and is shown without being counted.
	Exact bool `json:"exact"`
}

// addIncoming attaches rolls on order to a requirement. Exact ones count
// towards what is still short; a requirement they cover fully is "incoming".
func addIncoming(req *Requirement, orders []Order) {
	req.Incoming = []Incoming{}
	for _, o := range orders {
		for _, it := range o.Items {
			if it.Pending <= 0 || it.Box {
				continue // nobody knows what is in a box until it is scanned
			}
			exact := req.Kit != nil && req.Kit.Code != "" && strings.EqualFold(it.Code, req.Kit.Code)
			if !exact {
				if req.Kit != nil && it.Code != "" {
					continue // both sides have a code and they differ
				}
				d, ok := colorDelta(nameHex(it.Name), req.ColorHex)
				if !ok || d > 30 || !strings.HasPrefix(strings.ToUpper(it.Product), req.Type) {
					continue
				}
			}
			req.Incoming = append(req.Incoming, Incoming{Product: it.Product, Name: it.Name, ColorCode: it.ColorCode,
				Code: it.Code, Rolls: it.Pending, Grams: it.Pending * it.NominalG, OrderNo: o.OrderNo, OrderedAt: o.OrderedAt, Exact: exact,
				UnitCostCents: it.UnitCostCents, NominalG: it.NominalG, Gift: it.Gift})
			// Nothing in stock to price it from: use the roll on its way.
			if exact && req.CostCents == nil && (it.UnitCostCents > 0 || it.Gift) && it.NominalG > 0 {
				c := (it.UnitCostCents*req.Grams + it.NominalG/2) / it.NominalG
				req.CostCents, req.CostFrom = &c, "order"
			}
		}
	}
	if req.ShortG <= 0 {
		return
	}
	for _, in := range req.Incoming {
		if in.Exact {
			req.ShortG = max(req.ShortG-in.Grams, 0)
		}
	}
	if req.ShortG == 0 {
		req.Status = "incoming"
	}
}

var (
	statusRank = map[string]int{"yes": 0, "refill": 1, "split": 2, "short": 3, "unweighed": 4}
	closeRank  = map[string]int{"exact": 0, "close": 1, "similar": 1}
)

func typeMatches(sp *Spool, typ string) bool {
	return strings.EqualFold(sp.Material, typ) || strings.EqualFold(sp.Detail, typ) ||
		strings.HasPrefix(strings.ToLower(sp.Detail), strings.ToLower(typ)+" ")
}

func hasCode(sp *Spool, code string) bool {
	return code != "" && strings.EqualFold(sp.VariantID, code)
}

// rollStatus says how well a set of rolls of one filament covers grams.
func rollStatus(rolls []Spool, grams int) (status string, haveG int, use *Spool) {
	var spoolOK, refillOK *Spool
	weighed := false
	for i := range rolls {
		r := &rolls[i]
		if r.RemainingG == nil {
			continue
		}
		weighed = true
		haveG += *r.RemainingG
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
		return "yes", haveG, spoolOK
	case refillOK != nil:
		return "refill", haveG, refillOK
	case haveG >= grams && grams > 0:
		return "split", haveG, nil
	case weighed:
		return "short", haveG, nil
	}
	return "unweighed", haveG, nil
}

// planRequirement finds stock for one required filament. With a kit
// filament, rolls carrying its code are the exact match and come first;
// other rolls of the same material and a near colour are offered as
// substitutes.
//
// With exactOnly, only the real thing counts as stock: the kit's own
// filament when the model names one, else a close colour. Nearer misses are
// still reported, as Near, so they can be offered as substitutes.
func planRequirement(typ, colorHex string, grams int, kit *KitRef, stock []Spool, exactOnly bool) Requirement {
	req := Requirement{Type: typ, ColorHex: colorHex, ColorName: ColorName(colorHex + "ff"), Grams: grams,
		Kit: kit, Status: "missing", ShortG: grams, Matches: []StockMatch{}, Near: []StockMatch{}}
	groups := map[string]*StockMatch{}
	for _, sp := range stock {
		exact := kit != nil && hasCode(&sp, kit.Code)
		d, ok := 0.0, false
		if len(sp.ColorHex) >= 6 {
			d, ok = colorDelta(colorHex, sp.ColorHex[:6])
		}
		if !exact && (!ok || d > deltaSimilar || !typeMatches(&sp, typ)) {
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
		if exact {
			g.Closeness = "exact"
		}
		g.Rolls = append(g.Rolls, sp)
	}
	for _, g := range groups {
		g.Status, g.HaveG, g.Use = rollStatus(g.Rolls, grams)
		if exactOnly && g.Closeness != "exact" && (kit != nil || g.Closeness != "close") {
			req.Near = append(req.Near, *g)
			continue
		}
		req.Matches = append(req.Matches, *g)
	}
	sort.Slice(req.Near, func(i, j int) bool {
		a, b := req.Near[i], req.Near[j]
		if a.DeltaE != b.DeltaE {
			return a.DeltaE < b.DeltaE
		}
		return a.Detail+a.ColorHex < b.Detail+b.ColorHex
	})
	sort.Slice(req.Matches, func(i, j int) bool {
		a, b := req.Matches[i], req.Matches[j]
		if closeRank[a.Closeness] != closeRank[b.Closeness] {
			return closeRank[a.Closeness] < closeRank[b.Closeness]
		}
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
		// Priced from the roll that would be used, else from the others of
		// the same filament.
		rolls := best.Rolls
		if best.Use != nil && best.Use.CostCents != nil {
			rolls = []Spool{*best.Use}
		}
		if c, ok := costOf(grams, rolls); ok {
			req.CostCents, req.CostFrom = &c, "stock"
		}
	}
	return req
}

// ---- tying kit filaments to the model's colours ----

// The kit lists store filaments by name and code but without a colour
// value, and the profiles list colours and grams without a code. A kit
// filament that is in stock has a tag colour; for the rest a colour is
// guessed from the words of its name.
var nameColors = map[string]string{
	"black": "000000", "charcoal": "3a3a3a", "white": "ffffff", "ivory": "f2ead8", "gray": "808080", "grey": "808080",
	"silver": "c0c0c0", "ash": "b4b4ac", "red": "c81e1e", "scarlet": "d2281e", "crimson": "b41428", "maroon": "7a1f2b",
	"orange": "ff8c1e", "yellow": "f5d21e", "lemon": "f5e650", "gold": "d4af37", "green": "28a03c", "grass": "5ab43c",
	"lime": "a0dc28", "olive": "6b7a2a", "teal": "008c8c", "cyan": "00bee6", "turquoise": "28c8be", "blue": "1e5adc",
	"navy": "141e64", "sky": "6ec1f0", "purple": "7832aa", "violet": "6e3cb4", "lilac": "b496dc", "lavender": "b4a0dc",
	"magenta": "dc28a0", "pink": "fa96be", "sakura": "f5b6cd", "brown": "78502c", "terracotta": "b4553a",
	"beige": "e1cda5", "latte": "c8aa82", "caramel": "a86a32", "cocoa": "6f4e37", "bronze": "8c6e3c", "copper": "b87333",
	"sand": "d8c8a0", "khaki": "b4aa78", "cream": "f0e6c8",
}

func nameHex(name string) string {
	words := strings.Fields(strings.ToLower(name))
	for i := len(words) - 1; i >= 0; i-- { // "Jade White" is a white
		h, ok := nameColors[words[i]]
		if !ok {
			continue
		}
		scale := 1.0
		for _, w := range words[:i] {
			if w == "dark" {
				scale = 0.7
			}
		}
		raw, _ := hex.DecodeString(h)
		for j := range raw {
			raw[j] = byte(float64(raw[j]) * scale)
		}
		return hex.EncodeToString(raw)
	}
	return ""
}

type reqKey struct{ typ, color string }

// pairKit decides which kit filament each required colour is. It returns,
// per requirement index, the kit index and how the pair was made.
func pairKit(keys []reqKey, kits []makerworld.KitFilament, stock []Spool) map[int]KitRef {
	const none = 1000.0
	cost := make([][]float64, len(kits))
	by := make([]string, len(kits))
	for i, k := range kits {
		kitHex, limit := nameHex(k.Name), 50.0
		by[i] = "name"
		for _, sp := range stock {
			if hasCode(&sp, k.Code) && len(sp.ColorHex) >= 6 {
				kitHex, limit, by[i] = sp.ColorHex[:6], 15.0, "tag"
				break
			}
		}
		cost[i] = make([]float64, len(keys))
		for j, key := range keys {
			cost[i][j] = none
			if d, ok := colorDelta(kitHex, key.color); ok && d <= limit {
				cost[i][j] = d
			}
		}
	}
	// Cheapest assignment overall, so one ambiguous colour cannot steal
	// another's partner. The matrix is made square: spare rows stand for
	// colours no kit filament claims, spare columns for kit filaments left
	// without a colour, and a pair that is out of reach costs the same as
	// no pair at all.
	n := max(len(kits), len(keys))
	sq := make([][]float64, n)
	for i := range sq {
		sq[i] = make([]float64, n)
		for j := range sq[i] {
			switch {
			case i < len(kits) && j < len(keys):
				sq[i][j] = cost[i][j]
			case i < len(kits):
				sq[i][j] = none
			}
		}
	}
	best := make([]int, len(kits))
	for i, j := range assign(sq)[:len(kits)] {
		best[i] = -1
		if j < len(keys) && cost[i][j] < none {
			best[i] = j
		}
	}
	out := map[int]KitRef{}
	taken := map[int]bool{}
	var freeKits []int
	for i, j := range best {
		if j >= 0 {
			out[j] = KitRef{kits[i], by[i]}
			taken[j] = true
		} else {
			freeKits = append(freeKits, i)
		}
	}
	var freeReqs []int
	for j := range keys {
		if !taken[j] {
			freeReqs = append(freeReqs, j)
		}
	}
	if len(freeKits) == 1 && len(freeReqs) == 1 {
		out[freeReqs[0]] = KitRef{kits[freeKits[0]], "elimination"}
	}
	return out
}

// assign solves the assignment problem for a square cost matrix: it returns,
// for each row, the column it is given so that the total cost is least
// (the Hungarian method, in its usual potentials form).
func assign(cost [][]float64) []int {
	n := len(cost)
	u, v := make([]float64, n+1), make([]float64, n+1)
	p, way := make([]int, n+1), make([]int, n+1)
	for i := 1; i <= n; i++ {
		p[0] = i
		j0 := 0
		minv := make([]float64, n+1)
		for j := range minv {
			minv[j] = math.Inf(1)
		}
		used := make([]bool, n+1)
		for {
			used[j0] = true
			i0, delta, j1 := p[j0], math.Inf(1), 0
			for j := 1; j <= n; j++ {
				if used[j] {
					continue
				}
				if cur := cost[i0-1][j-1] - u[i0] - v[j]; cur < minv[j] {
					minv[j], way[j] = cur, j0
				}
				if minv[j] < delta {
					delta, j1 = minv[j], j
				}
			}
			for j := 0; j <= n; j++ {
				if used[j] {
					u[p[j]] += delta
					v[j] -= delta
				} else {
					minv[j] -= delta
				}
			}
			if j0 = j1; p[j0] == 0 {
				break
			}
		}
		for j0 != 0 {
			j1 := way[j0]
			p[j0], j0 = p[j1], j1
		}
	}
	out := make([]int, n)
	for j := 1; j <= n; j++ {
		out[p[j]-1] = j - 1
	}
	return out
}

// KitExtra is a kit filament that could not be tied to one of the selected
// profiles' colours, so how much of it is needed is unknown.
type KitExtra struct {
	makerworld.KitFilament
	HaveG         int     `json:"have_g"`
	Rolls         []Spool `json:"rolls"`
	IncomingRolls int     `json:"incoming_rolls"` // bought, not scanned in yet
}

// ---- profiles ----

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
	need := map[reqKey]float64{}
	keys := []reqKey{}
	profiles := []planProfile{}
	for _, p := range design.Profiles {
		profiles = append(profiles, planProfile{p, selected[p.ID]})
		if !selected[p.ID] {
			continue
		}
		for _, f := range p.Filaments {
			k := reqKey{strings.ToUpper(f.Type), f.ColorHex}
			if _, seen := need[k]; !seen {
				keys = append(keys, k)
			}
			need[k] += f.UsedG
		}
	}
	orders, err := s.store.Orders()
	if err != nil {
		failErr(w, err)
		return
	}
	pairs := pairKit(keys, design.KitFilaments, stock)
	reqs := []Requirement{}
	paired := map[string]bool{}
	for j, k := range keys {
		var kit *KitRef
		if ref, ok := pairs[j]; ok {
			kit = &ref
			paired[ref.SKU] = true
		}
		req := planRequirement(k.typ, k.color, int(math.Ceil(need[k])), kit, stock, q.Get("match") == "exact")
		addIncoming(&req, orders)
		reqs = append(reqs, req)
	}
	sort.SliceStable(reqs, func(i, j int) bool { return reqs[i].Grams > reqs[j].Grams })

	extras := []KitExtra{}
	for _, k := range design.KitFilaments {
		if paired[k.SKU] {
			continue
		}
		e := KitExtra{KitFilament: k, Rolls: []Spool{}}
		for _, sp := range stock {
			if hasCode(&sp, k.Code) {
				e.Rolls = append(e.Rolls, sp)
				if sp.RemainingG != nil {
					e.HaveG += *sp.RemainingG
				}
			}
		}
		for _, o := range orders {
			for _, it := range o.Items {
				if k.Code != "" && strings.EqualFold(it.Code, k.Code) {
					e.IncomingRolls += it.Pending
				}
			}
		}
		extras = append(extras, e)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"design":       map[string]any{"id": design.ID, "title": design.Title, "url": design.URL},
		"kit":          design.Kit,
		"kit_extras":   extras,
		"profiles":     profiles,
		"requirements": reqs,
	})
}
