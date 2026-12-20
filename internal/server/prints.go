package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The printer does not say how much filament a print used, and on the H3C
// the trays of its filament unit always read full. It does keep a running
// count of the grams left per slot beside them (see virRemain), so how far
// that fell between a print's start and end is what the print used. Failing
// that, the printer says which slot fed each of the project's filaments, and
// the grams come from the print's sliced file, uploaded by hand, or for a
// print started from MakerWorld from the grams MakerWorld lists for that
// profile's plate (the designer's slice, not this printer's). All are
// estimates, which the next weighing of the roll replaces.

// printJob is a print in progress, as last reported.
type printJob struct {
	JobID     string
	Name      string
	DesignID  int64
	ProfileID int64
	Plate     int
	Mapping   []int             // project filament number - 1 -> slot code
	Slots     map[string]string // slot key -> tray uid, when it started
	StartG    map[string]int    // slot key -> grams the printer counted as left, when it started
	Used      []pendingUse      // what the printer's own count fell by, once it has ended
	Checked   bool              // the loaded rolls have been checked against what it needs
	Short     []string          // the rolls that will not last it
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

// trackJob follows the job in the merged state. While a print runs it keeps
// a copy of what identifies it, since a printer clears those fields
// afterwards. When the print ends it returns that copy and how far the
// print got, in percent. The caller holds p.mu.
func (p *printerLink) trackJob() (*printJob, int) {
	pr, _ := p.state["print"].(map[string]any)
	if pr == nil {
		return nil, 0
	}
	state, _ := pr["gcode_state"].(string)
	defer func() { p.lastState = state }()
	switch state {
	case "RUNNING", "PREPARE", "PAUSE":
		job := &printJob{JobID: idOf(pr["job_id"]), DesignID: numOf(pr["design_id"]), ProfileID: numOf(pr["profile_id"]),
			Plate: int(numOf(pr["plate_idx"])), Slots: map[string]string{}}
		job.Name, _ = pr["subtask_name"].(string)
		if job.JobID == "" || job.JobID == "0" {
			// A print sent over the local network has no job number.
			job.JobID = ""
			for _, k := range []string{"subtask_id", "task_id"} {
				if id := idOf(pr[k]); id != "" && id != "0" {
					job.JobID = "task-" + id
					break
				}
			}
			if job.JobID == "" {
				if p.job != nil && p.job.Name == job.Name && strings.HasPrefix(p.job.JobID, "local-") {
					job.JobID = p.job.JobID
				} else {
					job.JobID = fmt.Sprintf("local-%d", time.Now().UnixNano())
				}
			}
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
		job.StartG = map[string]int{}
		for k, v := range p.virRemain() {
			job.StartG[k] = v[0]
		}
		if p.job != nil && p.job.JobID == job.JobID && len(p.job.StartG) > 0 {
			job.StartG = p.job.StartG
		}
		if p.job != nil && p.job.JobID == job.JobID {
			job.Checked, job.Short = p.job.Checked, p.job.Short
		}
		// Once the printer has said which slot feeds what, see whether the
		// rolls will last. A job found already well under way, as after
		// this server restarts, is left alone: the rolls have been drawn
		// on since and the sum would be wrong.
		if !job.Checked && len(job.Mapping) > 0 {
			job.Checked = true
			if numOf(pr["mc_percent"]) <= 3 {
				started := *job
				p.started = &started
			}
		}
		if state == "PAUSE" && (p.lastState == "RUNNING" || p.lastState == "PREPARE") {
			p.paused = job.Name
		}
		p.job = job
	case "FINISH", "FAILED":
		if p.job == nil {
			return nil, 0
		}
		done := p.job
		p.job = nil
		end := p.virRemain()
		keys := make([]string, 0, len(done.StartG))
		for k := range done.StartG {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			e, ok := end[k]
			if !ok || done.StartG[k]-e[0] <= 0 {
				continue
			}
			unit, tray, _ := strings.Cut(k, "/")
			u := PrintUse{Slot: slotName(unit, tray), Grams: done.StartG[k] - e[0]}
			if d := p.detail[strings.ToUpper(done.Slots[k])]; d != nil {
				u.Filament, _ = d["tray_type"].(string)
				if c, _ := d["tray_color"].(string); len(c) >= 6 {
					u.ColorHex = strings.ToLower(c[:6])
				}
			}
			done.Used = append(done.Used, pendingUse{PrintUse: u, uid: done.Slots[k]})
		}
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
	Source    string     `json:"source"`  // "slice", "makerworld", or "" while nothing is counted
	Pending   bool       `json:"pending"` // waiting for a sliced file
	Grams     int        `json:"grams"`
	CostCents *int       `json:"cost_cents"` // nil unless every roll's price is known
	Uses      []PrintUse `json:"uses"`
}

// pendingUse is a use on its way to being saved, with the roll it falls
// on: by inventory id when chosen by hand, else by the tray uid.
type pendingUse struct {
	PrintUse
	uid     string
	spoolID int64
}

// jobUses shares a plate's filaments out over the rolls a job's slot
// mapping names.
func jobUses(fils []SliceFilament, mapping []int, slots map[string]string, percent int) []pendingUse {
	var uses []pendingUse
	for _, f := range fils {
		u := PrintUse{Filament: f.Type, ColorHex: f.ColorHex, Grams: int(math.Round(f.UsedG * float64(percent) / 100))}
		key := ""
		if f.Slot >= 1 && f.Slot <= len(mapping) {
			key = slotKey(mapping[f.Slot-1], slots)
		}
		if key != "" {
			unit, tray, _ := strings.Cut(key, "/")
			u.Slot = slotName(unit, tray)
		}
		uses = append(uses, pendingUse{PrintUse: u, uid: slots[key]})
	}
	return uses
}

// slicePlate picks the plate a job printed out of a sliced file.
func slicePlate(plates []SlicePlate, index int) *SlicePlate {
	for i := range plates {
		if plates[i].Index == index {
			return &plates[i]
		}
	}
	if len(plates) == 1 {
		return &plates[0]
	}
	return nil
}

const needSlice = "Nothing counted yet: upload this print's sliced file to count its filament."

// figures finds what a job used: by how far the printer's own count of each
// slot fell, on a printer that keeps one; else from an uploaded sliced file
// of the same name; else from MakerWorld when the print came from there.
func (s *Server) figures(job *printJob, percent int) (uses []pendingUse, source, note string) {
	if len(job.Used) > 0 {
		return job.Used, "printer", ""
	}
	if sl, err := s.store.SliceNamed(job.Name); err == nil && sl != nil {
		if pl := slicePlate(sl.Plates, job.Plate); pl != nil {
			return jobUses(pl.Filaments, job.Mapping, job.Slots, percent), "slice", ""
		}
		return nil, "", fmt.Sprintf("The uploaded sliced file has no plate %d. Upload that plate's sliced file to count its filament.", job.Plate)
	}
	if job.DesignID == 0 || job.ProfileID == 0 {
		return nil, "", needSlice
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	design, err := s.mw.Design(ctx, job.DesignID)
	if err != nil {
		return nil, "", "MakerWorld could not be read. " + needSlice
	}
	for _, pf := range design.Profiles {
		if pf.ProfileID != job.ProfileID {
			continue
		}
		for _, pl := range pf.Plates {
			if pl.Index != job.Plate && len(pf.Plates) > 1 {
				continue
			}
			var fils []SliceFilament
			for _, f := range pl.Filaments {
				fils = append(fils, SliceFilament{Slot: f.Slot, Type: f.Type, ColorHex: f.ColorHex, UsedG: f.UsedG})
			}
			return jobUses(fils, job.Mapping, job.Slots, percent), "makerworld", ""
		}
	}
	return nil, "", "MakerWorld no longer lists the profile this was sliced from. " + needSlice
}

// recordPrint charges a print that has ended to the rolls that fed it. A
// print with no figures is recorded all the same, to be counted when its
// sliced file is uploaded.
func (s *Server) recordPrint(job *printJob, percent int) error {
	uses, source, note := s.figures(job, percent)
	if percent < 100 && source == "printer" {
		note = fmt.Sprintf("Stopped at %d%%.", percent)
	} else if percent < 100 {
		note = strings.TrimSpace(fmt.Sprintf("Stopped at %d%%; filament counted in proportion. %s", percent, note))
	}
	s.mu.Lock()
	id, err := s.store.savePrint(job, percent, source, note, uses)
	s.mu.Unlock()
	if err == nil && id != 0 {
		s.notifyPrintEnded(job, percent)
	}
	return err
}

// savePrint records a print once per job id; id is 0 when it was already
// there.
func (s *Store) savePrint(job *printJob, percent int, source, note string, uses []pendingUse) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	mapping, _ := json.Marshal(job.Mapping)
	slots, _ := json.Marshal(job.Slots)
	res, err := tx.Exec(`INSERT OR IGNORE INTO prints(job_id, at, name, design_id, percent, note, source, plate, mapping, slots) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		job.JobID, now(), job.Name, job.DesignID, percent, note, source, job.Plate, string(mapping), string(slots))
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil // already counted
	}
	printID, _ := res.LastInsertId()
	if err := addUses(tx, printID, uses); err != nil {
		return 0, err
	}
	return printID, tx.Commit()
}

func addUses(tx *sql.Tx, printID int64, uses []pendingUse) error {
	for _, u := range uses {
		var spoolID, cost any
		var id int64
		var c, nom *int
		err := sql.ErrNoRows
		if u.spoolID != 0 {
			err = tx.QueryRow(`SELECT id, cost_cents, nominal_g FROM spools WHERE id = ?`, u.spoolID).Scan(&id, &c, &nom)
		} else if !blankUID(u.uid) {
			err = tx.QueryRow(`SELECT id, cost_cents, nominal_g FROM spools WHERE UPPER(tray_uid) = UPPER(?)`, u.uid).Scan(&id, &c, &nom)
		}
		if err == nil {
			spoolID = id
			if c != nil && nom != nil && *nom > 0 {
				cost = (*c*u.Grams + *nom/2) / *nom
			}
			if _, err := tx.Exec(`UPDATE spools SET est_used_g = est_used_g + ?, updated_at = ? WHERE id = ?`, u.Grams, now(), id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO print_usage(print_id, spool_id, filament, color_hex, slot, grams, cost_cents) VALUES(?,?,?,?,?,?,?)`,
			printID, spoolID, u.Filament, u.ColorHex, u.Slot, u.Grams, cost); err != nil {
			return err
		}
	}
	return nil
}

// applySlice counts a recorded print that is still waiting for figures
// from a sliced file.
func (s *Store) applySlice(printID int64, sl *Slice) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var percent, plate, used int
	var source, mapping, slots string
	err = tx.QueryRow(`SELECT percent, plate, source, mapping, slots, (SELECT COUNT(*) FROM print_usage WHERE print_id = prints.id) FROM prints WHERE id = ?`,
		printID).Scan(&percent, &plate, &source, &mapping, &slots, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return badRequest{errors.New("no such print")}
	}
	if err != nil {
		return err
	}
	if source != "" || used > 0 {
		return badRequest{errors.New("that print is already counted")}
	}
	pl := slicePlate(sl.Plates, plate)
	if pl == nil {
		return badRequest{fmt.Errorf("the sliced file has no plate %d, the one this print ran", plate)}
	}
	var m []int
	sm := map[string]string{}
	json.Unmarshal([]byte(mapping), &m)
	json.Unmarshal([]byte(slots), &sm)
	note := ""
	if percent < 100 {
		note = fmt.Sprintf("Stopped at %d%%; filament counted in proportion.", percent)
	}
	if err := addUses(tx, printID, jobUses(pl.Filaments, m, sm, percent)); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE prints SET source = 'slice', note = ? WHERE id = ?`, note, printID); err != nil {
		return err
	}
	return tx.Commit()
}

// deletePrint removes a print and gives its grams back to rolls that have
// not been weighed since, whose estimate still holds them.
func (s *Store) deletePrint(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE spools SET est_used_g = MAX(0, est_used_g -
		(SELECT COALESCE(SUM(u.grams), 0) FROM print_usage u WHERE u.print_id = ?1 AND u.spool_id = spools.id))
		WHERE id IN (SELECT spool_id FROM print_usage WHERE print_id = ?1)
		AND (weighed_at IS NULL OR weighed_at < (SELECT at FROM prints WHERE id = ?1))`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM print_usage WHERE print_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM prints WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// Prints lists recorded prints, newest first.
func (s *Store) Prints() ([]Print, error) {
	rows, err := s.db.Query(`SELECT p.id, p.at, p.name, p.design_id, p.percent, p.note, p.source,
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
		if err := rows.Scan(&p.ID, &p.At, &p.Name, &p.DesignID, &p.Percent, &p.Note, &p.Source,
			&u.SpoolID, &filament, &color, &slot, &grams, &u.CostCents, &roll); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != p.ID {
			zero := 0
			p.Uses, p.CostCents = []PrintUse{}, &zero
			p.Pending = p.Source == "" && grams == nil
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

func (s *Server) handleDeletePrint(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.store.deletePrint(pathID(r)); err != nil {
		failErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
