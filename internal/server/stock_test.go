package server

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/danotchuuy/filament-inventory/internal/makerworld"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scanMode scans a PLA Basic roll with the station in the given mode.
func (c client) scanMode(uid string, gross int, extra map[string]any) ScanResult {
	c.t.Helper()
	var res ScanResult
	body := map[string]any{"tray_uid": uid, "detail": "PLA Basic", "color_hex": "00ae42", "nominal_g": 1000, "gross_g": gross}
	for k, v := range extra {
		body[k] = v
	}
	if code := c.do("POST", "/api/sim/scan", body, &res); code != 200 {
		c.t.Fatalf("scan: status %d", code)
	}
	return res
}

func TestCheckout(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "spool", "rows": 1, "slots_per_row": 3}, nil)
	a := c.sim(uidA, 1250)
	if a.Location != "Rack 1 / Row 1 / Slot 1" {
		t.Fatalf("first scan: %q", a.Location)
	}
	// Taking it out frees its slot and says where it has gone.
	out := c.scanMode(uidA, 1250, map[string]any{"mode": "checkout"})
	if out.Location != "In the printer" || !out.Spool.InPrinter || out.Spool.Loc != nil || out.Message != "Checked out to the printer" {
		t.Errorf("checkout: %q %+v %q", out.Location, out.Spool.Loc, out.Message)
	}
	if b := c.sim(uidB, 1250); b.Location != "Rack 1 / Row 1 / Slot 1" {
		t.Errorf("freed slot was not reused: %q", b.Location)
	}
	// Back from the printer, lighter: part-used, and onto a rack again.
	back := c.sim(uidA, 900)
	if back.Location != "Rack 1 / Row 1 / Slot 2" || back.Spool.InPrinter || *back.Spool.RemainingG != 650 {
		t.Errorf("return: %q in_printer=%v", back.Location, back.Spool.InPrinter)
	}
	// The same from the web page.
	var sp Spool
	c.do("PATCH", "/api/spools/"+itoa(a.Spool.ID), map[string]any{"in_printer": true}, &sp)
	if sp.Location != "In the printer" || sp.Loc != nil {
		t.Errorf("web checkout: %q", sp.Location)
	}
	c.do("PATCH", "/api/spools/"+itoa(a.Spool.ID), map[string]any{"in_printer": false}, &sp)
	if sp.Loc == nil || sp.InPrinter {
		t.Errorf("web return: %+v", sp.Loc)
	}
}

func TestEmptyRoll(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "any", "rows": 1, "slots_per_row": 3}, nil)
	c.sim(uidA, 1250)
	// 250 g of spool and 6 g of filament: offered for archiving, not archived.
	e := c.sim(uidA, 256)
	if !e.Empty || e.Archived || e.Message != "Looks empty. Press the knob to archive it." || e.Location == "" {
		t.Fatalf("empty roll: %+v %q", e.Empty, e.Message)
	}
	// The knob press re-sends the scan asking for it to be archived.
	ar := c.scanMode(uidA, 256, map[string]any{"amend": true, "archive": true})
	if !ar.Archived || ar.Empty || ar.EmptySpools != 1 || !ar.Spool.Archived || ar.Location != "" {
		t.Errorf("archive: %+v spools=%d loc=%q", ar.Archived, ar.EmptySpools, ar.Location)
	}
	// Asking to archive a roll that is not empty does nothing.
	if full := c.scanMode(uidB, 1250, map[string]any{"archive": true}); full.Archived || full.Spool.Archived {
		t.Errorf("a full roll was archived")
	}
	// Loading a refill onto a spool uses the empty one up.
	var sp Spool
	r := c.sim("000000000000000000000000000000c3", 1035)
	if r.Spool.Form != "refill" {
		t.Fatalf("expected a refill, got %s", r.Spool.Form)
	}
	c.do("PATCH", "/api/spools/"+itoa(r.Spool.ID), map[string]any{"form": "spool"}, &sp)
	var st Settings
	c.do("GET", "/api/settings", nil, &st)
	if st.EmptySpools != 0 {
		t.Errorf("empty spools after loading a refill: %d", st.EmptySpools)
	}
}

func TestReorderAndUsage(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "spool", "rows": 1, "slots_per_row": 3}, nil)
	a := c.scanMode(uidA, 1250, map[string]any{"variant_id": "A00-G1"})
	c.do("PATCH", "/api/spools/"+itoa(a.Spool.ID), map[string]any{"cost_cents": 2000}, nil)
	var list []Reorder
	c.do("PUT", "/api/minimums", map[string]any{"detail": "PLA Basic", "color_hex": a.Spool.ColorHex, "color_name": a.Spool.ColorName,
		"variant_id": "A00-G1", "min_g": 2500}, &list)
	if len(list) != 1 || list[0].StockG != 1000 || list[0].ShortG != 1500 || list[0].OrderRolls != 2 {
		t.Fatalf("reorder: %+v", list)
	}
	// A roll already on order counts towards the minimum.
	c.do("POST", "/api/orders", map[string]any{"order_no": "US1", "ordered_at": "2026-12-04", "items": []map[string]any{
		{"product": "PLA Basic", "name": "Green", "code": "A00-G1", "qty": 1, "unit_cost_cents": 1999},
	}}, nil)
	c.do("GET", "/api/reorder", nil, &list)
	if list[0].IncomingRolls != 1 || list[0].ShortG != 500 || list[0].OrderRolls != 1 {
		t.Errorf("with one incoming: %+v", list[0])
	}
	// Used 200 g: a fifth of a 20.00 roll.
	c.scanMode(uidA, 1050, map[string]any{"variant_id": "A00-G1"})
	var months []UsageMonth
	c.do("GET", "/api/usage", nil, &months)
	if len(months) != 1 || months[0].Month != time.Now().UTC().Format("2006-01") || months[0].Grams != 200 || months[0].CostCents != 400 ||
		len(months[0].Filaments) != 1 || months[0].Filaments[0].Detail != "PLA Basic" {
		t.Errorf("usage: %+v", months)
	}
	// The minimum survives the stock running out, and 0 removes it.
	c.do("PATCH", "/api/spools/"+itoa(a.Spool.ID), map[string]any{"archived": true}, nil)
	c.do("GET", "/api/reorder", nil, &list)
	if len(list) != 1 || list[0].StockG != 0 || list[0].MinG != 2500 {
		t.Errorf("after stock ran out: %+v", list)
	}
	c.do("PUT", "/api/minimums", map[string]any{"detail": "PLA Basic", "color_hex": a.Spool.ColorHex, "min_g": 0}, &list)
	if len(list) != 0 {
		t.Errorf("after removing the minimum: %+v", list)
	}
}

