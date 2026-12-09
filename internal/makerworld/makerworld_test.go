package makerworld

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseURL(t *testing.T) {
	cases := []struct {
		in              string
		design, profile int64
		ok              bool
	}{
		{"https://makerworld.com/en/models/2365907-victorian-clock-tower#profileId-2641548", 2365907, 2641548, true},
		{"https://makerworld.com/en/models/2365907", 2365907, 0, true},
		{" 2365907 ", 2365907, 0, true},
		{"https://example.com/en/models/2365907", 0, 0, false},
		{"https://makerworld.com.evil.test/models/1", 0, 0, false},
		{"https://makerworld.com/en/collections/5", 0, 0, false},
	}
	for _, c := range cases {
		d, p, err := ParseURL(c.in)
		if (err == nil) != c.ok || d != c.design || p != c.profile {
			t.Errorf("ParseURL(%q) = %d, %d, %v", c.in, d, p, err)
		}
	}
}

func TestDesign(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/design-service/design/42" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"id":42,"title":"Clock","slug":"clock","defaultInstanceId":2,"instances":[
		 {"id":1,"title":"Part 1","weight":465,"instanceFilaments":[{"type":"PLA","color":"#B15533","usedG":"253"},{"type":"PLA","color":"bad","usedG":3.5}],
		  "extention":{"modelInfo":{"compatibility":{"devProductName":"P1S"}}}},
		 {"id":2,"title":"Part 2","weight":"135","instanceFilaments":null}]}`))
	}))
	defer ts.Close()
	c := NewClient()
	c.BaseURL = ts.URL
	d, err := c.Design(context.Background(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if d.Title != "Clock" || len(d.Profiles) != 2 || d.URL != "https://makerworld.com/en/models/42-clock" {
		t.Fatalf("design: %+v", d)
	}
	p := d.Profiles[0]
	if p.Printer != "P1S" || p.WeightG != 465 || p.Default || len(p.Filaments) != 2 {
		t.Errorf("profile 1: %+v", p)
	}
	if f := p.Filaments[0]; f.Type != "PLA" || f.ColorHex != "b15533" || f.UsedG != 253 {
		t.Errorf("filament: %+v", f)
	}
	if f := p.Filaments[1]; f.ColorHex != "" || f.UsedG != 3.5 {
		t.Errorf("odd filament: %+v", f)
	}
	if !d.Profiles[1].Default || d.Profiles[1].WeightG != 135 {
		t.Errorf("profile 2: %+v", d.Profiles[1])
	}
	if _, err := c.Design(context.Background(), 7); err == nil {
		t.Error("missing model did not error")
	}
}
