package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// noticeBox stands in for the service notices are sent to.
type noticeBox struct {
	mu  sync.Mutex
	got []string // "title | text"
}

func (b *noticeBox) serve(t *testing.T) string {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.got = append(b.got, r.Header.Get("Title")+" | "+string(body))
		b.mu.Unlock()
	}))
	t.Cleanup(ts.Close)
	return ts.URL + "/topic"
}

// wait gives the notices sent so far, once there are at least n.
func (b *noticeBox) wait(t *testing.T, n int) []string {
	t.Helper()
	for i := 0; i < 100; i++ {
		b.mu.Lock()
		got := append([]string{}, b.got...)
		b.mu.Unlock()
		if len(got) >= n {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("waited for %d notices, got %v", n, b.got)
	return nil
}

func TestNotices(t *testing.T) {
	srv, c, done := planServer(t)
	defer done()
	// With no address set a test says so and nothing is sent.
	if code := c.do("POST", "/api/notify/test", nil, nil); code != http.StatusBadGateway {
		t.Errorf("test with no address: %d", code)
	}
	if code := c.do("PUT", "/api/settings", map[string]any{"notify_url": "ntfy.sh/x"}, nil); code != http.StatusBadRequest {
		t.Errorf("an address with no scheme: %d", code)
	}
	var box noticeBox
	c.do("PUT", "/api/settings", map[string]any{"notify_url": box.serve(t)}, nil)
	if code := c.do("POST", "/api/notify/test", nil, nil); code != http.StatusNoContent {
		t.Fatalf("test notice: %d", code)
	}
	if got := box.wait(t, 1); got[0] != "Filament inventory | This is a test notice." {
		t.Errorf("test notice: %q", got[0])
	}

	// Discord takes JSON.
	req, err := noticeRequest("https://discord.com/api/webhooks/1/abc", "Print finished", "a \"b\"")
	body, _ := io.ReadAll(req.Body)
	if err != nil || req.Header.Get("Content-Type") != "application/json" || string(body) != `{"content":"**Print finished**\na \"b\""}` {
		t.Errorf("discord: %v %s", err, body)
	}

	// A print starts whose first plate wants 120 g of green from the roll
	// in slot 2, which has 50 g. The other green roll is on the rack, not
	// loaded, so it does not help.
	job := &printJob{JobID: "j1", Name: "Alchemist_Main_V1", Plate: 1, Mapping: []int{0x0001},
		Slots: map[string]string{"0/0": strings.ToUpper(uidC), "0/1": strings.ToUpper(uidB)}}
	short, err := srv.runShort(job)
	if err != nil || len(short) != 1 || short[0] != "PLA Basic Green in AMS 1 / Slot 2: needs 120 g, has 50 g" {
		t.Fatalf("short: %v %q", err, short)
	}
	srv.printer.mu.Lock()
	srv.printer.job = job
	srv.printer.status.Connected = true
	srv.printer.state = map[string]any{"print": map[string]any{"gcode_state": "RUNNING", "subtask_name": job.Name, "mc_percent": 12.0, "mc_remaining_time": 95.0}}
	srv.printer.mu.Unlock()
	srv.checkJob(job)
	if got := box.wait(t, 2); got[1] != "Filament will run out | Alchemist_Main_V1\n"+short[0] {
		t.Errorf("run-out notice: %q", got[1])
	}
	// The kiosk shows the print and the warning.
	var k Kiosk
	c.do("GET", "/api/station/kiosk", nil, &k)
	if k.Print == nil || k.Print.Percent != 12 || k.Print.RemainingMin != 95 || len(k.Print.Short) != 1 {
		t.Errorf("kiosk print: %+v", k.Print)
	}
	// Plate 2 takes 30 g of green and 64 g of black: both rolls have that.
	job.Plate, job.Mapping = 2, []int{0x0001, 0x0000, 0xffff}
	if short, err := srv.runShort(job); err != nil || len(short) != 0 {
		t.Errorf("plate 2: %v %q", err, short)
	}
	// A second green roll in the printer covers the first.
	if _, err := srv.applyTrays(map[string]string{strings.ToUpper(uidA): "AMS 1 / Slot 3", strings.ToUpper(uidB): "AMS 1 / Slot 2", strings.ToUpper(uidC): "AMS 1 / Slot 1"}, nil); err != nil {
		t.Fatal(err)
	}
	job.Plate, job.Mapping = 1, []int{0x0001}
	if short, err := srv.runShort(job); err != nil || len(short) != 0 {
		t.Errorf("with a spare roll loaded: %v %q", err, short)
	}

	// A filament unit climbing to the level set is said once.
	pct := func(v float64) *float64 { return &v }
	zone := func(h float64) []PrinterZone {
		return []PrinterZone{{Slots: []string{"AMS 1 / Slot 6", "AMS 1 / Slot 8"}, HumidityPct: pct(h)}}
	}
	srv.checkDamp(zone(28))
	srv.checkDamp(zone(41))
	srv.checkDamp(zone(43))
	if got := box.wait(t, 3); len(got) != 3 || got[2] != "Filament unit is damp | AMS 1 slots 6, 8 is at 41% humidity. Time to change or dry the desiccant." {
		t.Errorf("damp notice: %q", got)
	}
	z := zone(41)
	markDamp(z, 40)
	if !z[0].Damp {
		t.Errorf("41%% not marked damp at a level of 40")
	}

	// A print ending is said with what it used.
	if err := srv.recordPrint(&printJob{JobID: "j2", Name: "spacer", Used: []pendingUse{{PrintUse: PrintUse{Slot: "AMS 1 / Slot 1", Grams: 8}, uid: strings.ToUpper(uidC)}}}, 100); err != nil {
		t.Fatal(err)
	}
	if got := box.wait(t, 4); !strings.HasPrefix(got[3], "Print finished | spacer · 8 g of filament") {
		t.Errorf("finished notice: %q", got[3])
	}
}

// A roll that is not Bambu Lab's is known by a plain NFC sticker.
func TestSticker(t *testing.T) {
	c := newClient(t)
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "spool", "rows": 1, "slots_per_row": 4}, nil)
	scan := func(body map[string]any) ScanResult {
		t.Helper()
		var res ScanResult
		if code := c.do("POST", "/api/sim/scan", body, &res); code != 200 {
			t.Fatalf("scan: %d", code)
		}
		return res
	}
	a := scan(map[string]any{"sticker": "04A1B2C3D4E5F6", "gross_g": 1180})
	if !a.New || !a.Spool.Custom || a.Spool.Detail != "Unnamed roll" || a.Location != "Rack 1 / Row 1 / Slot 1" || a.Spool.Form != "spool" {
		t.Fatalf("new sticker: %+v %q", a.Spool, a.Location)
	}
	var sp Spool
	if code := c.do("PATCH", "/api/spools/"+itoa(a.Spool.ID), map[string]any{"detail": "PolyTerra PLA", "material": "pla", "nominal_g": 750,
		"color_name": "Sakura Pink", "color_hex": "e4bdd0", "dry_temp_c": 50, "dry_hours": 6}, &sp); code != 200 {
		t.Fatalf("naming it: %d", code)
	}
	if sp.Detail != "PolyTerra PLA" || sp.Material != "PLA" || sp.NominalG != 750 || sp.DryHours != 6 || *sp.RemainingG != 750 {
		t.Errorf("named: %+v", sp)
	}
	// Scanned again it is the same roll, and keeps what was typed.
	b := scan(map[string]any{"sticker": "04a1b2c3d4e5f6", "gross_g": 800})
	if b.New || b.Spool.ID != a.Spool.ID || b.Spool.Detail != "PolyTerra PLA" || b.Spool.ColorName != "Sakura Pink" || *b.Spool.RemainingG != 550 {
		t.Errorf("second scan: %+v", b.Spool)
	}
	// A Bambu Lab roll's tag says what it is: that cannot be typed over.
	bambu := scan(map[string]any{"tray_uid": uidA, "gross_g": 1250})
	if bambu.Spool.Custom {
		t.Errorf("a tagged roll counted as a sticker one")
	}
	if code := c.do("PATCH", "/api/spools/"+itoa(bambu.Spool.ID), map[string]any{"detail": "Something else"}, nil); code != http.StatusUnprocessableEntity {
		t.Errorf("renaming a tagged roll: %d", code)
	}
	if code := c.do("POST", "/api/sim/scan", map[string]any{"sticker": "xyz"}, nil); code != http.StatusUnprocessableEntity {
		t.Errorf("a bad sticker number: %d", code)
	}
}

