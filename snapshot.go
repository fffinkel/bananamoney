package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
)

// snapshot writes a consistent copy of the database at dbPath to out, for backups. It
// is safe while the app is running: SQLite copies one point in time. It never changes
// the database, not even to update it to a newer version. The copy is written under
// another name and renamed once checked, so a file named out is always complete.
func snapshot(dbPath, out string) error {
	if _, err := os.Stat(dbPath); err != nil {
		return err // never create an empty database to back up
	}
	if _, err := os.Stat(out); err == nil {
		return errors.New(out + " already exists")
	}
	partial := out + ".partial"
	os.Remove(partial) // left by an earlier attempt
	db, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(30000)")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(`VACUUM INTO ?`, partial); err != nil {
		return fmt.Errorf("copy: %w", err)
	}
	// Check the copy opens and is whole.
	cp, err := sql.Open("sqlite", partial+"?mode=ro")
	if err != nil {
		return err
	}
	defer cp.Close()
	var result string
	if err := cp.QueryRow(`PRAGMA integrity_check`).Scan(&result); err != nil {
		return fmt.Errorf("check copy: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("check copy: %s", result)
	}
	cp.Close()
	return os.Rename(partial, out)
}
