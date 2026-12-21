// Package server is the inventory HTTP API and web page.
package server

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danotchuuy/filament-inventory/internal/bambu"
	"github.com/danotchuuy/filament-inventory/internal/makerworld"
)

//go:embed web
var webFS embed.FS

type Server struct {
	store   *Store
	token   string
	version string
	mw      *makerworld.Client

	mu   sync.Mutex // serialises scans so two stations cannot claim one slot
	last *ScanResult

	printer *printerLink
	camera  cameraFeed
	mode    stationMode // chosen on the kiosk
	scale   stationScale

	dampMu   sync.Mutex
	dampSaid map[string]bool // filament-unit zones already reported as damp

	projects  projectCache // print files read from the printer
	fakeFiles printerFiles // tests only
}

func New(store *Store, stationToken, version string) *Server {
	s := &Server{store: store, token: stationToken, version: version, mw: makerworld.NewClient()}
	s.printer = &printerLink{srv: s, status: PrinterStatus{Trays: []PrinterTray{}}}
	return s
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServer(http.FS(static)))

	mux.HandleFunc("POST /api/station/scan", s.handleStationScan)
	mux.HandleFunc("GET /api/station/last", s.handleLast)
	mux.HandleFunc("POST /api/station/weight", s.handleStationWeight)
	mux.HandleFunc("POST /api/station/zero", s.handleStationZero)
	mux.HandleFunc("GET /api/station/kiosk", s.handleKiosk)
	mux.HandleFunc("PUT /api/station/mode", s.handleSetMode)
	mux.HandleFunc("POST /api/sim/scan", s.handleSimScan)

	mux.HandleFunc("GET /api/spools", s.handleSpools)
	mux.HandleFunc("GET /api/spools/{id}", s.handleSpool)
	mux.HandleFunc("PATCH /api/spools/{id}", s.handlePatchSpool)
	mux.HandleFunc("POST /api/spools/{id}/move", s.handleMove)
	mux.HandleFunc("DELETE /api/spools/{id}", s.handleDeleteSpool)

	mux.HandleFunc("GET /api/orders", s.handleOrders)
	mux.HandleFunc("POST /api/orders", s.handleAddOrder)
	mux.HandleFunc("POST /api/orders/parse", s.handleParseInvoice)
	mux.HandleFunc("DELETE /api/orders/{id}", s.handleDeleteOrder)
	mux.HandleFunc("POST /api/invoices", s.handleUploadInvoice)
	mux.HandleFunc("GET /api/invoices/{id}", s.handleInvoice)
	mux.HandleFunc("GET /api/invoices/{id}/text", s.handleInvoice)
	mux.HandleFunc("PATCH /api/order-items/{id}", s.handlePatchItem)
	mux.HandleFunc("POST /api/order-items/{id}/place", s.handlePlaceItem)

	mux.HandleFunc("GET /api/racks", s.handleRacks)
	mux.HandleFunc("POST /api/racks", s.handleAddRack)
	mux.HandleFunc("PATCH /api/racks/{id}", s.handlePatchRack)
	mux.HandleFunc("DELETE /api/racks/{id}", s.handleDeleteRack)

	mux.HandleFunc("GET /api/filaments", s.handleFilaments)
	mux.HandleFunc("GET /api/find", s.handleFind)
	mux.HandleFunc("GET /api/makerworld", s.handleMakerworld)
	mux.HandleFunc("GET /api/states", s.handleStates)
	mux.HandleFunc("POST /api/states", s.handleAddState)
	mux.HandleFunc("PUT /api/states/{id}", s.handlePutState)
	mux.HandleFunc("DELETE /api/states/{id}", s.handleDeleteState)
	mux.HandleFunc("GET /api/reorder", s.handleReorder)
	mux.HandleFunc("PUT /api/minimums", s.handlePutMinimum)
	mux.HandleFunc("GET /api/usage", s.handleUsage)
	mux.HandleFunc("GET /api/backup", s.handleBackup)
	mux.HandleFunc("GET /api/printer", s.handlePrinter)
	mux.HandleFunc("GET /api/printer/raw", s.handlePrinterRaw)
	mux.HandleFunc("POST /api/notify/test", s.handleNotifyTest)
	mux.HandleFunc("GET /api/printer/now", s.handlePrinterNow)
	mux.HandleFunc("GET /api/printer/camera", s.handlePrinterCamera)
	mux.HandleFunc("GET /api/printer/camera/stream", s.handlePrinterStream)
	mux.HandleFunc("GET /api/printer/camera/status", s.handleCameraStatus)
	mux.HandleFunc("POST /api/printer/add", s.handlePrinterAdd)
	mux.HandleFunc("GET /api/prints", s.handlePrints)
	mux.HandleFunc("DELETE /api/prints/{id}", s.handleDeletePrint)
	mux.HandleFunc("GET /api/slices", s.handleSlices)
	mux.HandleFunc("POST /api/slices", s.handleUploadSlice)
	mux.HandleFunc("POST /api/slices/{id}/record", s.handleRecordSlice)
	mux.HandleFunc("DELETE /api/slices/{id}", s.handleDeleteSlice)
	mux.HandleFunc("GET /api/printer/files", s.handlePrinterFiles)
	mux.HandleFunc("GET /api/printer/slice", s.handlePrinterSlice)
	mux.HandleFunc("GET /api/printer/plan", s.handlePrinterPlan)
	mux.HandleFunc("GET /api/printer/plan/thumb", s.handlePrinterThumb)
	mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"version": s.version})
	})
	mux.HandleFunc("PUT /api/settings", s.handlePutSettings)
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, format string, args ...any) {
	writeJSON(w, status, map[string]string{"error": fmt.Sprintf(format, args...)})
}

