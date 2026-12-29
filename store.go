package main

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

// Each entry runs once, in order. Only ever append to this list.
var migrations = []string{
	`CREATE TABLE settings (name TEXT PRIMARY KEY, value BLOB NOT NULL)`,
	`CREATE TABLE transactions (
		id INTEGER PRIMARY KEY,
		source TEXT NOT NULL,        -- where it came from, e.g. "teller"
		source_id TEXT NOT NULL,     -- its ID there, so imports don't duplicate it
		account TEXT NOT NULL,
		date TEXT NOT NULL,          -- YYYY-MM-DD
		amount_minor INTEGER NOT NULL, -- in cents; negative is money out
		currency TEXT NOT NULL,      -- e.g. USD, EUR
		description TEXT NOT NULL,
		UNIQUE (source, source_id)
	)`,
	`CREATE INDEX transactions_date ON transactions (date)`,
}

type store struct{ *sql.DB }

type transaction struct {
	Source, SourceID, Account string
	Date                      time.Time
	AmountMinor               int64
	Currency, Description     string
}

func openStore(path string) (*store, error) {
	// One connection: SQLite allows one writer, and this app is small.
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &store{db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *store) migrate() error {
	var version int
	if err := s.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// sessionKey signs login cookies. It is made once and kept, so logins survive restarts.
func (s *store) sessionKey() ([]byte, error) {
	var key []byte
	err := s.QueryRow(`SELECT value FROM settings WHERE name = 'session_key'`).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		key = make([]byte, 32)
		rand.Read(key)
		_, err = s.Exec(`INSERT INTO settings (name, value) VALUES ('session_key', ?)`, key)
	}
	return key, err
}

// addTransaction saves t, unless it was imported before. It reports whether it was new.
func (s *store) addTransaction(t transaction) (bool, error) {
	res, err := s.Exec(`INSERT INTO transactions (source, source_id, account, date, amount_minor, currency, description)
		VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (source, source_id) DO NOTHING`,
		t.Source, t.SourceID, t.Account, t.Date.Format(time.DateOnly), t.AmountMinor, t.Currency, t.Description)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *store) recentTransactions(limit int) ([]transaction, error) {
	rows, err := s.Query(`SELECT source, source_id, account, date, amount_minor, currency, description
		FROM transactions ORDER BY date DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []transaction
	for rows.Next() {
		var t transaction
		var date string
		if err := rows.Scan(&t.Source, &t.SourceID, &t.Account, &date, &t.AmountMinor, &t.Currency, &t.Description); err != nil {
			return nil, err
		}
		if t.Date, err = time.Parse(time.DateOnly, date); err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}
