package kb

import (
	"context"
	"database/sql"
	"encoding/json"
)

// Store methods of the maps-backend track (DESIGN §33.12): freezing, edition kinds,
// atomic structure changes, items of a map.

func init() {
	AddSchema(
		`ALTER TABLE kb_map_editions ADD COLUMN kind TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE kb_map_editions ADD COLUMN detail TEXT NOT NULL DEFAULT '{}'`,
		`ALTER TABLE kb_map_editions ADD COLUMN params TEXT NOT NULL DEFAULT ''`,
	)
}

// mapItems returns the items placed on a map.
func (s *Store) mapItems(ctx context.Context, user string, t *MapTree) (map[string]Item, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+itemCols+` FROM kb_items WHERE user_id=? AND id IN
		(SELECT item_id FROM kb_placements WHERE user_id=? AND map_id=?)`, user, user, t.Map.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Item{}
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out[it.ID] = *it
	}
	return out, rows.Err()
}

// MapItems returns the items placed on a map by id.
func (s *Store) MapItems(ctx context.Context, user, mapID string) (map[string]Item, error) {
	t, err := s.Tree(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	return s.mapItems(ctx, user, t)
}

// Freeze makes a draft map frozen and records its current layout as an adopted
// edition: edition 1 the first time, the next number after a return to draft.
func (s *Store) Freeze(ctx context.Context, user, mapID string) error {
	l, err := s.CurrentLayout(ctx, user, mapID)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		m, err := getMap(ctx, tx, user, mapID)
		if err != nil {
			return err
		}
		if m.State == MapFrozen {
			return errorf("map %s is already frozen", mapID)
		}
		var top int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(edition), 0) FROM kb_map_editions WHERE user_id=? AND map_id=?`, user, mapID).Scan(&top); err != nil {
			return err
		}
		ed := m.Edition
		if top >= ed {
			ed = top + 1
		}
		now := s.now()
		snap, _ := json.Marshal(l)
		met, _ := json.Marshal(Metrics{Common: len(l.Positions)})
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_map_editions(user_id, map_id, edition, arrangement, state, snapshot, metrics, created_at,
			decided_at, kind, params) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, user, mapID, ed, m.Arrangement, EditionAdopted, string(snap), string(met),
			now, now, "freeze", metaText(m.Layout)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE kb_maps SET state=?, edition=?, frozen_at=?, updated_at=? WHERE user_id=? AND id=?`,
			MapFrozen, ed, now, now, user, mapID)
		return err
	})
}