func TestDrying(t *testing.T) {
	for _, tc := range []struct {
		material, detail, class string
	}{
		{"PETG", "PETG HF", "PETG"}, {"PLA", "PLA Basic", "PLA and others"}, {"PLA", "PLA-CF", "PLA and others"},
		{"PA6-CF", "", "nylon, PVA"}, {"PA", "PAHT-CF", "nylon, PVA"}, {"TPU", "TPU for AMS", "TPU, PC"},
		{"PC", "PC FR", "TPU, PC"}, {"PCTG", "", "PLA and others"}, {"ABS", "ABS-GF", "ABS, ASA"}, {"", "", "PLA and others"},
	} {
		if got := dampClassOf(tc.material, tc.detail).Name; got != tc.class {
			t.Errorf("%s / %s: class %q, want %q", tc.material, tc.detail, got, tc.class)
		}
	}
	// PETG gains nothing at 20% humidity or below, and as in room air at 50%.
	for h, want := range map[float64]float64{10: 0, 20: 0, 35: 0.5, 50: 1, 95: 2} {
		if got := dampPETG.rate(h); got != want {
			t.Errorf("PETG at %v%%: rate %v, want %v", h, got, want)
		}
	}
	c := newClient(t)
	a := c.sim(uidA, 1250)
	if a.Spool.OpenedAt == nil {
		t.Errorf("an unwrapped roll has no opened date")
	}
	var sp Spool
	c.do("PATCH", "/api/spools/"+itoa(a.Spool.ID), map[string]any{"dried": true}, &sp)
	if sp.DriedAt == nil {
		t.Errorf("dried date not set")
	}
}

// A roll's moisture count runs in room air, stops in a bag, runs by the
// humidity in the printer's filament unit, and is cleared by drying.
func TestMoisture(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store, "", "test")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { ts.Close(); store.Close() })
	c := client{t, ts.URL}
	var res ScanResult
	c.do("POST", "/api/sim/scan", map[string]any{"tray_uid": uidA, "material": "PETG", "detail": "PETG HF", "nominal_g": 1000, "gross_g": 1250}, &res)
	id := res.Spool.ID
	roll := func() Spool {
		t.Helper()
		var sp Spool
		c.do("PATCH", "/api/spools/"+itoa(id), map[string]any{}, &sp)
		return sp
	}
	at := time.Now()
	step := func(days float64, zones ...PrinterZone) Spool {
		t.Helper()
		at = at.Add(time.Duration(days * 24 * float64(time.Hour)))
		if err := srv.dampStep(at, zones); err != nil {
			t.Fatal(err)
		}
		return roll()
	}
	near := func(got, want float64) bool { return got > want-0.5 && got < want+0.5 }
	if sp := roll(); sp.DampClass != "PETG" || sp.DampPct == nil || *sp.DampPct != 0 {
		t.Fatalf("new roll: class %q, %v", sp.DampClass, sp.DampPct)
	}
	step(0) // first look
	// Twenty days on an open rack.
	if sp := step(20); !near(sp.DampH, 480) || sp.NeedsDry || *sp.DampPct != 66 {
		t.Errorf("20 days open: %v h, %d%%, due %v", sp.DampH, *sp.DampPct, sp.NeedsDry)
	}
	// A year in a vacuum bag adds nothing.
	c.do("PATCH", "/api/spools/"+itoa(id), map[string]any{"state_id": stateID(t, c, "Partial spool, aftermarket bag")}, nil)
	if sp := step(365); !sp.KeptDry || !near(sp.DampH, 480) || sp.DampRate != 0 {
		t.Errorf("a year in a bag: kept dry %v, %v h, rate %v", sp.KeptDry, sp.DampH, sp.DampRate)
	}
	// In the printer the bag is off: ten days at 35%% counts as five.
	if _, err := srv.applyTrays(map[string]string{strings.ToUpper(uidA): "AMS 1 / Slot 2"}, nil); err != nil {
		t.Fatal(err)
	}
	pct := func(v float64) *float64 { return &v }
	zone := PrinterZone{Slots: []string{"AMS 1 / Slot 1", "AMS 1 / Slot 2"}, HumidityPct: pct(35)}
	step(0, zone)
	if sp := step(10, zone); !near(sp.DampH, 600) || sp.DampRate != 0.5 {
		t.Errorf("10 days at 35%%: %v h, rate %v", sp.DampH, sp.DampRate)
	}
	// Ten days at 18%% adds nothing; ten more at 50%% tip it over 30 days.
	zone.HumidityPct = pct(18)
	step(0, zone)
	if sp := step(10, zone); !near(sp.DampH, 600) || sp.NeedsDry {
		t.Errorf("10 days at 18%%: %v h, due %v", sp.DampH, sp.NeedsDry)
	}
	zone.HumidityPct = pct(50)
	step(0, zone)
	if sp := step(10, zone); !near(sp.DampH, 840) || !sp.NeedsDry {
		t.Errorf("10 more at 50%%: %v h, due %v", sp.DampH, sp.NeedsDry)
	}
	// With no reading for its slot it counts as room air.
	if sp := step(1); !near(sp.DampH, 864) {
		t.Errorf("no reading: %v h", sp.DampH)
	}
	// A drying run in the unit: half the tag's eight hours clears half
	// the count, the rest clears it and marks the roll dried.
	zone.Drying = true
	step(0, zone)
	for i := 0; i < 8; i++ {
		step(0.5/24, zone)
	}
	if sp := roll(); !near(sp.DampH, 360) || sp.DriedAt != nil {
		t.Errorf("half a drying run: %v h, dried %v", sp.DampH, sp.DriedAt)
	}
	for i := 0; i < 8; i++ {
		step(0.5/24, zone)
	}
	if sp := roll(); sp.DampH != 0 || sp.DriedAt == nil || sp.NeedsDry {
		t.Errorf("a full drying run: %v h, dried %v, due %v", sp.DampH, sp.DriedAt, sp.NeedsDry)
	}
	// Out of the printer and uncovered in a room at 30%%, PETG counts at
	// a third of the speed; at 20%% it gains nothing.
	if _, err := srv.applyTrays(map[string]string{}, map[string]string{"AMS 1 / Slot 2": "empty"}); err != nil {
		t.Fatal(err)
	}
	c.do("PATCH", "/api/spools/"+itoa(id), map[string]any{"state_id": stateID(t, c, "Partial spool, no cover")}, nil)
	c.do("PUT", "/api/settings", map[string]any{"room_pct": 30}, nil)
	step(0)
	if sp := step(3); sp.InPrinter || !near(sp.DampH, 24) {
		t.Errorf("3 days in a 30%% room: in printer %v, %v h", sp.InPrinter, sp.DampH)
	}
	c.do("PUT", "/api/settings", map[string]any{"room_pct": 20}, nil)
	step(0)
	if sp := step(30); !near(sp.DampH, 24) {
		t.Errorf("30 days in a 20%% room: %v h", sp.DampH)
	}
	// Marking it dried by hand clears the count too.
	zone.Drying = false
	step(5)
	c.do("PATCH", "/api/spools/"+itoa(id), map[string]any{"dried": true}, nil)
	if sp := roll(); sp.DampH != 0 {
		t.Errorf("dried by hand: %v h", sp.DampH)
	}
}