func failErr(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNotFound) {
		fail(w, http.StatusNotFound, "not found")
		return
	}
	log.Printf("error: %v", err)
	fail(w, http.StatusInternalServerError, "%v", err)
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "bad JSON: %v", err)
		return false
	}
	return true
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

// ---- scanning ----

// ScanResult is what the station shows after a scan.
type ScanResult struct {
	Spool    *Spool  `json:"spool"`
	New      bool    `json:"new"`
	Weighed  bool    `json:"weighed"`
	Location string  `json:"location"` // empty when no slot is free
	Message  string  `json:"message"`
	At       string  `json:"at"`
	States   []State `json:"states"` // what the station offers on its knob

	Empty       bool `json:"empty"`        // next to nothing left: the station offers to archive it
	Archived    bool `json:"archived"`     // it was archived by this scan
	EmptySpools int  `json:"empty_spools"` // empty reusable spools now on hand
}

// guessForm decides whether a first-seen roll is a bare refill. A full
// refill weighs about nominal + refill core; anything else is taken to be
// on a spool. A part-used spool can land in the same window, so the web
// page lets the user correct it.
func guessForm(nominal int, gross *int, st Settings) string {
	if gross == nil || nominal == 0 {
		return "spool"
	}
	if d := *gross - (nominal + st.TareRefillG); d >= -50 && d <= 50 {
		return "refill"
	}
	return "spool"
}

// scanOpts are the optional parts of a scan.
type scanOpts struct {
	StateID *int64 // the state chosen on the station; nil lets the server pick
	Amend   bool   // a re-send of the previous scan with a different state
	Receive bool   // the station is in "receive shipment" mode: rolls are arriving, not coming back from the printer

	Checkout bool // the station is in "taking out" mode: the roll is leaving for the printer
	Archive  bool // the knob was pressed on an empty roll: retire it
	Sticker  bool // a plain NFC sticker, not a Bambu Lab tag
}

func optsFor(stateID *int64, amend bool, mode string, archive bool) scanOpts {
	return scanOpts{StateID: stateID, Amend: amend, Receive: mode == "receive", Checkout: mode == "checkout", Archive: archive}
}

// A roll that weighs at least this much less than last time has been printed from.
const usedDropG = 15

func (s *Server) scan(dump []byte, gross *int, opt scanOpts) (*ScanResult, error) {
	tag, err := bambu.Parse(dump)
	if err != nil {
		return nil, badRequest{err}
	}
	return s.scanTag(tag, gross, opt)
}

// stickerPrefix starts the roll id of a roll known by a plain NFC sticker
// and not a Bambu Lab tag. Such a sticker says nothing but its own
// number, so what the roll is has to be typed in.
const stickerPrefix = "nfc"

// scanSticker handles a plain NFC sticker, by its number in hex. The first
// time one is seen it makes a roll with nothing filled in.
func (s *Server) scanSticker(uid string, gross *int, opt scanOpts) (*ScanResult, error) {
	uid = strings.ToLower(strings.TrimSpace(uid))
	if b, err := hex.DecodeString(uid); err != nil || len(b) < 4 || len(b) > 10 {
		return nil, badRequest{errors.New("uid is not the hex number of a tag")}
	}
	opt.Sticker = true
	return s.scanTag(&bambu.Tag{TagUID: uid, TrayUID: stickerPrefix + uid, Detail: "Unnamed roll", ColorHex: "808080ff",
		NominalG: 1000, DiameterMM: 1.75}, gross, opt)
}

