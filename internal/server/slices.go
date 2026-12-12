package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// A sliced file (.gcode.3mf, from the slicer's "Export plate sliced file")
// says how many grams of each filament each plate takes. Uploaded here it
// is kept by name: a print the printer reports under that name is charged
// from it, now and every time it is printed again, and it can be recorded
// by hand for a print the server never saw.

// Slice is the filament figures of one uploaded sliced file.
type Slice struct {
	ID     int64        `json:"id"`
	Name   string       `json:"name"`
	At     string       `json:"at"`
	Plates []SlicePlate `json:"plates"`
}

var plateSuffix = regexp.MustCompile(`[ _.-]*plate[ _.-]*\d+$`)

// sliceKey reduces a file or job name to what the two have in common: no
// folder, extension, plate suffix, case or punctuation.
func sliceKey(name string) string {
	n := strings.ToLower(filepath.Base(strings.ReplaceAll(name, "\\", "/")))
	for _, ext := range []string{".3mf", ".gcode"} {
		n = strings.TrimSuffix(n, ext)
	}
	n = plateSuffix.ReplaceAllString(n, "")
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127 {
			return r
		}
		return -1
	}, n)
}

func scanSlice(row interface{ Scan(...any) error }) (*Slice, error) {
	var sl Slice
	var plates string
	if err := row.Scan(&sl.ID, &sl.Name, &sl.At, &plates); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(plates), &sl.Plates); err != nil {
		return nil, err
	}
	return &sl, nil
}

