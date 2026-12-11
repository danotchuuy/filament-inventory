package server

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

// A Bambu Lab printer publishes its state, including what is loaded in each
// AMS slot, on an MQTT broker of its own on the local network. Watching
// that lets a roll be marked as in the printer when it is loaded, without
// a trip past the station.

// PrinterTray is one AMS slot with a tagged roll in it.
type PrinterTray struct {
	Slot    string `json:"slot"`     // "AMS 1 / Slot 3"
	TrayUID string `json:"tray_uid"` // the same id the station reads from the tag
	SpoolID int64  `json:"spool_id,omitempty"`
	Name    string `json:"name,omitempty"`
}

type PrinterStatus struct {
	Configured  bool          `json:"configured"`
	Connected   bool          `json:"connected"`
	Error       string        `json:"error,omitempty"`
	LastReport  string        `json:"last_report,omitempty"` // last message that mentioned filament slots
	Messages    int           `json:"messages"`              // everything received since connecting
	LastMessage string        `json:"last_message,omitempty"`
	Trays       []PrinterTray `json:"trays"`
}

type printerLink struct {
	srv *Server

	mu     sync.Mutex
	client mqtt.Client
	status PrinterStatus
	slots  map[string]string // slot key -> tray uid, merged from reports
	state  map[string]any    // everything the printer has sent since connecting, merged; for troubleshooting

	lastLogged string // so a printer that is switched off does not fill the log
}

// restart drops any connection and, when a printer is configured, opens a
// new one with the current settings.
func (p *printerLink) restart(st Settings) {
	p.mu.Lock()
	old := p.client
	p.client, p.slots, p.state = nil, nil, nil
	p.status = PrinterStatus{Configured: st.PrinterHost != "" && st.PrinterSerial != "" && st.PrinterCode != "", Trays: []PrinterTray{}}
	configured := p.status.Configured
	p.mu.Unlock()
	if old != nil {
		old.Disconnect(250)
	}
	if !configured {
		return
	}
	host := st.PrinterHost
	if !strings.Contains(host, ":") {
		host += ":8883"
	}
	topic := "device/" + st.PrinterSerial
	opts := mqtt.NewClientOptions().AddBroker("ssl://" + host).
		SetClientID(fmt.Sprintf("filament-inventory-%d", time.Now().UnixNano()%100000)).
		SetUsername("bblp").SetPassword(st.PrinterCode).
		// The printer signs its own certificate, so there is nothing to
		// check it against. The link only reads, and only on the local network.
		SetTLSConfig(&tls.Config{InsecureSkipVerify: true}).
		SetAutoReconnect(true).SetConnectTimeout(10 * time.Second).
		SetMaxReconnectInterval(2 * time.Minute).SetKeepAlive(30 * time.Second)
	opts.SetOnConnectHandler(func(c mqtt.Client) {
		p.note(true, "")
		c.Subscribe(topic+"/report", 0, func(_ mqtt.Client, m mqtt.Message) { p.report(m.Payload()) })
		// Ask for everything once; after that the printer sends changes.
		c.Publish(topic+"/request", 0, false, `{"pushing":{"sequence_id":"0","command":"pushall"}}`)
	})
	opts.SetConnectionLostHandler(func(_ mqtt.Client, err error) { p.note(false, err.Error()) })
	c := mqtt.NewClient(opts)
	p.mu.Lock()
	p.client = c
	p.mu.Unlock()
	// Keep trying until it connects or the settings change, and say why
	// each attempt failed: a wrong access code shows up here.
	go func() {
		for {
			t := c.Connect()
			if t.Wait(); t.Error() == nil {
				return
			}
			p.note(false, t.Error().Error())
			time.Sleep(30 * time.Second)
			p.mu.Lock()
			current := p.client == c
			p.mu.Unlock()
			if !current {
				return
			}
		}
	}()
}

func (p *printerLink) note(connected bool, errText string) {
	p.mu.Lock()
	p.status.Connected, p.status.Error = connected, errText
	repeat := errText == p.lastLogged
	p.lastLogged = errText
	p.mu.Unlock()
	if errText != "" && !repeat {
		log.Printf("printer link: %s", errText)
	}
}

// slotName turns the printer's unit and tray numbers into words. Units 0-3
// are AMS units; the high-temperature single-roll units start at 128.
func slotName(unit, tray string) string {
	u, uerr := strconv.Atoi(unit)
	t, terr := strconv.Atoi(tray)
	switch {
	case unit == "ext" || (terr == nil && t >= 254):
		return "External spool"
	case uerr != nil || terr != nil:
		return strings.TrimSpace("AMS " + unit + " / Slot " + tray)
	case u >= 128:
		return fmt.Sprintf("AMS HT %d", u-127)
	case u >= 32:
		// The H3C numbers its built-in nine-slot unit from 32.
		return fmt.Sprintf("AMS %d / Slot %d", u-31, t+1)
	}
	return fmt.Sprintf("AMS %d / Slot %d", u+1, t+1)
}

func idOf(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.Itoa(int(x))
	}
	return ""
}

