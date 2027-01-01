package main

import (
	"database/sql"
	"log/slog"
	"net/http"
	"time"
)

// transferCategory is a category whose name contains "transfer", with its net for a
// month in each currency it had transactions in. Money moved between your own accounts
// should come back to zero.
type transferCategory struct {
	ID   int64
	Name string
	Nets []categoryNet // empty: no transactions that month
}

type categoryNet struct {
	Currency string
	Count    int
	Net      int64
}

// Zero reports whether every currency nets to zero.
func (c transferCategory) Zero() bool {
	for _, n := range c.Nets {
		if n.Net != 0 {
			return false
		}
	}
	return true
}

// transfers returns every transfer category with its nets from from to to, inclusive.
func (s *store) transfers(from, to time.Time) ([]transferCategory, error) {
	rows, err := s.Query(`SELECT c.id, c.name, t.currency, count(t.id), coalesce(sum(t.amount_minor), 0)
		FROM categories c
		LEFT JOIN transactions t ON t.category_id = c.id AND t.date >= ? AND t.date <= ?
		WHERE instr(lower(c.name), 'transfer') > 0
		GROUP BY c.id, t.currency
		ORDER BY c.name COLLATE NOCASE, t.currency`,
		from.Format(time.DateOnly), to.Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []transferCategory
	for rows.Next() {
		var id int64
		var name string
		var cur sql.NullString
		var n categoryNet
		if err := rows.Scan(&id, &name, &cur, &n.Count, &n.Net); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != id {
			out = append(out, transferCategory{ID: id, Name: name})
		}
		if cur.Valid { // NULL: the category had no transactions
			n.Currency = cur.String
			last := &out[len(out)-1]
			last.Nets = append(last.Nets, n)
		}
	}
	return out, rows.Err()
}

func (a *app) balancePage(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if s := r.URL.Query().Get("month"); s != "" {
		m, err := time.Parse("2006-01", s)
		if err != nil {
			http.Error(w, "months must look like 2026-12", http.StatusBadRequest)
			return
		}
		month = m
	}
	end := month.AddDate(0, 1, -1)
	transfers, err := a.db.transfers(month, end)
	if err != nil {
		slog.Error("balance transfers", "err", err)
		http.Error(w, "could not load transactions", http.StatusInternalServerError)
		return
	}
	transfersZero := true
	for _, c := range transfers {
		transfersZero = transfersZero && c.Zero()
	}
	render(w, "balance.html", a.pageData(r, "balance", map[string]any{
		"Month":         month,
		"From":          month.Format(time.DateOnly),
		"To":            end.Format(time.DateOnly),
		"Prev":          month.AddDate(0, -1, 0).Format("2006-01"),
		"Next":          month.AddDate(0, 1, 0).Format("2006-01"),
		"Transfers":     transfers,
		"TransfersZero": transfersZero,
	}))
}
