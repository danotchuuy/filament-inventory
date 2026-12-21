package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

	// By type alone: any colour counts. A (400 g, opened) and B (450 g) are
	// spools; C is a refill and comes after them however full it is.
	byType := func(q string) (out TypeFind) {
		c.do("GET", "/api/find?"+q, nil, &out)
		return
	}
	if f := byType("type=PLA&grams=420"); f.Verdict != "yes" || len(f.Fits) != 2 || f.Fits[0].TrayUID != uidB || f.Fits[1].TrayUID != uidC || len(f.Short) != 1 {
		t.Errorf("type PLA 420: %s, %d fit, %d short", f.Verdict, len(f.Fits), len(f.Short))
	}
	if f := byType("type=pla+basic"); f.Verdict != "yes" || len(f.Fits) != 3 || f.Fits[0].TrayUID != uidA || f.TotalG != 1850 {
		t.Errorf("type PLA Basic, no grams: %s, %d fit, %d g", f.Verdict, len(f.Fits), f.TotalG)
	}
	if f := byType("type=PLA&grams=5000"); f.Verdict != "split" || len(f.Fits) != 0 {
		t.Errorf("type PLA 5000: %s", f.Verdict)
	}
	if f := byType("type=PETG&grams=10"); f.Verdict != "no" {
		t.Errorf("type PETG: %s", f.Verdict)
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
	if sp.Location != "" || !sp.Archived || sp.ArchivedAt == nil {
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

	// Rolls bought but not scanned in yet count towards what is short.
	order := map[string]any{"order_no": "US1", "ordered_at": "2026-12-04", "items": []map[string]any{
		{"product": "PLA Matte", "name": "Bone White", "code": "A01-W3", "qty": 1, "unit_cost_cents": 1091},
		{"product": "PLA Matte", "name": "Terracotta", "code": "A01-R2", "qty": 1, "unit_cost_cents": 1091},
		{"product": "PETG HF", "name": "Black", "code": "G02-K0", "qty": 1, "unit_cost_cents": 1500},
	}}
	if code := c.do("POST", "/api/orders", order, nil); code != 200 {
		t.Fatalf("add order: %d", code)
	}
	c.do("GET", "/api/makerworld?url=42", nil, &p)
	r = map[string]Requirement{}
	for _, q := range p.Requirements {
		r[q.ColorHex] = q
	}
	if q := r["cbc6b8"]; q.Status != "incoming" || q.ShortG != 0 || len(q.Incoming) != 1 || !q.Incoming[0].Exact || q.Incoming[0].OrderNo != "US1" {
		t.Errorf("bone white on order: %+v", q)
	}
	if q := r["b15533"]; q.Status != "incoming" || q.ShortG != 0 || len(q.Incoming) != 1 {
		t.Errorf("terracotta topped up by order: %+v", q)
	}
	// In stock already: the order is not needed, and another material's
	// black is not offered.
	if q := r["000000"]; q.Status != "yes" || len(q.Incoming) != 0 {
		t.Errorf("black: %+v", q.Incoming)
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

func TestPurchases(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "spool", "rows": 1, "slots_per_row": 4}, nil)
	c.do("POST", "/api/racks", map[string]any{"name": "Shelf", "kind": "refill", "rows": 1, "slots_per_row": 4}, nil)

	order := map[string]any{"vendor": "Bambu Lab", "order_no": "US123", "ordered_at": "2026-12-01", "items": []map[string]any{
		{"product": "PLA Basic", "name": "Black", "code": "a00-k0", "form": "refill", "qty": 2, "unit_cost_cents": 1599},
		{"product": "PLA Matte", "name": "Matte Terracotta", "qty": 1, "unit_cost_cents": 1999},
	}}
	var orders []Order
	if code := c.do("POST", "/api/orders", order, &orders); code != 200 || len(orders) != 1 || orders[0].Items[0].Pending != 2 {
		t.Fatalf("add order: %d %+v", code, orders)
	}
	scan := func(uid, detail, variant string, gross int) ScanResult {
		t.Helper()
		var res ScanResult
		body := map[string]any{"tray_uid": uid, "detail": detail, "variant_id": variant, "color_hex": "000000", "nominal_g": 1000, "gross_g": gross}
		if code := c.do("POST", "/api/sim/scan", body, &res); code != 200 {
			t.Fatalf("scan: %d", code)
		}
		return res
	}
	// Matched by tag code. The invoice says refill, which overrides the
	// weight-based guess (1250 g reads like a loaded spool) and picks the rack.
	a := scan(uidA, "PLA Basic", "A00-K0", 1250)
	if a.Spool.CostCents == nil || *a.Spool.CostCents != 1599 || a.Spool.Form != "refill" || a.Location != "Shelf / Row 1 / Slot 1" {
		t.Errorf("first black: cost %v form %s at %q", a.Spool.CostCents, a.Spool.Form, a.Location)
	}
	// Scanning the same spool again does not use up another waiting roll.
	scan(uidA, "PLA Basic", "A00-K0", 1000)
	// No code on the item, but only one colour of PLA Matte is waiting.
	m := scan(uidB, "PLA Matte", "A01-R2", 650)
	// A roll straight from a purchase is taken to be still wrapped, so it
	// counts as full whatever the scale says.
	if m.Spool.CostCents == nil || *m.Spool.CostCents != 1999 || !m.Spool.Sealed || *m.Spool.ValueCents != 1999 {
		t.Errorf("matte: cost %v sealed %v value %v", m.Spool.CostCents, m.Spool.Sealed, m.Spool.ValueCents)
	}
	// Once marked as an open spool, the value follows what is left on it.
	var open Spool
	c.do("PATCH", "/api/spools/"+itoa(m.Spool.ID), map[string]any{"state_id": stateID(t, c, "Partial spool, no cover")}, &open)
	if open.Sealed || *open.RemainingG != 400 || *open.ValueCents != 799 {
		t.Errorf("matte opened: sealed %v, %d g, value %d", open.Sealed, *open.RemainingG, *open.ValueCents)
	}
	// A filament nobody ordered gets no cost.
	if g := scan(uidC, "PETG HF", "G02-G0", 1250); g.Spool.CostCents != nil {
		t.Errorf("unordered spool has a cost: %v", *g.Spool.CostCents)
	}
	c.do("GET", "/api/orders", nil, &orders)
	if it := orders[0].Items; it[0].Received != 1 || it[0].Pending != 1 || it[1].Pending != 0 {
		t.Errorf("after scans: %+v", it)
	}
	// Unlinking puts the roll back on the stack; linking by hand takes it off.
	var sp Spool
	c.do("PATCH", "/api/spools/"+itoa(a.Spool.ID), map[string]any{"order_item_id": nil}, &sp)
	c.do("PATCH", "/api/spools/"+itoa(sp.ID), map[string]any{"order_item_id": orders[0].Items[0].ID}, &sp)
	c.do("GET", "/api/orders", nil, &orders)
	if sp.OrderItemID == nil || orders[0].Items[0].Received != 1 {
		t.Errorf("relink: %+v, received %d", sp.OrderItemID, orders[0].Items[0].Received)
	}
	// "Not coming": the quantity drops to what arrived.
	c.do("PATCH", "/api/order-items/"+itoa(orders[0].Items[0].ID), map[string]any{"qty": 0}, &orders)
	if it := orders[0].Items[0]; it.Qty != 1 || it.Pending != 0 {
		t.Errorf("drop remaining: %+v", it)
	}
}

func TestParseInvoice(t *testing.T) {
	o := ParseInvoice(`Order No: US5512345678   2026-12-01
PLA Basic - Black (10101) / Refill / 1 kg
SKU: A00-K0-1.75-1000-SPLFREE
Qty: 2   $15.99   $31.98

Bambu PLA Matte
Matte Terracotta (11203) / Filament with spool / 1kg
x 1
$19.99

PETG HF - Gray (33101) / Refill / 1 kg  × 3  $53.97
Shipping $4.99`)
	if o.OrderNo != "US5512345678" || o.OrderedAt != "2026-12-01" || len(o.Items) != 3 {
		t.Fatalf("header/items: %+v", o)
	}
	want := []OrderItem{
		{Product: "PLA Basic", Name: "Black", ColorCode: "10101", Code: "A00-K0", SKU: "A00-K0-1.75-1000-SPLFREE", Form: "refill", NominalG: 1000, UnitCostCents: 1599, Qty: 2},
		{Product: "PLA Matte", Name: "Matte Terracotta", ColorCode: "11203", Form: "spool", NominalG: 1000, UnitCostCents: 1999, Qty: 1},
		{Product: "PETG HF", Name: "Gray", ColorCode: "33101", Form: "refill", NominalG: 1000, UnitCostCents: 1799, Qty: 3},
	}
	for i, w := range want {
		if o.Items[i] != w {
			t.Errorf("item %d:\n got  %+v\n want %+v", i, o.Items[i], w)
		}
	}
	if got := ParseInvoice("nothing useful"); len(got.Items) != 0 {
		t.Errorf("junk parsed: %+v", got)
	}
}

// The fixture is the text of a real Bambu Lab store invoice as pdftotext
// renders it, with the buyer's details and order numbers replaced.
func TestParseBambuInvoice(t *testing.T) {
	raw, err := os.ReadFile("testdata/bambu_invoice.txt")
	if err != nil {
		t.Fatal(err)
	}
	o := ParseInvoice(string(raw))
	if o.Vendor != "Bambu Lab" || o.OrderNo != "us000000000000000001" || o.OrderedAt != "2026-12-04" || o.Warning != "" {
		t.Errorf("header: %q %q %q warning %q", o.Vendor, o.OrderNo, o.OrderedAt, o.Warning)
	}
	type row struct {
		product, name, colorCode, code, form string
		cost                                 int
	}
	want := []row{
		{"PETG Translucent", "Clear", "32101", "G01-C0", "spool", 1295},
		{"PLA Basic", "Cocoa Brown", "10802", "A00-N1", "spool", 1228},
		{"PLA Basic", "Dark Gray", "10105", "A00-D3", "refill", 1023},
		{"PLA Translucent", "Mellow Yellow", "13410", "A17-Y0", "spool", 1295},
		{"PLA Translucent", "Blue", "13611", "A17-B1", "spool", 1295},
		{"PLA Galaxy", "Brown", "13203", "A15-R0", "spool", 1705},
		{"PLA Galaxy", "Green", "13503", "A15-G0", "spool", 1705},
		{"PLA Matte", "Terracotta", "11203", "A01-R2", "refill", 1091},
		{"PLA Matte", "Dark Brown", "11801", "A01-N2", "refill", 1091},
		{"PLA Basic", "Black", "10101", "A00-K0", "refill", 1023},
		{"PLA Matte", "Bone White", "11103", "A01-W3", "refill", 1091},
		{"PLA Matte", "Mandarin Orange", "11300", "A01-A2", "refill", 1091},
		{"PLA-CF", "Burgundy Red (gift)", "14200", "A50-R4", "spool", 0},
	}
	if len(o.Items) != len(want) {
		t.Fatalf("got %d items, want %d: %+v", len(o.Items), len(want), o.Items)
	}
	for i, w := range want {
		it := o.Items[i]
		got := row{it.Product, it.Name, it.ColorCode, it.Code, it.Form, it.UnitCostCents}
		if got != w || it.Qty != 1 || it.NominalG != 1000 {
			t.Errorf("item %d: got %+v qty %d %d g, want %+v", i, got, it.Qty, it.NominalG, w)
		}
	}
	skipped := []string{"The Alchemist's Study", "Bambu Reusable Spool × 6", "Victorian Clock Tower - A Book Nook Timepiece"}
	if !reflect.DeepEqual(o.Skipped, skipped) {
		t.Errorf("skipped: %q", o.Skipped)
	}
}

func TestMixedRack(t *testing.T) {
	c := newClient(t)
	if code := c.do("POST", "/api/racks", map[string]any{"name": "Shared", "kind": "any", "rows": 1, "slots_per_row": 3}, nil); code != 200 {
		t.Fatalf("add mixed rack: %d", code)
	}
	if s := c.sim(uidA, 1250); s.Spool.Form != "spool" || s.Location != "Shared / Row 1 / Slot 1" {
		t.Errorf("spool: %s at %q", s.Spool.Form, s.Location)
	}
	r := c.sim(uidB, 1035)
	if r.Spool.Form != "refill" || r.Location != "Shared / Row 1 / Slot 2" {
		t.Errorf("refill: %s at %q", r.Spool.Form, r.Location)
	}
	// Loading the refill onto a spool does not move it out of a shared rack.
	var sp Spool
	c.do("PATCH", "/api/spools/"+itoa(r.Spool.ID), map[string]any{"form": "spool"}, &sp)
	if sp.Form != "spool" || sp.Location != "Shared / Row 1 / Slot 2" {
		t.Errorf("after loading: %s at %q", sp.Form, sp.Location)
	}
	// Narrowing the rack to refills leaves its contents alone but sends
	// the next new spool elsewhere.
	var racks []Rack
	if code := c.do("PATCH", "/api/racks/"+itoa(sp.Loc.RackID), map[string]any{"kind": "refill"}, &racks); code != 200 || racks[0].Kind != "refill" {
		t.Fatalf("patch rack: %d %+v", code, racks)
	}
	if s := c.sim(uidC, 1250); s.Location != "" {
		t.Errorf("spool placed in a refill rack: %q", s.Location)
	}
	if s := c.sim(uidA, 0); s.Location != "Shared / Row 1 / Slot 1" {
		t.Errorf("existing spool lost its slot: %q", s.Location)
	}
}

// A database made before racks could hold both kinds is upgraded on open
// without losing racks, slots or which spool is where.
func TestRackKindMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE racks(id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, kind TEXT NOT NULL CHECK(kind IN ('spool','refill')), created_at TEXT NOT NULL)`,
		`CREATE TABLE slots(id INTEGER PRIMARY KEY, rack_id INTEGER NOT NULL REFERENCES racks(id) ON DELETE CASCADE, side_idx INTEGER NOT NULL, side TEXT NOT NULL, row_no INTEGER NOT NULL, pos INTEGER NOT NULL, UNIQUE(rack_id, side_idx, row_no, pos))`,
		`INSERT INTO racks VALUES(7, 'Old rack', 'spool', '2026-01-01T00:00:00Z')`,
		`INSERT INTO slots VALUES(70, 7, 0, 'A', 1, 1), (71, 7, 0, 'A', 1, 2)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	racks, err := store.Racks()
	if err != nil || len(racks) != 1 || racks[0].ID != 7 || racks[0].Name != "Old rack" || len(racks[0].Slots) != 2 {
		t.Fatalf("after upgrade: %v %+v", err, racks)
	}
	if err := store.Exec(`UPDATE racks SET kind = 'any' WHERE id = 7`); err != nil {
		t.Errorf("upgraded table rejects the new kind: %v", err)
	}
	// Foreign keys are back on: deleting the rack takes its slots with it.
	store.Exec(`DELETE FROM racks WHERE id = 7`)
	var n int
	store.db.QueryRow(`SELECT COUNT(*) FROM slots`).Scan(&n)
	if n != 0 {
		t.Errorf("%d slots survived their rack; foreign keys are off", n)
	}
}

