package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestMerchantKey(t *testing.T) {
	for _, c := range []struct {
		tx   transaction
		want string
	}{
		{transaction{Payee: "Blue Bottle Coffee", Description: "SQ *BLUE BOTTLE 1234", AmountMinor: -450}, "out:blue bottle coffee"},
		{transaction{Description: "COMPRA 4521 CONTINENTE LISBOA 28/12", AmountMinor: -2340}, "out:compra continente lisboa"},
		{transaction{Description: "COMPRA 9999 CONTINENTE LISBOA 01/12", AmountMinor: -100}, "out:compra continente lisboa"},
		{transaction{Payee: "Amazon", AmountMinor: 1999}, "in:amazon"},
		{transaction{Description: "12345 / 678", AmountMinor: -1}, ""},
	} {
		if got := merchantKey(c.tx); got != c.want {
			t.Errorf("merchantKey(%+v) = %q, want %q", c.tx, got, c.want)
		}
	}
}

func TestSuggester(t *testing.T) {
	tx := func(payee string, amount, cat int64, catName string) transaction {
		return transaction{Payee: payee, AmountMinor: amount, CategoryID: cat, CategoryName: catName}
	}
	// Newest first, as listTransactions returns them.
	all := []transaction{
		tx("Continente", -100, 1, "Groceries"),
		tx("Continente", -200, 2, "Household"),
		tx("Continente", -300, 1, "Groceries"),
		tx("Uber", -500, 3, "Transport"),
		tx("Uber", -600, 4, "Eating out"), // Uber Eats, once: a tie, the newer Transport wins
		tx("Uber", 500, 5, "Refunds"),     // money in: never suggested for money out
		tx("Amazon", -999, 6, "Books"),    // on the skip list: teaches nothing
	}
	s := newSuggester(all, []skipRule{{Pattern: "AMAZON"}}, []suggestRule{
		{Pattern: "pingo doce", CategoryID: 1, CategoryName: "Groceries"},
		{Pattern: "amazon prime", CategoryID: 7, CategoryName: "Subscriptions"}, // wins over the skip rule
		{Pattern: "uber eats", CategoryID: 4, CategoryName: "Eating out"},       // wins over what was learned
	})

	for _, c := range []struct {
		tx      transaction
		want    string
		count   int
		total   int
		suggest bool
	}{
		{tx("Continente", -50, 0, ""), "Groceries", 2, 3, true},
		{tx("Uber", -50, 0, ""), "Transport", 1, 2, true},
		{tx("Uber", 50, 0, ""), "Refunds", 1, 1, true},
		{tx("Amazon", -50, 0, ""), "", 0, 0, false},
		{transaction{Payee: "Amazon Marketplace", AmountMinor: -50}, "", 0, 0, false},
		{tx("Glovo", -50, 0, ""), "", 0, 0, false},
		{transaction{Description: "COMPRA 1234 PINGO DOCE ALMADA", AmountMinor: -50}, "Groceries", 0, 0, true},
		{transaction{Payee: "Amazon Prime", AmountMinor: -50}, "Subscriptions", 0, 0, true},
		{transaction{Payee: "Uber", Description: "UBER EATS 99", AmountMinor: -50}, "Eating out", 0, 0, true},
	} {
		got, ok := s.suggest(c.tx)
		if ok != c.suggest || got.CategoryName != c.want || got.Count != c.count || got.Total != c.total {
			t.Errorf("suggest(%s %d) = %+v, %v; want %s %d of %d", c.tx.Payee, c.tx.AmountMinor, got, ok, c.want, c.count, c.total)
		}
	}
	if s.skipped(transaction{Description: "AMAZON MKTPL*AB12"}) != "AMAZON" {
		t.Error("skip rule did not match the description")
	}
}

