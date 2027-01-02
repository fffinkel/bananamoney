package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

//go:embed templates
var templateFiles embed.FS

// Bootstrap (https://getbootstrap.com) and the icon, served from here so pages need no other site.
//
//go:embed static
var staticFiles embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"money": money,
	"add":   func(a, b int) int { return a + b },
}).ParseFS(templateFiles, "templates/*.html"))

type app struct {
	db      *store
	auth    *auth
	sources []*source // the banks that are set up, in the order shown
}

// source is one way transactions come in.
type source struct {
	Label    string // shown on the page, e.g. "Capital One"
	importer *importer
	eb       *enableBanking // set when the bank needs a consent given through Enable Banking
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	// Files whose names include their version, so browsers may keep them for good.
	static := http.FileServerFS(staticFiles)
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		static.ServeHTTP(w, r)
	}))
	// Browsers ask for this without reading the page first.
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/static/icon/banana.svg", http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /login", a.loginPage)
	mux.HandleFunc("POST /login", a.login)
	mux.HandleFunc("POST /logout", a.logout)
	mux.Handle("GET /{$}", a.requireLogin(a.transactions))
	mux.Handle("POST /import", a.requireLogin(a.importNow))
	mux.Handle("POST /enablebanking/connect", a.requireLogin(a.ebConnect))
	mux.Handle("GET /enablebanking/callback", a.requireLogin(a.ebCallback))
	mux.Handle("POST /transactions/{id}/category", a.requireLogin(a.setCategory))
	mux.Handle("POST /transactions/{id}/date", a.requireLogin(a.setDate))
	mux.Handle("POST /transactions/{id}/delete", a.requireLogin(a.deleteTransaction))
	mux.Handle("GET /settings", a.requireLogin(a.settingsPage))
	mux.Handle("POST /settings/skip", a.requireLogin(a.addSkipRule))
	mux.Handle("POST /settings/skip/{id}/delete", a.requireLogin(a.deleteSkipRule))
	mux.Handle("POST /settings/suggest", a.requireLogin(a.addSuggestRule))
	mux.Handle("POST /settings/suggest/{id}/delete", a.requireLogin(a.deleteSuggestRule))
	mux.Handle("GET /explore", a.requireLogin(a.explorePage))
	mux.Handle("GET /balance", a.requireLogin(a.balancePage))
	mux.Handle("GET /categorize", a.requireLogin(a.categorizePage))
	mux.Handle("GET /categorize/queue", a.requireLogin(a.categorizeQueue))
	mux.Handle("POST /settings/aliases", a.requireLogin(a.saveAliases))
	mux.Handle("POST /settings/bills", a.requireLogin(a.saveFixedBills))
	mux.Handle("GET /categories", a.requireLogin(a.categoriesPage))
	mux.Handle("POST /categories", a.requireLogin(a.addCategory))
	mux.Handle("POST /categories/{id}", a.requireLogin(a.updateCategory))
	mux.Handle("POST /categories/{id}/delete", a.requireLogin(a.deleteCategory))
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
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// transactionsPageSize is how many transactions each page of the Transactions page lists.
const transactionsPageSize = 100

func (a *app) transactions(w http.ResponseWriter, r *http.Request) {
	show := r.URL.Query().Get("show") // "", "uncategorized" or "removed"
	uncategorized := show == "uncategorized"
	removedOnly := show == "removed"
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	// One more than a page, to know whether there are older ones.
	var list []transaction
	if removedOnly {
		list, err = a.db.queryTransactions("WHERE t.removed_upstream IS NOT NULL", (page-1)*transactionsPageSize, transactionsPageSize+1)
	} else {
		list, err = a.db.listTransactionsFrom((page-1)*transactionsPageSize, transactionsPageSize+1, uncategorized)
	}
	if err != nil {
		slog.Error("list transactions", "err", err)
		http.Error(w, "could not load transactions", http.StatusInternalServerError)
		return
	}
	hasOlder := len(list) > transactionsPageSize
	if hasOlder {
		list = list[:transactionsPageSize]
	}
	// pageURL is the address of another page of this list.
	pageURL := func(p int) string {
		q := url.Values{}
		if uncategorized || removedOnly {
			q.Set("show", show)
		}
		if p > 1 {
			q.Set("page", strconv.Itoa(p))
		}
		if len(q) == 0 {
			return "/"
		}
		return "/?" + q.Encode()
	}
	type sourceView struct {
		Label, Name     string
		Status          importStatus
		Running         bool
		NeedsConnect    bool      // the bank needs a consent before anything can be imported
		ConsentUntil    time.Time // when the consent ends, if there is one
		ConsentEndsSoon bool
	}
	var views []sourceView
	for _, s := range a.sources {
		v := sourceView{Label: s.Label, Name: s.importer.name}
		v.Status, v.Running = s.importer.currentStatus()
		if s.eb != nil {
			l, ok, err := s.eb.link()
			if err != nil {
				slog.Error("read bank consent", "source", v.Name, "err", err)
			}
			v.NeedsConnect = !ok || time.Now().After(l.ValidUntil)
			v.ConsentUntil = l.ValidUntil
			v.ConsentEndsSoon = ok && time.Until(l.ValidUntil) < 14*24*time.Hour
		}
		views = append(views, v)
	}
	cats, err := a.db.categories()
	if err != nil {
		slog.Error("list categories", "err", err)
		http.Error(w, "could not load categories", http.StatusInternalServerError)
		return
	}
	removed, err := a.db.countRemoved()
	if err != nil {
		slog.Error("count removed upstream", "err", err)
	}
	suggested, skipped, err := a.suggestions(list)
	if err != nil {
		slog.Error("suggest categories", "err", err)
	}
	render(w, "transactions.html", a.pageData(r, "transactions", map[string]any{
		"Transactions": list, "Sources": views, "Categories": cats, "Uncategorized": uncategorized,
		"RemovedOnly": removedOnly, "RemovedCount": removed,
		"Suggested": suggested, "Skipped": skipped,
		// Not "Page": pageData uses that for which page of the app this is.
		"PageNumber": page, "Back": pageURL(page), "Newer": pageURL(page - 1), "Older": pageURL(page + 1),
		"HasNewer": page > 1, "HasOlder": hasOlder,
	}))
}