func stateID(t *testing.T, c client, name string) int64 {
	t.Helper()
	var states []State
	c.do("GET", "/api/states", nil, &states)
	for _, st := range states {
		if st.Name == name {
			return st.ID
		}
	}
	t.Fatalf("no state named %q in %+v", name, states)
	return 0
}

func TestStates(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "spool", "rows": 1, "slots_per_row": 4}, nil)
	c.do("POST", "/api/racks", map[string]any{"name": "Shelf", "kind": "refill", "rows": 1, "slots_per_row": 4}, nil)
	var states []State
	if c.do("GET", "/api/states", nil, &states); len(states) != 6 {
		t.Fatalf("seeded states: %+v", states)
	}
	// A bagged part-used spool weighs 20 g more than a bare one.
	bag := stateID(t, c, "Partial spool, aftermarket bag")
	c.do("PUT", "/api/states/"+itoa(bag), map[string]any{"name": "Partial spool, aftermarket bag", "form": "spool", "tare_g": 270, "used": true}, nil)

	scan := func(extra map[string]any) ScanResult {
		t.Helper()
		body := map[string]any{"tray_uid": uidA, "detail": "PLA Basic", "color_hex": "00ae42", "nominal_g": 1000, "gross_g": 770}
		for k, v := range extra {
			body[k] = v
		}
		var res ScanResult
		if code := c.do("POST", "/api/sim/scan", body, &res); code != 200 {
			t.Fatalf("scan: status %d", code)
		}
		return res
	}
	// First scan of a spool nobody ordered: taken to be part-used. The
	// list of states comes back for the station's knob.
	a := scan(nil)
	if a.Spool.State != "Partial spool, no cover" || *a.Spool.RemainingG != 520 || len(a.States) != 6 {
		t.Errorf("default: %q %d g, %d states", a.Spool.State, *a.Spool.RemainingG, len(a.States))
	}
	// The knob is turned to "bagged": same placement re-sent. The empty
	// weight changes and no second weighing is logged.
	a = scan(map[string]any{"state_id": bag, "amend": true})
	if a.Spool.State != "Partial spool, aftermarket bag" || *a.Spool.RemainingG != 500 || a.Location != "Rack 1 / Row 1 / Slot 1" {
		t.Errorf("bagged: %q %d g at %q", a.Spool.State, *a.Spool.RemainingG, a.Location)
	}
	var detail struct{ Weighings []Weighing }
	if c.do("GET", "/api/spools/"+itoa(a.Spool.ID), nil, &detail); len(detail.Weighings) != 1 {
		t.Errorf("weighings after amend: %d", len(detail.Weighings))
	}
	// The next visit keeps the last state without being told.
	if a = scan(map[string]any{"gross_g": 700}); a.Spool.State != "Partial spool, aftermarket bag" || *a.Spool.RemainingG != 430 {
		t.Errorf("remembered: %q %d g", a.Spool.State, *a.Spool.RemainingG)
	}
	// Choosing a refill state moves it to the refill shelf; a wrapped one
	// counts as full.
	a = scan(map[string]any{"state_id": stateID(t, c, "New refill, wrapped"), "amend": true})
	if a.Spool.Form != "refill" || !a.Spool.Sealed || *a.Spool.RemainingG != 1000 || a.Location != "Shelf / Row 1 / Slot 1" {
		t.Errorf("wrapped refill: %s sealed %v %d g at %q", a.Spool.Form, a.Spool.Sealed, *a.Spool.RemainingG, a.Location)
	}
	// Deleting a state leaves its rolls on the general empty weight.
	c.do("DELETE", "/api/states/"+itoa(*a.Spool.StateID), nil, nil)
	if a = scan(map[string]any{"gross_g": 0}); a.Spool.Sealed {
		t.Errorf("still sealed after its state was deleted")
	}
	if code := c.do("POST", "/api/sim/scan", map[string]any{"tray_uid": uidA, "state_id": 9999}, nil); code != http.StatusUnprocessableEntity {
		t.Errorf("unknown state: status %d", code)
	}
}

