// Package makerworld reads a model's print profiles and their filament
// usage from MakerWorld.
//
// It uses the JSON endpoint the site's own pages call. That endpoint is not
// a documented public API, so it can change or start refusing requests.
package makerworld

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const DefaultBaseURL = "https://makerworld.com"

type Filament struct {
	Type     string  `json:"type"`      // e.g. PLA
	ColorHex string  `json:"color_hex"` // rrggbb, the colour the designer sliced with
	UsedG    float64 `json:"used_g"`
}

type Profile struct {
	ID        int64      `json:"id"`
	Title     string     `json:"title"`
	Printer   string     `json:"printer"`
	WeightG   float64    `json:"weight_g"`
	Default   bool       `json:"default"`
	Filaments []Filament `json:"filaments"`
	// ProfileID is the id a printer reports for a job sliced from this
	// profile; it is not the id in the model's link.
	ProfileID int64   `json:"profile_id"`
	Plates    []Plate `json:"plates"`
}

// Kit is the "ready to build" pack some models link to in the Bambu store.
// Plate is one build plate of a profile. Slot is the filament's number in
// the sliced project, counted from 1: the place a printer's slot mapping
// has for it.
type Plate struct {
	Index     int             `json:"index"`
	Filaments []PlateFilament `json:"filaments"`
}

type PlateFilament struct {
	Slot int `json:"slot"`
	Filament
}

type Kit struct {
	Title string `json:"title"`
	SKU   string `json:"sku"`
	URL   string `json:"url"`
}

// KitFilament is one specific store filament the model's parts list names.
type KitFilament struct {
	SKU       string `json:"sku"`        // A01-R2-1.75-1000-SPLFREE
	Code      string `json:"code"`       // A01-R2: the variant id a spool's RFID tag carries
	Product   string `json:"product"`    // PLA Matte
	Name      string `json:"name"`       // Matte Terracotta
	ColorCode string `json:"color_code"` // 11203
	Variant   string `json:"variant"`    // Refill / 1kg
	Quantity  int    `json:"quantity"`
	URL       string `json:"url"`
}

type Design struct {
	ID           int64         `json:"id"`
	Title        string        `json:"title"`
	URL          string        `json:"url"`
	Profiles     []Profile     `json:"profiles"`
	Kit          *Kit          `json:"kit"`
	KitFilaments []KitFilament `json:"kit_filaments"`
}

var (
	modelRe   = regexp.MustCompile(`/models/(\d+)`)
	profileRe = regexp.MustCompile(`profileId-(\d+)`)
	hexRe     = regexp.MustCompile(`^[0-9a-f]{6}$`)
	skuRe     = regexp.MustCompile(`^([A-Za-z]\d{2}-[A-Za-z0-9]{2})-`)
	bomRe     = regexp.MustCompile(`^(.*?)\s*\((\d+)\)\s*(?:/\s*(.*))?$`)
)

// ParseURL pulls the model id, and the profile id if the link names one,
// out of a MakerWorld model link. A bare model id is accepted too. Only the
// ids are kept, so the link can never steer a request to another host.
func ParseURL(raw string) (designID, profileID int64, err error) {
	raw = strings.TrimSpace(raw)
	if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
		return id, 0, nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Hostname() != "makerworld.com" && !strings.HasSuffix(u.Hostname(), ".makerworld.com")) {
		return 0, 0, errors.New("not a makerworld.com model link")
	}
	m := modelRe.FindStringSubmatch(u.Path)
	if m == nil {
		return 0, 0, errors.New("the link has no /models/<id> part")
	}
	designID, _ = strconv.ParseInt(m[1], 10, 64)
	if p := profileRe.FindStringSubmatch(u.Fragment); p != nil {
		profileID, _ = strconv.ParseInt(p[1], 10, 64)
	}
	return designID, profileID, nil
}

type Client struct {
	BaseURL string
	HTTP    *http.Client
}

func NewClient() *Client {
	return &Client{BaseURL: DefaultBaseURL, HTTP: &http.Client{Timeout: 20 * time.Second}}
}

// num accepts a JSON number or a numeric string; the endpoint uses both.
type num float64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil // an odd value should not sink the whole response
	}
	*n = num(f)
	return nil
}

type apiBom struct {
	SKU         string `json:"sku"`
	Title       string `json:"title"`
	ParentTitle string `json:"parentTitle"`
	Quantity    int    `json:"quantity"`
	URL         string `json:"url"`
}

// storeURL keeps a link only if it points at the Bambu store over https;
// the value comes from someone else's server and ends up as a link on our page.
func storeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || (u.Hostname() != "bambulab.com" && !strings.HasSuffix(u.Hostname(), ".bambulab.com")) {
		return ""
	}
	return u.String()
}

