package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/toolname"
)

// The knowledge tools (DESIGN §33.19) end to end: through the Claude Code relay with a
// fake worker, and through the lightweight runner with a scripted model.

type kbx struct {
	*m31
	n int
}

func newKBX(t *testing.T) *kbx {
	t.Helper()
	x := newM31(t, allCaps)
	if err := kb.LoadFixtures(context.Background(), x.store.KBStore(), "local", nil); err != nil {
		t.Fatal(err)
	}
	return &kbx{m31: x}
}

// call runs a hub tool from a Claude Code session, as the mado MCP server does.
func (x *kbx) call(t *testing.T, sid, name, args string) *proto.ToolResult {
	t.Helper()
	x.n++
	id := fmt.Sprintf("k%d", x.n)
	x.fw.send(&proto.ToolCall{SessionID: sid, CallID: id, Name: name, Args: json.RawMessage(args)})
	for {
		if r := x.fw.next(proto.TToolResult).(*proto.ToolResult); r.CallID == id {
			return r
		}
	}
}

func (x *kbx) ok(t *testing.T, sid, name, args string, want ...string) string {
	t.Helper()
	r := x.call(t, sid, name, args)
	if r.IsError {
		t.Fatalf("%s %s: %s", name, args, r.Content)
	}
	for _, w := range want {
		if !strings.Contains(r.Content, w) {
			t.Fatalf("%s %s: no %q in\n%s", name, args, w, r.Content)
		}
	}
	return r.Content
}

func (x *kbx) fails(t *testing.T, sid, name, args string, want ...string) string {
	t.Helper()
	r := x.call(t, sid, name, args)
	if !r.IsError {
		t.Fatalf("%s %s succeeded: %s", name, args, r.Content)
	}
	for _, w := range want {
		if !strings.Contains(r.Content, w) {
			t.Fatalf("%s %s: no %q in\n%s", name, args, w, r.Content)
		}
	}
	return r.Content
}

func (x *kbx) approve(t *testing.T, ev json.RawMessage, scope string) {
	t.Helper()
	var card struct {
		ApprovalID string `json:"approval_id"`
	}
	json.Unmarshal(ev, &card)
	if card.ApprovalID == "" {
		t.Fatalf("no card in %s", ev)
	}
	body := map[string]any{"decision": "approve", "scope": scope}
	if scope == "reject" {
		body = map[string]any{"decision": "reject", "reason": "not now"}
	}
	var a map[string]any
	if c := x.do(t, "POST", "/api/approvals/"+card.ApprovalID, body, &a); c != 200 {
		t.Fatalf("decide %d %v", c, a)
	}
}

func jsonArgs(v any) string { b, _ := json.Marshal(v); return string(b) }

func (x *kbx) sectionVersion(t *testing.T, page, sec string) int64 {
	t.Helper()
	s, err := x.h.kb.store.GetSection(context.Background(), "local", page, sec)
	if err != nil {
		t.Fatal(err)
	}
	return s.Version
}

