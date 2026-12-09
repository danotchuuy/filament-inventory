package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const maxInvoiceBytes = 15 << 20

// pdfText extracts a PDF's text with poppler's pdftotext, keeping the
// column layout so a table row stays on one line. The file is passed on
// stdin; nothing from the upload reaches the command line.
func pdfText(ctx context.Context, data []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pdftotext", "-layout", "-enc", "UTF-8", "-", "-")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return "", errors.New("pdftotext is not installed on the server (package poppler-utils)")
	}
	if err != nil {
		return "", fmt.Errorf("could not read the PDF: %w", err)
	}
	return string(out), nil
}

func (s *Store) invoicePath(sha string) string {
	return filepath.Join(s.dir, "invoices", sha+".pdf")
}

// SaveInvoice keeps an uploaded invoice next to the database. Uploading
// the same file twice gives the same id.
func (s *Store) SaveInvoice(name string, data []byte) (int64, error) {
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	var id int64
	err := s.db.QueryRow(`SELECT id FROM invoices WHERE sha256 = ?`, sha).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	path := s.invoicePath(sha)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return 0, err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`INSERT INTO invoices(filename, sha256, size, uploaded_at) VALUES(?,?,?,?)`, name, sha, len(data), now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) Invoice(id int64) (name string, data []byte, err error) {
	var sha string
	err = s.db.QueryRow(`SELECT filename, sha256 FROM invoices WHERE id = ?`, id).Scan(&name, &sha)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	if err != nil {
		return "", nil, err
	}
	data, err = os.ReadFile(s.invoicePath(sha))
	return name, data, err
}

// handleUploadInvoice takes a PDF as the request body, stores it, and
// returns the order read from it for the user to check before saving.
func (s *Server) handleUploadInvoice(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxInvoiceBytes))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "the file is larger than %d MB", maxInvoiceBytes>>20)
		return
	}
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		fail(w, http.StatusUnsupportedMediaType, "that is not a PDF file")
		return
	}
	text, err := pdfText(r.Context(), data)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "%v", err)
		return
	}
	name := filepath.Base(strings.ReplaceAll(r.URL.Query().Get("name"), "\\", "/"))
	if name == "." || name == "/" || len(name) > 200 {
		name = "invoice.pdf"
	}
	id, err := s.store.SaveInvoice(name, data)
	if err != nil {
		failErr(w, err)
		return
	}
	o := ParseInvoice(text)
	o.InvoiceID = &id
	writeJSON(w, http.StatusOK, map[string]any{"invoice_id": id, "text": text, "order": o})
}

func (s *Server) handleInvoice(w http.ResponseWriter, r *http.Request) {
	name, data, err := s.store.Invoice(pathID(r))
	if err != nil {
		failErr(w, err)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if strings.HasSuffix(r.URL.Path, "/text") {
		// The text the reader works from; useful when it misreads a layout.
		text, err := pdfText(r.Context(), data)
		if err != nil {
			fail(w, http.StatusUnprocessableEntity, "%v", err)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, text)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", name))
	w.Write(data)
}
