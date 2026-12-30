package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
)

// suggestions returns a suggestion, or the skip rule that stops one, for each
// uncategorized transaction in list, keyed by transaction ID.
func (a *app) suggestions(list []transaction) (map[int64]suggestion, map[int64]string, error) {
	all, err := a.db.listTransactions(-1, false)
	if err != nil {
		return nil, nil, err
	}
	rules, err := a.db.skipRules()
	if err != nil {
		return nil, nil, err
	}
	always, err := a.db.suggestRules()
	if err != nil {
		return nil, nil, err
	}
	s := newSuggester(all, rules, always)
	suggested, skipped := map[int64]suggestion{}, map[int64]string{}
	for _, t := range list {
		if t.CategoryID != 0 {
			continue
		}
		if sug, ok := s.suggest(t); ok {
			suggested[t.ID] = sug
		} else if rule := s.skipped(t); rule != "" {
			skipped[t.ID] = rule
		}
	}
	return suggested, skipped, nil
}

func (a *app) categorizePage(w http.ResponseWriter, r *http.Request) {
	cats, err := a.db.categories()
	if err != nil {
		slog.Error("list categories", "err", err)
		http.Error(w, "could not load categories", http.StatusInternalServerError)
		return
	}
	render(w, "categorize.html", a.pageData(r, "categorize", map[string]any{"Categories": cats}))
}

type queueItem struct {
	ID          int64       `json:"id"`
	Date        string      `json:"date"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Account     string      `json:"account"`
	Amount      string      `json:"amount"`
	MoneyIn     bool        `json:"money_in"`
	Suggestion  *suggestion `json:"suggestion,omitempty"`
	SkipRule    string      `json:"skip_rule,omitempty"` // why there is no suggestion
}

// categorizeQueue lists the uncategorized transactions, newest first, for categorize mode.
func (a *app) categorizeQueue(w http.ResponseWriter, r *http.Request) {
	list, err := a.db.listTransactions(-1, true)
	if err != nil {
		slog.Error("list transactions", "err", err)
		http.Error(w, "could not load transactions", http.StatusInternalServerError)
		return
	}
	suggested, skipped, err := a.suggestions(list)
	if err != nil {
		slog.Error("suggest categories", "err", err)
		http.Error(w, "could not load suggestions", http.StatusInternalServerError)
		return
	}
	items := []queueItem{}
	for _, t := range list {
		title := t.Payee
		if title == "" {
			title = t.Description
		}
		item := queueItem{ID: t.ID, Date: t.Date.Format("Mon 2 Jan 2006"), Title: title, Description: t.Description,
			Account: t.Account, Amount: money(t.AmountMinor, t.Currency), MoneyIn: t.AmountMinor > 0, SkipRule: skipped[t.ID]}
		if sug, ok := suggested[t.ID]; ok {
			item.Suggestion = &sug
		}
		items = append(items, item)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(items)
}

func (a *app) addSkipRule(w http.ResponseWriter, r *http.Request) {
	if err := a.db.addSkipRule(r.FormValue("pattern")); err != nil {
		if err == errDuplicateRule || err.Error() == "type part of the merchant's name" {
			redirectError(w, r, "/settings", "Not saved: "+err.Error()+".")
			return
		}
		slog.Error("add skip rule", "err", err)
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	redirectTo(w, r, "/settings", "Added. Those transactions get no suggestions now.")
}

func (a *app) deleteSkipRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = a.db.deleteSkipRule(id)
	}
	if err != nil {
		slog.Error("delete skip rule", "err", err)
		http.Error(w, "could not delete", http.StatusInternalServerError)
		return
	}
	redirectTo(w, r, "/settings", "Removed.")
}

func (a *app) addSuggestRule(w http.ResponseWriter, r *http.Request) {
	categoryID, _ := strconv.ParseInt(r.FormValue("category"), 10, 64)
	if err := a.db.addSuggestRule(r.FormValue("pattern"), categoryID); err != nil {
		if msg := err.Error(); err == errDuplicateRule || msg == "type part of the merchant's name" || msg == "pick a category" {
			redirectError(w, r, "/settings", "Not saved: "+msg+".")
			return
		}
		slog.Error("add suggest rule", "err", err)
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	redirectTo(w, r, "/settings", "Added. Those transactions always get that suggestion now.")
}

func (a *app) deleteSuggestRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = a.db.deleteSuggestRule(id)
	}
	if err != nil {
		slog.Error("delete suggest rule", "err", err)
		http.Error(w, "could not delete", http.StatusInternalServerError)
		return
	}
	redirectTo(w, r, "/settings", "Removed.")
}
