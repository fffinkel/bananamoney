package main

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func day(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }

func santander(ref string, d int, minor int64) transaction {
	return transaction{Source: "enablebanking", SourceID: "H/" + ref, AccountKey: "enablebanking:H", Account: "Joint",
		Date: day(d), AmountMinor: minor, Currency: "EUR", Description: "TRF from friend"}
}

// byRef returns the saved transactions of account H, by their bank reference.
func byRef(t *testing.T, a *app) map[string]transaction {
	t.Helper()
	list, err := a.db.listTransactions(-1, false)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]transaction{}
	for _, tx := range list {
		out[tx.SourceID] = tx
	}
	return out
}

func TestReconcileRenumbered(t *testing.T) {
	a := testApp(t)
	a.db.addCategory("Transfers", "", false)
	cats, _ := a.db.categories()
	for _, tx := range []transaction{santander("0001", 29, 16000), santander("other", 20, -500), santander("old", 1, -700)} {
		a.db.addTransaction(tx)
	}
	first := byRef(t, a)["H/0001"]
	a.db.setCategory(first.ID, cats[0].ID)
	a.db.setDate(first.ID, day(30))

	// The bank renumbers 0001 as 0002, and no longer lists 0001.
	f := &fakeFetcher{txns: []transaction{santander("0002", 29, 16000), santander("other", 20, -500)}}
	im, _ := newImporter(a.db, "enablebanking", time.Hour, time.Minute, f)
	im.now = func() time.Time { return day(31) }
	a.db.setTime(im.lastSuccessKey(), day(30)) // so the import asks from Dec 16
	im.status.LastSuccessful = day(30)
	im.run(context.Background())

	s, _ := im.currentStatus()
	got := byRef(t, a)
	if s.New != 1 || s.Removed != 1 || len(got) != 3 {
		t.Fatalf("status %+v, saved %d", s, len(got))
	}
	if _, ok := got["H/0001"]; ok {
		t.Fatal("the old number is still saved")
	}
	r := got["H/0002"]
	if r.CategoryID != cats[0].ID || !r.Date.Equal(day(30)) || !r.BankDate.Equal(day(29)) {
		t.Fatalf("category or date did not move to the new number: %+v", r)
	}
	if _, ok := got["H/old"]; !ok {
		t.Fatal("removed a transaction from before the range the bank was asked for")
	}
}

func TestReconcileKeepsWhatTheBankLists(t *testing.T) {
	a := testApp(t)
	both := []transaction{santander("0001", 29, 16000), santander("0002", 29, 16000)}
	for _, tx := range both {
		a.db.addTransaction(tx)
	}
	n, err := a.db.reconcile("enablebanking:H", day(20), map[string]bool{"H/0001": true, "H/0002": true})
	if n != 0 || err != nil || len(byRef(t, a)) != 2 {
		t.Fatalf("two real transactions: removed %d, %v", n, err)
	}
	// One withdrawn with nothing like it left: removed.
	n, err = a.db.reconcile("enablebanking:H", day(20), map[string]bool{"H/0002": true})
	if n != 1 || err != nil || len(byRef(t, a)) != 1 {
		t.Fatalf("withdrawn: removed %d, %v", n, err)
	}
}

func TestReconcileDistrustsShortLists(t *testing.T) {
	a := testApp(t)
	for i := range 6 {
		a.db.addTransaction(santander(fmt.Sprint(i), 25, int64(-100*(i+1))))
	}
	// The bank lists only one of six: more likely a bad answer than five withdrawals.
	n, err := a.db.reconcile("enablebanking:H", day(20), map[string]bool{"H/0": true})
	if n != 0 || err == nil || len(byRef(t, a)) != 6 {
		t.Fatalf("removed %d, err %v", n, err)
	}
}
