package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/danotchuuy/filament-inventory/internal/makerworld"
)

type client struct {
	t   *testing.T
	url string
}

func (c client) do(method, path string, body, out any) int {
	c.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		json.NewEncoder(&buf).Encode(body)
	}
	req, _ := http.NewRequest(method, c.url+path, &buf)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			c.t.Fatalf("%s %s: decode: %v", method, path, err)
		}
	}
	return resp.StatusCode
}

func newClient(t *testing.T) client {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(store, "", "test").Handler())
	t.Cleanup(func() { ts.Close(); store.Close() })
	return client{t, ts.URL}
}

func (c client) sim(uid string, gross int) ScanResult {
	c.t.Helper()
	var res ScanResult
	body := map[string]any{"tray_uid": uid, "detail": "PLA Basic", "color_hex": "00ae42", "nominal_g": 1000}
	if gross > 0 {
		body["gross_g"] = gross
	}
	if code := c.do("POST", "/api/sim/scan", body, &res); code != 200 {
		c.t.Fatalf("sim scan: status %d", code)
	}
	return res
}

const (
	uidA = "000000000000000000000000000000a1"
	uidB = "000000000000000000000000000000b2"
	uidC = "000000000000000000000000000000c3"
)

func TestScanFlow(t *testing.T) {
	c := newClient(t)

	// With no racks a scan still registers the spool, just without a place.
	if res := c.sim(uidA, 1250); res.Location != "" || !res.New {
		t.Fatalf("before racks: %+v", res)
	}
	rack := map[string]any{"name": "Rack 1", "kind": "spool", "sides": []string{"A", "B"}, "rows": 2, "slots_per_row": 1}
	if code := c.do("POST", "/api/racks", rack, nil); code != 200 {
		t.Fatalf("add rack: %d", code)
	}
	c.do("POST", "/api/racks", map[string]any{"name": "Shelf", "kind": "refill", "rows": 1, "slots_per_row": 2}, nil)

	a := c.sim(uidA, 1250)
	if a.Location != "Rack 1 / Side A / Row 1 / Slot 1" || a.New {
		t.Errorf("spool A: %q new=%v", a.Location, a.New)
	}
	if *a.Spool.RemainingG != 1000 || a.Spool.Form != "spool" {
		t.Errorf("spool A: remaining %d form %s", *a.Spool.RemainingG, a.Spool.Form)
	}
	if b := c.sim(uidB, 700); b.Location != "Rack 1 / Side A / Row 2 / Slot 1" || *b.Spool.RemainingG != 450 {
		t.Errorf("spool B: %q %d", b.Location, *b.Spool.RemainingG)
	}
	// A full roll weighing nominal + core is taken to be a refill.
	r := c.sim(uidC, 1035)
	if r.Spool.Form != "refill" || r.Location != "Shelf / Row 1 / Slot 1" || *r.Spool.RemainingG != 1000 {
		t.Errorf("refill: form %s at %q, %d g", r.Spool.Form, r.Location, *r.Spool.RemainingG)
	}
	// Re-scanning after use keeps the slot and updates the weight.
	if a = c.sim(uidA, 650); a.Location != "Rack 1 / Side A / Row 1 / Slot 1" || *a.Spool.RemainingG != 400 {
		t.Errorf("spool A rescan: %q %d", a.Location, *a.Spool.RemainingG)
	}
	// A scan without a weight only looks the spool up.
	if a = c.sim(uidA, 0); a.Weighed || *a.Spool.RemainingG != 400 {
		t.Errorf("lookup scan changed weight: %+v", a.Spool.RemainingG)
	}

	find := func(grams string) (out struct {
		Verdict string
		Enough  []Spool
		Refills []Spool
		TotalG  int `json:"total_g"`
	}) {
		c.do("GET", "/api/find?detail=PLA+Basic&color=00ae42ff&grams="+grams, nil, &out)
		return
	}
	// 420 g: A (400) is short, B (450) is the emptiest spool that covers it.
	if f := find("420"); f.Verdict != "yes" || len(f.Enough) != 1 || f.Enough[0].TrayUID != uidB {
		t.Errorf("find 420: %+v", f)
	}
	if f := find("300"); f.Verdict != "yes" || f.Enough[0].TrayUID != uidA {
		t.Errorf("find 300 should prefer the emptier spool: %+v", f)
	}
	if f := find("900"); f.Verdict != "refill" || len(f.Refills) != 1 {
		t.Errorf("find 900: %+v", f)
	}
	if f := find("1500"); f.Verdict != "split" || f.TotalG != 1850 {
		t.Errorf("find 1500: %+v", f)
	}
	if f := find("5000"); f.Verdict != "no" {
		t.Errorf("find 5000: %+v", f)
	}

	// Loading the refill onto a spool moves it to the spool rack and
	// switches it to the spool's empty weight.
	var sp Spool
	c.do("PATCH", "/api/spools/"+itoa(r.Spool.ID), map[string]any{"form": "spool", "gross_g": 1250}, &sp)
	if sp.Location != "Rack 1 / Side B / Row 1 / Slot 1" || *sp.RemainingG != 1000 {
		t.Errorf("after loading refill: %q %d", sp.Location, *sp.RemainingG)
	}
	// Archiving frees the slot for the next new spool.
	c.do("PATCH", "/api/spools/"+itoa(a.Spool.ID), map[string]any{"archived": true}, &sp)
	if sp.Location != "" || !sp.Archived {
		t.Errorf("archive: %+v", sp)
	}
	if n := c.sim("000000000000000000000000000000d4", 1250); n.Location != "Rack 1 / Side A / Row 1 / Slot 1" {
		t.Errorf("freed slot not reused: %q", n.Location)
	}
	// Moving onto an occupied slot is refused.
	if code := c.do("POST", "/api/spools/"+itoa(sp.ID)+"/move", map[string]any{"slot_id": 1}, nil); code != http.StatusConflict {
		t.Errorf("move to taken slot: status %d", code)
	}
}