func TestKBToolsRelayReadWriteAndMore(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription", "main_model": "sonnet"})

	x.ok(t, sid, toolname.KBOutline, `{}`, kb.OutlineLegend, "## map ca ", "## map os ", "  os-translate 変換の流れ {seq} k")
	x.ok(t, sid, toolname.KBGuide, `{}`, "guide topics", "type:concept", "record-types")
	x.ok(t, sid, toolname.KBGuide, `{"topic":"workflow"}`, "read handle=outline", "never invent one")
	m := x.ok(t, sid, toolname.KBMap, `{"map":"os","root":"os-translate"}`, "map os OS のメモリ管理", " vm-tlb TLB puk -> tlb v", "vm-fault-restart")
	if strings.Contains(m, "os-replace") {
		t.Errorf("subtree leaked a sibling branch:\n%s", m)
	}
	x.ok(t, sid, toolname.KBMap, `{"map":"ca","depth":1}`, "\n perf 性能と評価 k (+")
	x.fails(t, sid, toolname.KBMap, `{"map":"nope"}`, "not found")

	read := x.ok(t, sid, toolname.KBRead, `{"page":"tlb"}`, "[page tlb v", "# TLB {#tlb}", "## 注意点 {#pitfalls v=", "## 関連 {#related}",
		"地図 os OS のメモリ管理: OS のメモリ管理 > ページング > 変換の流れ > TLB", "- 子: item:vm-tlb-miss TLB ミス")
	if len(read) > kbResultCap {
		t.Errorf("read %d bytes", len(read))
	}
	x.ok(t, sid, toolname.KBRead, `{"page":"tlb","section":"pitfalls"}`, "## 注意点 {#pitfalls v=")
	x.fails(t, sid, toolname.KBRead, `{"page":"nope"}`, "not found: no page nope")
	x.ok(t, sid, toolname.KBSearch, `{"q":"シュートダウン"}`, "tlb TLB | 講義/CS6290/仮想記憶/TLB", " 要点1: ", "#")

	// Every read is audited with the session, model and provider.
	reads, _ := x.h.kb.store.ReadAudit(ctx, "local", sid, "", 0)
	if len(reads) != 3 || reads[0].Provider != ProviderAnthropic || reads[0].Model != "sonnet" || reads[0].Summary != "search: lead and snippets" ||
		reads[2].Summary != "read" || len(reads[2].Sections) < 10 || strings.Join(reads[1].Sections, ",") != "pitfalls" {
		t.Errorf("reads %+v", reads)
	}
	var audit struct {
		Reads    []kb.ReadAuditRow
		Sessions map[string]string
	}
	if x.getJSON(t, "/api/kb/access/audit/pages/tlb", &audit); len(audit.Reads) != 4 || audit.Reads[0].SessionID != sid || audit.Reads[3].SessionID != "s-1120a" {
		t.Errorf("page audit %+v", audit)
	}
	if si, err := x.h.kb.store.Session(ctx, "local", sid); err != nil || si.Provider != ProviderAnthropic {
		t.Errorf("kb session %+v %v", si, err)
	}

	// Patches: a stale version comes back with the current text, a checker problem
	// with its rule, then a good one is saved as the model's.
	stale := x.fails(t, sid, toolname.KBPatch, jsonArgs(map[string]any{"page": "tlb", "summary": "x", "patches": []any{
		map[string]any{"op": "replace", "id": "pitfalls", "version": 999, "html": `<section id="pitfalls" data-role="pitfalls"><h2>注意点</h2><p>x</p></section>`}}}),
		"stale version: nothing was saved", "section pitfalls is now v", "## 注意点 {#pitfalls v=", "TLB ミスとページフォールトを混同しない")
	_ = stale
	x.fails(t, sid, toolname.KBPatch, jsonArgs(map[string]any{"page": "tlb", "summary": "x", "patches": []any{
		map[string]any{"op": "insert", "after": "pitfalls", "html": `<section id="pitfalls-2" data-role="pitfalls"><h2>注意点</h2><p>重複．</p></section>`}}}),
		"the page was not saved", "section-repeated: section role pitfalls appears 2 times", "rules:\n- section-repeated: this role may appear once")
	x.fails(t, sid, toolname.KBPatch, `{"page":"tlb","summary":"x","patches":[{"op":"replace","id":"pitfalls","html":"<section></section>"}]}`, "version is required")
	v := x.sectionVersion(t, "tlb", "pitfalls")
	newPit := `<section id="pitfalls" data-role="pitfalls">
  <h2>注意点</h2>
  <ul>
    <li>TLB ミスとページフォールトを混同しない．</li>
    <li>大きいページは TLB の到達範囲を広げるが，内部断片化を増やす．</li>
  </ul>
</section>`
	saved := x.ok(t, sid, toolname.KBPatch, jsonArgs(map[string]any{"page": "tlb", "summary": "大きいページの注意を追加",
		"patches": []any{map[string]any{"op": "replace", "id": "pitfalls", "version": v, "html": newPit}}}), "saved page tlb v", "changed: ", "pitfalls v")
	_ = saved
	vs, _ := x.h.kb.store.Versions(ctx, "local", "tlb")
	if last := vs[0]; last.AuthorKind != kb.ActorModel || last.Model != "sonnet" || last.SessionID != sid {
		t.Errorf("version %+v", last)
	}
	if unread, _ := x.h.kb.store.UnreadSections(ctx, "local", "tlb"); !strings.Contains(strings.Join(unread, ","), "pitfalls") {
		t.Errorf("the model's section is not unread for the person: %v", unread)
	}

	// A big page: created from sections, capped at 16 KB with a handle for the rest.
	var body strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&body, "<p>段落 %d：仮想記憶の長い説明はページテーブルと TLB とページフォールトの関係を順に述べる．</p>\n", i)
	}
	created := x.ok(t, sid, toolname.KBPageCreate, jsonArgs(map[string]any{"type": "concept", "id": "vm-long", "path": "講義/CS6290/仮想記憶/長い説明",
		"title": "長い説明", "item": "vm-tlb", "summary": "長いページ", "sections": []string{
			`<section id="summary" data-role="summary"><h2>概要</h2><p>長い説明のページである．</p></section>`,
			`<section id="checkpoints" data-role="checkpoints"><h2>要点</h2><ul><li>TLB は変換をキャッシュするので速い．</li><li>ミスするとページテーブルを読む．</li><li>フォールトはページがないときに起こる．</li></ul></section>`,
			`<section id="definition" data-role="definition"><h2>定義</h2>` + body.String() + `</section>`}}),
		"created page vm-long v1", "section versions: checkpoints v1, definition v1, sources v1, summary v1", "empty-section")
	_ = created
	big := x.call(t, sid, toolname.KBRead, `{"page":"vm-long"}`)
	if big.IsError || len(big.Content) > kbResultCap || !strings.Contains(big.Content, "[more: read handle=more:h-") {
		t.Fatalf("capped read %d %s", len(big.Content), big.Content[max(0, len(big.Content)-200):])
	}
	var handle string
	var cursor int
	fmt.Sscanf(big.Content[strings.LastIndex(big.Content, "[more: "):], "[more: read handle=more:%s cursor=%d]", &handle, &cursor)
	rest := x.ok(t, sid, toolname.KBMore, jsonArgs(map[string]any{"handle": handle, "cursor": cursor}), "段落 199", "## 出典 {#sources v=1}")
	if strings.Contains(rest, "[more:") {
		t.Errorf("rest is cut again")
	}
	other, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	x.fails(t, other, toolname.KBMore, jsonArgs(map[string]any{"handle": handle, "cursor": cursor}), "not found: no handle")
	x.store.db.Exec(`UPDATE kb_tool_handles SET created_at=created_at-? WHERE handle=?`, kb.HandleTTL+1, handle)
	x.fails(t, sid, toolname.KBMore, jsonArgs(map[string]any{"handle": handle, "cursor": cursor}), "handles last one hour")
	reads, _ = x.h.kb.store.ReadAudit(ctx, "local", sid, "vm-long", 0)
	if len(reads) != 2 || reads[0].Summary != "read: more" || strings.Join(reads[1].Sections, ",") != "checkpoints,definition,summary" {
		t.Errorf("long reads %+v", reads)
	}

	// Items: find, create, update, link a section through a version-guarded patch.
	x.ok(t, sid, toolname.KBItem, `{"op":"find","q":"TLB"}`, "vm-tlb TLB", "maps: ca,os", "page: tlb")
	x.ok(t, sid, toolname.KBItem, `{"op":"find","q":"ヒュージ"}`, "no items match")
	x.ok(t, sid, toolname.KBItem, `{"op":"create","id":"vm-hugepage","ja":"ヒュージページ","en":"Huge page"}`, "created item vm-hugepage")
	x.ok(t, sid, toolname.KBItem, `{"op":"update","id":"vm-hugepage","gloss_ja":"2 MiB 以上のページ"}`, "updated item vm-hugepage")
	// The update keeps the old values with the session and the model; a person's edit too.
	if es, _ := x.h.kb.store.ItemEdits(ctx, "local", "vm-hugepage"); len(es) != 1 || es[0].Old.GlossJa != "" ||
		es[0].New.GlossJa != "2 MiB 以上のページ" || es[0].SessionID != sid || es[0].ActorKind != kb.ActorModel || es[0].Model == "" {
		t.Errorf("item edits %+v", es)
	}
	x.mustDo(t, "PATCH", "/api/kb/items/vm-hugepage", map[string]any{"ja": "巨大ページ"}, nil, 200)
	x.ok(t, sid, toolname.KBItem, `{"op":"update","id":"vm-hugepage","gloss_ja":"2 MiB 以上のページ"}`, "updated item vm-hugepage") // no change: no edit
	var detail struct{ Edits []kb.ItemEdit }
	x.mustDo(t, "GET", "/api/kb/items/vm-hugepage", nil, &detail, 200)
	if len(detail.Edits) != 2 || detail.Edits[1].ActorKind != kb.ActorPerson || detail.Edits[1].Old.Ja != "ヒュージページ" || detail.Edits[1].New.Ja != "巨大ページ" {
		t.Errorf("item detail edits %+v", detail.Edits)
	}
	pv := x.sectionVersion(t, "tlb", "pitfalls")
	x.ok(t, sid, toolname.KBItem, jsonArgs(map[string]any{"op": "link", "id": "vm-hugepage", "page": "tlb", "section": "pitfalls", "version": pv}),
		"linked vm-hugepage in page tlb")
	if s, _ := x.h.kb.store.GetSection(ctx, "local", "tlb", "pitfalls"); !strings.Contains(strings.Join(s.Items, " "), "vm-hugepage") {
		t.Errorf("link %+v", s.Items)
	}

	// A structure proposal waits for the owner; approved, it is applied.
	r := x.call(t, sid, toolname.KBPropose, jsonArgs(map[string]any{"map": "os", "reason": "TLB の到達範囲を広げる工夫",
		"changes": []any{map[string]any{"op": "insert", "item": "vm-hugepage", "parent": "vm-tlb"}}}))
	if r.IsError || !strings.Contains(r.Content, "has NOT run") {
		t.Fatalf("propose %+v", r)
	}
	x.approve(t, r.Event, "once")
	um := x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if !strings.Contains(um.Text, "Applied 1 change(s) to map os") {
		t.Fatalf("propose note %+v", um)
	}
	if p, err := x.h.kb.store.Placement(ctx, "local", "os", "vm-hugepage"); err != nil || p.Parent != "vm-tlb" {
		t.Errorf("placement %+v %v", p, err)
	}
}