func TestPlaceUnscanned(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "spool", "rows": 1, "slots_per_row": 4}, nil)
	var orders []Order
	c.do("POST", "/api/orders", map[string]any{"order_no": "US1", "ordered_at": "2026-12-04", "items": []map[string]any{
		{"product": "PLA-CF", "name": "Burgundy Red", "code": "A50-R4", "form": "spool", "qty": 2, "unit_cost_cents": 3499},
	}}, &orders)
	item := "/api/order-items/" + itoa(orders[0].Items[0].ID)

	// Placed without a scan: in the inventory, unopened and full, with a
	// slot and the invoice's cost, and no longer waiting.
	var placed Spool
	if code := c.do("POST", item+"/place", map[string]any{}, &placed); code != 200 {
		t.Fatalf("place: status %d", code)
	}
	if !placed.Unscanned || !placed.Sealed || *placed.RemainingG != 1000 || *placed.CostCents != 3499 ||
		placed.Location != "Rack 1 / Row 1 / Slot 1" || placed.Detail != "PLA-CF" || placed.ColorName != "Burgundy Red" {
		t.Errorf("placed: %+v", placed)
	}
	// A chosen slot that is taken is refused, and nothing is left behind.
	if code := c.do("POST", item+"/place", map[string]any{"slot_id": placed.Loc.SlotID}, nil); code != http.StatusConflict {
		t.Errorf("place on a taken slot: status %d", code)
	}
	c.do("GET", "/api/orders", nil, &orders)
	var all []Spool
	c.do("GET", "/api/spools", nil, &all)
	if orders[0].Items[0].Pending != 1 || len(all) != 1 {
		t.Errorf("after refused place: %d waiting, %d spools", orders[0].Items[0].Pending, len(all))
	}

	// Later the roll is opened and scanned. The tag takes over the placed
	// record: same id, slot and cost, and the other roll is still waiting.
	var res ScanResult
	body := map[string]any{"tray_uid": uidA, "detail": "PLA-CF", "variant_id": "A50-R4", "color_hex": "7a1f2b", "nominal_g": 1000, "gross_g": 1250}
	c.do("POST", "/api/sim/scan", body, &res)
	sp := res.Spool
	if sp.ID != placed.ID || sp.Unscanned || sp.TrayUID != uidA || sp.ColorHex != "7a1f2bff" || sp.ColorName != "Burgundy Red" ||
		res.Location != "Rack 1 / Row 1 / Slot 1" || *sp.CostCents != 3499 || res.New {
		t.Errorf("scanned later: %+v at %q new=%v", sp, res.Location, res.New)
	}
	c.do("GET", "/api/orders", nil, &orders)
	if it := orders[0].Items[0]; it.Received != 1 || it.Pending != 1 {
		t.Errorf("order after scan: %+v", it)
	}

	// Removing a placed, unscanned roll puts it back on the waiting list.
	c.do("POST", item+"/place", map[string]any{}, &placed)
	c.do("DELETE", "/api/spools/"+itoa(placed.ID), nil, nil)
	c.do("GET", "/api/orders", nil, &orders)
	if it := orders[0].Items[0]; it.Pending != 1 {
		t.Errorf("after removing a placed roll: %+v", it)
	}
	// Nothing left to place once every roll has arrived.
	c.do("POST", item+"/place", map[string]any{}, nil)
	if code := c.do("POST", item+"/place", map[string]any{}, nil); code != http.StatusConflict {
		t.Errorf("place with none waiting: status %d", code)
	}
}

