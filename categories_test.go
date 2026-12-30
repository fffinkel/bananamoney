package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The database on the cluster was made by the first 4 migrations. Opening it must
// give each existing transaction its account, without losing anything.
func TestMigrationKeepsExistingTransactions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:4] {
		if _, err := old.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	old.Exec(`PRAGMA user_version = 4`)
	old.Exec(`INSERT INTO transactions (source, source_id, account, date, amount_minor, currency, description, payee) VALUES
		('simplefin', 'ACT-1/t1', 'Capital One Venture', '2026-12-01', -100, 'USD', 'A', ''),
		('simplefin', 'ACT-1/t2', 'Capital One Venture', '2026-12-02', -200, 'USD', 'B', ''),
		('enablebanking', 'hash-9/ref-1', 'Santander Conta …1234', '2026-12-03', -300, 'EUR', 'C', '')`)
	old.Close()

	db, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	accts, err := db.accounts()
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprint(accts)
	want := "[{enablebanking:hash-9 enablebanking Santander Conta …1234 } {simplefin:ACT-1 simplefin Capital One Venture }]"
	if got != want {
		t.Fatalf("accounts:\n got %s\nwant %s", got, want)
	}
	list, _ := db.listTransactions(10, false)
	if len(list) != 3 || list[2].AccountKey != "simplefin:ACT-1" {
		t.Fatalf("transactions: %+v", list)
	}

	// A new import of the same transaction is still recognized.
	isNew, err := db.addTransaction(transaction{Source: "simplefin", SourceID: "ACT-1/t1", AccountKey: "simplefin:ACT-1",
		Account: "Capital One Venture", Date: time.Now(), Currency: "USD"})
	if err != nil || isNew {
		t.Fatalf("re-import: new=%v err=%v", isNew, err)
	}
}

func TestAliasesAndCategories(t *testing.T) {
	a := testApp(t)
	tx := transaction{Source: "simplefin", SourceID: "ACT-1/t1", AccountKey: "simplefin:ACT-1", Account: "Capital One Venture",
		Date: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), AmountMinor: -450, Currency: "USD", Description: "Coffee"}
	a.db.addTransaction(tx)
	h := a.routes()
	session := &http.Cookie{Name: cookieName, Value: a.auth.newSession()}
	post := func(path string, form url.Values, header ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if len(header) == 2 {
			req.Header.Set(header[0], header[1])
		}
		req.AddCookie(session)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	get := func(path string) string {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(session)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}

	// Alias: shown instead of the bank's name, and cleared by saving it empty.
	post("/settings/aliases", url.Values{"alias:simplefin:ACT-1": {" Travel card "}})
	if list, _ := a.db.listTransactions(10, false); list[0].Account != "Travel card" {
		t.Fatalf("alias not used: %q", list[0].Account)
	}
	if !strings.Contains(get("/settings"), `value="Travel card"`) {
		t.Fatal("settings page does not show the alias")
	}
	post("/settings/aliases", url.Values{"alias:simplefin:ACT-1": {""}})
	if list, _ := a.db.listTransactions(10, false); list[0].Account != "Capital One Venture" {
		t.Fatalf("empty alias: %q", list[0].Account)
	}

	// Categories: add, refuse a duplicate in any case, rename, assign, delete.
	post("/categories", url.Values{"name": {"Food"}})
	if rec := post("/categories", url.Values{"name": {"food"}}); !strings.Contains(rec.Header().Get("Location"), "already") {
		t.Fatalf("duplicate: %s", rec.Header().Get("Location"))
	}
	cats, _ := a.db.categories()
	if len(cats) != 1 {
		t.Fatalf("categories: %+v", cats)
	}
	id := cats[0].ID
	post(fmt.Sprintf("/categories/%d", id), url.Values{"name": {"Eating out"}, "description": {" Restaurants, cafés and delivery "}, "fixed_cost": {"on"}})
	if cats, _ := a.db.categories(); cats[0].Description != "Restaurants, cafés and delivery" || !cats[0].FixedCost {
		t.Fatalf("description or fixed cost not saved: %+v", cats[0])
	}
	if !strings.Contains(get("/categories"), fmt.Sprintf(`id="fixed-%d" checked`, id)) {
		t.Fatal("categories page does not show the fixed cost box ticked")
	}
	// An unticked box sends nothing, which must clear it.
	post(fmt.Sprintf("/categories/%d", id), url.Values{"name": {"Eating out"}, "description": {"Restaurants, cafés and delivery"}})
	if cats, _ := a.db.categories(); cats[0].FixedCost {
		t.Fatal("fixed cost not cleared")
	}

	list, _ := a.db.listTransactions(10, false)
	if rec := post(fmt.Sprintf("/transactions/%d/category", list[0].ID), url.Values{"category": {fmt.Sprint(id)}}, "X-Requested-With", "fetch"); rec.Code != http.StatusNoContent {
		t.Fatalf("set category: %d", rec.Code)
	}
	list, _ = a.db.listTransactions(10, false)
	if list[0].CategoryName != "Eating out" {
		t.Fatalf("category not set: %+v", list[0])
	}
	if un, _ := a.db.listTransactions(10, true); len(un) != 0 {
		t.Fatal("categorized transaction listed as uncategorized")
	}
	if page := get("/categorize"); !strings.Contains(page, `title="Restaurants, cafés and delivery"`) {
		t.Fatal("categorize page does not show the description")
	}
	if page := get("/categorize"); !strings.Contains(page, `id="search" target="_blank" rel="noopener noreferrer"`) {
		t.Fatal("categorize page has no search button")
	}
	if page := get("/categories"); !strings.Contains(page, `value="Restaurants, cafés and delivery"`) {
		t.Fatal("categories page does not show the description")
	}
	if page := get("/categories"); !strings.Contains(page, `value="Eating out"`) || !strings.Contains(page, `text-bg-secondary">1</span>`) {
		t.Fatal("categories page is missing the name or count")
	}
	if !strings.Contains(get("/"), `selected title="Restaurants, cafés and delivery">Eating out</option>`) {
		t.Fatal("transactions page does not show the category")
	}

	post(fmt.Sprintf("/categories/%d/delete", id), nil)
	if un, _ := a.db.listTransactions(10, true); len(un) != 1 {
		t.Fatal("deleting the category did not uncategorize its transaction")
	}
}

func TestSetCategoryOnlyRedirectsWithinTheApp(t *testing.T) {
	a := testApp(t)
	a.db.addTransaction(transaction{Source: "simplefin", SourceID: "A/1", AccountKey: "simplefin:A", Date: time.Now(), Currency: "USD"})
	for back, want := range map[string]string{"/?show=uncategorized": "/?show=uncategorized", "https://evil.example": "/", "//evil.example": "/"} {
		req := httptest.NewRequest("POST", "/transactions/1/category", strings.NewReader(url.Values{"category": {"0"}, "back": {back}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: cookieName, Value: a.auth.newSession()})
		rec := httptest.NewRecorder()
		a.routes().ServeHTTP(rec, req)
		if got := rec.Header().Get("Location"); got != want {
			t.Errorf("back=%q: went to %q, want %q", back, got, want)
		}
	}
}
