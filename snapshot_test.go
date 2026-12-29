package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSnapshot(t *testing.T) {
	dir := t.TempDir()
	db, err := openStore(filepath.Join(dir, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() // still open, as when the app runs
	db.addTransaction(transaction{Source: "simplefin", SourceID: "A/1", AccountKey: "simplefin:A", Account: "Card",
		Date: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), AmountMinor: -100, Currency: "USD", Description: "x"})

	out := filepath.Join(dir, "copy.db")
	if err := snapshot(filepath.Join(dir, "live.db"), out); err != nil {
		t.Fatal(err)
	}
	cp, err := openStore(out)
	if err != nil {
		t.Fatal(err)
	}
	defer cp.Close()
	if list, _ := cp.listTransactions(-1, false); len(list) != 1 {
		t.Fatalf("copy has %d transactions, want 1", len(list))
	}
	if _, err := os.Stat(out + ".partial"); err == nil {
		t.Fatal("left the partial copy behind")
	}
	if err := snapshot(filepath.Join(dir, "live.db"), out); err == nil {
		t.Fatal("overwrote an existing file")
	}
	if err := snapshot(filepath.Join(dir, "missing.db"), filepath.Join(dir, "x.db")); err == nil {
		t.Fatal("backed up a database that does not exist")
	}
}
