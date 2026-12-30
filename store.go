package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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

	// Accounts, so they can have aliases. key is "SOURCE:ID", with the account's ID at the bank.
	`CREATE TABLE accounts (
		key TEXT PRIMARY KEY,
		source TEXT NOT NULL,
		name TEXT NOT NULL,          -- the bank's name for it, updated on each import
		alias TEXT NOT NULL DEFAULT '' -- ours, shown instead of name when set
	)`,
	`ALTER TABLE transactions ADD COLUMN account_key TEXT NOT NULL DEFAULT ''`,
	// Transactions imported so far have source_id "ACCOUNT_ID/TRANSACTION_ID".
	`UPDATE transactions SET account_key = source || ':' || substr(source_id, 1, instr(source_id, '/') - 1)`,
	`INSERT INTO accounts (key, source, name) SELECT account_key, source, max(account) FROM transactions GROUP BY account_key`,

	`CREATE TABLE categories (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE COLLATE NOCASE)`,
	// Deleting a category leaves its transactions uncategorized.
	`ALTER TABLE transactions ADD COLUMN category_id INTEGER REFERENCES categories (id) ON DELETE SET NULL`,
	`CREATE INDEX transactions_category ON transactions (category_id)`,

	// Merchants whose transactions are always different, like Amazon: they get no
	// suggestions, and teach none. Matched anywhere in the name, ignoring case.
	`CREATE TABLE skip_rules (id INTEGER PRIMARY KEY, pattern TEXT NOT NULL UNIQUE COLLATE NOCASE)`,

	`ALTER TABLE categories ADD COLUMN description TEXT NOT NULL DEFAULT ''`, // what goes in it, in your words
	// Costs that come every month whatever you do, like rent: summaries show them apart.
	`ALTER TABLE categories ADD COLUMN fixed_cost INTEGER NOT NULL DEFAULT 0`,
	// The bank's date, kept when you change a transaction's date. NULL if unchanged.
	`ALTER TABLE transactions ADD COLUMN bank_date TEXT`,
	// The opposite of skip_rules: transactions matching pattern always get category_id
	// suggested, before anything learned and even if a skip rule matches too.
	`CREATE TABLE suggest_rules (
		id INTEGER PRIMARY KEY,
		pattern TEXT NOT NULL UNIQUE COLLATE NOCASE,
		category_id INTEGER NOT NULL REFERENCES categories (id) ON DELETE CASCADE
	)`,
	// When an import found the bank no longer lists it, such as a duplicate. NULL if listed.
	`ALTER TABLE transactions ADD COLUMN removed_upstream TEXT`,
}

type store struct{ *sql.DB }

