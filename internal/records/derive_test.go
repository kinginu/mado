package records

import (
	"encoding/json"
	"testing"
	"time"
)

func TestDeriveIsIdempotentAndRespectsPeople(t *testing.T) {
	s := newStore(t)
	job := Editor{Kind: EditorJob}
	at := time.Date(2026, 11, 22, 8, 0, 0, 0, time.UTC)
	in := func(dur int) NewRecord {
		return NewRecord{Type: "stay", Data: json.RawMessage(`{"lat":35.6,"lon":139.7,"end":"2026-11-22T09:00:00Z","duration":` +
			itoa(dur) + `,"source":"detected"}`), When: MillisTS(at, "UTC"), SourceKind: SourceJob, SourceRef: "det:stay:1"}
	}
	r, res, err := s.Derive("alice", "UTC", in(3600), job)
	if err != nil || res != DeriveCreated || r.EditorKind != EditorJob {
		t.Fatalf("create: %v %v %+v", res, err, r)
	}
	if _, res, _ := s.Derive("alice", "UTC", in(3600), job); res != DeriveUnchanged {
		t.Errorf("same data: %v", res)
	}
	if r2, res, _ := s.Derive("alice", "UTC", in(3700), job); res != DeriveUpdated || r2.ID != r.ID || r2.Rev != 2 {
		t.Errorf("changed data: %v %+v", res, r2)
	}
	if _, _, err := s.Derive("alice", "UTC", in(3600), Editor{Kind: EditorUser}); err == nil {
		t.Error("a user editor derived a record")
	}
	// bob's ref space is his own.
	if _, res, _ := s.Derive("bob", "UTC", in(3600), job); res != DeriveCreated {
		t.Errorf("bob: %v", res)
	}
	// A person's correction is final: no update, and a deletion is not undone.
	if _, err := s.Update("alice", r.ID, Patch{Data: json.RawMessage(`{"place":"Gym"}`)}, Editor{Kind: EditorUser}); err != nil {
		t.Fatal(err)
	}
	if got, res, _ := s.Derive("alice", "UTC", in(9999), job); res != DeriveProtected || !got.Protected() {
		t.Errorf("after a user edit: %v", res)
	}
	if _, err := s.Delete("alice", r.ID, Editor{Kind: EditorUser}); err != nil {
		t.Fatal(err)
	}
	if got, res, _ := s.Derive("alice", "UTC", in(9999), job); res != DeriveProtected || got.DeletedAt == 0 {
		t.Errorf("after a user delete: %v %+v", res, got)
	}
	// A record a job deleted comes back with a restore revision.
	r3, _, _ := s.Derive("alice", "UTC", NewRecord{Type: "stay", Data: json.RawMessage(`{"lat":1,"lon":1,"end":"x","duration":1}`),
		When: MillisTS(at, "UTC"), SourceKind: SourceJob, SourceRef: "det:stay:2"}, job)
	s.Delete("alice", r3.ID, job)
	if got, res, _ := s.Derive("alice", "UTC", NewRecord{Type: "stay", Data: json.RawMessage(`{"lat":1,"lon":1,"end":"x","duration":1}`),
		When: MillisTS(at, "UTC"), SourceKind: SourceJob, SourceRef: "det:stay:2"}, job); res != DeriveRestored || got.DeletedAt != 0 {
		t.Errorf("restore: %v %+v", res, got)
	}
	// The time-range and source filters, and Purge.
	if rs, _, _ := s.Find("alice", Query{FromTS: at.UnixMilli(), ToTS: at.UnixMilli() + 1, SourceKinds: []string{SourceJob}, Deleted: true}); len(rs) != 2 {
		t.Errorf("ts range found %d", len(rs))
	}
	if rs, _, _ := s.Find("alice", Query{ToTS: at.UnixMilli()}); len(rs) != 0 {
		t.Errorf("ToTS is exclusive: %d", len(rs))
	}
	if n, err := s.Purge("bob", []int64{r.ID, r3.ID}); err != nil || n != 0 {
		t.Errorf("bob purged alice's records: %d %v", n, err)
	}
	if n, err := s.Purge("alice", []int64{r.ID, r3.ID}); err != nil || n != 2 {
		t.Errorf("purge: %d %v", n, err)
	}
	if _, err := s.Get("alice", r.ID); err == nil {
		t.Error("a purged record is still there")
	}
	var revs int
	s.DB.QueryRow(`SELECT COUNT(*) FROM record_revisions WHERE record_id IN (?,?)`, r.ID, r3.ID).Scan(&revs)
	if revs != 0 {
		t.Errorf("%d revisions left", revs)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }
