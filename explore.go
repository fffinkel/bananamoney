package main

import (
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// filter picks transactions on the Explore page. Empty fields match everything.
type filter struct {
	// A transaction matches if its category is one of these (0 is "no category") or
	// its category's name contains NameHas. With neither set, any category matches.
	CategoryIDs []int64
	NameHas     string
	From, To    time.Time // inclusive
	Direction   string    // "", "out" (money out) or "in" (money in)
}

// total sums what a filter matched, in one currency.
type total struct {
	Currency     string
	Count        int
	In, Out, Net int64 // Out is negative
}

// categoryTotals is the net of each category a filter matched, in one currency.
type categoryTotals struct {
	Currency   string
	Categories []categoryTotal
}

type categoryTotal struct {
	Name  string // "" is "no category"
	Count int
	Net   int64 // negative when more went out than came in
}

// where returns the SQL condition for f, over transactions t joined with categories c.
func (f filter) where() (string, []any) {
	conds := []string{"1"}
	var args []any
	var anyOf []string
	if len(f.CategoryIDs) > 0 {
		var ids []string
		for _, id := range f.CategoryIDs {
			if id == 0 {
				anyOf = append(anyOf, "t.category_id IS NULL")
				continue
			}
			ids = append(ids, "?")
			args = append(args, id)
		}
		if len(ids) > 0 {
			anyOf = append(anyOf, "t.category_id IN ("+strings.Join(ids, ",")+")")
		}
	}
	if f.NameHas != "" {
		anyOf = append(anyOf, "instr(lower(c.name), lower(?)) > 0")
		args = append(args, f.NameHas)
	}
	if len(anyOf) > 0 {
		conds = append(conds, "("+strings.Join(anyOf, " OR ")+")")
	}
	if !f.From.IsZero() {
		conds = append(conds, "t.date >= ?")
		args = append(args, f.From.Format(time.DateOnly))
	}
	if !f.To.IsZero() {
		conds = append(conds, "t.date <= ?")
		args = append(args, f.To.Format(time.DateOnly))
	}
	switch f.Direction {
	case "out":
		conds = append(conds, "t.amount_minor < 0")
	case "in":
		conds = append(conds, "t.amount_minor > 0")
	}
	return strings.Join(conds, " AND "), args
}

// explore returns the newest matching transactions, at most limit, and the totals of
// all of them, by currency.
func (s *store) explore(f filter, limit int) ([]transaction, []total, error) {
	where, args := f.where()
	rows, err := s.Query(`SELECT t.currency, count(*),
			coalesce(sum(CASE WHEN t.amount_minor > 0 THEN t.amount_minor END), 0),
			coalesce(sum(CASE WHEN t.amount_minor < 0 THEN t.amount_minor END), 0),
			coalesce(sum(t.amount_minor), 0)
		FROM transactions t LEFT JOIN categories c ON c.id = t.category_id
		WHERE `+where+` GROUP BY t.currency ORDER BY t.currency`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var totals []total
	for rows.Next() {
		var t total
		if err := rows.Scan(&t.Currency, &t.Count, &t.In, &t.Out, &t.Net); err != nil {
			return nil, nil, err
		}
		totals = append(totals, t)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	list, err := s.queryTransactions("WHERE "+where, 0, limit, args...)
	return list, totals, err
}

// byCategory returns the net of each category with matching transactions, by currency.
// Each currency's categories come biggest spend first.
func (s *store) byCategory(f filter) ([]categoryTotals, error) {
	where, args := f.where()
	rows, err := s.Query(`SELECT t.currency, coalesce(c.name, ''), count(*), sum(t.amount_minor)
		FROM transactions t LEFT JOIN categories c ON c.id = t.category_id
		WHERE `+where+` GROUP BY t.currency, t.category_id
		ORDER BY t.currency, sum(t.amount_minor), c.name COLLATE NOCASE`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []categoryTotals
	for rows.Next() {
		var cur string
		var ct categoryTotal
		if err := rows.Scan(&cur, &ct.Name, &ct.Count, &ct.Net); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Currency != cur {
			out = append(out, categoryTotals{Currency: cur})
		}
		last := &out[len(out)-1]
		last.Categories = append(last.Categories, ct)
	}
	return out, rows.Err()
}

// exploreLimit is how many transactions the page lists. The totals count all of them.
const exploreLimit = 1000

func parseFilter(q url.Values) (filter, []string) {
	var f filter
	var problems []string
	for _, s := range q["category"] {
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil || id < 0 {
			problems = append(problems, "unknown category")
			continue
		}
		f.CategoryIDs = append(f.CategoryIDs, id)
	}
	f.NameHas = strings.TrimSpace(q.Get("name"))
	for _, d := range []struct {
		field string
		to    *time.Time
	}{{"from", &f.From}, {"to", &f.To}} {
		if s := q.Get(d.field); s != "" {
			t, err := time.Parse(time.DateOnly, s)
			if err != nil {
				problems = append(problems, "dates must look like 2026-12-31")
				continue
			}
			*d.to = t
		}
	}
	switch dir := q.Get("direction"); dir {
	case "", "out", "in":
		f.Direction = dir
	default:
		problems = append(problems, "unknown direction")
	}
	return f, problems
}

func (a *app) explorePage(w http.ResponseWriter, r *http.Request) {
	f, problems := parseFilter(r.URL.Query())
	if len(problems) > 0 {
		http.Error(w, strings.Join(problems, "; "), http.StatusBadRequest)
		return
	}
	list, totals, err := a.db.explore(f, exploreLimit)
	if err != nil {
		slog.Error("explore", "err", err)
		http.Error(w, "could not load transactions", http.StatusInternalServerError)
		return
	}
	byCat, err := a.db.byCategory(f)
	if err != nil {
		slog.Error("explore by category", "err", err)
		http.Error(w, "could not load transactions", http.StatusInternalServerError)
		return
	}
	cats, err := a.db.categories()
	if err != nil {
		slog.Error("list categories", "err", err)
		http.Error(w, "could not load categories", http.StatusInternalServerError)
		return
	}
	picked := map[int64]bool{}
	for _, id := range f.CategoryIDs {
		picked[id] = true
	}
	count := 0
	for _, t := range totals {
		count += t.Count
	}
	now := time.Now()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	render(w, "explore.html", a.pageData(r, "explore", map[string]any{
		"Filter":       f,
		"Picked":       picked,
		"Categories":   cats,
		"Transactions": list,
		"Totals":       totals,
		"ByCategory":   byCat,
		"Count":        count,
		"Truncated":    count > len(list),
		// Shortcuts for the date fields.
		"ThisMonth":    month.Format(time.DateOnly),
		"LastMonth":    month.AddDate(0, -1, 0).Format(time.DateOnly),
		"LastMonthEnd": month.AddDate(0, 0, -1).Format(time.DateOnly),
		"ThisYear":     time.Date(now.Year(), 1, 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly),
	}))
}
