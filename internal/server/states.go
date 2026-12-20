package server

import (
	"errors"
	"net/http"
	"strings"
)

// A State is a condition a roll can be in when it goes on the scale: new
// in its wrapping, part-used in a bag, bare, and so on. Each has its own
// empty weight, because the scale cannot tell them apart. The station
// offers them on its knob; they are edited on the Settings page.
type State struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Form   string `json:"form"`   // spool | refill
	TareG  int    `json:"tare_g"` // everything on the scale that is not filament
	Sealed bool   `json:"sealed"` // unopened: holds its full nominal weight whatever the scale says
	Used   bool   `json:"used"`   // part-used: what a roll coming back from the printer is in
	Dry    bool   `json:"dry"`    // keeps moisture out, as a vacuum bag with desiccant does: time in it does not count towards drying
	Sort   int    `json:"sort"`
}

func (s *Store) States() ([]State, error) {
	rows, err := s.db.Query(`SELECT id, name, form, tare_g, sealed, used, dry, sort FROM states ORDER BY sort, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []State{}
	for rows.Next() {
		var st State
		if err := rows.Scan(&st.ID, &st.Name, &st.Form, &st.TareG, &st.Sealed, &st.Used, &st.Dry, &st.Sort); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// seedStates gives a database its first set of states, once. The empty
// weights start from the two values the Settings page already held.
func (s *Store) seedStates() error {
	var seeded int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'states_seeded'`).Scan(&seeded); err != nil || seeded > 0 {
		return err
	}
	st, err := s.Settings()
	if err != nil {
		return err
	}
	defaults := []State{
		{Name: "New spool, wrapped", Form: "spool", TareG: st.TareSpoolG, Sealed: true},
		{Name: "New refill, wrapped", Form: "refill", TareG: st.TareRefillG, Sealed: true},
		{Name: "New spool, unwrapped", Form: "spool", TareG: st.TareSpoolG},
		{Name: "New refill, unwrapped", Form: "refill", TareG: st.TareRefillG},
		{Name: "Partial spool, no cover", Form: "spool", TareG: st.TareSpoolG, Used: true},
		{Name: "Partial spool, aftermarket bag", Form: "spool", TareG: st.TareSpoolG, Used: true, Dry: true},
	}
	for i, d := range defaults {
		if _, err := s.db.Exec(`INSERT INTO states(name, form, tare_g, sealed, used, dry, sort) VALUES(?,?,?,?,?,?,?)`,
			d.Name, d.Form, d.TareG, d.Sealed, d.Used, d.Dry, (i+1)*10); err != nil {
			return err
		}
	}
	return s.Exec(`INSERT INTO settings(key, value) VALUES('states_seeded', '1')`)
}

// defaultState picks the state a roll is most likely in when nobody has
// said: a roll fresh from a purchase is probably still wrapped, anything
// else is taken to be open.
func defaultState(states []State, form string, fromOrder bool) *State {
	var open, sealed *State
	for i := range states {
		st := &states[i]
		if st.Form != form {
			continue
		}
		if st.Sealed && sealed == nil {
			sealed = st
		}
		if !st.Sealed && open == nil {
			open = st
		}
	}
	switch {
	case fromOrder && sealed != nil:
		return sealed
	case open != nil:
		return open
	}
	return sealed
}

// usedState is the state a roll is put in when it comes back from the
// printer: the first part-used one. A printed roll is on a spool, so spool
// states are preferred.
func usedState(states []State) *State {
	var any *State
	for i := range states {
		st := &states[i]
		if !st.Used {
			continue
		}
		if st.Form == "spool" {
			return st
		}
		if any == nil {
			any = st
		}
	}
	return any
}

// setState puts a spool in a state. The state decides whether it is a
// spool or a refill; if that changes, the roll gives up a slot in a rack
// that only takes the other kind.
func (s *Store) setState(sp *Spool, st *State) error {
	if st == nil {
		return s.Exec(`UPDATE spools SET state_id = NULL, updated_at = ? WHERE id = ?`, now(), sp.ID)
	}
	if !st.Sealed && sp.OpenedAt == nil {
		if err := s.Exec(`UPDATE spools SET opened_at = ? WHERE id = ?`, now(), sp.ID); err != nil {
			return err
		}
	}
	if sp.Form == "refill" && st.Form == "spool" {
		// Loading a refill uses up one of the empty spools on hand.
		if err := s.addEmptySpools(-1); err != nil {
			return err
		}
	}
	if st.Form != sp.Form && sp.Loc != nil && sp.Loc.RackKind != "any" {
		return s.Exec(`UPDATE spools SET state_id = ?, form = ?, slot_id = NULL, updated_at = ? WHERE id = ?`, st.ID, st.Form, now(), sp.ID)
	}
	return s.Exec(`UPDATE spools SET state_id = ?, form = ?, updated_at = ? WHERE id = ?`, st.ID, st.Form, now(), sp.ID)
}

func findState(states []State, id int64) *State {
	for i := range states {
		if states[i].ID == id {
			return &states[i]
		}
	}
	return nil
}

// ---- handlers ----

func (s *Server) handleStates(w http.ResponseWriter, r *http.Request) {
	l, err := s.store.States()
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func validState(w http.ResponseWriter, st *State) bool {
	st.Name = strings.TrimSpace(st.Name)
	switch {
	case st.Name == "" || len(st.Name) > 40:
		fail(w, http.StatusBadRequest, "a state needs a name of at most 40 characters")
	case st.Form != "spool" && st.Form != "refill":
		fail(w, http.StatusBadRequest, "form must be spool or refill")
	case st.Sealed && st.Used:
		fail(w, http.StatusBadRequest, "a state cannot be both unopened and part-used")
	case st.TareG < 0 || st.TareG > 5000:
		fail(w, http.StatusBadRequest, "empty weight must be 0-5000 g")
	default:
		return true
	}
	return false
}

func (s *Server) handleAddState(w http.ResponseWriter, r *http.Request) {
	var st State
	if !readJSON(w, r, &st) || !validState(w, &st) {
		return
	}
	if err := s.store.Exec(`INSERT INTO states(name, form, tare_g, sealed, used, dry, sort)
		VALUES(?,?,?,?,?,?, (SELECT COALESCE(MAX(sort), 0) + 10 FROM states))`, st.Name, st.Form, st.TareG, st.Sealed, st.Used, st.Dry); err != nil {
		failErr(w, err)
		return
	}
	s.handleStates(w, r)
}

func (s *Server) handlePutState(w http.ResponseWriter, r *http.Request) {
	var st State
	if !readJSON(w, r, &st) || !validState(w, &st) {
		return
	}
	// Rolls in this state follow it if it changes between spool and refill.
	err := errors.Join(
		s.store.Exec(`UPDATE states SET name = ?, form = ?, tare_g = ?, sealed = ?, used = ?, dry = ? WHERE id = ?`, st.Name, st.Form, st.TareG, st.Sealed, st.Used, st.Dry, pathID(r)),
		s.store.Exec(`UPDATE spools SET form = ? WHERE state_id = ?`, st.Form, pathID(r)))
	if err != nil {
		failErr(w, err)
		return
	}
	s.handleStates(w, r)
}

func (s *Server) handleDeleteState(w http.ResponseWriter, r *http.Request) {
	// Rolls in it fall back to the general empty weight for their kind.
	if err := s.store.Exec(`DELETE FROM states WHERE id = ?`, pathID(r)); err != nil {
		failErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
