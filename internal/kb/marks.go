package kb

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

// MarkResult counts a batch: Applied rows were written, Stale ones lost to a newer
// write of the same key (last write wins by the client timestamp At).
type MarkResult struct {
	Applied int `json:"applied"`
	Stale   int `json:"stale"`
}

func (r *MarkResult) count(res sql.Result) {
	if n, _ := res.RowsAffected(); n > 0 {
		r.Applied++
	} else {
		r.Stale++
	}
}

// SetMarks writes a batch of marks in one transaction. A key's row changes only when
// the incoming At is not older than the stored one.
func (s *Store) SetMarks(ctx context.Context, user string, m Marks) (MarkResult, error) {
	var res MarkResult
	for _, r := range m.Read {
		if r.State != StateRead && r.State != StateUnread {
			return res, errorf("read state %q: expected read or unread", r.State)
		}
		if r.PageID == "" || r.SectionID == "" || r.At <= 0 {
			return res, errorf("a read mark needs page_id, section_id and at")
		}
	}
	for _, u := range m.Understanding {
		if !slices.Contains(levels, u.Level) || u.ItemID == "" || u.At <= 0 {
			return res, errorf("understanding %q of %q: expected unrated, unknown, vague or known, and at", u.Level, u.ItemID)
		}
	}
	for _, p := range m.Positions {
		if p.PageID == "" || p.Offset < 0 || p.Offset > 1 || p.At <= 0 {
			return res, errorf("a reading position needs page_id, offset 0..1 and at")
		}
	}
	for _, b := range m.Bookmarks {
		if b.PageID == "" || b.SectionID == "" || b.At <= 0 {
			return res, errorf("a bookmark needs page_id, section_id and at")
		}
	}
	now := s.now()
	err := s.tx(ctx, func(tx *sql.Tx) error {
		for _, r := range m.Read {
			x, err := tx.ExecContext(ctx, `INSERT INTO kb_read_marks(user_id, page_id, section_id, version, state, at, updated_at) VALUES(?,?,?,?,?,?,?)
				ON CONFLICT(user_id, page_id, section_id) DO UPDATE SET version=excluded.version, state=excluded.state, at=excluded.at,
				updated_at=excluded.updated_at WHERE excluded.at >= kb_read_marks.at`, user, r.PageID, r.SectionID, r.Version, r.State, r.At, now)
			if err != nil {
				return err
			}
			res.count(x)
		}
		for _, u := range m.Understanding {
			x, err := tx.ExecContext(ctx, `INSERT INTO kb_understanding(user_id, item_id, level, at, updated_at) VALUES(?,?,?,?,?)
				ON CONFLICT(user_id, item_id) DO UPDATE SET level=excluded.level, at=excluded.at, updated_at=excluded.updated_at
				WHERE excluded.at >= kb_understanding.at`, user, u.ItemID, u.Level, u.At, now)
			if err != nil {
				return err
			}
			res.count(x)
		}
		for _, p := range m.Positions {
			x, err := tx.ExecContext(ctx, `INSERT INTO kb_positions(user_id, page_id, section_id, offset, at, updated_at) VALUES(?,?,?,?,?,?)
				ON CONFLICT(user_id, page_id) DO UPDATE SET section_id=excluded.section_id, offset=excluded.offset, at=excluded.at,
				updated_at=excluded.updated_at WHERE excluded.at >= kb_positions.at`, user, p.PageID, p.SectionID, p.Offset, p.At, now)
			if err != nil {
				return err
			}
			res.count(x)
		}
		for _, b := range m.Bookmarks {
			x, err := tx.ExecContext(ctx, `INSERT INTO kb_bookmarks(user_id, page_id, section_id, active, note, at, updated_at) VALUES(?,?,?,?,?,?,?)
				ON CONFLICT(user_id, page_id, section_id) DO UPDATE SET active=excluded.active, note=excluded.note, at=excluded.at,
				updated_at=excluded.updated_at WHERE excluded.at >= kb_bookmarks.at`, user, b.PageID, b.SectionID, boolInt(b.Active), b.Note, b.At, now)
			if err != nil {
				return err
			}
			res.count(x)
		}
		return nil
	})
	return res, err
}

