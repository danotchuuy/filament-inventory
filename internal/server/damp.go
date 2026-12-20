package server

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
)

// ---- moisture ----
//
// A roll takes up moisture from the air around it, faster the damper the
// air and the thirstier the plastic. Each roll carries a count of hours
// spent in room air, or the equal of it: time in a sealed or kept-dry
// state adds nothing, time in the printer's filament unit adds by the
// humidity the unit reports, and time anywhere else adds by the humidity
// of the room, which is a setting. A roll
// is due for drying when the count passes the limit for its material.

// A dampClass is how one family of materials takes up moisture.
type dampClass struct {
	Name string
	// SafePct is the relative humidity at or below which the material is
	// taken to gain nothing.
	SafePct float64
	// Share scales the drying limit set on the Settings page, which is
	// the days PETG may spend in room air: 1 for PETG itself.
	Share float64
}

// refPct is the humidity the limits are given for: a material's days are
// days in air this damp. The room's own humidity is a setting.
const refPct = 50

// These are rules of thumb, not manufacturers' figures.
var (
	dampNylon = dampClass{"nylon, PVA", 10, 2.0 / 30}
	dampTPU   = dampClass{"TPU, PC", 15, 7.0 / 30}
	dampPETG  = dampClass{"PETG", 20, 1}
	dampABS   = dampClass{"ABS, ASA", 25, 1.5}
	dampPLA   = dampClass{"PLA and others", 30, 3}
)

var dampPrefixes = []struct {
	prefix string
	class  dampClass
}{
	{"PVA", dampNylon}, {"BVOH", dampNylon}, {"PPA", dampNylon}, {"PA", dampNylon},
	{"TPU", dampTPU}, {"PC", dampTPU},
	{"PETG", dampPETG}, {"PET", dampPETG},
	{"ABS", dampABS}, {"ASA", dampABS}, {"PPS", dampABS},
}

// dampClassOf picks the class from a roll's material and product names.
func dampClassOf(material, detail string) dampClass {
	for _, name := range []string{material, detail} {
		name = strings.ToUpper(strings.TrimSpace(name))
		for _, p := range dampPrefixes {
			rest, ok := strings.CutPrefix(name, p.prefix)
			// "PA6-CF" and "PA12" are nylons; "PLA" and "PCTG" are not PA or PC.
			if ok && (rest == "" || rest[0] == ' ' || rest[0] == '-' || (p.prefix == "PA" && rest[0] >= '0' && rest[0] <= '9')) {
				return p.class
			}
		}
	}
	return dampPLA
}

// limitH is the hours of room air a material may take before it is due
// for drying; 0 when the flag is switched off.
func (c dampClass) limitH(days int) float64 {
	return float64(days) * 24 * c.Share
}

// rate is how fast the count runs in air of the given humidity, against
// air at refPct as 1.
func (c dampClass) rate(humidityPct float64) float64 {
	return min(max((humidityPct-c.SafePct)/(refPct-c.SafePct), 0), 2)
}

// needsDry reports whether an open roll has taken up enough moisture to
// be due for drying.
func needsDry(p *Spool, days int) bool {
	if p.Archived || p.Sealed || days <= 0 {
		return false
	}
	return p.DampH > dampClassOf(p.Material, p.Detail).limitH(days)
}

// zoneFor finds the climate zone a printer slot is in.
func zoneFor(slot string, zones []PrinterZone) *PrinterZone {
	for i := range zones {
		for _, name := range zones[i].Slots {
			if slot == name || strings.HasPrefix(slot, name+" / ") {
				return &zones[i]
			}
		}
	}
	return nil
}

// dampRate is how fast a roll's count runs where it is now, and whether
// it is being dried there.
func dampRate(p *Spool, zones []PrinterZone, roomPct int) (rate float64, drying bool) {
	class := dampClassOf(p.Material, p.Detail)
	room := class.rate(float64(roomPct))
	if p.InPrinter {
		// In the printer the wrapping or bag is off, whatever state the
		// roll was last weighed in.
		if z := zoneFor(p.PrinterSlot, zones); z != nil {
			if z.Drying {
				return 0, true
			}
			if z.HumidityPct != nil {
				return class.rate(*z.HumidityPct), false
			}
		}
		return room, false
	}
	if p.Sealed || p.KeptDry {
		return 0, false
	}
	return room, false
}

