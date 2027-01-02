package main

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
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
	bills, err := a.db.fixedBills(month, end)
	if err != nil {
		slog.Error("balance fixed bills", "err", err)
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
		"Bills":         bills,
		"BillsName":     fixedBillsCategory,
	}))
}

// fixedBillsCategory is the category the "Bills - fixed" rule checks. Names ignore case.
const fixedBillsCategory = "Bills - fixed"

// fixedBillsSetting holds what fixed bills should come to each month, by currency, in
// cents of money out (positive).
const fixedBillsSetting = "fixed_bills"

// fixedBills is the "Bills - fixed" rule for one month.
type fixedBills struct {
	CategoryID int64 // 0: there is no such category
	Rows       []fixedBillsRow
}

// fixedBillsRow compares one currency's spending with the number set for it.
type fixedBillsRow struct {
	Currency    string
	Count       int
	Spent       int64 // money out minus money in, as a positive number
	Expected    int64
	HasExpected bool
}

func (r fixedBillsRow) OK() bool     { return r.HasExpected && r.Spent == r.Expected }
func (r fixedBillsRow) Over() int64  { return r.Spent - r.Expected }
func (r fixedBillsRow) Under() int64 { return r.Expected - r.Spent }

// OK reports whether the category exists and every currency matches its number.
func (b fixedBills) OK() bool {
	if b.CategoryID == 0 || len(b.Rows) == 0 {
		return false
	}
	for _, r := range b.Rows {
		if !r.OK() {
			return false
		}
	}
	return true
}

func (s *store) fixedBillsExpected() (map[string]int64, error) {
	m := map[string]int64{}
	_, err := s.getJSON(fixedBillsSetting, &m)
	return m, err
}

// fixedBills returns the rule for from to to, inclusive: a row for each currency that
// had such bills or has a number set.
func (s *store) fixedBills(from, to time.Time) (fixedBills, error) {
	var b fixedBills
	err := s.QueryRow(`SELECT id FROM categories WHERE name = ?`, fixedBillsCategory).Scan(&b.CategoryID)
	if errors.Is(err, sql.ErrNoRows) {
		return b, nil
	}
	if err != nil {
		return b, err
	}
	expected, err := s.fixedBillsExpected()
	if err != nil {
		return b, err
	}
	rows, err := s.Query(`SELECT currency, count(*), sum(amount_minor) FROM transactions
		WHERE category_id = ? AND date >= ? AND date <= ? GROUP BY currency`,
		b.CategoryID, from.Format(time.DateOnly), to.Format(time.DateOnly))
	if err != nil {
		return b, err
	}
	defer rows.Close()
	byCur := map[string]*fixedBillsRow{}
	for rows.Next() {
		r := fixedBillsRow{}
		var net int64
		if err := rows.Scan(&r.Currency, &r.Count, &net); err != nil {
			return b, err
		}
		r.Spent = -net
		byCur[r.Currency] = &r
	}
	if err := rows.Err(); err != nil {
		return b, err
	}
	for cur, want := range expected {
		if byCur[cur] == nil {
			byCur[cur] = &fixedBillsRow{Currency: cur}
		}
		byCur[cur].Expected, byCur[cur].HasExpected = want, true
	}
	for _, r := range byCur {
		b.Rows = append(b.Rows, *r)
	}
	slices.SortFunc(b.Rows, func(x, y fixedBillsRow) int { return strings.Compare(x.Currency, y.Currency) })
	return b, nil
}

// currencies returns every currency with transactions.
func (s *store) currencies() ([]string, error) {
	rows, err := s.Query(`SELECT DISTINCT currency FROM transactions ORDER BY currency`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// saveFixedBills saves the Settings form's "bills:CUR" fields. An empty one unsets it.
func (a *app) saveFixedBills(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	expected, err := a.db.fixedBillsExpected()
	if err != nil {
		slog.Error("read fixed bills", "err", err)
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	for field, values := range r.PostForm {
		cur, ok := strings.CutPrefix(field, "bills:")
		if !ok || len(values) != 1 {
			continue
		}
		s := strings.ReplaceAll(strings.TrimSpace(values[0]), ",", "")
		if s == "" {
			delete(expected, cur)
			continue
		}
		n, err := parseMinor(s)
		if err != nil || n < 0 {
			redirectError(w, r, "/settings", "Fixed bills must be amounts like 1200.00.")
			return
		}
		expected[cur] = n
	}
	if err := a.db.setJSON(fixedBillsSetting, expected); err != nil {
		slog.Error("save fixed bills", "err", err)
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	redirectTo(w, r, "/settings", "Saved.")
}

// fixedBillsInputs lists the currencies to ask a number for on Settings, with the
// number set for each, as typed (e.g. "1200.00"), or "".
func (a *app) fixedBillsInputs() ([][2]string, error) {
	curs, err := a.db.currencies()
	if err != nil {
		return nil, err
	}
	expected, err := a.db.fixedBillsExpected()
	if err != nil {
		return nil, err
	}
	for cur := range expected {
		if !slices.Contains(curs, cur) {
			curs = append(curs, cur)
		}
	}
	slices.Sort(curs)
	var out [][2]string
	for _, cur := range curs {
		v := ""
		if n, ok := expected[cur]; ok {
			v = fmt.Sprintf("%d.%02d", n/100, n%100)
		}
		out = append(out, [2]string{cur, v})
	}
	return out, nil
}
