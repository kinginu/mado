package records

import (
	"bytes"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Derived records (DESIGN §30.5): rows a job or an import computes from other data and
// recomputes later, identified by (type, source_ref), which people may still correct.

// DeriveResult says what Derive did.
type DeriveResult string

const (
	DeriveCreated   DeriveResult = "created"
	DeriveUpdated   DeriveResult = "updated"
	DeriveRestored  DeriveResult = "restored"
	DeriveUnchanged DeriveResult = "unchanged"
	// DeriveProtected: the latest revision is a person's, so the record was left alone.
	DeriveProtected DeriveResult = "protected"
)

// Protected reports a record whose latest revision was made by the user or the
// assistant: recomputations must neither change, delete nor restore it.
func (r *Record) Protected() bool {
	return r.EditorKind == EditorUser || r.EditorKind == EditorAssistant
}

// ByRef is the user's newest record of a type with that source_ref, deleted or not.
func (s *Store) ByRef(user, typ, ref string) (*Record, error) {
	r, err := scanRecord(s.DB.QueryRow(`SELECT `+recordCols+` FROM records r WHERE r.user_id=? AND r.type=? AND r.source_ref=?
		ORDER BY r.id DESC LIMIT 1`, user, typ, ref))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFoundf("no %s record %q", typ, ref)
	}
	return r, err
}

// Derive creates or updates the record keyed by (in.Type, in.SourceRef), idempotently:
// an equal record writes nothing, one deleted by a recomputation comes back, and a
// protected one is returned untouched. ed is the job or import editor.
func (s *Store) Derive(user, defTZ string, in NewRecord, ed Editor) (*Record, DeriveResult, error) {
	if in.SourceRef == "" {
		return nil, "", Error("source_ref: required for a derived record")
	}
	if ed.Kind != EditorJob && ed.Kind != EditorImport {
		return nil, "", Error("derived records are written by a job or an import")
	}
	cur, err := s.ByRef(user, in.Type, in.SourceRef)
	if errors.Is(err, ErrNotFound) {
		r, err := s.Add(user, defTZ, in, ed)
		return r, DeriveCreated, err
	}
	if err != nil {
		return nil, "", err
	}
	if cur.Protected() {
		return cur, DeriveProtected, nil
	}
	t, err := s.Type(user, in.Type)
	if err != nil {
		return nil, "", err
	}
	data, err := t.ValidateData(in.Data)
	if err != nil {
		return nil, "", err
	}
	now := s.now()
	ts, tz, err := resolveNew(in.When, defTZ, now)
	if err != nil {
		return nil, "", err
	}
	loc, _ := LoadZone(tz)
	date := LocalDate(ts, loc)
	deleted := cur.DeletedAt != 0
	if !deleted && bytes.Equal(data, cur.Data) && ts.UnixMilli() == cur.TS && tz == cur.TZ {
		return cur, DeriveUnchanged, nil
	}
	op, res := OpUpdate, DeriveUpdated
	if deleted {
		op, res = OpRestore, DeriveRestored
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE records SET ts=?, tz=?, local_date=?, data=?, text=?, updated_at=?, deleted_at=0 WHERE id=? AND user_id=?`,
		ts.UnixMilli(), tz, date, string(data), searchText(data), now.UnixMilli(), cur.ID, user); err != nil {
		return nil, "", err
	}
	if err := addRevision(tx, cur.ID, cur.Rev+1, op, data, ts.UnixMilli(), tz, date, cur.Project, ed, now); err != nil {
		return nil, "", err
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	r, err := s.Get(user, cur.ID)
	return r, res, err
}

// Purge removes records and their revisions for good. It exists for location data,
// which the user must be able to erase (DESIGN §30.7); it returns the rows removed.
func (s *Store) Purge(user string, ids []int64) (int, error) {
	n := 0
	for chunk := range slices.Chunk(ids, 500) {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := []any{user}
		for _, id := range chunk {
			args = append(args, id)
		}
		tx, err := s.DB.Begin()
		if err != nil {
			return n, err
		}
		if _, err := tx.Exec(`DELETE FROM record_revisions WHERE record_id IN (SELECT id FROM records WHERE user_id=? AND id IN (`+ph+`))`, args...); err != nil {
			tx.Rollback()
			return n, err
		}
		res, err := tx.Exec(`DELETE FROM records WHERE user_id=? AND id IN (`+ph+`)`, args...)
		if err != nil {
			tx.Rollback()
			return n, err
		}
		if err := tx.Commit(); err != nil {
			return n, err
		}
		k, _ := res.RowsAffected()
		n += int(k)
	}
	return n, nil
}

// MillisTS is a When for an instant in Unix ms in a zone.
func MillisTS(t time.Time, tz string) When {
	return When{TS: []byte(strconv.FormatInt(t.UnixMilli(), 10)), TZ: tz}
}
