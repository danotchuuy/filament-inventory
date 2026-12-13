package server

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// An order is one purchase. Its items form the stack of rolls that have
// been bought but not scanned into the inventory yet: an item is pending
// while fewer spools are linked to it than were bought.

type OrderItem struct {
	ID            int64  `json:"id"`
	OrderID       int64  `json:"order_id"`
	Product       string `json:"product"`    // PLA Matte
	Name          string `json:"name"`       // Matte Terracotta
	ColorCode     string `json:"color_code"` // 11203
	Code          string `json:"code"`       // A01-R2, the variant id on the spool's tag
	SKU           string `json:"sku"`
	Form          string `json:"form"` // spool | refill | "" when the invoice does not say
	NominalG      int    `json:"nominal_g"`
	UnitCostCents int    `json:"unit_cost_cents"`
	Gift          bool   `json:"gift"` // free with the order: its zero cost is a price, not a gap
	Qty           int    `json:"qty"`
	Received      int    `json:"received"`
	Pending       int    `json:"pending"`

	// A box is a pack or mystery box: the invoice does not say which
	// filaments are in it, so it fills in as its rolls are scanned. Qty is
	// then the number of rolls in it, 0 while that is unknown, and each
	// roll's cost is its share of what the box cost.
	Box          bool   `json:"box"`
	Materials    string `json:"materials"`      // what it holds, like "PETG" or "PLA Basic"; several separated by commas; empty for anything
	BoxCostCents int    `json:"box_cost_cents"` // paid for the whole box
	OtherCents   int    `json:"other_cents"`    // the part of that which was not filament
	Closed       bool   `json:"closed"`         // emptied by hand
	Open         bool   `json:"open"`           // still taking rolls
}

// boxShare is the SQL for one roll's share of a box's cost.
const boxShare = `MAX(i.box_cost_cents - i.other_cents, 0) / MAX(CASE WHEN i.qty > 0 THEN i.qty ELSE i.received END, 1)`

type execer interface {
	Exec(string, ...any) (sql.Result, error)
}

// resplit shares a box's cost again among the rolls that came out of it.
// It does nothing for an ordinary item.
func resplit(db execer, itemID int64) error {
	_, err := db.Exec(`UPDATE spools SET cost_cents = (SELECT `+boxShare+` FROM order_items i WHERE i.id = ?)
		WHERE order_item_id = ? AND EXISTS(SELECT 1 FROM order_items WHERE id = ? AND box = 1)`, itemID, itemID, itemID)
	return err
}

// MatchBox finds an open box a newly received roll could have come out of.
// A box that names the roll's material is preferred to one that takes
// anything; among equals the oldest wins.
func (s *Store) MatchBox(detail, material string) (*OrderItem, error) {
	rows, err := s.db.Query(`SELECT i.id, i.product, i.materials FROM order_items i JOIN orders o ON o.id = i.order_id
		WHERE i.box = 1 AND i.closed = 0 AND (i.qty = 0 OR i.received < i.qty) ORDER BY o.ordered_at, o.id, i.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var named, any *OrderItem
	for rows.Next() {
		it := &OrderItem{}
		if err := rows.Scan(&it.ID, &it.Product, &it.Materials); err != nil {
			return nil, err
		}
		if it.Materials == "" {
			if any == nil {
				any = it
			}
			continue
		}
		for _, m := range strings.Split(it.Materials, ",") {
			m = strings.ToLower(strings.TrimSpace(m))
			if m != "" && named == nil && (strings.HasPrefix(strings.ToLower(detail), m) || strings.EqualFold(material, m)) {
				named = it
			}
		}
	}
	if named != nil {
		return named, rows.Err()
	}
	return any, rows.Err()
}

type Order struct {
	ID        int64  `json:"id"`
	Vendor    string `json:"vendor"`
	OrderNo   string `json:"order_no"`
	OrderedAt string `json:"ordered_at"` // YYYY-MM-DD
	Currency  string `json:"currency"`
	Note      string `json:"note"`
	InvoiceID *int64 `json:"invoice_id"` // the uploaded PDF, when there is one

	// Set only on an order read from an invoice, never stored.
	Skipped []string    `json:"skipped,omitempty"` // lines that are not filament
	Warning string      `json:"warning,omitempty"`
	Items   []OrderItem `json:"items"`
}

func (s *Store) Orders() ([]Order, error) {
	rows, err := s.db.Query(`SELECT o.id, o.vendor, o.order_no, o.ordered_at, o.currency, o.note, o.invoice_id,
		i.id, i.product, i.name, i.color_code, i.code, i.sku, i.form, i.nominal_g, i.unit_cost_cents, i.qty, i.received,
		i.box, i.materials, i.box_cost_cents, i.other_cents, i.closed, i.gift, ` + boxShare + `
		FROM orders o LEFT JOIN order_items i ON i.order_id = o.id ORDER BY o.ordered_at DESC, o.id DESC, i.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Order{}
	for rows.Next() {
		var o Order
		var id, nominal, cost, qty, received, invoice, boxCost, other, share sql.NullInt64
		var product, name, colorCode, code, sku, form, materials sql.NullString
		var box, closed, gift sql.NullBool
		if err := rows.Scan(&o.ID, &o.Vendor, &o.OrderNo, &o.OrderedAt, &o.Currency, &o.Note, &invoice,
			&id, &product, &name, &colorCode, &code, &sku, &form, &nominal, &cost, &qty, &received,
			&box, &materials, &boxCost, &other, &closed, &gift, &share); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != o.ID {
			o.Items = []OrderItem{}
			if invoice.Valid {
				o.InvoiceID = &invoice.Int64
			}
			out = append(out, o)
		}
		if id.Valid {
			cur := &out[len(out)-1]
			it := OrderItem{ID: id.Int64, OrderID: cur.ID, Product: product.String, Name: name.String,
				ColorCode: colorCode.String, Code: code.String, SKU: sku.String, Form: form.String, NominalG: int(nominal.Int64),
				UnitCostCents: int(cost.Int64), Qty: int(qty.Int64), Received: int(received.Int64),
				Pending: max(int(qty.Int64-received.Int64), 0), Gift: gift.Bool}
			if box.Bool {
				it.Box, it.Materials, it.BoxCostCents, it.OtherCents, it.Closed = true, materials.String, int(boxCost.Int64), int(other.Int64), closed.Bool
				it.UnitCostCents = int(share.Int64)
				it.Open = !it.Closed && (it.Qty == 0 || it.Received < it.Qty)
				if !it.Open {
					it.Pending = 0
				}
			}
			cur.Items = append(cur.Items, it)
		}
	}
	return out, rows.Err()
}

func (s *Store) AddOrder(o Order) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO orders(vendor, order_no, ordered_at, currency, note, invoice_id, created_at) VALUES(?,?,?,?,?,?,?)`,
		o.Vendor, o.OrderNo, o.OrderedAt, o.Currency, o.Note, o.InvoiceID, now())
	if err != nil {
		return err
	}
	id, _ := res.LastInsertId()
	for _, it := range o.Items {
		if _, err := tx.Exec(`INSERT INTO order_items(order_id, product, name, color_code, code, sku, form, nominal_g, unit_cost_cents, qty,
			box, materials, box_cost_cents, other_cents, gift) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, it.Product, it.Name, it.ColorCode,
			strings.ToUpper(it.Code), it.SKU, it.Form, it.NominalG, it.UnitCostCents, it.Qty,
			it.Box, it.Materials, it.BoxCostCents, it.OtherCents, it.Gift && !it.Box && it.UnitCostCents == 0); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// sameCode tells whether a tag's variant code and an invoice's are the same
// colour. Tags often pad the number at the end with a zero where the invoice
// does not: A00-K00 on the tag is A00-K0 on the invoice.
func sameCode(a, b string) bool { return a != "" && normCode(a) == normCode(b) }

func normCode(c string) string {
	c = strings.ToUpper(strings.TrimSpace(c))
	end := len(c)
	for end > 0 && c[end-1] >= '0' && c[end-1] <= '9' {
		end--
	}
	// Only the number after the last letter is trimmed: G03-W00 keeps its G03.
	if end == 0 || end == len(c) || c[end-1] == '-' {
		return c
	}
	digits := strings.TrimLeft(c[end:], "0")
	if digits == "" {
		digits = "0"
	}
	return c[:end] + digits
}

