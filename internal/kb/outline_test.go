package kb_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kb/kbtest"
)

func outlineOf(t *testing.T, st *kb.Store, r kb.Reader, budget int) string {
	t.Helper()
	s, err := kb.NewOutliner(st, kb.NewAccess(st)).Outline(context.Background(), r, budget)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOutlineDeterministicAndBudget(t *testing.T) {
	st := kbtest.WithFixtures(t)
	r := kb.Reader{UserID: kbtest.User, Provider: "anthropic", Scope: kb.ReaderScope{Mode: "normal"}}
	full := outlineOf(t, st, r, kb.MaxOutlineBudget)
	if full != outlineOf(t, st, r, kb.MaxOutlineBudget) {
		t.Fatal("two outlines differ")
	}
	if !strings.HasPrefix(full, kb.OutlineLegend+"\n") || !strings.Contains(full, "\n## map ca ") || !strings.Contains(full, "\n## map os ") {
		t.Fatalf("outline head:\n%s", full[:400])
	}
	if strings.Contains(full, "nodes below level") {
		t.Errorf("the whole outline fits 8000 tokens but was cut")
	}
	for _, line := range []string{"\n  vm-tlb TLB puk (+3)\n", "\n   vm-tlb TLB puk\n", "\n  c-address アドレスの分解 {parts} puk"} {
		if !strings.Contains(full, line) && !strings.Contains(outlineOf(t, st, r, 1500), line) {
			t.Errorf("missing %q", line)
		}
	}
	for _, b := range []int{200, 500, 1000, 1500, 2000} {
		s := outlineOf(t, st, r, b)
		if s != outlineOf(t, st, r, b) {
			t.Errorf("budget %d not deterministic", b)
		}
		// Top levels always stay: every region of both maps.
		for _, region := range []string{"\n perf ", "\n vm ", "\n mp ", "\n os-as ", "\n os-protect "} {
			if !strings.Contains(s, region) {
				t.Errorf("budget %d lost region %q", b, region)
			}
		}
		if est := kb.EstimateTokens(s); est > b && !strings.Contains(s, "over its budget") {
			t.Errorf("budget %d: estimated %d tokens", b, est)
		}
		t.Logf("budget %5d: %5d bytes, ~%4d tokens", b, len(s), kb.EstimateTokens(s))
	}
	// The larger map is pruned first: at 1500 ca is cut, os is whole.
	s := outlineOf(t, st, r, 1500)
	if !strings.Contains(s, "kb_map map=ca") || strings.Contains(s, "kb_map map=os root") || !strings.Contains(s, "vm-fault-restart") {
		t.Errorf("pruning order:\n%s", s)
	}
	if os.Getenv("KB_SHOW_OUTLINE") != "" {
		t.Log("\n" + s)
	}
}

func TestOutlineHidesNeverAndMarksAsk(t *testing.T) {
	ctx := context.Background()
	st := kbtest.WithFixtures(t)
	u := kbtest.User
	r := kb.Reader{UserID: u, Provider: "anthropic", Scope: kb.ReaderScope{Mode: "normal"}}
	if err := st.SetBranchLabel(ctx, u, "ca", "ms", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	if err := st.SetBranchLabel(ctx, u, "ca", "mp", kb.LabelAsk); err != nil {
		t.Fatal(err)
	}
	s := outlineOf(t, st, r, kb.MaxOutlineBudget)
	for _, gone := range []string{"記憶装置と信頼性", "ms-raid", "RAID", "ms-memtech"} {
		if strings.Contains(s, gone) {
			t.Errorf("never branch leaked %q", gone)
		}
	}
	if !strings.Contains(s, "\n mp マルチプロセッサ [ask]\n") || strings.Contains(s, "mp-coherence") {
		t.Errorf("ask branch:\n%s", s)
	}
	// Node counts do not betray the hidden branch either: 155 minus ms's 23 and mp's 15 below.
	if strings.Contains(s, "| 155 nodes") {
		t.Errorf("count includes hidden nodes")
	}
	// Scope: restricted to os shows only os; none shows nothing.
	if s := outlineOf(t, st, kb.Reader{UserID: u, Scope: kb.ReaderScope{Mode: "restricted", Maps: []string{"os"}}}, 1500); strings.Contains(s, "map ca") || !strings.Contains(s, "map os") {
		t.Errorf("restricted:\n%s", s)
	}
	if s := outlineOf(t, st, kb.Reader{UserID: u, Scope: kb.ReaderScope{Mode: "none"}}, 1500); strings.Contains(s, "## map") {
		t.Errorf("none:\n%s", s)
	}
	// A page labelled never loses its p flag on the node that links to it.
	if err := st.SetPageLabel(ctx, u, "tlb", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	if s := outlineOf(t, st, r, kb.MaxOutlineBudget); strings.Contains(s, "vm-tlb TLB p") {
		t.Errorf("never page still flagged")
	}
}

func TestEstimateTokensAndLabel(t *testing.T) {
	if n := kb.EstimateTokens("TLB ミス"); n != 4 { // 4 ASCII × 0.35 + 3 wide × 0.85 = 3.95
		t.Errorf("estimate %d", n)
	}
	for _, c := range [][3]string{{"変換索引バッファ", "TLB", "変換索引バッファ (TLB)"}, {"TLB ミス", "TLB miss", "TLB ミス"},
		{"ページテーブル", "Page table", "ページテーブル"}, {"", "Cache", "Cache"}} {
		if got := kb.Label(c[0], c[1]); got != c[2] {
			t.Errorf("Label(%q, %q) = %q", c[0], c[1], got)
		}
	}
}

func TestSectionsIn(t *testing.T) {
	text := "# T {#p}\nmeta\n\n## 概要 {#summary v=3}\n\naaa\n\n## 要点 {#checkpoints v=4}\n\n1. x\n\n### 部分 {#part-a role=part v=2}\n\nbbb\n\n## 関連 {#related}\n"
	if got := strings.Join(kb.SectionsIn(text, 0, len(text)), ","); got != "summary,checkpoints,part-a" {
		t.Errorf("all %s", got)
	}
	from := strings.Index(text, "1. x")
	if got := strings.Join(kb.SectionsIn(text, from, from+3), ","); got != "checkpoints" {
		t.Errorf("inside %s", got)
	}
}

func TestGuide(t *testing.T) {
	doc, err := os.ReadFile("../../docs/page-vocabulary.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(doc) != kb.VocabularyDoc() {
		t.Fatal("internal/kb/tools_vocabulary.md differs from docs/page-vocabulary.md: run go generate ./internal/kb")
	}
	idx, err := kb.Guide("")
	if err != nil || !strings.Contains(idx, "checkpoints") || !strings.Contains(idx, "type:concept") {
		t.Fatalf("index %v\n%s", err, idx)
	}
	for _, topic := range kb.GuideTopics() {
		s, err := kb.Guide(topic)
		if err != nil || len(strings.TrimSpace(s)) < 80 || len(s) > 8<<10 {
			t.Errorf("topic %s: %v, %d bytes", topic, err, len(s))
		}
	}
	cp, _ := kb.Guide("checkpoints")
	if !strings.Contains(cp, "bad (a topic in disguise)") || !strings.Contains(cp, "good (the content itself)") {
		t.Errorf("checkpoints topic lacks the pair:\n%s", cp)
	}
	ty, _ := kb.Guide("type:concept")
	if !strings.Contains(ty, "pitfalls? 注意点") || !strings.Contains(ty, `<article data-type="concept">`) {
		t.Errorf("type topic:\n%s", ty)
	}
	if _, err := kb.Guide("nope"); err == nil {
		t.Error("unknown topic accepted")
	}
	out := kb.FormatProblems([]kb.Problem{{Line: 3, Severity: "error", Code: "checkpoints-count", Section: "checkpoints", Message: "2 points"},
		{Line: 4, Severity: "warning", Code: "point-statement", Section: "checkpoints", Message: "ends in こと"}})
	if !strings.Contains(out, "1 error(s), 1 warning(s)") || !strings.Contains(out, "error section=checkpoints line=3 checkpoints-count: 2 points") ||
		!strings.Contains(out, "- point-statement: each 要点 is a complete statement") {
		t.Errorf("problems:\n%s", out)
	}
}
