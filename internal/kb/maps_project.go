package kb

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

// Map kinds and the node statuses of project maps (DESIGN §33.17). A subject map's
// colour shows the person's understanding; a project map's shows each node's status:
// verification (unverified, verified, refuted) and, for the steps of a sequence,
// progress (todo, doing, done). One row per (map, item) holds the current status with
// who set it and when; every change is also a map event of kind "status".

// Map kinds.
const (
	MapSubject = "subject"
	MapProject = "project"
)

// Node statuses. No row means unverified (or todo for a sequence step).
const (
	StatusUnverified = "unverified"
	StatusVerified   = "verified"
	StatusRefuted    = "refuted"
	StatusTodo       = "todo"
	StatusDoing      = "doing"
	StatusDone       = "done"
)

// EventStatus is the map event kind of a status change; its summary is
// "item: old -> new" (old "" when there was none).
const EventStatus = "status"

var nodeStatuses = []string{StatusUnverified, StatusVerified, StatusRefuted, StatusTodo, StatusDoing, StatusDone}

// NodeStatusNames are the statuses a node may take, in order.
func NodeStatusNames() []string { return slices.Clone(nodeStatuses) }

// projectStatus is MapStatus: kind and statuses for a project map, nothing for a
// subject map, so subject outlines stay as they were.
func projectStatus(ctx context.Context, s *Store, user string, m *Map) (string, map[string]string, error) {
	kind, err := s.MapKind(ctx, user, m.ID)
	if err != nil || kind != MapProject {
		return "", nil, err
	}
	ns, err := s.NodeStatuses(ctx, user, m.ID)
	if err != nil {
		return "", nil, err
	}
	out := map[string]string{}
	for id, n := range ns {
		out[id] = n.Status
	}
	return kind, out, nil
}

func init() {
	MapStatus = projectStatus
	AddSchema(
		`ALTER TABLE kb_maps ADD COLUMN kind TEXT NOT NULL DEFAULT 'subject'`,
		`CREATE TABLE IF NOT EXISTS kb_node_status(user_id TEXT NOT NULL, map_id TEXT NOT NULL, item_id TEXT NOT NULL,
  status TEXT NOT NULL, note TEXT NOT NULL DEFAULT '', actor_kind TEXT NOT NULL, model TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '', at INTEGER NOT NULL, PRIMARY KEY(user_id, map_id, item_id))`,
	)
}

// NodeStatus is a project map node's current status.
type NodeStatus struct {
	ItemID    string `json:"item_id"`
	Status    string `json:"status"`
	Note      string `json:"note,omitempty"`
	ActorKind string `json:"actor_kind"`
	Model     string `json:"model,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	At        int64  `json:"at"`
}

func checkMapKind(kind string) error {
	if kind != MapSubject && kind != MapProject {
		return errorf("kind %q: expected subject or project", kind)
	}
	return nil
}

// MapKind returns a map's kind.
func (s *Store) MapKind(ctx context.Context, user, mapID string) (string, error) {
	var k string
	err := s.DB.QueryRowContext(ctx, `SELECT kind FROM kb_maps WHERE user_id=? AND id=?`, user, mapID).Scan(&k)
	if errors.Is(err, sql.ErrNoRows) {
		return "", notFoundf("no map %s", mapID)
	}
	return k, err
}

// MapKinds returns the kind of every map of the user.
func (s *Store) MapKinds(ctx context.Context, user string) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, kind FROM kb_maps WHERE user_id=?`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, k string
		if err := rows.Scan(&id, &k); err != nil {
			return nil, err
		}
		out[id] = k
	}
	return out, rows.Err()
}

// SetMapKind changes a map's kind; statuses are kept when a project becomes a subject.
func (s *Store) SetMapKind(ctx context.Context, user, mapID, kind string) error {
	if err := checkMapKind(kind); err != nil {
		return err
	}
	r, err := s.DB.ExecContext(ctx, `UPDATE kb_maps SET kind=?, updated_at=? WHERE user_id=? AND id=?`, kind, s.now(), user, mapID)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return notFoundf("no map %s", mapID)
	}
	return nil
}

