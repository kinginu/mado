// Package kbtest opens throwaway knowledge stores for tests (DESIGN §33.13).
package kbtest

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/kinginu/mado/internal/kb"
)

// User is the user the fixtures load for.
const User = "user-1"

// Open returns a store on a fresh database in t's temp dir, parsing pages with
// kb.IndexOnly (pass a real checker by setting Store.Checker).
func Open(t testing.TB) *kb.Store {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "kb.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if err := kb.Migrate(db); err != nil {
		t.Fatal(err)
	}
	return &kb.Store{DB: db, Checker: kb.IndexOnly{}}
}

// WithFixtures returns a store with the mock-up content loaded for User.
func WithFixtures(t testing.TB) *kb.Store {
	t.Helper()
	st := Open(t)
	if err := kb.LoadFixtures(context.Background(), st, User, nil); err != nil {
		t.Fatal(err)
	}
	return st
}
