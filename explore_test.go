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

	// The list is capped, the totals are not.
	list, totals, _ := a.db.explore(filter{}, 2)
	if len(list) != 2 || totals[0].Count != 4 {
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
	for _, want := range []string{"-920.00 EUR", "-15.00 USD", fmt.Sprintf(`id="cat-%d" checked`, id["Rent"]), `value="eating"`, `id="dir-out" checked`, `value="2026-12-01"`} {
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
