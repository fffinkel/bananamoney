package main

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"time"
)

//go:embed templates
var templateFiles embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"money": money,
}).ParseFS(templateFiles, "templates/*.html"))

type app struct {
	db       *store
	auth     *auth
	importer *importer // nil when no bank is set up
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /login", a.loginPage)
	mux.HandleFunc("POST /login", a.login)
	mux.HandleFunc("POST /logout", a.logout)
	mux.Handle("GET /{$}", a.requireLogin(a.transactions))
	mux.Handle("POST /import", a.requireLogin(a.importNow))
	return mux
}

func (a *app) requireLogin(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName)
		if err != nil || !a.auth.validSession(c.Value) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	})
}

func (a *app) loginPage(w http.ResponseWriter, r *http.Request) {
	render(w, "login.html", map[string]any{"Failed": false})
}

func (a *app) login(w http.ResponseWriter, r *http.Request) {
	if !a.auth.checkPassword(r.FormValue("password")) {
		slog.Warn("failed login", "remote", r.RemoteAddr, "forwarded_for", r.Header.Get("X-Forwarded-For"))
		time.Sleep(time.Second) // slows down guessing
		w.WriteHeader(http.StatusUnauthorized)
		render(w, "login.html", map[string]any{"Failed": true})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    a.auth.newSession(),
		Path:     "/",
		MaxAge:   int(sessionAge.Seconds()),
		HttpOnly: true,
		Secure:   r.Header.Get("X-Forwarded-Proto") == "https" || r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *app) transactions(w http.ResponseWriter, r *http.Request) {
	list, err := a.db.recentTransactions(500)
	if err != nil {
		slog.Error("list transactions", "err", err)
		http.Error(w, "could not load transactions", http.StatusInternalServerError)
		return
	}
	data := map[string]any{"Transactions": list, "Importer": a.importer != nil}
	if a.importer != nil {
		status, running := a.importer.currentStatus()
		data["Status"], data["Running"] = status, running
	}
	render(w, "transactions.html", data)
}

func (a *app) importNow(w http.ResponseWriter, r *http.Request) {
	if a.importer != nil {
		// Not the request's context: the import should finish even if the page is closed.
		a.importer.tryRun(context.Background())
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := templates.ExecuteTemplate(w, name, data); err != nil {
		slog.Error("render", "template", name, "err", err)
	}
}

// money formats cents as "-12.34 USD".
func money(minor int64, currency string) string {
	sign := ""
	if minor < 0 {
		sign, minor = "-", -minor
	}
	return fmt.Sprintf("%s%d.%02d %s", sign, minor/100, minor%100, currency)
}