// MatchPending finds the purchase a newly scanned spool most likely came
// from: the oldest pending item with the tag's variant code. Items without a
// code match on product name, but only when that is unambiguous.
func (s *Store) MatchPending(variantID, detail string) (*OrderItem, error) {
	const sel = `SELECT i.id, i.name, i.form, i.unit_cost_cents, i.code FROM order_items i JOIN orders o ON o.id = i.order_id
		WHERE i.box = 0 AND i.received < i.qty AND `
	const order = ` ORDER BY o.ordered_at, o.id, i.id`
	read := func(q string, args ...any) ([]OrderItem, error) {
		rows, err := s.db.Query(sel+q+order, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var l []OrderItem
		for rows.Next() {
			var it OrderItem
			if err := rows.Scan(&it.ID, &it.Name, &it.Form, &it.UnitCostCents, &it.Code); err != nil {
				return nil, err
			}
			l = append(l, it)
		}
		return l, rows.Err()
	}
	if variantID != "" {
		l, err := read(`i.code <> ''`)
		if err != nil {
			return nil, err
		}
		for i := range l {
			if sameCode(l[i].Code, variantID) {
				return &l[i], nil
			}
		}
	}
	l, err := read(`i.code = '' AND LOWER(i.product) = LOWER(?)`, detail)
	if err != nil || len(l) == 0 {
		return nil, err
	}
	for _, it := range l {
		if !strings.EqualFold(it.Name, l[0].Name) {
			return nil, nil // two colours of this product are pending; cannot tell which this is
		}
	}
	return &l[0], nil
}

var ErrNonePending = errors.New("every roll of that purchase has already been received")

// LinkSpool marks a spool as one of the rolls of a purchase: it takes the
// item's cost and, when the invoice says, its form.
func (s *Store) LinkSpool(spoolID, itemID int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cost, qty, received int
	var form string
	var box, closed, gift bool
	err = tx.QueryRow(`SELECT unit_cost_cents, form, qty, received, box, closed, gift FROM order_items WHERE id = ?`, itemID).
		Scan(&cost, &form, &qty, &received, &box, &closed, &gift)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// A box whose roll count is not known takes rolls until it is closed.
	if err != nil || closed || received >= qty && !(box && qty == 0) {
		return ErrNonePending
	}
	if err := unlink(tx, spoolID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE order_items SET received = received + 1 WHERE id = ?`, itemID); err != nil {
		return err
	}
	// A price of zero means "not known" unless the roll was a gift.
	var paid any = cost
	if cost == 0 && !gift {
		paid = nil
	}
	q := `UPDATE spools SET cost_cents = ?, order_item_id = ?, updated_at = ? WHERE id = ?`
	args := []any{paid, itemID, now(), spoolID}
	if form == "spool" || form == "refill" {
		q = `UPDATE spools SET cost_cents = ?, order_item_id = ?, updated_at = ?, form = ? WHERE id = ?`
		args = []any{paid, itemID, now(), form, spoolID}
	}
	if _, err := tx.Exec(q, args...); err != nil {
		return err
	}
	// The invoice knows the colour's real name; the tag only has an RGB
	// value to guess one from.
	if _, err := tx.Exec(`UPDATE spools SET color_name = (SELECT TRIM(REPLACE(name, '(gift)', '')) FROM order_items WHERE id = ?)
		WHERE id = ? AND EXISTS(SELECT 1 FROM order_items WHERE id = ? AND box = 0 AND TRIM(name) <> '')`, itemID, spoolID, itemID); err != nil {
		return err
	}
	if err := resplit(tx, itemID); err != nil {
		return err
	}
	return tx.Commit()
}

func unlink(tx *sql.Tx, spoolID int64) error {
	var old sql.NullInt64
	if err := tx.QueryRow(`SELECT order_item_id FROM spools WHERE id = ?`, spoolID).Scan(&old); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if old.Valid {
		defer resplit(tx, old.Int64) // the rolls left in a box share its cost again
	}
	if _, err := tx.Exec(`UPDATE order_items SET received = MAX(received - 1, 0)
		WHERE id = (SELECT order_item_id FROM spools WHERE id = ?)`, spoolID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE spools SET order_item_id = NULL WHERE id = ?`, spoolID)
	return err
}

// UnlinkSpool puts a spool's roll back on the pending stack. The spool
// keeps its cost until that is cleared separately.
func (s *Store) UnlinkSpool(spoolID int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := unlink(tx, spoolID); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- handlers ----

func (s *Server) handleOrders(w http.ResponseWriter, r *http.Request) {
	l, err := s.store.Orders()
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

var dateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func (s *Server) handleAddOrder(w http.ResponseWriter, r *http.Request) {
	var o Order
	if !readJSON(w, r, &o) {
		return
	}
	o.Vendor, o.OrderNo = strings.TrimSpace(o.Vendor), strings.TrimSpace(o.OrderNo)
	if o.Currency = strings.ToUpper(strings.TrimSpace(o.Currency)); len(o.Currency) != 3 {
		o.Currency = "USD"
	}
	if o.OrderedAt == "" {
		o.OrderedAt = now()[:10]
	}
	if !dateRe.MatchString(o.OrderedAt) {
		fail(w, http.StatusBadRequest, "ordered_at must be YYYY-MM-DD")
		return
	}
	if len(o.Items) == 0 || len(o.Items) > 200 {
		fail(w, http.StatusBadRequest, "an order needs between 1 and 200 items")
		return
	}
	for i := range o.Items {
		it := &o.Items[i]
		it.Product, it.Name, it.Code = strings.TrimSpace(it.Product), strings.TrimSpace(it.Name), strings.TrimSpace(it.Code)
		if it.NominalG == 0 {
			it.NominalG = 1000
		}
		switch {
		case it.Product == "" && it.Name == "":
			fail(w, http.StatusBadRequest, "item %d needs a product or a colour name", i+1)
			return
		case it.Box && (it.Qty < 0 || it.Qty > 500 || it.BoxCostCents < 0 || it.OtherCents < 0 || it.NominalG < 0):
			fail(w, http.StatusBadRequest, "item %d: a box holds 0-500 rolls and its cost must not be negative", i+1)
			return
		case it.Box:
			it.Materials, it.Code, it.UnitCostCents = strings.TrimSpace(it.Materials), "", 0
		case it.Qty < 1 || it.Qty > 500 || it.UnitCostCents < 0 || it.NominalG < 0:
			fail(w, http.StatusBadRequest, "item %d: quantity must be 1-500 and cost must not be negative", i+1)
			return
		case it.Form != "" && it.Form != "spool" && it.Form != "refill":
			fail(w, http.StatusBadRequest, "item %d: form must be spool, refill or empty", i+1)
			return
		}
	}
	if err := s.store.AddOrder(o); err != nil {
		failErr(w, err)
		return
	}
	s.handleOrders(w, r)
}

func (s *Server) handleDeleteOrder(w http.ResponseWriter, r *http.Request) {
	// Items cascade. Spools that came from them keep their cost.
	if err := s.store.Exec(`DELETE FROM orders WHERE id = ?`, pathID(r)); err != nil {
		failErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePatchItem(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Qty           *int    `json:"qty"`
		UnitCostCents *int    `json:"unit_cost_cents"`
		Code          *string `json:"code"`
		Closed        *bool   `json:"closed"`      // a box: emptied, or opened again
		OtherCents    *int    `json:"other_cents"` // a box: what was in it besides filament
		Materials     *string `json:"materials"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	id := pathID(r)
	var errs []error
	if req.Qty != nil {
		if *req.Qty < 0 || *req.Qty > 500 {
			fail(w, http.StatusBadRequest, "qty must be 0-500")
			return
		}
		// Never below what has already arrived.
		// A box may go back to 0, meaning its roll count is not known.
		errs = append(errs, s.store.Exec(`UPDATE order_items SET qty = CASE WHEN box = 1 AND ? = 0 THEN 0 ELSE MAX(?, received) END
			WHERE id = ?`, *req.Qty, *req.Qty, id))
	}
	if req.UnitCostCents != nil && *req.UnitCostCents >= 0 {
		errs = append(errs, s.store.Exec(`UPDATE order_items SET unit_cost_cents = ? WHERE id = ?`, *req.UnitCostCents, id))
	}
	if req.Code != nil {
		errs = append(errs, s.store.Exec(`UPDATE order_items SET code = ? WHERE id = ?`, strings.ToUpper(strings.TrimSpace(*req.Code)), id))
	}
	if req.OtherCents != nil && *req.OtherCents >= 0 {
		errs = append(errs, s.store.Exec(`UPDATE order_items SET other_cents = ? WHERE id = ? AND box = 1`, *req.OtherCents, id))
	}
	if req.Materials != nil {
		errs = append(errs, s.store.Exec(`UPDATE order_items SET materials = ? WHERE id = ? AND box = 1`, strings.TrimSpace(*req.Materials), id))
	}
	if req.Closed != nil && *req.Closed {
		// What came out of it is what was in it.
		errs = append(errs, s.store.Exec(`UPDATE order_items SET closed = 1, qty = received WHERE id = ? AND box = 1`, id))
	} else if req.Closed != nil {
		errs = append(errs, s.store.Exec(`UPDATE order_items SET closed = 0, qty = 0 WHERE id = ? AND box = 1`, id))
	}
	errs = append(errs, resplit(s.store.db, id))
	if err := errors.Join(errs...); err != nil {
		failErr(w, err)
		return
	}
	s.handleOrders(w, r)
}

// ---- reading pasted invoice text ----

var (
	itemRe   = regexp.MustCompile(`^(.*?)\s*\((\d{5})\)(.*)$`)
	invSkuRe = regexp.MustCompile(`\b([A-Z]\d{2}-[A-Z0-9]{2,3})-\d\.\d+-\d+[-A-Z0-9]*`)
	moneyRe  = regexp.MustCompile(`(?:[$€£]|USD|EUR|GBP|CAD|AUD)\s*(\d{1,4}(?:[.,]\d{3})*[.,]\d{2})|(\d{1,4}[.,]\d{2})\s*(?:USD|EUR|GBP|CAD|AUD|€)`)
	qtyRe    = regexp.MustCompile(`(?i)(?:\bqty\.?|\bquantity|[x×])\s*:?\s*(\d{1,3})\b|\b(\d{1,3})\s*[x×](?:\s|$)`)
	kgRe     = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*kg\b`)
	gramRe   = regexp.MustCompile(`(?i)\b(\d{3,4})\s*g\b`)
	orderRe  = regexp.MustCompile(`(?i)\b(?:order|invoice)\s*(?:no\.?|number|id|#)?\s*[:#]?\s*([A-Z]{0,4}\d[A-Z0-9-]{4,})`)
	isoRe    = regexp.MustCompile(`\b(\d{4}-\d{2}-\d{2})\b`)
	stopRe   = regexp.MustCompile(`(?i)^\s*(sub\s*total|total|shipping|delivery|tax|vat|gst|discount|payment|bill(ed)? to|ship(ped)? to)\b`)
	colQtyRe = regexp.MustCompile(`(?:^|\s{2,})(\d{1,3})(?:\s{2,}|$)`)
	matRe    = regexp.MustCompile(`(?i)\b(PLA|PETG|ABS|ASA|TPU|PA6?|PC|PVA|PET|PPS|PPA|Support)\b`)
)

func cents(s string) int {
	s = strings.ReplaceAll(s, ",", ".")
	if i := strings.LastIndex(s, "."); i >= 0 {
		s = strings.ReplaceAll(s[:i], ".", "") + s[i:]
	}
	f, _ := strconv.ParseFloat(s, 64)
	return int(f*100 + 0.5)
}

// ParseInvoice pulls filament lines out of invoice text pasted from a PDF,
// e-mail or order page. It looks for the store's "Colour Name (12345)"
// pattern and reads quantity, price and SKU from the same and the next few
// lines. It is a best effort: the result is shown for correction before it
// is saved.
func ParseInvoice(text string) Order {
	if strings.Contains(text, "SKU:") && strings.Contains(text, "Variant:") {
		return parseBambuInvoice(text)
	}
	o := Order{Items: []OrderItem{}}
	lines := strings.Split(strings.ReplaceAll(text, "\r", ""), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	if m := orderRe.FindStringSubmatch(text); m != nil {
		o.OrderNo = m[1]
	}
	if m := isoRe.FindStringSubmatch(text); m != nil {
		o.OrderedAt = m[1]
	}
	for i, line := range lines {
		m := itemRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		it := OrderItem{Name: strings.TrimSpace(m[1]), ColorCode: m[2], Qty: 1, NominalG: 1000}
		// "PLA Basic - Black (10101)" carries the product; otherwise it is
		// usually the line above.
		if p, n, ok := strings.Cut(it.Name, " - "); ok && matRe.MatchString(p) {
			it.Product, it.Name = strings.TrimSpace(p), strings.TrimSpace(n)
		} else {
			for j := i - 1; j >= 0 && j >= i-2; j-- {
				if lines[j] != "" && matRe.MatchString(lines[j]) && itemRe.FindString(lines[j]) == "" && len(lines[j]) < 60 {
					it.Product = strings.TrimPrefix(lines[j], "Bambu ")
					break
				}
			}
		}
		// The details run until the next item starts.
		block := []string{line}
		for j := i + 1; j < len(lines) && j <= i+5 && itemRe.FindString(lines[j]) == "" && !stopRe.MatchString(lines[j]); j++ {
			block = append(block, lines[j])
		}
		all := strings.Join(block, "\n")
		low := strings.ToLower(all)
		switch {
		case strings.Contains(low, "refill"):
			it.Form = "refill"
		case strings.Contains(low, "spool"):
			it.Form = "spool"
		}
		if k := kgRe.FindStringSubmatch(all); k != nil {
			f, _ := strconv.ParseFloat(k[1], 64)
			it.NominalG = int(f*1000 + 0.5)
		} else if g := gramRe.FindStringSubmatch(all); g != nil {
			it.NominalG, _ = strconv.Atoi(g[1])
		}
		if sku := invSkuRe.FindStringSubmatch(all); sku != nil {
			it.SKU, it.Code = sku[0], sku[1]
		}
		if q := qtyRe.FindStringSubmatch(all); q != nil {
			it.Qty, _ = strconv.Atoi(q[1] + q[2])
		} else if q := colQtyRe.FindStringSubmatch(m[3]); q != nil {
			it.Qty, _ = strconv.Atoi(q[1]) // a bare number in its own column of the item's row
		} else {
			for _, b := range block[1:] { // a line that is only a small number
				if n, err := strconv.Atoi(b); err == nil && n > 0 && n < 200 {
					it.Qty = n
					break
				}
			}
		}
		var amounts []int
		for _, p := range moneyRe.FindAllStringSubmatch(all, -1) {
			amounts = append(amounts, cents(p[1]+p[2]))
		}
		if len(amounts) > 0 {
			it.UnitCostCents = amounts[0]
			// A lone amount beside a quantity is usually the line total.
			if len(amounts) == 1 && it.Qty > 1 && amounts[0]%it.Qty == 0 && amounts[0]/it.Qty >= 500 {
				it.UnitCostCents = amounts[0] / it.Qty
			}
			for _, a := range amounts[1:] {
				if a > 0 && a < it.UnitCostCents {
					it.UnitCostCents = a // unit price is the smaller of unit and line total
				}
			}
		}
		if it.Qty < 1 {
			it.Qty = 1
		}
		o.Items = append(o.Items, it)
	}
	return o
}

func (s *Server) handleParseInvoice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text string `json:"text"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 512<<10)
	if !readJSON(w, r, &req) {
		return
	}
	o := ParseInvoice(req.Text)
	if len(o.Items) == 0 {
		fail(w, http.StatusUnprocessableEntity, "%s", fmt.Sprint("No filament lines found. They are recognised by a colour name followed by a five-digit code, like \"Black (10101)\". Add the items by hand instead."))
		return
	}
	writeJSON(w, http.StatusOK, o)
}

// ---- Bambu Lab store invoices ----

var (
	bblHeaderRe = regexp.MustCompile(`Price\(excl\.tax\)|^\s*Product\s+Tax\s+Items\s*$|^\s*discount\s+amount\s+SubTotal\s*$`)
	bblEndRe    = regexp.MustCompile(`^\s*Items Subtotal\b`)
	bblAmountRe = regexp.MustCompile(`\$\s?(\d{1,3}(?:,\d{3})*\.\d{2})`)
	bblQtyRe    = regexp.MustCompile(`(?:^|\s)(\d{1,3})\s+\$`)
	bblOrderRe  = regexp.MustCompile(`Order Number:\s*(\S+)`)
	bblDateRe   = regexp.MustCompile(`Invoice Date:\s*(\d{4}-\d{2}-\d{2})`)
	bblTotalRe  = regexp.MustCompile(`Grand total\s+\$\s?(\d{1,3}(?:,\d{3})*\.\d{2})`)
	cellRe      = regexp.MustCompile(`\s{2,}`)

	// A multi-roll pack: a filament SKU whose colour part is several
	// colours run together, like A00-KWDG-1.75-4000-SPL.
	packSkuRe   = regexp.MustCompile(`^[A-Z]\d{2}-[A-Z0-9]+-\d\.\d+-(\d{3,5})\b`)
	packCountRe = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*kg\s*[*x×]\s*(\d{1,2})\b`)
	boxWordRe   = regexp.MustCompile(`(?i)\b(mystery|pack|bundle|box)\b`)
	familyRe    = regexp.MustCompile(`(?i)\b(?:PLA|PETG|ABS|ASA|TPU|PAHT|PA6?|PC|PVA|PET|PPS|PPA)\b(?:[ -](?:Basic|Matte|Silk|Translucent|HF|CF|GF|Galaxy|Sparkle|Metal|Marble|Glow|Tough|Aero|Wood|Lite|Dynamic)\b)?`)
)

// parseBambuInvoice reads the invoice PDF the Bambu Lab store issues, as
// pdftotext -layout renders it. Each product is a block of lines set apart
// by blank lines. Its left column holds the product name, "SKU: ..." and
// "Variant: ...", each of which may wrap; one line of the block also carries
// the figures: quantity, price, an optional discount, tax and subtotal.
//
// A roll's cost is what was paid for it: (subtotal + tax) / quantity.
func parseBambuInvoice(text string) Order {
	o := Order{Vendor: "Bambu Lab", Currency: "USD", Items: []OrderItem{}}
	if m := bblOrderRe.FindStringSubmatch(text); m != nil {
		o.OrderNo = m[1]
	}
	if m := bblDateRe.FindStringSubmatch(text); m != nil {
		o.OrderedAt = m[1]
	}
	var blocks [][]string
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			blocks = append(blocks, cur)
		}
		cur = nil
	}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		line = strings.ReplaceAll(line, "\f", "")
		if bblEndRe.MatchString(line) {
			break
		}
		// The column headings repeat on every page, sometimes right under
		// a product with no blank line between.
		if strings.TrimSpace(line) == "" || bblHeaderRe.MatchString(line) {
			flush()
			continue
		}
		cur = append(cur, line)
	}
	flush()

	paid := 0
	for _, block := range blocks {
		if !strings.Contains(strings.Join(block, "\n"), "SKU:") {
			continue
		}
		indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }
		minIndent := 1 << 30
		for _, l := range block {
			minIndent = min(minIndent, indent(l))
		}
		// Sort the left column into product, SKU and variant, and find the
		// line with the figures.
		var product, sku, variant []string
		part := &product
		qty, amounts := 1, []int(nil)
		for _, l := range block {
			if a := bblAmountRe.FindAllStringSubmatch(l, -1); len(a) >= 3 && amounts == nil {
				for _, m := range a {
					amounts = append(amounts, cents(strings.ReplaceAll(m[1], ",", "")))
				}
				if q := bblQtyRe.FindStringSubmatch(l); q != nil {
					qty, _ = strconv.Atoi(q[1])
				}
			}
			if indent(l) >= minIndent+8 {
				continue // a line with only right-hand columns
			}
			left := cellRe.Split(strings.TrimSpace(l), 2)[0]
			switch {
			case strings.HasPrefix(left, "SKU:"):
				part, left = &sku, strings.TrimSpace(strings.TrimPrefix(left, "SKU:"))
			case strings.HasPrefix(left, "Variant:"):
				part, left = &variant, strings.TrimSpace(strings.TrimPrefix(left, "Variant:"))
			}
			*part = append(*part, left)
		}
		gift := false
		if len(product) > 1 && product[0] == "Gift" {
			gift, product = true, product[1:]
		}
		it := OrderItem{Product: strings.Join(product, " "), SKU: strings.Join(sku, ""), Qty: max(qty, 1), NominalG: 1000}
		v := strings.Join(variant, " ")
		linePaid := 0
		if n := len(amounts); n >= 3 {
			linePaid = amounts[n-1] + amounts[n-2] // subtotal + tax
		}
		paid += linePaid
		code := invSkuRe.FindStringSubmatch(it.SKU)
		m := itemRe.FindStringSubmatch(v)
		if code == nil || m == nil {
			if box, ok := readBox(it, v, linePaid); ok {
				// One box per unit bought, so each fills and closes on its own.
				for n := it.Qty; n > 0; n-- {
					o.Items = append(o.Items, box)
				}
				continue
			}
			// Kits, empty spools, printer parts: not something to scan in.
			name := it.Product
			if it.Qty > 1 {
				name += fmt.Sprintf(" × %d", it.Qty)
			}
			o.Skipped = append(o.Skipped, name)
			continue
		}
		it.Code, it.Name, it.ColorCode = code[1], strings.TrimSpace(m[1]), m[2]
		rest := strings.ToLower(m[3])
		switch {
		case strings.Contains(rest, "refill"):
			it.Form = "refill"
		case strings.Contains(rest, "spool"):
			it.Form = "spool"
		}
		if k := kgRe.FindStringSubmatch(rest); k != nil {
			f, _ := strconv.ParseFloat(k[1], 64)
			it.NominalG = int(f*1000 + 0.5)
		} else if g := gramRe.FindStringSubmatch(rest); g != nil {
			it.NominalG, _ = strconv.Atoi(g[1])
		}
		it.UnitCostCents = (linePaid + it.Qty/2) / it.Qty
		if gift && linePaid == 0 {
			it.Name += " (gift)"
			it.Gift = true
		}
		o.Items = append(o.Items, it)
	}
	// The lines should add up to the invoice total, bar shipping. If they
	// do not, a line was misread.
	if m := bblTotalRe.FindStringSubmatch(text); m != nil {
		total := cents(strings.ReplaceAll(m[1], ",", ""))
		if d := total - paid; d < -2 || d > 2 {
			o.Warning = fmt.Sprintf("The lines read add up to %.2f but the invoice total is %.2f. Check the prices; shipping is not included in them.",
				float64(paid)/100, float64(total)/100)
		}
	}
	return o
}

