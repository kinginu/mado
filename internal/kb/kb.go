// Package kb is mado's knowledge base (DESIGN §33): items, maps with their placements,
// pages written in a fixed HTML vocabulary with section versions, provenance, per-user
// marks, and the access labels that decide what a model may read.
package kb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Error is a validation or lookup failure whose text is meant for the model and the
// user as is.
type Error string

func (e Error) Error() string { return string(e) }

func errorf(format string, a ...any) Error { return Error(fmt.Sprintf(format, a...)) }

// ErrNotFound: no such row for this user. Errors naming the row match it with errors.Is.
var ErrNotFound = errors.New("not found")

// ErrExists: the id or path is taken.
var ErrExists = errors.New("already exists")

type wrapped struct {
	msg  string
	kind error
}

func (e wrapped) Error() string   { return e.msg }
func (e wrapped) Is(t error) bool { return t == e.kind }

func notFoundf(format string, a ...any) error {
	return wrapped{fmt.Sprintf(format, a...), ErrNotFound}
}

func existsf(format string, a ...any) error { return wrapped{fmt.Sprintf(format, a...), ErrExists} }

// StaleError: a patch named a section version that is no longer current. Current maps
// each stale section id to its current version ("" key: the page version).
type StaleError struct{ Current map[string]int64 }

func (e *StaleError) Error() string {
	var b strings.Builder
	b.WriteString("stale version:")
	for id, v := range e.Current {
		fmt.Fprintf(&b, " %s is at %d;", id, v)
	}
	return strings.TrimSuffix(b.String(), ";") + " fetch the section again"
}

// Store is the knowledge base's view of the hub database. Every method takes the
// user and filters by it.
type Store struct {
	DB      *sql.DB
	Checker PageChecker // nil: the vocabulary checker (defaultChecker)
	Now     func() time.Time
}

func (s *Store) now() int64 {
	if s.Now != nil {
		return s.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

func (s *Store) checker() PageChecker {
	if s.Checker != nil {
		return s.Checker
	}
	return defaultChecker
}

func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // after Commit a no-op; on a panic in fn it frees the write lock
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
var sectionIDRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

func checkSlug(what, id string) error {
	if !slugRe.MatchString(id) {
		return errorf("%s id %q: expected [a-z0-9][a-z0-9-]{0,63}", what, id)
	}
	return nil
}

func isDuplicateColumn(err error) bool { return strings.Contains(err.Error(), "duplicate column") }

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint")
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