func (s *Server) scanTag(tag *bambu.Tag, gross *int, opt scanOpts) (*ScanResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	st, err := s.store.Settings()
	if err != nil {
		return nil, err
	}
	form := guessForm(tag.NominalG, gross, st)
	if opt.Sticker {
		form = "spool" // its weight when full is not known yet
	}
	id, created, adopted, err := s.store.UpsertTag(tag, form)
	if err != nil {
		return nil, err
	}
	// A spool seen for the first time may be one of the rolls waiting on the
	// purchases stack. Linking it gives it a cost and, when the invoice says
	// so, settles whether it is a refill before a rack is chosen.
	fromOrder := false
	if created && !opt.Sticker {
		item, err := s.store.MatchPending(tag.VariantID, tag.Detail)
		if err != nil {
			return nil, err
		}
		// While a shipment is being received, a roll no order names may
		// have come out of a pack or mystery box.
		if item == nil && opt.Receive {
			if item, err = s.store.MatchBox(tag.Detail, tag.Material); err != nil {
				return nil, err
			}
		}
		if item != nil {
			err := s.store.LinkSpool(id, item.ID)
			if err != nil && !errors.Is(err, ErrNonePending) {
				return nil, err
			}
			fromOrder = err == nil
		}
	}
	// Has it lost weight since it was last on the scale?
	lighter := false
	if gross != nil && !created && !opt.Amend {
		before, err := s.store.Spool(id)
		if err != nil {
			return nil, err
		}
		lighter = before.GrossG != nil && *gross <= *before.GrossG-usedDropG
	}
	if gross != nil {
		if err := s.store.RecordWeight(id, *gross, opt.Amend); err != nil {
			return nil, err
		}
	}
	sp, err := s.store.Spool(id)
	if err != nil {
		return nil, err
	}
	// Settle the roll's state.
	states, err := s.store.States()
	if err != nil {
		return nil, err
	}
	isNew := created || adopted
	cur := (*State)(nil)
	if sp.StateID != nil {
		cur = findState(states, *sp.StateID)
	}
	var state *State
	switch {
	case opt.StateID != nil:
		// Chosen on the station's knob.
		if state = findState(states, *opt.StateID); state == nil {
			return nil, badRequest{errors.New("no such state")}
		}
	case opt.Receive && isNew:
		// Arriving in a shipment: still wrapped.
		state = defaultState(states, sp.Form, true)
	case created && fromOrder:
		// Not in receive mode, but it matches a purchase that was waiting.
		state = defaultState(states, sp.Form, true)
	case created:
		// Never seen and not expected: stock that has been around. A
		// spool is taken to be part-used; a bare refill cannot be.
		if state = usedState(states); state == nil || sp.Form == "refill" {
			state = defaultState(states, sp.Form, false)
		}
	case !opt.Receive && lighter && (cur == nil || !cur.Used):
		// Back from the printer with less on it than before.
		state = usedState(states)
	case sp.StateID == nil:
		state = defaultState(states, sp.Form, false)
	}
	if state != nil {
		if err := s.store.setState(sp, state); err != nil {
			return nil, err
		}
		if sp, err = s.store.Spool(id); err != nil {
			return nil, err
		}
	}
	if gross != nil {
		if err := s.store.stampNet(id); err != nil {
			return nil, err
		}
	}
	// Where it goes: out to the printer, into the bin, or onto a rack.
	archived := false
	switch {
	case opt.Archive && sp.Empty:
		err, archived = s.store.archive(sp), true
	case opt.Checkout:
		err = s.store.checkOut(id, "")
	default:
		if sp.InPrinter {
			err = s.store.checkIn(id)
		}
		if sp.Loc == nil && err == nil {
			_, err = s.store.AssignSlot(id, sp.Form)
		}
	}
	if err != nil {
		return nil, err
	}
	if sp, err = s.store.Spool(id); err != nil {
		return nil, err
	}
	settings, err := s.store.Settings()
	if err != nil {
		return nil, err
	}
	res := &ScanResult{Spool: sp, New: created, Weighed: gross != nil, Location: sp.Location, At: now(), States: states,
		Empty: sp.Empty && !archived, Archived: archived, EmptySpools: settings.EmptySpools}
	switch {
	case archived:
		res.Message = fmt.Sprintf("Archived. Empty spools on hand: %d", settings.EmptySpools)
	case res.Empty:
		res.Message = "Looks empty. Press the knob to archive it."
	case opt.Checkout:
		res.Message = "Checked out to the printer"
	case sp.Loc == nil:
		res.Message = "No free " + sp.Form + " slot. Add a rack on the web page."
	case opt.Receive && !isNew:
		res.Message = "Already in the inventory, not part of this shipment"
	case opt.Receive && !fromOrder && !adopted:
		res.Message = "Received, but not on any order"
	case created && opt.Sticker:
		res.Message = "New sticker. Say what this roll is on the web page."
	case adopted:
		res.Message = "Placed " + sp.Form + " now scanned"
	case fromOrder:
		res.Message = "New " + sp.Form + " received from a purchase"
	case created:
		res.Message = "New " + sp.Form + " registered"
	default:
		res.Message = "Known " + sp.Form
	}
	s.last = res
	return res, nil
}

type badRequest struct{ error }