// The printer's own reports start the check and say a pause.
func TestPrintReports(t *testing.T) {
	srv, c, done := planServer(t)
	defer done()
	var box noticeBox
	c.do("PUT", "/api/settings", map[string]any{"notify_url": box.serve(t)}, nil)
	p := srv.printer
	p.mu.Lock()
	p.slots = map[string]string{"0/0": strings.ToUpper(uidC), "0/1": strings.ToUpper(uidB)}
	p.mu.Unlock()
	p.report([]byte(`{"print":{"gcode_state":"PREPARE","subtask_name":"Alchemist_Main_V1","task_id":"77","plate_idx":1,"mc_percent":0}}`))
	p.report([]byte(`{"print":{"gcode_state":"RUNNING","mapping":[1],"mc_percent":1}}`))
	if got := box.wait(t, 1); !strings.HasPrefix(got[0], "Filament will run out | Alchemist_Main_V1\nPLA Basic Green in AMS 1 / Slot 2: needs 120 g, has 50 g") {
		t.Errorf("run-out notice: %q", got[0])
	}
	var n PrinterNow
	c.do("GET", "/api/printer/now", nil, &n)
	if len(n.Short) != 1 {
		t.Errorf("printer page: short %q", n.Short)
	}
	// More reports of the same job do not check again.
	p.report([]byte(`{"print":{"mc_percent":2}}`))
	p.report([]byte(`{"print":{"gcode_state":"PAUSE","mc_percent":30}}`))
	if got := box.wait(t, 2); len(got) != 2 || got[1] != "Print paused | Alchemist_Main_V1 is waiting at the printer." {
		t.Errorf("pause notice: %q", got)
	}
	p.report([]byte(`{"print":{"gcode_state":"RUNNING"}}`))
	p.report([]byte(`{"print":{"gcode_state":"FINISH","mc_percent":100}}`))
	if got := box.wait(t, 3); len(got) != 3 || !strings.HasPrefix(got[2], "Print finished | Alchemist_Main_V1") {
		t.Errorf("finish notice: %q", got)
	}
}
