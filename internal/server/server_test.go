package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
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
	ts := httptest.NewServer(New(store, "").Handler())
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
