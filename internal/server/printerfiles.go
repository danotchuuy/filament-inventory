package server

import (
	"archive/zip"
	"crypto/tls"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jlaffaye/ftp"
)

// A Bambu Lab printer serves its stored files over FTP inside TLS on port
// 990, with the same user and access code as its status feed. The sliced
// project a print runs from (a .3mf) says how many grams of each filament
// the slicer planned, which the status feed never does.

const maxPrintFile = 512 << 20

func (s *Server) printerFTP() (*ftp.ServerConn, error) {
	st, err := s.store.Settings()
	if err != nil {
		return nil, err
	}
	if st.PrinterHost == "" || st.PrinterCode == "" {
		return nil, badRequest{errors.New("the printer link is not set up")}
	}
	host, _, _ := strings.Cut(st.PrinterHost, ":")
	// The printer signs its own certificate. One session cache for the
	// control and data connections: the printer refuses a data connection
	// that does not resume the control connection's session.
	cfg := &tls.Config{InsecureSkipVerify: true, ServerName: host, ClientSessionCache: tls.NewLRUClientSessionCache(4)}
	c, err := ftp.Dial(host+":990", ftp.DialWithTLS(cfg), ftp.DialWithTimeout(10*time.Second), ftp.DialWithDisabledEPSV(true))
	if err != nil {
		return nil, fmt.Errorf("printer file service: %w", err)
	}
	if err := c.Login("bblp", st.PrinterCode); err != nil {
		c.Quit()
		return nil, fmt.Errorf("printer file service: %w", err)
	}
	return c, nil
}

// printerFiles stands in for the printer's file service in tests.
type printerFiles interface {
	list(path string) ([]PrinterFile, error)
	fetch(path string, read func(f *os.File, n int64) error) error
}

// PrinterFile is one entry of a folder on the printer.
type PrinterFile struct {
	Name string `json:"name"`
	Dir  bool   `json:"dir"`
	Size uint64 `json:"size"`
	At   string `json:"at,omitempty"`
}

func (s *Server) printerList(path string) ([]PrinterFile, error) {
	if s.fakeFiles != nil {
		return s.fakeFiles.list(path)
	}
	c, err := s.printerFTP()
	if err != nil {
		return nil, err
	}
	defer c.Quit()
	entries, err := c.List(path)
	if err != nil {
		return nil, fmt.Errorf("printer file service: %w", err)
	}
	out := []PrinterFile{}
	for _, e := range entries {
		f := PrinterFile{Name: e.Name, Dir: e.Type == ftp.EntryTypeFolder, Size: e.Size}
		if !e.Time.IsZero() {
			f.At = e.Time.UTC().Format(time.RFC3339)
		}
		out = append(out, f)
	}
	return out, nil
}

// SliceFilament is one filament of a sliced plate. Slot is its number in
// the project, counted from 1, as in a job's slot mapping.
type SliceFilament struct {
	Slot     int     `json:"slot"`
	Type     string  `json:"type"`
	ColorHex string  `json:"color_hex"`
	UsedG    float64 `json:"used_g"`
	UsedM    float64 `json:"used_m"`
	// The slicer's code for the filament line, like GFA00 for PLA Basic.
	InfoIdx string `json:"info_idx,omitempty"`
	// The roll in the printer this most likely came from, when listing
	// uploaded files.
	SuggestSpoolID *int64 `json:"suggest_spool_id,omitempty"`
}

type SlicePlate struct {
	Index     int             `json:"index"`
	WeightG   float64         `json:"weight_g"`
	Seconds   int             `json:"seconds,omitempty"` // the slicer's estimate of the print time
	Filaments []SliceFilament `json:"filaments"`
}