func TestBackup(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.DailyBackup(); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "backups", "filament-*.db"))
	if len(files) != 1 {
		t.Fatalf("backups: %v", files)
	}
	b, _ := os.ReadFile(files[0])
	if !strings.HasPrefix(string(b), "SQLite format 3") {
		t.Errorf("backup is not a database")
	}
	// The copy opens and has the tables.
	copyDB, err := Open(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if st, err := copyDB.States(); err != nil || len(st) != 6 {
		t.Errorf("states in the copy: %v %d", err, len(st))
	}
	copyDB.Close()
	// The download is the same thing.
	rec := httptest.NewRecorder()
	New(store, "", "test").Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/backup", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "SQLite format 3") {
		t.Errorf("download: status %d", rec.Code)
	}
}

func TestPrinterTrays(t *testing.T) {
	// A full report, then one where slot 2 has been emptied and only
	// changed slots are listed.
	read := func(js string, into map[string]string) {
		var v any
		if err := json.Unmarshal([]byte(js), &v); err != nil {
			t.Fatal(err)
		}
		readTrays(v, into)
	}
	slots := map[string]string{}
	read(`{"print":{"ams":{"ams":[{"id":"0","tray":[
		{"id":"0","tray_uuid":"000000000000000000000000000000A1","tray_type":"PLA"},
		{"id":"1","tray_uuid":"00000000000000000000000000000000","tray_type":"PETG"},
		{"id":"8","tray_uuid":"000000000000000000000000000000B2"}]}]},
		"vt_tray":{"id":"254","tray_uuid":"00000000000000000000000000000000"}}}`, slots)
	if slots["0/0"] != "000000000000000000000000000000A1" || slots["0/8"] != "000000000000000000000000000000B2" || !blankUID(slots["0/1"]) || len(slots) != 4 {
		t.Fatalf("slots: %v", slots)
	}
	read(`{"print":{"ams":{"ams":[{"id":"0","tray":[{"id":"0"},{"id":"1","remain":40}]}]}}}`, slots)
	if slots["0/0"] != "" || len(slots) != 4 {
		t.Errorf("after an emptied slot: %v", slots)
	}
	if slotName("0", "8") != "AMS 1 / Slot 9" || slotName("128", "0") != "AMS HT 1" || slotName("ext", "254") != "External spool" {
		t.Errorf("slot names: %q %q", slotName("0", "8"), slotName("128", "0"))
	}

	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := New(store, "", "test")
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	c := client{t, ts.URL}
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "spool", "rows": 1, "slots_per_row": 3}, nil)
	a := c.sim(uidA, 1250)
	loc := func() string {
		sp, _ := store.Spool(a.Spool.ID)
		return sp.Location
	}
	// Loaded into the printer: checked out, with the slot it is in.
	loaded := map[string]string{strings.ToUpper(uidA): "AMS 1 / Slot 1"}
	trays, err := srv.applyTrays(loaded, nil)
	if err != nil || len(trays) != 1 || trays[0].SpoolID != a.Spool.ID || loc() != "In the printer / AMS 1 / Slot 1" {
		t.Fatalf("loaded: %v %+v %q", err, trays, loc())
	}
	// Scanned back at the station while the printer still lists it: the
	// rack wins, and the unchanged report does not take it out again.
	c.sim(uidA, 1100)
	srv.applyTrays(loaded, nil)
	if loc() != "Rack 1 / Row 1 / Slot 1" {
		t.Errorf("after return with a stale report: %q", loc())
	}
	// Loaded again in another slot, then removed.
	srv.applyTrays(map[string]string{strings.ToUpper(uidA): "AMS 1 / Slot 4"}, nil)
	if loc() != "In the printer / AMS 1 / Slot 4" {
		t.Errorf("reloaded: %q", loc())
	}
	srv.applyTrays(map[string]string{}, nil)
	if loc() != "" {
		t.Errorf("removed from the printer: %q", loc())
	}
	// Loaded again; then the printer loses sight of its tag but still shows
	// a roll in the slot: it stays. When the slot empties, it leaves.
	srv.applyTrays(map[string]string{strings.ToUpper(uidA): "AMS 1 / Slot 1"}, nil)
	srv.applyTrays(map[string]string{}, map[string]string{"AMS 1 / Slot 1": "unread"})
	if loc() != "In the printer / AMS 1 / Slot 1" {
		t.Errorf("tag unread: %q", loc())
	}
	srv.applyTrays(map[string]string{}, map[string]string{"AMS 1 / Slot 1": "empty"})
	if loc() != "" {
		t.Errorf("slot emptied: %q", loc())
	}
	// Put in a slot by hand, as for a roll the printer cannot identify.
	c.do("PATCH", fmt.Sprintf("/api/spools/%d", a.Spool.ID), map[string]any{"in_printer": true, "printer_slot": "AMS 1 / Slot 2"}, nil)
	srv.applyTrays(map[string]string{}, map[string]string{"AMS 1 / Slot 2": "unread"})
	if loc() != "In the printer / AMS 1 / Slot 2" {
		t.Errorf("placed by hand: %q", loc())
	}
	srv.applyTrays(map[string]string{}, map[string]string{"AMS 1 / Slot 2": "empty"})
	if loc() != "" {
		t.Errorf("placed by hand, slot emptied: %q", loc())
	}
}

func TestKiosk(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "spool", "rows": 1, "slots_per_row": 3}, nil)
	c.do("POST", "/api/orders", map[string]any{"order_no": "US1", "ordered_at": "2026-12-04", "items": []map[string]any{
		{"product": "PLA Matte", "name": "Charcoal", "code": "A01-K1", "qty": 2, "unit_cost_cents": 1295},
		{"product": "Mystery Box", "box": true, "qty": 0, "box_cost_cents": 4000},
	}}, nil)
	var k Kiosk
	c.do("GET", "/api/station/kiosk", nil, &k)
	if k.Scan != nil || k.Waiting != 2 || k.OpenBoxes != 1 || len(k.States) != 6 || k.Mode != "" {
		t.Fatalf("idle kiosk: %+v", k)
	}
	// A mode set on the kiosk applies to a station that names none.
	if code := c.do("PUT", "/api/station/mode", map[string]any{"mode": "bogus"}, nil); code != 400 {
		t.Errorf("bad mode: status %d", code)
	}
	c.do("PUT", "/api/station/mode", map[string]any{"mode": "checkout"}, nil)
	a := c.sim(uidA, 1250)
	if a.Location != "In the printer" {
		t.Errorf("scan in the kiosk's mode: %q", a.Location)
	}
	// The station's own mode wins.
	if b := c.scanMode(uidB, 1250, map[string]any{"mode": "receive"}); b.Location != "Rack 1 / Row 1 / Slot 1" {
		t.Errorf("station mode over kiosk mode: %q", b.Location)
	}
	// The kiosk shows the roll as it is now, not as it was when scanned.
	c.do("PUT", "/api/station/mode", map[string]any{"mode": ""}, nil)
	c.do("PATCH", "/api/spools/"+itoa(a.Spool.ID), map[string]any{"in_printer": false}, nil)
	c.sim(uidA, 0)
	c.do("PATCH", "/api/spools/"+itoa(a.Spool.ID), map[string]any{"in_printer": true}, nil)
	c.do("GET", "/api/station/kiosk", nil, &k)
	if k.Scan == nil || k.Scan.Location != "In the printer" || k.InPrinter != 1 || k.Mode != "" {
		t.Errorf("kiosk after a change: %+v", k.Scan)
	}
}