func TestKBToolsAskFlow(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	if err := x.h.kb.store.SetPageLabel(ctx, "local", "tlb", kb.LabelAsk); err != nil {
		t.Fatal(err)
	}
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	// Search lists the ask page by id and title only; the outline keeps its node.
	s := x.ok(t, sid, toolname.KBSearch, `{"q":"シュートダウン"}`, "tlb [ask] TLB")
	if strings.Contains(s, "要点1") || strings.Contains(s, "#") {
		t.Errorf("ask hit shows content: %s", s)
	}
	// Once: the note carries the page; the next read asks again.
	r := x.call(t, sid, toolname.KBRead, `{"page":"tlb","section":"pitfalls"}`)
	if r.IsError || !strings.Contains(r.Content, "has NOT run") || !strings.Contains(string(r.Event), `"subtype":"mado_approval"`) {
		t.Fatalf("ask %+v", r)
	}
	a, _ := x.store.toolApprovals(`session_id=?`, sid)
	if len(a) != 1 || a[0].Doc.GrantKey != "read:page:tlb" || a[0].Doc.Risk != "other" || len(a[0].Doc.Scopes) != 2 {
		t.Fatalf("request %+v", a[0].Doc)
	}
	fields := map[string]string{}
	for _, f := range a[0].Doc.Detail.Fields {
		fields[f.Key] = f.Value
	}
	if fields["ページ"] != "TLB（tlb）" || fields["節"] != "注意点（pitfalls）" || fields["提供元"] != "router:r/oc-a" || fields["モデル"] != "org/A" || fields["確認する理由"] == "" {
		t.Errorf("card fields %v", fields)
	}
	if reads, _ := x.h.kb.store.ReadAudit(ctx, "local", sid, "", 0); len(reads) != 0 {
		t.Fatalf("read before approval %+v", reads)
	}
	x.approve(t, r.Event, "once")
	um := x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if !strings.Contains(um.Text, "the owner approved") || !strings.Contains(um.Text, "## 注意点 {#pitfalls v=") {
		t.Fatalf("note %+v", um)
	}
	if reads, _ := x.h.kb.store.ReadAudit(ctx, "local", sid, "", 0); len(reads) != 1 || reads[0].Provider != "router:r/oc-a" || reads[0].Model != "org/A" {
		t.Fatalf("approved read %+v", reads)
	}
	r = x.call(t, sid, toolname.KBRead, `{"page":"tlb"}`)
	if !strings.Contains(r.Content, "has NOT run") {
		t.Fatalf("once became a grant: %+v", r)
	}
	// For the session: the next read runs at once under the grant; a patch is allowed.
	x.approve(t, r.Event, "session")
	x.fw.next(proto.TUserMessage)
	x.ok(t, sid, toolname.KBRead, `{"page":"tlb","section":"summary"}`, "## 概要 {#summary v=")
	v := x.sectionVersion(t, "tlb", "summary")
	x.ok(t, sid, toolname.KBPatch, jsonArgs(map[string]any{"page": "tlb", "summary": "s", "patches": []any{map[string]any{"op": "replace", "id": "summary",
		"version": v, "html": `<section id="summary" data-role="summary"><h2>概要</h2><p>TLB は最近の変換を保持する小さな高速キャッシュである．</p></section>`}}}), "saved page tlb")

	// Another session: patching an ask page without a grant is refused; rejection and
	// expiry end the request without content.
	sid2, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	x.fails(t, sid2, toolname.KBPatch, jsonArgs(map[string]any{"page": "tlb", "summary": "s", "patches": []any{map[string]any{"op": "delete", "id": "why", "version": 1}}}), "is [ask]")
	r = x.call(t, sid2, toolname.KBRead, `{"page":"tlb"}`)
	x.approve(t, r.Event, "reject")
	um = x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if !strings.Contains(um.Text, "rejected") || strings.Contains(um.Text, "{#") {
		t.Fatalf("reject %+v", um)
	}
	r = x.call(t, sid2, toolname.KBRead, `{"page":"tlb"}`)
	var card struct {
		ApprovalID string `json:"approval_id"`
	}
	json.Unmarshal(r.Event, &card)
	x.store.db.Exec(`UPDATE tool_approvals SET expires_at=? WHERE id=?`, nowMS()-1, card.ApprovalID)
	x.h.expireToolApprovals(time.Now())
	if n := x.fw.next(proto.TAppendNote).(*proto.AppendNote); !strings.Contains(n.Text, "expired") || strings.Contains(n.Text, "{#") {
		t.Fatalf("expiry %+v", n)
	}

	// Records: weight is ask by default; the query asks, then runs as compact rows.
	if _, err := x.h.records.Add("local", "UTC", records.NewRecord{Type: "weight", Data: json.RawMessage(`{"kg":70.5}`),
		When: records.When{Date: "2026-11-30"}, SourceKind: records.SourceUI}, records.Editor{Kind: records.EditorUser}); err != nil {
		t.Fatal(err)
	}
	r = x.call(t, sid2, toolname.RecordQuery, `{"type":"weight"}`)
	if !strings.Contains(r.Content, "has NOT run") {
		t.Fatalf("record ask %+v", r)
	}
	x.approve(t, r.Event, "session")
	um = x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if !strings.Contains(um.Text, "type weight") || !strings.Contains(um.Text, "|70.5|") {
		t.Fatalf("record note %+v", um)
	}
	x.ok(t, sid2, toolname.RecordQuery, `{"type":"weight"}`, "records 1\ntype weight")
	// A query over all types leaves the ask types out and says so.
	x.ok(t, sid, toolname.RecordQuery, `{}`, "not included (need the owner's approval")
}