// readTrays pulls the slots a report mentions out of it, wherever they sit:
// any object with a "tray" list is taken to be an AMS unit. A slot maps to
// its roll's id, or to "" when the report shows it empty. Slots the report
// does not mention are absent, since some printers send only what changed.
func readTrays(v any, into map[string]string) {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			readTrays(e, into)
		}
	case map[string]any:
		if trays, ok := x["tray"].([]any); ok {
			unit := idOf(x["id"])
			for _, e := range trays {
				t, ok := e.(map[string]any)
				if !ok {
					continue
				}
				key := unit + "/" + idOf(t["id"])
				if uid, ok := t["tray_uuid"].(string); ok {
					into[key] = strings.ToUpper(uid)
				} else if emptyTray(t) {
					into[key] = ""
				}
			}
		}
		if ext, ok := x["vt_tray"].(map[string]any); ok {
			if uid, ok := ext["tray_uuid"].(string); ok {
				into["ext/"+idOf(ext["id"])] = strings.ToUpper(uid)
			}
		}
		for k, e := range x {
			if k != "tray" {
				readTrays(e, into)
			}
		}
	}
}

// emptyTray reports whether a tray entry without a roll id describes an
// empty slot: it carries its number and status, and nothing about filament.
// A partial update for a loaded slot would name some filament field.
func emptyTray(t map[string]any) bool {
	for _, k := range []string{"tray_type", "tray_info_idx", "tray_color", "tag_uid", "remain"} {
		if _, ok := t[k]; ok {
			return false
		}
	}
	return true
}

func blankUID(uid string) bool { return strings.Trim(uid, "0") == "" }

// report handles one message from the printer.
func (p *printerLink) report(payload []byte) {
	var msg any
	if json.Unmarshal(payload, &msg) != nil {
		return
	}
	p.mu.Lock()
	p.status.Messages++
	p.status.LastMessage = now()
	if m, ok := msg.(map[string]any); ok {
		if p.state == nil {
			p.state = map[string]any{}
		}
		mergeInto(p.state, m)
	}
	p.mu.Unlock()
	seen := map[string]string{}
	readTrays(msg, seen)
	if len(seen) == 0 {
		return
	}
	p.mu.Lock()
	if p.slots == nil {
		p.slots = map[string]string{}
	}
	for k, uid := range seen {
		p.slots[k] = uid
	}
	loaded := map[string]string{} // tray uid -> slot name
	for k, uid := range p.slots {
		if !blankUID(uid) {
			unit, tray, _ := strings.Cut(k, "/")
			loaded[uid] = slotName(unit, tray)
		}
	}
	p.status.LastReport = now()
	p.mu.Unlock()

	trays, err := p.srv.applyTrays(loaded)
	if err != nil {
		log.Printf("printer link: %v", err)
		return
	}
	p.mu.Lock()
	p.status.Trays = trays
	p.mu.Unlock()
}

// applyTrays brings the inventory in line with what the printer has loaded.
// It acts only on changes since the last report it saw: a roll that appears
// in the printer is checked out, and one that disappears is checked in,
// without a slot until it is next scanned. Acting on changes matters
// because the printer keeps showing a slot's last roll after it is pulled
// out, and a roll scanned back at the station must stay on its rack.
func (s *Server) applyTrays(loaded map[string]string) ([]PrinterTray, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := map[string]string{}
	var saved string
	if err := s.store.db.QueryRow(`SELECT value FROM settings WHERE key = 'printer_trays'`).Scan(&saved); err == nil {
		json.Unmarshal([]byte(saved), &before)
	}
	for uid, slot := range loaded {
		if before[uid] == slot {
			continue
		}
		if err := s.store.Exec(`UPDATE spools SET in_printer = 1, printer_slot = ?, slot_id = NULL, updated_at = ?
			WHERE UPPER(tray_uid) = ? AND archived = 0`, slot, now(), uid); err != nil {
			return nil, err
		}
	}
	for uid := range before {
		if _, still := loaded[uid]; still {
			continue
		}
		// Only if the printer link put it there; a roll checked out at
		// the station is left alone.
		if err := s.store.Exec(`UPDATE spools SET in_printer = 0, printer_slot = '', updated_at = ?
			WHERE UPPER(tray_uid) = ? AND in_printer = 1 AND printer_slot <> ''`, now(), uid); err != nil {
			return nil, err
		}
	}
	b, _ := json.Marshal(loaded)
	if err := s.store.Exec(`INSERT INTO settings(key, value) VALUES('printer_trays', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(b)); err != nil {
		return nil, err
	}
	all, err := s.store.Spools(``)
	if err != nil {
		return nil, err
	}
	out := []PrinterTray{}
	for uid, slot := range loaded {
		t := PrinterTray{Slot: slot, TrayUID: uid}
		for _, sp := range all {
			if strings.EqualFold(sp.TrayUID, uid) {
				t.SpoolID, t.Name = sp.ID, strings.TrimSpace(sp.Detail+" "+sp.ColorName)
			}
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slot < out[j].Slot })
	return out, nil
}

func (s *Server) handlePrinter(w http.ResponseWriter, r *http.Request) {
	s.printer.mu.Lock()
	st := s.printer.status
	s.printer.mu.Unlock()
	writeJSON(w, http.StatusOK, st)
}

// mergeInto lays a message over what earlier ones said. Printers send the
// whole state once and then only what changed.
func mergeInto(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				mergeInto(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
}

// handlePrinterRaw returns everything the printer has reported since the
// link connected, for working out a model whose layout is not understood.
func (s *Server) handlePrinterRaw(w http.ResponseWriter, r *http.Request) {
	s.printer.mu.Lock()
	var raw []byte
	if s.printer.state != nil {
		raw, _ = json.MarshalIndent(s.printer.state, "", " ")
	}
	s.printer.mu.Unlock()
	if raw == nil {
		fail(w, http.StatusNotFound, "no report from the printer yet")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(raw)
}