func TestColorNames(t *testing.T) {
	for hex, want := range map[string]string{"3b3b3bff": "Dark Gray", "101010ff": "Black", "808080ff": "Gray", "e8f4ffff": "White",
		"c8c8c8ff": "Silver", "00ae42ff": "Green", "14503cff": "Dark Green", "1f4fbfff": "Blue", "ffffff00": "Clear"} {
		if got := ColorName(hex); got != want {
			t.Errorf("ColorName(%s) = %q, want %q", hex, got, want)
		}
	}
}

func TestExactMatching(t *testing.T) {
	g := 1250
	charcoal := Spool{ID: 1, Form: "spool", Material: "PLA", Detail: "PLA Matte", VariantID: "A01-K1", ColorHex: "3b3b3bff", NominalG: 1000, GrossG: &g, RemainingG: &g}
	black := Spool{ID: 2, Form: "spool", Material: "PLA", Detail: "PLA Basic", VariantID: "A00-K0", ColorHex: "000000ff", NominalG: 1000, GrossG: &g, RemainingG: &g}
	kit := &KitRef{KitFilament: makerworld.KitFilament{Code: "A00-K0"}}

	// Close matching: a similar colour of the same material covers it.
	if r := planRequirement("PLA", "000000", 200, kit, []Spool{charcoal}, false); r.Status != "yes" || r.ShortG != 0 || len(r.Matches) != 1 {
		t.Errorf("close: %s short %d, %d matches", r.Status, r.ShortG, len(r.Matches))
	}
	// Exact matching: it does not, but it is offered as a near miss.
	r := planRequirement("PLA", "000000", 200, kit, []Spool{charcoal}, true)
	if r.Status != "missing" || r.ShortG != 200 || len(r.Matches) != 0 || len(r.Near) != 1 || r.Near[0].Detail != "PLA Matte" {
		t.Errorf("exact, near miss only: %s short %d, %+v", r.Status, r.ShortG, r.Near)
	}
	// The kit's own filament counts either way.
	if r := planRequirement("PLA", "000000", 200, kit, []Spool{charcoal, black}, true); r.Status != "yes" || r.Matches[0].Closeness != "exact" || len(r.Near) != 1 {
		t.Errorf("exact with the real roll: %s %+v", r.Status, r.Matches)
	}
	// With no named filament, exact still accepts a close colour, not a similar one.
	if r := planRequirement("PLA", "020202", 200, nil, []Spool{black, charcoal}, true); r.Status != "yes" || len(r.Matches) != 1 || len(r.Near) != 1 {
		t.Errorf("exact without a kit: %s %d matches %d near", r.Status, len(r.Matches), len(r.Near))
	}
}

func TestAssign(t *testing.T) {
	// Row 0 would take column 0 on its own, but the best total gives it column 1.
	got := assign([][]float64{{1, 2, 9}, {1, 9, 9}, {9, 9, 1}})
	if got[0] != 1 || got[1] != 0 || got[2] != 2 {
		t.Errorf("assign: %v", got)
	}
}

// A kit and a profile with more than eight filaments are still tied together.
func TestPairLargeKit(t *testing.T) {
	names := []string{"Black", "Jade White", "Red", "Orange", "Yellow", "Mistletoe Green", "Blue", "Purple", "Pink", "Cocoa Brown"}
	hexes := []string{"0d0d0d", "ffffff", "d21e1e", "ff6a13", "f5d21e", "2a9a3c", "2850e0", "7832aa", "fa96be", "7f4a2c", "66ffcc"}
	var kits []makerworld.KitFilament
	for i, n := range names {
		kits = append(kits, makerworld.KitFilament{Product: "PLA Basic", Name: n, Code: fmt.Sprintf("A00-X%d", i)})
	}
	var keys []reqKey
	for _, h := range hexes {
		keys = append(keys, reqKey{"PLA", h})
	}
	pairs := pairKit(keys, kits, nil)
	if len(pairs) != len(names) {
		t.Fatalf("paired %d of %d kit filaments: %+v", len(pairs), len(names), pairs)
	}
	for j, name := range names {
		if pairs[j].Name != name {
			t.Errorf("colour #%s tied to %q, want %q", hexes[j], pairs[j].Name, name)
		}
	}
	if _, ok := pairs[10]; ok {
		t.Errorf("the colour no kit filament is near was tied to one")
	}
}

func TestModelCost(t *testing.T) {
	g, cost := 1250, 2000
	black := Spool{ID: 2, Form: "spool", Material: "PLA", Detail: "PLA Basic", VariantID: "A00-K0", ColorHex: "000000ff", NominalG: 1000,
		GrossG: &g, RemainingG: &g, CostCents: &cost}
	kit := &KitRef{KitFilament: makerworld.KitFilament{Code: "A00-K0"}}
	// From a roll in stock: 250 g of a 20.00 roll.
	r := planRequirement("PLA", "000000", 250, kit, []Spool{black}, true)
	if r.CostCents == nil || *r.CostCents != 500 || r.CostFrom != "stock" {
		t.Errorf("stock cost: %v %q", r.CostCents, r.CostFrom)
	}
	// Nothing in stock: priced from the roll on order, which also covers it.
	r = planRequirement("PLA", "000000", 250, kit, nil, true)
	addIncoming(&r, []Order{{OrderNo: "T1", Items: []OrderItem{{Product: "PLA Basic", Name: "Black", Code: "A00-K0", NominalG: 1000, UnitCostCents: 1200, Qty: 1, Pending: 1}}}})
	if r.CostCents == nil || *r.CostCents != 300 || r.CostFrom != "order" || r.Status != "incoming" || r.Incoming[0].UnitCostCents != 1200 {
		t.Errorf("order cost: %v %q %s", r.CostCents, r.CostFrom, r.Status)
	}
	// No price anywhere: no cost.
	black.CostCents = nil
	if r := planRequirement("PLA", "000000", 250, kit, []Spool{black}, true); r.CostCents != nil {
		t.Errorf("unpriced roll gave a cost: %d", *r.CostCents)
	}
}