func (s *Server) writeScan(w http.ResponseWriter, res *ScanResult, err error) {
	var br badRequest
	if errors.As(err, &br) {
		fail(w, http.StatusUnprocessableEntity, "%v", br.error)
		return
	}
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// fromStation checks the station's token, if one is set, and answers the
// request itself when it is wrong.
func (s *Server) fromStation(w http.ResponseWriter, r *http.Request) bool {
	if s.token == "" {
		return true
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
		fail(w, http.StatusUnauthorized, "bad station token")
		return false
	}
	return true
}

func (s *Server) handleStationScan(w http.ResponseWriter, r *http.Request) {
	if !s.fromStation(w, r) {
		return
	}
	var req struct {
		Blocks  string   `json:"blocks"`   // hex of the tag's blocks from block 0
		UID     string   `json:"uid"`      // instead of blocks: the number of a plain NFC sticker, in hex
		WeightG *float64 `json:"weight_g"` // gross scale reading; omit when not weighed
		StateID *int64   `json:"state_id"` // chosen on the station's knob; omit to let the server pick
		Amend   bool     `json:"amend"`    // same placement re-sent with another state
		Mode    string   `json:"mode"`     // "receive" while the station is receiving a shipment, "checkout" while rolls are being taken out
		Archive bool     `json:"archive"`  // retire the roll if it is empty
	}
	if !readJSON(w, r, &req) {
		return
	}
	dump, err := hex.DecodeString(req.Blocks)
	if err != nil {
		fail(w, http.StatusBadRequest, "blocks is not hex")
		return
	}
	var gross *int
	if req.WeightG != nil && *req.WeightG >= 0 && *req.WeightG < 20000 {
		g := int(*req.WeightG + 0.5)
		gross = &g
	}
	opt := optsFor(req.StateID, req.Amend, s.mode.effective(req.Mode), req.Archive)
	var res *ScanResult
	if req.Blocks == "" && req.UID != "" {
		res, err = s.scanSticker(req.UID, gross, opt)
	} else {
		res, err = s.scan(dump, gross, opt)
	}
	s.writeScan(w, res, err)
}

func (s *Server) handleLast(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, s.last)
}

// handleSimScan stands in for the hardware: it builds a tag dump from a
// few fields and runs it through the same path a real scan takes.
func (s *Server) handleSimScan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Sticker   string `json:"sticker"`    // the number of a plain NFC sticker: scan that and ignore the rest
		TrayUID   string `json:"tray_uid"`   // blank makes a new spool
		VariantID string `json:"variant_id"` // e.g. A00-K0
		Detail    string `json:"detail"`
		ColorHex  string `json:"color_hex"` // RRGGBB or RRGGBBAA
		NominalG  int    `json:"nominal_g"`
		GrossG    *int   `json:"gross_g"`
		StateID   *int64 `json:"state_id"`
		Amend     bool   `json:"amend"`
		Mode      string `json:"mode"`
		Archive   bool   `json:"archive"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Sticker != "" {
		res, err := s.scanSticker(req.Sticker, req.GrossG, optsFor(req.StateID, req.Amend, s.mode.effective(req.Mode), req.Archive))
		s.writeScan(w, res, err)
		return
	}
	if req.TrayUID == "" {
		b := make([]byte, 16)
		rand.Read(b)
		req.TrayUID = hex.EncodeToString(b)
	}
	if req.ColorHex == "" {
		req.ColorHex = "00ae42"
	}
	if len(req.ColorHex) == 6 {
		req.ColorHex += "ff"
	}
	if req.Detail == "" {
		req.Detail = "PLA Basic"
	}
	if req.NominalG == 0 {
		req.NominalG = 1000
	}
	material, _, _ := strings.Cut(req.Detail, " ")
	dump, err := bambu.Encode(bambu.Tag{
		TagUID: req.TrayUID[:min(8, len(req.TrayUID))], TrayUID: req.TrayUID,
		VariantID: req.VariantID, Material: material, Detail: req.Detail, ColorHex: strings.ToLower(req.ColorHex),
		NominalG: req.NominalG, DiameterMM: 1.75, LengthM: req.NominalG * 330 / 1000,
		DryTempC: 55, DryHours: 8, BedTempC: 60, HotendMinC: 190, HotendMaxC: 230,
		ProducedAt: time.Now().Format("2006-01-02 15:04"),
	})
	if err != nil {
		fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	res, err := s.scan(dump, req.GrossG, optsFor(req.StateID, req.Amend, s.mode.effective(req.Mode), req.Archive))
	s.writeScan(w, res, err)
}

// ---- spools ----

func (s *Server) handleSpools(w http.ResponseWriter, r *http.Request) {
	where := `WHERE p.archived = 0`
	if r.URL.Query().Get("archived") == "1" {
		where = `WHERE p.archived = 1`
	}
	l, err := s.store.Spools(where)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func sameFilament(a, b *Spool) bool {
	return strings.EqualFold(a.Detail, b.Detail) && a.ColorHex == b.ColorHex
}

func (s *Server) handleSpool(w http.ResponseWriter, r *http.Request) {
	sp, err := s.store.Spool(pathID(r))
	if err != nil {
		failErr(w, err)
		return
	}
	hist, err := s.store.Weighings(sp.ID)
	if err != nil {
		failErr(w, err)
		return
	}
	all, err := s.store.Spools(`WHERE p.archived = 0 AND p.id <> ?`, sp.ID)
	if err != nil {
		failErr(w, err)
		return
	}
	same := []Spool{}
	for i := range all {
		if sameFilament(sp, &all[i]) {
			same = append(same, all[i])
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"spool": sp, "weighings": hist, "same_filament": same})
}

func (s *Server) handlePatchSpool(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	old, err := s.store.Spool(id)
	if err != nil {
		failErr(w, err)
		return
	}
	var req struct {
		ColorName *string `json:"color_name"`
		ColorHex  *string `json:"color_hex"` // RRGGBB or RRGGBBAA, for a roll whose tag gave none or the wrong one
		// What the roll is, for one known by a plain sticker; a Bambu Lab
		// tag says these itself.
		Detail        *string         `json:"detail"`   // the product, like "PolyTerra PLA"
		Material      *string         `json:"material"` // PLA, PETG, ...
		NominalG      *int            `json:"nominal_g"`
		DryTempC      *int            `json:"dry_temp_c"`
		DryHours      *int            `json:"dry_hours"`
		HotendMinC    *int            `json:"hotend_min_c"`
		HotendMaxC    *int            `json:"hotend_max_c"`
		BedTempC      *int            `json:"bed_temp_c"`
		Note          *string         `json:"note"`
		Form          *string         `json:"form"`
		Archived      *bool           `json:"archived"`
		GrossG        *int            `json:"gross_g"`
		TareOverrideG json.RawMessage `json:"tare_override_g"` // number, or null to clear
		CostCents     json.RawMessage `json:"cost_cents"`      // number, or null to clear
		OrderItemID   json.RawMessage `json:"order_item_id"`   // a pending purchase item, or null to unlink
		StateID       json.RawMessage `json:"state_id"`        // a state, or null for none
		Dried         *bool           `json:"dried"`           // true: dried just now; false: forget
		InPrinter     *bool           `json:"in_printer"`      // taken out to the printer, or brought back
		PrinterSlot   *string         `json:"printer_slot"`    // with in_printer: the slot it is in, like "AMS 1 / Slot 1"
	}
	if !readJSON(w, r, &req) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	do := func(q string, args ...any) { errs = append(errs, s.store.Exec(q, append(args, now(), id)...)) }
	if req.Detail != nil || req.Material != nil || req.NominalG != nil || req.DryTempC != nil || req.DryHours != nil ||
		req.HotendMinC != nil || req.HotendMaxC != nil || req.BedTempC != nil {
		if !old.Custom {
			fail(w, http.StatusUnprocessableEntity, "what this roll is comes from its Bambu Lab tag and cannot be changed")
			return
		}
		if req.Detail != nil {
			if d := strings.TrimSpace(*req.Detail); d != "" && len(d) <= 60 {
				do(`UPDATE spools SET detail=?, updated_at=? WHERE id=?`, d)
			} else {
				fail(w, http.StatusBadRequest, "the filament needs a name of at most 60 characters")
				return
			}
		}
		if req.Material != nil {
			do(`UPDATE spools SET material=?, updated_at=? WHERE id=?`, strings.ToUpper(strings.TrimSpace(*req.Material)))
		}
		for col, v := range map[string]*int{"nominal_g": req.NominalG, "dry_temp_c": req.DryTempC, "dry_hours": req.DryHours,
			"hotend_min_c": req.HotendMinC, "hotend_max_c": req.HotendMaxC, "bed_temp_c": req.BedTempC} {
			if v == nil {
				continue
			}
			if *v < 0 || *v > 20000 || (col == "nominal_g" && *v == 0) {
				fail(w, http.StatusBadRequest, "%s is out of range", col)
				return
			}
			do(`UPDATE spools SET `+col+`=?, updated_at=? WHERE id=?`, *v)
		}
	}
	if req.ColorName != nil {
		do(`UPDATE spools SET color_name=?, updated_at=? WHERE id=?`, strings.TrimSpace(*req.ColorName))
	}
	if req.ColorHex != nil {
		c := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(*req.ColorHex), "#"))
		if len(c) == 6 {
			c += "ff"
		}
		if b, err := hex.DecodeString(c); err != nil || len(b) != 4 {
			fail(w, http.StatusBadRequest, "color_hex must be RRGGBB or RRGGBBAA")
			return
		}
		do(`UPDATE spools SET color_hex=?, updated_at=? WHERE id=?`, c)
	}
	if req.Note != nil {
		do(`UPDATE spools SET note=?, updated_at=? WHERE id=?`, *req.Note)
	}
	if len(req.TareOverrideG) > 0 {
		var n *int
		if err := json.Unmarshal(req.TareOverrideG, &n); err != nil || (n != nil && (*n < 0 || *n > 5000)) {
			fail(w, http.StatusBadRequest, "tare_override_g must be 0-5000 or null")
			return
		}
		do(`UPDATE spools SET tare_override_g=?, updated_at=? WHERE id=?`, n)
	}
	if len(req.OrderItemID) > 0 {
		var item *int64
		if err := json.Unmarshal(req.OrderItemID, &item); err != nil {
			fail(w, http.StatusBadRequest, "order_item_id must be a number or null")
			return
		}
		if item == nil {
			errs = append(errs, s.store.UnlinkSpool(id))
		} else if err := s.store.LinkSpool(id, *item); errors.Is(err, ErrNonePending) {
			fail(w, http.StatusConflict, "%v", err)
			return
		} else {
			errs = append(errs, err)
		}
	}
	if len(req.CostCents) > 0 {
		var n *int
		if err := json.Unmarshal(req.CostCents, &n); err != nil || (n != nil && *n < 0) {
			fail(w, http.StatusBadRequest, "cost_cents must be a non-negative number or null")
			return
		}
		do(`UPDATE spools SET cost_cents=?, updated_at=? WHERE id=?`, n)
	}
	if req.GrossG != nil {
		if *req.GrossG < 0 || *req.GrossG > 20000 {
			fail(w, http.StatusBadRequest, "gross_g out of range")
			return
		}
		errs = append(errs, s.store.RecordWeight(id, *req.GrossG, false))
	}
	if req.Form != nil && *req.Form != old.Form {
		if *req.Form != "spool" && *req.Form != "refill" {
			fail(w, http.StatusBadRequest, "form must be spool or refill")
			return
		}
		// A refill loaded onto a spool (or the reverse) belongs in the other
		// kind of rack, so give up the old slot and take a new one. In a
		// rack that takes both it stays where it is.
		if old.Form == "refill" {
			errs = append(errs, s.store.addEmptySpools(-1)) // it went onto one of the empty spools
		}
		if old.Loc != nil && old.Loc.RackKind == "any" {
			do(`UPDATE spools SET form=?, updated_at=? WHERE id=?`, *req.Form)
		} else {
			do(`UPDATE spools SET form=?, slot_id=NULL, updated_at=? WHERE id=?`, *req.Form)
		}
		// Its old state belonged to the other kind; move it to the usual
		// open state of the new one so the right empty weight applies.
		if old.StateID != nil && len(req.StateID) == 0 {
			states, err := s.store.States()
			errs = append(errs, err)
			if st := defaultState(states, *req.Form, false); st != nil {
				do(`UPDATE spools SET state_id=?, updated_at=? WHERE id=?`, st.ID)
			} else {
				do(`UPDATE spools SET state_id=NULL, updated_at=? WHERE id=?`)
			}
		}
		if cur, err := s.store.Spool(id); err == nil && cur.Loc == nil && !old.Archived {
			_, err := s.store.AssignSlot(id, *req.Form)
			errs = append(errs, err)
		}
	}
	if len(req.StateID) > 0 {
		var sid *int64
		if err := json.Unmarshal(req.StateID, &sid); err != nil {
			fail(w, http.StatusBadRequest, "state_id must be a number or null")
			return
		}
		states, err := s.store.States()
		cur, err2 := s.store.Spool(id) // re-read: the form may just have changed above
		if err := errors.Join(err, err2); err != nil {
			failErr(w, err)
			return
		}
		var state *State
		if sid != nil {
			if state = findState(states, *sid); state == nil {
				fail(w, http.StatusBadRequest, "no such state")
				return
			}
		}
		errs = append(errs, s.store.setState(cur, state))
		if state != nil && !cur.Archived {
			if after, err := s.store.Spool(id); err == nil && after.Loc == nil {
				_, err := s.store.AssignSlot(id, after.Form)
				errs = append(errs, err)
			}
		}
	}
	if req.GrossG != nil {
		errs = append(errs, s.store.stampNet(id))
	}
	if req.Dried != nil {
		if *req.Dried {
			do(`UPDATE spools SET dried_at=?, damp_h=0, updated_at=? WHERE id=?`, now())
		} else {
			do(`UPDATE spools SET dried_at=NULL, updated_at=? WHERE id=?`)
		}
	}
	if req.InPrinter != nil {
		if *req.InPrinter {
			slot := ""
			if req.PrinterSlot != nil {
				slot = strings.TrimSpace(*req.PrinterSlot)
			}
			errs = append(errs, s.store.checkOut(id, slot))
		} else {
			errs = append(errs, s.store.checkIn(id))
			if cur, err := s.store.Spool(id); err == nil && cur.Loc == nil && !cur.Archived {
				_, err := s.store.AssignSlot(id, cur.Form)
				errs = append(errs, err)
			}
		}
	}
	if req.Archived != nil {
		if *req.Archived {
			if cur, err := s.store.Spool(id); err == nil {
				errs = append(errs, s.store.archive(cur))
			}
		} else {
			do(`UPDATE spools SET archived=0, archived_at=NULL, updated_at=? WHERE id=?`)
		}
	}
	if err := errors.Join(errs...); err != nil {
		failErr(w, err)
		return
	}
	sp, err := s.store.Spool(id)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sp)
}

func (s *Server) handleMove(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	sp, err := s.store.Spool(id)
	if err != nil {
		failErr(w, err)
		return
	}
	var req struct {
		SlotID *int64 `json:"slot_id"` // null to take it off the racks
		Auto   bool   `json:"auto"`    // first free slot of the right kind
	}
	if !readJSON(w, r, &req) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.store.checkIn(id); err != nil { // wherever it goes, it is no longer in the printer
		failErr(w, err)
		return
	}
	if req.Auto {
		if err := s.store.SetSlot(id, nil); err != nil {
			failErr(w, err)
			return
		}
		ok, err := s.store.AssignSlot(id, sp.Form)
		if err != nil {
			failErr(w, err)
			return
		}
		if !ok {
			fail(w, http.StatusConflict, "no free %s slot", sp.Form)
			return
		}
	} else if err := s.store.SetSlot(id, req.SlotID); err != nil {
		fail(w, http.StatusConflict, "that slot is taken or does not exist")
		return
	}
	sp, err = s.store.Spool(id)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sp)
}

func (s *Server) handleDeleteSpool(w http.ResponseWriter, r *http.Request) {
	// Deleting a roll that was placed but never scanned puts it back on
	// the purchases list as still waiting.
	if sp, err := s.store.Spool(pathID(r)); err == nil && sp.Unscanned {
		if err := s.store.UnlinkSpool(sp.ID); err != nil {
			failErr(w, err)
			return
		}
	}
	if err := s.store.Exec(`DELETE FROM spools WHERE id=?`, pathID(r)); err != nil {
		failErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- racks ----

func (s *Server) handleRacks(w http.ResponseWriter, r *http.Request) {
	l, err := s.store.Racks()
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (s *Server) handleAddRack(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string   `json:"name"`
		Kind  string   `json:"kind"`
		Sides []string `json:"sides"`
		Rows  int      `json:"rows"`
		Cols  int      `json:"slots_per_row"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	sides := []string{}
	for _, sd := range req.Sides {
		if sd = strings.TrimSpace(sd); sd != "" {
			sides = append(sides, sd)
		}
	}
	if len(sides) == 0 {
		sides = []string{""} // a rack with one face needs no side label
	}
	switch {
	case req.Name == "":
		fail(w, http.StatusBadRequest, "name is required")
	case req.Kind != "spool" && req.Kind != "refill" && req.Kind != "any":
		fail(w, http.StatusBadRequest, "kind must be spool, refill or any")
	case req.Rows < 1 || req.Rows > 50 || req.Cols < 1 || req.Cols > 50 || len(sides) > 8:
		fail(w, http.StatusBadRequest, "rows and slots per row must be 1-50, with at most 8 sides")
	default:
		if err := s.store.AddRack(req.Name, req.Kind, sides, req.Rows, req.Cols); err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				fail(w, http.StatusConflict, "a rack named %q already exists", req.Name)
				return
			}
			failErr(w, err)
			return
		}
		s.handleRacks(w, r)
	}
}

