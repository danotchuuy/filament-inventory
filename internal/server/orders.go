package server

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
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
	Qty           int    `json:"qty"`
	Received      int    `json:"received"`
	Pending       int    `json:"pending"`
}

type Order struct {
	ID        int64       `json:"id"`
	Vendor    string      `json:"vendor"`
	OrderNo   string      `json:"order_no"`
	OrderedAt string      `json:"ordered_at"` // YYYY-MM-DD
	Currency  string      `json:"currency"`
	Note      string      `json:"note"`
	InvoiceID *int64      `json:"invoice_id"` // the uploaded PDF, when there is one
	Items     []OrderItem `json:"items"`
}

func (s *Store) Orders() ([]Order, error) {
	rows, err := s.db.Query(`SELECT o.id, o.vendor, o.order_no, o.ordered_at, o.currency, o.note, o.invoice_id,
		i.id, i.product, i.name, i.color_code, i.code, i.sku, i.form, i.nominal_g, i.unit_cost_cents, i.qty, i.received
		FROM orders o LEFT JOIN order_items i ON i.order_id = o.id ORDER BY o.ordered_at DESC, o.id DESC, i.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Order{}
	for rows.Next() {
		var o Order
		var id, nominal, cost, qty, received, invoice sql.NullInt64
		var product, name, colorCode, code, sku, form sql.NullString
		if err := rows.Scan(&o.ID, &o.Vendor, &o.OrderNo, &o.OrderedAt, &o.Currency, &o.Note, &invoice,
			&id, &product, &name, &colorCode, &code, &sku, &form, &nominal, &cost, &qty, &received); err != nil {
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
			cur.Items = append(cur.Items, OrderItem{ID: id.Int64, OrderID: cur.ID, Product: product.String, Name: name.String,
				ColorCode: colorCode.String, Code: code.String, SKU: sku.String, Form: form.String, NominalG: int(nominal.Int64),
				UnitCostCents: int(cost.Int64), Qty: int(qty.Int64), Received: int(received.Int64),
				Pending: max(int(qty.Int64-received.Int64), 0)})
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
		if _, err := tx.Exec(`INSERT INTO order_items(order_id, product, name, color_code, code, sku, form, nominal_g, unit_cost_cents, qty)
			VALUES(?,?,?,?,?,?,?,?,?,?)`, id, it.Product, it.Name, it.ColorCode, strings.ToUpper(it.Code), it.SKU, it.Form,
			it.NominalG, it.UnitCostCents, it.Qty); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MatchPending finds the purchase a newly scanned spool most likely came
// from: the oldest pending item with the tag's variant code. Items without a
// code match on product name, but only when that is unambiguous.
func (s *Store) MatchPending(variantID, detail string) (*OrderItem, error) {
	const sel = `SELECT i.id, i.name, i.form, i.unit_cost_cents FROM order_items i JOIN orders o ON o.id = i.order_id
		WHERE i.received < i.qty AND `
	const order = ` ORDER BY o.ordered_at, o.id, i.id`
	read := func(q string, arg string) ([]OrderItem, error) {
		rows, err := s.db.Query(sel+q+order, arg)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var l []OrderItem
		for rows.Next() {
			var it OrderItem
			if err := rows.Scan(&it.ID, &it.Name, &it.Form, &it.UnitCostCents); err != nil {
				return nil, err
			}
			l = append(l, it)
		}
		return l, rows.Err()
	}
	if variantID != "" {
		l, err := read(`i.code <> '' AND UPPER(i.code) = UPPER(?)`, variantID)
		if err != nil || len(l) > 0 {
			return first(l), err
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

func first(l []OrderItem) *OrderItem {
	if len(l) == 0 {
		return nil
	}
	return &l[0]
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
	var cost int
	var form string
	err = tx.QueryRow(`SELECT unit_cost_cents, form FROM order_items WHERE id = ? AND received < qty`, itemID).Scan(&cost, &form)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNonePending
	}
	if err != nil {
		return err
	}
	if err := unlink(tx, spoolID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE order_items SET received = received + 1 WHERE id = ?`, itemID); err != nil {
		return err
	}
	q := `UPDATE spools SET cost_cents = ?, order_item_id = ?, updated_at = ? WHERE id = ?`
	args := []any{cost, itemID, now(), spoolID}
	if form == "spool" || form == "refill" {
		q = `UPDATE spools SET cost_cents = ?, order_item_id = ?, updated_at = ?, form = ? WHERE id = ?`
		args = []any{cost, itemID, now(), form, spoolID}
	}
	if _, err := tx.Exec(q, args...); err != nil {
		return err
	}
	return tx.Commit()
}

func unlink(tx *sql.Tx, spoolID int64) error {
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
		errs = append(errs, s.store.Exec(`UPDATE order_items SET qty = MAX(?, received) WHERE id = ?`, *req.Qty, id))
	}
	if req.UnitCostCents != nil && *req.UnitCostCents >= 0 {
		errs = append(errs, s.store.Exec(`UPDATE order_items SET unit_cost_cents = ? WHERE id = ?`, *req.UnitCostCents, id))
	}
	if req.Code != nil {
		errs = append(errs, s.store.Exec(`UPDATE order_items SET code = ? WHERE id = ?`, strings.ToUpper(strings.TrimSpace(*req.Code)), id))
	}
	if err := errors.Join(errs...); err != nil {
		failErr(w, err)
		return
	}
	s.handleOrders(w, r)
}

// ---- reading pasted invoice text ----

var (
	itemRe   = regexp.MustCompile(`^(.*?)\s*\((\d{5})\)(.*)$`)
	invSkuRe = regexp.MustCompile(`\b([A-Z]\d{2}-[A-Z0-9]{2})-\d\.\d+-\d+[-A-Z0-9]*`)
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