// A gift's zero cost is a price; an item with no price entered is not.
func TestGiftCost(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "any", "rows": 1, "slots_per_row": 4}, nil)
	var orders []Order
	c.do("POST", "/api/orders", map[string]any{"order_no": "US1", "ordered_at": "2026-12-04", "items": []map[string]any{
		{"product": "PETG Matte", "name": "Avocado Green (gift)", "code": "G03-G01", "form": "spool", "qty": 1, "unit_cost_cents": 0, "gift": true},
		{"product": "PLA Basic", "name": "Black", "code": "A00-K0", "qty": 1, "unit_cost_cents": 0},
	}}, &orders)
	if !orders[0].Items[0].Gift || orders[0].Items[1].Gift {
		t.Fatalf("gift flags: %+v", orders[0].Items)
	}
	gift := c.scanMode(uidA, 1250, map[string]any{"detail": "PETG Matte", "variant_id": "G03-G01", "mode": "receive"})
	if gift.Spool.CostCents == nil || *gift.Spool.CostCents != 0 || gift.Spool.ColorName != "Avocado Green" {
		t.Errorf("gift roll: cost %v, name %q", gift.Spool.CostCents, gift.Spool.ColorName)
	}
	unknown := c.scanMode(uidB, 1250, map[string]any{"variant_id": "A00-K0", "mode": "receive"})
	if unknown.Spool.CostCents != nil {
		t.Errorf("roll with no price entered got a cost of %d", *unknown.Spool.CostCents)
	}
	// A gift on order prices a model's filament at nothing.
	kit := &KitRef{KitFilament: makerworld.KitFilament{Code: "G03-G01"}}
	r := planRequirement("PETG", "5a7d3c", 100, kit, nil, true)
	addIncoming(&r, []Order{{Items: []OrderItem{{Product: "PETG Matte", Code: "G03-G01", NominalG: 1000, Qty: 1, Pending: 1, Gift: true}}}})
	if r.CostCents == nil || *r.CostCents != 0 || r.CostFrom != "order" {
		t.Errorf("gift on order: %v %q", r.CostCents, r.CostFrom)
	}
}

func TestMergeInto(t *testing.T) {
	dst := map[string]any{"print": map[string]any{"a": 1.0, "ams": map[string]any{"x": 1.0}}}
	mergeInto(dst, map[string]any{"print": map[string]any{"b": 2.0, "ams": map[string]any{"y": 2.0}}})
	p := dst["print"].(map[string]any)
	if p["a"] != 1.0 || p["b"] != 2.0 || len(p["ams"].(map[string]any)) != 2 {
		t.Errorf("merged: %v", dst)
	}
}

// The H3C's report: one unit numbered 32 with nine trays, empty ones
// carrying a state as well as their number.
func TestH3CTrays(t *testing.T) {
	var v any
	json.Unmarshal([]byte(`{"print":{"ams":{"ams":[{"id":"32","tray":[
		{"id":"0","state":443,"print_status":0,"tray_type":"PLA","tray_uuid":"b8e8733dae4240c3835af487eb277519"},
		{"id":"1","print_status":0,"state":160},{"id":"8","print_status":0,"state":160}]}]},
		"vir_slot":[{"id":"255","tray_type":"PLA","tray_uuid":"00000000000000000000000000000000"}]}}`), &v)
	into := map[string]string{}
	readTrays(v, into)
	if len(into) != 3 || into["32/0"] != "B8E8733DAE4240C3835AF487EB277519" || into["32/1"] != "" || into["32/8"] != "" {
		t.Errorf("trays: %v", into)
	}
	if got := slotName("32", "8"); got != "AMS 1 / Slot 9" {
		t.Errorf("slot name: %q", got)
	}
}

func TestAddFromPrinter(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := New(store, "", "test")
	h := srv.Handler()
	call := func(method, path, body string, out any) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		if out != nil {
			json.Unmarshal(rec.Body.Bytes(), out)
		}
		return rec.Code
	}
	call("POST", "/api/orders", `{"order_no":"T1","ordered_at":"2026-12-04","items":[{"product":"PLA Basic","name":"Jade White","code":"A00-W1","qty":1,"unit_cost_cents":1228}]}`, nil)
	srv.printer.report([]byte(`{"print":{"ams":{"ams":[{"id":"32","tray":[
		{"id":"0","state":443,"tray_uuid":"B8E8733DAE4240C3835AF487EB277519","tag_uid":"8AB090C000000100","tray_type":"PLA","tray_sub_brands":"PLA Basic",
		 "tray_id_name":"A00-K0","tray_info_idx":"GFA00","tray_color":"000000FF","cols":["000000FF"],"tray_weight":"1000","tray_diameter":"1.75","remain":100,"total_len":330000,"nozzle_temp_max":"230"},
		{"id":"1","print_status":0,"state":160},
		{"id":"2","state":443,"tray_uuid":"2E5FF34AE62E445CB7DDF735E9EED414","tray_type":"PLA","tray_sub_brands":"PLA Basic","tray_id_name":"A00-W1","tray_color":"FFFFFFFF","tray_weight":"1000","remain":62}]}]}}}`))
	var st PrinterStatus
	call("GET", "/api/printer", "", &st)
	if len(st.Trays) != 2 || st.Trays[0].Filament != "PLA Basic Black" || st.Trays[0].Remain == nil || *st.Trays[0].Remain != 100 || st.Trays[0].SpoolID != 0 {
		t.Fatalf("before: %+v", st.Trays)
	}
	var res struct {
		Added   int           `json:"added"`
		Printer PrinterStatus `json:"printer"`
	}
	if code := call("POST", "/api/printer/add", `{"tray_uid":"B8E8733DAE4240C3835AF487EB277519"}`, &res); code != 200 || res.Added != 1 {
		t.Fatalf("add one: %d %+v", code, res)
	}
	if res.Printer.Trays[0].SpoolID == 0 || res.Printer.Trays[1].SpoolID != 0 {
		t.Errorf("after one: %+v", res.Printer.Trays)
	}
	if code := call("POST", "/api/printer/add", `{}`, &res); code != 200 || res.Added != 1 {
		t.Fatalf("add the rest: %d %+v", code, res)
	}
	if code := call("POST", "/api/printer/add", `{"tray_uid":"00FF"}`, nil); code != 422 {
		t.Errorf("unknown roll: %d", code)
	}
	spools, _ := store.Spools(``)
	if len(spools) != 2 {
		t.Fatalf("%d spools", len(spools))
	}
	for _, sp := range spools {
		if !sp.InPrinter || sp.PrinterSlot == "" || sp.GrossG != nil || sp.Loc != nil || sp.StateID == nil || sp.TrayUID != strings.ToLower(sp.TrayUID) {
			t.Errorf("roll %s: in printer %v slot %q gross %v", sp.VariantID, sp.InPrinter, sp.PrinterSlot, sp.GrossG)
		}
		switch sp.VariantID {
		case "A00-K0":
			if sp.PrinterSlot != "AMS 1 / Slot 1" || sp.TagUID != "8ab090c0" || sp.NominalG != 1000 || sp.LengthM != 330 || sp.CostCents != nil {
				t.Errorf("black: %+v", sp)
			}
		case "A00-W1": // was on order, and is part-used
			if sp.CostCents == nil || *sp.CostCents != 1228 || sp.ColorName != "Jade White" {
				t.Errorf("white: cost %v name %q", sp.CostCents, sp.ColorName)
			}
		}
	}
	// Pulled out of the printer: checked in again.
	srv.printer.report([]byte(`{"print":{"ams":{"ams":[{"id":"32","tray":[{"id":"0","print_status":0,"state":160}]}]}}}`))
	spools, _ = store.Spools(``)
	for _, sp := range spools {
		if sp.InPrinter != (sp.VariantID == "A00-W1") {
			t.Errorf("after removal, %s in printer: %v", sp.VariantID, sp.InPrinter)
		}
	}
}