func TestReceiveMode(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "any", "rows": 1, "slots_per_row": 6}, nil)
	c.do("POST", "/api/orders", map[string]any{"order_no": "US1", "ordered_at": "2026-12-04", "items": []map[string]any{
		{"product": "PLA Basic", "name": "Black", "code": "A00-K0", "form": "refill", "qty": 1, "unit_cost_cents": 1023},
	}}, nil)
	scan := func(uid, variant string, gross int, mode string) ScanResult {
		t.Helper()
		var res ScanResult
		body := map[string]any{"tray_uid": uid, "detail": "PLA Basic", "variant_id": variant, "color_hex": "000000", "nominal_g": 1000, "gross_g": gross, "mode": mode}
		if code := c.do("POST", "/api/sim/scan", body, &res); code != 200 {
			t.Fatalf("scan: status %d", code)
		}
		return res
	}
	// Receiving: an ordered refill and a spool nobody ordered both go in
	// as wrapped and full; the second is flagged.
	a := scan(uidA, "A00-K0", 1110, "receive")
	if a.Spool.State != "New refill, wrapped" || *a.Spool.RemainingG != 1000 || *a.Spool.CostCents != 1023 {
		t.Errorf("received refill: %q %d g", a.Spool.State, *a.Spool.RemainingG)
	}
	b := scan(uidB, "A00-D3", 1320, "receive")
	if b.Spool.State != "New spool, wrapped" || b.Message != "Received, but not on any order" {
		t.Errorf("received unordered spool: %q, %q", b.Spool.State, b.Message)
	}
	// Receiving something already in the inventory changes nothing.
	if again := scan(uidB, "A00-D3", 1100, "receive"); again.Spool.State != "New spool, wrapped" || again.Message != "Already in the inventory, not part of this shipment" {
		t.Errorf("re-received: %q, %q", again.Spool.State, again.Message)
	}

	// Normal mode. Looking a wrapped roll up again at the same weight
	// leaves it wrapped...
	if same := scan(uidA, "A00-K0", 1108, ""); same.Spool.State != "New refill, wrapped" {
		t.Errorf("unchanged roll: %q", same.Spool.State)
	}
	// ...but coming back lighter means it has been on the printer: it is
	// now a part-used spool, weighed against the spool's empty weight.
	back := scan(uidA, "A00-K0", 850, "")
	if back.Spool.State != "Partial spool, no cover" || back.Spool.Form != "spool" || back.Spool.Sealed || *back.Spool.RemainingG != 600 {
		t.Errorf("back from printer: %q %s %d g", back.Spool.State, back.Spool.Form, *back.Spool.RemainingG)
	}
	// A part-used roll keeps whichever part-used state it was last given.
	bag := stateID(t, c, "Partial spool, aftermarket bag")
	c.do("PATCH", "/api/spools/"+itoa(back.Spool.ID), map[string]any{"state_id": bag}, nil)
	if later := scan(uidA, "A00-K0", 700, ""); later.Spool.State != "Partial spool, aftermarket bag" {
		t.Errorf("kept part-used state: %q", later.Spool.State)
	}
}

