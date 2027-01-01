package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestExplore(t *testing.T) {
	a := testApp(t)
	for _, c := range []string{"Food: groceries", "Food: eating out", "Rent"} {
		if err := a.db.addCategory(c, "", false); err != nil {
			t.Fatal(err)
		}
	}
	cats, _ := a.db.categories()
	id := map[string]int64{}
	for _, c := range cats {
		id[c.Name] = c.ID
	}
	add := func(n int, day int, minor int64, currency, category string) {
		tx := transaction{Source: "simplefin", SourceID: fmt.Sprintf("A/%d", n), AccountKey: "simplefin:A", Account: "Card",
			Date: time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC), AmountMinor: minor, Currency: currency, Description: "x"}
		if _, err := a.db.addTransaction(tx); err != nil {
			t.Fatal(err)
		}
		if category != "" {
			list, _ := a.db.listTransactions(1, false)
			if err := a.db.setCategory(list[0].ID, id[category]); err != nil {
				t.Fatal(err)
			}
		}
	}
	add(1, 1, -5000, "EUR", "Food: groceries")
	add(2, 5, -2000, "EUR", "Food: eating out")
	add(3, 10, -90000, "EUR", "Rent")
	add(4, 12, 300000, "EUR", "")
	add(5, 15, -1500, "USD", "Food: eating out")

	check := func(name string, f filter, want map[string]total) {
		t.Helper()
		_, totals, err := a.db.explore(f, 10)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]total{}
		for _, tt := range totals {
			got[tt.Currency] = tt
		}
		if len(got) != len(want) {
			t.Fatalf("%s: got %+v, want %+v", name, got, want)
		}
		for cur, w := range want {
			w.Currency = cur
			if got[cur] != w {
				t.Errorf("%s %s: got %+v, want %+v", name, cur, got[cur], w)
			}
		}
	}
	check("everything", filter{}, map[string]total{
		"EUR": {Count: 4, In: 300000, Out: -97000, Net: 203000},
		"USD": {Count: 1, Out: -1500, Net: -1500},
	})
	check("name contains, any case", filter{NameHas: "FOOD"}, map[string]total{
		"EUR": {Count: 2, Out: -7000, Net: -7000},
		"USD": {Count: 1, Out: -1500, Net: -1500},
	})
	check("two categories", filter{CategoryIDs: []int64{id["Rent"], id["Food: groceries"]}}, map[string]total{
		"EUR": {Count: 2, Out: -95000, Net: -95000},
	})
	check("ticked or name contains", filter{CategoryIDs: []int64{id["Rent"]}, NameHas: "eating"}, map[string]total{
		"EUR": {Count: 2, Out: -92000, Net: -92000},
		"USD": {Count: 1, Out: -1500, Net: -1500},
	})
	check("no category", filter{CategoryIDs: []int64{0}}, map[string]total{
		"EUR": {Count: 1, In: 300000, Net: 300000},
	})
	check("dates, inclusive", filter{From: time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)},
		map[string]total{"EUR": {Count: 2, Out: -92000, Net: -92000}})
	check("money in", filter{Direction: "in"}, map[string]total{"EUR": {Count: 1, In: 300000, Net: 300000}})
	check("money out", filter{Direction: "out"}, map[string]total{
		"EUR": {Count: 3, Out: -97000, Net: -97000},
		"USD": {Count: 1, Out: -1500, Net: -1500},
	})

	// By category: in minus out, biggest spend first, one list per currency.
	add(6, 20, 1000, "EUR", "Food: groceries") // a refund
	byCat, err := a.db.byCategory(filter{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(byCat), "[{EUR [{Rent 1 -90000} {Food: groceries 2 -4000} {Food: eating out 1 -2000} { 1 300000}]} {USD [{Food: eating out 1 -1500}]}]"; got != want {
		t.Fatalf("by category:\n got %s\nwant %s", got, want)
	}
	byCat, _ = a.db.byCategory(filter{From: time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)})
	if got, want := fmt.Sprint(byCat), "[{EUR [{Rent 1 -90000} {Food: eating out 1 -2000}]}]"; got != want {
		t.Fatalf("by category, dates:\n got %s\nwant %s", got, want)
	}

	// The list is capped, the totals are not.
	list, totals, _ := a.db.explore(filter{}, 2)
	if len(list) != 2 || totals[0].Count != 5 {
		t.Fatalf("cap: %d listed, totals %+v", len(list), totals)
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
	rec := get(fmt.Sprintf("/explore?category=%d&name=eating&direction=out&from=2026-12-01&to=2026-12-31", id["Rent"]))
	body := rec.Body.String()
	for _, want := range []string{"-920.00 EUR", "EUR by category", "-15.00 USD", fmt.Sprintf(`id="cat-%d" checked`, id["Rent"]), `value="eating"`, `id="dir-out" checked`, `value="2026-12-01"`} {
		if rec.Code != 200 || !strings.Contains(body, want) {
			t.Fatalf("page (%d) lacks %q", rec.Code, want)
		}
	}
	for _, bad := range []string{"?from=yesterday", "?direction=sideways", "?category=x"} {
		if rec := get("/explore" + bad); rec.Code != 400 {
			t.Errorf("%s: %d, want 400", bad, rec.Code)
		}
	}
}

func TestChangeDate(t *testing.T) {
	a := testApp(t)
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	tx := transaction{Source: "simplefin", SourceID: "A/1", AccountKey: "simplefin:A", Account: "Card",
		Date: day(3), AmountMinor: -100, Currency: "USD", Description: "x"}
	a.db.addTransaction(tx)
	list, _ := a.db.listTransactions(1, false)
	id := list[0].ID
	h := a.routes()
	session := &http.Cookie{Name: cookieName, Value: a.auth.newSession()}
	post := func(date string) int {
		req := httptest.NewRequest("POST", fmt.Sprintf("/transactions/%d/date", id), strings.NewReader("date="+date))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Requested-With", "fetch")
		req.AddCookie(session)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	current := func() transaction {
		list, _ := a.db.listTransactions(1, false)
		return list[0]
	}
	if code := post("2026-12-20"); code != 204 {
		t.Fatalf("save: %d", code)
	}
	if got := current(); !got.Date.Equal(day(20)) || !got.BankDate.Equal(day(3)) {
		t.Fatalf("after change: %v, bank %v", got.Date, got.BankDate)
	}
	post("2026-12-21") // a second change keeps the bank's date, not the first change
	if got := current(); !got.Date.Equal(day(21)) || !got.BankDate.Equal(day(3)) {
		t.Fatalf("after second change: %v, bank %v", got.Date, got.BankDate)
	}
	// A later import of the same transaction must not undo the change.
	if isNew, _ := a.db.addTransaction(tx); isNew || !current().Date.Equal(day(21)) {
		t.Fatal("import changed the date back")
	}
	// The new date counts for filtering.
	if _, totals, _ := a.db.explore(filter{From: day(21), To: day(21)}, 10); len(totals) != 1 {
		t.Fatal("explore does not use the changed date")
	}
	post("2026-12-03") // back to the bank's date: no longer marked as changed
	if got := current(); !got.Date.Equal(day(3)) || !got.BankDate.IsZero() {
		t.Fatalf("after going back: %v, bank %v", got.Date, got.BankDate)
	}
	if code := post("31/12/2026"); code != 400 {
		t.Fatalf("bad date: %d", code)
	}
}
