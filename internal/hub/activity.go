package hub

import (
	"database/sql"
	"strings"
	"time"
)

// A session's last activity (Unix ms) is the time of its newest stored event, or its
// creation when it has none; the session list is ordered by it. An older binary
// ignores the column, and rows it leaves at 0 are filled again at the next start.
var activityMigrations = []string{
	`ALTER TABLE sessions ADD COLUMN last_activity_at INTEGER DEFAULT 0`,
}

// msSQL converts an RFC 3339 text column to Unix ms in SQLite.
func msSQL(col string) string {
	return `CAST(ROUND((julianday(` + col + `) - 2440587.5) * 86400000) AS INTEGER)`
}

func migrateActivity(db *sql.DB) error {
	for _, m := range activityMigrations {
		if _, err := db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS sessions_owner_activity ON sessions(owner_sub, last_activity_at)`); err != nil {
		return err
	}
	// Only rows still at 0: every row once after the upgrade, then the few an older binary wrote.
	_, err := db.Exec(`UPDATE sessions SET last_activity_at = COALESCE(
		(SELECT ` + msSQL("e.ts") + ` FROM events e WHERE e.session_id=sessions.id ORDER BY e.seq DESC LIMIT 1),
		` + msSQL("sessions.created_at") + `, 0) WHERE COALESCE(last_activity_at,0)=0`)
	return err
}

// tsMS parses a stored event time; an unparsable one counts as now.
func tsMS(ts string) int64 {
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		return t.UnixMilli()
	}
	return nowMS()
}
