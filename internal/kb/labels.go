package kb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

// DefaultTypeLabels are the labels of record types without a stored one: location and
// health-like types start as ask (DESIGN §33.9); every other type is normal.
var DefaultTypeLabels = map[string]string{
	"stay": LabelAsk, "trip": LabelAsk, "weight": LabelAsk, "meal": LabelAsk, "workout": LabelAsk, "person": LabelAsk,
}

// Stricter returns the more closed of two labels (never > ask > normal).
func Stricter(a, b string) string {
	if slices.Index(labels, b) > slices.Index(labels, a) {
		return b
	}
	return a
}

// TypeLabel returns a record type's label, its stored one or the default.
func (s *Store) TypeLabel(ctx context.Context, user, typ string) (string, error) {
	var l string
	err := s.DB.QueryRowContext(ctx, `SELECT label FROM kb_type_labels WHERE user_id=? AND type=?`, user, typ).Scan(&l)
	if errors.Is(err, sql.ErrNoRows) {
		if d, ok := DefaultTypeLabels[typ]; ok {
			return d, nil
		}
		return LabelNormal, nil
	}
	return l, err
}

// SetTypeLabel stores a record type's label.
func (s *Store) SetTypeLabel(ctx context.Context, user, typ, label string) error {
	if err := checkLabel(label); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO kb_type_labels(user_id, type, label, updated_at) VALUES(?,?,?,?)
		ON CONFLICT(user_id, type) DO UPDATE SET label=excluded.label, updated_at=excluded.updated_at`, user, typ, label, s.now())
	return s.accessChanged(ctx, user, "", err)
}

// TypeLabels lists the stored record type labels (defaults not included).
func (s *Store) TypeLabels(ctx context.Context, user string) (map[string]string, error) {
	return s.labelMap(ctx, `SELECT type, label FROM kb_type_labels WHERE user_id=?`, user)
}

// SetBranchLabel labels a placement and, by inheritance, its subtree; "" removes it.
func (s *Store) SetBranchLabel(ctx context.Context, user, mapID, item, label string) error {
	if label == "" {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM kb_branch_labels WHERE user_id=? AND map_id=? AND item_id=?`, user, mapID, item)
		return s.accessChanged(ctx, user, "", err)
	}
	if err := checkLabel(label); err != nil {
		return err
	}
	if _, err := s.Placement(ctx, user, mapID, item); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO kb_branch_labels(user_id, map_id, item_id, label, updated_at) VALUES(?,?,?,?,?)
		ON CONFLICT(user_id, map_id, item_id) DO UPDATE SET label=excluded.label, updated_at=excluded.updated_at`, user, mapID, item, label, s.now())
	return s.accessChanged(ctx, user, "", err)
}

// BranchLabels lists a map's stored branch labels by item.
func (s *Store) BranchLabels(ctx context.Context, user, mapID string) (map[string]string, error) {
	return s.labelMap(ctx, `SELECT item_id, label FROM kb_branch_labels WHERE user_id=? AND map_id=?`, user, mapID)
}

func (s *Store) labelMap(ctx context.Context, q string, args ...any) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// EffectiveBranchLabel is the strictest label on the path from the map's root to the
// item (labels inherit downward and a subtree cannot loosen them). From names the
// placement whose label decided it ("" when normal by default).
func (s *Store) EffectiveBranchLabel(ctx context.Context, user, mapID, item string) (label, from string, err error) {
	bl, err := s.BranchLabels(ctx, user, mapID)
	if err != nil {
		return "", "", err
	}
	label = LabelNormal
	for cur := item; cur != ""; {
		p, err := s.Placement(ctx, user, mapID, cur)
		if err != nil {
			return "", "", err
		}
		if l, ok := bl[cur]; ok && Stricter(label, l) != label {
			label, from = l, cur
		}
		cur = p.Parent
	}
	return label, from, nil
}

// EffectivePageLabel is the strictest of the page's own label and the effective
// branch labels of every placement of every item the page describes. Reason says
// where it came from.
func (s *Store) EffectivePageLabel(ctx context.Context, user, pageID string) (label, reason string, err error) {
	p, err := s.Page(ctx, user, pageID)
	if err != nil {
		return "", "", err
	}
	label, reason = p.Label, "page label"
	links, err := s.PageItemLinks(ctx, user, pageID)
	if err != nil {
		return "", "", err
	}
	seen := map[string]bool{}
	for _, l := range links {
		if seen[l.ItemID] {
			continue
		}
		seen[l.ItemID] = true
		ps, err := s.ItemPlacements(ctx, user, l.ItemID)
		if err != nil {
			return "", "", err
		}
		for _, pl := range ps {
			bl, from, err := s.EffectiveBranchLabel(ctx, user, pl.MapID, pl.ItemID)
			if err != nil {
				return "", "", err
			}
			if Stricter(label, bl) != label {
				label, reason = bl, "branch "+from+" on map "+pl.MapID
			}
		}
	}
	return label, reason, nil
}

// --- session scopes

// SessionScope returns a session's scope; a session without one is normal.
func (s *Store) SessionScope(ctx context.Context, user, sessionID string) (SessionScope, error) {
	sc := SessionScope{SessionID: sessionID, Scope: ScopeNormal, Maps: []string{}, Types: []string{}}
	var maps, types string
	err := s.DB.QueryRowContext(ctx, `SELECT scope, maps, types, updated_at FROM kb_session_scopes WHERE user_id=? AND session_id=?`,
		user, sessionID).Scan(&sc.Scope, &maps, &types, &sc.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return sc, nil
	}
	if err != nil {
		return sc, err
	}
	_ = json.Unmarshal([]byte(maps), &sc.Maps)
	_ = json.Unmarshal([]byte(types), &sc.Types)
	return sc, nil
}

// SetSessionScope stores a session's scope. Maps and types apply to restricted only.
func (s *Store) SetSessionScope(ctx context.Context, user string, sc SessionScope) error {
	if !slices.Contains(scopes, sc.Scope) {
		return errorf("scope %q: expected normal, restricted, none or unrecorded", sc.Scope)
	}
	if sc.SessionID == "" {
		return errorf("a session id is required")
	}
	if sc.Scope != ScopeRestricted {
		sc.Maps, sc.Types = nil, nil
	}
	if sc.Maps == nil {
		sc.Maps = []string{}
	}
	if sc.Types == nil {
		sc.Types = []string{}
	}
	maps, _ := json.Marshal(sc.Maps)
	types, _ := json.Marshal(sc.Types)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO kb_session_scopes(user_id, session_id, scope, maps, types, updated_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(user_id, session_id) DO UPDATE SET scope=excluded.scope, maps=excluded.maps, types=excluded.types, updated_at=excluded.updated_at`,
		user, sc.SessionID, sc.Scope, string(maps), string(types), s.now())
	return s.accessChanged(ctx, user, sc.SessionID, err)
}

