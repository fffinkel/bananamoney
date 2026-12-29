// BananaMoney imports bank transactions and shows them in a web page.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)

	// "bananamoney snapshot FILE" copies the database to FILE for a backup, and exits.
	if len(os.Args) == 3 && os.Args[1] == "snapshot" {
		if err := snapshot(env("BANANAMONEY_DB", "bananamoney.db"), os.Args[2]); err != nil {
			log.Error("snapshot", "err", err)
			os.Exit(1)
		}
		log.Info("snapshot written", "file", os.Args[2])
		return
	}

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
	baseURL := strings.TrimSuffix(env("BANANAMONEY_URL", "http://localhost:8080"), "/")

	var notifier *ntfy
	if topic := os.Getenv("BANANAMONEY_NTFY_TOPIC"); topic != "" {
		notifier = newNtfy(env("BANANAMONEY_NTFY_SERVER", "https://ntfy.sh"), topic, baseURL+"/categorize")
	} else {
		log.Warn("BANANAMONEY_NTFY_TOPIC is not set, so new transactions send no notification")
	}

	addSource := func(label, name string, every, minGap time.Duration, f fetcher, eb *enableBanking) {
		im, err := newImporter(db, name, every, minGap, f)
		if err != nil {
			log.Error("load import times", "source", name, "err", err)
			os.Exit(1)
		}
		if notifier != nil {
			im.onNew = func(added int) {
				left, err := db.countUncategorized()
				if err != nil {
					log.Error("count uncategorized", "err", err)
				}
				title, msg := newTransactionsMessage(label, added, left)
				if err := notifier.send(context.Background(), title, msg); err != nil {
					log.Error("notify", "source", name, "err", err)
				}
			}
		}
		app.sources = append(app.sources, &source{Label: label, importer: im, eb: eb})
		go im.loop(context.Background())
	}

	if u := os.Getenv("BANANAMONEY_SIMPLEFIN_URL"); u != "" {
		sf, err := newSimplefin(u)
		if err != nil {
			log.Error("SimpleFIN", "err", err)
			os.Exit(1)
		}
		// SimpleFIN allows about 24 requests a day.
		addSource("Capital One", "simplefin", 6*time.Hour, 15*time.Minute, sf, nil)
	} else {
		log.Warn("BANANAMONEY_SIMPLEFIN_URL is not set, so Capital One is not imported")
	}

	if id := os.Getenv("BANANAMONEY_ENABLEBANKING_APP_ID"); id != "" {
		redirect := baseURL + "/enablebanking/callback"
		eb, err := newEnableBanking(id, os.Getenv("BANANAMONEY_ENABLEBANKING_KEY"), redirect, db)
		if err != nil {
			log.Error("Enable Banking", "err", err)
			os.Exit(1)
		}
		// Banks may refuse more than 4 requests a day made without you present.
		addSource("Santander", ebSource, 8*time.Hour, time.Hour, eb, eb)
	} else {
		log.Warn("BANANAMONEY_ENABLEBANKING_APP_ID is not set, so Santander is not imported")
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