// readBox turns an invoice line that names no single filament into a box,
// if it is one: a multi-roll pack or a mystery box. it carries the line's
// product, SKU and quantity; v is its variant text. What the box holds is
// read from the filament types its name and variant mention.
func readBox(it OrderItem, v string, linePaid int) (OrderItem, bool) {
	pack := packSkuRe.FindStringSubmatch(it.SKU)
	var families []string
	for _, f := range familyRe.FindAllString(it.Product+" / "+v, -1) {
		f = strings.ReplaceAll(f, "-", " ")
		if !slices.ContainsFunc(families, func(x string) bool { return strings.EqualFold(x, f) }) {
			families = append(families, f)
		}
	}
	if pack == nil && !(boxWordRe.MatchString(it.Product) && len(families) > 0) {
		return OrderItem{}, false
	}
	box := OrderItem{Product: it.Product, SKU: it.SKU, NominalG: 1000, Box: true, Materials: strings.Join(families, ", "),
		BoxCostCents: (linePaid + it.Qty/2) / it.Qty}
	low := strings.ToLower(v)
	switch {
	case strings.Contains(low, "refill"):
		box.Form = "refill"
	case strings.Contains(low, "spool"):
		box.Form = "spool"
	}
	if m := packCountRe.FindStringSubmatch(v); m != nil {
		f, _ := strconv.ParseFloat(m[1], 64)
		box.NominalG = int(f*1000 + 0.5)
		box.Qty, _ = strconv.Atoi(m[2])
	} else if pack != nil {
		g, _ := strconv.Atoi(pack[1])
		box.Qty = g / 1000
	}
	return box, true
}

