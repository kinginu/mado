package records

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/toolname"
)

func TestProjectScopedIssue(t *testing.T) {
	s := newStore(t)
	s.CheckProject = func(user, id string) error {
		if id != "proj-a" && id != "proj-b" {
			return Error("no project page " + id)
		}
		return nil
	}
	data := json.RawMessage(`{"number":1,"title":"NaN in min","status":"active","upstream_prs":["#1","#2"],"bounty":true,"bounty_amount":1500}`)
	// A work item may stand without a project (the inbox); a project-scoped user type may not.
	if r, err := s.Add("u", "UTC", NewRecord{Type: "issue", Data: data, SourceKind: SourceUI}, Editor{Kind: EditorUser}); err != nil || r.Project != "" {
		t.Fatalf("an issue without a project: %v", err)
	}
	if _, err := s.Add("u", "UTC", NewRecord{Type: "issue", Data: data, SourceKind: SourceUI, Project: "nope"}, Editor{Kind: EditorUser}); err == nil {
		t.Fatal("an unknown project was accepted")
	}
	r, err := s.Add("u", "UTC", NewRecord{Type: "issue", Data: data, SourceKind: SourceUI, Project: "proj-a"}, Editor{Kind: EditorUser})
	if err != nil {
		t.Fatal(err)
	}
	if r.Project != "proj-a" {
		t.Fatalf("project %q", r.Project)
	}
	// Records of other types may carry a project or not.
	if _, err := s.Add("u", "UTC", NewRecord{Type: "weight", Data: json.RawMessage(`{"kg":70}`), SourceKind: SourceUI}, Editor{Kind: EditorUser}); err != nil {
		t.Fatal(err)
	}
	recs, _, err := s.Find("u", Query{Project: "proj-a"})
	if err != nil || len(recs) != 1 || recs[0].ID != r.ID {
		t.Fatalf("project filter: %v %v", recs, err)
	}
	b := "proj-b"
	r2, err := s.Update("u", r.ID, Patch{Project: &b}, Editor{Kind: EditorUser})
	if err != nil || r2.Project != "proj-b" {
		t.Fatalf("move: %v %v", r2, err)
	}
	empty := ""
	if r3, err := s.Update("u", r.ID, Patch{Project: &empty}, Editor{Kind: EditorUser}); err != nil || r3.Project != "" {
		t.Fatalf("a work item did not move to the inbox: %v", err)
	}
	if recs, _, _ := s.Find("u", Query{Types: []string{"work"}, NoProject: true}); len(recs) != 2 {
		t.Fatalf("no-project filter: %d", len(recs))
	}
	if _, err := s.Update("u", r.ID, Patch{Project: &b}, Editor{Kind: EditorUser}); err != nil {
		t.Fatal(err)
	}
	revs, _ := s.Revisions("u", r.ID)
	if len(revs) != 4 {
		t.Fatalf("revisions %d", len(revs))
	}

	// The tool defaults a project-scoped type to the session's project.
	c := ChatTools{Store: s, Owner: "u", SessionID: "s1", TZ: "UTC", Project: "proj-a"}
	res, err := c.Run(context.Background(), toolname.RecordAdd, json.RawMessage(`{"type":"issue","data":{"title":"t","status":"planned"}}`))
	if err != nil || !strings.Contains(res.Text, `"project":"proj-a"`) {
		t.Fatalf("record_add default project: %v %s", err, res.Text)
	}
	res, err = c.Run(context.Background(), toolname.RecordQuery, json.RawMessage(`{"type":"issue","project":"proj-b"}`))
	if err != nil || strings.Count(res.Text, `"id":`) != 1 {
		t.Fatalf("record_query project: %v %s", err, res.Text)
	}
}

// A user type created before a built-in of the same name keeps working.
func TestUserTypeShadowsLaterBuiltin(t *testing.T) {
	s := newStore(t)
	js := `{"name":"issue","title":"My issues","fields":[{"key":"what","type":"text","required":true}]}`
	if _, err := s.DB.Exec(`INSERT INTO record_types(user_id, name, json, created_at, updated_at) VALUES('u','issue',?,1,1)`, js); err != nil {
		t.Fatal(err)
	}
	ty, err := s.Type("u", "issue")
	if err != nil || ty.Title != "My issues" {
		t.Fatalf("type %v %v", ty, err)
	}
	ts, _ := s.Types("u")
	n := 0
	for _, x := range ts {
		if x.Name == "issue" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("issue listed %d times", n)
	}
	if _, err := s.Add("u", "UTC", NewRecord{Type: "issue", Data: json.RawMessage(`{"what":"x"}`), SourceKind: SourceUI}, Editor{Kind: EditorUser}); err != nil {
		t.Fatal(err)
	}
	if ty, _ := s.Type("v", "issue"); !ty.Builtin {
		t.Fatal("another user does not see the built-in")
	}
}
