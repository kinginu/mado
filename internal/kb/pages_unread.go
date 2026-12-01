package kb

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Bulk read state for the home and the reading list: one query instead of one request
// per page (DESIGN §33.18).

// SectionState is a section with the person's read state at its current version.
type SectionState struct {
	ID      string `json:"id"`
	Parent  string `json:"parent"`
	Heading string `json:"heading"`
	Version int64  `json:"version"`
	State   string `json:"state"` // read, unread (no mark or marked unread), changed (read at an older version)
}

// PageUnread counts a page's sections by read state.
type PageUnread struct {
	PageID   string         `json:"page_id"`
	Path     string         `json:"path"`
	Title    string         `json:"title"`
	Version  int64          `json:"version"`
	Total    int            `json:"total"`
	Unread   int            `json:"unread"`  // not read at the current version (changed included)
	Changed  int            `json:"changed"` // of those, read at an older version
	Sections []SectionState `json:"sections,omitempty"`
}

// UnreadCounts answers every page under prefix (all pages when empty) with its section
// counts; withSections adds each section's state in page order.
func (s *Store) UnreadCounts(ctx context.Context, user, prefix string, withSections bool) ([]PageUnread, error) {
	q := `SELECT p.id, p.path, p.title, p.version, COALESCE(s.section_id, ''), COALESCE(s.parent, ''),
	        COALESCE(s.heading, ''), COALESCE(s.version, 0),
	        CASE WHEN m.state IS NULL OR m.state <> 'read' THEN 'unread'
	             WHEN m.version < s.version THEN 'changed' ELSE 'read' END
	      FROM kb_pages p
	      LEFT JOIN kb_sections s ON s.user_id=p.user_id AND s.page_id=p.id
	      LEFT JOIN kb_read_marks m ON m.user_id=s.user_id AND m.page_id=s.page_id AND m.section_id=s.section_id
	      WHERE p.user_id=?`
	args := []any{user}
	if prefix = strings.TrimSuffix(prefix, "/"); prefix != "" {
		q += ` AND (p.path=? OR p.path LIKE ? ESCAPE '\')`
		args = append(args, prefix, likeEscape(prefix)+"/%")
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY p.path, s.ord`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PageUnread{}
	for rows.Next() {
		var p PageUnread
		var sec SectionState
		if err := rows.Scan(&p.PageID, &p.Path, &p.Title, &p.Version, &sec.ID, &sec.Parent, &sec.Heading, &sec.Version, &sec.State); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].PageID != p.PageID {
			out = append(out, p)
		}
		cur := &out[len(out)-1]
		if sec.ID == "" {
			continue // a page without sections
		}
		cur.Total++
		if sec.State != "read" {
			cur.Unread++
		}
		if sec.State == "changed" {
			cur.Changed++
		}
		if withSections {
			cur.Sections = append(cur.Sections, sec)
		}
	}
	return out, rows.Err()
}

// PageHead is what a page view polls to notice a change made elsewhere.
type PageHead struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	Title     string `json:"title"`
	Version   int64  `json:"version"`
	Label     string `json:"label"`
	UpdatedAt int64  `json:"updated_at"`
}

// PageHead answers a page's version and path without its HTML.
func (s *Store) PageHead(ctx context.Context, user, id string) (*PageHead, error) {
	var h PageHead
	err := s.DB.QueryRowContext(ctx, `SELECT id, path, title, version, label, updated_at FROM kb_pages WHERE user_id=? AND id=?`,
		user, id).Scan(&h.ID, &h.Path, &h.Title, &h.Version, &h.Label, &h.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFoundf("no page %s", id)
	}
	if err != nil {
		return nil, err
	}
	return &h, nil
}