func TestKBToolsScopesAndProviders(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	sub, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	rt, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	// The same page: one provider reads it, the other is told it does not exist.
	if err := x.h.kb.store.SetProviderRule(ctx, "local", kb.ProviderRule{Provider: "router:r/oc-a", SubjectKind: "page", Subject: "tlb", Effect: kb.LabelNever}); err != nil {
		t.Fatal(err)
	}
	x.ok(t, sub, toolname.KBRead, `{"page":"tlb","section":"summary"}`, "{#summary")
	x.fails(t, rt, toolname.KBRead, `{"page":"tlb","section":"summary"}`, "not found: no page tlb")
	if s := x.ok(t, rt, toolname.KBSearch, `{"q":"シュートダウン"}`); strings.Contains(s, "tlb") {
		t.Errorf("router search shows tlb: %s", s)
	}
	var ex struct{ Decision kb.Decision }
	x.getJSON(t, "/api/kb/access/explain?kind=page&id=tlb&session="+rt, &ex)
	if ex.Decision.Verdict != kb.Deny || ex.Decision.Code != kb.ReasonProviderNever {
		t.Errorf("explain %+v", ex)
	}

	// Scopes: none and unrecorded hide the tools; restricted narrows maps, paths and types.
	for _, mode := range []string{ScopeNone, ScopeUnrecorded} {
		x.h.store.SetSessionScope(sub, Scope{Mode: mode})
		x.fails(t, sub, toolname.KBOutline, `{}`, "not offered")
		x.fails(t, sub, toolname.RecordTypes, `{}`, "not offered")
	}
	x.h.store.SetSessionScope(sub, Scope{Mode: ScopeRestricted, Maps: []string{"os"}, RecordTypes: []string{"meal"}})
	if o := x.ok(t, sub, toolname.KBOutline, `{}`, "## map os"); strings.Contains(o, "map ca") {
		t.Errorf("restricted outline shows ca")
	}
	x.ok(t, sub, toolname.KBRead, `{"page":"tlb","section":"summary"}`, "{#summary") // vm-tlb is on os
	x.fails(t, sub, toolname.KBRead, `{"page":"address-fields"}`, "not found")       // only on ca
	x.fails(t, sub, toolname.KBMap, `{"map":"ca"}`, "not found")
	x.fails(t, sub, toolname.RecordQuery, `{"type":"weight"}`, `no record type "weight"`)
	x.fails(t, sub, toolname.KBPageCreate, `{"type":"note","id":"n1","path":"日記/メモ","title":"メモ"}`, "may not write there")
	x.h.store.SetSessionScope(sub, Scope{Mode: ScopeRestricted, Paths: []string{"/講義/CS6290/キャッシュ"}})
	x.ok(t, sub, toolname.KBRead, `{"page":"address-fields","section":"summary"}`, "{#summary")
	x.fails(t, sub, toolname.KBRead, `{"page":"tlb"}`, "not found")
	x.ok(t, sub, toolname.KBPageCreate, `{"type":"note","id":"n1","path":"講義/CS6290/キャッシュ/メモ","title":"メモ"}`, "created page n1")
}