func TestCategorizeQueueAndSkipRules(t *testing.T) {
	a := testApp(t)
	session := &http.Cookie{Name: cookieName, Value: a.auth.newSession()}
	do := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(session)
		rec := httptest.NewRecorder()
		a.routes().ServeHTTP(rec, req)
		return rec
	}
	add := func(id, payee string, day int) {
		a.db.addTransaction(transaction{Source: "simplefin", SourceID: "A/" + id, AccountKey: "simplefin:A", Account: "Card",
			Date: time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC), AmountMinor: -100, Currency: "USD", Payee: payee})
	}
	add("1", "Continente", 1)
	add("2", "Continente", 2)
	add("3", "Amazon", 3)
	do("POST", "/categories", url.Values{"name": {"Groceries"}})
	do("POST", "/transactions/1/category", url.Values{"category": {"1"}})

	queue := func() []queueItem {
		rec := do("GET", "/categorize/queue", nil)
		var items []queueItem
		if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
			t.Fatalf("queue: %v: %s", err, rec.Body)
		}
		return items
	}
	items := queue()
	if len(items) != 2 || items[0].Title != "Amazon" || items[1].Title != "Continente" {
		t.Fatalf("queue: %+v", items)
	}
	if items[1].Suggestion == nil || items[1].Suggestion.CategoryName != "Groceries" || items[0].Suggestion != nil {
		t.Fatalf("suggestions: %+v", items)
	}

	if rec := do("POST", "/settings/skip", url.Values{"pattern": {"amazon"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("add rule: %d", rec.Code)
	}
	if rec := do("POST", "/settings/skip", url.Values{"pattern": {"Amazon"}}); !strings.Contains(rec.Header().Get("Location"), "kind=error") {
		t.Fatalf("duplicate rule was not refused: %s", rec.Header().Get("Location"))
	}
	if items = queue(); items[0].SkipRule != "amazon" {
		t.Fatalf("skip rule not reported: %+v", items[0])
	}

	page := do("GET", "/", nil).Body.String()
	for _, want := range []string{"Suggested: Groceries", "No suggestions for amazon", "Categorize 2"} {
		if !strings.Contains(page, want) {
			t.Errorf("transactions page is missing %q", want)
		}
	}
	if page := do("GET", "/categorize", nil).Body.String(); !strings.Contains(page, `<kbd class="me-1">1</kbd>Groceries`) {
		t.Error("categorize page is missing the category buttons")
	}

	rules, _ := a.db.skipRules()
	do("POST", fmt.Sprintf("/settings/skip/%d/delete", rules[0].ID), nil)
	if rules, _ := a.db.skipRules(); len(rules) != 0 {
		t.Fatal("rule not removed")
	}

	// Always suggest: Amazon gets Groceries now, with nothing learned.
	if rec := do("POST", "/settings/suggest", url.Values{"pattern": {"amazon"}, "category": {"1"}}); rec.Code != http.StatusSeeOther ||
		strings.Contains(rec.Header().Get("Location"), "kind=error") {
		t.Fatalf("add suggest rule: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := do("POST", "/settings/suggest", url.Values{"pattern": {"glovo"}, "category": {"99"}}); !strings.Contains(rec.Header().Get("Location"), "kind=error") {
		t.Fatalf("rule with no category was not refused: %s", rec.Header().Get("Location"))
	}
	if items = queue(); items[0].Suggestion == nil || items[0].Suggestion.CategoryName != "Groceries" || items[0].Suggestion.Rule != "amazon" {
		t.Fatalf("suggest rule not applied: %+v", items[0])
	}
	if page := do("GET", "/settings", nil).Body.String(); !strings.Contains(page, "→ Groceries") {
		t.Error("settings page is missing the suggest rule")
	}
	always, _ := a.db.suggestRules()
	do("POST", fmt.Sprintf("/settings/suggest/%d/delete", always[0].ID), nil)
	if always, _ := a.db.suggestRules(); len(always) != 0 {
		t.Fatal("suggest rule not removed")
	}
}
