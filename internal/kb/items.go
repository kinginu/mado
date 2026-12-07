package kb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

const itemCols = `id, ja, en, gloss_ja, gloss_en, home_map, meta, created_at, updated_at`

func scanItem(sc interface{ Scan(...any) error }) (*Item, error) {
	var it Item
	var meta string
	if err := sc.Scan(&it.ID, &it.Ja, &it.En, &it.GlossJa, &it.GlossEn, &it.HomeMap, &meta, &it.CreatedAt, &it.UpdatedAt); err != nil {
		return nil, err
	}
	if meta != "" && meta != "{}" {
		it.Meta = json.RawMessage(meta)
	}
	return &it, nil
}

func validItem(it *Item) error {
	if err := checkSlug("item", it.ID); err != nil {
		return err
	}
	if strings.TrimSpace(it.Ja) == "" && strings.TrimSpace(it.En) == "" {
		return errorf("item %s: a label (ja or en) is required", it.ID)
	}
	if len(it.Meta) > 0 && !json.Valid(it.Meta) {
		return errorf("item %s: meta is not JSON", it.ID)
	}
	return nil
}

func metaText(m json.RawMessage) string {
	if len(m) == 0 {
		return "{}"
	}
	return string(m)
}

// CreateItem stores a new item. HomeMap is set by the first placement when empty.
func (s *Store) CreateItem(ctx context.Context, user string, it Item) (*Item, error) {
	if err := validItem(&it); err != nil {
		return nil, err
	}
	now := s.now()
	_, err := s.DB.ExecContext(ctx, `INSERT INTO kb_items(user_id,`+itemCols+`) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		user, it.ID, it.Ja, it.En, it.GlossJa, it.GlossEn, it.HomeMap, metaText(it.Meta), now, now)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") || strings.Contains(err.Error(), "PRIMARY KEY") {
			return nil, existsf("item %s already exists", it.ID)
		}
		return nil, err
	}
	return s.Item(ctx, user, it.ID)
}

// Item returns one item.
func (s *Store) Item(ctx context.Context, user, id string) (*Item, error) {
	it, err := scanItem(s.DB.QueryRowContext(ctx, `SELECT `+itemCols+` FROM kb_items WHERE user_id=? AND id=?`, user, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFoundf("no item %s", id)
	}
	return it, err
}

// Items lists items by id; q filters by a substring of the labels or glosses.
func (s *Store) Items(ctx context.Context, user, q string) ([]Item, error) {
	query := `SELECT ` + itemCols + ` FROM kb_items WHERE user_id=?`
	args := []any{user}
	if q != "" {
		query += ` AND (ja LIKE ? ESCAPE '\' OR en LIKE ? ESCAPE '\' OR gloss_ja LIKE ? ESCAPE '\' OR gloss_en LIKE ? ESCAPE '\' OR id LIKE ? ESCAPE '\')`
		p := "%" + likeEscape(q) + "%"
		args = append(args, p, p, p, p, p)
	}
	rows, err := s.DB.QueryContext(ctx, query+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Item{}
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

// UpdateItem replaces an item's labels, glosses, home map and meta. A change of a label
// or gloss keeps the old values with who made it (ItemEdits): items are shared by every
// map and page, so nothing about them is overwritten without a trace.
func (s *Store) UpdateItem(ctx context.Context, user string, it Item, by Author) (*Item, error) {
	if err := validItem(&it); err != nil {
		return nil, err
	}
	if err := checkActor(by.Kind); err != nil {
		return nil, err
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		old, err := scanItem(tx.QueryRowContext(ctx, `SELECT `+itemCols+` FROM kb_items WHERE user_id=? AND id=?`, user, it.ID))
		if errors.Is(err, sql.ErrNoRows) {
			return notFoundf("no item %s", it.ID)
		}
		if err != nil {
			return err
		}
		now := s.now()
		if _, err := tx.ExecContext(ctx, `UPDATE kb_items SET ja=?, en=?, gloss_ja=?, gloss_en=?, home_map=?, meta=?, updated_at=?
			WHERE user_id=? AND id=?`, it.Ja, it.En, it.GlossJa, it.GlossEn, it.HomeMap, metaText(it.Meta), now, user, it.ID); err != nil {
			return err
		}
		was, is := labelsOf(old), labelsOf(&it)
		if was == is {
			return nil
		}
		ob, _ := json.Marshal(was)
		nb, _ := json.Marshal(is)
		_, err = tx.ExecContext(ctx, `INSERT INTO kb_item_edits(user_id, item_id, at, actor_kind, model, session_id, old, new)
			VALUES(?,?,?,?,?,?,?,?)`, user, it.ID, now, by.Kind, by.Model, by.SessionID, string(ob), string(nb))
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.Item(ctx, user, it.ID)
}

// ItemLabels are the parts of an item an edit records.
type ItemLabels struct {
	Ja      string `json:"ja"`
	En      string `json:"en"`
	GlossJa string `json:"gloss_ja"`
	GlossEn string `json:"gloss_en"`
}

func labelsOf(it *Item) ItemLabels {
	return ItemLabels{Ja: it.Ja, En: it.En, GlossJa: it.GlossJa, GlossEn: it.GlossEn}
}

// ItemEdit is one change of an item's labels or glosses.
type ItemEdit struct {
	At        int64      `json:"at"`
	ActorKind string     `json:"actor_kind"`
	Model     string     `json:"model,omitempty"`
	SessionID string     `json:"session_id,omitempty"`
	Old       ItemLabels `json:"old"`
	New       ItemLabels `json:"new"`
}

// ItemEdits lists an item's edits in time order.
func (s *Store) ItemEdits(ctx context.Context, user, id string) ([]ItemEdit, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT at, actor_kind, model, session_id, old, new FROM kb_item_edits
		WHERE user_id=? AND item_id=? ORDER BY at, id`, user, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ItemEdit{}
	for rows.Next() {
		var e ItemEdit
		var ob, nb string
		if err := rows.Scan(&e.At, &e.ActorKind, &e.Model, &e.SessionID, &ob, &nb); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(ob), &e.Old)
		_ = json.Unmarshal([]byte(nb), &e.New)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ErrInUse: the row is still referenced.
var ErrInUse = errors.New("in use")

// DeleteItem removes an item that is placed on no map. Its marks and derived page
// links go with it.
func (s *Store) DeleteItem(ctx context.Context, user, id string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM kb_placements WHERE user_id=? AND item_id=?`, user, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return wrapped{"item " + id + " is placed on a map; remove the placements first", ErrInUse}
		}
		r, err := tx.ExecContext(ctx, `DELETE FROM kb_items WHERE user_id=? AND id=?`, user, id)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return notFoundf("no item %s", id)
		}
		for _, q := range []string{`DELETE FROM kb_understanding WHERE user_id=? AND item_id=?`,
			`DELETE FROM kb_item_links WHERE user_id=? AND item_id=?`, `DELETE FROM kb_item_edits WHERE user_id=? AND item_id=?`} {
			if _, err := tx.ExecContext(ctx, q, user, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
