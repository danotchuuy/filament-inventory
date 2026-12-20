package server

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/danotchuuy/filament-inventory/internal/bambu"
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
	// What the printer says is loaded, for a roll the inventory does not have.
	Filament string `json:"filament,omitempty"`
	ColorHex string `json:"color_hex,omitempty"`
	Remain   *int   `json:"remain,omitempty"`   // percent, the printer's estimate
	RemainG  *int   `json:"remain_g,omitempty"` // grams, likewise, on printers that count them
}

type PrinterStatus struct {
	Configured  bool          `json:"configured"`
	Connected   bool          `json:"connected"`
	Error       string        `json:"error,omitempty"`
	LastReport  string        `json:"last_report,omitempty"` // last message that mentioned filament slots
	Messages    int           `json:"messages"`              // everything received since connecting
	LastMessage string        `json:"last_message,omitempty"`
	Trays       []PrinterTray `json:"trays"`
	Unread      []string      `json:"unread"` // slots that hold a roll whose tag the printer could not read
}

type printerLink struct {
	srv *Server

	mu     sync.Mutex
	client mqtt.Client
	status PrinterStatus
	slots  map[string]string         // slot key -> tray uid, merged from reports
	job    *printJob                 // the MakerWorld print in progress, if any
	detail map[string]map[string]any // tray uid -> what the printer said about that roll
	state  map[string]any            // everything the printer has sent since connecting, merged; for troubleshooting

	lastState string    // the job state in the report before this one
	started   *printJob // a job that has just started, waiting to have its rolls checked
	paused    string    // the name of a job that has just paused, waiting to be said

	lastLogged string // so a printer that is switched off does not fill the log
}

// restart drops any connection and, when a printer is configured, opens a
// new one with the current settings.
func (p *printerLink) restart(st Settings) {
	p.mu.Lock()
	old := p.client
	p.client, p.slots, p.state, p.detail = nil, nil, nil, nil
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
	done, percent := p.trackJob()
	started, paused := p.started, p.paused
	p.started, p.paused = nil, ""
	problems := ""
	if paused != "" {
		problems = strings.Join(p.now().Errors, ", ")
	}
	p.mu.Unlock()
	if started != nil {
		go p.srv.checkJob(started)
	}
	if paused != "" {
		text := paused + " is waiting at the printer."
		if problems != "" {
			text += " The printer reports: " + problems
		}
		p.srv.notify("Print paused", text)
	}
	if done != nil {
		go func() {
			if err := p.srv.recordPrint(done, percent); err != nil {
				log.Printf("printer link: print %q: %v", done.Name, err)
			}
		}()
	}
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
	if p.detail == nil {
		p.detail = map[string]map[string]any{}
	}
	trayDetails(msg, p.detail)
	p.status.LastReport = now()
	p.mu.Unlock()
	if err := p.refresh(); err != nil {
		log.Printf("printer link: %v", err)
	}
}

// refresh brings the inventory and the status in line with the slots as
// last reported.
func (p *printerLink) refresh() error {
	p.mu.Lock()
	loaded := map[string]string{} // tray uid -> slot name
	// What each slot holds besides an identified roll: "empty", or "unread"
	// for a roll whose tag the printer could not read (it reports the slot
	// with a roll id of all zeros).
	other := map[string]string{}
	unread := []string{}
	for k, uid := range p.slots {
		unit, tray, _ := strings.Cut(k, "/")
		name := slotName(unit, tray)
		switch {
		case !blankUID(uid):
			loaded[uid] = name
		case uid == "":
			other[name] = "empty"
		case unit != "ext" && name != "External spool":
			other[name] = "unread"
			unread = append(unread, name)
		}
	}
	sort.Strings(unread)
	p.mu.Unlock()
	trays, err := p.srv.applyTrays(loaded, other)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.status.Unread = unread
	for i := range trays {
		if d := p.detail[trays[i].TrayUID]; d != nil && trays[i].SpoolID == 0 {
			tag, remain := trayTag(trays[i].TrayUID, d)
			trays[i].Filament = strings.TrimSpace(tag.Detail + " " + ColorName(tag.ColorHex))
			trays[i].ColorHex, trays[i].Remain = tag.ColorHex, remain
		}
	}
	p.status.Trays = trays
	p.countTrays()
	p.mu.Unlock()
	return nil
}

// countTrays brings the listed trays' remaining amounts up to the printer's
// latest count. The caller holds p.mu.
func (p *printerLink) countTrays() {
	left := map[string][2]int{}
	for key, v := range p.virRemain() {
		unit, tray, _ := strings.Cut(key, "/")
		left[slotName(unit, tray)] = v
	}
	trays := append([]PrinterTray{}, p.status.Trays...)
	for i := range trays {
		trays[i].RemainG = nil
		if v, ok := left[trays[i].Slot]; ok {
			g, pct := v[0], v[1]
			trays[i].RemainG, trays[i].Remain = &g, &pct
		}
	}
	p.status.Trays = trays
}