// dampStep moves every roll's count on to the given time. zones are the
// filament units' latest readings; nil when none are known.
func (s *Server) dampStep(at time.Time, zones []PrinterZone) error {
	st, err := s.store.Settings()
	if err != nil {
		return err
	}
	rolls, err := s.store.Spools(`WHERE p.archived = 0`)
	if err != nil {
		return err
	}
	stamp := at.UTC().Format(time.RFC3339)
	for i := range rolls {
		p := &rolls[i]
		rate, drying := dampRate(p, zones, st.RoomPct)
		class := dampClassOf(p.Material, p.Detail)
		count, dried := p.DampH, false
		var since time.Time
		if p.DampAt != nil {
			since, _ = time.Parse(time.RFC3339, *p.DampAt)
		}
		if since.IsZero() {
			// First look at this roll: the time since it was opened or
			// last dried is taken to have passed where it is now.
			for _, t := range []*string{p.OpenedAt, p.DriedAt} {
				if t == nil {
					continue
				}
				if v, err := time.Parse(time.RFC3339, *t); err == nil && v.After(since) {
					since = v
				}
			}
			count = 0
			if since.IsZero() || drying {
				since = at
			}
		}
		h := max(at.Sub(since).Hours(), 0)
		switch {
		case drying:
			// A full drying run, by the hours on the roll's tag, clears
			// the count; part of one clears that share. A long gap between
			// looks is not taken to have been drying throughout.
			need := float64(p.DryHours)
			if need <= 0 {
				need = 8
			}
			// A roll past its limit is no wetter, for this, than one at it.
			limit := class.limitH(st.DryDays)
			count = min(count, limit) - limit*min(h, 0.5)/need
			if count <= 0 {
				count, dried = 0, p.DampH > 0
			}
		default:
			count += h * rate
		}
		if st.DryDays > 0 && !p.Sealed && !p.NeedsDry && count > class.limitH(st.DryDays) {
			s.notify("Roll needs drying", strings.TrimSpace(fmt.Sprintf("%s %s (%s) has taken up enough moisture to want drying: %d °C for %d h.",
				p.Detail, p.ColorName, whereText(p), p.DryTempC, p.DryHours)))
		}
		q, args := `UPDATE spools SET damp_h = ?, damp_at = ?, damp_rate = ? WHERE id = ?`, []any{count, stamp, rate, p.ID}
		if dried {
			q, args = `UPDATE spools SET damp_h = ?, damp_at = ?, damp_rate = ?, dried_at = ? WHERE id = ?`, []any{count, stamp, rate, stamp, p.ID}
		}
		if err := s.store.Exec(q, args...); err != nil {
			return err
		}
	}
	return nil
}

// dampZones returns the filament units' climate readings. The last ones
// seen are kept, so a printer that is switched off, or a restart of this
// server, does not make the rolls inside count as sitting in room air.
func (s *Server) dampZones() []PrinterZone {
	s.printer.mu.Lock()
	zones := s.printer.now().Zones
	s.printer.mu.Unlock()
	const key = "damp_zones"
	if len(zones) > 0 {
		if b, err := json.Marshal(zones); err == nil {
			s.store.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(b))
		}
		return zones
	}
	var saved string
	if err := s.store.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&saved); err == nil {
		json.Unmarshal([]byte(saved), &zones)
		for i := range zones {
			zones[i].Drying = false // nothing says a drying run is still going
		}
	}
	return zones
}

// dampLoop keeps the counts moving. It waits a minute first so the
// printer link has had time to say what humidity its units are at.
func (s *Server) dampLoop() {
	for {
		time.Sleep(time.Minute)
		zones := s.dampZones()
		s.checkDamp(zones)
		if err := s.dampStep(time.Now(), zones); err != nil {
			log.Printf("moisture count: %v", err)
		}
		time.Sleep(4 * time.Minute)
	}
}

// whereText says where a roll is, for a notice.
func whereText(p *Spool) string {
	switch {
	case p.InPrinter && p.PrinterSlot != "":
		return "in the printer, " + p.PrinterSlot
	case p.InPrinter:
		return "in the printer"
	case p.Location != "":
		return p.Location
	}
	return "not placed"
}
