package main

import (
	"fmt"
	"time"
)

// reconcileMargin skips the first days of an import's range when looking for
// transactions the bank no longer lists: near the edge, a bank may file a transaction
// under a slightly different date than the one asked for.
const reconcileMargin = 3 * 24 * time.Hour

type stored struct {
	id                           int64
	sourceID, date, bankDate     string // bankDate is "" unless you changed the date
	amount                       int64
	currency, description, payee string
	category                     int64 // 0 if none
}

func (t stored) bankDay() string {
	if t.bankDate != "" {
		return t.bankDate
	}
	return t.date
}

// reconcile compares one account's saved transactions since from with what the bank
// listed now (listed holds their source IDs). A saved transaction the bank no longer
// lists was renumbered or withdrawn by the bank. If a listed transaction looks the same
// (amount, bank's date, description, payee), the old copy's category and changed date
// move to it; either way the old copy is removed. It returns how many were removed.
//
// It changes nothing if the bank seems to have sent an incomplete list: when it would
// remove more than half the account's transactions in the range.
func (s *store) reconcile(accountKey string, from time.Time, listed map[string]bool) (removed int, err error) {
	tx, err := s.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id, source_id, date, coalesce(bank_date, ''), amount_minor, currency, description, payee,
			coalesce(category_id, 0)
		FROM transactions WHERE account_key = ? AND coalesce(bank_date, date) >= ? ORDER BY id`,
		accountKey, from.Format(time.DateOnly))
	if err != nil {
		return 0, err
	}
	var kept, gone []stored
	for rows.Next() {
		var t stored
		if err := rows.Scan(&t.id, &t.sourceID, &t.date, &t.bankDate, &t.amount, &t.currency, &t.description, &t.payee, &t.category); err != nil {
			rows.Close()
			return 0, err
		}
		if listed[t.sourceID] {
			kept = append(kept, t)
		} else {
			gone = append(gone, t)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(gone) == 0 {
		return 0, nil
	}
	if len(gone)*2 > len(gone)+len(kept) && len(gone) > 1 {
		return 0, fmt.Errorf("the bank no longer lists %d of %d transactions since %s; left them alone in case its list was incomplete",
			len(gone), len(gone)+len(kept), from.Format(time.DateOnly))
	}
	used := map[int64]bool{}
	for _, g := range gone {
		if r, ok := replacement(g, kept, used); ok {
			used[r.id] = true
			if r.category == 0 && g.category != 0 {
				if _, err := tx.Exec(`UPDATE transactions SET category_id = ? WHERE id = ?`, g.category, r.id); err != nil {
					return 0, err
				}
			}
			if r.bankDate == "" && g.bankDate != "" {
				if _, err := tx.Exec(`UPDATE transactions SET date = ?, bank_date = ? WHERE id = ?`, g.date, g.bankDate, r.id); err != nil {
					return 0, err
				}
			}
		}
		if _, err := tx.Exec(`DELETE FROM transactions WHERE id = ?`, g.id); err != nil {
			return 0, err
		}
	}
	return len(gone), tx.Commit()
}

// replacement finds the listed transaction that looks the same as g, preferring one you
// have not categorized yet.
func replacement(g stored, kept []stored, used map[int64]bool) (stored, bool) {
	var found stored
	ok := false
	for _, k := range kept {
		if used[k.id] || k.amount != g.amount || k.currency != g.currency || k.description != g.description ||
			k.payee != g.payee || k.bankDay() != g.bankDay() {
			continue
		}
		if !ok || (found.category != 0 && k.category == 0) {
			found, ok = k, true
		}
	}
	return found, ok
}