// --- provider rules

var subjectKinds = []string{"label", "record_type", "map", "page"}

// SetProviderRule stores a rule; Effect "" deletes it.
func (s *Store) SetProviderRule(ctx context.Context, user string, r ProviderRule) error {
	if r.Provider == "" || !slices.Contains(subjectKinds, r.SubjectKind) || r.Subject == "" {
		return errorf("a provider rule needs provider, subject_kind (label, record_type, map, page) and subject")
	}
	if r.Effect == "" {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM kb_provider_rules WHERE user_id=? AND provider=? AND subject_kind=? AND subject=?`,
			user, r.Provider, r.SubjectKind, r.Subject)
		return s.accessChanged(ctx, user, "", err)
	}
	if err := checkLabel(r.Effect); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO kb_provider_rules(user_id, provider, subject_kind, subject, effect, updated_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(user_id, provider, subject_kind, subject) DO UPDATE SET effect=excluded.effect, updated_at=excluded.updated_at`,
		user, r.Provider, r.SubjectKind, r.Subject, r.Effect, s.now())
	return s.accessChanged(ctx, user, "", err)
}

// accessChanged drops the continuation handles a change of labels, scope or rules may
// have made too open; err is the change's own result.
func (s *Store) accessChanged(ctx context.Context, user, session string, err error) error {
	if err != nil {
		return err
	}
	return s.DropHandles(ctx, user, session)
}

// ProviderRules lists the rules ("" provider = all).
func (s *Store) ProviderRules(ctx context.Context, user, provider string) ([]ProviderRule, error) {
	q := `SELECT provider, subject_kind, subject, effect FROM kb_provider_rules WHERE user_id=?`
	args := []any{user}
	if provider != "" {
		q += ` AND provider=?`
		args = append(args, provider)
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY provider, subject_kind, subject`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProviderRule{}
	for rows.Next() {
		var r ProviderRule
		if err := rows.Scan(&r.Provider, &r.SubjectKind, &r.Subject, &r.Effect); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
