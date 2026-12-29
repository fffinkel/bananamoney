package main

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const (
	importEvery = 6 * time.Hour
	// SimpleFIN allows about 24 requests a day, so "Import now" waits this long between runs.
	minImportGap = 15 * time.Minute
	// Banks change recent transactions for a few days, so each import looks back this far.
	importOverlap = 14 * 24 * time.Hour
	firstImport   = 89 * 24 * time.Hour // SimpleFIN caps a request at 90 days, counting both ends
)

type fetcher interface {
	fetch(ctx context.Context, start time.Time) ([]transaction, []string, error)
}

type importStatus struct {
	At             time.Time
	New            int
	Error          string
	Warnings       []string
	LastSuccessful time.Time
}

// importer runs one import at a time, on a timer and when asked.
type importer struct {
	db     *store
	source fetcher
	now    func() time.Time

	mu      sync.Mutex
	running bool
	status  importStatus
}

// Import times are saved, so restarting the app does not use up SimpleFIN's daily limit.
const (
	lastAttemptKey = "simplefin_last_attempt"
	lastSuccessKey = "simplefin_last_success"
)

func newImporter(db *store, source fetcher) (*importer, error) {
	im := &importer{db: db, source: source, now: time.Now}
	var err error
	if im.status.At, err = db.timeSetting(lastAttemptKey); err != nil {
		return nil, err
	}
	if im.status.LastSuccessful, err = db.timeSetting(lastSuccessKey); err != nil {
		return nil, err
	}
	return im, nil
}

func (im *importer) loop(ctx context.Context) {
	im.mu.Lock()
	wait := importEvery - im.now().Sub(im.status.At)
	im.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(max(wait, 0)):
		}
		im.run(ctx)
		wait = importEvery
	}
}

// tryRun starts an import now, unless one ran very recently. It reports whether it started one.
func (im *importer) tryRun(ctx context.Context) bool {
	im.mu.Lock()
	recent := im.now().Sub(im.status.At) < minImportGap
	im.mu.Unlock()
	if recent {
		return false
	}
	go im.run(ctx)
	return true
}

func (im *importer) run(ctx context.Context) {
	im.mu.Lock()
	if im.running {
		im.mu.Unlock()
		return
	}
	im.running = true
	last := im.status.LastSuccessful
	im.mu.Unlock()

	status := importStatus{At: im.now(), LastSuccessful: last}
	if err := im.db.setTime(lastAttemptKey, status.At); err != nil {
		slog.Error("save import time", "err", err)
	}
	defer func() {
		im.mu.Lock()
		im.running = false
		im.status = status
		im.mu.Unlock()
	}()

	start := im.now().Add(-firstImport)
	if !last.IsZero() {
		start = last.Add(-importOverlap)
	}
	txns, warnings, err := im.source.fetch(ctx, start)
	status.Warnings = warnings
	for _, w := range warnings {
		slog.Warn("bank warning", "source", "simplefin", "warning", w)
	}
	if err != nil {
		status.Error = err.Error()
		slog.Error("import failed", "source", "simplefin", "err", err)
		return
	}
	for _, t := range txns {
		isNew, err := im.db.addTransaction(t)
		if err != nil {
			status.Error = err.Error()
			slog.Error("save transaction", "err", err)
			return
		}
		if isNew {
			status.New++
		}
	}
	status.LastSuccessful = status.At
	if err := im.db.setTime(lastSuccessKey, status.At); err != nil {
		slog.Error("save import time", "err", err)
	}
	slog.Info("import done", "source", "simplefin", "fetched", len(txns), "new", status.New,
		"since", start.Format(time.DateOnly), "warnings", strings.Join(warnings, "; "))
}

func (im *importer) currentStatus() (importStatus, bool) {
	im.mu.Lock()
	defer im.mu.Unlock()
	return im.status, im.running
}
