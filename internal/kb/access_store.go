package kb

import "context"

// ClearTypeLabel removes a record type's stored label, so its default applies again.
func (s *Store) ClearTypeLabel(ctx context.Context, user, typ string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM kb_type_labels WHERE user_id=? AND type=?`, user, typ)
	return err
}

// DefaultTypeLabel is a record type's label without a stored one.
func DefaultTypeLabel(typ string) string {
	if l, ok := DefaultTypeLabels[typ]; ok {
		return l
	}
	return LabelNormal
}

// Labels lists the labels from open to closed.
func Labels() []string { return append([]string(nil), labels...) }