// States made before the part-used flag existed gain it on open.
func TestUsedFlagMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Put the table back the way 0.4 made it.
	for _, q := range []string{`ALTER TABLE states DROP COLUMN used`} {
		if err := store.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	store.Close()
	if store, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	states, err := store.States()
	if err != nil || len(states) != 6 {
		t.Fatalf("states after upgrade: %v %+v", err, states)
	}
	for _, st := range states {
		if st.Used != strings.HasPrefix(st.Name, "Partial ") {
			t.Errorf("%q: used = %v", st.Name, st.Used)
		}
	}
}

func TestBoxes(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "any", "rows": 2, "slots_per_row": 6}, nil)
	var orders []Order
	if code := c.do("POST", "/api/orders", map[string]any{"order_no": "US9", "ordered_at": "2026-12-04", "items": []map[string]any{
		{"product": "PLA Basic Starter Classic Pack", "box": true, "materials": "PLA Basic", "form": "spool", "qty": 4, "box_cost_cents": 5564},
		{"product": "Holiday PETG Mystery Box", "box": true, "materials": "PETG", "qty": 0, "box_cost_cents": 4094},
	}}, &orders); code != 200 {
		t.Fatalf("add order: status %d", code)
	}
	pack, box := orders[0].Items[0], orders[0].Items[1]
	if !pack.Open || pack.Pending != 4 || pack.UnitCostCents != 1391 || !box.Open || box.Pending != 0 {
		t.Errorf("as saved: %+v / %+v", pack, box)
	}
	n := 0
	scan := func(detail, mode string) ScanResult {
		t.Helper()
		n++
		var res ScanResult
		body := map[string]any{"tray_uid": fmt.Sprintf("%032x", 0xb0c5+n), "detail": detail, "variant_id": fmt.Sprintf("Z%02d-X0", n),
			"color_hex": "336699", "nominal_g": 1000, "gross_g": 1250, "mode": mode}
		if code := c.do("POST", "/api/sim/scan", body, &res); code != 200 {
			t.Fatalf("scan: status %d", code)
		}
		return res
	}
	cost := func(id int64) int {
		t.Helper()
		var all []Spool
		c.do("GET", "/api/spools", nil, &all)
		for _, sp := range all {
			if sp.ID == id && sp.CostCents != nil {
				return *sp.CostCents
			}
		}
		return -1
	}
	// Outside receive mode a stray roll is not taken to be from a box.
	if r := scan("PLA Basic", ""); r.Spool.CostCents != nil {
		t.Errorf("normal scan was put in a box: %+v", r.Spool)
	}
	// Receiving: each roll goes to the box that names its material. A
	// pack of known size costs the same per roll from the start.
	a := scan("PLA Basic", "receive")
	if cost(a.Spool.ID) != 1391 || a.Spool.Form != "spool" || a.Spool.State != "New spool, wrapped" {
		t.Errorf("pack roll: %d %s %q", cost(a.Spool.ID), a.Spool.Form, a.Spool.State)
	}
	// A mystery box's cost is shared among however many rolls turn up.
	p1 := scan("PETG HF", "receive")
	if cost(p1.Spool.ID) != 4094 {
		t.Errorf("first box roll: %d", cost(p1.Spool.ID))
	}
	p2 := scan("PETG Translucent", "receive")
	if cost(p1.Spool.ID) != 2047 || cost(p2.Spool.ID) != 2047 {
		t.Errorf("two box rolls: %d %d", cost(p1.Spool.ID), cost(p2.Spool.ID))
	}
	// Part of the box was not filament.
	item := "/api/order-items/" + itoa(box.ID)
	c.do("PATCH", item, map[string]any{"other_cents": 1000}, nil)
	if cost(p1.Spool.ID) != 1547 {
		t.Errorf("after setting other items: %d", cost(p1.Spool.ID))
	}
	// A roll moved out of the box leaves the whole cost to the other.
	c.do("PATCH", "/api/spools/"+itoa(p2.Spool.ID), map[string]any{"order_item_id": nil}, nil)
	if cost(p1.Spool.ID) != 3094 {
		t.Errorf("after unlinking one: %d", cost(p1.Spool.ID))
	}
	// Emptied: it takes no more, and the next PETG roll matches nothing.
	c.do("PATCH", item, map[string]any{"closed": true}, &orders)
	if b := orders[0].Items[1]; b.Open || b.Qty != 1 || b.Received != 1 {
		t.Errorf("closed box: %+v", b)
	}
	if r := scan("PETG HF", "receive"); r.Message != "Received, but not on any order" || r.Spool.CostCents != nil {
		t.Errorf("after closing: %q %+v", r.Message, r.Spool.CostCents)
	}
	// A box cannot be placed unscanned: nobody knows what the roll is.
	if code := c.do("POST", "/api/order-items/"+itoa(pack.ID)+"/place", map[string]any{}, nil); code != http.StatusConflict {
		t.Errorf("place from a box: status %d", code)
	}
}

