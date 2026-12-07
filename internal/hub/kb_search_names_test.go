package hub

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/toolname"
)

// plainPageHTML is a page body without any of the words searched for.
const plainPageHTML = `<article data-type="concept"><header><h1>覚え書き</h1></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>小さな覚え書き．</p></section>
<section id="checkpoints" data-role="checkpoints"><h2>要点</h2><ul><li>一つ目．</li></ul></section>
<section id="definition" data-role="definition"><h2>定義</h2><p>短い説明．</p></section>
<section id="sources" data-role="sources"><h2>出典</h2><ul><li>手元．</li></ul></section>
</article>`

// newNamedPages adds pages whose names, not their bodies, carry the search words.
func newNamedPages(t *testing.T, x *kbx) {
	t.Helper()
	ctx := context.Background()
	st := x.h.kb.store
	for _, p := range []kb.NewPage{
		{ID: "a-diary-index", Path: "a/Diary index", Title: "Diary index"},
		{ID: "diary", Path: "日記/Diary", Title: "Diary"},
		{ID: "fpu-rnd", Path: "notes/FPU rounding", Title: "FPU rounding"},
		{ID: "shoot", Path: "門/話", Title: "シュートダウン の話"},
		{ID: "mood", Path: "日記/Mood log", Title: "Mood log", Label: kb.LabelAsk},
		{ID: "vault", Path: "日記/Vault keys", Title: "Vault keys", Label: kb.LabelNever},
	} {
		p.HTML = plainPageHTML
		if _, err := st.CreatePage(ctx, "local", p, kb.Author{Kind: kb.ActorPerson}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSearchPagesByName: page search finds a page by its id, title or path, ranks
// such hits above body hits, and keeps ask pages to a handle and title, never pages out.
func TestSearchPagesByName(t *testing.T) {
	x := newKBX(t)
	newNamedPages(t, x)
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	s := x.ok(t, sid, toolname.Search, `{"store":"pages","q":"diary"}`, "2 page(s)", "page:diary Diary | 日記/Diary")
	// An exact id or title ranks above a page that sorts earlier by path.
	if !strings.HasPrefix(strings.SplitN(s, "\n", 3)[1], "page:diary ") {
		t.Errorf("exact id not first:\n%s", s)
	}
	for _, q := range []string{"fpu", "rounding", "FPU rounding", "notes"} {
		x.ok(t, sid, toolname.Search, `{"store":"pages","q":"`+q+`"}`, "page:fpu-rnd FPU rounding | notes/FPU rounding")
	}
	// A title hit comes before body hits that sort earlier by path.
	s = x.ok(t, sid, toolname.Search, `{"store":"pages","q":"シュートダウン"}`, "page:tlb ")
	if i, j := strings.Index(s, "page:shoot "), strings.Index(s, "page:tlb "); i < 0 || i > j {
		t.Errorf("title hit not first:\n%s", s)
	}
	// Ask: handle and title only, also when found by title.
	s = x.ok(t, sid, toolname.Search, `{"store":"pages","q":"mood"}`, "page:mood [ask] Mood log\n")
	if strings.Contains(s, "要点1") || strings.Contains(s, "#") || strings.Contains(s, "日記/") {
		t.Errorf("ask hit shows content: %s", s)
	}
	// Never: absent by title, id and path.
	for _, q := range []string{"vault", "Vault keys", "日記/Vault"} {
		if s := x.ok(t, sid, toolname.Search, `{"store":"pages","q":"`+q+`"}`, "0 page(s)"); strings.Contains(s, "page:vault") {
			t.Errorf("never page listed for %q: %s", q, s)
		}
	}
}

// TestSearchPagesList: an empty q with store=pages lists the newest pages under the
// access labels, narrows by prefix, and continues a long list by handle.
func TestSearchPagesList(t *testing.T) {
	x := newKBX(t)
	newNamedPages(t, x)
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	s := x.ok(t, sid, toolname.Search, `{"store":"pages"}`, "newest first\n", "page:diary Diary | 日記/Diary", "page:mood [ask] Mood log\n", "page:tlb ")
	if strings.Contains(s, "vault") || strings.Contains(s, "要点1") {
		t.Errorf("listing: %s", s)
	}
	s = x.ok(t, sid, toolname.Search, `{"store":"pages","prefix":"日記"}`, "2 page(s), newest first\n", "page:diary ", "page:mood ")
	if strings.Contains(s, "page:tlb") {
		t.Errorf("prefix listing: %s", s)
	}
	x.ok(t, sid, toolname.Search, `{"store":"pages","limit":1}`, "1 page(s), newest first\n")
	// A list longer than one result carries a continuation handle.
	st := x.h.kb.store
	long := strings.Repeat("長い題名", 20)
	for i := range 120 {
		np := kb.NewPage{ID: fmt.Sprintf("bulk-%03d", i), Path: fmt.Sprintf("bulk/%03d", i), Title: long, HTML: plainPageHTML}
		if _, err := st.CreatePage(context.Background(), "local", np, kb.Author{Kind: kb.ActorPerson}); err != nil {
			t.Fatal(err)
		}
	}
	s = x.ok(t, sid, toolname.Search, `{"store":"pages","prefix":"bulk"}`, "120 page(s), newest first\n", "[more: read handle=more:")
	h := s[strings.LastIndex(s, "handle=")+len("handle="):]
	h = strings.Fields(h)[0]
	cur := strings.SplitN(s[strings.LastIndex(s, "cursor=")+len("cursor="):], "]", 2)[0]
	x.ok(t, sid, toolname.Read, `{"handle":"`+h+`","cursor":`+cur+`}`, "page:bulk-")
}
