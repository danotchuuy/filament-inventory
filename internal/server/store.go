package server

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/danotchuuy/filament-inventory/internal/bambu"
)

const schema = `
CREATE TABLE IF NOT EXISTS racks(
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  kind TEXT NOT NULL CHECK(kind IN ('spool','refill','any')),
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS slots(
  id INTEGER PRIMARY KEY,
  rack_id INTEGER NOT NULL REFERENCES racks(id) ON DELETE CASCADE,
  side_idx INTEGER NOT NULL,
  side TEXT NOT NULL,
  row_no INTEGER NOT NULL,
  pos INTEGER NOT NULL,
  UNIQUE(rack_id, side_idx, row_no, pos)
);
CREATE TABLE IF NOT EXISTS spools(
  id INTEGER PRIMARY KEY,
  tray_uid TEXT NOT NULL UNIQUE,
  tag_uid TEXT NOT NULL DEFAULT '',
  material TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  material_id TEXT NOT NULL DEFAULT '',
  variant_id TEXT NOT NULL DEFAULT '',
  color_hex TEXT NOT NULL DEFAULT '',
  color2_hex TEXT NOT NULL DEFAULT '',
  color_name TEXT NOT NULL DEFAULT '',
  nominal_g INTEGER NOT NULL DEFAULT 0,
  diameter_mm REAL NOT NULL DEFAULT 0,
  length_m INTEGER NOT NULL DEFAULT 0,
  dry_temp_c INTEGER NOT NULL DEFAULT 0,
  dry_hours INTEGER NOT NULL DEFAULT 0,
  bed_temp_c INTEGER NOT NULL DEFAULT 0,
  hotend_min_c INTEGER NOT NULL DEFAULT 0,
  hotend_max_c INTEGER NOT NULL DEFAULT 0,
  produced_at TEXT NOT NULL DEFAULT '',
  form TEXT NOT NULL DEFAULT 'spool' CHECK(form IN ('spool','refill')),
  tare_override_g INTEGER,
  gross_g INTEGER,
  weighed_at TEXT,
  note TEXT NOT NULL DEFAULT '',
  archived INTEGER NOT NULL DEFAULT 0,
  slot_id INTEGER UNIQUE REFERENCES slots(id) ON DELETE SET NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS weighings(
  id INTEGER PRIMARY KEY,
  spool_id INTEGER NOT NULL REFERENCES spools(id) ON DELETE CASCADE,
  gross_g INTEGER NOT NULL,
  at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS prints(
  id INTEGER PRIMARY KEY,
  job_id TEXT NOT NULL UNIQUE,
  at TEXT NOT NULL,
  name TEXT NOT NULL,
  design_id INTEGER NOT NULL,
  percent INTEGER NOT NULL,
  note TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS slices(
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  key TEXT NOT NULL,
  at TEXT NOT NULL,
  plates TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS print_usage(
  id INTEGER PRIMARY KEY,
  print_id INTEGER NOT NULL REFERENCES prints(id) ON DELETE CASCADE,
  spool_id INTEGER REFERENCES spools(id) ON DELETE SET NULL,
  filament TEXT NOT NULL,
  color_hex TEXT NOT NULL DEFAULT '',
  slot TEXT NOT NULL DEFAULT '',
  grams INTEGER NOT NULL,
  cost_cents INTEGER
);
CREATE TABLE IF NOT EXISTS states(
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  form TEXT NOT NULL CHECK(form IN ('spool','refill')),
  tare_g INTEGER NOT NULL DEFAULT 0,
  sealed INTEGER NOT NULL DEFAULT 0,
  sort INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS invoices(
  id INTEGER PRIMARY KEY,
  filename TEXT NOT NULL,
  sha256 TEXT NOT NULL UNIQUE,
  size INTEGER NOT NULL,
  uploaded_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS orders(
  id INTEGER PRIMARY KEY,
  invoice_id INTEGER REFERENCES invoices(id) ON DELETE SET NULL,
  vendor TEXT NOT NULL DEFAULT '',
  order_no TEXT NOT NULL DEFAULT '',
  ordered_at TEXT NOT NULL,
  currency TEXT NOT NULL DEFAULT 'USD',
  note TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS order_items(
  id INTEGER PRIMARY KEY,
  order_id INTEGER NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
  product TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  color_code TEXT NOT NULL DEFAULT '',
  code TEXT NOT NULL DEFAULT '',
  sku TEXT NOT NULL DEFAULT '',
  form TEXT NOT NULL DEFAULT '',
  nominal_g INTEGER NOT NULL DEFAULT 1000,
  unit_cost_cents INTEGER NOT NULL DEFAULT 0,
  qty INTEGER NOT NULL DEFAULT 1,
  received INTEGER NOT NULL DEFAULT 0
);
`