func TestPrintEstimate(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":3612021,"title":"Purge Bin","instances":[{"id":4139770,"profileId":1147749063,"title":"0.2mm",
			"instanceFilaments":[{"type":"PLA","color":"#FFFFFF","usedG":"100"},{"type":"PLA","color":"#000000","usedG":"5"}],
			"extention":{"modelInfo":{"plates":[{"index":1,"filaments":[
				{"id":"1","type":"PLA","color":"#FFFFFF","usedG":"100"},{"id":"3","type":"PLA","color":"#000000","usedG":"5"}]}]}}}]}`))
	}))
	defer upstream.Close()
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := New(store, "", "test")
	srv.mw.BaseURL = upstream.URL
	trays := `"ams":{"ams":[{"id":"32","tray":[
		{"id":"0","tray_uuid":"B8E8733DAE4240C3835AF487EB277519","tray_type":"PLA","tray_sub_brands":"PLA Basic","tray_id_name":"A00-K0","tray_color":"000000FF","tray_weight":"1000"},
		{"id":"1","state":160},
		{"id":"2","tray_uuid":"2E5FF34AE62E445CB7DDF735E9EED414","tray_type":"PLA","tray_sub_brands":"PLA Basic","tray_id_name":"A00-W1","tray_color":"FFFFFFFF","tray_weight":"1000"}]}]}`
	srv.printer.report([]byte(`{"print":{` + trays + `}}`))
	// Only the white roll is in the inventory, bought for 20.00.
	if n, err := srv.addFromPrinter("2E5FF34AE62E445CB7DDF735E9EED414"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	store.Exec(`UPDATE spools SET cost_cents = 2000`)
	running := `{"print":{"gcode_state":"RUNNING","job_id":"1552698039","design_id":"3612021","profile_id":"1147749063","plate_idx":1,
		"subtask_name":"Purge Bin","mapping":[64768,65535,65280],"mc_percent":25}}`
	srv.printer.report([]byte(running))
	srv.printer.report([]byte(`{"print":{"mc_percent":60}}`))
	wait := func(n int) []Print {
		for i := 0; i < 100; i++ {
			if l, _ := store.Prints(); len(l) == n {
				return l
			}
			time.Sleep(20 * time.Millisecond)
		}
		l, _ := store.Prints()
		t.Fatalf("want %d prints, have %d", n, len(l))
		return nil
	}
	if l, _ := store.Prints(); len(l) != 0 {
		t.Fatalf("counted before the end: %+v", l)
	}
	srv.printer.report([]byte(`{"print":{"gcode_state":"FINISH","mc_percent":100,"job_id":"0","design_id":"","profile_id":""}}`))
	l := wait(1)
	p := l[0]
	if p.Name != "Purge Bin" || p.Grams != 105 || len(p.Uses) != 2 || p.CostCents != nil {
		t.Fatalf("print: %+v", p)
	}
	white, black := p.Uses[0], p.Uses[1]
	if white.Slot != "AMS 1 / Slot 3" || white.Grams != 100 || white.SpoolID == nil || white.CostCents == nil || *white.CostCents != 200 || white.Filament != "PLA Basic White" {
		t.Errorf("white: %+v", white)
	}
	if black.Slot != "AMS 1 / Slot 1" || black.Grams != 5 || black.SpoolID != nil {
		t.Errorf("black: %+v", black)
	}
	sp, _ := store.Spool(*white.SpoolID)
	if sp.EstUsedG != 100 || !sp.Estimated || sp.RemainingG == nil || *sp.RemainingG != 900 {
		t.Errorf("roll after the print: est %d remaining %v", sp.EstUsedG, sp.RemainingG)
	}
	// The same end reported again counts nothing more. A local print is
	// recorded with nothing counted.
	srv.printer.report([]byte(`{"print":{"gcode_state":"FINISH"}}`))
	srv.printer.report([]byte(`{"print":{"gcode_state":"RUNNING","job_id":"0","design_id":"","profile_id":"","subtask_name":"Local"}}`))
	srv.printer.report([]byte(`{"print":{"gcode_state":"FINISH"}}`))
	// A failed print counts in proportion.
	srv.printer.report([]byte(`{"print":{"gcode_state":"RUNNING","job_id":"77","design_id":"3612021","profile_id":"1147749063","plate_idx":1,"mapping":[64768,65535,65280]}}`))
	srv.printer.report([]byte(`{"print":{"gcode_state":"FAILED","mc_percent":40}}`))
	l = wait(3)
	if l[0].Percent != 40 || l[0].Grams != 42 || !strings.Contains(l[0].Note, "40%") || l[0].Source != "makerworld" {
		t.Errorf("failed print: %+v", l[0])
	}
	// The local print is on record, waiting for its sliced file.
	if l[1].Name != "Local" || !l[1].Pending || l[1].Grams != 0 {
		t.Errorf("local print: %+v", l[1])
	}
	// Weighing the roll replaces the estimate.
	if err := store.RecordWeight(sp.ID, 1100, false); err != nil {
		t.Fatal(err)
	}
	if sp, _ = store.Spool(sp.ID); sp.EstUsedG != 0 || sp.Estimated || *sp.RemainingG != 1100-sp.TareG {
		t.Errorf("after weighing: est %d remaining %d", sp.EstUsedG, *sp.RemainingG)
	}
	if slotKey(0x0102, nil) != "1/2" || slotKey(0xffff, nil) != "" || slotKey(0xf900, map[string]string{"32/0": ""}) != "32/6" {
		t.Errorf("slot keys: %q %q", slotKey(0x0102, nil), slotKey(0xf900, map[string]string{"32/0": ""}))
	}
}

func TestReadSliceInfo(t *testing.T) {
	plates, err := readSliceInfo(strings.NewReader(`<?xml version="1.0" encoding="UTF-8"?>