func TestStationScanRejectsJunk(t *testing.T) {
	c := newClient(t)
	if code := c.do("POST", "/api/station/scan", map[string]any{"blocks": "00"}, nil); code != http.StatusUnprocessableEntity {
		t.Errorf("short dump: status %d", code)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestMakerworldPlan(t *testing.T) {
	// A stand-in for MakerWorld: one model split into two profiles that
	// share a brown and a black filament.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":42,"title":"Clock","defaultInstanceId":1,"instances":[
		 {"id":1,"title":"Part 1","weight":300,"instanceFilaments":[{"type":"PLA","color":"#B15533","usedG":"250"},{"type":"PLA","color":"#000000","usedG":"100"}]},
		 {"id":2,"title":"Part 2","weight":90,"instanceFilaments":[{"type":"PLA","color":"#B15533","usedG":"40"},{"type":"PLA","color":"#21FFFF","usedG":"50"}]}]}`))
	}))
	defer upstream.Close()
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store, "", "test")
	srv.mw.BaseURL = upstream.URL
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { ts.Close(); store.Close() })
	c := client{t, ts.URL}

	scan := func(uid, color string, gross int) {
		t.Helper()
		body := map[string]any{"tray_uid": uid, "detail": "PLA Basic", "color_hex": color, "nominal_g": 1000, "gross_g": gross}
		if code := c.do("POST", "/api/sim/scan", body, nil); code != 200 {
			t.Fatalf("scan: %d", code)
		}
	}
	scan(uidA, "000000", 850) // black, 600 g left
	scan(uidB, "b0583a", 520) // a brown close to the model's, 270 g left
	scan(uidC, "00ae42", 900) // green: no use here

	type plan struct {
		Profiles []struct {
			ID       int64
			Selected bool
		}
		Requirements []Requirement
	}
	get := func(query string) (p plan) {
		t.Helper()
		if code := c.do("GET", "/api/makerworld?url=https%3A%2F%2Fmakerworld.com%2Fen%2Fmodels%2F42"+query, nil, &p); code != 200 {
			t.Fatalf("plan%s: status %d", query, code)
		}
		return
	}
	byColor := func(p plan) map[string]Requirement {
		m := map[string]Requirement{}
		for _, r := range p.Requirements {
			m[r.ColorHex] = r
		}
		return m
	}

	// No profile named: the default (part 1) is used. 250 g of brown fits
	// on the 270 g spool.
	p := get("")
	if !p.Profiles[0].Selected || p.Profiles[1].Selected || len(p.Requirements) != 2 {
		t.Fatalf("default selection: %+v", p)
	}
	r := byColor(p)
	if b := r["b15533"]; b.Status != "yes" || b.Grams != 250 || b.Matches[0].Use == nil || b.Matches[0].Closeness != "close" {
		t.Errorf("brown, part 1: %+v", b)
	}
	if k := r["000000"]; k.Status != "yes" || k.Matches[0].DeltaE != 0 {
		t.Errorf("black: %+v", k)
	}

	// Both parts: brown adds up to 290 g, 20 g more than is in stock, and
	// nothing resembles the cyan.
	r = byColor(get("&profiles=1,2"))
	if b := r["b15533"]; b.Status != "short" || b.Grams != 290 || b.ShortG != 20 {
		t.Errorf("brown, both parts: %+v", b)
	}
	if cy := r["21ffff"]; cy.Status != "missing" || cy.ShortG != 50 || len(cy.Matches) != 0 {
		t.Errorf("cyan: %+v", cy)
	}

	// The profile in the link wins over the default.
	var viaLink plan
	c.do("GET", "/api/makerworld?url=https%3A%2F%2Fmakerworld.com%2Fen%2Fmodels%2F42%23profileId-2", nil, &viaLink)
	if viaLink.Profiles[0].Selected || !viaLink.Profiles[1].Selected {
		t.Errorf("link profile not selected: %+v", viaLink.Profiles)
	}
	if code := c.do("GET", "/api/makerworld?url=https%3A%2F%2Fexample.com%2Fmodels%2F42", nil, nil); code != http.StatusBadRequest {
		t.Errorf("foreign link: status %d", code)
	}
}

func TestKitPlan(t *testing.T) {
	// The kit names four store filaments; the profile slices four colours.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":42,"title":"Clock","defaultInstanceId":1,
		 "designExtension":{"boms":[{"sku":"B-1","title":"Clock kit","url":"https://store.bambulab.com/products/clock"}],"boms_of_filaments":[
		  {"sku":"A01-R2-1.75-1000-SPLFREE","title":"Matte Terracotta (11203) / Refill / 1kg","parentTitle":"PLA Matte"},
		  {"sku":"A01-N2-1.75-1000-SPLFREE","title":"Matte Dark Brown (11801) / Refill / 1kg","parentTitle":"PLA Matte"},
		  {"sku":"A00-K0-1.75-1000-SPLFREE","title":"Black (10101) / Refill / 1kg","parentTitle":"PLA Basic"},
		  {"sku":"A01-W3-1.75-1000-SPLFREE","title":"Matte Bone White (11103) / Refill / 1kg","parentTitle":"PLA Matte"}]},
		 "instances":[{"id":1,"title":"All","weight":500,"instanceFilaments":[
		  {"type":"PLA","color":"#B15533","usedG":"257"},{"type":"PLA","color":"#7D6556","usedG":"129"},
		  {"type":"PLA","color":"#000000","usedG":"196"},{"type":"PLA","color":"#CBC6B8","usedG":"17"}]}]}`))
	}))
	defer upstream.Close()
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store, "", "test")
	srv.mw.BaseURL = upstream.URL
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { ts.Close(); store.Close() })
	c := client{t, ts.URL}
	scan := func(uid, detail, variant, color string, gross int) {
		t.Helper()
		body := map[string]any{"tray_uid": uid, "detail": detail, "variant_id": variant, "color_hex": color, "nominal_g": 1000, "gross_g": gross}
		if code := c.do("POST", "/api/sim/scan", body, nil); code != 200 {
			t.Fatalf("scan: %d", code)
		}
	}
	scan(uidA, "PLA Matte", "A01-R2", "b15533", 450) // the kit's terracotta, 200 g left
	scan(uidB, "PLA Basic", "A00-D0", "7b6558", 900) // not the kit's brown, but a near colour
	scan(uidC, "PLA Basic", "A00-K0", "000000", 900) // the kit's black

	var p struct {
		Kit          *makerworld.Kit
		KitExtras    []KitExtra `json:"kit_extras"`
		Requirements []Requirement
	}
	if code := c.do("GET", "/api/makerworld?url=42", nil, &p); code != 200 {
		t.Fatalf("status %d", code)
	}
	if p.Kit == nil || p.Kit.SKU != "B-1" || len(p.KitExtras) != 0 || len(p.Requirements) != 4 {
		t.Fatalf("plan: kit %+v, extras %+v, %d requirements", p.Kit, p.KitExtras, len(p.Requirements))
	}
	r := map[string]Requirement{}
	for _, q := range p.Requirements {
		r[q.ColorHex] = q
	}
	// Terracotta: tied by tag colour, matched by code, 57 g short.
	if q := r["b15533"]; q.Kit == nil || q.Kit.Code != "A01-R2" || q.Kit.PairedBy != "tag" || q.Status != "short" || q.ShortG != 57 || q.Matches[0].Closeness != "exact" {
		t.Errorf("terracotta: %+v", q)
	}
	// Dark brown: tied by name. The kit filament is not in stock, so the
	// near-coloured roll is offered as a substitute.
	if q := r["7d6556"]; q.Kit == nil || q.Kit.Code != "A01-N2" || q.Kit.PairedBy != "name" || q.Status != "yes" || q.Matches[0].Closeness != "close" {
		t.Errorf("dark brown: %+v", q)
	}
	if q := r["000000"]; q.Kit == nil || q.Kit.Code != "A00-K0" || q.Status != "yes" || q.Matches[0].Closeness != "exact" {
		t.Errorf("black: %+v", q)
	}
	if q := r["cbc6b8"]; q.Kit == nil || q.Kit.Code != "A01-W3" || q.Status != "missing" || q.ShortG != 17 {
		t.Errorf("bone white: %+v", q)
	}
}

func TestPartSet(t *testing.T) {
	ps := []makerworld.Profile{
		{ID: 1, Title: "1/2 - Large Parts - X1/P1 Series - 1.0.1", Printer: "P1S"},
		{ID: 2, Title: "2/2 - Small Parts - X1/P1 Series - 1.0.2", Printer: "P1S"},
		{ID: 3, Title: "1/2 - Large Parts - A1 - 1.0.2", Printer: "A1"},
		{ID: 4, Title: "2/2 - Small Parts - A1 - 1.0.2", Printer: "A1"},
		{ID: 5, Title: "A1 Mini, 0.12mm layer, 2 walls", Printer: "A1 mini"},
		{ID: 6, Title: "2/2 - Small Parts, remix", Printer: "P1S"},
	}
	for pick, want := range map[int64][]int64{1: {1, 2}, 2: {2, 1}, 4: {4, 3}, 5: {5}} {
		if got := partSet(ps, pick); !reflect.DeepEqual(got, want) {
			t.Errorf("partSet(%d) = %v, want %v", pick, got, want)
		}
	}
}
