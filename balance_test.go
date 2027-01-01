package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBalanceTransfers(t *testing.T) {
	a := testApp(t)
	for _, c := range []string{"Transfer: savings", "transfer: card payment", "Transfer: unused", "Rent"} {
		if err := a.db.addCategory(c, "", false); err != nil {
			t.Fatal(err)
		}
	}
	cats, _ := a.db.categories()
	id := map[string]int64{}
	for _, c := range cats {
		id[c.Name] = c.ID
	}
	n := 0
	add := func(month time.Month, day int, minor int64, currency, category string) {
		n++
		tx := transaction{Source: "simplefin", SourceID: fmt.Sprintf("A/%d", n), AccountKey: "simplefin:A", Account: "Card",
			Date: time.Date(2026, month, day, 0, 0, 0, 0, time.UTC), AmountMinor: minor, Currency: currency, Description: "x"}
		if _, err := a.db.addTransaction(tx); err != nil {
			t.Fatal(err)
		}
		list, err := a.db.queryTransactions("WHERE t.source_id = ?", 0, 1, tx.SourceID)
		if err != nil || len(list) != 1 {
			t.Fatal(err)
		}
		if err := a.db.setCategory(list[0].ID, id[category]); err != nil {
			t.Fatal(err)
		}
	}
	add(12, 1, -50000, "EUR", "Transfer: savings")
	add(12, 2, 50000, "EUR", "Transfer: savings")
	add(12, 3, -20000, "USD", "transfer: card payment")
	add(12, 31, 15000, "USD", "transfer: card payment")
	add(12, 5, -90000, "EUR", "Rent")
	add(11, 30, 7000, "USD", "transfer: card payment") // another month

	dec := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	got, err := a.db.transfers(dec, dec.AddDate(0, 1, -1))
	if err != nil {
		t.Fatal(err)
	}
	var sum []string
	for _, c := range got {
		sum = append(sum, fmt.Sprintf("%s %v %v", c.Name, c.Nets, c.Zero()))
	}
	want := "transfer: card payment [{USD 2 -5000}] false | Transfer: savings [{EUR 2 0}] true | Transfer: unused [] true"
	if s := strings.Join(sum, " | "); s != want {
		t.Fatalf("transfers:\n got %s\nwant %s", s, want)
	}

	h := a.routes()
	session := &http.Cookie{Name: cookieName, Value: a.auth.newSession()}
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(session)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	rec := get("/balance?month=2026-12")
	body := rec.Body.String()
	for _, want := range []string{"December 2026", "-50.00 USD", "Not zero", "no transactions",
		fmt.Sprintf("/explore?category=%d&from=2026-12-01&to=2026-12-31", id["Transfer: savings"])} {
		if rec.Code != 200 || !strings.Contains(body, want) {
			t.Fatalf("page (%d) lacks %q", rec.Code, want)
		}
	}
	if body := get("/balance?month=2026-11").Body.String(); !strings.Contains(body, "70.00 USD") {
		t.Fatal("November page lacks its transfer")
	}
	if rec := get("/balance?month=december"); rec.Code != 400 {
		t.Fatalf("bad month: %d", rec.Code)
	}
}