// Content labelled never leaves no trace in any tool result or definition.
func TestKBToolsNeverLeavesNoTrace(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	st := x.h.kb.store
	if err := st.SetBranchLabel(ctx, "local", "ca", "ms", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPageLabel(ctx, "local", "tournament-vs-hierarchical", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	if err := st.SetTypeLabel(ctx, "local", "weight", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	// ca as a project map with a status inside the never branch.
	if err := st.SetMapKind(ctx, "local", "ca", kb.MapProject); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetNodeStatus(ctx, "local", "ca", "ms-raid", kb.StatusRefuted, "secret-status", kb.Author{Kind: kb.ActorPerson}); err != nil {
		t.Fatal(err)
	}
	if _, err := x.h.records.Add("local", "UTC", records.NewRecord{Type: "weight", Data: json.RawMessage(`{"kg":88.25,"note":"secret-scale"}`),
		When: records.When{Date: "2026-11-30"}, SourceKind: records.SourceUI}, records.Editor{Kind: records.EditorUser}); err != nil {
		t.Fatal(err)
	}
	forbidden := []string{"記憶装置と信頼性", "ms-raid", "ms-memtech", "ディスクのアクセス時間", "tournament-vs-hierarchical",
		"トーナメントと階層型", "88.25", "secret-scale", "体重", `"weight"`, "weight:", "type weight", "secret-status", "status=refuted"}
	sid, st0 := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	defs, _ := json.Marshal(st0.ToolDefs)
	var outs []string
	outs = append(outs, string(defs))
	calls := [][2]string{
		{toolname.KBOutline, `{"budget":8000}`}, {toolname.KBMap, `{"map":"ca"}`}, {toolname.KBMap, `{"map":"ca","root":"ms"}`},
		{toolname.KBMap, `{"map":"ca","root":"ms-raid"}`}, {toolname.KBRead, `{"page":"tournament-vs-hierarchical"}`},
		{toolname.KBRead, `{"page":"tlb"}`}, {toolname.KBRead, `{"page":"address-fields"}`}, {toolname.KBSearch, `{"q":"トーナメント"}`},
		{toolname.KBSearch, `{"q":"RAID"}`}, {toolname.KBSearch, `{"q":"予測"}`}, {toolname.KBItem, `{"op":"find","q":"RAID"}`},
		{toolname.KBItem, `{"op":"find","q":"ms"}`}, {toolname.KBItem, `{"op":"update","id":"ms-raid","gloss_ja":"x"}`},
		{toolname.KBPropose, `{"map":"ca","reason":"r","changes":[{"op":"move","item":"ms-raid","parent":"cache"}]}`},
		{toolname.RecordTypes, `{}`}, {toolname.RecordQuery, `{}`}, {toolname.RecordQuery, `{"type":"weight"}`},
		{toolname.RecordQuery, `{"q":"secret"}`}, {toolname.KBGuide, `{"topic":"records"}`},
		{toolname.KBStatus, `{"map":"ca","item":"ms-raid","status":"verified"}`}, {toolname.KBStatus, `{"map":"ca","item":"ms","status":"done"}`},
	}
	for _, c := range calls {
		r := x.call(t, sid, c[0], c[1])
		out := r.Content + string(r.Event)
		for _, f := range forbidden {
			// An error may echo the model's own input; that reads the same as for an absent id.
			if strings.Contains(out, f) && !strings.Contains(c[1], strings.Trim(f, `"`)) {
				t.Errorf("%s %s: %q leaked:\n%s", c[0], c[1], f, out[:min(len(out), 600)])
			}
		}
	}
	for _, f := range forbidden {
		if strings.Contains(outs[0], f) {
			t.Errorf("tool definitions leak %q", f)
		}
	}
	// Hidden and absent read the same.
	for _, c := range [][3]string{{toolname.KBRead, `{"page":"%s"}`, "tournament-vs-hierarchical"}, {toolname.KBMap, `{"map":"ca","root":"%s"}`, "ms-raid"},
		{toolname.RecordQuery, `{"type":"%s"}`, "weight"}, {toolname.KBItem, `{"op":"update","id":"%s","gloss_ja":"x"}`, "ms-raid"},
		{toolname.KBStatus, `{"map":"ca","item":"%s","status":"done"}`, "ms-raid"}} {
		a := x.call(t, sid, c[0], fmt.Sprintf(c[1], c[2]))
		b := x.call(t, sid, c[0], fmt.Sprintf(c[1], "zz-none"))
		if !a.IsError || strings.ReplaceAll(a.Content, c[2], "X") != strings.ReplaceAll(b.Content, "zz-none", "X") {
			t.Errorf("%s: hidden %q vs absent %q", c[0], a.Content, b.Content)
		}
	}
	if ns, _ := st.NodeStatuses(ctx, "local", "ca"); len(ns) != 1 || ns["ms-raid"].Status != kb.StatusRefuted {
		t.Errorf("a model changed a hidden status %+v", ns)
	}
}

// Writing an ask type is the owner's own new data and needs no card; reading it asks,
// and an update answers without the stored fields. A never type stays unwritable.
func TestKBRecordWritesOnAskAndNeverTypes(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	if err := x.h.kb.store.SetTypeLabel(ctx, "local", "workout", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	old, err := x.h.records.Add("local", "UTC", records.NewRecord{Type: "weight", Data: json.RawMessage(`{"kg":70.5,"note":"old-secret"}`),
		When: records.When{Date: "2026-11-29"}, SourceKind: records.SourceUI}, records.Editor{Kind: records.EditorUser})
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := x.h.records.Add("local", "UTC", records.NewRecord{Type: "workout", Data: json.RawMessage(`{"kind":"hidden-run"}`),
		When: records.When{Date: "2026-11-29"}, SourceKind: records.SourceUI}, records.Editor{Kind: records.EditorUser})
	if err != nil {
		t.Fatal(err)
	}
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})

	// ask: add runs at once and echoes only what the model supplied.
	r := x.call(t, sid, toolname.RecordAdd, `{"type":"weight","data":{"kg":72.1},"ts":"2026-11-30 07:00"}`)
	if r.IsError || len(r.Event) != 0 || !strings.Contains(r.Content, `"summary":"72.1 kg"`) || strings.Contains(r.Content, "old-secret") {
		t.Fatalf("add on ask %+v", r)
	}
	if recs, _, _ := x.h.records.Find("local", records.Query{Types: []string{"weight"}}); len(recs) != 2 {
		t.Fatalf("weights %d", len(recs))
	}
	// ask: the query becomes a card.
	if r = x.call(t, sid, toolname.RecordQuery, `{"type":"weight"}`); !strings.Contains(r.Content, "has NOT run") || strings.Contains(r.Content, "old-secret") {
		t.Fatalf("query on ask %+v", r)
	}
	// ask: update changes the record and answers with an acknowledgement only.
	upd := x.ok(t, sid, toolname.RecordUpdate, jsonArgs(map[string]any{"id": old.ID, "data": map[string]any{"kg": 70.7}}))
	if upd != fmt.Sprintf(`{"type":"weight","updated":%d}`, old.ID) {
		t.Errorf("update on ask %s", upd)
	}
	if got, _ := x.h.records.Get("local", old.ID); !strings.Contains(string(got.Data), "70.7") || !strings.Contains(string(got.Data), "old-secret") {
		t.Errorf("updated %s", got.Data)
	}
	x.fails(t, sid, toolname.RecordUpdate, `{"id":999999,"data":{"kg":1}}`, "no record 999999")
	if d := x.ok(t, sid, toolname.RecordDelete, jsonArgs(map[string]any{"id": old.ID})); d != fmt.Sprintf(`{"deleted":%d}`, old.ID) {
		t.Errorf("delete on ask %s", d)
	}

	// never: nothing is written, read or confirmed; a hidden id reads as an absent one.
	x.fails(t, sid, toolname.RecordAdd, `{"type":"workout","data":{"kind":"run"}}`, `no record type "workout"`)
	x.fails(t, sid, toolname.RecordQuery, `{"type":"workout"}`, `no record type "workout"`)
	for _, c := range []string{toolname.RecordUpdate, toolname.RecordDelete} {
		args := `{"id":%d}`
		if c == toolname.RecordUpdate {
			args = `{"id":%d,"data":{"kind":"x"}}`
		}
		a := x.fails(t, sid, c, fmt.Sprintf(args, hidden.ID))
		b := x.fails(t, sid, c, fmt.Sprintf(args, 999999))
		if strings.ReplaceAll(a, fmt.Sprint(hidden.ID), "X") != strings.ReplaceAll(b, "999999", "X") || strings.Contains(a, "hidden-run") {
			t.Errorf("%s: hidden %q vs absent %q", c, a, b)
		}
	}
	if got, err := x.h.records.Get("local", hidden.ID); err != nil || string(got.Data) != `{"kind":"hidden-run"}` {
		t.Errorf("never record changed %v %v", got, err)
	}
	if recs, _, _ := x.h.records.Find("local", records.Query{Types: []string{"workout"}}); len(recs) != 1 {
		t.Errorf("workouts %d", len(recs))
	}
}

// A label change mid-session keeps the definitions' bytes; the hidden type leaves
// record_types' result only.
func TestKBRecordDefsIgnoreLabels(t *testing.T) {
	x := newKBX(t)
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	defs := func() string {
		s, _ := x.store.Session(sid)
		b, _ := json.Marshal(x.h.toolsFor(x.h.sessionToolCtx(s)).ToolDefs())
		return string(b)
	}
	before := defs()
	x.ok(t, sid, toolname.RecordTypes, `{}`, `"name":"meal"`)
	if err := x.h.kb.store.SetTypeLabel(context.Background(), "local", "meal", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	if after := defs(); after != before {
		t.Fatal("tool definitions changed with a label")
	}
	if out := x.ok(t, sid, toolname.RecordTypes, `{}`, `"name":"weight"`); strings.Contains(out, `"meal"`) {
		t.Errorf("record_types shows a never type: %s", out)
	}
	x.fails(t, sid, toolname.RecordTypes, `{"type":"meal"}`, `no record type "meal"`)
}

// kb_status through the registry: project maps only, recorded with the model and
// session, shown in kb_outline and kb_map; hidden nodes and maps read as absent.
func TestKBStatusTool(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	st := x.h.kb.store
	if err := st.SetMapKind(ctx, "local", "os", kb.MapProject); err != nil {
		t.Fatal(err)
	}
	if err := st.SetBranchLabel(ctx, "local", "os", "os-replace", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	ps, _ := st.Placements(ctx, "local", "os")
	hidden := ""
	for _, p := range ps {
		if p.Parent == "os-replace" {
			hidden = p.ItemID
		}
	}
	if hidden == "" {
		t.Fatal("no node under os-replace")
	}
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription", "main_model": "sonnet"})

	x.ok(t, sid, toolname.KBStatus, `{"map":"os","item":"vm-tlb","status":"verified","note":"measured"}`, "status of vm-tlb on map os: verified")
	evs, _ := st.StatusHistory(ctx, "local", "os", "vm-tlb")
	if len(evs) != 1 || evs[0].ActorKind != kb.ActorModel || evs[0].SessionID != sid || evs[0].Model == "" ||
		evs[0].Summary != "vm-tlb:  -> verified (measured)" {
		t.Fatalf("events %+v", evs)
	}
	o := x.ok(t, sid, toolname.KBOutline, `{"budget":8000}`, " | kind project\n", "status=verified")
	if _, body, _ := strings.Cut(o, "\n"); strings.Contains(o, "kind subject") || strings.Count(body, "status=") != 1 {
		t.Errorf("outline statuses:\n%s", o)
	}
	x.ok(t, sid, toolname.KBMap, `{"map":"os","root":"os-translate"}`, " | kind project | root os-translate", "status=verified")
	if m := x.ok(t, sid, toolname.KBMap, `{"map":"ca"}`); strings.Contains(m, "kind") || strings.Contains(m, "status=") {
		t.Errorf("subject map shows kind or status:\n%s", m)
	}

	x.fails(t, sid, toolname.KBStatus, `{"map":"ca","item":"cache","status":"verified"}`, "subject map")
	x.fails(t, sid, toolname.KBStatus, `{"map":"os","item":"vm-tlb","status":"maybe"}`, `status "maybe"`)
	x.fails(t, sid, toolname.KBStatus, `{"map":"os","item":"vm-tlb"}`, "status: expected one of")
	// Hidden reads as absent: a never branch, its descendants, a map outside the scope.
	for _, id := range []string{"os-replace", hidden} {
		a := x.fails(t, sid, toolname.KBStatus, fmt.Sprintf(`{"map":"os","item":"%s","status":"done"}`, id))
		b := x.fails(t, sid, toolname.KBStatus, `{"map":"os","item":"zz-none","status":"done"}`)
		if strings.ReplaceAll(a, id, "X") != strings.ReplaceAll(b, "zz-none", "X") {
			t.Errorf("hidden %q vs absent %q", a, b)
		}
	}
	if n, _ := st.NodeStatuses(ctx, "local", "os"); len(n) != 1 {
		t.Errorf("statuses %+v", n)
	}
	x.h.store.SetSessionScope(sid, Scope{Mode: ScopeRestricted, Maps: []string{"ca"}})
	a := x.fails(t, sid, toolname.KBStatus, `{"map":"os","item":"vm-tlb","status":"done"}`)
	b := x.fails(t, sid, toolname.KBStatus, `{"map":"zz","item":"vm-tlb","status":"done"}`)
	if strings.ReplaceAll(a, "os", "X") != strings.ReplaceAll(b, "zz", "X") {
		t.Errorf("out of scope %q vs absent %q", a, b)
	}
	x.h.store.SetSessionScope(sid, Scope{Mode: ScopeNone})
	x.fails(t, sid, toolname.KBStatus, `{"map":"os","item":"vm-tlb","status":"done"}`, "not offered")
}

func TestKBToolListByteStable(t *testing.T) {
	x := newKBX(t)
	_, a := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	_, b := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	ja, _ := json.Marshal(a.ToolDefs)
	jb, _ := json.Marshal(b.ToolDefs)
	if string(ja) != string(jb) || strings.Contains(string(ja), time.Now().Format("2006-01-02")) {
		t.Fatal("tool lists differ between sessions or carry the date")
	}
	// The hub tools' definitions are constants: the same bytes in every scope and on any day.
	s := &Session{ID: "s", OwnerSub: "local", Kind: KindCode, ProfileName: "subscription"}
	k1, _ := json.Marshal(hubToolDefs)
	k2, _ := json.Marshal((&hubTools{h: x.h, c: toolCtx{S: s, Scope: Scope{Mode: ScopeRestricted, Maps: []string{"os"}}}}).Defs())
	if string(k1) != string(k2) {
		t.Fatal("hub tool definitions depend on the scope")
	}
	// Coding sessions get the knowledge and records tools now.
	code := x.h.toolsFor(toolCtx{S: s, Kind: tkCode, ProfileKind: proto.KindSubscription, Scope: Scope{Mode: ScopeNormal}})
	if !code.has(toolname.Read) || !code.has(toolname.RecordQuery) {
		t.Errorf("code session tools %v", code.Names())
	}
}

// toolResultText is the text of the tool result in a model request's last message.
func toolResultText(req map[string]any) string {
	msgs, _ := req["messages"].([]any)
	if len(msgs) == 0 {
		return ""
	}
	content, _ := msgs[len(msgs)-1].(map[string]any)["content"].([]any)
	var out strings.Builder
	for _, c := range content {
		b, _ := c.(map[string]any)
		if b["type"] != "tool_result" {
			continue
		}
		switch v := b["content"].(type) {
		case string:
			out.WriteString(v)
		case []any:
			for _, x := range v {
				if m, ok := x.(map[string]any); ok {
					s, _ := m["text"].(string)
					out.WriteString(s)
				}
			}
		}
	}
	return out.String()
}

// A scripted model does a realistic task with the lightweight runner: find where TLB
// sits, read its page, add to 注意点 after a checker refusal, link a new item, propose
// a node on the OS map. Every result's size is measured against the caps.
func TestKBScriptedTask(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	st := x.h.kb.store
	// The first real save re-hashes a fixture page; the model saw v=N from kb_read.
	pit := x.sectionVersion(t, "tlb", "pitfalls")
	p, _ := st.Page(ctx, "local", "tlb")
	newPit := `<section id="pitfalls" data-role="pitfalls">
  <h2>注意点</h2>
  <ul>
    <li>TLB ミスとページフォールトを混同しない．ミスの後のウォークはたいてい有効な PTE を見つけ，フォールトはウォークが PFN を見つけられなかったときだけ起こる．</li>
    <li>TLB はページテーブルの各段のエントリではなく，変換の最終結果を保持する．</li>
    <li>対応づけを消すのは作るより高くつく．全コアの TLB から消す必要があるからである．</li>
    <li>ヒュージページは 1 エントリが覆う範囲を広げて TLB ミスを減らすが，内部断片化とページ確保の失敗が増える．</li>
  </ul>
</section>`
	steps := []struct {
		name string
		in   any
	}{
		{toolname.KBOutline, map[string]any{}},
		{toolname.KBSearch, map[string]any{"q": "TLB ミス"}},
		{toolname.KBMap, map[string]any{"map": "os", "root": "os-translate"}},
		{toolname.KBRead, map[string]any{"page": "tlb"}},
		{toolname.KBGuide, map[string]any{"topic": "type:concept"}},
		{toolname.KBPatch, map[string]any{"page": "tlb", "summary": "ヒュージページの注意", "patches": []any{map[string]any{"op": "insert", "after": "pitfalls",
			"html": `<section id="pitfalls-huge" data-role="pitfalls"><h2>注意点</h2><p>ヒュージページは内部断片化を増やす．</p></section>`}}}},
		{toolname.KBPatch, map[string]any{"page": "tlb", "summary": "ヒュージページの注意", "patches": []any{map[string]any{"op": "replace", "id": "pitfalls", "version": pit, "html": newPit}}}},
		{toolname.KBItem, map[string]any{"op": "find", "q": "ヒュージ"}},
		{toolname.KBItem, map[string]any{"op": "create", "id": "vm-hugepage", "ja": "ヒュージページ", "en": "Huge page", "gloss_ja": "2 MiB 以上の大きなページ"}},
		{toolname.KBItem, map[string]any{"op": "link", "id": "vm-hugepage", "page": "tlb", "section": "pitfalls", "version": p.Version + 1}},
		{toolname.KBPropose, map[string]any{"map": "os", "reason": "TLB の到達範囲を広げる手段として TLB の下に置く",
			"changes": []any{map[string]any{"op": "insert", "item": "vm-hugepage", "parent": "vm-tlb"}}}},
	}
	var script []string
	for i, s := range steps {
		script = append(script, toolStream(fmt.Sprintf("m%d", i), fmt.Sprintf("t%d", i), s.name, s.in))
	}
	script = append(script, chatStream("mz", "TLB の注意点にヒュージページを足し，OS の地図への追加を提案しました．"))
	x.script(script...)
	sid := x.newChat(t, "glm-5.3", "")
	if c := x.do(t, "POST", "/api/sessions/"+sid+"/send", map[string]any{"text": "TLB のページにヒュージページの注意点を足して"}, nil); c != 202 {
		t.Fatalf("send %d", c)
	}
	x.h.runner.Wait(sid)
	x.waitRequests(t, len(steps)+1)

	// The system prompt points at kb_outline and kb_guide; the tools are offered.
	if sys := fmt.Sprint(x.llm.req(0)["system"]); !strings.Contains(sys, prompts.KBLine) {
		t.Errorf("system prompt: %s", sys)
	}
	total, totalTok := 0, 0
	var table strings.Builder
	for i, s := range steps {
		out := toolResultText(x.llm.req(i + 1))
		total += len(out)
		totalTok += kb.EstimateTokens(out)
		fmt.Fprintf(&table, "%-15s %6d bytes ~%5d tokens\n", s.name, len(out), kb.EstimateTokens(out))
		if len(out) > kbResultCap {
			t.Errorf("%s: %d bytes over the cap", s.name, len(out))
		}
		want := map[int]string{0: "## map os", 1: "tlb TLB | 講義/CS6290/仮想記憶/TLB", 2: "vm-tlb TLB puk -> tlb v", 3: "{#pitfalls v=",
			4: "pitfalls? 注意点", 5: "section-repeated", 6: "saved page tlb", 7: "no items match", 8: "created item vm-hugepage",
			9: "linked vm-hugepage", 10: "has NOT run"}[i]
		if !strings.Contains(out, want) {
			t.Errorf("step %d %s: no %q in\n%s", i, s.name, want, out)
		}
	}
	fmt.Fprintf(&table, "%-15s %6d bytes ~%5d tokens\n", "total", total, totalTok)
	t.Logf("scripted task, tool results:\n%s", table.String())
	if os.Getenv("KB_SHOW_TASK") != "" {
		t.Logf("outline:\n%s\nread:\n%s", toolResultText(x.llm.req(1)), toolResultText(x.llm.req(4)))
	}

	// The page, its provenance and the pending approval.
	sec, _ := st.GetSection(ctx, "local", "tlb", "pitfalls")
	if !strings.Contains(sec.HTML, "ヒュージページは 1 エントリ") || !strings.Contains(strings.Join(sec.Items, " "), "vm-hugepage") {
		t.Errorf("section %+v", sec)
	}
	evs, _ := st.SessionEvents(ctx, "local", sid)
	kinds := map[string]int{}
	for _, e := range evs {
		kinds[e.Kind]++
		if e.Model != "zai-org/glm-5.3" {
			t.Errorf("event model %+v", e)
		}
	}
	if kinds["read"] < 2 || kinds["edited"] != 2 {
		t.Errorf("events %v", kinds)
	}
	reads, _ := st.ReadAudit(ctx, "local", sid, "", 0)
	if len(reads) == 0 || reads[0].Provider != "chat:glm-5.3" {
		t.Errorf("reads %+v", reads)
	}
	pend, _ := x.store.toolApprovals(`session_id=? AND state=?`, sid, apPending)
	if len(pend) != 1 || pend[0].Tool != toolname.Propose || pend[0].Doc.GrantKey != "" {
		t.Errorf("pending %+v", pend)
	}
}
