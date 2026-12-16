package hub

import (
	"encoding/json"
	"strings"
)

// The done mark (DESIGN §41.7): set and cleared by the owner only, independent of the
// session's state; a message the owner sends clears it.

var doneMigrations = []string{
	`ALTER TABLE session_opts ADD COLUMN done_at INTEGER NOT NULL DEFAULT 0`, // Unix ms; 0 = not done
}

func (s *Store) setupDone() error {
	for _, m := range doneMigrations {
		if _, err := s.db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return nil
}

// SessionDone reports whether a session carries the done mark.
func (s *Store) SessionDone(id string) bool {
	var at int64
	_ = s.db.QueryRow(`SELECT done_at FROM session_opts WHERE session_id=?`, id).Scan(&at)
	return at != 0
}

// setSessionDone sets or clears the mark; changed is false when it already was so.
func (s *Store) setSessionDone(id string, done bool) (changed bool, err error) {
	if !done {
		res, err := s.db.Exec(`UPDATE session_opts SET done_at=0 WHERE session_id=? AND done_at != 0`, id)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	}
	res, err := s.db.Exec(`INSERT INTO session_opts(session_id, done_at) VALUES(?,?)
		ON CONFLICT(session_id) DO UPDATE SET done_at=excluded.done_at WHERE done_at=0`, id, nowMS())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ownerDone is the set of the owner's sessions that are done.
func (s *Store) ownerDone(owner string) map[string]bool {
	out := map[string]bool{}
	rows, err := s.db.Query(`SELECT o.session_id FROM session_opts o JOIN sessions s ON s.id=o.session_id
		WHERE s.owner_sub=? AND o.done_at != 0`, owner)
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

// sessionItems maps the owner's sessions to the work item of their attempt (one query).
func (h *Hub) sessionItems(owner string) map[string]int64 {
	if h.records == nil {
		return nil
	}
	m, err := h.records.IntBySession(owner, attemptType, "item")
	if err != nil {
		h.log.Warn("session items", "err", err)
		return nil
	}
	return m
}

// sessionItem is the work item of one session's attempt, 0 when none.
func (h *Hub) sessionItem(owner, sessionID string) int64 {
	if h.records == nil {
		return 0
	}
	if a := h.sessionAttempt(owner, sessionID); a != nil {
		return iOf(dataOf(a), "item")
	}
	return 0
}

// withMarks adds the done mark and the work item to a single session's view.
func (h *Hub) withMarks(v *apiSessionView, s *Session) {
	v.Done, v.Item = h.store.SessionDone(s.ID), h.sessionItem(s.OwnerSub, s.ID)
	v.StartedFrom = h.startedFromMap(s.OwnerSub)[s.ID]
}

// markDone sets or clears the mark and tells the session's open pages; by is the audit
// action ("session_done" for the owner's switch, "session_done_send" for a send).
func (h *Hub) markDone(owner string, s *Session, done bool, by string) error {
	changed, err := h.store.setSessionDone(s.ID, done)
	if err != nil || !changed {
		return err
	}
	j, _ := json.Marshal(map[string]any{"id": s.ID, "done": done})
	h.broker.publish(s.ID, sseMsg{event: "session", data: string(j)})
	h.store.Audit(owner, by, s.ID+" "+map[bool]string{true: "on", false: "off"}[done])
	return nil
}

// clearDoneOnSend drops the mark after the owner's message reached the session.
func (h *Hub) clearDoneOnSend(ws *WebSession, s *Session) {
	if err := h.markDone(ws.User.Sub, s, false, "session_done_send"); err != nil {
		h.log.Warn("clear done", "session", s.ID, "err", err)
	}
}
