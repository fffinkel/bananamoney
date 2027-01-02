package main

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// setCategory puts one transaction in a category. The page calls it with fetch, so
// it answers 204; without JavaScript, the form posts and comes back to the list.
func (a *app) setCategory(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad transaction", http.StatusBadRequest)
		return
	}
	cat, err := strconv.ParseInt(cmpOr(r.FormValue("category"), "0"), 10, 64)
	if err != nil {
		http.Error(w, "bad category", http.StatusBadRequest)
		return
	}
	if err := a.db.setCategory(id, cat); err != nil {
		slog.Error("set category", "transaction", id, "err", err)
		http.Error(w, "could not save the category", http.StatusInternalServerError)
		return
	}
	saved(w, r)
}

// saved answers a change saved from a page: nothing for the page's own script, or the
// page in "back" otherwise.
func saved(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	back := r.FormValue("back")
	// Only pages of this app, never another site.
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || strings.HasPrefix(back, "/\\") {
		back = "/"
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// deleteTransaction deletes one the bank no longer lists.
func (a *app) deleteTransaction(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad transaction", http.StatusBadRequest)
		return
	}
	if err := a.db.deleteRemoved(id); err != nil {
		slog.Error("delete transaction", "transaction", id, "err", err)
		http.Error(w, "only transactions removed upstream can be deleted", http.StatusBadRequest)
		return
	}
	slog.Info("deleted a transaction removed upstream", "transaction", id)
	saved(w, r)
}

func (a *app) setDate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad transaction", http.StatusBadRequest)
		return
	}
	date, err := time.Parse(time.DateOnly, r.FormValue("date"))
	if err != nil {
		http.Error(w, "the date must look like 2026-12-31", http.StatusBadRequest)
		return
	}
	if err := a.db.setDate(id, date); err != nil {
		slog.Error("set date", "transaction", id, "err", err)
		http.Error(w, "could not save the date", http.StatusInternalServerError)
		return
	}
	saved(w, r)
}

func (a *app) settingsPage(w http.ResponseWriter, r *http.Request) {
	accts, err := a.db.accounts()
	if err != nil {
		slog.Error("list accounts", "err", err)
		http.Error(w, "could not load accounts", http.StatusInternalServerError)
		return
	}
	labels := map[string]string{}
	for _, s := range a.sources {
		labels[s.importer.name] = s.Label
	}
	rules, err := a.db.skipRules()
	if err != nil {
		slog.Error("list skip rules", "err", err)
		http.Error(w, "could not load settings", http.StatusInternalServerError)
		return
	}
	always, err := a.db.suggestRules()
	if err != nil {
		slog.Error("list suggest rules", "err", err)
		http.Error(w, "could not load settings", http.StatusInternalServerError)
		return
	}
	cats, err := a.db.categories()
	if err != nil {
		slog.Error("list categories", "err", err)
		http.Error(w, "could not load settings", http.StatusInternalServerError)
		return
	}
	bills, err := a.fixedBillsInputs()
	if err != nil {
		slog.Error("list fixed bills", "err", err)
		http.Error(w, "could not load settings", http.StatusInternalServerError)
		return
	}
	render(w, "settings.html", a.pageData(r, "settings", map[string]any{"Accounts": accts, "Labels": labels,
		"SkipRules": rules, "SuggestRules": always, "Categories": cats, "FixedBills": bills, "BillsName": fixedBillsCategory}))
}

// saveAliases saves every alias on the form: fields named "alias:KEY".
func (a *app) saveAliases(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	for field, values := range r.PostForm {
		key, ok := strings.CutPrefix(field, "alias:")
		if !ok || len(values) != 1 {
			continue
		}
		if err := a.db.setAlias(key, values[0]); err != nil {
			slog.Error("set alias", "account", key, "err", err)
			http.Error(w, "could not save the aliases", http.StatusInternalServerError)
			return
		}
	}
	redirectTo(w, r, "/settings", "Saved.")
}

func (a *app) categoriesPage(w http.ResponseWriter, r *http.Request) {
	cats, err := a.db.categories()
	if err != nil {
		slog.Error("list categories", "err", err)
		http.Error(w, "could not load categories", http.StatusInternalServerError)
		return
	}
	render(w, "categories.html", a.pageData(r, "categories", map[string]any{"Categories": cats}))
}

func (a *app) addCategory(w http.ResponseWriter, r *http.Request) {
	a.categoryChange(w, r, a.db.addCategory(r.FormValue("name"), r.FormValue("description"), r.FormValue("fixed_cost") == "on"), "Added.")
}

func (a *app) updateCategory(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = a.db.updateCategory(id, r.FormValue("name"), r.FormValue("description"), r.FormValue("fixed_cost") == "on")
	}
	a.categoryChange(w, r, err, "Saved.")
}

func (a *app) deleteCategory(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = a.db.deleteCategory(id)
	}
	a.categoryChange(w, r, err, "Deleted. Its transactions are uncategorized again.")
}

// categoryChange goes back to the categories page, saying what happened.
func (a *app) categoryChange(w http.ResponseWriter, r *http.Request, err error, done string) {
	switch {
	case err == nil:
		redirectTo(w, r, "/categories", done)
	case errors.Is(err, errDuplicateCategory), strings.HasPrefix(err.Error(), "a category needs"):
		redirectError(w, r, "/categories", "Not saved: "+err.Error()+".")
	default:
		slog.Error("change category", "err", err)
		http.Error(w, "could not save the category", http.StatusInternalServerError)
	}
}

func cmpOr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
