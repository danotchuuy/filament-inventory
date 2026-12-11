package server

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The printer does not say how much filament a print used, and on the H3C
// its per-roll estimate never moves. For a print started from MakerWorld it
// does name the model and profile, and MakerWorld lists the grams of each
// filament per plate, so a finished print can be charged to the rolls that
// fed it. The figure is the designer's slice, not this printer's: an
// estimate, which the next weighing of the roll replaces.

// printJob is a MakerWorld print in progress, as last reported.
type printJob struct {
	JobID     string
	Name      string
	DesignID  int64
	ProfileID int64
	Plate     int
	Mapping   []int             // project filament number - 1 -> slot code
	Slots     map[string]string // slot key -> tray uid, when it started
}

func numOf(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	}
	return 0
}

// trackJob follows the job in the merged state. While a MakerWorld print
// runs it keeps a copy of what identifies it, since a printer clears those
// fields afterwards. When the print ends it returns that copy and how far
// the print got, in percent. The caller holds p.mu.
func (p *printerLink) trackJob() (*printJob, int) {
	pr, _ := p.state["print"].(map[string]any)
	if pr == nil {
		return nil, 0
	}
	state, _ := pr["gcode_state"].(string)
	switch state {
	case "RUNNING", "PREPARE", "PAUSE":
		job := &printJob{JobID: idOf(pr["job_id"]), DesignID: numOf(pr["design_id"]), ProfileID: numOf(pr["profile_id"]),
			Plate: int(numOf(pr["plate_idx"])), Slots: map[string]string{}}
		job.Name, _ = pr["subtask_name"].(string)
		if job.DesignID == 0 || job.ProfileID == 0 || job.JobID == "" || job.JobID == "0" {
			p.job = nil
			return nil, 0
		}
		if m, ok := pr["mapping"].([]any); ok {
			for _, v := range m {
				job.Mapping = append(job.Mapping, int(numOf(v)))
			}
		}
		for k, uid := range p.slots {
			job.Slots[k] = uid
		}
		// A roll swapped in mid-print is not known; the first sight of
		// the job decides which rolls it is charged to.
		if p.job != nil && p.job.JobID == job.JobID && len(p.job.Slots) > 0 {
			job.Slots = p.job.Slots
		}
		p.job = job
	case "FINISH", "FAILED":
		if p.job == nil {
			return nil, 0
		}
		done := p.job
		p.job = nil
		percent := 100
		if state == "FAILED" {
			percent = int(min(max(numOf(pr["mc_percent"]), 0), 100))
		}
		return done, percent
	}
	return nil, 0
}

// slotKey turns a slot code from a job's mapping into the key of the slot
// it means, or "" for none. A code is a unit number in its high byte and a
// tray in its low one. The H3C instead numbers the nine trays of its
// built-in unit as units of their own, counting down from 255.
func slotKey(code int, slots map[string]string) string {
	hi, lo := code>>8&0xff, code&0xff
	if code == 0xffff || code < 0 {
		return ""
	}
	if hi >= 247 {
		for k := range slots {
			unit, _, _ := strings.Cut(k, "/")
			if u, err := strconv.Atoi(unit); err == nil && u >= 32 && u < 128 {
				return fmt.Sprintf("%s/%d", unit, 255-hi)
			}
		}
		return ""
	}
	return fmt.Sprintf("%d/%d", hi, lo)
}

// PrintUse is one filament of a print and the roll it was charged to.
type PrintUse struct {
	SpoolID   *int64 `json:"spool_id"` // nil when the roll is not in the inventory
	Filament  string `json:"filament"`
	ColorHex  string `json:"color_hex"`
	Slot      string `json:"slot"`
	Grams     int    `json:"grams"`
	CostCents *int   `json:"cost_cents"`
}

type Print struct {
	ID        int64      `json:"id"`
	At        string     `json:"at"`
	Name      string     `json:"name"`
	DesignID  int64      `json:"design_id"`
	Percent   int        `json:"percent"`
	Note      string     `json:"note"`
	Grams     int        `json:"grams"`
	CostCents *int       `json:"cost_cents"` // nil unless every roll's price is known
	Uses      []PrintUse `json:"uses"`
}

