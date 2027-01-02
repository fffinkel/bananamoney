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

func TestBalanceFixedBills(t *testing.T) {
	a := testApp(t)
	h := a.routes()
	session := &http.Cookie{Name: cookieName, Value: a.auth.newSession()}
	do := func(method, path, form string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(session)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	dec := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	check := func(name, want string, ok bool) {
		t.Helper()
		b, err := a.db.fixedBills(dec, dec.AddDate(0, 1, -1))
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(b.Rows); got != want || b.OK() != ok {
			t.Fatalf("%s: got %s ok=%v, want %s ok=%v", name, got, b.OK(), want, ok)
		}
	}

	if body := do("GET", "/balance?month=2026-12", "").Body.String(); !strings.Contains(body, `No category is named "Bills - fixed"`) {
		t.Fatal("page does not say the category is missing")
	}
	if err := a.db.addCategory("bills - FIXED", "", false); err != nil { // names ignore case
		t.Fatal(err)
	}
	cats, _ := a.db.categories()
	n := 0
	add := func(day int, minor int64, currency string) {
		n++
		tx := transaction{Source: "simplefin", SourceID: fmt.Sprintf("A/%d", n), AccountKey: "simplefin:A", Account: "Card",
			Date: dec.AddDate(0, 0, day-1), AmountMinor: minor, Currency: currency, Description: "x"}
		a.db.addTransaction(tx)
		list, _ := a.db.queryTransactions("WHERE t.source_id = ?", 0, 1, tx.SourceID)
		a.db.setCategory(list[0].ID, cats[0].ID)
	}
	add(1, -100000, "EUR")
	add(3, -20050, "EUR")
	add(5, 50, "EUR") // a refund
	add(7, -6000, "USD")
	add(40, -99999, "EUR") // January

	check("nothing set", "[{EUR 3 120000 0 false} {USD 1 6000 0 false}]", false)

	if rec := do("POST", "/settings/bills", "bills:EUR=1,200.00&bills:USD=55"); rec.Code != 303 {
		t.Fatalf("save: %d", rec.Code)
	}
	check("USD over", "[{EUR 3 120000 120000 true} {USD 1 6000 5500 true}]", false)
	body := do("GET", "/balance?month=2026-12", "").Body.String()
	for _, want := range []string{"5.00 USD over", "Not matching", "1200.00 EUR"} {
		if !strings.Contains(body, want) {
			t.Fatalf("balance page lacks %q", want)
		}
	}
	if body := do("GET", "/settings", "").Body.String(); !strings.Contains(body, `value="1200.00"`) || !strings.Contains(body, `value="55.00"`) {
		t.Fatal("settings page does not show the saved numbers")
	}

	do("POST", "/settings/bills", "bills:USD=60.00&bills:GBP=10")
	check("all match, plus a currency with no bills", "[{EUR 3 120000 120000 true} {GBP 0 0 1000 true} {USD 1 6000 6000 true}]", false)
	do("POST", "/settings/bills", "bills:GBP=")
	check("all match", "[{EUR 3 120000 120000 true} {USD 1 6000 6000 true}]", true)
	if body := do("GET", "/balance?month=2026-12", "").Body.String(); !strings.Contains(body, "Balanced") {
		t.Fatal("balance page does not say Balanced")
	}

	for _, bad := range []string{"bills:EUR=abc", "bills:EUR=-5", "bills:EUR=1.001"} {
		if rec := do("POST", "/settings/bills", bad); !strings.Contains(rec.Header().Get("Location"), "kind=error") {
			t.Errorf("%s: saved anyway", bad)
		}
	}
	check("bad input changes nothing", "[{EUR 3 120000 120000 true} {USD 1 6000 6000 true}]", true)
}