func TestParseBoxes(t *testing.T) {
	text := `
PLA Basic Starter Classic Pack
SKU: A00-KWDG-1.75-4000-                                             COUNTY(1%)
SPL                                1            $71.96     $18.97                   $2.65     $52.99
Variant: Filament with spool /                                       STATE(4%)
1kg*4

Lithophane LED Backlight
                                                                     COUNTY(1%)
Board Kit
                                   4            $16.49       $6.60                  $2.96     $59.36
SKU: B-KC010
                                                                     STATE(4%)

            Holiday PETG Mystery Box                                                   COUNTY(1%)
            SKU: MB-FL-BFPTG                   1              $38.99                                   $1.95     $38.99
            Variant: Inc. Beginner PETG                                                STATE(4%)

            Holiday Aesthetic Mystery Box
                                                                                       COUNTY(1%)
            SKU: MB-FL-BFAES
                                               2              $53.99                                   $5.40    $107.98
            Variant: Inc. Beginner PLA &
                                                                                       STATE(4%)
            Aesthetic PLA

             Gift
            PETG Matte
            SKU: G03-G01-1.75-1000-SPL         1              $16.99         $16.99                    $0.00      $0.00
            Variant: Avocado Green(35501) /
            Filament with spool / 1kg
`
	o := parseBambuInvoice(text)
	if len(o.Items) != 5 || len(o.Skipped) != 1 {
		t.Fatalf("items %+v, skipped %v", o.Items, o.Skipped)
	}
	pack, petg, aes, gift := o.Items[0], o.Items[1], o.Items[2], o.Items[4]
	if !pack.Box || pack.Qty != 4 || pack.Materials != "PLA Basic" || pack.Form != "spool" || pack.BoxCostCents != 5564 {
		t.Errorf("pack: %+v", pack)
	}
	if !petg.Box || petg.Qty != 0 || petg.Materials != "PETG" || petg.BoxCostCents != 4094 {
		t.Errorf("PETG box: %+v", petg)
	}
	// Two of the same box bought on one line are two boxes.
	if !aes.Box || aes.Materials != "PLA" || aes.BoxCostCents != 5669 || !o.Items[3].Box {
		t.Errorf("aesthetic boxes: %+v", aes)
	}
	// A colour part of three characters is still a single filament.
	if gift.Box || gift.Code != "G03-G01" || gift.Name != "Avocado Green (gift)" || gift.Form != "spool" {
		t.Errorf("gift: %+v", gift)
	}
}

func TestStationWeight(t *testing.T) {
	c := newClient(t)
	var k Kiosk
	if code := c.do("GET", "/api/station/kiosk", nil, &k); code != 200 || k.ScaleG != nil {
		t.Fatalf("before any reading: %d %v", code, k.ScaleG)
	}
	if code := c.do("POST", "/api/station/zero", nil, nil); code != 409 {
		t.Errorf("zero with no station reporting: %d", code)
	}
	if code := c.do("POST", "/api/station/weight", map[string]any{"weight_g": 1249.6}, nil); code != 200 {
		t.Fatalf("report: %d", code)
	}
	if code := c.do("GET", "/api/station/kiosk", nil, &k); code != 200 || k.ScaleG == nil || *k.ScaleG != 1250 {
		t.Fatalf("after a reading: %d %v", code, k.ScaleG)
	}
	if code := c.do("POST", "/api/station/weight", map[string]any{}, nil); code != 400 {
		t.Errorf("no weight: %d", code)
	}
	// A request to zero from the kiosk reaches the station once, with the
	// answer to its next reading.
	var ans struct {
		Zero bool `json:"zero"`
	}
	c.do("POST", "/api/station/weight", map[string]any{"weight_g": 12}, &ans)
	if ans.Zero {
		t.Error("zero passed on without being asked for")
	}
	if code := c.do("POST", "/api/station/zero", nil, nil); code != 200 {
		t.Fatalf("ask to zero: %d", code)
	}
	c.do("POST", "/api/station/weight", map[string]any{"weight_g": 12}, &ans)
	if !ans.Zero {
		t.Error("zero not passed on")
	}
	c.do("POST", "/api/station/weight", map[string]any{"weight_g": 0}, &ans)
	if ans.Zero {
		t.Error("zero passed on twice")
	}
}

