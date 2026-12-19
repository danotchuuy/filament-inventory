package server

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ---- drying ----

// Materials that take up enough moisture from the air to print badly.
var thirsty = []string{"PA", "PPA", "PPS", "PC", "PVA", "BVOH", "TPU", "PETG", "PET", "ABS", "ASA"}

func moistureSensitive(material, detail string) bool {
	for _, name := range []string{material, detail} {
		name = strings.ToUpper(name)
		for _, m := range thirsty {
			if name == m || strings.HasPrefix(name, m+" ") || strings.HasPrefix(name, m+"-") || (m == "PA" && strings.HasPrefix(name, "PA")) {
				return true
			}
		}
	}
	return false
}

// needsDry reports whether an open roll of a moisture-sensitive material
// has gone longer than the limit since it was opened or last dried.
func needsDry(p *Spool, days int) bool {
	if p.Archived || p.Sealed || days <= 0 || !moistureSensitive(p.Material, p.Detail) {
		return false
	}
	var since time.Time
	for _, at := range []*string{p.OpenedAt, p.DriedAt} {
		if at == nil {
			continue
		}
		if t, err := time.Parse(time.RFC3339, *at); err == nil && t.After(since) {
			since = t
		}
	}
	return !since.IsZero() && time.Since(since) > time.Duration(days)*24*time.Hour
}

// ---- taking rolls out and putting empties away ----

// checkOut marks a roll as gone to the printer and frees its rack slot.
func (s *Store) checkOut(id int64, printerSlot string) error {
	return s.Exec(`UPDATE spools SET in_printer = 1, printer_slot = ?, slot_id = NULL, updated_at = ? WHERE id = ?`, printerSlot, now(), id)
}

// checkIn marks a roll as back from the printer. It has no slot until one
// is assigned.
func (s *Store) checkIn(id int64) error {
	return s.Exec(`UPDATE spools SET in_printer = 0, printer_slot = '', updated_at = ? WHERE id = ?`, now(), id)
}

// archive retires a roll. A used-up one that was on a spool leaves an
// empty spool behind, which is counted for loading refills onto later.
func (s *Store) archive(sp *Spool) error {
	if err := s.Exec(`UPDATE spools SET archived = 1, archived_at = COALESCE(archived_at, ?), slot_id = NULL, in_printer = 0, printer_slot = '', updated_at = ? WHERE id = ?`, now(), now(), sp.ID); err != nil {
		return err
	}
	if sp.Empty && sp.Form == "spool" && !sp.Archived {
		return s.addEmptySpools(1)
	}
	return nil
}

// ---- what to order ----

type Reorder struct {
	Detail        string `json:"detail"`
	ColorHex      string `json:"color_hex"`
	ColorName     string `json:"color_name"`
	VariantID     string `json:"variant_id"`
	MinG          int    `json:"min_g"` // keep at least this much; 0 for no minimum
	StockG        int    `json:"stock_g"`
	Rolls         int    `json:"rolls"`
	IncomingRolls int    `json:"incoming_rolls"`
	IncomingG     int    `json:"incoming_g"`
	ShortG        int    `json:"short_g"`
	OrderRolls    int    `json:"order_rolls"` // 1 kg rolls that would cover the shortfall
}

