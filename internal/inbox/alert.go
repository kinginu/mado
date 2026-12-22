package inbox

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// The store side of alerts: the normalised-text hash that finds repeated posts, the
// items waiting for the judge, and the verdicts.

var urlRe = regexp.MustCompile(`(?i)(?:https?://|www\.)\S+`)

// NormText is the text NormHash hashes: title and text lowercased, URLs removed, and
// every run of characters other than letters and digits made one space.
func NormText(title, text string) string {
	s := urlRe.ReplaceAllString(strings.ToLower(title+"\n"+text), " ")
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
			continue
		}
		space = true
	}
	return b.String()
}

// NormHash is the hex SHA-256 (first 16 bytes) of NormText; "" when nothing is left,
// so empty posts never count as copies of each other.
func NormHash(title, text string) string {
	n := NormText(title, text)
	if n == "" {
		return ""
	}
	h := sha256.Sum256([]byte(n))
	return hex.EncodeToString(h[:16])
}

// PendingAlerts lists an account's items waiting for the judge, oldest first.
func (s *Store) PendingAlerts(accountID string, limit int) ([]*ItemRow, error) {
	rows, err := s.DB.Query(`SELECT `+itemCols+` FROM inbox_items i JOIN inbox_accounts a ON a.id=i.account_id
		WHERE i.account_id=? AND i.verdict='pending' ORDER BY i.id LIMIT ?`, accountID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ItemRow
	for rows.Next() {
		r, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetVerdict records the judge's verdict on an item.
func (s *Store) SetVerdict(id int64, verdict, reason string) error {
	_, err := s.DB.Exec(`UPDATE inbox_items SET verdict=?, verdict_reason=?, judged_at=? WHERE id=?`,
		verdict, ClipUTF8(reason, 500), s.stamp(), id)
	return err
}

// maxDupHops bounds the walk to the first copy (dup_of always names a root, so one hop is the norm).
const maxDupHops = 8

// MarkDup records item id as a repeat of orig: dup_of names the first copy (orig's
// own dup_of when it has one), that copy's dup_count grows by one, and the repeat is
// read. Nothing is deleted. It returns the first copy's id.
func (s *Store) MarkDup(id, orig int64, reason string) (int64, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	root := orig
	for i := 0; i < maxDupHops; i++ {
		var up int64
		if err := tx.QueryRow(`SELECT COALESCE(dup_of,0) FROM inbox_items WHERE id=?`, root).Scan(&up); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return 0, ErrNotFound
			}
			return 0, err
		}
		if up == 0 || up == root {
			break
		}
		root = up
	}
	if root == id {
		return 0, errors.New("an item cannot repeat itself")
	}
	if _, err := tx.Exec(`UPDATE inbox_items SET dup_of=?, verdict=?, verdict_reason=?, judged_at=?,
		state=CASE WHEN state='new' THEN 'read' ELSE state END WHERE id=?`, root, VerdictDup, ClipUTF8(reason, 500), s.stamp(), id); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`UPDATE inbox_items SET dup_count=COALESCE(dup_count,0)+1 WHERE id=?`, root); err != nil {
		return 0, err
	}
	return root, tx.Commit()
}

// HashOriginal finds the earliest other item of the account with the same NormHash
// whose time is at or after since.
func (s *Store) HashOriginal(accountID, hash string, id int64, since time.Time) (int64, bool) {
	if hash == "" {
		return 0, false
	}
	var orig int64
	err := s.DB.QueryRow(`SELECT id FROM inbox_items WHERE account_id=? AND norm_hash=? AND id<? AND ts>=? ORDER BY id LIMIT 1`,
		accountID, hash, id, since.UTC().Format(time.RFC3339)).Scan(&orig)
	return orig, err == nil
}

// RecentMatches lists the account's last n pushed items judged at or after since, newest first.
func (s *Store) RecentMatches(accountID string, since time.Time, n int) ([]*ItemRow, error) {
	rows, err := s.DB.Query(`SELECT `+itemCols+` FROM inbox_items i JOIN inbox_accounts a ON a.id=i.account_id
		WHERE i.account_id=? AND i.verdict='match' AND i.judged_at>=? ORDER BY i.judged_at DESC, i.id DESC LIMIT ?`,
		accountID, since.UTC().Format(time.RFC3339), n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ItemRow
	for rows.Next() {
		r, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