// virRemain reads what the printer counts as left in each slot, as grams
// and percent by slot key. The count starts again at a full roll whenever a
// roll is loaded, so only how far it falls means anything.
//
// The H3C keeps it in one of two places. A roll fed through the filament
// unit is counted on its tray. A roll in the unit but threaded straight to
// its nozzle, as an external spool would be, leaves the tray reading full
// and is counted in "vir_slot", numbered like a job's slot codes; which of
// those entries are live is told by the nozzles that name them as their
// feed, since an entry keeps its last figure after the roll has gone. The
// caller holds p.mu.
func (p *printerLink) virRemain() map[string][2]int {
	out := map[string][2]int{}
	units, _ := dig(p.state, "print", "ams", "ams").([]any)
	for _, u := range units {
		um, _ := u.(map[string]any)
		if um == nil {
			continue
		}
		trays, _ := um["tray"].([]any)
		for _, t := range trays {
			tm, _ := t.(map[string]any)
			if tm == nil || tm["remain_g"] == nil {
				continue
			}
			if g := int(numOf(tm["remain_g"])); g >= 0 {
				out[idOf(um["id"])+"/"+idOf(tm["id"])] = [2]int{g, int(numOf(tm["remain"]))}
			}
		}
	}
	nozzles, _ := dig(p.state, "print", "device", "nozzle", "info").([]any)
	fed := map[int]bool{}
	for _, n := range nozzles {
		nm, _ := n.(map[string]any)
		if nm == nil || nm["snow"] == nil {
			continue
		}
		if code := int(numOf(nm["snow"])); code&0xff == 0 && code>>8 >= 247 {
			fed[code>>8] = true
		}
	}
	vir, _ := dig(p.state, "print", "vir_slot").([]any)
	for _, v := range vir {
		m, _ := v.(map[string]any)
		if m == nil || m["remain_g"] == nil {
			continue
		}
		id, err := strconv.Atoi(idOf(m["id"]))
		g := int(numOf(m["remain_g"]))
		if err != nil || g < 0 || (nozzles != nil && !fed[id]) {
			continue
		}
		if key := slotKey(id<<8, p.slots); key != "" {
			out[key] = [2]int{g, int(numOf(m["remain"]))}
		}
	}
	return out
}

// trayDetails collects, per roll id, the fields a report gives for a
// loaded tray. Later reports add to earlier ones.
func trayDetails(v any, into map[string]map[string]any) {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			trayDetails(e, into)
		}
	case map[string]any:
		if uid, ok := x["tray_uuid"].(string); ok && !blankUID(uid) {
			uid = strings.ToUpper(uid)
			if into[uid] == nil {
				into[uid] = map[string]any{}
			}
			for k, e := range x {
				into[uid][k] = e
			}
		}
		for _, e := range x {
			trayDetails(e, into)
		}
	}
}

// trayTag turns the printer's description of a loaded roll into what the
// station would have read from its tag, plus the printer's estimate of how
// much is left, in percent.
func trayTag(uid string, d map[string]any) (*bambu.Tag, *int) {
	str := func(k string) string { s, _ := d[k].(string); return strings.TrimSpace(s) }
	num := func(k string) float64 {
		switch x := d[k].(type) {
		case float64:
			return x
		case string:
			f, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
			return f
		}
		return 0
	}
	// Stored in lower case, as the station reads it, so a later scan of
	// the same roll finds this record.
	t := &bambu.Tag{TrayUID: strings.ToLower(uid), TagUID: strings.ToLower(str("tag_uid")),
		MaterialID: str("tray_info_idx"), VariantID: str("tray_id_name"), Material: str("tray_type"), Detail: str("tray_sub_brands"),
		ColorHex: strings.ToLower(str("tray_color")), NominalG: int(num("tray_weight")), DiameterMM: num("tray_diameter"),
		DryTempC: int(num("drying_temp")), DryHours: int(num("drying_time")), BedTempC: int(num("bed_temp")),
		HotendMinC: int(num("nozzle_temp_min")), HotendMaxC: int(num("nozzle_temp_max")), LengthM: int(num("total_len") / 1000)}
	if len(t.TagUID) > 8 {
		t.TagUID = t.TagUID[:8]
	}
	if t.Detail == "" {
		t.Detail = t.Material
	}
	if t.NominalG == 0 {
		t.NominalG = 1000
	}
	if cols, ok := d["cols"].([]any); ok && len(cols) > 1 {
		t.Color2Hex, _ = cols[1].(string)
		t.Color2Hex = strings.ToLower(t.Color2Hex)
	}
	var remain *int
	if _, ok := d["remain"]; ok && num("remain") >= 0 {
		r := int(num("remain"))
		remain = &r
	}
	return t, remain
}

// addFromPrinter puts loaded rolls the inventory does not have into it,
// as in the printer: the one with the given id, or all of them when it is
// blank. It returns how many were added.
func (s *Server) addFromPrinter(uid string) (int, error) {
	p := s.printer
	p.mu.Lock()
	var tags []*bambu.Tag
	var remains []*int
	var slots []string
	for k, u := range p.slots {
		if blankUID(u) || (uid != "" && !strings.EqualFold(u, uid)) || p.detail[u] == nil {
			continue
		}
		unit, tray, _ := strings.Cut(k, "/")
		tag, remain := trayTag(u, p.detail[u])
		tags, remains, slots = append(tags, tag), append(remains, remain), append(slots, slotName(unit, tray))
	}
	p.mu.Unlock()
	if uid != "" && len(tags) == 0 {
		return 0, badRequest{errors.New("the printer does not report that roll as loaded")}
	}
	added := 0
	s.mu.Lock()
	for i, tag := range tags {
		ok, err := s.addPrinterRoll(tag, remains[i], slots[i])
		if err != nil {
			s.mu.Unlock()
			return added, err
		}
		if ok {
			added++
		}
	}
	s.mu.Unlock()
	return added, p.refresh()
}

// addPrinterRoll adds one roll, unless the inventory already has it. The
// caller holds s.mu.
func (s *Server) addPrinterRoll(tag *bambu.Tag, remain *int, slot string) (bool, error) {
	var n int
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM spools WHERE UPPER(tray_uid) = UPPER(?)`, tag.TrayUID).Scan(&n); err != nil || n > 0 {
		return false, err
	}
	id, created, _, err := s.store.UpsertTag(tag, "spool")
	if err != nil {
		return false, err
	}
	// It may be one of the rolls waiting on the purchases stack, which
	// gives it a cost.
	if created {
		item, err := s.store.MatchPending(tag.VariantID, tag.Detail)
		if err != nil {
			return false, err
		}
		if item != nil {
			if err := s.store.LinkSpool(id, item.ID); err != nil && !errors.Is(err, ErrNonePending) {
				return false, err
			}
		}
	}
	sp, err := s.store.Spool(id)
	if err != nil {
		return false, err
	}
	states, err := s.store.States()
	if err != nil {
		return false, err
	}
	// It is loaded, so it is open; part-used if the printer says so.
	state := defaultState(states, sp.Form, false)
	if used := usedState(states); used != nil && remain != nil && *remain < 100 {
		state = used
	}
	if state != nil {
		if err := s.store.setState(sp, state); err != nil {
			return false, err
		}
	}
	return true, s.store.Exec(`UPDATE spools SET in_printer = 1, printer_slot = ?, slot_id = NULL, updated_at = ? WHERE id = ?`, slot, now(), id)
}

func (s *Server) handlePrinterAdd(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TrayUID string `json:"tray_uid"` // blank adds every loaded roll the inventory lacks
	}
	if !readJSON(w, r, &req) {
		return
	}
	n, err := s.addFromPrinter(req.TrayUID)
	var br badRequest
	if errors.As(err, &br) {
		fail(w, http.StatusUnprocessableEntity, "%v", br.error)
		return
	}
	if err != nil {
		failErr(w, err)
		return
	}
	s.printer.mu.Lock()
	st := s.printer.status
	s.printer.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"added": n, "printer": st})
}

// applyTrays brings the inventory in line with what the printer has loaded.
// It acts only on changes since the last report it saw: a roll that appears
// in the printer is checked out, and one that disappears is checked in,
// without a slot until it is next scanned. Acting on changes matters
// because the printer keeps showing a slot's last roll after it is pulled
// out, and a roll scanned back at the station must stay on its rack.
//
// other says what the remaining slots hold: "empty", or "unread" for a roll
// whose tag the printer could not read. A roll whose slot turns unread is
// taken to be still there, since a tag that fails to read is far likelier
// than a swap for an untagged roll.
func (s *Server) applyTrays(loaded map[string]string, other map[string]string) ([]PrinterTray, error) {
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
	for uid, slot := range before {
		if _, still := loaded[uid]; still {
			continue
		}
		if other[slot] == "unread" {
			loaded[uid] = slot // the printer lost sight of its tag; keep it where it was
			continue
		}
		// Only if the printer link put it there; a roll checked out at
		// the station is left alone.
		if err := s.store.Exec(`UPDATE spools SET in_printer = 0, printer_slot = '', updated_at = ?
			WHERE UPPER(tray_uid) = ? AND in_printer = 1 AND printer_slot <> ''`, now(), uid); err != nil {
			return nil, err
		}
	}
	// A roll put in a slot by hand leaves when the printer shows that slot
	// empty or holding another roll.
	at := map[string]string{}
	for uid, slot := range loaded {
		at[slot] = uid
	}
	rows, err := s.store.db.Query(`SELECT id, UPPER(tray_uid), printer_slot FROM spools WHERE in_printer = 1 AND printer_slot <> ''`)
	if err != nil {
		return nil, err
	}
	var gone []int64
	for rows.Next() {
		var id int64
		var uid, slot string
		if err := rows.Scan(&id, &uid, &slot); err != nil {
			rows.Close()
			return nil, err
		}
		if holder, taken := at[slot]; other[slot] == "empty" || (taken && holder != uid) {
			gone = append(gone, id)
		}
	}
	rows.Close()
	for _, id := range gone {
		if err := s.store.checkIn(id); err != nil {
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
	s.printer.countTrays()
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