// Settings are the empty-carrier weights subtracted from a scale reading.
type Settings struct {
	TareSpoolG  int    `json:"tare_spool_g"`
	TareRefillG int    `json:"tare_refill_g"`
	EmptyBelowG int    `json:"empty_below_g"` // a weighed roll with this little left is taken to be used up
	EmptySpools int    `json:"empty_spools"`  // empty reusable spools on hand, for loading refills onto
	NotifyURL   string `json:"notify_url"`    // where notices are sent: an ntfy topic, or a Discord or Slack webhook
	AmsHumidPct int    `json:"ams_humid_pct"` // a filament unit at or above this humidity wants its desiccant changed; 0 for no warning
	RoomPct     int    `json:"room_pct"`      // the relative humidity of the room the open rolls sit in
	DryDays     int    `json:"dry_days"`      // how long a moisture-sensitive roll may sit open before it is flagged

	// The printer whose AMS is watched over the local network.
	PrinterHost    string `json:"printer_host"`
	PrinterSerial  string `json:"printer_serial"`
	PrinterCode    string `json:"printer_code,omitempty"` // accepted, never sent back
	PrinterCodeSet bool   `json:"printer_code_set"`
}

type Loc struct {
	SlotID   int64  `json:"slot_id"`
	RackID   int64  `json:"rack_id"`
	RackKind string `json:"rack_kind"`
	Rack     string `json:"rack"`
	Side     string `json:"side"`
	Row      int    `json:"row"`
	Slot     int    `json:"slot"`
}

func (l Loc) String() string {
	parts := []string{l.Rack}
	if l.Side != "" {
		parts = append(parts, "Side "+l.Side)
	}
	parts = append(parts, fmt.Sprintf("Row %d", l.Row), fmt.Sprintf("Slot %d", l.Slot))
	return strings.Join(parts, " / ")
}

type Spool struct {
	ID            int64   `json:"id"`
	TrayUID       string  `json:"tray_uid"`
	TagUID        string  `json:"tag_uid"`
	Material      string  `json:"material"`
	Detail        string  `json:"detail"`
	MaterialID    string  `json:"material_id"`
	VariantID     string  `json:"variant_id"`
	ColorHex      string  `json:"color_hex"`
	Color2Hex     string  `json:"color2_hex"`
	ColorName     string  `json:"color_name"`
	NominalG      int     `json:"nominal_g"`
	DiameterMM    float64 `json:"diameter_mm"`
	LengthM       int     `json:"length_m"`
	DryTempC      int     `json:"dry_temp_c"`
	DryHours      int     `json:"dry_hours"`
	BedTempC      int     `json:"bed_temp_c"`
	HotendMinC    int     `json:"hotend_min_c"`
	HotendMaxC    int     `json:"hotend_max_c"`
	ProducedAt    string  `json:"produced_at"`
	Form          string  `json:"form"`
	TareOverrideG *int    `json:"tare_override_g"`
	GrossG        *int    `json:"gross_g"`
	WeighedAt     *string `json:"weighed_at"`
	Note          string  `json:"note"`
	Archived      bool    `json:"archived"`
	CreatedAt     string  `json:"created_at"`
	UpdatedAt     string  `json:"updated_at"`
	CostCents     *int    `json:"cost_cents"`    // what the roll cost when new
	OrderItemID   *int64  `json:"order_item_id"` // the purchase it came from
	StateID       *int64  `json:"state_id"`      // the condition it was last weighed in
	Unscanned     bool    `json:"unscanned"`     // placed from a purchase; its tag has not been read yet
	InPrinter     bool    `json:"in_printer"`    // taken out to the printer; holds no rack slot
	PrinterSlot   string  `json:"printer_slot"`  // where in the printer, when the printer says
	DriedAt       *string `json:"dried_at"`
	OpenedAt      *string `json:"opened_at"` // when it was first seen out of its wrapping
	ArchivedAt    *string `json:"archived_at"`
	// Moisture taken up since the roll was opened or last dried, as hours
	// in room air or the equal of it; see damp.go.
	DampH    float64 `json:"damp_h"`
	DampAt   *string `json:"-"`         // when the count was last moved on
	DampRate float64 `json:"damp_rate"` // how fast it was running then, room air being 1

	// Derived on read.
	State      string `json:"state"`  // the state's name
	Sealed     bool   `json:"sealed"` // unopened: counted as full
	TareG      int    `json:"tare_g"`
	RemainingG *int   `json:"remaining_g"` // nil until the spool has been weighed
	// Grams printed since the last weighing, by the printer link's
	// estimate. Taken off RemainingG until the next weighing replaces it.
	EstUsedG   int    `json:"est_used_g"`
	Estimated  bool   `json:"estimated"`
	Percent    *int   `json:"percent"`
	Loc        *Loc   `json:"loc"`
	Location   string `json:"location"`
	ValueCents *int   `json:"value_cents"` // cost of the filament still on the roll
	Empty      bool   `json:"empty"`       // weighed and next to nothing left
	NeedsDry   bool   `json:"needs_dry"`   // has taken up enough moisture to be due for drying
	Custom     bool   `json:"custom"`      // known by a plain NFC sticker: what it is was typed in, not read from a Bambu Lab tag
	KeptDry    bool   `json:"kept_dry"`    // its state keeps moisture out, as a vacuum bag with desiccant does
	DampPct    *int   `json:"damp_pct"`    // how far towards needing drying; nil when the flag is off or the roll is unopened
	DampClass  string `json:"damp_class"`  // the family of materials its limit comes from
}