// ---- placing a roll that cannot be scanned yet ----

// PlaceUnscanned takes one waiting roll of a purchase into the inventory
// without a scan: a spool record that stands in for it until its tag is
// read. It is taken to be unopened, so it counts as full.
func (s *Store) PlaceUnscanned(itemID int64, form string) (int64, error) {
	var it OrderItem
	err := s.db.QueryRow(`SELECT product, name, code, form, nominal_g FROM order_items WHERE id = ? AND box = 0 AND received < qty`, itemID).
		Scan(&it.Product, &it.Name, &it.Code, &it.Form, &it.NominalG)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNonePending
	}
	if err != nil {
		return 0, err
	}
	if it.Form != "" {
		form = it.Form // the invoice knows better
	}
	if form != "refill" {
		form = "spool"
	}
	uid := make([]byte, 12)
	rand.Read(uid)
	material, _, _ := strings.Cut(it.Product, " ")
	res, err := s.db.Exec(`INSERT INTO spools(tray_uid, unscanned, material, detail, variant_id, color_name, nominal_g, form,
		state_id, created_at, updated_at) VALUES(?, 1, ?, ?, ?, ?, ?, ?,
		(SELECT id FROM states WHERE form = ? AND sealed = 1 ORDER BY sort, id LIMIT 1), ?, ?)`,
		"unscanned-"+hex.EncodeToString(uid), material, it.Product, it.Code, it.Name, it.NominalG, form, form, now(), now())
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if err := s.LinkSpool(id, itemID); err != nil { // sets the cost and takes it off the waiting list
		s.Exec(`DELETE FROM spools WHERE id = ?`, id)
		return 0, err
	}
	return id, nil
}

