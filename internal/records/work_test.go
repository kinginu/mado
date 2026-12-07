package records

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/toolname"
)

// Records stored as "issue" before the work type move to work with kind issue, with a
// revision; the name keeps working in queries and adds.
func TestIssueMigratesToWork(t *testing.T) {
	s := newStore(t)
	now := int64(1764547200000)
	for i, u := range []string{"u", "u", "owner-of-issue"} {
		if _, err := s.DB.Exec(`INSERT INTO records(user_id, type, ts, tz, local_date, data, text, source_kind, project, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`, u, "issue", now, "UTC", "2025-12-01",
			`{"title":"old `+string(rune('a'+i))+`","status":"active"}`, "old", SourceUI, "proj-a", now, now); err != nil {
			t.Fatal(err)
		}
	}
	// a user with their own type named issue keeps it
	js := `{"name":"issue","title":"Mine","fields":[{"key":"title","type":"text"},{"key":"status","type":"text"}]}`
	// made before issue became an alias, so stored directly
	if _, err := s.DB.Exec(`INSERT INTO record_types(user_id, name, json, created_at, updated_at) VALUES(?,?,?,?,?)`,
		"owner-of-issue", "issue", js, now, now); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(s.DB); err != nil {
		t.Fatal(err)
	}
	recs, _, err := s.Find("u", Query{Types: []string{"work"}})
	if err != nil || len(recs) != 2 {
		t.Fatalf("migrated: %v %v", recs, err)
	}
	if !strings.Contains(string(recs[0].Data), `"kind":"issue"`) || recs[0].Rev != 1 || recs[0].EditorKind != EditorJob {
		t.Fatalf("migrated record %s rev %d by %s", recs[0].Data, recs[0].Rev, recs[0].EditorKind)
	}
	if mine, _, _ := s.Find("owner-of-issue", Query{Types: []string{"issue"}}); len(mine) != 1 || mine[0].Type != "issue" {
		t.Fatalf("the own type's record moved: %v", mine)
	}
	// Migrating again changes nothing.
	if err := Migrate(s.DB); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := s.Find("u", Query{Types: []string{"work"}}); again[0].Rev != 1 {
		t.Fatal("a second migration wrote a revision")
	}
	// The alias: an add of "issue" is a work item of kind issue; a query of "issue" finds
	// only those, a query of "work" all kinds.
	if _, err := s.Add("u", "UTC", NewRecord{Type: "issue", Data: json.RawMessage(`{"title":"new","status":"planned"}`), SourceKind: SourceUI,
		Project: "proj-a"}, Editor{Kind: EditorUser}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("u", "UTC", NewRecord{Type: "work", Data: json.RawMessage(`{"kind":"task","title":"t","status":"planned"}`), SourceKind: SourceUI,
		Project: "proj-a"}, Editor{Kind: EditorUser}); err != nil {
		t.Fatal(err)
	}
	if is, _, _ := s.Find("u", Query{Types: []string{"issue"}}); len(is) != 3 {
		t.Fatalf("issue alias: %d records", len(is))
	}
	if all, _, _ := s.Find("u", Query{Types: []string{"work"}}); len(all) != 4 {
		t.Fatalf("work: %d records", len(all))
	}
	if ty, err := s.Type("u", "issue"); err != nil || ty.Name != "work" {
		t.Fatalf("issue type: %v %v", ty, err)
	}
	// A new user type cannot take the alias's name.
	other, _ := ParseType([]byte(strings.Replace(js, "Mine", "Other", 1)))
	if err := s.PutUserType("v", other, true); err == nil {
		t.Fatal("a user type took the alias name")
	}
}

// Attempts are managed: the generic record tools refuse to write them.
func TestAttemptIsManaged(t *testing.T) {
	s := newStore(t)
	r, err := s.Add("u", "UTC", NewRecord{Type: "attempt", Data: json.RawMessage(`{"item":1,"approach":"a","status":"ongoing"}`),
		SourceKind: SourceJob, Project: "proj-a"}, Editor{Kind: EditorJob})
	if err != nil {
		t.Fatal(err)
	}
	c := ChatTools{Store: s, Owner: "u", SessionID: "s1", TZ: "UTC", Project: "proj-a"}
	for _, call := range []struct{ tool, in string }{
		{toolname.RecordAdd, `{"type":"attempt","data":{"item":1,"approach":"b","status":"ongoing"}}`},
		{toolname.RecordUpdate, `{"id":` + itoa(int(r.ID)) + `,"data":{"status":"adopted"}}`},
		{toolname.RecordDelete, `{"id":` + itoa(int(r.ID)) + `}`},
	} {
		if _, err := c.Run(context.Background(), call.tool, json.RawMessage(call.in)); err == nil || !strings.Contains(err.Error(), toolname.RecordWrite) {
			t.Fatalf("%s: %v", call.tool, err)
		}
	}
	js := `{"name":"mine","title":"Mine","managed":true,"fields":[{"key":"a","type":"text"}]}`
	ty, _ := ParseType([]byte(js))
	if err := s.PutUserType("u", ty, true); err == nil {
		t.Fatal("a user type was managed")
	}
}