// handlePatchRack changes what a rack holds. Rolls already in it stay put,
// even if they are no longer the kind it takes.
func (s *Server) handlePatchRack(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind string `json:"kind"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Kind != "spool" && req.Kind != "refill" && req.Kind != "any" {
		fail(w, http.StatusBadRequest, "kind must be spool, refill or any")
		return
	}
	if err := s.store.Exec(`UPDATE racks SET kind = ? WHERE id = ?`, req.Kind, pathID(r)); err != nil {
		failErr(w, err)
		return
	}
	s.handleRacks(w, r)
}

func (s *Server) handleDeleteRack(w http.ResponseWriter, r *http.Request) {
	// Slots cascade; spools that were in them become unplaced.
	if err := s.store.Exec(`DELETE FROM racks WHERE id=?`, pathID(r)); err != nil {
		failErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- finding filament ----

type Filament struct {
	Material  string `json:"material"`
	Detail    string `json:"detail"`
	ColorHex  string `json:"color_hex"`
	ColorName string `json:"color_name"`
	Spools    int    `json:"spools"`
	Refills   int    `json:"refills"`
	TotalG    int    `json:"total_g"` // weighed stock only
}

func (s *Server) handleFilaments(w http.ResponseWriter, r *http.Request) {
	all, err := s.store.Spools(`WHERE p.archived = 0`)
	if err != nil {
		failErr(w, err)
		return
	}
	idx := map[string]*Filament{}
	out := []*Filament{}
	for _, sp := range all {
		k := strings.ToLower(sp.Detail) + "|" + sp.ColorHex
		f := idx[k]
		if f == nil {
			f = &Filament{Material: sp.Material, Detail: sp.Detail, ColorHex: sp.ColorHex, ColorName: sp.ColorName}
			idx[k] = f
			out = append(out, f)
		}
		if sp.Form == "refill" {
			f.Refills++
		} else {
			f.Spools++
		}
		if sp.RemainingG != nil {
			f.TotalG += *sp.RemainingG
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleFind answers "do I have N grams of this filament, and where".
func (s *Server) handleFind(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	grams, _ := strconv.Atoi(q.Get("grams"))
	want := &Spool{Detail: q.Get("detail"), ColorHex: q.Get("color")}
	all, err := s.store.Spools(`WHERE p.archived = 0`)
	if err != nil {
		failErr(w, err)
		return
	}
	if typ := strings.TrimSpace(q.Get("type")); typ != "" {
		writeJSON(w, http.StatusOK, findByType(all, typ, grams))
		return
	}
	enough, short, refills, unweighed := []Spool{}, []Spool{}, []Spool{}, []Spool{}
	total, refillEnough := 0, false
	for _, sp := range all {
		if !sameFilament(want, &sp) {
			continue
		}
		if sp.RemainingG == nil {
			unweighed = append(unweighed, sp)
			continue
		}
		total += *sp.RemainingG
		switch {
		case sp.Form == "refill":
			refills = append(refills, sp)
			refillEnough = refillEnough || *sp.RemainingG >= grams
		case *sp.RemainingG >= grams:
			enough = append(enough, sp)
		default:
			short = append(short, sp)
		}
	}
	// Offer the emptiest spool that still covers the job first, so part-used
	// spools get finished before a fuller one is started.
	sort.Slice(enough, func(i, j int) bool { return *enough[i].RemainingG < *enough[j].RemainingG })
	sort.Slice(short, func(i, j int) bool { return *short[i].RemainingG > *short[j].RemainingG })
	verdict := "no"
	switch {
	case len(enough) > 0:
		verdict = "yes"
	case refillEnough:
		verdict = "refill" // no loaded spool covers it, but a refill does
	case total >= grams && total > 0:
		verdict = "split" // only by changing rolls mid-print
	case len(unweighed) > 0:
		verdict = "unknown"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"grams": grams, "verdict": verdict, "total_g": total,
		"enough": enough, "short": short, "refills": refills, "unweighed": unweighed,
	})
}

// ---- settings ----

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.store.Settings()
	if err != nil {
		failErr(w, err)
		return
	}
	st.PrinterCode = "" // the page only needs to know one is set
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	// Start from what is saved, so a page that sends some of the settings
	// leaves the rest alone.
	st, err := s.store.Settings()
	if err != nil {
		failErr(w, err)
		return
	}
	code := st.PrinterCode
	st.PrinterCode = ""
	if !readJSON(w, r, &st) {
		return
	}
	if st.PrinterCode == "" {
		st.PrinterCode = code // not sent: keep the one on file
	}
	st.PrinterHost, st.PrinterSerial, st.PrinterCode = strings.TrimSpace(st.PrinterHost), strings.TrimSpace(st.PrinterSerial), strings.TrimSpace(st.PrinterCode)
	st.NotifyURL = strings.TrimSpace(st.NotifyURL)
	switch {
	case st.TareSpoolG < 0 || st.TareSpoolG > 5000 || st.TareRefillG < 0 || st.TareRefillG > 5000:
		fail(w, http.StatusBadRequest, "tare weights must be 0-5000 g")
		return
	case st.EmptyBelowG < 0 || st.EmptyBelowG > 500 || st.EmptySpools < 0 || st.EmptySpools > 10000 || st.DryDays < 0 || st.DryDays > 3650:
		fail(w, http.StatusBadRequest, "the empty limit must be 0-500 g and the drying limit 0-3650 days")
		return
	case st.AmsHumidPct < 0 || st.AmsHumidPct > 100:
		fail(w, http.StatusBadRequest, "the filament unit's humidity level must be 0-100 percent")
		return
	case st.NotifyURL != "" && !strings.HasPrefix(st.NotifyURL, "http://") && !strings.HasPrefix(st.NotifyURL, "https://"):
		fail(w, http.StatusBadRequest, "the address for notices must start with http:// or https://")
		return
	case st.RoomPct < 0 || st.RoomPct > 100:
		fail(w, http.StatusBadRequest, "the room's humidity must be 0-100 percent")
		return
	case strings.ContainsAny(st.PrinterHost+st.PrinterSerial, " /#+"):
		fail(w, http.StatusBadRequest, "the printer address and serial number must not contain spaces or / # +")
		return
	}
	if err := s.store.SaveSettings(st); err != nil {
		failErr(w, err)
		return
	}
	s.printer.restart(st)
	st.PrinterCode, st.PrinterCodeSet = "", st.PrinterCode != ""
	writeJSON(w, http.StatusOK, st)
}