// SliceNamed finds the uploaded file for a job's name, or nil.
func (s *Store) SliceNamed(name string) (*Slice, error) {
	key := sliceKey(name)
	if key == "" {
		return nil, nil
	}
	sl, err := scanSlice(s.db.QueryRow(`SELECT id, name, at, plates FROM slices WHERE key = ? ORDER BY id DESC LIMIT 1`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return sl, err
}

func (s *Store) Slice(id int64) (*Slice, error) {
	sl, err := scanSlice(s.db.QueryRow(`SELECT id, name, at, plates FROM slices WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, badRequest{errors.New("no such sliced file")}
	}
	return sl, err
}

func (s *Store) Slices() ([]Slice, error) {
	rows, err := s.db.Query(`SELECT id, name, at, plates FROM slices ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Slice{}
	for rows.Next() {
		sl, err := scanSlice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sl)
	}
	return out, rows.Err()
}

// SaveSlice keeps a sliced file's figures, in place of any of the same
// name.
func (s *Store) SaveSlice(name string, plates []SlicePlate) (*Slice, error) {
	data, err := json.Marshal(plates)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	key := sliceKey(name)
	if _, err := tx.Exec(`DELETE FROM slices WHERE key = ?`, key); err != nil {
		return nil, err
	}
	sl := &Slice{Name: name, At: now(), Plates: plates}
	res, err := tx.Exec(`INSERT INTO slices(name, key, at, plates) VALUES(?,?,?,?)`, name, key, sl.At, string(data))
	if err != nil {
		return nil, err
	}
	sl.ID, _ = res.LastInsertId()
	return sl, tx.Commit()
}

// suggestRolls marks, for each filament of each plate, the roll in the
// printer it most likely came from: same material, nearest colour.
func suggestRolls(slices []Slice, inPrinter []Spool) {
	for i := range slices {
		for j := range slices[i].Plates {
			fils := slices[i].Plates[j].Filaments
			for k := range fils {
				best := 30.0 // further than this is a different colour
				for n := range inPrinter {
					sp := &inPrinter[n]
					if !strings.EqualFold(sp.Material, fils[k].Type) {
						continue
					}
					if d, ok := colorDelta(sp.ColorHex, fils[k].ColorHex); ok && d < best {
						best, fils[k].SuggestSpoolID = d, &sp.ID
					}
				}
			}
		}
	}
}

func (s *Server) handleSlices(w http.ResponseWriter, r *http.Request) {
	l, err := s.store.Slices()
	if err != nil {
		failErr(w, err)
		return
	}
	rolls, err := s.store.Spools(`WHERE p.archived = 0 AND p.in_printer = 1`)
	if err != nil {
		failErr(w, err)
		return
	}
	suggestRolls(l, rolls)
	writeJSON(w, http.StatusOK, l)
}

// handleUploadSlice takes a sliced file as the request body, keeps its
// filament figures and counts any recorded print that was waiting for
// them: the one named by ?print=, else every one of the same name.
func (s *Server) handleUploadSlice(w http.ResponseWriter, r *http.Request) {
	tmp, err := os.CreateTemp("", "slice-*.3mf")
	if err != nil {
		failErr(w, err)
		return
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	n, err := io.Copy(tmp, http.MaxBytesReader(w, r.Body, maxPrintFile))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "the file is larger than %d MB", maxPrintFile>>20)
		return
	}
	plates, err := sliceFromZip(tmp, n)
	if err == nil {
		total := 0.0
		for _, p := range plates {
			for _, f := range p.Filaments {
				total += f.UsedG
			}
		}
		if total <= 0 {
			err = badRequest{errors.New("the file has not been sliced: export it from the slicer as a sliced file (.gcode.3mf)")}
		}
	}
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	name := filepath.Base(strings.ReplaceAll(r.URL.Query().Get("name"), "\\", "/"))
	if name == "." || name == "/" || len(name) > 200 {
		name = "print.gcode.3mf"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sl, err := s.store.SaveSlice(name, plates)
	if err != nil {
		failErr(w, err)
		return
	}
	applied := 0
	if q := r.URL.Query().Get("print"); q != "" {
		var id int64
		fmt.Sscan(q, &id)
		if err := s.store.applySlice(id, sl); err != nil {
			writeResult(w, nil, err)
			return
		}
		applied = 1
	} else {
		prints, err := s.store.Prints()
		if err != nil {
			failErr(w, err)
			return
		}
		for _, p := range prints {
			if p.Pending && sliceKey(p.Name) == sliceKey(name) && s.store.applySlice(p.ID, sl) == nil {
				applied++
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"slice": sl, "applied": applied})
}

// handleRecordSlice records a print of an uploaded file by hand, for one
// the printer link did not see, with the roll each filament came from.
func (s *Server) handleRecordSlice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Plate   int              `json:"plate"`
		Percent *int             `json:"percent"`
		Rolls   map[string]int64 `json:"rolls"` // filament number -> roll
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "bad request: %v", err)
		return
	}
	percent := 100
	if req.Percent != nil {
		percent = min(max(*req.Percent, 1), 100)
	}
	sl, err := s.store.Slice(pathID(r))
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	pl := slicePlate(sl.Plates, req.Plate)
	if pl == nil {
		fail(w, http.StatusUnprocessableEntity, "the sliced file has no plate %d", req.Plate)
		return
	}
	var uses []pendingUse
	for _, f := range pl.Filaments {
		uses = append(uses, pendingUse{
			PrintUse: PrintUse{Filament: f.Type, ColorHex: f.ColorHex, Grams: int(math.Round(f.UsedG * float64(percent) / 100))},
			spoolID:  req.Rolls[fmt.Sprint(f.Slot)],
		})
	}
	note := "Recorded by hand."
	if percent < 100 {
		note = fmt.Sprintf("Recorded by hand as stopped at %d%%; filament counted in proportion.", percent)
	}
	job := &printJob{JobID: fmt.Sprintf("manual-%d", time.Now().UnixNano()), Name: strings.TrimSuffix(strings.TrimSuffix(sl.Name, ".3mf"), ".gcode"), Plate: pl.Index}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.store.savePrint(job, percent, "slice", note, uses); err != nil {
		failErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteSlice(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Exec(`DELETE FROM slices WHERE id = ?`, pathID(r)); err != nil {
		failErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
