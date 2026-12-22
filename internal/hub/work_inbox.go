package hub

import (
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/inbox"
	"github.com/kinginu/mado/internal/records"
)

// Tasks are work items (DESIGN §39.12): the inbox digest's proposals and the tasks
// people and models add become work records of kind task. One without a project is
// in the inbox. The old inbox_tasks rows are copied once and left as they are.

// inboxTaskStatus maps an inbox task's state to a work item's status.
var inboxTaskStatus = map[string]string{inbox.TaskProposed: "proposed", inbox.TaskOpen: "planned",
	inbox.TaskDone: "done", inbox.TaskDismissed: "closed"}

// inboxTaskRef is the source_ref of a work item copied from an inbox task.
func inboxTaskRef(id int64) string { return "inbox_task:" + strconv.FormatInt(id, 10) }

func inboxLinks(ids []int64) []string {
	out := []string{}
	for _, id := range ids {
		out = append(out, "inbox:"+strconv.FormatInt(id, 10))
	}
	return out
}

// saveInboxTask stores a task the inbox digest proposed as a work item in the inbox.
func (h *Hub) saveInboxTask(owner, title, body string, digestID int64, itemIDs []int64) (int64, error) {
	if h.records == nil {
		return 0, fmt.Errorf("records are off")
	}
	if id := h.proposedFor(owner, itemIDs); id != 0 {
		return 0, fmt.Errorf("work item #%d already proposes a task for these items; do not propose it again", id)
	}
	d := map[string]any{"kind": "task", "title": title, "status": "proposed", "updated": h.today(owner)}
	if body != "" {
		d["summary"] = body
	}
	if len(itemIDs) > 0 {
		d["links"] = inboxLinks(itemIDs)
	}
	data, _ := json.Marshal(d)
	r, err := h.records.Add(owner, h.userTZ(owner), records.NewRecord{Type: workType, Data: data, SourceKind: records.SourceJob,
		SourceRef: "inbox_digest:" + strconv.FormatInt(digestID, 10)}, records.Editor{Kind: records.EditorJob})
	if err != nil {
		return 0, err
	}
	return r.ID, nil
}

// proposedFor is a proposed work item whose inbox links are exactly these items, 0 when none.
func (h *Hub) proposedFor(owner string, itemIDs []int64) int64 {
	if len(itemIDs) == 0 {
		return 0
	}
	want := map[string]bool{}
	for _, l := range inboxLinks(itemIDs) {
		want[l] = true
	}
	rows, err := h.store.db.Query(`SELECT id, data FROM records WHERE user_id=? AND type=? AND deleted_at=0
		AND json_extract(data,'$.status')='proposed' AND data LIKE ?`, owner, workType, `%"`+inboxLinks(itemIDs[:1])[0]+`"%`)
	if err != nil {
		return 0
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var data string
		if rows.Scan(&id, &data) != nil {
			continue
		}
		var d struct {
			Links []string `json:"links"`
		}
		_ = json.Unmarshal([]byte(data), &d)
		got := map[string]bool{}
		for _, l := range d.Links {
			if strings.HasPrefix(l, "inbox:") {
				got[l] = true
			}
		}
		if len(got) == len(want) && maps.EqualFunc(got, want, func(a, b bool) bool { return a == b }) {
			return id
		}
	}
	return 0
}

// inboxTaskWorkID is the work item an inbox task was copied to, 0 when none.
func (h *Hub) inboxTaskWorkID(owner string, taskID int64) int64 {
	var id int64
	_ = h.store.db.QueryRow(`SELECT id FROM records WHERE user_id=? AND source_ref=? ORDER BY id LIMIT 1`, owner, inboxTaskRef(taskID)).Scan(&id)
	return id
}

// migrateInboxTasks copies every inbox task without a work item to one, with a
// revision by job; it runs at every start and copies nothing twice.
func (h *Hub) migrateInboxTasks() {
	if h.records == nil || h.inbox == nil {
		return
	}
	rows, err := h.store.db.Query(`SELECT DISTINCT owner_sub FROM inbox_tasks`)
	if err != nil {
		return
	}
	var owners []string
	for rows.Next() {
		var o string
		if rows.Scan(&o) == nil && o != "" {
			owners = append(owners, o)
		}
	}
	rows.Close()
	n := 0
	for _, owner := range owners {
		ts, err := h.inbox.store.Tasks(owner, "", 1<<30)
		if err != nil {
			continue
		}
		for _, t := range ts {
			if h.inboxTaskWorkID(owner, t.ID) != 0 {
				continue
			}
			d := map[string]any{"kind": "task", "title": t.Title, "status": inboxTaskStatus[t.State]}
			if d["status"] == "" {
				d["status"] = "planned"
			}
			if t.Body != "" {
				d["summary"] = t.Body
			}
			if t.Due != "" {
				d["due"] = t.Due[:min(len(t.Due), 10)]
			}
			if len(t.ItemIDs) > 0 {
				d["links"] = inboxLinks(t.ItemIDs)
			}
			when := records.When{}
			if tm, err := time.Parse(time.RFC3339, t.CreatedAt); err == nil {
				when.TS, _ = json.Marshal(tm.UTC().Format(time.RFC3339))
				d["updated"] = tm.In(h.ownerLoc(owner)).Format("2006-01-02")
			}
			data, _ := json.Marshal(d)
			if _, err := h.records.Add(owner, h.userTZ(owner), records.NewRecord{Type: workType, Data: data, When: when,
				SourceKind: records.SourceJob, SourceRef: inboxTaskRef(t.ID)}, records.Editor{Kind: records.EditorJob}); err != nil {
				h.log.Warn("inbox task to work item", "task", t.ID, "err", err)
				continue
			}
			n++
		}
	}
	if n > 0 {
		h.log.Info("inbox tasks copied to work items", "n", n)
	}
}

func (h *Hub) ownerLoc(owner string) *time.Location {
	if loc, err := records.LoadZone(h.userTZ(owner)); err == nil && loc != nil {
		return loc
	}
	return time.UTC
}