func TestSameCode(t *testing.T) {
	for _, c := range []struct {
		tag, invoice string
		want         bool
	}{
		{"A00-K00", "A00-K0", true}, {"A00-B08", "A00-B8", true}, {"A01-R02", "a01-r2", true},
		{"G03-W00", "G03-W00", true}, {"A00-G6", "A00-G06", true}, {"A00-K10", "A00-K1", false},
		{"A00-K0", "A01-K0", false}, {"A00-B8", "A00-B9", false}, {"", "", false}, {"G03-G01", "G00-G01", false},
	} {
		if got := sameCode(c.tag, c.invoice); got != c.want {
			t.Errorf("sameCode(%q, %q) = %v, want %v", c.tag, c.invoice, got, c.want)
		}
	}
}

// A tag that pads its colour code with a zero still claims its own order
// line, and does so ahead of an open box that would take its material.
func TestPaddedCodeMatchesLine(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/orders", map[string]any{"order_no": "US1", "ordered_at": "2026-12-04", "items": []map[string]any{
		{"product": "PLA Basic 10 Pack", "box": true, "materials": "PLA Basic", "qty": 10, "unit_cost_cents": 1049},
		{"product": "PLA Basic", "name": "Dark Gray", "code": "A00-D3", "form": "refill", "qty": 1, "unit_cost_cents": 1023},
	}}, nil)
	var res ScanResult
	body := map[string]any{"tray_uid": uidA, "detail": "PLA Basic", "variant_id": "A00-D03", "color_hex": "545454", "nominal_g": 1000, "gross_g": 1110, "mode": "receive"}
	if code := c.do("POST", "/api/sim/scan", body, &res); code != 200 {
		t.Fatalf("scan: status %d", code)
	}
	if res.Spool.ColorName != "Dark Gray" || res.Spool.CostCents == nil || *res.Spool.CostCents != 1023 || res.Spool.Form != "refill" {
		t.Errorf("padded code: %q, cost %v, %s", res.Spool.ColorName, res.Spool.CostCents, res.Spool.Form)
	}
}

func TestSetColour(t *testing.T) {
	c := newClient(t)
	a := c.sim(uidA, 1250)
	path := fmt.Sprintf("/api/spools/%d", a.Spool.ID)
	if code := c.do("PATCH", path, map[string]any{"color_hex": "#951E23"}, nil); code != 200 {
		t.Fatalf("set colour: %d", code)
	}
	var got struct {
		Spool Spool `json:"spool"`
	}
	if c.do("GET", path, nil, &got); got.Spool.ColorHex != "951e23ff" {
		t.Errorf("colour is %q", got.Spool.ColorHex)
	}
	if code := c.do("PATCH", path, map[string]any{"color_hex": "red"}, nil); code != 400 {
		t.Errorf("bad colour: %d", code)
	}
}

// A roll whose tag pads its code is still the kit's own filament.
func TestKitCodePadding(t *testing.T) {
	if !hasCode(&Spool{VariantID: "A00-D03"}, "A00-D3") || hasCode(&Spool{VariantID: "A00-D03"}, "A01-D3") || hasCode(&Spool{}, "") {
		t.Error("hasCode does not treat A00-D03 as A00-D3, or matches too much")
	}
}

// A roll in the printer holds no rack slot, whatever is changed about it
// there, and a roll never shows more than it was sold with.
func TestPrinterRollHoldsNoSlot(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "any", "rows": 1, "slots_per_row": 2}, nil)
	a := c.sim(uidA, 1313)
	if a.Location == "" || *a.Spool.RemainingG > 1000 {
		t.Fatalf("on the rack: %q, %d g", a.Location, *a.Spool.RemainingG)
	}
	path := fmt.Sprintf("/api/spools/%d", a.Spool.ID)
	get := func() Spool {
		var got struct {
			Spool Spool `json:"spool"`
		}
		c.do("GET", path, nil, &got)
		return got.Spool
	}
	c.do("PATCH", path, map[string]any{"in_printer": true}, nil)
	if sp := get(); !sp.InPrinter || sp.Loc != nil {
		t.Fatalf("taken to the printer: in_printer=%v loc=%v", sp.InPrinter, sp.Loc)
	}
	// Changing its form while it is loaded must not put it back on a rack.
	c.do("PATCH", path, map[string]any{"form": "refill"}, nil)
	c.do("PATCH", path, map[string]any{"form": "spool"}, nil)
	if sp := get(); !sp.InPrinter || sp.Loc != nil {
		t.Errorf("after a change of form: in_printer=%v loc=%v", sp.InPrinter, sp.Loc)
	}
	c.do("PATCH", path, map[string]any{"in_printer": false}, nil)
	if sp := get(); sp.InPrinter || sp.Loc == nil {
		t.Errorf("brought back: in_printer=%v loc=%v", sp.InPrinter, sp.Loc)
	}
}