type transaction struct {
	ID                        int64 // ours; zero until saved
	Source, SourceID, Account string
	AccountKey                string // "SOURCE:ID", see the accounts table
	Date                      time.Time
	AmountMinor               int64
	Currency, Description     string
	Payee                     string
	CategoryID                int64 // zero when uncategorized
	CategoryName              string
	BankDate                  time.Time // the bank's date if you changed Date, else zero
	RemovedUpstream           bool      // the bank no longer lists it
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
// It also records t's account, keeping the bank's latest name for it.
func (s *store) addTransaction(t transaction) (bool, error) {
	if t.AccountKey == "" {
		return false, fmt.Errorf("transaction %s/%s has no account key", t.Source, t.SourceID)
	}
	if _, err := s.Exec(`INSERT INTO accounts (key, source, name) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET name = excluded.name`, t.AccountKey, t.Source, t.Account); err != nil {
		return false, err
	}
	res, err := s.Exec(`INSERT INTO transactions (source, source_id, account, account_key, date, amount_minor, currency, description, payee)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (source, source_id) DO NOTHING`,
		t.Source, t.SourceID, t.Account, t.AccountKey, t.Date.Format(time.DateOnly), t.AmountMinor, t.Currency, t.Description, t.Payee)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// listTransactions returns the newest transactions first. Account is the alias when
// there is one.
func (s *store) listTransactions(limit int, uncategorizedOnly bool) ([]transaction, error) {
	return s.listTransactionsFrom(0, limit, uncategorizedOnly)
}

// listTransactionsFrom is listTransactions after skipping the newest offset.
func (s *store) listTransactionsFrom(offset, limit int, uncategorizedOnly bool) ([]transaction, error) {
	return s.queryTransactions("WHERE NOT ? OR t.category_id IS NULL", offset, limit, uncategorizedOnly)
}

// queryTransactions returns the newest transactions matching where, over transactions t
// and categories c, after skipping offset, at most limit (-1 for all).
func (s *store) queryTransactions(where string, offset, limit int, args ...any) ([]transaction, error) {
	rows, err := s.Query(`SELECT t.id, t.source, t.source_id, coalesce(nullif(a.alias, ''), a.name, t.account),
			t.account_key, t.date, t.amount_minor, t.currency, t.description, t.payee,
			coalesce(t.category_id, 0), coalesce(c.name, ''), coalesce(t.bank_date, ''),
			t.removed_upstream IS NOT NULL
		FROM transactions t
		LEFT JOIN accounts a ON a.key = t.account_key
		LEFT JOIN categories c ON c.id = t.category_id
		`+where+`
		ORDER BY t.date DESC, t.id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []transaction
	for rows.Next() {
		var t transaction
		var date, bankDate string
		if err := rows.Scan(&t.ID, &t.Source, &t.SourceID, &t.Account, &t.AccountKey, &date, &t.AmountMinor,
			&t.Currency, &t.Description, &t.Payee, &t.CategoryID, &t.CategoryName, &bankDate,
			&t.RemovedUpstream); err != nil {
			return nil, err
		}
		if t.Date, err = time.Parse(time.DateOnly, date); err != nil {
			return nil, err
		}
		if bankDate != "" {
			if t.BankDate, err = time.Parse(time.DateOnly, bankDate); err != nil {
				return nil, err
			}
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

type account struct {
	Key, Source, Name, Alias string
}

func (s *store) accounts() ([]account, error) {
	rows, err := s.Query(`SELECT key, source, name, alias FROM accounts ORDER BY source, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []account
	for rows.Next() {
		var a account
		if err := rows.Scan(&a.Key, &a.Source, &a.Name, &a.Alias); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

// setAlias names an account. An empty alias goes back to the bank's name.
func (s *store) setAlias(key, alias string) error {
	_, err := s.Exec(`UPDATE accounts SET alias = ? WHERE key = ?`, strings.TrimSpace(alias), key)
	return err
}

type category struct {
	ID          int64
	Name        string
	Description string
	FixedCost   bool
	Count       int // transactions in it
}

func (s *store) categories() ([]category, error) {
	rows, err := s.Query(`SELECT c.id, c.name, c.description, c.fixed_cost, count(t.id) FROM categories c
		LEFT JOIN transactions t ON t.category_id = c.id GROUP BY c.id ORDER BY c.name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []category
	for rows.Next() {
		var c category
		if err := rows.Scan(&c.ID, &c.Name, &c.Description, &c.FixedCost, &c.Count); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

var errDuplicateCategory = errors.New("there is already a category with that name")

func (s *store) addCategory(name, description string, fixedCost bool) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("a category needs a name")
	}
	_, err := s.Exec(`INSERT INTO categories (name, description, fixed_cost) VALUES (?, ?, ?)`, name, strings.TrimSpace(description), fixedCost)
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return errDuplicateCategory
	}
	return err
}

func (s *store) updateCategory(id int64, name, description string, fixedCost bool) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("a category needs a name")
	}
	_, err := s.Exec(`UPDATE categories SET name = ?, description = ?, fixed_cost = ? WHERE id = ?`,
		name, strings.TrimSpace(description), fixedCost, id)
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return errDuplicateCategory
	}
	return err
}

// deleteCategory removes a category. Its transactions become uncategorized.
func (s *store) deleteCategory(id int64) error {
	_, err := s.Exec(`DELETE FROM categories WHERE id = ?`, id)
	return err
}

// setCategory puts a transaction in a category. Zero means uncategorized.
// setDate changes a transaction's date, keeping the bank's. Setting it back to the
// bank's date forgets that it was changed. Imports never change saved transactions,
// so the new date stays.
func (s *store) setDate(transactionID int64, date time.Time) error {
	d := date.Format(time.DateOnly)
	// In SQLite, every expression in SET sees the row as it was before the update.
	res, err := s.Exec(`UPDATE transactions SET date = ?,
			bank_date = CASE WHEN coalesce(bank_date, date) = ? THEN NULL ELSE coalesce(bank_date, date) END
		WHERE id = ?`, d, d, transactionID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("no transaction %d", transactionID)
	}
	return nil
}

func (s *store) setCategory(transactionID, categoryID int64) error {
	var cat any
	if categoryID != 0 {
		cat = categoryID
	}
	res, err := s.Exec(`UPDATE transactions SET category_id = ? WHERE id = ?`, cat, transactionID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("no transaction %d", transactionID)
	}
	return nil
}

type skipRule struct {
	ID      int64
	Pattern string
}

func (s *store) skipRules() ([]skipRule, error) {
	rows, err := s.Query(`SELECT id, pattern FROM skip_rules ORDER BY pattern COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []skipRule
	for rows.Next() {
		var r skipRule
		if err := rows.Scan(&r.ID, &r.Pattern); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

var errDuplicateRule = errors.New("that merchant is already on the list")

func (s *store) addSkipRule(pattern string) error {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return errors.New("type part of the merchant's name")
	}
	_, err := s.Exec(`INSERT INTO skip_rules (pattern) VALUES (?)`, pattern)
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return errDuplicateRule
	}
	return err
}

func (s *store) deleteSkipRule(id int64) error {
	_, err := s.Exec(`DELETE FROM skip_rules WHERE id = ?`, id)
	return err
}

type suggestRule struct {
	ID           int64
	Pattern      string
	CategoryID   int64
	CategoryName string
}

func (s *store) suggestRules() ([]suggestRule, error) {
	rows, err := s.Query(`SELECT r.id, r.pattern, r.category_id, c.name FROM suggest_rules r
		JOIN categories c ON c.id = r.category_id ORDER BY r.pattern COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []suggestRule
	for rows.Next() {
		var r suggestRule
		if err := rows.Scan(&r.ID, &r.Pattern, &r.CategoryID, &r.CategoryName); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

func (s *store) addSuggestRule(pattern string, categoryID int64) error {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return errors.New("type part of the merchant's name")
	}
	_, err := s.Exec(`INSERT INTO suggest_rules (pattern, category_id) VALUES (?, ?)`, pattern, categoryID)
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return errDuplicateRule
	}
	if err != nil && strings.Contains(err.Error(), "FOREIGN KEY") {
		return errors.New("pick a category")
	}
	return err
}

func (s *store) deleteSuggestRule(id int64) error {
	_, err := s.Exec(`DELETE FROM suggest_rules WHERE id = ?`, id)
	return err
}

func (s *store) countUncategorized() (int, error) {
	var n int
	err := s.QueryRow(`SELECT count(*) FROM transactions WHERE category_id IS NULL`).Scan(&n)
	return n, err
}
