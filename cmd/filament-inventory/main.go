package main

import (
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/danotchuuy/filament-inventory/internal/server"
)

// version is set at build time by scripts/release-image.sh.
var version = "dev"

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	addr := env("ADDR", ":8080")
	dbPath := env("DB_PATH", "data/filament.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		log.Fatal(err)
	}
	store, err := server.Open(dbPath)
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer store.Close()

	app := server.New(store, os.Getenv("STATION_TOKEN"), version)
	app.Background() // daily backup, printer link
	srv := &http.Server{
		Addr:              addr,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("filament-inventory %s listening on %s, database %s", version, addr, dbPath)
	log.Fatal(srv.ListenAndServe())
}