// Reorders lists every filament in stock or with a minimum set, with what
// is on hand, what is on its way, and how far below its minimum it is.
func (s *Store) Reorders() ([]*Reorder, error) {
	all, err := s.Spools(`WHERE p.archived = 0`)
	if err != nil {
		return nil, err
	}
	key := func(detail, hex string) string { return strings.ToLower(detail) + "|" + strings.ToLower(hex) }
	idx := map[string]*Reorder{}
	out := []*Reorder{}
	get := func(detail, hex, name, variant string) *Reorder {
		r := idx[key(detail, hex)]
		if r == nil {
			r = &Reorder{Detail: detail, ColorHex: hex, ColorName: name, VariantID: variant}
			idx[key(detail, hex)] = r
			out = append(out, r)
		}
		if r.VariantID == "" {
			r.VariantID = variant
		}
		return r
	}
	for _, sp := range all {
		r := get(sp.Detail, sp.ColorHex, sp.ColorName, sp.VariantID)
		r.Rolls++
		if sp.RemainingG != nil {
			r.StockG += *sp.RemainingG
		}
	}
	rows, err := s.db.Query(`SELECT detail, color_hex, color_name, variant_id, min_g FROM minimums`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var detail, hex, name, variant string
		var minG int
		if err := rows.Scan(&detail, &hex, &name, &variant, &minG); err != nil {
			return nil, err
		}
		get(detail, hex, name, variant).MinG = minG
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	orders, err := s.Orders()
	if err != nil {
		return nil, err
	}
	for _, o := range orders {
		for _, it := range o.Items {
			if it.Box || it.Pending <= 0 {
				continue
			}
			for _, r := range out {
				byCode := sameCode(it.Code, r.VariantID)
				byName := it.Code == "" && strings.EqualFold(it.Product, r.Detail) && strings.EqualFold(it.Name, r.ColorName)
				if byCode || byName {
					r.IncomingRolls += it.Pending
					r.IncomingG += it.Pending * it.NominalG
					break
				}
			}
		}
	}
	for _, r := range out {
		if r.MinG > 0 {
			r.ShortG = max(r.MinG-r.StockG-r.IncomingG, 0)
			r.OrderRolls = (r.ShortG + 999) / 1000
		}
	}
	// What needs ordering first, then by name.
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].ShortG > 0) != (out[j].ShortG > 0) {
			return out[i].ShortG > 0
		}
		return strings.ToLower(out[i].Detail+out[i].ColorName) < strings.ToLower(out[j].Detail+out[j].ColorName)
	})
	return out, nil
}