func (s *Server) handlePlaceItem(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SlotID *int64 `json:"slot_id"` // omit for the first free slot of its kind
		Form   string `json:"form"`    // used only when the invoice does not say
	}
	if !readJSON(w, r, &req) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := s.store.PlaceUnscanned(pathID(r), req.Form)
	if errors.Is(err, ErrNonePending) {
		fail(w, http.StatusConflict, "no roll of that item is waiting")
		return
	}
	if err != nil {
		failErr(w, err)
		return
	}
	// Without a slot there is no point in the stand-in record, so undo it.
	undo := func(status int, msg string) {
		s.store.UnlinkSpool(id)
		s.store.Exec(`DELETE FROM spools WHERE id = ?`, id)
		fail(w, status, "%s", msg)
	}
	sp, err := s.store.Spool(id)
	if err != nil {
		failErr(w, err)
		return
	}
	if req.SlotID != nil {
		if err := s.store.SetSlot(id, req.SlotID); err != nil {
			undo(http.StatusConflict, "that slot is taken or does not exist")
			return
		}
	} else if ok, err := s.store.AssignSlot(id, sp.Form); err != nil || !ok {
		undo(http.StatusConflict, "no free "+sp.Form+" slot; add a rack or pick a slot")
		return
	}
	if sp, err = s.store.Spool(id); err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sp)
}