type Store struct {
	db  *sql.DB
	dir string // where uploaded files are kept, beside the database
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateRackKinds(db); err != nil {
		db.Close()
		return nil, err
	}
	defer func() {
		// A roll in the printer holds no rack slot. Older versions could
		// give it one when its form or state was changed while it was loaded.
		if db != nil {
			db.Exec(`UPDATE spools SET slot_id = NULL WHERE in_printer = 1 AND slot_id IS NOT NULL`)
		}
	}()
	// Columns added after the first release; databases made before then
	// gain them here.
	for _, c := range [][2]string{
		{"spools", "cost_cents INTEGER"},
		{"spools", "order_item_id INTEGER REFERENCES order_items(id) ON DELETE SET NULL"},
		{"spools", "state_id INTEGER REFERENCES states(id) ON DELETE SET NULL"},
		{"spools", "unscanned INTEGER NOT NULL DEFAULT 0"},
		{"states", "used INTEGER NOT NULL DEFAULT 0"},
		{"order_items", "box INTEGER NOT NULL DEFAULT 0"},
		{"order_items", "materials TEXT NOT NULL DEFAULT ''"},
		{"order_items", "box_cost_cents INTEGER NOT NULL DEFAULT 0"},
		{"order_items", "other_cents INTEGER NOT NULL DEFAULT 0"},
		{"order_items", "closed INTEGER NOT NULL DEFAULT 0"},
		{"order_items", "gift INTEGER NOT NULL DEFAULT 0"},
		{"spools", "in_printer INTEGER NOT NULL DEFAULT 0"},
		{"spools", "est_used_g INTEGER NOT NULL DEFAULT 0"},
		{"spools", "printer_slot TEXT NOT NULL DEFAULT ''"},
		{"spools", "dried_at TEXT"},
		{"spools", "opened_at TEXT"},
		{"spools", "archived_at TEXT"},
		{"spools", "damp_h REAL NOT NULL DEFAULT 0"},
		{"spools", "damp_at TEXT"},
		{"spools", "damp_rate REAL NOT NULL DEFAULT 1"},
		{"states", "dry INTEGER NOT NULL DEFAULT 0"},
		{"weighings", "net_g INTEGER"},
		{"prints", "source TEXT NOT NULL DEFAULT ''"},
		{"prints", "plate INTEGER NOT NULL DEFAULT 0"},
		{"prints", "mapping TEXT NOT NULL DEFAULT ''"},
		{"prints", "slots TEXT NOT NULL DEFAULT ''"},
	} {
		var n int
		name, _, _ := strings.Cut(c[1], " ")
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, c[0], name).Scan(&n); err != nil {
			db.Close()
			return nil, err
		}
		if n > 0 {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE ` + c[0] + ` ADD COLUMN ` + c[1]); err != nil {
			db.Close()
			return nil, err
		}
		if c[0] == "states" && name == "dry" {
			// The bag states hold a roll with desiccant.
			if _, err := db.Exec(`UPDATE states SET dry = 1 WHERE sealed = 0 AND LOWER(name) LIKE '%bag%'`); err != nil {
				db.Close()
				return nil, err
			}
		}
		if c[0] == "spools" && name == "archived_at" {
			// Rolls archived before the date was kept: the last change
			// to them is the best guide to when.
			if _, err := db.Exec(`UPDATE spools SET archived_at = updated_at WHERE archived = 1`); err != nil {
				db.Close()
				return nil, err
			}
		}
		if c[0] == "prints" && name == "source" {
			// Prints counted before sliced files could be uploaded all
			// came from MakerWorld.
			if _, err := db.Exec(`UPDATE prints SET source = 'makerworld' WHERE id IN (SELECT print_id FROM print_usage)`); err != nil {
				db.Close()
				return nil, err
			}
		}
		if c[0] == "order_items" && name == "gift" {
			// Gifts read from invoices before the flag existed, and the
			// rolls that came from them.
			for _, q := range []string{`UPDATE order_items SET gift = 1 WHERE unit_cost_cents = 0 AND box = 0 AND name LIKE '%(gift)%'`,
				`UPDATE spools SET cost_cents = 0 WHERE cost_cents IS NULL AND order_item_id IN (SELECT id FROM order_items WHERE gift = 1)`} {
				if _, err := db.Exec(q); err != nil {
					db.Close()
					return nil, err
				}
			}
		}
		if c[0] == "states" && name == "used" {
			// States seeded before the flag existed: the two part-used ones.
			if _, err := db.Exec(`UPDATE states SET used = 1 WHERE name LIKE 'Partial %'`); err != nil {
				db.Close()
				return nil, err
			}
		}
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS minimums(
		detail TEXT NOT NULL COLLATE NOCASE, color_hex TEXT NOT NULL DEFAULT '' COLLATE NOCASE,
		color_name TEXT NOT NULL DEFAULT '', variant_id TEXT NOT NULL DEFAULT '', min_g INTEGER NOT NULL,
		PRIMARY KEY(detail, color_hex))`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, dir: filepath.Dir(path)}
	if err := s.seedStates(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// migrateRackKinds rebuilds the racks table of a database made before racks
// could hold both spools and refills. SQLite cannot change a CHECK
// constraint in place, so the table is copied. Foreign keys are switched
// off while it happens: dropping the old table would otherwise cascade
// into every slot.
func migrateRackKinds(db *sql.DB) error {
	var ddl string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'racks'`).Scan(&ddl); err != nil {
		return err
	}
	if strings.Contains(ddl, "'any'") {
		return nil
	}
	if _, err := db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer db.Exec(`PRAGMA foreign_keys = ON`)
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`CREATE TABLE racks_new(
		  id INTEGER PRIMARY KEY,
		  name TEXT NOT NULL UNIQUE,
		  kind TEXT NOT NULL CHECK(kind IN ('spool','refill','any')),
		  created_at TEXT NOT NULL)`,
		`INSERT INTO racks_new(id, name, kind, created_at) SELECT id, name, kind, created_at FROM racks`,
		`DROP TABLE racks`,
		`ALTER TABLE racks_new RENAME TO racks`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return fmt.Errorf("upgrading racks table: %w", err)
		}
	}
	return tx.Commit()
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Settings() (Settings, error) {
	st := Settings{TareSpoolG: 250, TareRefillG: 35, EmptyBelowG: 15, DryDays: 30, RoomPct: 50, AmsHumidPct: 40}
	rows, err := s.db.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return st, err
		}
		n, _ := strconv.Atoi(v)
		switch k {
		case "tare_spool_g":
			st.TareSpoolG = n
		case "tare_refill_g":
			st.TareRefillG = n
		case "empty_below_g":
			st.EmptyBelowG = n
		case "empty_spools":
			st.EmptySpools = n
		case "dry_days":
			st.DryDays = n
		case "room_pct":
			st.RoomPct = n
		case "ams_humid_pct":
			st.AmsHumidPct = n
		case "notify_url":
			st.NotifyURL = v
		case "printer_host":
			st.PrinterHost = v
		case "printer_serial":
			st.PrinterSerial = v
		case "printer_code":
			st.PrinterCode = v
		}
	}
	st.PrinterCodeSet = st.PrinterCode != ""
	return st, rows.Err()
}

func (s *Store) SaveSettings(st Settings) error {
	for k, v := range map[string]string{"tare_spool_g": strconv.Itoa(st.TareSpoolG), "tare_refill_g": strconv.Itoa(st.TareRefillG),
		"empty_below_g": strconv.Itoa(st.EmptyBelowG), "empty_spools": strconv.Itoa(st.EmptySpools), "dry_days": strconv.Itoa(st.DryDays), "room_pct": strconv.Itoa(st.RoomPct), "ams_humid_pct": strconv.Itoa(st.AmsHumidPct), "notify_url": st.NotifyURL,
		"printer_host": st.PrinterHost, "printer_serial": st.PrinterSerial, "printer_code": st.PrinterCode} {
		if _, err := s.db.Exec(`INSERT INTO settings(key,value) VALUES(?,?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v); err != nil {
			return err
		}
	}
	return nil
}

// addEmptySpools changes the count of empty reusable spools on hand.
func (s *Store) addEmptySpools(n int) error {
	_, err := s.db.Exec(`INSERT INTO settings(key,value) VALUES('empty_spools', MAX(?, 0))
		ON CONFLICT(key) DO UPDATE SET value = MAX(CAST(value AS INTEGER) + ?, 0)`, n, n)
	return err
}

const spoolSelect = `SELECT p.id, p.tray_uid, p.tag_uid, p.material, p.detail, p.material_id, p.variant_id,
  p.color_hex, p.color2_hex, p.color_name, p.nominal_g, p.diameter_mm, p.length_m, p.dry_temp_c, p.dry_hours,
  p.bed_temp_c, p.hotend_min_c, p.hotend_max_c, p.produced_at, p.form, p.tare_override_g, p.gross_g,
  p.weighed_at, p.note, p.archived, p.created_at, p.updated_at, p.cost_cents, p.order_item_id, p.unscanned,
  p.in_printer, p.printer_slot, p.dried_at, p.opened_at, p.est_used_g, p.archived_at,
  p.damp_h, p.damp_at, p.damp_rate,
  s.id, r.id, r.kind, r.name, s.side, s.row_no, s.pos, st.id, st.name, st.tare_g, st.sealed, st.dry
  FROM spools p LEFT JOIN slots s ON s.id = p.slot_id LEFT JOIN racks r ON r.id = s.rack_id
  LEFT JOIN states st ON st.id = p.state_id `

// Spools returns spools matching an optional WHERE clause, newest first.
func (s *Store) Spools(where string, args ...any) ([]Spool, error) {
	st, err := s.Settings()
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(spoolSelect+where+` ORDER BY p.detail, p.color_name, p.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Spool{}
	for rows.Next() {
		var p Spool
		var tare, gross, slotID, rackID, row, pos, cost, item, stateID, stateTare sql.NullInt64
		var weighed, rack, rackKind, side, stateName, dried, opened, archivedAt, dampAt sql.NullString
		var sealed, keptDry sql.NullBool
		if err := rows.Scan(&p.ID, &p.TrayUID, &p.TagUID, &p.Material, &p.Detail, &p.MaterialID, &p.VariantID,
			&p.ColorHex, &p.Color2Hex, &p.ColorName, &p.NominalG, &p.DiameterMM, &p.LengthM, &p.DryTempC, &p.DryHours,
			&p.BedTempC, &p.HotendMinC, &p.HotendMaxC, &p.ProducedAt, &p.Form, &tare, &gross,
			&weighed, &p.Note, &p.Archived, &p.CreatedAt, &p.UpdatedAt, &cost, &item, &p.Unscanned,
			&p.InPrinter, &p.PrinterSlot, &dried, &opened, &p.EstUsedG, &archivedAt, &p.DampH, &dampAt, &p.DampRate,
			&slotID, &rackID, &rackKind, &rack, &side, &row, &pos, &stateID, &stateName, &stateTare, &sealed, &keptDry); err != nil {
			return nil, err
		}
		p.Custom = strings.HasPrefix(p.TrayUID, stickerPrefix)
		p.TareG = st.TareSpoolG
		if p.Form == "refill" {
			p.TareG = st.TareRefillG
		}
		if stateID.Valid {
			p.StateID, p.State, p.Sealed, p.TareG = &stateID.Int64, stateName.String, sealed.Bool, int(stateTare.Int64)
			p.KeptDry = keptDry.Bool
		}
		if tare.Valid {
			n := int(tare.Int64)
			p.TareOverrideG, p.TareG = &n, n
		}
		if weighed.Valid {
			p.WeighedAt = &weighed.String
		}
		if archivedAt.Valid && p.Archived {
			p.ArchivedAt = &archivedAt.String
		}
		if gross.Valid {
			g := int(gross.Int64)
			rem := max(g-p.TareG-p.EstUsedG, 0)
			if p.NominalG > 0 {
				// A roll never holds more than it was sold with: a reading
				// above that is a spool or core heavier than its state allows for.
				rem = min(rem, p.NominalG)
			}
			p.GrossG, p.RemainingG = &g, &rem
		} else if p.EstUsedG > 0 && p.NominalG > 0 {
			// Never weighed, but printed from: taken to have started full.
			rem := max(p.NominalG-p.EstUsedG, 0)
			p.RemainingG = &rem
		}
		p.Estimated = p.EstUsedG > 0
		if p.Sealed && p.NominalG > 0 {
			full := p.NominalG // an unopened roll is full; its wrapping makes the scale no guide
			p.RemainingG = &full
		}
		if p.RemainingG != nil && p.NominalG > 0 {
			pct := min(*p.RemainingG*100/p.NominalG, 100)
			p.Percent = &pct
		}
		if item.Valid {
			p.OrderItemID = &item.Int64
		}
		if cost.Valid {
			c := int(cost.Int64)
			p.CostCents = &c
			if p.RemainingG != nil && p.NominalG > 0 {
				v := c * min(*p.RemainingG, p.NominalG) / p.NominalG
				p.ValueCents = &v
			}
		}
		if slotID.Valid {
			p.Loc = &Loc{slotID.Int64, rackID.Int64, rackKind.String, rack.String, side.String, int(row.Int64), int(pos.Int64)}
			p.Location = p.Loc.String()
		} else if p.InPrinter {
			p.Location = "In the printer"
			if p.PrinterSlot != "" {
				p.Location += " / " + p.PrinterSlot
			}
		}
		if dried.Valid {
			p.DriedAt = &dried.String
		}
		if opened.Valid {
			p.OpenedAt = &opened.String
		}
		p.Empty = !p.Sealed && p.GrossG != nil && *p.RemainingG <= st.EmptyBelowG
		if dampAt.Valid {
			p.DampAt = &dampAt.String
		}
		class := dampClassOf(p.Material, p.Detail)
		p.DampClass, p.NeedsDry = class.Name, needsDry(&p, st.DryDays)
		if limit := class.limitH(st.DryDays); limit > 0 && !p.Sealed && !p.Archived {
			pct := int(p.DampH * 100 / limit)
			p.DampPct = &pct
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

var ErrNotFound = errors.New("not found")

func (s *Store) Spool(id int64) (*Spool, error) {
	l, err := s.Spools(`WHERE p.id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(l) == 0 {
		return nil, ErrNotFound
	}
	return &l[0], nil
}

// UpsertTag stores what a tag says about a spool and returns its id and
// whether the spool is new. User-edited fields are left alone on update.
//
// A tag never seen before may belong to a roll that was placed in a rack
// from the purchases list without being scanned. That roll then takes the
// tag's identity and keeps its slot, cost and state; adopted reports this.
func (s *Store) UpsertTag(t *bambu.Tag, form string) (id int64, created, adopted bool, err error) {
	err = s.db.QueryRow(`SELECT id FROM spools WHERE tray_uid = ?`, t.TrayUID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		if id, err := s.adoptUnscanned(t); err != nil || id != 0 {
			return id, false, id != 0, err
		}
		res, err := s.db.Exec(`INSERT INTO spools(tray_uid, tag_uid, material, detail, material_id, variant_id,
			color_hex, color2_hex, color_name, nominal_g, diameter_mm, length_m, dry_temp_c, dry_hours, bed_temp_c,
			hotend_min_c, hotend_max_c, produced_at, form, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			t.TrayUID, t.TagUID, t.Material, t.Detail, t.MaterialID, t.VariantID, t.ColorHex, t.Color2Hex,
			ColorName(t.ColorHex), t.NominalG, t.DiameterMM, t.LengthM, t.DryTempC, t.DryHours, t.BedTempC,
			t.HotendMinC, t.HotendMaxC, t.ProducedAt, form, now(), now())
		if err != nil {
			return 0, false, false, err
		}
		id, err = res.LastInsertId()
		return id, true, false, err
	}
	if err != nil {
		return 0, false, false, err
	}
	_, err = s.db.Exec(`UPDATE spools SET tag_uid=?, archived=0, archived_at=NULL, updated_at=? WHERE id=?`, t.TagUID, now(), id)
	return id, false, false, err
}

// adoptUnscanned gives a tag's identity to the oldest unscanned roll of the
// same filament and returns its id, or 0 when there is none. The filament
// is matched on the tag's variant code; a roll placed without a code matches
// on product name, but only when one colour of that product is unscanned.
func (s *Store) adoptUnscanned(t *bambu.Tag) (int64, error) {
	var id int64
	err := sql.ErrNoRows
	if t.VariantID != "" {
		// Compared here and not in SQL: the tag may pad the code with a zero.
		rows, qerr := s.db.Query(`SELECT id, variant_id FROM spools WHERE unscanned = 1 AND archived = 0 AND variant_id <> '' ORDER BY id`)
		if qerr != nil {
			return 0, qerr
		}
		for rows.Next() {
			var rid int64
			var code string
			if qerr = rows.Scan(&rid, &code); qerr != nil {
				break
			}
			if sameCode(code, t.VariantID) {
				id, err = rid, nil
				break
			}
		}
		rows.Close()
		if qerr != nil {
			return 0, qerr
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		var colours int
		err = s.db.QueryRow(`SELECT COALESCE(MIN(id), 0), COUNT(DISTINCT LOWER(color_name)) FROM spools
			WHERE unscanned = 1 AND archived = 0 AND variant_id = '' AND LOWER(detail) = LOWER(?)`, t.Detail).Scan(&id, &colours)
		if colours != 1 {
			id = 0
		}
	}
	if err != nil || id == 0 {
		return 0, err
	}
	// The colour name from the invoice is kept: it is the real one, where
	// the tag only has an RGB value.
	_, err = s.db.Exec(`UPDATE spools SET unscanned = 0, tray_uid = ?, tag_uid = ?, material = ?, detail = ?, material_id = ?,
		variant_id = ?, color_hex = ?, color2_hex = ?, nominal_g = ?, diameter_mm = ?, length_m = ?, dry_temp_c = ?,
		dry_hours = ?, bed_temp_c = ?, hotend_min_c = ?, hotend_max_c = ?, produced_at = ?, updated_at = ? WHERE id = ?`,
		t.TrayUID, t.TagUID, t.Material, t.Detail, t.MaterialID, t.VariantID, t.ColorHex, t.Color2Hex, t.NominalG,
		t.DiameterMM, t.LengthM, t.DryTempC, t.DryHours, t.BedTempC, t.HotendMinC, t.HotendMaxC, t.ProducedAt, now(), id)
	return id, err
}

// RecordWeight stores a scale reading. With amend, it corrects the latest
// reading instead of adding one: the station re-sends a scan when the state
// is changed on its knob, and that is still the same weighing.
func (s *Store) RecordWeight(id int64, gross int, amend bool) error {
	at := now()
	if _, err := s.db.Exec(`UPDATE spools SET gross_g=?, weighed_at=?, est_used_g=0, updated_at=? WHERE id=?`, gross, at, at, id); err != nil {
		return err
	}
	if amend {
		res, err := s.db.Exec(`UPDATE weighings SET gross_g=?, at=? WHERE id = (SELECT MAX(id) FROM weighings WHERE spool_id=?)`, gross, at, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
	}
	_, err := s.db.Exec(`INSERT INTO weighings(spool_id, gross_g, at) VALUES(?,?,?)`, id, gross, at)
	return err
}

// stampNet notes on a spool's latest weighing how much filament that came
// to. It is done once the roll's state is settled, since the empty weight
// depends on it; the usage history is the difference between these.
func (s *Store) stampNet(id int64) error {
	sp, err := s.Spool(id)
	if err != nil || sp.RemainingG == nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE weighings SET net_g = ? WHERE id = (SELECT MAX(id) FROM weighings WHERE spool_id = ?)`, *sp.RemainingG, id)
	return err
}

type Weighing struct {
	GrossG int    `json:"gross_g"`
	At     string `json:"at"`
}

func (s *Store) Weighings(id int64) ([]Weighing, error) {
	rows, err := s.db.Query(`SELECT gross_g, at FROM weighings WHERE spool_id=? ORDER BY id DESC LIMIT 50`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Weighing{}
	for rows.Next() {
		var w Weighing
		if err := rows.Scan(&w.GrossG, &w.At); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// AssignSlot puts the spool in the first free slot of a rack of the given
// kind, or of a rack that takes both kinds, in the order the racks were
// added. It reports false when every such slot is taken.
func (s *Store) AssignSlot(id int64, kind string) (bool, error) {
	// A roll in the printer holds no rack slot; it gets one when it comes back.
	var out bool
	if err := s.db.QueryRow(`SELECT in_printer FROM spools WHERE id = ?`, id).Scan(&out); err == nil && out {
		return true, nil
	}
	var slot int64
	err := s.db.QueryRow(`SELECT s.id FROM slots s JOIN racks r ON r.id = s.rack_id
		WHERE r.kind IN (?, 'any') AND NOT EXISTS (SELECT 1 FROM spools p WHERE p.slot_id = s.id)
		ORDER BY r.id, s.side_idx, s.row_no, s.pos LIMIT 1`, kind).Scan(&slot)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, s.SetSlot(id, &slot)
}

func (s *Store) SetSlot(id int64, slot *int64) error {
	if slot != nil {
		// Put on a rack by hand: it is no longer in the printer.
		_, err := s.db.Exec(`UPDATE spools SET slot_id=?, in_printer=0, printer_slot='', updated_at=? WHERE id=?`, slot, now(), id)
		return err
	}
	_, err := s.db.Exec(`UPDATE spools SET slot_id=?, updated_at=? WHERE id=?`, slot, now(), id)
	return err
}

func (s *Store) Exec(q string, args ...any) error {
	_, err := s.db.Exec(q, args...)
	return err
}

type SlotView struct {
	ID      int64  `json:"id"`
	SideIdx int    `json:"side_idx"`
	Side    string `json:"side"`
	Row     int    `json:"row"`
	Slot    int    `json:"slot"`
	Spool   *Spool `json:"spool"`
}

type Rack struct {
	ID    int64      `json:"id"`
	Name  string     `json:"name"`
	Kind  string     `json:"kind"`
	Sides []string   `json:"sides"`
	Rows  int        `json:"rows"`
	Cols  int        `json:"slots_per_row"`
	Slots []SlotView `json:"slots"`
}

func (s *Store) Racks() ([]Rack, error) {
	spools, err := s.Spools(`WHERE p.slot_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	bySlot := map[int64]*Spool{}
	for i := range spools {
		bySlot[spools[i].Loc.SlotID] = &spools[i]
	}
	rows, err := s.db.Query(`SELECT r.id, r.name, r.kind, s.id, s.side_idx, s.side, s.row_no, s.pos
		FROM racks r JOIN slots s ON s.rack_id = r.id ORDER BY r.id, s.side_idx, s.row_no, s.pos`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Rack{}
	for rows.Next() {
		var r Rack
		var v SlotView
		if err := rows.Scan(&r.ID, &r.Name, &r.Kind, &v.ID, &v.SideIdx, &v.Side, &v.Row, &v.Slot); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != r.ID {
			out = append(out, r)
		}
		cur := &out[len(out)-1]
		if v.SideIdx == len(cur.Sides) {
			cur.Sides = append(cur.Sides, v.Side)
		}
		cur.Rows, cur.Cols = max(cur.Rows, v.Row), max(cur.Cols, v.Slot)
		v.Spool = bySlot[v.ID]
		cur.Slots = append(cur.Slots, v)
	}
	return out, rows.Err()
}

func (s *Store) AddRack(name, kind string, sides []string, rowCount, cols int) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO racks(name, kind, created_at) VALUES(?,?,?)`, name, kind, now())
	if err != nil {
		return err
	}
	rack, _ := res.LastInsertId()
	for si, side := range sides {
		for r := 1; r <= rowCount; r++ {
			for c := 1; c <= cols; c++ {
				if _, err := tx.Exec(`INSERT INTO slots(rack_id, side_idx, side, row_no, pos) VALUES(?,?,?,?,?)`,
					rack, si, side, r, c); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit()
}
