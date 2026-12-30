package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func day(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }

func santander(ref string, d int, minor int64) transaction {
	return transaction{Source: "enablebanking", SourceID: "H/" + ref, AccountKey: "enablebanking:H", Account: "Joint",
		Date: day(d), AmountMinor: minor, Currency: "EUR", Description: "TRF from friend"}
}

// byRef returns the saved transactions, by their bank reference.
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

func TestReconcileMarksRenumbered(t *testing.T) {
	a := testApp(t)
	for _, tx := range []transaction{santander("0001", 29, 16000), santander("other", 20, -500), santander("old", 1, -700)} {
		a.db.addTransaction(tx)
	}
	// The bank renumbers 0001 as 0002, and no longer lists 0001.
	f := &fakeFetcher{txns: []transaction{santander("0002", 29, 16000), santander("other", 20, -500)}}
	im, _ := newImporter(a.db, "enablebanking", time.Hour, time.Minute, f)
	im.now = func() time.Time { return day(31) }
	im.status.LastSuccessful = day(30) // so the import asks from Dec 16
	im.run(context.Background())

	s, _ := im.currentStatus()
	got := byRef(t, a)
	if s.New != 1 || s.Removed != 1 || len(got) != 4 {
		t.Fatalf("status %+v, saved %d", s, len(got))
	}
	if !got["H/0001"].RemovedUpstream || got["H/0002"].RemovedUpstream || got["H/other"].RemovedUpstream {
		t.Fatalf("marks: 0001 %v, 0002 %v, other %v", got["H/0001"].RemovedUpstream, got["H/0002"].RemovedUpstream, got["H/other"].RemovedUpstream)
	}
	if got["H/old"].RemovedUpstream {
		t.Fatal("marked a transaction from before the range the bank was asked for")
	}
	// The same import again does not count it twice.
	im.run(context.Background())
	if s, _ := im.currentStatus(); s.Removed != 0 {
		t.Fatalf("counted again: %+v", s)
	}
	// If the bank lists it again, the mark goes.
	f.txns = append(f.txns, santander("0001", 29, 16000))
	im.run(context.Background())
	if byRef(t, a)["H/0001"].RemovedUpstream {
		t.Fatal("still marked after the bank listed it again")
	}
}

func TestReconcileDistrustsShortLists(t *testing.T) {
	a := testApp(t)
	for i := range 6 {
		a.db.addTransaction(santander(fmt.Sprint(i), 25, int64(-100*(i+1))))
	}
	// The bank lists only one of six: more likely a bad answer than five withdrawals.
	n, err := a.db.reconcile("enablebanking:H", day(20), map[string]bool{"H/0": true}, day(31))
	if n != 0 || err == nil {
		t.Fatalf("marked %d, err %v", n, err)
	}
	for _, tx := range byRef(t, a) {
		if tx.RemovedUpstream {
			t.Fatal("marked despite the short list")
		}
	}
}

func TestDeleteOnlyRemovedUpstream(t *testing.T) {
	a := testApp(t)
	a.db.addTransaction(santander("0001", 29, 16000))
	a.db.addTransaction(santander("0002", 29, 16000))
	a.db.reconcile("enablebanking:H", day(20), map[string]bool{"H/0002": true}, day(31))
	got := byRef(t, a)
	h := a.routes()
	session := &http.Cookie{Name: cookieName, Value: a.auth.newSession()}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(session)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	// The list shows it in red, with the banner, and the filter finds it.
	page := do("GET", "/", "").Body.String()
	if !strings.Contains(page, `class="table-danger"`) || !strings.Contains(page, "Removed upstream") ||
		!strings.Contains(page, "Your bank no longer lists 1 transaction,") {
		t.Fatal("list does not show the mark")
	}
	if p := do("GET", "/?show=removed", "").Body.String(); strings.Count(p, `class="table-danger"`) != 1 || strings.Count(p, "<tr") != 2 {
		t.Fatal("the removed filter does not show exactly the marked one")
	}
	if rec := do("POST", fmt.Sprintf("/transactions/%d/delete", got["H/0002"].ID), "back=/"); rec.Code != 400 {
		t.Fatalf("deleted one the bank still lists: %d", rec.Code)
	}
	if rec := do("POST", fmt.Sprintf("/transactions/%d/delete", got["H/0001"].ID), "back=/%3Fshow%3Dremoved"); rec.Code != 303 || rec.Header().Get("Location") != "/?show=removed" {
		t.Fatalf("delete: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if got := byRef(t, a); len(got) != 1 || got["H/0002"].ID == 0 {
		t.Fatalf("left %d transactions", len(got))
	}
}
