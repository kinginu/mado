package hub

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Event jobs (docs/events.md): an event name maps to jobs; each (name, scheduled time)
// is claimed once in event_emits and leaves one event_log row per job.

// Event log outcomes.
const (
	EventStarting   = "starting" // the start runs; a row left here means the hub stopped meanwhile
	EventStarted    = "started"
	EventAwaiting   = "awaiting_approval"
	EventSkipped    = "skipped"
	EventFailed     = "failed"
	EventNoJob      = "no_job"
	EventRejected   = "rejected"
	EventExpired    = "expired"
	EventSuperseded = "superseded"
)

var eventNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,99}$`)

// CheckEventName validates an event or job name.
func CheckEventName(what, s string) error {
	if !eventNameRe.MatchString(s) {
		return fmt.Errorf("%s %q: 1 to 100 of A-Z a-z 0-9 . _ : - starting with a letter or digit", what, s)
	}
	return nil
}

// EventJob is a registered job. ApprovedVersion 0 means unapproved.
type EventJob struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Event           string `json:"event"`
	Owner           string `json:"owner_sub"`
	Page            string `json:"page"`
	Section         string `json:"section"`
	Kind            string `json:"kind"`
	Profile         string `json:"profile,omitempty"`
	Folder          string `json:"folder,omitempty"`
	Item            int64  `json:"item"`
	Rev             int64  `json:"rev"`
	ApprovedVersion int64  `json:"approved_version"`
	ApprovedHash    string `json:"approved_hash,omitempty"`
	ApprovedAt      int64  `json:"approved_at,omitempty"`
	LastSession     string `json:"last_session,omitempty"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
}

// fields are what an approval covers besides the text: a change to any of them
// unapproves the job.
func (j *EventJob) fields() string {
	return strings.Join([]string{j.Event, j.Owner, j.Page, j.Section, j.Kind, j.Profile, j.Folder, fmt.Sprint(j.Item)}, "\x00")
}

// Check validates a job's fields.
func (j *EventJob) Check() error {
	if err := CheckEventName("job", j.Name); err != nil {
		return err
	}
	if err := CheckEventName("event", j.Event); err != nil {
		return err
	}
	j.Folder = strings.Trim(strings.TrimSpace(j.Folder), "/")
	switch {
	case j.Owner == "":
		return errors.New("owner: the owner's subject (users.sub) is required")
	case j.Page == "" || j.Section == "":
		return errors.New("page and section are required")
	case j.Kind != "chat" && j.Kind != "code":
		return errors.New(`kind: "chat" or "code"`)
	case j.Item <= 0:
		return errors.New("item: a work item id")
	}
	return checkHome(j.Folder)
}

const eventJobCols = `id, name, event, owner_sub, page_id, section_id, kind, profile, folder, item, rev, approved_version, approved_hash,
	approved_at, last_session, created_at, updated_at`

