package server

import (
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The camera's pictures arrive in clumps; the stream hands them on evenly.
func TestCameraStreamPacing(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := New(store, "", "test")
	// Stands in for ffmpeg: three tiny pictures at once, five times a second.
	fake := filepath.Join(t.TempDir(), "ffmpeg")
	os.WriteFile(fake, []byte("#!/bin/sh\nwhile :; do printf '\\377\\330a\\377\\331\\377\\330b\\377\\331\\377\\330c\\377\\331'; sleep 0.2; done\n"), 0o755)
	srv.camera.ffmpeg = fake
	if err := store.Exec(`INSERT OR REPLACE INTO settings(key, value) VALUES('printer_code', 'x')`); err != nil {
		t.Fatal(err)
	}
	srv.printer.state = map[string]any{"print": map[string]any{"ipcam": map[string]any{"rtsp_url": "rtsps://127.0.0.1:322/streaming/live/1"}}}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/printer/camera/stream")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("stream: %v %v", err, resp)
	}
	defer resp.Body.Close()
	mr := multipart.NewReader(resp.Body, "frame")
	var gaps []time.Duration
	last := time.Time{}
	for i := 0; i < 40; i++ {
		p, err := mr.NextPart()
		if err != nil {
			t.Fatalf("picture %d: %v", i, err)
		}
		if p.Header.Get("Content-Type") != "image/jpeg" {
			t.Fatalf("picture %d: %v", i, p.Header)
		}
		now := time.Now()
		if i >= 10 { // once the pace has settled
			gaps = append(gaps, now.Sub(last))
		}
		last = now
	}
	var longest, total time.Duration
	for _, g := range gaps {
		total += g
		longest = max(longest, g)
	}
	mean := total / time.Duration(len(gaps))
	t.Logf("mean %v, longest %v", mean, longest)
	// Passed straight on, a third of the gaps would be 200 ms.
	if mean < 50*time.Millisecond || mean > 85*time.Millisecond || longest > 140*time.Millisecond {
		t.Errorf("uneven: mean %v, longest %v, gaps %v", mean, longest, gaps)
	}
}