// NodeStatuses returns the statuses of the nodes placed on a map by item.
func (s *Store) NodeStatuses(ctx context.Context, user, mapID string) (map[string]NodeStatus, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT s.item_id, s.status, s.note, s.actor_kind, s.model, s.session_id, s.at
		FROM kb_node_status s JOIN kb_placements p ON p.user_id=s.user_id AND p.map_id=s.map_id AND p.item_id=s.item_id
		WHERE s.user_id=? AND s.map_id=?`, user, mapID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]NodeStatus{}
	for rows.Next() {
		var n NodeStatus
		if err := rows.Scan(&n.ItemID, &n.Status, &n.Note, &n.ActorKind, &n.Model, &n.SessionID, &n.At); err != nil {
			return nil, err
		}
		out[n.ItemID] = n
	}
	return out, rows.Err()
}

// SetNodeStatus sets a node's status on a project map ("" clears it) and records a
// map event naming the author. Setting the current status again changes nothing.
func (s *Store) SetNodeStatus(ctx context.Context, user, mapID, item, status, note string, a Author) (*NodeStatus, error) {
	if err := checkAuthor(a); err != nil {
		return nil, err
	}
	if status != "" && !slices.Contains(nodeStatuses, status) {
		return nil, errorf("status %q: expected one of %s", status, strings.Join(nodeStatuses, ", "))
	}
	if len([]rune(note)) > 500 {
		return nil, errorf("note: at most 500 characters")
	}
	var out *NodeStatus
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var kind string
		err := tx.QueryRowContext(ctx, `SELECT kind FROM kb_maps WHERE user_id=? AND id=?`, user, mapID).Scan(&kind)
		if errors.Is(err, sql.ErrNoRows) {
			return notFoundf("no map %s", mapID)
		} else if err != nil {
			return err
		}
		if kind != MapProject {
			return errorf("map %s is a subject map: its nodes carry understanding, not a status", mapID)
		}
		var one int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM kb_placements WHERE user_id=? AND map_id=? AND item_id=?`, user, mapID, item).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return notFoundf("item %s is not on map %s", item, mapID)
		} else if err != nil {
			return err
		}
		var old, oldNote string
		err = tx.QueryRowContext(ctx, `SELECT status, note FROM kb_node_status WHERE user_id=? AND map_id=? AND item_id=?`, user, mapID, item).
			Scan(&old, &oldNote)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		now := s.now()
		n := NodeStatus{ItemID: item, Status: status, Note: note, ActorKind: a.Kind, Model: a.Model, SessionID: a.SessionID, At: now}
		if old == status && oldNote == note {
			out = &n
			return nil
		}
		if status == "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM kb_node_status WHERE user_id=? AND map_id=? AND item_id=?`, user, mapID, item)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO kb_node_status(user_id, map_id, item_id, status, note, actor_kind, model, session_id, at)
				VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(user_id, map_id, item_id) DO UPDATE SET status=excluded.status, note=excluded.note,
				actor_kind=excluded.actor_kind, model=excluded.model, session_id=excluded.session_id, at=excluded.at`,
				user, mapID, item, status, note, a.Kind, a.Model, a.SessionID, now)
		}
		if err != nil {
			return err
		}
		sum := item + ": " + old + " -> " + status
		if note != "" {
			sum += " (" + note + ")"
		}
		if _, err := appendEvent(ctx, tx, user, Event{MapID: mapID, Kind: EventStatus, ActorKind: a.Kind, Model: a.Model,
			SessionID: a.SessionID, Summary: sum, At: now}); err != nil {
			return err
		}
		out = &n
		return nil
	})
	return out, err
}

// StatusHistory returns the status events of one node of a map, oldest first.
func (s *Store) StatusHistory(ctx context.Context, user, mapID, item string) ([]Event, error) {
	evs, err := s.events(ctx, `e.user_id=? AND e.map_id=? AND e.kind=? AND e.summary LIKE ? ESCAPE '\'`, user, mapID, EventStatus,
		strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(item)+": %")
	if evs == nil {
		evs = []Event{}
	}
	return evs, err
}

// DeleteNodeStatuses removes the statuses of a deleted map.
func (s *Store) DeleteNodeStatuses(ctx context.Context, user, mapID string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM kb_node_status WHERE user_id=? AND map_id=?`, user, mapID)
	return err
}
