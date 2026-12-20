package server

import (
	"archive/zip"
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakePrinter serves one folder of made-up print files.
type fakePrinter map[string][]byte

func (f fakePrinter) list(path string) ([]PrinterFile, error) {
	out := []PrinterFile{{Name: "ipcam", Dir: true}}
	for name, b := range f {
		out = append(out, PrinterFile{Name: name, Size: uint64(len(b)), At: "2026-12-16T18:58:00Z"})
	}
	return out, nil
}

func (f fakePrinter) fetch(path string, read func(*os.File, int64) error) error {
	b, ok := f[strings.TrimPrefix(path, "/")]
	if !ok {
		return fmt.Errorf("no such file")
	}
	tmp, err := os.CreateTemp("", "fake-*.3mf")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	tmp.Write(b)
	return read(tmp, int64(len(b)))
}

// sliced builds a sliced project: per plate, its filaments as
// "slot type colour grams".
func sliced(lines []string, plates ...[]string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("Metadata/project_settings.config")
	fmt.Fprintf(w, `{"filament_settings_id": ["%s"]}`, strings.Join(lines, `","`))
	w, _ = zw.Create("Metadata/slice_info.config")
	fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><config>`)
	for i, fils := range plates {
		fmt.Fprintf(w, `<plate><metadata key="index" value="%d"/><metadata key="prediction" value="%d"/><metadata key="weight" value="12.5"/>`, i+1, 3600*(i+1)+900)
		for _, f := range fils {
			p := strings.Fields(f)
			fmt.Fprintf(w, `<filament id="%s" tray_info_idx="GFA00" type="%s" color="#%s" used_m="1" used_g="%s"/>`, p[0], p[1], p[2], p[3])
		}
		fmt.Fprint(w, `</plate>`)
	}
	fmt.Fprint(w, `</config>`)
	for i := range plates {
		img := image.NewRGBA(image.Rect(0, 0, 96, 96))
		for y := 0; y < 96; y++ {
			for x := 0; x < 96; x++ {
				img.Set(x, y, color.RGBA{uint8(40 + 20*i), uint8(60 + x), uint8(90 + y), 255})
			}
		}
		w, _ = zw.Create(fmt.Sprintf("Metadata/plate_%d.png", i+1))
		png.Encode(w, img)
	}
	zw.Close()
	return buf.Bytes()
}

func planServer(t *testing.T) (*Server, client, func()) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store, "", "test")
	srv.fakeFiles = fakePrinter{
		"Alchemist_Main_V1.gcode.3mf": sliced([]string{"Bambu PLA Basic @BBL H2D", "Bambu PLA Basic @BBL H2D", "Bambu PLA Matte @BBL H2D", "Generic PETG"},
			[]string{"1 PLA 00AE42 120.2"},
			[]string{"1 PLA 00AE42 30", "2 PLA 000000 64.25", "3 PLA 7D6556 9.1"},
			[]string{"2 PLA 000000 990", "4 PETG FF0000 5"}),
		"spacer.gcode.3mf": sliced([]string{"Bambu PLA Basic @BBL H2D"}, []string{"1 PLA 00AE42 8"}),
	}
	ts := httptest.NewServer(srv.Handler())
	c := client{t, ts.URL}
	c.do("POST", "/api/racks", map[string]any{"name": "Rack 1", "kind": "spool", "sides": []string{"A", "B"}, "rows": 2, "slots_per_row": 4}, nil)
	roll := func(uid, detail, hex string, gross int) int64 {
		var res ScanResult
		c.do("POST", "/api/sim/scan", map[string]any{"tray_uid": uid, "detail": detail, "color_hex": hex, "nominal_g": 1000, "gross_g": gross}, &res)
		return res.Spool.ID
	}
	roll(uidA, "PLA Basic", "00ae42", 1250)                               // green, full, on the rack
	low := roll(uidB, "PLA Basic", "00ae42", 300)                         // green, 50 g left
	black := roll(uidC, "PLA Basic", "000000", 950)                       // black, 700 g left
	roll("000000000000000000000000000000d4", "PLA Basic", "7a6253", 1250) // a brown, but not the Matte one asked for
	if _, err := srv.applyTrays(map[string]string{strings.ToUpper(uidB): "AMS 1 / Slot 2", strings.ToUpper(uidC): "AMS 1 / Slot 1"}, nil); err != nil {
		t.Fatal(err)
	}
	_, _ = low, black
	return srv, c, func() { ts.Close(); store.Close() }
}

func TestPrinterPlan(t *testing.T) {
	_, c, done := planServer(t)
	defer done()
	var plates []LoadPlate
	q := "/api/printer/plan?v=1&path=" + url.QueryEscape("/Alchemist_Main_V1.gcode.3mf")
	if code := c.do("GET", q, nil, &plates); code != 200 || len(plates) != 3 {
		t.Fatalf("plan: %d, %d plates", code, len(plates))
	}
	say := func(n LoadNeed) string {
		s := n.Type + " " + n.Status
		if n.Roll != nil {
			s += " roll:" + n.Roll.Location
		}
		if n.Fetch != nil {
			s += " fetch:" + n.Fetch.Location
		}
		if n.Substitute {
			s += " substitute"
		}
		return s
	}
	want := [][]string{
		// 121 g of green: the roll in the printer has 50 g, the rack has a full one.
		{"PLA Basic low roll:In the printer / AMS 1 / Slot 2 fetch:Rack 1 / Side A / Row 1 / Slot 1"},
		// 30 g of green and 65 g of black are both in the printer; the
		// Matte brown is not in stock, a Basic brown is the nearest.
		{"PLA Basic loaded roll:In the printer / AMS 1 / Slot 2", "PLA Basic loaded roll:In the printer / AMS 1 / Slot 1",
			"PLA Matte fetch fetch:Rack 1 / Side A / Row 1 / Slot 4 substitute"},
		// More black than the loaded roll has and no other; no red PETG at all.
		{"PLA Basic low roll:In the printer / AMS 1 / Slot 1", "PETG missing"},
	}
	for i, p := range plates {
		if len(p.Needs) != len(want[i]) {
			t.Fatalf("plate %d: %d needs", p.Index, len(p.Needs))
		}
		for j, n := range p.Needs {
			if say(n) != want[i][j] {
				t.Errorf("plate %d filament %d: %q, want %q", p.Index, n.Slot, say(n), want[i][j])
			}
		}
	}
	if plates[0].ToLoad != 1 || plates[1].ToLoad != 1 || plates[2].ToLoad != 2 || plates[1].Seconds != 8100 || !plates[1].Thumb {
		t.Errorf("plates: %+v", plates)
	}
	r, err := http.Get(c.url + "/api/printer/plan/thumb?v=1&plate=2&path=" + url.QueryEscape("/Alchemist_Main_V1.gcode.3mf"))
	if err != nil || r.StatusCode != 200 || r.Header.Get("Content-Type") != "image/png" {
		t.Errorf("thumb: %v %v", err, r)
	}
}

// TestKioskDemo serves the kiosk with made-up print files for looking at
// by hand: DEMO_ADDR=127.0.0.1:18099 go test -run KioskDemo -timeout 0
func TestKioskDemo(t *testing.T) {
	addr := os.Getenv("DEMO_ADDR")
	if addr == "" {
		t.Skip("set DEMO_ADDR to run")
	}
	srv, _, done := planServer(t)
	defer done()
	// A camera too: a stand-in for ffmpeg that sends one drawn picture over
	// and over.
	img := image.NewRGBA(image.Rect(0, 0, 1280, 822))
	for y := 0; y < 822; y++ {
		for x := 0; x < 1280; x++ {
			img.Set(x, y, color.RGBA{uint8(x / 6), uint8(y / 4), 120, 255})
		}
	}
	var jb bytes.Buffer
	jpeg.Encode(&jb, img, nil)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "p.jpg"), jb.Bytes(), 0o644)
	os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\nwhile :; do cat "+filepath.Join(dir, "p.jpg")+"; sleep 0.07; done\n"), 0o755)
	srv.camera.ffmpeg = filepath.Join(dir, "ffmpeg")
	srv.store.Exec(`INSERT OR REPLACE INTO settings(key, value) VALUES('printer_code', 'x')`)
	srv.printer.state = map[string]any{"print": map[string]any{"ipcam": map[string]any{"rtsp_url": "rtsps://127.0.0.1:322/streaming/live/1"}}}
	if os.Getenv("DEMO_PRINT") != "" {
		// A print under way, with a roll that will not last it and a damp
		// filament unit.
		pr := srv.printer.state["print"].(map[string]any)
		for k, v := range map[string]any{"gcode_state": "RUNNING", "subtask_name": "Alchemist_Main_V1", "mc_percent": 42.0, "mc_remaining_time": 137.0,
			"layer_num": 88.0, "total_layer_num": 210.0,
			"ams": map[string]any{"ams": []any{map[string]any{"id": "0", "humidity_raw": "44", "temp": "27"}}}} {
			pr[k] = v
		}
		srv.printer.status.Connected = true
		srv.printer.job = &printJob{JobID: "demo", Name: "Alchemist_Main_V1", Short: []string{"PLA Basic Green in AMS 1 / Slot 2: needs 120 g, has 50 g"}}
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	// /demo.html?files, ?file or ?plate=N is the kiosk taken that far by
	// a script, for a screenshot.
	h := srv.Handler()
	http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/demo.html" {
			h.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/kiosk.html", nil))
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, rec.Body.String(), `<script>
const q = location.search, wait = ms => new Promise(r => setTimeout(r, ms));
(async () => {
  await wait(700); document.querySelector('[data-act=done]').click(); await wait(200); if (q === '?idle') return;
  document.querySelector('#files').click(); await wait(500); if (q === '?files') return;
  [...document.querySelectorAll('.file')].find(b => b.textContent.includes('Alchemist')).click(); await wait(700);
  const m = /plate=(\d)/.exec(q); if (m) document.querySelectorAll('.plate')[m[1] - 1].click();
})();
</script>`)
	}))
}
