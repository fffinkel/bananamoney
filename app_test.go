package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testApp(t *testing.T) *app {
	t.Helper()
	db, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	key, err := db.sessionKey()
	if err != nil {
		t.Fatal(err)
	}
	return &app{db: db, auth: newAuth("secret", key)}
}

func TestLogin(t *testing.T) {
	a := testApp(t)
	h := a.routes()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("logged out: got %d %q, want redirect to /login", rec.Code, rec.Header().Get("Location"))
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, loginRequest("wrong"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: got %d, want 401", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, loginRequest("secret"))
	cookies := rec.Result().Cookies()
	if rec.Code != http.StatusSeeOther || len(cookies) != 1 {
		t.Fatalf("right password: got %d with %d cookies", rec.Code, len(cookies))
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "No transactions yet") {
		t.Fatalf("logged in: got %d", rec.Code)
	}
}

func TestSessionExpiresAndRejectsTampering(t *testing.T) {
	a := testApp(t)
	s := a.auth.newSession()
	if !a.auth.validSession(s) {
		t.Fatal("new session is not valid")
	}
	if a.auth.validSession("9999999999" + s[strings.Index(s, "."):]) {
		t.Fatal("changed expiry was accepted")
	}
	a.auth.now = func() time.Time { return time.Now().Add(sessionAge + time.Minute) }
	if a.auth.validSession(s) {
		t.Fatal("expired session was accepted")
	}
}

func TestTransactionsImportOnce(t *testing.T) {
	a := testApp(t)
	tx := transaction{Source: "simplefin", SourceID: "acct/txn_1", Account: "Checking", AccountKey: "simplefin:acct",
		Date: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), AmountMinor: -1234, Currency: "USD", Description: "Coffee"}
	for i, wantNew := range []bool{true, false} {
		isNew, err := a.db.addTransaction(tx)
		if err != nil || isNew != wantNew {
			t.Fatalf("import %d: new=%v err=%v, want new=%v", i+1, isNew, err, wantNew)
		}
	}
	list, err := a.db.listTransactions(10, false)
	if err != nil || len(list) != 1 || money(list[0].AmountMinor, list[0].Currency) != "-12.34 USD" {
		t.Fatalf("got %+v, %v", list, err)
	}
}

func loginRequest(password string) *http.Request {
	r := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"password": {password}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestIcons(t *testing.T) {
	h := testApp(t).routes()
	for path, want := range map[string]int{"/static/icon/banana.svg": 200, "/static/icon/apple-touch-icon.png": 200, "/favicon.ico": 301} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
}
