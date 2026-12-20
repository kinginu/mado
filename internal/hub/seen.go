package hub

import (
	"net/http"
	"strings"

	"github.com/kinginu/mado/internal/proto"
)

// The seen mark of a session: the last event seq the owner had on screen, kept per user
// like a page's read marks (kb_read_marks). A finished session with a later event is
// unread. It only drives the session list; nothing a model reads carries it.

const seenSchema = `CREATE TABLE session_seen(user_id TEXT NOT NULL, session_id TEXT NOT NULL, seq INTEGER NOT NULL,
  at INTEGER NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY(user_id, session_id))`

// setupSeen creates the table and, only then, marks every stored session as seen at
// its last event: sessions from before the mark existed are not unread.
func (s *Store) setupSeen() error {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='session_seen'`).Scan(&n); err != nil || n > 0 {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(seenSchema); err != nil {
		return err
	}
	now := nowMS()
	if _, err := tx.Exec(`INSERT INTO session_seen(user_id, session_id, seq, at, updated_at)
		SELECT x.owner_sub, x.id, x.seq, ?, ? FROM (SELECT s.owner_sub, s.id, (SELECT MAX(seq) FROM events WHERE session_id=s.id) AS seq
		FROM sessions s WHERE COALESCE(s.owner_sub,'') != '') x WHERE x.seq IS NOT NULL`, now, now); err != nil {
		return err
	}
	return tx.Commit()
}

// markSeen records that the user saw the session up to its last stored event.
func (s *Store) markSeen(user, id string) error {
	now := nowMS()
	_, err := s.db.Exec(`INSERT INTO session_seen(user_id, session_id, seq, at, updated_at) VALUES(?,?,?,?,?)
		ON CONFLICT(user_id, session_id) DO UPDATE SET seq=excluded.seq, at=excluded.at, updated_at=excluded.updated_at
		WHERE excluded.seq > session_seen.seq`, user, id, s.MaxSeq(id), now, now)
	return err
}

// ownerUnseen is the set of the owner's sessions with an event after their seen mark.
func (s *Store) ownerUnseen(owner string) map[string]bool {
	out := map[string]bool{}
	rows, err := s.db.Query(`SELECT s.id FROM sessions s LEFT JOIN session_seen n ON n.user_id=s.owner_sub AND n.session_id=s.id
		WHERE s.owner_sub=? AND COALESCE((SELECT MAX(seq) FROM events WHERE session_id=s.id),0) > COALESCE(n.seq,0)`, owner)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			out[id] = true
		}
	}
	return out
}

// sessionUnread: unseen events on a session that is not working and not waiting for an
// approval, however it stopped. A session recorded from a terminal is never unread.
func sessionUnread(v *apiSessionView, unseen bool) bool {
	if !unseen || v.Running || v.Origin == OriginExternal {
		return false
	}
	st := v.State // the base state is the text before the first space or colon
	if i := strings.IndexAny(st, " :"); i >= 0 {
		st = st[:i]
	}
	return st != proto.StateRunning && st != proto.StateStarting && st != proto.StateWaitingApproval
}

func (h *Hub) apiSessionSeen(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	if err := h.store.markSeen(ws.User.Sub, s.ID); err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
