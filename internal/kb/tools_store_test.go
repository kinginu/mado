package kb_test

import (
	"context"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kb/kbtest"
)

// A change of labels, rules or scope forgets continuation handles: their text was
// cleared under the old access.
func TestHandlesDroppedOnAccessChange(t *testing.T) {
	ctx := context.Background()
	st := kbtest.WithFixtures(t)
	u := kbtest.User
	put := func(session string) string {
		t.Helper()
		h, err := st.PutHandle(ctx, u, session, "", "outline text")
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	live := func(session, h string) bool {
		_, err := st.GetHandle(ctx, u, session, h)
		return err == nil
	}
	changes := []struct {
		name string
		fn   func() error
	}{
		{"branch label", func() error { return st.SetBranchLabel(ctx, u, "ca", "ms", kb.LabelAsk) }},
		{"branch label removed", func() error { return st.SetBranchLabel(ctx, u, "ca", "ms", "") }},
		{"page label", func() error { return st.SetPageLabel(ctx, u, "tlb", kb.LabelNever) }},
		{"type label", func() error { return st.SetTypeLabel(ctx, u, "meal", kb.LabelAsk) }},
		{"provider rule", func() error {
			return st.SetProviderRule(ctx, u, kb.ProviderRule{Provider: "*", SubjectKind: "label", Subject: "ask", Effect: kb.LabelNever})
		}},
		{"provider rule removed", func() error {
			return st.SetProviderRule(ctx, u, kb.ProviderRule{Provider: "*", SubjectKind: "label", Subject: "ask"})
		}},
	}
	for _, c := range changes {
		a, b := put("s1"), put("s2")
		if err := c.fn(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if live("s1", a) || live("s2", b) {
			t.Errorf("%s: a handle survived", c.name)
		}
	}
	// A scope change forgets only that session's handles.
	a, b := put("s1"), put("s2")
	if err := st.SetSessionScope(ctx, u, kb.SessionScope{SessionID: "s1", Scope: kb.ScopeNone}); err != nil {
		t.Fatal(err)
	}
	if live("s1", a) || !live("s2", b) {
		t.Errorf("scope change: s1 %v s2 %v", live("s1", a), live("s2", b))
	}
}
