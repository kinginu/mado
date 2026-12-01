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

// UpdateItem replaces an item's labels, glosses, home map and meta.
func (s *Store) UpdateItem(ctx context.Context, user string, it Item) (*Item, error) {
	if err := validItem(&it); err != nil {
		return nil, err
	}
	r, err := s.DB.ExecContext(ctx, `UPDATE kb_items SET ja=?, en=?, gloss_ja=?, gloss_en=?, home_map=?, meta=?, updated_at=?
		WHERE user_id=? AND id=?`, it.Ja, it.En, it.GlossJa, it.GlossEn, it.HomeMap, metaText(it.Meta), s.now(), user, it.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return nil, notFoundf("no item %s", it.ID)
	}
	return s.Item(ctx, user, it.ID)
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
			`DELETE FROM kb_item_links WHERE user_id=? AND item_id=?`} {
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