func scanEventJob(sc interface{ Scan(...any) error }) (*EventJob, error) {
	var j EventJob
	err := sc.Scan(&j.ID, &j.Name, &j.Event, &j.Owner, &j.Page, &j.Section, &j.Kind, &j.Profile, &j.Folder, &j.Item, &j.Rev,
		&j.ApprovedVersion, &j.ApprovedHash, &j.ApprovedAt, &j.LastSession, &j.CreatedAt, &j.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func (s *Store) eventJobs(q string, args ...any) ([]*EventJob, error) {
	rows, err := s.db.Query(`SELECT `+eventJobCols+` FROM event_jobs WHERE `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*EventJob
	for rows.Next() {
		j, err := scanEventJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// EventJob is the job named name; sql.ErrNoRows when there is none.
func (s *Store) EventJob(name string) (*EventJob, error) {
	return scanEventJob(s.db.QueryRow(`SELECT `+eventJobCols+` FROM event_jobs WHERE name=?`, name))
}

func (s *Store) eventJobByID(id int64) (*EventJob, error) {
	return scanEventJob(s.db.QueryRow(`SELECT `+eventJobCols+` FROM event_jobs WHERE id=?`, id))
}

// EventJobs lists the jobs, of one event when event is not "".
func (s *Store) EventJobs(event string) ([]*EventJob, error) {
	if event != "" {
		return s.eventJobs(`event=? ORDER BY name`, event)
	}
	return s.eventJobs(`1=1 ORDER BY event, name`)
}

// SetEventJob creates or replaces a job. A new job, or one whose fields changed, is
// unapproved and gets a new revision, so a card raised before cannot approve it.
func (s *Store) SetEventJob(j *EventJob, by string) (changed bool, err error) {
	if err := j.Check(); err != nil {
		return false, err
	}
	now := time.Now().UnixMilli()
	old, err := s.EventJob(j.Name)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := s.db.Exec(`INSERT INTO event_jobs(name, event, owner_sub, page_id, section_id, kind, profile, folder, item, rev,
			created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?,1,?,?)`, j.Name, j.Event, j.Owner, j.Page, j.Section, j.Kind, j.Profile, j.Folder, j.Item, now, now)
		if err != nil {
			return false, err
		}
		j.ID, _ = res.LastInsertId()
		j.Rev, j.CreatedAt, j.UpdatedAt = 1, now, now
		s.Audit(by, "event_job_create", eventJobAudit(j))
		return true, nil
	case err != nil:
		return false, err
	case old.fields() == j.fields():
		*j = *old
		return false, nil
	}
	_, err = s.db.Exec(`UPDATE event_jobs SET event=?, owner_sub=?, page_id=?, section_id=?, kind=?, profile=?, folder=?, item=?,
		rev=rev+1, approved_version=0, approved_hash='', approved_at=0, updated_at=? WHERE id=?`,
		j.Event, j.Owner, j.Page, j.Section, j.Kind, j.Profile, j.Folder, j.Item, now, old.ID)
	if err != nil {
		return false, err
	}
	cur, err := s.eventJobByID(old.ID)
	if err != nil {
		return false, err
	}
	*j = *cur
	s.Audit(by, "event_job_change", eventJobAudit(j))
	return true, nil
}

// errEventJobTaken refuses a name that another user's job holds (names are unique).
var errEventJobTaken = errors.New("the job name is taken")

// setApprovedEventJob is SetEventJob for the owner's own form: in the same write the job is
// approved for the section version and text the owner saw. Another owner's job is refused.
func (s *Store) setApprovedEventJob(j *EventJob, version int64, hash, by string) (created bool, err error) {
	if err := j.Check(); err != nil {
		return false, err
	}
	if version <= 0 || hash == "" {
		return false, errors.New("an approval needs the section version and hash")
	}
	now := time.Now().UnixMilli()
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	old, err := scanEventJob(tx.QueryRow(`SELECT `+eventJobCols+` FROM event_jobs WHERE name=?`, j.Name))
	var id int64
	action, approve := "", true
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.Exec(`INSERT INTO event_jobs(name, event, owner_sub, page_id, section_id, kind, profile, folder, item, rev,
			approved_version, approved_hash, approved_at, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?,1,?,?,?,?,?)`,
			j.Name, j.Event, j.Owner, j.Page, j.Section, j.Kind, j.Profile, j.Folder, j.Item, version, hash, now, now, now)
		if err != nil {
			return false, err
		}
		id, _ = res.LastInsertId()
		action, created = "event_job_create", true
	case err != nil:
		return false, err
	case old.Owner != j.Owner:
		return false, errEventJobTaken
	case old.fields() == j.fields():
		id = old.ID
		approve = old.ApprovedVersion != version || old.ApprovedHash != hash
		if !approve {
			break
		}
		if _, err := tx.Exec(`UPDATE event_jobs SET approved_version=?, approved_hash=?, approved_at=? WHERE id=?`,
			version, hash, now, id); err != nil {
			return false, err
		}
	default:
		id = old.ID
		action = "event_job_change"
		if _, err := tx.Exec(`UPDATE event_jobs SET event=?, page_id=?, section_id=?, kind=?, profile=?, folder=?, item=?,
			rev=rev+1, approved_version=?, approved_hash=?, approved_at=?, updated_at=? WHERE id=?`,
			j.Event, j.Page, j.Section, j.Kind, j.Profile, j.Folder, j.Item, version, hash, now, now, id); err != nil {
			return false, err
		}
	}
	cur, err := scanEventJob(tx.QueryRow(`SELECT `+eventJobCols+` FROM event_jobs WHERE id=?`, id))
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	*j = *cur
	if action != "" {
		s.Audit(by, action, eventJobAudit(j))
	}
	if approve {
		s.Audit(by, "event_job_approve", fmt.Sprintf("%s rev=%d v=%d form", j.Name, j.Rev, version))
	}
	return created, nil
}

// RemoveEventJob deletes a job; false when there is none.
func (s *Store) RemoveEventJob(name, by string) (bool, error) {
	return s.removeEventJob(name, "", by)
}

// removeEventJob deletes a job of owner ("" = any owner); false when there is none.
func (s *Store) removeEventJob(name, owner, by string) (bool, error) {
	j, err := s.EventJob(name)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != "" && j.Owner != owner) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	res, err := s.db.Exec(`DELETE FROM event_jobs WHERE id=? AND owner_sub=?`, j.ID, j.Owner)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false, nil
	}
	s.Audit(by, "event_job_remove", eventJobAudit(j))
	return true, nil
}

// ownEventJobs are owner's jobs by event and name.
func (s *Store) ownEventJobs(owner string) ([]*EventJob, error) {
	return s.eventJobs(`owner_sub=? ORDER BY event, name`, owner)
}

func eventJobAudit(j *EventJob) string {
	return fmt.Sprintf("%s rev=%d event=%s owner=%s page=%s#%s kind=%s profile=%s folder=%s item=%d",
		j.Name, j.Rev, j.Event, j.Owner, j.Page, j.Section, j.Kind, j.Profile, j.Folder, j.Item)
}

// approveEventJob records an approved section version and text, only while the job is
// still at the revision the card showed.
func (s *Store) approveEventJob(id, rev, version int64, hash string) (bool, error) {
	res, err := s.db.Exec(`UPDATE event_jobs SET approved_version=?, approved_hash=?, approved_at=? WHERE id=? AND rev=?`,
		version, hash, time.Now().UnixMilli(), id, rev)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (s *Store) setEventJobSession(id int64, sid string) {
	_, _ = s.db.Exec(`UPDATE event_jobs SET last_session=? WHERE id=?`, sid, id)
}

// --- emits and the log

// claimEmit inserts (name, at) once; false and the earlier claim's id when it exists.
func (s *Store) claimEmit(name, at string) (id int64, fresh bool, err error) {
	res, err := s.db.Exec(`INSERT OR IGNORE INTO event_emits(name, at, received_at) VALUES(?,?,?)`, name, at, time.Now().UnixMilli())
	if err != nil {
		return 0, false, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		id, err = res.LastInsertId()
		return id, true, err
	}
	err = s.db.QueryRow(`SELECT id FROM event_emits WHERE name=? AND at=?`, name, at).Scan(&id)
	return id, false, err
}

func (s *Store) finishEmit(id int64) {
	_, _ = s.db.Exec(`UPDATE event_emits SET done_at=? WHERE id=?`, time.Now().UnixMilli(), id)
}

func (s *Store) emitDone(id int64) bool {
	var done int64
	_ = s.db.QueryRow(`SELECT done_at FROM event_emits WHERE id=?`, id).Scan(&done)
	return done != 0
}

// EventLogRow is one event_log row.
type EventLogRow struct {
	ID         int64  `json:"-"`
	Event      string `json:"event"`
	At         string `json:"at"`
	Job        string `json:"job,omitempty"`
	Outcome    string `json:"outcome"`
	Detail     string `json:"detail,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
}

func (s *Store) addEventLog(emitID int64, event, at string, j *EventJob, outcome, detail, sid, aid string) int64 {
	var jobID int64
	var job, owner string
	if j != nil {
		jobID, job, owner = j.ID, j.Name, j.Owner
	}
	now := time.Now().UnixMilli()
	res, err := s.db.Exec(`INSERT INTO event_log(emit_id, event, at, job_id, job, owner_sub, outcome, detail, session_id, approval_id, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, emitID, event, at, jobID, job, owner, outcome, detail, sid, aid, now, now)
	if err != nil {
		return 0
	}
	id, _ := res.LastInsertId()
	return id
}

func (s *Store) setEventLog(id int64, outcome, detail, sid string) {
	_, _ = s.db.Exec(`UPDATE event_log SET outcome=?, detail=?, session_id=?, updated_at=? WHERE id=?`,
		outcome, detail, sid, time.Now().UnixMilli(), id)
}

// settleCard moves the rows waiting on an approval card to its outcome.
func (s *Store) settleCard(approvalID, outcome, detail, sid string) {
	_, _ = s.db.Exec(`UPDATE event_log SET outcome=?, detail=?, session_id=?, updated_at=? WHERE approval_id=? AND outcome=?`,
		outcome, detail, sid, time.Now().UnixMilli(), approvalID, EventAwaiting)
}

const eventLogCols = `id, event, at, job, outcome, detail, session_id, approval_id, created_at, updated_at`

func (s *Store) eventLog(q string, args ...any) ([]EventLogRow, error) {
	rows, err := s.db.Query(`SELECT `+eventLogCols+` FROM event_log WHERE `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EventLogRow{}
	for rows.Next() {
		var r EventLogRow
		if err := rows.Scan(&r.ID, &r.Event, &r.At, &r.Job, &r.Outcome, &r.Detail, &r.SessionID, &r.ApprovalID, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// EventLog is the newest limit rows, of one event when event is not "", oldest first.
func (s *Store) EventLog(event string, limit int) ([]EventLogRow, error) {
	if limit <= 0 {
		limit = 50
	}
	q, args := `1=1`, []any{}
	if event != "" {
		q, args = `event=?`, []any{event}
	}
	rows, err := s.eventLog(q+` ORDER BY id DESC LIMIT ?`, append(args, limit)...)
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows, err
}

// ownEventLog is owner's newest limit rows, newest first.
func (s *Store) ownEventLog(owner string, limit int) ([]EventLogRow, error) {
	return s.eventLog(`owner_sub=? ORDER BY id DESC LIMIT ?`, owner, limit)
}

// lastJobLog is the newest row of a job; rows from before the job was created belong to
// an earlier job that had its id.
func (s *Store) lastJobLog(j *EventJob) *EventLogRow {
	rows, err := s.eventLog(`owner_sub=? AND job_id=? AND created_at>=? ORDER BY id DESC LIMIT 1`, j.Owner, j.ID, j.CreatedAt)
	if err != nil || len(rows) == 0 {
		return nil
	}
	return &rows[0]
}