<config><header><header_item key="X-BBL-Client-Type" value="slicer"/></header>
<plate><metadata key="index" value="1"/><metadata key="weight" value="105.20"/>
<object identify_id="1" name="bin" skipped="false"/>
<filament id="1" tray_info_idx="GFA00" type="PLA" color="#FFFFFF" used_m="32.93" used_g="100.13" />
<filament id="3" tray_info_idx="GFA00" type="PLA" color="#000000FF" used_m="1.53" used_g="5.07" />
</plate></config>`))
	if err != nil || len(plates) != 1 || plates[0].Index != 1 || plates[0].WeightG != 105.2 || len(plates[0].Filaments) != 2 {
		t.Fatalf("%v %+v", err, plates)
	}
	if f := plates[0].Filaments[1]; f.Slot != 3 || f.ColorHex != "000000" || f.UsedG != 5.07 || f.Type != "PLA" {
		t.Errorf("filament: %+v", f)
	}
}

// slicedFile builds a sliced project holding the given slice info.
func slicedFile(t *testing.T, info string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if info != "" {
		f, _ := zw.Create("Metadata/slice_info.config")
		f.Write([]byte(info))
	}
	zw.Close()
	return buf.Bytes()
}

func TestSliceUpload(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := New(store, "", "test")
	h := srv.Handler()
	do := func(method, path string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, bytes.NewReader(body)))
		return w
	}
	srv.printer.report([]byte(`{"print":{"ams":{"ams":[{"id":"32","tray":[
		{"id":"0","tray_uuid":"B8E8733DAE4240C3835AF487EB277519","tray_type":"PLA","tray_sub_brands":"PLA Basic","tray_id_name":"A00-K0","tray_color":"000000FF","tray_weight":"1000"},
		{"id":"1","state":160},
		{"id":"2","tray_uuid":"2E5FF34AE62E445CB7DDF735E9EED414","tray_type":"PLA","tray_sub_brands":"PLA Basic","tray_id_name":"A00-W1","tray_color":"FFFFFFFF","tray_weight":"1000"}]}]}}}`))
	if n, err := srv.addFromPrinter(""); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	store.Exec(`UPDATE spools SET cost_cents = 2000`)
	wait := func(n int) []Print {
		t.Helper()
		for i := 0; i < 100; i++ {
			if l, _ := store.Prints(); len(l) == n {
				return l
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("want %d prints", n)
		return nil
	}
	// A local print ends before its file is uploaded: on record, uncounted.
	srv.printer.report([]byte(`{"print":{"gcode_state":"RUNNING","job_id":"0","plate_idx":1,"subtask_name":"Box Lid","mapping":[65280,65535,64768]}}`))
	srv.printer.report([]byte(`{"print":{"gcode_state":"FINISH"}}`))
	if l := wait(1); !l[0].Pending {
		t.Fatalf("print: %+v", l[0])
	}
	// Not a sliced file, and a project that was never sliced.
	if w := do("POST", "/api/slices?name=x.3mf", []byte("hello")); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("junk: %d %s", w.Code, w.Body)
	}
	if w := do("POST", "/api/slices?name=x.3mf", slicedFile(t, `<config><plate><metadata key="index" value="1"/></plate></config>`)); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("unsliced: %d %s", w.Code, w.Body)
	}
	file := slicedFile(t, `<config><plate><metadata key="index" value="1"/>
		<filament id="1" type="PLA" color="#000000" used_m="10" used_g="30.4"/>
		<filament id="3" type="PLA" color="#FEFEFE" used_m="3" used_g="9.6"/></plate></config>`)
	w := do("POST", "/api/slices?name="+url.QueryEscape("Box Lid_plate_1.gcode.3mf"), file)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applied":1`) {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	l := wait(1)
	p := l[0]
	if p.Pending || p.Source != "slice" || p.Grams != 40 || len(p.Uses) != 2 || p.CostCents == nil || *p.CostCents != 80 {
		t.Fatalf("counted print: %+v", p)
	}
	if p.Uses[0].Slot != "AMS 1 / Slot 1" || p.Uses[0].Grams != 30 || p.Uses[1].Slot != "AMS 1 / Slot 3" || p.Uses[1].Grams != 10 {
		t.Errorf("uses: %+v", p.Uses)
	}
	// Printed again: counted from the stored file as it ends.
	srv.printer.report([]byte(`{"print":{"gcode_state":"RUNNING","job_id":"0","plate_idx":1,"subtask_name":"Box Lid","mapping":[65280,65535,64768]}}`))
	srv.printer.report([]byte(`{"print":{"gcode_state":"FAILED","mc_percent":50}}`))
	l = wait(2)
	if l[0].Source != "slice" || l[0].Grams != 20 {
		t.Errorf("reprint: %+v", l[0])
	}
	// The stored file lists with the rolls in the printer suggested.
	var slices []Slice
	json.Unmarshal(do("GET", "/api/slices", nil).Body.Bytes(), &slices)
	if len(slices) != 1 || len(slices[0].Plates) != 1 {
		t.Fatalf("slices: %+v", slices)
	}
	fils := slices[0].Plates[0].Filaments
	if fils[0].SuggestSpoolID == nil || fils[1].SuggestSpoolID == nil || *fils[0].SuggestSpoolID == *fils[1].SuggestSpoolID {
		t.Fatalf("suggestions: %+v", fils)
	}
	// Recorded by hand, with one roll named and one left out.
	body := fmt.Sprintf(`{"plate":1,"rolls":{"1":%d}}`, *fils[0].SuggestSpoolID)
	if w := do("POST", fmt.Sprintf("/api/slices/%d/record", slices[0].ID), []byte(body)); w.Code != http.StatusNoContent {
		t.Fatalf("record: %d %s", w.Code, w.Body)
	}
	l = wait(3)
	if l[0].Grams != 40 || l[0].Uses[0].SpoolID == nil || l[0].Uses[1].SpoolID != nil || l[0].CostCents != nil {
		t.Errorf("by hand: %+v", l[0])
	}
	black, _ := store.Spool(*fils[0].SuggestSpoolID)
	if black.EstUsedG != 30+15+30 {
		t.Errorf("black roll estimate: %d", black.EstUsedG)
	}
	// Deleting a print gives its grams back.
	if w := do("DELETE", fmt.Sprintf("/api/prints/%d", l[0].ID), nil); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	black, _ = store.Spool(black.ID)
	if l := wait(2); black.EstUsedG != 45 || len(l) != 2 {
		t.Errorf("after delete: est %d", black.EstUsedG)
	}
}

