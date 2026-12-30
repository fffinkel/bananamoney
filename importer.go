package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const (
	// Banks change recent transactions for a few days, so each import looks back this far.
	importOverlap = 14 * 24 * time.Hour
	// Both SimpleFIN and Enable Banking cap a request at 90 days, counting both ends.
	firstImport = 89 * 24 * time.Hour
)

// errNotConnected means the bank has not been connected yet, so there is nothing to import.
var errNotConnected = errors.New("not connected")

type fetcher interface {
	fetch(ctx context.Context, start time.Time) ([]transaction, []string, error)
}

type importStatus struct {
	At             time.Time
	New            int
	Removed        int // saved transactions newly found the bank no longer lists, such as duplicates
	Error          string
	Warnings       []string
	LastSuccessful time.Time
}

// importer imports from one source, one run at a time, on a timer and when asked.
type importer struct {
	name   string        // used in logs and saved settings, e.g. "simplefin"
	every  time.Duration // how often it runs by itself
	minGap time.Duration // how soon "Import now" may run again
	db     *store
	source fetcher
	now    func() time.Time
	// onNew is called after an import that added transactions. It may be nil.
	onNew func(added int)

	mu      sync.Mutex
	running bool
	status  importStatus
}

// Import times are saved, so restarting the app does not use up a bank's daily limit.
func (im *importer) lastAttemptKey() string { return im.name + "_last_attempt" }
func (im *importer) lastSuccessKey() string { return im.name + "_last_success" }

func newImporter(db *store, name string, every, minGap time.Duration, source fetcher) (*importer, error) {
	im := &importer{name: name, every: every, minGap: minGap, db: db, source: source, now: time.Now}
	var err error
	if im.status.At, err = db.timeSetting(im.lastAttemptKey()); err != nil {
		return nil, err
	}
	if im.status.LastSuccessful, err = db.timeSetting(im.lastSuccessKey()); err != nil {
		return nil, err
	}
	return im, nil
}

func (im *importer) loop(ctx context.Context) {
	im.mu.Lock()
	wait := im.every - im.now().Sub(im.status.At)
	im.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(max(wait, 0)):
		}
		im.run(ctx)
		wait = im.every
	}
}

// tryRun starts an import now, unless one ran very recently. It reports whether it started one.
func (im *importer) tryRun(ctx context.Context) bool {
	im.mu.Lock()
	recent := im.now().Sub(im.status.At) < im.minGap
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
	status := importStatus{At: im.now(), LastSuccessful: im.status.LastSuccessful}
	im.mu.Unlock()

	start := status.At.Add(-firstImport)
	if !status.LastSuccessful.IsZero() {
		if since := status.LastSuccessful.Add(-importOverlap); since.After(start) {
			start = since
		}
	}
	txns, warnings, err := im.source.fetch(ctx, start)
	if errors.Is(err, errNotConnected) {
		// Not an attempt: nothing was asked of the bank.
		im.mu.Lock()
		im.running = false
		im.mu.Unlock()
		return
	}

	if err := im.db.setTime(im.lastAttemptKey(), status.At); err != nil {
		slog.Error("save import time", "source", im.name, "err", err)
	}
	defer func() {
		im.mu.Lock()
		im.running = false
		im.status = status
		im.mu.Unlock()
	}()

	status.Warnings = warnings
	for _, w := range warnings {
		slog.Warn("bank warning", "source", im.name, "warning", w)
	}
	if err != nil {
		status.Error = err.Error()
		slog.Error("import failed", "source", im.name, "err", err)
		return
	}
	for _, t := range txns {
		isNew, err := im.db.addTransaction(t)
		if err != nil {
			status.Error = err.Error()
			slog.Error("save transaction", "source", im.name, "err", err)
			return
		}
		if isNew {
			status.New++
		}
	}
	// Mark what the bank no longer lists, such as a transaction it renumbered. Only
	// accounts the bank sent transactions for: an empty list proves nothing.
	listed := map[string]map[string]bool{}
	for _, t := range txns {
		if listed[t.AccountKey] == nil {
			listed[t.AccountKey] = map[string]bool{}
		}
		listed[t.AccountKey][t.SourceID] = true
	}
	for account, ids := range listed {
		n, err := im.db.reconcile(account, start.Add(reconcileMargin), ids, status.At)
		if err != nil {
			status.Warnings = append(status.Warnings, err.Error())
			slog.Warn("compare with bank", "source", im.name, "account", account, "err", err)
		}
		status.Removed += n
	}
	status.LastSuccessful = status.At
	if err := im.db.setTime(im.lastSuccessKey(), status.At); err != nil {
		slog.Error("save import time", "source", im.name, "err", err)
	}
	slog.Info("import done", "source", im.name, "fetched", len(txns), "new", status.New, "removed", status.Removed,
		"since", start.Format(time.DateOnly), "warnings", strings.Join(warnings, "; "))
	if status.New > 0 && im.onNew != nil {
		im.onNew(status.New)
	}
}

func (im *importer) currentStatus() (importStatus, bool) {
	im.mu.Lock()
	defer im.mu.Unlock()
	return im.status, im.running
}
