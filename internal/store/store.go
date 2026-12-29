// Package store owns simpaas's SQLite database.
package store

import (
	"database/sql"
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaV1 string

// migrations are applied in order. The database's user_version records how many
// have run. Once released, never edit an entry; add a new one.
var migrations = []string{schemaV1}

type Store struct {
	db   *sql.DB
	lock *os.File
}

// Open creates the data folder if needed, opens the database inside it and
// brings its tables up to date. Only one process can have it open at a time.
func Open(dataDir string) (*Store, error) {
	// Owner-only: this folder will also hold secrets.
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data folder: %w", err)
	}
	lock, err := lockFolder(dataDir)
	if err != nil {
		return nil, err
	}
	db, err := openDB(dataDir)
	if err != nil {
		lock.Close()
		return nil, err
	}
	return &Store{db: db, lock: lock}, nil
}

func (s *Store) Close() error {
	err := s.db.Close()
	// Unlock explicitly: a child process that is just starting may briefly hold
	// a copy of the file, which would keep the lock after closing ours.
	syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN)
	s.lock.Close()
	return err
}

// lockFolder stops a second simpaas from using the same data folder, where it
// would treat the first one's running job as interrupted. The system releases
// the lock when the process ends, even after a crash.
func lockFolder(dataDir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dataDir, "simpaas.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock data folder %s (is simpaas already running?): %w", dataDir, err)
	}
	return f, nil
}

func openDB(dataDir string) (*sql.DB, error) {
	path, err := filepath.Abs(filepath.Join(dataDir, "simpaas.db"))
	if err != nil {
		return nil, fmt.Errorf("locate database: %w", err)
	}

	dsn := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{
		"_pragma": {"busy_timeout(5000)", "foreign_keys(1)", "journal_mode(WAL)"},
	}.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// SQLite allows one writer at a time, and this platform is not busy enough
	// to need parallel reads.
	db.SetMaxOpenConns(1)

	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read database version: %w", err)
	}
	if version > len(migrations) {
		return fmt.Errorf("database version %d is newer than this binary supports (%d)", version, len(migrations))
	}
	for ; version < len(migrations); version++ {
		if err := applyMigration(db, version+1, migrations[version]); err != nil {
			return fmt.Errorf("migrate database to version %d: %w", version+1, err)
		}
	}
	return nil
}

// applyMigration changes the tables and the version together, so a crash can't
// leave a half-applied migration.
func applyMigration(db *sql.DB, version int, statements string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(statements); err != nil {
		return err
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		return err
	}
	return tx.Commit()
}