// recordPrint charges a print that has ended to the rolls that fed it.
func (s *Server) recordPrint(job *printJob, percent int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	design, err := s.mw.Design(ctx, job.DesignID)
	if err != nil {
		return err
	}
	var uses []pendingUse
	note := ""
	found := false
	for _, pf := range design.Profiles {
		if pf.ProfileID != job.ProfileID {
			continue
		}
		for _, pl := range pf.Plates {
			if pl.Index != job.Plate && len(pf.Plates) > 1 {
				continue
			}
			found = true
			for _, f := range pl.Filaments {
				u := PrintUse{Filament: f.Type, ColorHex: f.ColorHex, Grams: int(math.Round(f.UsedG * float64(percent) / 100))}
				key := ""
				if f.Slot >= 1 && f.Slot <= len(job.Mapping) {
					key = slotKey(job.Mapping[f.Slot-1], job.Slots)
				}
				if key != "" {
					unit, tray, _ := strings.Cut(key, "/")
					u.Slot = slotName(unit, tray)
				}
				uses = append(uses, withUID(u, job.Slots[key]))
			}
			break
		}
	}
	if !found {
		note = "MakerWorld no longer lists the profile this was sliced from, so no filament was counted."
	}
	if percent < 100 {
		note = strings.TrimSpace(fmt.Sprintf("Stopped at %d%%; filament counted in proportion. %s", percent, note))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store.savePrint(job, percent, note, uses)
}

// withUID carries the tray uid alongside a use until it is saved.
type pendingUse struct {
	PrintUse
	uid string
}

func withUID(u PrintUse, uid string) pendingUse { return pendingUse{u, uid} }

func (s *Store) savePrint(job *printJob, percent int, note string, uses []pendingUse) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT OR IGNORE INTO prints(job_id, at, name, design_id, percent, note) VALUES(?,?,?,?,?,?)`,
		job.JobID, now(), job.Name, job.DesignID, percent, note)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil // already counted
	}
	printID, _ := res.LastInsertId()
	for _, u := range uses {
		var spoolID, cost any
		if !blankUID(u.uid) {
			var id int64
			var c, nom *int
			err := tx.QueryRow(`SELECT id, cost_cents, nominal_g FROM spools WHERE UPPER(tray_uid) = UPPER(?)`, u.uid).Scan(&id, &c, &nom)
			if err == nil {
				spoolID = id
				if c != nil && nom != nil && *nom > 0 {
					cost = (*c*u.Grams + *nom/2) / *nom
				}
				if _, err := tx.Exec(`UPDATE spools SET est_used_g = est_used_g + ?, updated_at = ? WHERE id = ?`, u.Grams, now(), id); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(`INSERT INTO print_usage(print_id, spool_id, filament, color_hex, slot, grams, cost_cents) VALUES(?,?,?,?,?,?,?)`,
			printID, spoolID, u.Filament, u.ColorHex, u.Slot, u.Grams, cost); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Prints lists recorded prints, newest first.
func (s *Store) Prints() ([]Print, error) {
	rows, err := s.db.Query(`SELECT p.id, p.at, p.name, p.design_id, p.percent, p.note,
		u.spool_id, u.filament, u.color_hex, u.slot, u.grams, u.cost_cents,
		COALESCE(TRIM(sp.detail || ' ' || sp.color_name), '')
		FROM prints p LEFT JOIN print_usage u ON u.print_id = p.id LEFT JOIN spools sp ON sp.id = u.spool_id
		ORDER BY p.id DESC, u.id LIMIT 2000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Print{}
	for rows.Next() {
		var p Print
		var u PrintUse
		var filament, color, slot, roll *string
		var grams *int
		if err := rows.Scan(&p.ID, &p.At, &p.Name, &p.DesignID, &p.Percent, &p.Note,
			&u.SpoolID, &filament, &color, &slot, &grams, &u.CostCents, &roll); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != p.ID {
			zero := 0
			p.Uses, p.CostCents = []PrintUse{}, &zero
			out = append(out, p)
		}
		if grams == nil {
			continue
		}
		u.Filament, u.ColorHex, u.Slot, u.Grams = *filament, *color, *slot, *grams
		if roll != nil && *roll != "" {
			u.Filament = *roll
		}
		cur := &out[len(out)-1]
		cur.Uses, cur.Grams = append(cur.Uses, u), cur.Grams+u.Grams
		if u.CostCents == nil {
			cur.CostCents = nil
		} else if cur.CostCents != nil {
			*cur.CostCents += *u.CostCents
		}
	}
	return out, rows.Err()
}

func (s *Server) handlePrints(w http.ResponseWriter, r *http.Request) {
	l, err := s.store.Prints()
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}