// MarksSince returns every mark row written at or after since (server milliseconds)
// and the cursor to pass next time. Rows may repeat across calls; applying them is
// idempotent.
func (s *Store) MarksSince(ctx context.Context, user string, since int64) (*Marks, int64, error) {
	cursor := s.now()
	m, err := s.marks(ctx, true, `user_id=? AND updated_at>=?`, user, since)
	return m, cursor, err
}

// PageMarks returns the read marks, the reading position and the bookmarks of one page.
func (s *Store) PageMarks(ctx context.Context, user, pageID string) (*Marks, error) {
	return s.marks(ctx, false, `user_id=? AND page_id=?`, user, pageID)
}

// marks reads the mark tables with one filter; understanding (no page_id) only when asked.
func (s *Store) marks(ctx context.Context, withUnderstanding bool, where string, args ...any) (*Marks, error) {
	m := &Marks{Read: []ReadMark{}, Understanding: []Understanding{}, Positions: []ReadingPosition{}, Bookmarks: []Bookmark{}}
	rows, err := s.DB.QueryContext(ctx, `SELECT page_id, section_id, version, state, at, updated_at FROM kb_read_marks WHERE `+where+` ORDER BY page_id, section_id`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r ReadMark
		if err := rows.Scan(&r.PageID, &r.SectionID, &r.Version, &r.State, &r.At, &r.UpdatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		m.Read = append(m.Read, r)
	}
	rows.Close()
	if withUnderstanding {
		if m.Understanding, err = s.understandings(ctx, where, args...); err != nil {
			return nil, err
		}
	}
	rows, err = s.DB.QueryContext(ctx, `SELECT page_id, section_id, offset, at, updated_at FROM kb_positions WHERE `+where+` ORDER BY page_id`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p ReadingPosition
		if err := rows.Scan(&p.PageID, &p.SectionID, &p.Offset, &p.At, &p.UpdatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		m.Positions = append(m.Positions, p)
	}
	rows.Close()
	rows, err = s.DB.QueryContext(ctx, `SELECT page_id, section_id, active, note, at, updated_at FROM kb_bookmarks WHERE `+where+` ORDER BY page_id, section_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b Bookmark
		var on int
		if err := rows.Scan(&b.PageID, &b.SectionID, &on, &b.Note, &b.At, &b.UpdatedAt); err != nil {
			return nil, err
		}
		b.Active = on != 0
		m.Bookmarks = append(m.Bookmarks, b)
	}
	return m, rows.Err()
}

func (s *Store) understandings(ctx context.Context, where string, args ...any) ([]Understanding, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT item_id, level, at, updated_at FROM kb_understanding WHERE `+where+` ORDER BY item_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Understanding{}
	for rows.Next() {
		var u Understanding
		if err := rows.Scan(&u.ItemID, &u.Level, &u.At, &u.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// Understandings lists the user's understanding marks.
func (s *Store) Understandings(ctx context.Context, user string) ([]Understanding, error) {
	return s.understandings(ctx, `user_id=?`, user)
}

// ItemUnderstanding returns one item's understanding; an item never rated is unrated.
func (s *Store) ItemUnderstanding(ctx context.Context, user, item string) (Understanding, error) {
	u := Understanding{ItemID: item, Level: Unrated}
	err := s.DB.QueryRowContext(ctx, `SELECT level, at, updated_at FROM kb_understanding WHERE user_id=? AND item_id=?`, user, item).Scan(&u.Level, &u.At, &u.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return u, nil
	}
	return u, err
}

// Bookmarks lists the active bookmarks, newest first.
func (s *Store) Bookmarks(ctx context.Context, user string) ([]Bookmark, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT page_id, section_id, note, at, updated_at FROM kb_bookmarks WHERE user_id=? AND active=1 ORDER BY at DESC`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Bookmark{}
	for rows.Next() {
		b := Bookmark{Active: true}
		if err := rows.Scan(&b.PageID, &b.SectionID, &b.Note, &b.At, &b.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// UnreadSections lists a page's unread section ids in document order: never read,
// marked unread, or changed (a newer section version) since read.
func (s *Store) UnreadSections(ctx context.Context, user, pageID string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT s.section_id FROM kb_sections s LEFT JOIN kb_read_marks r
		ON r.user_id=s.user_id AND r.page_id=s.page_id AND r.section_id=s.section_id
		WHERE s.user_id=? AND s.page_id=? AND (r.state IS NULL OR r.state!='read' OR r.version < s.version) ORDER BY s.ord`, user, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