func kitFilament(b apiBom) KitFilament {
	k := KitFilament{SKU: b.SKU, Product: strings.TrimSpace(b.ParentTitle), Name: strings.TrimSpace(b.Title),
		Quantity: max(b.Quantity, 1), URL: storeURL(b.URL)}
	if m := skuRe.FindStringSubmatch(b.SKU); m != nil {
		k.Code = strings.ToUpper(m[1])
	}
	if m := bomRe.FindStringSubmatch(k.Name); m != nil {
		k.Name, k.ColorCode, k.Variant = m[1], m[2], strings.TrimSpace(m[3])
	}
	return k
}

type apiDesign struct {
	Extension struct {
		Boms          []apiBom `json:"boms"`
		BomsFilaments []apiBom `json:"boms_of_filaments"`
	} `json:"designExtension"`
	ID                int64  `json:"id"`
	Title             string `json:"title"`
	Slug              string `json:"slug"`
	DefaultInstanceID int64  `json:"defaultInstanceId"`
	Instances         []struct {
		ID        int64  `json:"id"`
		Title     string `json:"title"`
		Weight    num    `json:"weight"`
		IsDefault bool   `json:"isDefault"`
		Filaments []struct {
			Type  string `json:"type"`
			Color string `json:"color"`
			UsedG num    `json:"usedG"`
		} `json:"instanceFilaments"`
		ProfileID num `json:"profileId"`
		Extention struct {
			ModelInfo struct {
				Compatibility struct {
					Printer string `json:"devProductName"`
				} `json:"compatibility"`
				Plates []struct {
					Index     num `json:"index"`
					Filaments []struct {
						ID    num    `json:"id"`
						Type  string `json:"type"`
						Color string `json:"color"`
						UsedG num    `json:"usedG"`
					} `json:"filaments"`
				} `json:"plates"`
			} `json:"modelInfo"`
		} `json:"extention"`
	} `json:"instances"`
}

func cleanHex(c string) string {
	col := strings.ToLower(strings.TrimPrefix(c, "#"))
	if len(col) == 8 {
		col = col[:6]
	}
	if !hexRe.MatchString(col) {
		return ""
	}
	return col
}

// Design fetches a model and its print profiles.
func (c *Client) Design(ctx context.Context, id int64) (*Design, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/api/v1/design-service/design/%d", c.BaseURL, id), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "filament-inventory/1.0")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach MakerWorld: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, errors.New("MakerWorld has no model with that id")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("MakerWorld refused the request (HTTP %d); it may be blocking automated clients", resp.StatusCode)
	}
	var a apiDesign
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&a); err != nil {
		return nil, fmt.Errorf("MakerWorld sent something that is not the expected JSON: %w", err)
	}
	d := &Design{ID: a.ID, Title: a.Title, URL: fmt.Sprintf("%s/en/models/%d", DefaultBaseURL, id), Profiles: []Profile{}}
	if a.Slug != "" {
		d.URL += "-" + url.PathEscape(a.Slug)
	}
	d.KitFilaments = []KitFilament{}
	for _, b := range a.Extension.BomsFilaments {
		d.KitFilaments = append(d.KitFilaments, kitFilament(b))
	}
	if len(a.Extension.Boms) > 0 {
		b := a.Extension.Boms[0]
		d.Kit = &Kit{Title: strings.TrimSpace(b.Title), SKU: b.SKU, URL: storeURL(b.URL)}
	}
	for _, in := range a.Instances {
		p := Profile{
			ID: in.ID, Title: in.Title, WeightG: float64(in.Weight),
			Printer: in.Extention.ModelInfo.Compatibility.Printer,
			Default: in.IsDefault || in.ID == a.DefaultInstanceID, Filaments: []Filament{},
			ProfileID: int64(in.ProfileID), Plates: []Plate{},
		}
		for _, f := range in.Filaments {
			p.Filaments = append(p.Filaments, Filament{Type: strings.TrimSpace(f.Type), ColorHex: cleanHex(f.Color), UsedG: float64(f.UsedG)})
		}
		for _, pl := range in.Extention.ModelInfo.Plates {
			plate := Plate{Index: int(pl.Index), Filaments: []PlateFilament{}}
			for _, f := range pl.Filaments {
				plate.Filaments = append(plate.Filaments, PlateFilament{int(f.ID),
					Filament{Type: strings.TrimSpace(f.Type), ColorHex: cleanHex(f.Color), UsedG: float64(f.UsedG)}})
			}
			p.Plates = append(p.Plates, plate)
		}
		d.Profiles = append(d.Profiles, p)
	}
	return d, nil
}
