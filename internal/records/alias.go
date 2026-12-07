package records

import (
	"database/sql"
	"encoding/json"
	"time"
)

// alias is an older type name that now reads as a built-in type with one field fixed:
// "issue" is a work item of kind issue (DESIGN §39.2). Embeds, tools and the API keep
// working with the old name.
type alias struct {
	Type, Field, Value string
}

var aliases = map[string]*alias{
	"issue": {Type: "work", Field: "kind", Value: "issue"},
}

// withDefault sets key to value in a data object unless it is there already.
func withDefault(data json.RawMessage, key, value string) (json.RawMessage, error) {
	m := map[string]json.RawMessage{}
	if len(data) > 0 && string(data) != "null" {
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, Error("data: expected an object")
		}
	}
	if _, ok := m[key]; !ok {
		m[key], _ = json.Marshal(value)
	}
	return json.Marshal(m)
}

// ownAliases are the alias names among types that the user has a type of their own
// for: those keep meaning the user's type.
func (s *Store) ownAliases(user string, types []string) map[string]bool {
	var out map[string]bool
	for _, t := range types {
		if aliases[t] != nil && s.ownType(user, t) {
			if out == nil {
				out = map[string]bool{}
			}
			out[t] = true
		}
	}
	return out
}

// migrateAliases moves records stored under an alias name to the type it stands for,
// with the fixed field set and a revision by the hub, so the history shows the move.
// A user with an own type of either name keeps their records as they are.
func migrateAliases(db *sql.DB) error {
	for name, a := range aliases {
		rows, err := db.Query(`SELECT r.id, r.user_id, r.data, r.ts, r.tz, r.local_date, r.project,
			COALESCE((SELECT MAX(rev) FROM record_revisions WHERE record_id=r.id), 0)
			FROM records r WHERE r.type=? AND NOT EXISTS (SELECT 1 FROM record_types t WHERE t.user_id=r.user_id AND t.name IN (?, ?))`,
			name, name, a.Type)
		if err != nil {
			return err
		}
		type row struct {
			id                         int64
			user, data, tz, date, proj string
			ts                         int64
			rev                        int
		}
		var rs []row
		for rows.Next() {
			var x row
			if err := rows.Scan(&x.id, &x.user, &x.data, &x.ts, &x.tz, &x.date, &x.proj, &x.rev); err != nil {
				rows.Close()
				return err
			}
			rs = append(rs, x)
		}
		rows.Close()
		if len(rs) == 0 {
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		now := time.Now()
		for _, x := range rs {
			data, err := withDefault(json.RawMessage(x.data), a.Field, a.Value)
			if err != nil {
				continue // not an object: left for a person to look at
			}
			if _, err := tx.Exec(`UPDATE records SET type=?, data=?, text=?, updated_at=? WHERE id=?`,
				a.Type, string(data), searchText(data), now.UnixMilli(), x.id); err != nil {
				tx.Rollback()
				return err
			}
			if err := addRevision(tx, x.id, x.rev+1, OpUpdate, data, x.ts, x.tz, x.date, x.proj, Editor{Kind: EditorJob}, now); err != nil {
				tx.Rollback()
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}
