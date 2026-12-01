package kb_test

import (
	"context"
	"maps"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kb/kbtest"
)

func TestHueAssignmentSynthetic(t *testing.T) {
	// The mock-up's conflict case: two regions both dominated by violet.
	regions := []string{"x-a", "x-b", "x-c", "x-d"}
	votes := map[string]map[int]int{"x-a": {290: 8, 255: 1}, "x-b": {290: 6, 165: 2}, "x-c": {}, "x-d": {65: 1}}
	got, total := kb.AssignHues(regions, votes)
	if got["x-a"] != 290 || got["x-b"] != 165 || got["x-d"] != 65 || total != 11 {
		t.Fatalf("assign %v total %d", got, total)
	}
	for _, r := range []string{"x-a", "x-b", "x-d"} {
		if got["x-c"] == got[r] {
			t.Fatalf("x-c repeats a hue: %v", got)
		}
	}
}

func TestHueAssignmentFixtures(t *testing.T) {
	st := kbtest.WithFixtures(t)
	ctx := context.Background()
	ca, _ := st.Tree(ctx, kbtest.User, "ca")
	os, _ := st.Tree(ctx, kbtest.User, "os")
	// The first map takes the kit order; os follows from ca's hues, as the mock-up
	// build stored them.
	h, err := kb.DefaultHues.Assign(ctx, ca, nil)
	if err != nil || !maps.Equal(h, ca.Map.Hues) {
		t.Fatalf("ca %v %v, stored %v", h, err, ca.Map.Hues)
	}
	h, err = kb.DefaultHues.Assign(ctx, os, []*kb.MapTree{ca})
	if err != nil || !maps.Equal(h, os.Map.Hues) {
		t.Fatalf("os %v %v, stored %v", h, err, os.Map.Hues)
	}
	rep := kb.HueReport(os, []*kb.MapTree{ca})
	if len(rep) != 5 {
		t.Fatalf("report %+v", rep)
	}
	for _, r := range rep {
		if r.Region == "os-paging" && (r.Hue != 290 || r.VotesFor == 0) {
			t.Fatalf("paging %+v", r)
		}
	}
}