func (a *app) source(name string) *source {
	for _, s := range a.sources {
		if s.importer.name == name {
			return s
		}
	}
	return nil
}

func (a *app) importNow(w http.ResponseWriter, r *http.Request) {
	if s := a.source(r.FormValue("source")); s != nil {
		// Not the request's context: the import should finish even if the page is closed.
		s.importer.tryRun(context.Background())
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

const stateCookie = "eb_state"

// ebConnect sends the user to their bank to give consent.
func (a *app) ebConnect(w http.ResponseWriter, r *http.Request) {
	s := a.source(ebSource)
	if s == nil {
		http.NotFound(w, r)
		return
	}
	// state ties the bank's redirect back to this browser, so nobody else can plant a consent.
	b := make([]byte, 16)
	rand.Read(b)
	state := base64.RawURLEncoding.EncodeToString(b)
	authURL, err := s.eb.startAuth(r.Context(), state)
	if err != nil {
		slog.Error("start bank consent", "err", err)
		redirectError(w, r, "/", "Could not start: "+err.Error())
		return
	}
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: state, Path: "/enablebanking/", MaxAge: 900,
		HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, authURL, http.StatusSeeOther)
}

// ebCallback is where the bank sends the user back, with a code or an error.
func (a *app) ebCallback(w http.ResponseWriter, r *http.Request) {
	s := a.source(ebSource)
	if s == nil {
		http.NotFound(w, r)
		return
	}
	c, err := r.Cookie(stateCookie)
	if err != nil || c.Value == "" || c.Value != r.FormValue("state") {
		redirectError(w, r, "/", "That bank link was not started here, or took longer than 15 minutes. Try again.")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Path: "/enablebanking/", MaxAge: -1})
	if e := r.FormValue("error"); e != "" {
		slog.Warn("bank consent refused", "error", e, "description", r.FormValue("error_description"))
		redirectError(w, r, "/", "The bank did not give consent: "+r.FormValue("error_description"))
		return
	}
	link, err := s.eb.finishAuth(r.Context(), r.FormValue("code"))
	if err != nil {
		slog.Error("finish bank consent", "err", err)
		redirectError(w, r, "/", "Could not finish: "+err.Error())
		return
	}
	slog.Info("bank connected", "source", ebSource, "accounts", len(link.Accounts), "valid_until", link.ValidUntil)
	go s.importer.run(context.Background())
	redirectTo(w, r, "/", fmt.Sprintf("Connected %d account(s). Importing now.", len(link.Accounts)))
}

// redirectTo sends the browser to path, which shows msg at the top.
func redirectTo(w http.ResponseWriter, r *http.Request, path, msg string) {
	http.Redirect(w, r, path+"?"+url.Values{"message": {msg}}.Encode(), http.StatusSeeOther)
}

// redirectError is redirectTo for something that went wrong, shown in red.
func redirectError(w http.ResponseWriter, r *http.Request, path, msg string) {
	http.Redirect(w, r, path+"?"+url.Values{"message": {msg}, "kind": {"error"}}.Encode(), http.StatusSeeOther)
}

// pageData adds what every page needs: which page it is and how many transactions
// are left to categorize, for the menu, and any message.
func (a *app) pageData(r *http.Request, page string, data map[string]any) map[string]any {
	data["Page"] = page
	data["Message"] = r.URL.Query().Get("message")
	data["MessageError"] = r.URL.Query().Get("kind") == "error"
	n, err := a.db.countUncategorized()
	if err != nil {
		slog.Error("count uncategorized", "err", err)
	}
	data["UncategorizedCount"] = n
	return data
}

func isHTTPS(r *http.Request) bool {
	return r.Header.Get("X-Forwarded-Proto") == "https" || r.TLS != nil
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
