package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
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
	`ALTER TABLE transactions ADD COLUMN payee TEXT NOT NULL DEFAULT ''`, // the bank's cleaned-up name, if any
}

type store struct{ *sql.DB }

type transaction struct {
	Source, SourceID, Account string
	Date                      time.Time
	AmountMinor               int64
	Currency, Description     string
	Payee                     string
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

// timeSetting reads a time saved by setTime. It is zero if none was saved.
func (s *store) timeSetting(name string) (time.Time, error) {
	var v string
	err := s.QueryRow(`SELECT value FROM settings WHERE name = ?`, name).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, v)
}

func (s *store) setTime(name string, t time.Time) error {
	_, err := s.Exec(`INSERT INTO settings (name, value) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET value = excluded.value`, name, t.UTC().Format(time.RFC3339))
	return err
}

// getJSON reads a setting saved by setJSON into v. It reports whether there was one.
func (s *store) getJSON(name string, v any) (bool, error) {
	var b []byte
	err := s.QueryRow(`SELECT value FROM settings WHERE name = ?`, name).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, v)
}

func (s *store) setJSON(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.Exec(`INSERT INTO settings (name, value) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET value = excluded.value`, name, b)
	return err
}

// addTransaction saves t, unless it was imported before. It reports whether it was new.
func (s *store) addTransaction(t transaction) (bool, error) {
	res, err := s.Exec(`INSERT INTO transactions (source, source_id, account, date, amount_minor, currency, description, payee)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (source, source_id) DO NOTHING`,
		t.Source, t.SourceID, t.Account, t.Date.Format(time.DateOnly), t.AmountMinor, t.Currency, t.Description, t.Payee)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *store) recentTransactions(limit int) ([]transaction, error) {
	rows, err := s.Query(`SELECT source, source_id, account, date, amount_minor, currency, description, payee
		FROM transactions ORDER BY date DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []transaction
	for rows.Next() {
		var t transaction
		var date string
		if err := rows.Scan(&t.Source, &t.SourceID, &t.Account, &date, &t.AmountMinor, &t.Currency, &t.Description, &t.Payee); err != nil {
			return nil, err
		}
		if t.Date, err = time.Parse(time.DateOnly, date); err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}
