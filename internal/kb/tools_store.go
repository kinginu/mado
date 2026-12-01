package kb

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
)

// Store methods of the ai-tools track (DESIGN §33.19): continuation handles of capped
// tool results, read events with the provider, and the read audit.

func init() {
	AddSchema(
		`CREATE TABLE IF NOT EXISTS kb_tool_handles(handle TEXT PRIMARY KEY, user_id TEXT NOT NULL, session_id TEXT NOT NULL,
		  page_id TEXT NOT NULL DEFAULT '', text TEXT NOT NULL, created_at INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS kb_tool_handles_at ON kb_tool_handles(created_at)`,
		`ALTER TABLE kb_events ADD COLUMN provider TEXT NOT NULL DEFAULT ''`,
	)
}

// HandleTTL is how long a continuation handle lives, in milliseconds.
const HandleTTL = 3600 * 1000

// Handle is the rest of a capped tool result. PageID is set when the text is a page's
// reader view, so later parts are audited as reads of that page.
type Handle struct {
	ID, UserID, SessionID, PageID, Text string
	CreatedAt                           int64
}

// PutHandle stores a result's full text and returns its handle; expired handles go.
func (s *Store) PutHandle(ctx context.Context, user, session, pageID, text string) (string, error) {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	id := "h-" + hex.EncodeToString(b)
	now := s.now()
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM kb_tool_handles WHERE created_at<?`, now-HandleTTL); err != nil {
		return "", err
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO kb_tool_handles(handle, user_id, session_id, page_id, text, created_at) VALUES(?,?,?,?,?,?)`,
		id, user, session, pageID, text, now)
	return id, err
}

// DropHandles forgets the continuations of a user's sessions (session "" = all): a
// handle holds text cleared under the labels, scope and rules of its time.
func (s *Store) DropHandles(ctx context.Context, user, session string) error {
	if session == "" {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM kb_tool_handles WHERE user_id=?`, user)
		return err
	}
	_, err := s.DB.ExecContext(ctx, `DELETE FROM kb_tool_handles WHERE user_id=? AND session_id=?`, user, session)
	return err
}

// GetHandle returns a live handle of the session; anything else is not found.
func (s *Store) GetHandle(ctx context.Context, user, session, id string) (*Handle, error) {
	h := Handle{ID: id}
	err := s.DB.QueryRowContext(ctx, `SELECT user_id, session_id, page_id, text, created_at FROM kb_tool_handles WHERE handle=?`, id).
		Scan(&h.UserID, &h.SessionID, &h.PageID, &h.Text, &h.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (h.UserID != user || h.SessionID != session || h.CreatedAt < s.now()-HandleTTL) {
		return nil, notFoundf("no handle %s (handles last one hour and belong to their session)", id)
	}
	if err != nil {
		return nil, err
	}
	return &h, nil
}

// ReadEvent records that a model read sections of a page (DESIGN §33.8): the session,
// the model and the provider that served it.
func (s *Store) ReadEvent(ctx context.Context, user, pageID string, sections []string, model, sessionID, provider, summary string) error {
	if len(sections) == 0 {
		return nil
	}
	id, err := s.AppendEvent(ctx, user, Event{PageID: pageID, Kind: EventRead, ActorKind: ActorModel, Model: model,
		SessionID: sessionID, Summary: summary, Sections: sections})
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `UPDATE kb_events SET provider=? WHERE id=?`, provider, id)
	return err
}

// ReadAuditRow is one read event for the audit list.
type ReadAuditRow struct {
	ID        int64    `json:"id"`
	PageID    string   `json:"page_id"`
	Title     string   `json:"title"`
	Path      string   `json:"path"`
	SessionID string   `json:"session_id"`
	Model     string   `json:"model"`
	Provider  string   `json:"provider"`
	Summary   string   `json:"summary"`
	Sections  []string `json:"sections"`
	At        int64    `json:"at"`
}

// ReadAudit lists read events, newest first: of one session, of one page, or all.
func (s *Store) ReadAudit(ctx context.Context, user, sessionID, pageID string, limit int) ([]ReadAuditRow, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	q := `SELECT e.id, e.page_id, COALESCE(p.title,''), COALESCE(p.path,''), e.session_id, e.model, e.provider, e.summary, e.at,
		COALESCE((SELECT group_concat(section_id, ' ') FROM kb_event_sections x WHERE x.event_id=e.id),'')
		FROM kb_events e LEFT JOIN kb_pages p ON p.user_id=e.user_id AND p.id=e.page_id WHERE e.user_id=? AND e.kind=?`
	args := []any{user, EventRead}
	if sessionID != "" {
		q += ` AND e.session_id=?`
		args = append(args, sessionID)
	}
	if pageID != "" {
		q += ` AND e.page_id=?`
		args = append(args, pageID)
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY e.at DESC, e.id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReadAuditRow{}
	for rows.Next() {
		var r ReadAuditRow
		var secs string
		if err := rows.Scan(&r.ID, &r.PageID, &r.Title, &r.Path, &r.SessionID, &r.Model, &r.Provider, &r.Summary, &r.At, &secs); err != nil {
			return nil, err
		}
		r.Sections = strings.Fields(secs)
		out = append(out, r)
	}
	return out, rows.Err()
}
