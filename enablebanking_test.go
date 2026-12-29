package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeBank is a stand-in for Enable Banking's API that checks our JWT on every request.
func fakeBank(t *testing.T, pub *rsa.PublicKey) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		parts := strings.Split(tok, ".")
		if len(parts) != 3 {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) != nil {
			http.Error(w, "bad signature", http.StatusUnauthorized)
			return
		}
		head, _ := base64.RawURLEncoding.DecodeString(parts[0])
		if !strings.Contains(string(head), `"kid":"app-1"`) {
			http.Error(w, "wrong kid", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == "POST" && r.URL.Path == "/auth":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if body["aspsp"].(map[string]any)["name"] != "Santander Totta" || body["state"] != "s1" {
				http.Error(w, "bad auth request", http.StatusBadRequest)
				return
			}
			w.Write([]byte(`{"url": "https://bank.example/consent"}`))
		case r.Method == "POST" && r.URL.Path == "/sessions":
			w.Write([]byte(`{"session_id": "sess", "access": {"valid_until": "2027-06-01T00:00:00Z"},
				"accounts": [{"uid": "uid-1", "identification_hash": "hash-1", "name": "Conta", "currency": "EUR",
				"account_id": {"iban": "PT50000000000000000001234"}}]}`))
		case r.URL.Path == "/accounts/uid-1/transactions":
			if r.URL.Query().Get("continuation_key") == "" {
				w.Write([]byte(`{"continuation_key": "next", "transactions": [
					{"entry_reference": "ref-1", "transaction_amount": {"amount": "12.50", "currency": "EUR"},
					 "credit_debit_indicator": "DBIT", "status": "BOOK", "booking_date": "2026-12-20",
					 "remittance_information": ["COMPRA  GLOVO", "LISBOA"], "creditor": {"name": "Glovo"}}]}`))
				return
			}
			// Two equal payments with no reference: both must be kept.
			same := `{"transaction_amount": {"amount": "3.00", "currency": "EUR"}, "credit_debit_indicator": "DBIT",
				"status": "BOOK", "booking_date": "2026-12-21", "remittance_information": ["CAFE"]}`
			w.Write([]byte(`{"transactions": [` + same + `,` + same + `,
				{"entry_reference": "ref-2", "transaction_amount": {"amount": "1000.00", "currency": "EUR"},
				 "credit_debit_indicator": "CRDT", "status": "BOOK", "value_date": "2026-12-22", "debtor": {"name": "Employer"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestEnableBanking(t *testing.T) {
	a := testApp(t)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	srv := fakeBank(t, &key.PublicKey)
	defer srv.Close()

	eb, err := newEnableBanking("app-1", keyPEM, "https://example.com/enablebanking/callback", a.db)
	if err != nil {
		t.Fatal(err)
	}
	eb.baseURL = srv.URL
	eb.now = func() time.Time { return time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC) }

	if _, _, err := eb.fetch(context.Background(), eb.now()); err != errNotConnected {
		t.Fatalf("before connecting: got %v, want errNotConnected", err)
	}
	if u, err := eb.startAuth(context.Background(), "s1"); err != nil || u != "https://bank.example/consent" {
		t.Fatalf("startAuth: %q, %v", u, err)
	}
	if _, err := eb.finishAuth(context.Background(), "code"); err != nil {
		t.Fatal(err)
	}

	txns, warnings, err := eb.fetch(context.Background(), eb.now().Add(-30*24*time.Hour))
	if err != nil || len(warnings) != 0 {
		t.Fatalf("fetch: %v, warnings %v", err, warnings)
	}
	if len(txns) != 4 {
		t.Fatalf("got %d transactions, want 4: %+v", len(txns), txns)
	}
	glovo := txns[0]
	if glovo.AmountMinor != -1250 || glovo.Payee != "Glovo" || glovo.Description != "COMPRA GLOVO LISBOA" ||
		glovo.SourceID != "hash-1/ref-1" || glovo.Account != "Santander Conta …1234" {
		t.Fatalf("glovo: %+v", glovo)
	}
	if txns[1].SourceID == txns[2].SourceID {
		t.Fatal("two equal payments got the same ID")
	}
	if pay := txns[3]; pay.AmountMinor != 100000 || pay.Payee != "Employer" || pay.Date.Format(time.DateOnly) != "2026-12-22" {
		t.Fatalf("salary: %+v", pay)
	}

	// Same IDs on the next fetch, so nothing is imported twice.
	again, _, _ := eb.fetch(context.Background(), eb.now().Add(-30*24*time.Hour))
	for i := range txns {
		if again[i].SourceID != txns[i].SourceID {
			t.Fatalf("ID changed between fetches: %q then %q", txns[i].SourceID, again[i].SourceID)
		}
	}

	// Close to the end of the consent, the page is warned.
	eb.now = func() time.Time { return time.Date(2027, 5, 25, 0, 0, 0, 0, time.UTC) }
	if _, warnings, _ := eb.fetch(context.Background(), eb.now()); len(warnings) != 1 {
		t.Fatalf("near expiry: warnings %v", warnings)
	}
	eb.now = func() time.Time { return time.Date(2027, 6, 2, 0, 0, 0, 0, time.UTC) }
	if _, _, err := eb.fetch(context.Background(), eb.now()); err == nil {
		t.Fatal("expired consent did not fail")
	}
}

func TestCallbackChecksState(t *testing.T) {
	a := testApp(t)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	eb, _ := newEnableBanking("app-1", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "", a.db)
	im, _ := newImporter(a.db, ebSource, time.Hour, time.Hour, eb)
	a.sources = []*source{{Label: "Santander", importer: im, eb: eb}}

	req := httptest.NewRequest("GET", "/enablebanking/callback?code=x&state=forged", nil)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: a.auth.newSession()})
	req.AddCookie(&http.Cookie{Name: stateCookie, Value: "real"})
	rec := httptest.NewRecorder()
	a.routes().ServeHTTP(rec, req)
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if !strings.Contains(loc.Query().Get("message"), "not started here") {
		t.Fatalf("forged state: redirected to %q", rec.Header().Get("Location"))
	}
	if _, ok, _ := eb.link(); ok {
		t.Fatal("a consent was saved from a forged callback")
	}
}

func TestPageOffersConnect(t *testing.T) {
	a := testApp(t)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	eb, _ := newEnableBanking("app-1", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "", a.db)
	im, _ := newImporter(a.db, ebSource, time.Hour, time.Hour, eb)
	sf, _ := newImporter(a.db, "simplefin", time.Hour, time.Hour, &fakeFetcher{})
	a.sources = []*source{{Label: "Capital One", importer: sf}, {Label: "Santander", importer: im, eb: eb}}

	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: a.auth.newSession()})
	rec := httptest.NewRecorder()
	a.routes().ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{"Capital One</h2>", "Santander</h2>", "Not connected", "Connect to start importing", "Connect Santander"} {
		if !strings.Contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}
}