// readSliceInfo reads the plates out of a sliced project's
// Metadata/slice_info.config.
func readSliceInfo(r io.Reader) ([]SlicePlate, error) {
	var doc struct {
		Plates []struct {
			Meta []struct {
				Key   string `xml:"key,attr"`
				Value string `xml:"value,attr"`
			} `xml:"metadata"`
			Filaments []struct {
				ID    string `xml:"id,attr"`
				Idx   string `xml:"tray_info_idx,attr"`
				Type  string `xml:"type,attr"`
				Color string `xml:"color,attr"`
				UsedG string `xml:"used_g,attr"`
				UsedM string `xml:"used_m,attr"`
			} `xml:"filament"`
		} `xml:"plate"`
	}
	if err := xml.NewDecoder(io.LimitReader(r, 4<<20)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("slice info: %w", err)
	}
	f := func(s string) float64 { v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64); return v }
	out := []SlicePlate{}
	for _, p := range doc.Plates {
		plate := SlicePlate{Filaments: []SliceFilament{}}
		for _, m := range p.Meta {
			switch m.Key {
			case "index":
				plate.Index, _ = strconv.Atoi(m.Value)
			case "weight":
				plate.WeightG = f(m.Value)
			case "prediction":
				plate.Seconds, _ = strconv.Atoi(m.Value)
			}
		}
		for _, fl := range p.Filaments {
			slot, _ := strconv.Atoi(fl.ID)
			col := strings.ToLower(strings.TrimPrefix(fl.Color, "#"))
			if len(col) > 6 {
				col = col[:6]
			}
			plate.Filaments = append(plate.Filaments, SliceFilament{Slot: slot, Type: fl.Type, ColorHex: col, UsedG: f(fl.UsedG), UsedM: f(fl.UsedM), InfoIdx: fl.Idx})
		}
		out = append(out, plate)
	}
	return out, nil
}

// printerSlice fetches a sliced project from the printer and reads what
// each plate uses.
func (s *Server) printerSlice(path string) ([]SlicePlate, error) {
	var plates []SlicePlate
	err := s.printerFetch(path, func(f *os.File, n int64) (err error) {
		plates, err = sliceFromZip(f, n)
		return err
	})
	return plates, err
}

// printerFetch copies a file from the printer to a temporary file and
// hands it to read; the copy is gone when it returns.
func (s *Server) printerFetch(path string, read func(f *os.File, n int64) error) error {
	if s.fakeFiles != nil {
		return s.fakeFiles.fetch(path, read)
	}
	c, err := s.printerFTP()
	if err != nil {
		return err
	}
	defer c.Quit()
	resp, err := c.Retr(path)
	if err != nil {
		return fmt.Errorf("printer file service: %w", err)
	}
	tmp, err := os.CreateTemp("", "print-*.3mf")
	if err != nil {
		resp.Close()
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	n, err := io.Copy(tmp, io.LimitReader(resp, maxPrintFile+1))
	resp.Close()
	if err != nil {
		return fmt.Errorf("printer file service: %w", err)
	}
	if n > maxPrintFile {
		return errors.New("the print file is too large to read")
	}
	return read(tmp, n)
}

// sliceFromZip reads the plates of a sliced project held in a file.
func sliceFromZip(f io.ReaderAt, n int64) ([]SlicePlate, error) {
	zr, err := zip.NewReader(f, n)
	if err != nil {
		return nil, badRequest{errors.New("that is not a sliced project (.3mf) file")}
	}
	for _, zf := range zr.File {
		if strings.EqualFold(zf.Name, "Metadata/slice_info.config") {
			rc, err := zf.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return readSliceInfo(rc)
		}
	}
	return nil, badRequest{errors.New("the file has no slice information: export it from the slicer as a sliced file (.gcode.3mf)")}
}

func writeResult(w http.ResponseWriter, v any, err error) {
	var br badRequest
	switch {
	case errors.As(err, &br):
		fail(w, http.StatusUnprocessableEntity, "%v", br.error)
	case err != nil:
		fail(w, http.StatusBadGateway, "%v", err)
	default:
		writeJSON(w, http.StatusOK, v)
	}
}

// handlePrinterFiles lists a folder on the printer, for working out where
// a model keeps its print files.
func (s *Server) handlePrinterFiles(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		path = "/"
	}
	l, err := s.printerList(path)
	writeResult(w, l, err)
}

// handlePrinterSlice reads the filament figures of one sliced project on
// the printer. It hands out nothing else from the file.
func (s *Server) handlePrinterSlice(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if !strings.HasSuffix(strings.ToLower(path), ".3mf") {
		fail(w, http.StatusUnprocessableEntity, "give the path of a .3mf file")
		return
	}
	l, err := s.printerSlice(path)
	writeResult(w, l, err)
}
