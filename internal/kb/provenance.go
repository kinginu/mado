package kb

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

// AllSections in Event.Sections stands for every section of the page at the time.
const AllSections = "*"

func appendEvent(ctx context.Context, q querier, user string, e Event) (int64, error) {
	r, err := q.ExecContext(ctx, `INSERT INTO kb_events(user_id, page_id, map_id, version, kind, actor_kind, model, session_id, summary, at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, user, e.PageID, e.MapID, e.Version, e.Kind, e.ActorKind, e.Model, e.SessionID, e.Summary, e.At)
	if err != nil {
		return 0, err
	}
	id, err := r.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, sec := range e.Sections {
		if _, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO kb_event_sections(event_id, user_id, page_id, section_id) VALUES(?,?,?,?)`,
			id, user, e.PageID, sec); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// AppendEvent records a provenance event (reviewed, read, discussed, or a map
// change). "*" in Sections expands to the page's current sections; At 0 is now.
func (s *Store) AppendEvent(ctx context.Context, user string, e Event) (int64, error) {
	if !slices.Contains(eventKinds, e.Kind) {
		return 0, errorf("event kind %q: expected created, edited, reviewed, read or discussed", e.Kind)
	}
	if err := checkActor(e.ActorKind); err != nil {
		return 0, err
	}
	if e.PageID == "" && e.MapID == "" {
		return 0, errorf("an event names a page or a map")
	}
	if e.At == 0 {
		e.At = s.now()
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if e.PageID != "" {
			p, err := getPage(ctx, tx, user, e.PageID)
			if err != nil {
				return err
			}
			if e.Version == 0 {
				e.Version = p.Version
			}
			if slices.Contains(e.Sections, AllSections) {
				idx, err := s.sectionIndex(ctx, tx, user, e.PageID)
				if err != nil {
					return err
				}
				e.Sections = e.Sections[:0]
				for sid := range idx {
					e.Sections = append(e.Sections, sid)
				}
				slices.Sort(e.Sections)
			}
		}
		var err error
		id, err = appendEvent(ctx, tx, user, e)
		return err
	})
	return id, err
}

func (s *Store) events(ctx context.Context, where string, args ...any) ([]Event, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT e.id, e.page_id, e.map_id, e.version, e.kind, e.actor_kind, e.model, e.session_id,
		e.summary, e.at, COALESCE((SELECT group_concat(section_id, ' ') FROM kb_event_sections x WHERE x.event_id=e.id), '')
		FROM kb_events e WHERE `+where+` ORDER BY e.at, e.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var secs string
		if err := rows.Scan(&e.ID, &e.PageID, &e.MapID, &e.Version, &e.Kind, &e.ActorKind, &e.Model, &e.SessionID, &e.Summary, &e.At, &secs); err != nil {
			return nil, err
		}
		e.Sections = strings.Fields(secs)
		slices.Sort(e.Sections)
		out = append(out, e)
	}
	return out, rows.Err()
}

// PageEvents lists a page's provenance in time order.
func (s *Store) PageEvents(ctx context.Context, user, pageID string) ([]Event, error) {
	return s.events(ctx, `e.user_id=? AND e.page_id=?`, user, pageID)
}

// SectionEvents lists the events that touched one section.
func (s *Store) SectionEvents(ctx context.Context, user, pageID, sectionID string) ([]Event, error) {
	return s.events(ctx, `e.user_id=? AND e.page_id=? AND e.id IN (SELECT event_id FROM kb_event_sections WHERE user_id=? AND page_id=? AND section_id=?)`,
		user, pageID, user, pageID, sectionID)
}

// SessionEvents lists what one session did or read.
func (s *Store) SessionEvents(ctx context.Context, user, sessionID string) ([]Event, error) {
	return s.events(ctx, `e.user_id=? AND e.session_id=?`, user, sessionID)
}

// MapEvents lists a map's events.
func (s *Store) MapEvents(ctx context.Context, user, mapID string) ([]Event, error) {
	return s.events(ctx, `e.user_id=? AND e.map_id=?`, user, mapID)
}

// SessionsUnder lists the sessions with events on pages under a path prefix (a
// project's pages), most recent first.
func (s *Store) SessionsUnder(ctx context.Context, user, prefix string) ([]SessionInfo, error) {
	prefix = strings.TrimSuffix(prefix, "/")
	rows, err := s.DB.QueryContext(ctx, `SELECT e.session_id, MAX(e.at) FROM kb_events e JOIN kb_pages p ON p.user_id=e.user_id AND p.id=e.page_id
		WHERE e.user_id=? AND e.session_id!='' AND (p.path=? OR p.path LIKE ? ESCAPE '\') GROUP BY e.session_id ORDER BY MAX(e.at) DESC`,
		user, prefix, likeEscape(prefix)+"/%")
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := []SessionInfo{}
	for _, id := range ids {
		si, err := s.Session(ctx, user, id)
		if errors.Is(err, ErrNotFound) {
			si = &SessionInfo{SessionID: id}
		} else if err != nil {
			return nil, err
		}
		out = append(out, *si)
	}
	return out, nil
}

// PutSession registers or updates a session known to the provenance.
func (s *Store) PutSession(ctx context.Context, user string, si SessionInfo) error {
	if si.SessionID == "" {
		return errorf("a session id is required")
	}
	if err := checkActor(si.ActorKind); err != nil {
		return err
	}
	if si.ActorKind == ActorImport && (si.Model != "" || si.Provider != "") {
		return errorf("an import session names no model or provider")
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO kb_sessions(user_id, session_id, source, title, actor_kind, model, provider, started_at, ended_at)
		VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(user_id, session_id) DO UPDATE SET source=excluded.source, title=excluded.title,
		actor_kind=excluded.actor_kind, model=excluded.model, provider=excluded.provider, started_at=excluded.started_at, ended_at=excluded.ended_at`,
		user, si.SessionID, si.Source, si.Title, si.ActorKind, si.Model, si.Provider, si.StartedAt, si.EndedAt)
	return err
}

// Session returns one registered session.
func (s *Store) Session(ctx context.Context, user, id string) (*SessionInfo, error) {
	var si SessionInfo
	err := s.DB.QueryRowContext(ctx, `SELECT session_id, source, title, actor_kind, model, provider, started_at, ended_at FROM kb_sessions
		WHERE user_id=? AND session_id=?`, user, id).Scan(&si.SessionID, &si.Source, &si.Title, &si.ActorKind, &si.Model, &si.Provider, &si.StartedAt, &si.EndedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFoundf("no session %s", id)
	}
	if err != nil {
		return nil, err
	}
	return &si, nil
}

// Sessions lists registered sessions, newest first.
func (s *Store) Sessions(ctx context.Context, user string) ([]SessionInfo, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT session_id, source, title, actor_kind, model, provider, started_at, ended_at FROM kb_sessions
		WHERE user_id=? ORDER BY started_at DESC, session_id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionInfo{}
	for rows.Next() {
		var si SessionInfo
		if err := rows.Scan(&si.SessionID, &si.Source, &si.Title, &si.ActorKind, &si.Model, &si.Provider, &si.StartedAt, &si.EndedAt); err != nil {
			return nil, err
		}
		out = append(out, si)
	}
	return out, rows.Err()
}