func TestPrinterNow(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := New(store, "", "test")
	srv.printer.report([]byte(`{"print":{"gcode_state":"RUNNING","subtask_name":"box","mc_percent":75,"mc_remaining_time":32,"layer_num":76,"total_layer_num":116,
		"nozzle_temper":199,"nozzle_target_temper":199,"bed_temper":70,"bed_target_temper":70,"spd_lvl":2,"wifi_signal":"-52dBm","nozzle_diameter":"0.4",
		"hms":[{"attr":50336000,"code":131074}],"ipcam":{"rtsp_url":"disable"},
		"device":{"ctc":{"info":{"temp":37}},"extruder":{"info":[{"snow":64256}]},"storage":[{"name":"usb","total":"30044160","used":"1929856"}]},
		"ams":{"ams":[{"id":"32","zone_info":[{"humidity_raw":"28","temp":"33.0","zone_slots":[5,7],"dry_time":0}],"tray":[
		{"id":"4","tray_uuid":"B8E8733DAE4240C3835AF487EB277519","tray_type":"PLA","tray_color":"000000FF"}]}]}}}`))
	srv.printer.mu.Lock()
	n := srv.printer.now()
	srv.printer.mu.Unlock()
	if n.State != "RUNNING" || n.Percent != 75 || n.Layers != 116 || *n.NozzleC != 199 || *n.ChamberC != 37 || n.Speed != "Standard" || n.ActiveSlot != "AMS 1 / Slot 5" {
		t.Errorf("now: %+v", n)
	}
	if len(n.Errors) != 1 || n.Errors[0] != "HMS_0300_1100_0002_0002" {
		t.Errorf("errors: %v", n.Errors)
	}
	if len(n.Zones) != 1 || *n.Zones[0].HumidityPct != 28 || len(n.Zones[0].Slots) != 2 || n.Zones[0].Slots[1] != "AMS 1 / Slot 8" || !strings.Contains(n.Storage, "28.7 GB") {
		t.Errorf("zones %+v storage %q", n.Zones, n.Storage)
	}
}

// The H3C counts the grams left per slot in vir_slot, numbered down from
// 255; a print is charged by how far those fell.
func TestPrinterCount(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := New(store, "", "test")
	vir := func(black, blue int) string {
		return fmt.Sprintf(`"vir_slot":[{"id":"251","remain":%d,"remain_g":%d},{"id":"254","remain":-1,"remain_g":-1},{"id":"255","remain":%d,"remain_g":%d}]`, blue/10, blue, black/10, black)
	}
	srv.printer.report([]byte(`{"print":{` + vir(965, 1000) + `,"ams":{"ams":[{"id":"32","tray":[
		{"id":"0","tray_uuid":"B8E8733DAE4240C3835AF487EB277519","tray_type":"PLA","tray_sub_brands":"PLA Basic","tray_id_name":"A00-K0","tray_color":"000000FF","tray_weight":"1000","remain":100},
		{"id":"4","tray_uuid":"2E5FF34AE62E445CB7DDF735E9EED414","tray_type":"PETG","tray_sub_brands":"PETG HF","tray_id_name":"G00-B00","tray_color":"001489FF","tray_weight":"1000","remain":100}]}]}}}`))
	if n, err := srv.addFromPrinter("2E5FF34AE62E445CB7DDF735E9EED414"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	srv.printer.refresh()
	srv.printer.mu.Lock()
	trays := srv.printer.status.Trays
	srv.printer.mu.Unlock()
	if len(trays) != 2 || trays[0].RemainG == nil || *trays[0].RemainG != 965 || *trays[0].Remain != 96 || *trays[1].RemainG != 1000 {
		t.Fatalf("trays: %+v", trays)
	}
	srv.printer.report([]byte(`{"print":{"gcode_state":"RUNNING","job_id":"9","subtask_name":"box","mapping":[64256]}}`))
	srv.printer.report([]byte(`{"print":{` + vir(965, 960) + `}}`))
	srv.printer.report([]byte(`{"print":{"gcode_state":"FINISH",` + vir(965, 931) + `}}`))
	var l []Print
	for i := 0; i < 100 && len(l) == 0; i++ {
		time.Sleep(20 * time.Millisecond)
		l, _ = store.Prints()
	}
	if len(l) != 1 || l[0].Source != "printer" || l[0].Grams != 69 || len(l[0].Uses) != 1 || l[0].Uses[0].Slot != "AMS 1 / Slot 5" || l[0].Uses[0].SpoolID == nil {
		t.Fatalf("prints: %+v", l)
	}
	if sp, _ := store.Spool(*l[0].Uses[0].SpoolID); sp.EstUsedG != 69 {
		t.Errorf("roll estimate: %d", sp.EstUsedG)
	}
}

func TestNextJPEG(t *testing.T) {
	a := []byte{0xff, 0xd8, 1, 2, 0xd9, 3, 0xff, 0xd9}
	b := []byte{0xff, 0xd8, 9, 0xff, 0xd9}
	r := bufio.NewReader(bytes.NewReader(append(append([]byte{7, 7}, a...), b...)))
	for _, want := range [][]byte{a, b} {
		got, err := nextJPEG(r)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("got % x, %v; want % x", got, err, want)
		}
	}
	if _, err := nextJPEG(r); err == nil {
		t.Error("want the end")
	}
}

// A roll fed through the unit is counted on its tray; a vir_slot entry
// counts only while a nozzle names it as its feed.
func TestSlotCounts(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := New(store, "", "test")
	report := func(green int) {
		srv.printer.report([]byte(fmt.Sprintf(`{"print":{"vir_slot":[{"id":"251","remain":78,"remain_g":782},{"id":"255","remain":96,"remain_g":965}],
			"device":{"nozzle":{"info":[{"id":16,"snow":65280},{"id":0,"snow":8195},{"id":20,"snow":8196},{"id":21,"snow":64255}]}},
			"ams":{"ams":[{"id":"32","tray":[
			{"id":"0","tray_uuid":"B8E8733DAE4240C3835AF487EB277519","tray_type":"PLA","tray_color":"000000FF","tray_weight":"1000","remain":100,"remain_g":1000},
			{"id":"3","tray_uuid":"EB8C6C14D2524311BC7EDD218A6271F9","tray_type":"PETG","tray_color":"BCE194FF","tray_weight":"1000","remain":%d,"remain_g":%d},
			{"id":"4","tray_uuid":"4418C234985F41C6ADCB531B07A23DBF","tray_type":"PLA","tray_color":"0086D6FF","tray_weight":"1000","remain":100,"remain_g":1000}]}]}}}`, green/10, green)))
	}
	report(999)
	srv.printer.mu.Lock()
	got := srv.printer.virRemain()
	srv.printer.mu.Unlock()
	// Slot 1 is fed past the unit, slot 4 through it, and slot 5's old
	// vir_slot figure belongs to a roll that has gone.
	if got["32/0"][0] != 965 || got["32/3"][0] != 999 || got["32/4"][0] != 1000 {
		t.Fatalf("counts: %v", got)
	}
	srv.printer.report([]byte(`{"print":{"gcode_state":"RUNNING","job_id":"12","subtask_name":"test","mapping":[8195]}}`))
	report(981)
	srv.printer.report([]byte(`{"print":{"gcode_state":"FINISH"}}`))
	var l []Print
	for i := 0; i < 100 && len(l) == 0; i++ {
		time.Sleep(20 * time.Millisecond)
		l, _ = store.Prints()
	}
	if len(l) != 1 || l[0].Source != "printer" || l[0].Grams != 18 || l[0].Uses[0].Slot != "AMS 1 / Slot 4" {
		t.Fatalf("prints: %+v", l)
	}
}
