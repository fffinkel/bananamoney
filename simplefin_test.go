package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseMinor(t *testing.T) {
	for in, want := range map[string]int64{"-12.34": -1234, "5": 500, "0.1": 10, "+7.50": 750, "1234.500": 123450} {
		if got, err := parseMinor(in); err != nil || got != want {
			t.Errorf("parseMinor(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "1.234", "-.5x"} {
		if _, err := parseMinor(in); err == nil {
			t.Errorf("parseMinor(%q) did not fail", in)
		}
	}
}

func TestSimplefinFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "u" || pass != "p" || r.URL.Path != "/simplefin/accounts" || r.URL.Query().Get("start-date") == "" {
			http.Error(w, "bad request", http.StatusForbidden)
			return
		}
		w.Write([]byte(`{"errors": ["Log in again"], "accounts": [{
			"id": "acct1", "name": "Venture", "currency": "USD", "org": {"name": "Capital One"},
			"transactions": [{"id": "t1", "posted": 1767225600, "amount": "-4.50", "description": "SQ *COFFEE", "payee": "Coffee"}]
		}]}`))
	}))
	defer srv.Close()

	sf, err := newSimplefin(strings.Replace(srv.URL, "http://", "http://u:p@", 1) + "/simplefin")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sf.base, "p@") {
		t.Fatal("password left in the base URL")
	}
	txns, warnings, err := sf.fetch(context.Background(), time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := transaction{Source: "simplefin", SourceID: "acct1/t1", Account: "Capital One Venture",
		Date: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), AmountMinor: -450, Currency: "USD",
		Description: "SQ *COFFEE", Payee: "Coffee", AccountKey: "simplefin:acct1"}
	if len(txns) != 1 || txns[0] != want || len(warnings) != 1 {
		t.Fatalf("got %+v, warnings %v", txns, warnings)
	}
}

type fakeFetcher struct {
	starts []time.Time
	txns   []transaction
}

func (f *fakeFetcher) fetch(_ context.Context, start time.Time) ([]transaction, []string, error) {
	f.starts = append(f.starts, start)
	return f.txns, nil, nil
}

func TestImporterRemembersAcrossRestarts(t *testing.T) {
	a := testApp(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	f := &fakeFetcher{txns: []transaction{{Source: "simplefin", SourceID: "a/1", AccountKey: "simplefin:a", Date: now, Currency: "USD"}}}

	im, err := newImporter(a.db, "simplefin", 6*time.Hour, 15*time.Minute, f)
	if err != nil {
		t.Fatal(err)
	}
	im.now = func() time.Time { return now }
	im.run(context.Background())
	if s, _ := im.currentStatus(); s.New != 1 || s.Error != "" || !f.starts[0].Equal(now.Add(-firstImport)) {
		t.Fatalf("first import: status %+v, start %v", s, f.starts[0])
	}

	// A restart: the new importer knows when the last one ran.
	im, err = newImporter(a.db, "simplefin", 6*time.Hour, 15*time.Minute, f)
	if err != nil {
		t.Fatal(err)
	}
	im.now = func() time.Time { return now.Add(time.Minute) }
	if im.tryRun(context.Background()) {
		t.Fatal("import ran again a minute later")
	}
	im.now = func() time.Time { return now.Add(time.Hour) }
	im.run(context.Background())
	if s, _ := im.currentStatus(); s.New != 0 || !f.starts[1].Equal(now.Add(-importOverlap)) {
		t.Fatalf("second import: status %+v, start %v", s, f.starts[1])
	}
}