func (s *Server) handleReorder(w http.ResponseWriter, r *http.Request) {
	l, err := s.store.Reorders()
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (s *Server) handlePutMinimum(w http.ResponseWriter, r *http.Request) {
	var req Reorder
	if !readJSON(w, r, &req) {
		return
	}
	if req.Detail = strings.TrimSpace(req.Detail); req.Detail == "" || req.MinG < 0 || req.MinG > 1000000 {
		fail(w, http.StatusBadRequest, "a minimum needs a filament and 0-1000000 g")
		return
	}
	var err error
	if req.MinG == 0 {
		err = s.store.Exec(`DELETE FROM minimums WHERE detail = ? AND color_hex = ?`, req.Detail, req.ColorHex)
	} else {
		err = s.store.Exec(`INSERT INTO minimums(detail, color_hex, color_name, variant_id, min_g) VALUES(?,?,?,?,?)
			ON CONFLICT(detail, color_hex) DO UPDATE SET min_g = excluded.min_g, color_name = excluded.color_name,
			variant_id = CASE WHEN excluded.variant_id <> '' THEN excluded.variant_id ELSE variant_id END`,
			req.Detail, req.ColorHex, req.ColorName, strings.ToUpper(req.VariantID), req.MinG)
	}
	if err != nil {
		failErr(w, err)
		return
	}
	s.handleReorder(w, r)
}

// ---- usage history ----

type UsageLine struct {
	Detail    string `json:"detail"`
	ColorName string `json:"color_name"`
	ColorHex  string `json:"color_hex"`
	Grams     int    `json:"grams"`
	CostCents int    `json:"cost_cents"` // of the rolls whose cost is known
}

type UsageMonth struct {
	Month     string       `json:"month"` // YYYY-MM
	Grams     int          `json:"grams"`
	CostCents int          `json:"cost_cents"`
	Filaments []*UsageLine `json:"filaments"`
}

// Usage adds up, month by month, how much filament came off the rolls: the
// drop between one weighing of a roll and its next.
func (s *Store) Usage() ([]*UsageMonth, error) {
	rows, err := s.db.Query(`SELECT w.spool_id, w.net_g, w.at, p.detail, p.color_name, p.color_hex, p.cost_cents, p.nominal_g
		FROM weighings w JOIN spools p ON p.id = w.spool_id WHERE w.net_g IS NOT NULL ORDER BY w.spool_id, w.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	months := map[string]*UsageMonth{}
	lines := map[string]*UsageLine{}
	out := []*UsageMonth{}
	var lastSpool int64
	lastNet := 0
	for rows.Next() {
		var spool int64
		var net, nominal int
		var at, detail, name, hex string
		var cost *int
		if err := rows.Scan(&spool, &net, &at, &detail, &name, &hex, &cost, &nominal); err != nil {
			return nil, err
		}
		used := lastNet - net
		first := spool != lastSpool
		lastSpool, lastNet = spool, net
		if first || used <= 0 || len(at) < 7 {
			continue
		}
		m := months[at[:7]]
		if m == nil {
			m = &UsageMonth{Month: at[:7], Filaments: []*UsageLine{}}
			months[at[:7]] = m
			out = append(out, m)
		}
		k := at[:7] + "|" + strings.ToLower(detail) + "|" + hex
		l := lines[k]
		if l == nil {
			l = &UsageLine{Detail: detail, ColorName: name, ColorHex: hex}
			lines[k] = l
			m.Filaments = append(m.Filaments, l)
		}
		c := 0
		if cost != nil && nominal > 0 {
			c = *cost * used / nominal
		}
		l.Grams, l.CostCents = l.Grams+used, l.CostCents+c
		m.Grams, m.CostCents = m.Grams+used, m.CostCents+c
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Month > out[j].Month })
	for _, m := range out {
		sort.Slice(m.Filaments, func(i, j int) bool { return m.Filaments[i].Grams > m.Filaments[j].Grams })
	}
	return out, rows.Err()
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	l, err := s.store.Usage()
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

// ---- backup ----

// BackupTo writes a consistent copy of the database to a new file.
func (s *Store) BackupTo(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	os.Remove(path)
	_, err := s.db.Exec(`VACUUM INTO '` + strings.ReplaceAll(path, "'", "''") + `'`)
	return err
}

const keepBackups = 7

// DailyBackup makes today's copy in the backups folder beside the database
// if there is none yet, and drops all but the newest few.
func (s *Store) DailyBackup() error {
	dir := filepath.Join(s.dir, "backups")
	today := filepath.Join(dir, "filament-"+time.Now().Format("2006-01-02")+".db")
	if _, err := os.Stat(today); err == nil {
		return nil
	}
	if err := s.BackupTo(today); err != nil {
		return err
	}
	old, _ := filepath.Glob(filepath.Join(dir, "filament-????-??-??.db"))
	sort.Strings(old)
	for len(old) > keepBackups {
		os.Remove(old[0])
		old = old[1:]
	}
	return nil
}

func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request) {
	tmp := filepath.Join(s.store.dir, "backups", fmt.Sprintf(".download-%d.db", time.Now().UnixNano()))
	if err := s.store.BackupTo(tmp); err != nil {
		failErr(w, err)
		return
	}
	defer os.Remove(tmp)
	w.Header().Set("Content-Disposition", `attachment; filename="filament-`+time.Now().Format("2006-01-02")+`.db"`)
	w.Header().Set("Content-Type", "application/vnd.sqlite3")
	http.ServeFile(w, r, tmp)
}

// Background runs the jobs that are not started by a request: the daily
// backup and the link to the printer. It returns at once.
func (s *Server) Background() {
	go func() {
		for {
			if err := s.store.DailyBackup(); err != nil {
				log.Printf("daily backup: %v", err)
			}
			time.Sleep(time.Hour)
		}
	}()
	if st, err := s.store.Settings(); err == nil {
		s.printer.restart(st)
	}
}
