package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNtfy(t *testing.T) {
	var got *http.Request
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}))
	defer srv.Close()

	n := newNtfy(srv.URL+"/", "secret-topic", "https://bananamoney.example/categorize")
	title, msg := newTransactionsMessage("Santander", 3, 12)
	if err := n.send(context.Background(), title, msg); err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/secret-topic" || got.Header.Get("Title") != "3 new from Santander" ||
		got.Header.Get("Click") != "https://bananamoney.example/categorize" || body != "12 to categorize." {
		t.Fatalf("sent %s %v %q", got.URL.Path, got.Header, body)
	}

	if title, msg := newTransactionsMessage("Capital One", 1, 0); title != "1 new transaction from Capital One" || msg != "Everything has a category." {
		t.Fatalf("one transaction: %q %q", title, msg)
	}

	// A failure must not reveal the topic, which is the only thing keeping it private.
	srv.Close()
	err := n.send(context.Background(), "t", "m")
	if err == nil || strings.Contains(err.Error(), "secret-topic") {
		t.Fatalf("error leaks the topic or is missing: %v", err)
	}
}

func TestImporterCallsOnNewOnlyForNewTransactions(t *testing.T) {
	a := testApp(t)
	f := &fakeFetcher{txns: []transaction{{Source: "simplefin", SourceID: "a/1", AccountKey: "simplefin:a", Date: time.Now(), Currency: "USD"}}}
	im, err := newImporter(a.db, "simplefin", time.Hour, time.Minute, f)
	if err != nil {
		t.Fatal(err)
	}
	var calls []int
	im.onNew = func(added int) { calls = append(calls, added) }
	im.run(context.Background())
	im.run(context.Background()) // same transaction again: nothing new
	if len(calls) != 1 || calls[0] != 1 {
		t.Fatalf("onNew calls: %v", calls)
	}
}
