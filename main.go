// BananaMoney imports bank transactions and shows them in a web page.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"time"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)

	password := os.Getenv("BANANAMONEY_PASSWORD")
	if password == "" {
		log.Error("BANANAMONEY_PASSWORD is not set")
		os.Exit(1)
	}

	db, err := openStore(env("BANANAMONEY_DB", "bananamoney.db"))
	if err != nil {
		log.Error("open database", "err", err)
		os.Exit(1)
	}
	defer db.Close()

	key, err := db.sessionKey()
	if err != nil {
		log.Error("load session key", "err", err)
		os.Exit(1)
	}

	app := &app{db: db, auth: newAuth(password, key)}
	if u := os.Getenv("BANANAMONEY_SIMPLEFIN_URL"); u != "" {
		sf, err := newSimplefin(u)
		if err != nil {
			log.Error("SimpleFIN", "err", err)
			os.Exit(1)
		}
		if app.importer, err = newImporter(db, sf); err != nil {
			log.Error("load import times", "err", err)
			os.Exit(1)
		}
		go app.importer.loop(context.Background())
	} else {
		log.Warn("BANANAMONEY_SIMPLEFIN_URL is not set, so nothing is imported")
	}

	addr := env("BANANAMONEY_ADDR", ":8080")
	srv := &http.Server{
		Addr:              addr,
		Handler:           app.routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Info("listening", "addr", addr)
	if err := srv.ListenAndServe(); err != nil {
		log.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
