package main

import (
	"fmt"
	"time"
)

// reconcileMargin skips the first days of an import's range when looking for
// transactions the bank no longer lists: near the edge, a bank may file a transaction
// under a slightly different date than the one asked for.
const reconcileMargin = 3 * 24 * time.Hour

// reconcile compares one account's saved transactions since from with what the bank
// listed now (listed holds their source IDs). A saved transaction the bank no longer
// lists, such as one it renumbered, is marked "removed upstream" for you to look at and
// delete; nothing is deleted here. A marked one the bank lists again loses its mark.
// It returns how many it newly marked.
//
// It marks nothing if the bank seems to have sent an incomplete list: when more than
// half the account's transactions in the range would be marked.
func (s *store) reconcile(accountKey string, from time.Time, listed map[string]bool, now time.Time) (marked int, err error) {
	tx, err := s.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id, source_id, removed_upstream IS NOT NULL FROM transactions
		WHERE account_key = ? AND coalesce(bank_date, date) >= ?`, accountKey, from.Format(time.DateOnly))
	if err != nil {
		return 0, err
	}
	var gone, back []int64
	total := 0
	for rows.Next() {
		var id int64
		var sourceID string
		var isMarked bool
		if err := rows.Scan(&id, &sourceID, &isMarked); err != nil {
			rows.Close()
			return 0, err
		}
		total++
		switch {
		case !listed[sourceID] && !isMarked:
			gone = append(gone, id)
		case listed[sourceID] && isMarked:
			back = append(back, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range back {
		if _, err := tx.Exec(`UPDATE transactions SET removed_upstream = NULL WHERE id = ?`, id); err != nil {
			return 0, err
		}
	}
	if len(gone) > 1 && len(gone)*2 > total {
		if err := tx.Commit(); err != nil {
			return 0, err
		}
		return 0, fmt.Errorf("the bank no longer lists %d of %d transactions since %s; left them unmarked in case its list was incomplete",
			len(gone), total, from.Format(time.DateOnly))
	}
	for _, id := range gone {
		if _, err := tx.Exec(`UPDATE transactions SET removed_upstream = ? WHERE id = ?`, now.Format(time.DateOnly), id); err != nil {
			return 0, err
		}
	}
	return len(gone), tx.Commit()
}

// deleteRemoved deletes a transaction marked "removed upstream". Others cannot be
// deleted: the next import would bring them back.
func (s *store) deleteRemoved(id int64) error {
	res, err := s.Exec(`DELETE FROM transactions WHERE id = ? AND removed_upstream IS NOT NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("transaction %d is not marked removed upstream", id)
	}
	return nil
}

func (s *store) countRemoved() (int, error) {
	var n int
	err := s.QueryRow(`SELECT count(*) FROM transactions WHERE removed_upstream IS NOT NULL`).Scan(&n)
	return n, err
}
