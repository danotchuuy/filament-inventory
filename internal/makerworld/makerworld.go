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
}

type Design struct {
	ID       int64     `json:"id"`
	Title    string    `json:"title"`
	URL      string    `json:"url"`
	Profiles []Profile `json:"profiles"`
}

var (
	modelRe   = regexp.MustCompile(`/models/(\d+)`)
	profileRe = regexp.MustCompile(`profileId-(\d+)`)
	hexRe     = regexp.MustCompile(`^[0-9a-f]{6}$`)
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

type apiDesign struct {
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
		Extention struct {
			ModelInfo struct {
				Compatibility struct {
					Printer string `json:"devProductName"`
				} `json:"compatibility"`
			} `json:"modelInfo"`
		} `json:"extention"`
	} `json:"instances"`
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
	for _, in := range a.Instances {
		p := Profile{
			ID: in.ID, Title: in.Title, WeightG: float64(in.Weight),
			Printer: in.Extention.ModelInfo.Compatibility.Printer,
			Default: in.IsDefault || in.ID == a.DefaultInstanceID, Filaments: []Filament{},
		}
		for _, f := range in.Filaments {
			col := strings.ToLower(strings.TrimPrefix(f.Color, "#"))
			if len(col) == 8 {
				col = col[:6]
			}
			if !hexRe.MatchString(col) {
				col = ""
			}
			p.Filaments = append(p.Filaments, Filament{Type: strings.TrimSpace(f.Type), ColorHex: col, UsedG: float64(f.UsedG)})
		}
		d.Profiles = append(d.Profiles, p)
	}
	return d, nil
}
