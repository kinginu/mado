package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/tools"
)

// The knowledge tools for models (DESIGN §33.10, §33.19): constant definitions, every
// read through kb.Access, every result capped at 16 KB with a handle for the rest,
// and a read event for every section of a page a model is given.

// Tool names.
const (
	toolKBOutline = "kb_outline"
	toolKBMap     = "kb_map"
	toolKBRead    = "kb_read"
	toolKBSearch  = "kb_search"
	toolKBCreate  = "kb_page_create"
	toolKBPatch   = "kb_patch"
	toolKBItem    = "kb_item"
	toolKBPropose = kbProposeTool
	toolKBMore    = "kb_more"
	toolKBGuide   = "kb_guide"
	toolKBStatus  = "kb_status"
)

// kbResultCap is the most a tool result carries; the marker of a cut part fits in
// kbMarkerRoom.
const (
	kbResultCap  = 16 << 10
	kbMarkerRoom = 96
)

// kbSearchSections caps the matching sections listed per page.
const kbSearchSections = 3

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}
func intProp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func kbSchema(props map[string]any, required ...string) json.RawMessage {
	if required == nil {
		required = []string{}
	}
	b, _ := json.Marshal(map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false})
	return b
}

var kbPatchItem = map[string]any{"type": "object", "properties": map[string]any{
	"op":      map[string]any{"type": "string", "enum": []string{"replace", "insert", "delete"}},
	"id":      strProp("replace, delete: the section id"),
	"version": intProp("replace, delete: the section's v=N as kb_read showed it"),
	"after":   strProp("insert: the section id to insert after"),
	"parent":  strProp("insert: the section to insert into as its first nested section (when after is empty)"),
	"html":    strProp("replace, insert: exactly one <section id data-role> element in the page vocabulary"),
}, "required": []string{"op"}, "additionalProperties": false}

// kbToolDefs are the definitions; constants, so the list's bytes never change.
var kbToolDefs = []messages.Tool{
	{Name: toolKBOutline, Description: "Start here for the user's knowledge base: an outline of their maps, one line per node " +
		"(item id, label, how its children relate, flags for pages, unread text and understanding). Then kb_map for a subtree with " +
		"page links and versions, kb_read for a page, kb_search for text, kb_guide before writing. Hidden content is simply absent.",
		InputSchema: kbSchema(map[string]any{"budget": intProp("Token budget, 200 to 8000; default 1500. Deeper levels are cut first.")})},
	{Name: toolKBMap, Description: "One map or a subtree: nodes with labels, group kinds, the page#section describing each node " +
		"and that section's version, and the cross-links. Use the ids from kb_outline.",
		InputSchema: kbSchema(map[string]any{"map": strProp("Map id."), "root": strProp("Item id of the subtree's root (optional)."),
			"depth": intProp("Levels below the root (optional; default all).")}, "map")},
	{Name: toolKBRead, Description: "Read a page, or one section, in the reader view: Markdown-like text where every section " +
		"marker carries {#id v=N}; v=N is the version token kb_patch needs. Ends with the generated 関連 block (the page's place " +
		"on the maps). Pages marked [ask] need the owner's approval; the read becomes a request.",
		InputSchema: kbSchema(map[string]any{"page": strProp("Page id."), "section": strProp("Section id (optional; default the whole page)."),
			"cursor": intProp("Byte offset to continue from (optional).")}, "page")},
	{Name: toolKBSearch, Description: "Full-text search over the pages (terms of 3+ characters by trigram, shorter ones by " +
		"substring). Hits: page id#section, title, path, the page's first 要点, a snippet. [ask] hits show id and title only.",
		InputSchema: kbSchema(map[string]any{"q": strProp("Words; every word must occur."),
			"prefix": strProp("Only pages under this path (optional)."), "map": strProp("Only pages describing items on this map (optional)."),
			"limit": intProp("Pages, at most 20; default 10.")}, "q")},
	{Name: toolKBCreate, Description: "Create a page in the fixed vocabulary from its type's skeleton (kb_guide topic=type:<name>). " +
		"Give the sections you write as HTML, one <section> each with id and data-role; missing required sections start empty. " +
		"Returns the section ids and versions, or the checker's problems with the rules to fix them.",
		InputSchema: kbSchema(map[string]any{
			"type": strProp("Page type: concept, comparison, procedure, project or note."), "id": strProp("New page id [a-z0-9][a-z0-9-]*."),
			"path": strProp("Folder path and name, segments joined by /."), "title": strProp("Page title (a short noun phrase)."),
			"item":     strProp("Item id the page describes (optional; find or create it with kb_item)."),
			"sections": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Section elements in skeleton order."},
			"summary":  strProp("One line on what you wrote (optional).")}, "type", "id", "path", "title")},
	{Name: toolKBPatch, Description: "Edit a page by sections, all or nothing: replace or delete a section quoting its version " +
		"from kb_read (never invent one), insert a new section after another or into a parent. A stale version answers with the " +
		"current version and text: redo the edit on it. Checker problems come back with section, line, code and the rule.",
		InputSchema: kbSchema(map[string]any{"page": strProp("Page id."),
			"patches": map[string]any{"type": "array", "items": kbPatchItem, "description": "Applied in order."},
			"summary": strProp("One line on what changed and why.")}, "page", "patches", "summary")},
	{Name: toolKBItem, Description: "Items are the concepts maps place and pages describe. op=find {q}; op=create {id, ja, en, " +
		"gloss_ja?, gloss_en?}; op=update {id, ja?, en?, gloss_ja?, gloss_en?}; op=link {id, page, section, version}: mark a " +
		"section as describing the item (data-item), a patch guarded by the section's version.",
		InputSchema: kbSchema(map[string]any{"op": map[string]any{"type": "string", "enum": []string{"find", "create", "update", "link"}},
			"q": strProp("find: words in labels, glosses or ids."), "id": strProp("Item id [a-z0-9][a-z0-9-]*."),
			"ja": strProp("Japanese label."), "en": strProp("English label."), "gloss_ja": strProp("Japanese gloss."),
			"gloss_en": strProp("English gloss."), "page": strProp("link: page id."), "section": strProp("link: section id."),
			"version": intProp("link: the section's version.")}, "op")},
	{Name: toolKBPropose, Description: "Propose structure changes to a map (insert, move, remove nodes, group kinds, reorder, " +
		"cross-links). The owner approves them on a card; nothing changes before. " +
		"changes: [{op: insert|move|remove|group|reorder|link|unlink, item, parent?, at?, new?: {id, ja, en}, group?: " +
		"plain|alternatives|sequence|tradeoff|parts, axis_ja?, trait_ja?, expect?, subtree?, order?, to?, ja?}].",
		InputSchema: kbSchema(map[string]any{"map": strProp("Map id."),
			"changes": map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "Structure operations."},
			"reason":  strProp("Why, in one or two sentences, for the owner.")}, "map", "changes", "reason")},
	{Name: toolKBMore, Description: "The next part of a result that ended with [more: kb_more handle=… cursor=…]. Handles last one hour.",
		InputSchema: kbSchema(map[string]any{"handle": strProp("The handle."), "cursor": intProp("The cursor from the marker.")}, "handle")},
	{Name: toolKBGuide, Description: "The writing guide for pages: the workflow, page types and skeletons, the 要点 rule, headings, " +
		"links, math, figures, widgets, records, citations, checker problems. Read it before writing; no topic lists the topics.",
		InputSchema: kbSchema(map[string]any{"topic": strProp("Topic name, e.g. workflow, checkpoints, type:concept (optional).")})},
	{Name: toolKBStatus, Description: "Set a node's status on a project map (| kind project in kb_outline): verification " +
		"(unverified, verified, refuted) or, for sequence steps, progress (todo, doing, done). Use it only after a verification " +
		"result or a milestone change you were told about or saw, never on your own guess. Recorded with your model and session.",
		InputSchema: kbSchema(map[string]any{"map": strProp("Map id."), "item": strProp("Item id of the node."),
			"status": map[string]any{"type": "string", "enum": kb.NodeStatusNames()},
			"note":   strProp("What showed it, in one line (optional; at most 500 characters).")}, "map", "item", "status")},
}

// kbToolSet is the knowledge tools of one session. approved names the grant key the
// owner approved for this run (an ask read resumed by its approval).
type kbToolSet struct {
	h        *Hub
	c        toolCtx
	approved string
	r        *kb.Reader
}

func (h *Hub) kbTools(c toolCtx) chat.ToolSet {
	if h.kb == nil || c.S == nil {
		return nil
	}
	return &kbToolSet{h: h, c: c}
}

func (t *kbToolSet) Defs() []messages.Tool { return kbToolDefs }

// kbToolRounds is the round limit of a lightweight turn that offers the knowledge
// tools: outline, map, read, guide, patch, item and propose take about a dozen.
const kbToolRounds = 24

func (t *kbToolSet) MaxToolRounds() int { return kbToolRounds }

func (t *kbToolSet) reader() kb.Reader {
	if t.r == nil {
		r := t.h.kbReader(t.c)
		t.r = &r
	}
	return *t.r
}

func (t *kbToolSet) user() string { return t.c.S.OwnerSub }

func (t *kbToolSet) view(ctx context.Context) (*kb.AccessView, error) {
	return kb.NewAccessView(ctx, t.h.kb.store, t.h.kb.access, t.reader())
}

// kbDecode decodes a tool input strictly.
func kbDecode(input json.RawMessage, v any) error {
	if len(bytes.TrimSpace(input)) == 0 {
		input = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return tools.Error("the input does not match the schema: " + strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

// kbToolErr turns a store error into a short, actionable message.
func kbToolErr(err error) error {
	var te tools.Error
	var e kb.Error
	var check *kb.CheckError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &te):
		return te
	case errors.As(err, &check):
		return tools.Error("the page was not saved: " + kb.FormatProblems(check.Problems))
	case errors.Is(err, kb.ErrNotFound):
		return tools.Error("not found: " + err.Error())
	case errors.Is(err, kb.ErrExists), errors.Is(err, kb.ErrInUse), errors.As(err, &e):
		return tools.Error(err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return tools.Error("the knowledge base took too long")
	}
	return tools.Error("the knowledge base failed")
}

func notFound(what string) error { return tools.Error("not found: " + what) }

func (t *kbToolSet) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	var res tools.Result
	var err error
	switch name {
	case toolKBOutline:
		res, err = t.outline(ctx, input)
	case toolKBMap:
		res, err = t.mapTool(ctx, input)
	case toolKBRead:
		res, err = t.read(ctx, input)
	case toolKBSearch:
		res, err = t.search(ctx, input)
	case toolKBCreate:
		res, err = t.create(ctx, input)
	case toolKBPatch:
		res, err = t.patch(ctx, input)
	case toolKBItem:
		res, err = t.item(ctx, input)
	case toolKBPropose:
		res, err = t.propose(ctx, input)
	case toolKBMore:
		res, err = t.more(ctx, input)
	case toolKBGuide:
		res, err = t.guide(input)
	case toolKBStatus:
		res, err = t.status(ctx, input)
	default:
		return tools.Result{}, tools.Error("unknown tool " + name)
	}
	if err != nil {
		return tools.Result{}, kbToolErr(err)
	}
	return res, nil
}

// --- capping and handles

// capText returns the part of text from cursor that fits the cap, storing the whole
// text under a handle when it does not; end is where the part ends in text.
func (t *kbToolSet) capText(ctx context.Context, text string, cursor int, pageID string) (part string, end int, err error) {
	part, next := kb.Paginate(text, cursor, kbResultCap-kbMarkerRoom)
	if next == 0 {
		return part, len(text), nil
	}
	id, err := t.h.kb.store.PutHandle(ctx, t.user(), t.c.S.ID, pageID, text)
	if err != nil {
		return "", 0, err
	}
	return withMarker(part, id, next), next, nil
}

// withMarker replaces the reader's continuation line with the kb_more marker.
func withMarker(part, handle string, next int) string {
	if i := strings.LastIndex(part, "[続き cursor="); i >= 0 {
		part = part[:i]
	}
	return part + fmt.Sprintf("[more: kb_more handle=%s cursor=%d]\n", handle, next)
}

func (t *kbToolSet) more(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Handle string `json:"handle"`
		Cursor int    `json:"cursor"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	hd, err := t.h.kb.store.GetHandle(ctx, t.user(), t.c.S.ID, in.Handle)
	if err != nil {
		return tools.Result{}, err
	}
	if hd.PageID != "" { // the page may have been hidden since
		v, err := t.view(ctx)
		if err != nil {
			return tools.Result{}, err
		}
		if d, err := v.Page(ctx, hd.PageID); err != nil || d.Verdict == kb.Deny {
			return tools.Result{}, notFound("no handle " + in.Handle)
		}
	}
	part, next := kb.Paginate(hd.Text, in.Cursor, kbResultCap-kbMarkerRoom)
	end := len(hd.Text)
	if next > 0 {
		part, end = withMarker(part, hd.ID, next), next
	}
	if hd.PageID != "" {
		t.readEvent(ctx, hd.PageID, kb.SectionsIn(hd.Text, in.Cursor, end), "kb_more")
	}
	return tools.Result{Text: part}, nil
}

// --- reads and their audit

// readEvent records the sections a model was given, with its model and provider.
func (t *kbToolSet) readEvent(ctx context.Context, pageID string, sections []string, summary string) {
	if len(sections) == 0 {
		return
	}
	r := t.reader()
	t.registerSession(ctx)
	if err := t.h.kb.store.ReadEvent(ctx, r.UserID, pageID, sections, r.Model, r.SessionID, r.Provider, summary); err != nil {
		t.h.log.Warn("kb read event", "page", pageID, "err", err)
	}
}

// registerSession puts the session into kb_sessions with its model and provider.
func (t *kbToolSet) registerSession(ctx context.Context) {
	r := t.reader()
	st := t.h.kb.store
	si, err := st.Session(ctx, r.UserID, r.SessionID)
	if err == nil {
		if si.Provider == "" && r.Provider != "" {
			si.Provider = r.Provider
			_ = st.PutSession(ctx, r.UserID, *si)
		}
		return
	}
	started := int64(0)
	if tm, err := time.Parse(time.RFC3339Nano, t.c.S.CreatedAt); err == nil {
		started = tm.UnixMilli()
	}
	_ = st.PutSession(ctx, r.UserID, kb.SessionInfo{SessionID: r.SessionID, Source: kb.SourceMado, Title: t.c.S.Title,
		ActorKind: kb.ActorModel, Model: r.Model, Provider: r.Provider, StartedAt: started})
}

// askResult turns a read that needs the owner into a §31 request; the continuation
// repeats the call once approved.
// The card is in Japanese, as the knowledge views and the map proposal card are.
func (t *kbToolSet) askResult(ctx context.Context, tool string, input json.RawMessage, key, title string, fields []approval.Field, d kb.Decision) (tools.Result, error) {
	r := t.reader()
	fields = append(fields, askFields(r)...)
	if why := t.h.kbWhyAskedJa(ctx, t.user(), d); why != "" {
		fields = append(fields, approval.Field{Key: "確認する理由", Value: why})
	}
	return kbAskRequest(t.c.S, tool, input, key, title, fields)
}

func askFields(r kb.Reader) []approval.Field {
	prov := r.Provider
	if prov == "" {
		prov = "不明（最も厳しく扱う）"
	}
	return []approval.Field{{Key: "モデル", Value: r.Model}, {Key: "提供元", Value: prov}}
}

func (t *kbToolSet) outline(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Budget int `json:"budget"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	s, err := t.h.kb.outline.Outline(ctx, t.reader(), in.Budget)
	if err != nil {
		return tools.Result{}, err
	}
	part, _, err := t.capText(ctx, s, 0, "")
	return tools.Result{Text: part}, err
}

func (t *kbToolSet) guide(input json.RawMessage) (tools.Result, error) {
	var in struct {
		Topic string `json:"topic"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	s, err := kb.Guide(in.Topic)
	return tools.Result{Text: s}, err
}

// sectionVersions maps a page's section ids to their versions.
func (t *kbToolSet) sectionVersions(ctx context.Context, pageID string) (map[string]int64, error) {
	secs, err := t.h.kb.store.Sections(ctx, t.user(), pageID)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, s := range secs {
		out[s.ID] = s.Version
	}
	return out, nil
}

// kbTypeGrant is the grant key of an ask record type; page keys are kb_read:<page id>,
// and page ids hold no colon, so a page named like a type cannot open the type.
func kbTypeGrant(typ string) string { return "kb_read:type:" + typ }

// recordEmbed resolves a page's record embeds through the access rules: a hidden
// type reads as no records, an ask type points at record_query.
func (t *kbToolSet) recordEmbed(v *kb.AccessView) func(context.Context, string) (string, error) {
	return func(ctx context.Context, ref string) (string, error) {
		typ := ""
		if m := recordTypeRefRe.FindStringSubmatch(ref); m != nil {
			typ = m[1]
		} else if t.h.records != nil {
			// parsed exactly as kbRecordTable does, so the checked record is the one shown
			if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
				if r, err := t.h.records.Get(t.user(), id); err == nil {
					typ = r.Type
				}
			}
		}
		if typ == "" {
			return "（記録なし）", nil
		}
		d, err := v.RecordType(ctx, typ)
		if err != nil {
			return "", err
		}
		switch {
		case d.Verdict == kb.Deny:
			return "（記録なし）", nil
		case d.Verdict == kb.Ask && t.approved != kbTypeGrant(typ):
			return "（記録 " + typ + " は承認が必要: record_query type=" + typ + " で読む）", nil
		}
		tb := t.h.kbRecordTable(t.user(), ref)
		if tb.Error != "" {
			return "", errors.New(tb.Error)
		}
		return tb.markdown(), nil
	}
}

func (t *kbToolSet) read(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Page    string `json:"page"`
		Section string `json:"section"`
		Cursor  int    `json:"cursor"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	st := t.h.kb.store
	p, err := st.Page(ctx, t.user(), in.Page)
	if err != nil {
		return tools.Result{}, notFound("no page " + in.Page)
	}
	v, err := t.view(ctx)
	if err != nil {
		return tools.Result{}, err
	}
	d, err := v.Page(ctx, p.ID)
	if err != nil {
		return tools.Result{}, err
	}
	switch {
	case d.Verdict == kb.Deny:
		return tools.Result{}, notFound("no page " + in.Page)
	case d.Verdict == kb.Ask && t.approved != "kb_read:"+p.ID:
		what := "ページ全体"
		if in.Section != "" {
			what = in.Section
			if sec, err := st.GetSection(ctx, t.user(), p.ID, in.Section); err == nil {
				what = sec.Heading + "（" + sec.ID + "）"
			}
		}
		return t.askResult(ctx, toolKBRead, input, "kb_read:"+p.ID, "AI にページ「"+p.Title+"」を読ませる",
			[]approval.Field{{Key: "ページ", Value: p.Title + "（" + p.ID + "）"}, {Key: "場所", Value: p.Path}, {Key: "節", Value: what}}, d)
	}
	versions, err := t.sectionVersions(ctx, p.ID)
	if err != nil {
		return tools.Result{}, err
	}
	opt := kb.ReaderOptions{Versions: versions, Record: t.recordEmbed(v)}
	var text string
	if in.Section != "" {
		text, err = t.h.kb.reader.Section(ctx, p, in.Section, opt)
	} else {
		opt.Append = func(ctx context.Context, p *kb.Page) (string, error) { return v.Related(ctx, p) }
		text, err = t.h.kb.reader.Page(ctx, p, opt)
	}
	if err != nil {
		return tools.Result{}, err
	}
	full := fmt.Sprintf("[page %s v%d | %s | %s]\n", p.ID, p.Version, p.Path, p.Type) + text
	part, end, err := t.capText(ctx, full, in.Cursor, p.ID)
	if err != nil {
		return tools.Result{}, err
	}
	t.readEvent(ctx, p.ID, kb.SectionsIn(full, in.Cursor, end), "kb_read")
	return tools.Result{Text: part}, nil
}

func (t *kbToolSet) mapTool(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Map   string `json:"map"`
		Root  string `json:"root"`
		Depth int    `json:"depth"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	v, err := t.view(ctx)
	if err != nil {
		return tools.Result{}, err
	}
	if in.Root != "" && strings.HasPrefix(t.approved, "kb_read:branch:") {
		v.ApproveBranch(strings.TrimPrefix(t.approved, "kb_read:branch:"))
	}
	vm, err := v.Visible(ctx, in.Map)
	if err != nil {
		return tools.Result{}, err
	}
	if vm == nil {
		return tools.Result{}, notFound("no map " + in.Map)
	}
	root := vm.Nodes[0]
	if in.Root != "" {
		if root = vm.ByID[in.Root]; root == nil {
			return tools.Result{}, notFound("item " + in.Root + " is not on map " + in.Map)
		}
		if root.Ask {
			key := "kb_read:branch:" + in.Map + "/" + in.Root
			return t.askResult(ctx, toolKBMap, input, key, "AI に地図「"+vm.Map.TitleJa+"」の枝「"+root.Ja+"」を見せる",
				[]approval.Field{{Key: "地図", Value: vm.Map.TitleJa + "（" + in.Map + "）"}, {Key: "枝", Value: root.Ja + "（" + in.Root + "）"}},
				kb.Decision{Verdict: kb.Ask, Code: kb.ReasonLabelAsk, Reason: "branch " + in.Root + " on map " + in.Map})
		}
	}
	versions := map[string]map[string]int64{}
	pageVersion := map[string]int64{}
	verOf := func(page, section string) int64 {
		if _, ok := versions[page]; !ok {
			versions[page], _ = t.sectionVersions(ctx, page)
			if p, err := t.h.kb.store.Page(ctx, t.user(), page); err == nil {
				pageVersion[page] = p.Version
			}
		}
		if section == "" {
			return pageVersion[page]
		}
		return versions[page][section]
	}
	kind, status, err := kb.MapStatus(ctx, t.h.kb.store, t.user(), vm.Map)
	if err != nil {
		return tools.Result{}, err
	}
	var b strings.Builder
	var lines []string
	shown := map[string]bool{}
	var walk func(id string, d int)
	walk = func(id string, d int) {
		n := vm.ByID[id]
		line := strings.Repeat(" ", d) + kb.NodeLine(n, status[id])
		if n.PageID != "" {
			ref := n.PageID
			if n.SectionID != "" {
				ref += "#" + n.SectionID
			}
			line += fmt.Sprintf(" -> %s v%d", ref, verOf(n.PageID, n.SectionID))
		}
		lines = append(lines, line)
		shown[id] = true
		if in.Depth > 0 && d >= in.Depth {
			if len(n.Kids) > 0 {
				lines[len(lines)-1] += fmt.Sprintf(" (+%d)", countUnder(vm, id))
			}
			return
		}
		for _, k := range n.Kids {
			walk(k, d+1)
		}
	}
	walk(root.ItemID, 0)
	title := vm.Map.TitleJa
	if title == "" {
		title = vm.Map.TitleEn
	}
	fmt.Fprintf(&b, "map %s %s | %s | edition %d | %d of %d nodes", vm.Map.ID, title, vm.Map.State, vm.Map.Edition, len(lines), len(vm.Nodes))
	if kind != "" {
		b.WriteString(" | kind " + kind)
	}
	if root.Parent != "" {
		fmt.Fprintf(&b, " | root %s", root.ItemID)
	}
	b.WriteString("\n(indent = child; -> page#section vN: the section describing the node and its version)\n")
	b.WriteString(strings.Join(lines, "\n") + "\n")
	var links []string
	for _, l := range vm.Links {
		if shown[l.From] || shown[l.To] {
			links = append(links, fmt.Sprintf("%s -> %s %s", l.From, l.To, l.Ja))
		}
	}
	if len(links) > 0 {
		b.WriteString("links:\n" + strings.Join(links, "\n") + "\n")
	}
	part, _, err := t.capText(ctx, b.String(), 0, "")
	return tools.Result{Text: part}, err
}

func countUnder(vm *kb.VisibleMap, id string) int {
	n := 0
	for _, k := range vm.ByID[id].Kids {
		n += 1 + countUnder(vm, k)
	}
	return n
}

func (t *kbToolSet) search(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Q      string `json:"q"`
		Prefix string `json:"prefix"`
		Map    string `json:"map"`
		Limit  int    `json:"limit"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	if strings.TrimSpace(in.Q) == "" {
		return tools.Result{}, tools.Error("q: give at least one word")
	}
	if in.Limit <= 0 {
		in.Limit = 10
	}
	in.Limit = min(in.Limit, 20)
	st := t.h.kb.store
	hits, err := st.SearchSnippets(ctx, t.user(), in.Q, in.Prefix, 200)
	if err != nil {
		return tools.Result{}, err
	}
	v, err := t.view(ctx)
	if err != nil {
		return tools.Result{}, err
	}
	type pageHits struct {
		first kb.SnippetHit
		ask   bool
		lines []string
		secs  []string
	}
	var order []string
	pages := map[string]*pageHits{}
	skip := map[string]bool{}
	for _, hit := range hits {
		if skip[hit.PageID] {
			continue
		}
		ph := pages[hit.PageID]
		if ph == nil {
			if len(order) >= in.Limit {
				continue
			}
			d, err := v.Page(ctx, hit.PageID)
			if err != nil {
				return tools.Result{}, err
			}
			if d.Verdict == kb.Deny { // hidden pages are never listed
				skip[hit.PageID] = true
				continue
			}
			if in.Map != "" {
				f, err := st.AccessFacts(ctx, t.user(), kb.Subject{Kind: kb.SubjectPage, PageID: hit.PageID})
				if err != nil || !contains(f.Maps, in.Map) {
					skip[hit.PageID] = true
					continue
				}
			}
			ph = &pageHits{first: hit, ask: d.Verdict == kb.Ask}
			pages[hit.PageID] = ph
			order = append(order, hit.PageID)
		}
		if ph.ask || len(ph.lines) >= kbSearchSections {
			continue
		}
		ph.lines = append(ph.lines, fmt.Sprintf(" #%s %s: %s", hit.SectionID, hit.Heading, hit.Snippet))
		ph.secs = append(ph.secs, hit.SectionID)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d page(s) for %q\n", len(order), in.Q)
	for _, id := range order {
		ph := pages[id]
		if ph.ask {
			fmt.Fprintf(&b, "%s [ask] %s\n", id, ph.first.Title)
			continue
		}
		fmt.Fprintf(&b, "%s %s | %s\n", id, ph.first.Title, ph.first.Path)
		if ph.first.Lead != "" {
			b.WriteString(" 要点1: " + ph.first.Lead + "\n")
		}
		b.WriteString(strings.Join(ph.lines, "\n") + "\n")
	}
	part, _, err := t.capText(ctx, b.String(), 0, "")
	if err != nil {
		return tools.Result{}, err
	}
	for _, id := range order {
		if ph := pages[id]; !ph.ask {
			t.readEvent(ctx, id, ph.secs, "kb_search: lead and snippets")
		}
	}
	return tools.Result{Text: part}, nil
}

// --- writes

func (t *kbToolSet) author(summary string) kb.Author {
	r := t.reader()
	m := r.Model
	if m == "" {
		m = "model"
	}
	return kb.Author{Kind: kb.ActorModel, Model: m, SessionID: r.SessionID, Summary: summary}
}

// writable checks that the session may change a page: readable, or an ask page this
// session holds a read grant for. Anything else reads as absent.
func (t *kbToolSet) writable(ctx context.Context, pageID string) (*kb.Page, error) {
	p, err := t.h.kb.store.Page(ctx, t.user(), pageID)
	if err != nil {
		return nil, notFound("no page " + pageID)
	}
	v, err := t.view(ctx)
	if err != nil {
		return nil, err
	}
	d, err := v.Page(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	switch d.Verdict {
	case kb.Deny:
		return nil, notFound("no page " + pageID)
	case kb.Ask:
		key := "kb_read:" + p.ID
		if t.approved != key && t.h.store.MatchGrant(t.c.S.ID, toolKBRead, key, string(approval.Other), nowMS()) == nil {
			return nil, tools.Error("page " + pageID + " is [ask]: read it with kb_read first (the owner approves it for the session)")
		}
	}
	return p, nil
}

// saveText renders a save for the model: versions of every section and warnings.
func saveText(verb string, res *kb.SaveResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s page %s v%d (%s)\n", verb, res.Page.ID, res.Page.Version, res.Page.Path)
	if len(res.Changed) > 0 {
		b.WriteString("changed: " + strings.Join(res.Changed, " ") + "\n")
	} else {
		b.WriteString("changed: nothing (the page already had this content)\n")
	}
	var secs []string
	for id, ver := range res.Sections {
		secs = append(secs, fmt.Sprintf("%s v%d", id, ver))
	}
	sortStrings(secs)
	b.WriteString("section versions: " + strings.Join(secs, ", ") + "\n")
	if len(res.Warnings) > 0 {
		b.WriteString("warnings (saved anyway; fix them in a later patch):\n" + kb.FormatProblems(res.Warnings))
	}
	return b.String()
}

// saveErr explains a refused save: stale sections with their current text, or the
// checker's problems with the rules.
func (t *kbToolSet) saveErr(ctx context.Context, pageID string, err error) error {
	var stale *kb.StaleError
	var check *kb.CheckError
	switch {
	case errors.As(err, &stale):
		var b strings.Builder
		b.WriteString("stale version: nothing was saved. Redo the edit on the current text below.\n")
		p, perr := t.h.kb.store.Page(ctx, t.user(), pageID)
		versions, _ := t.sectionVersions(ctx, pageID)
		var ids []string
		for id := range stale.Current {
			ids = append(ids, id)
		}
		sortStrings(ids)
		for _, id := range ids {
			fmt.Fprintf(&b, "section %s is now v%d\n", id, stale.Current[id])
			if perr == nil && id != "" {
				if txt, err := t.h.kb.reader.Section(ctx, p, id, kb.ReaderOptions{Versions: versions}); err == nil {
					b.WriteString(txt)
				}
				t.readEvent(ctx, pageID, []string{id}, "kb_patch: stale")
			}
		}
		s, _ := kb.Paginate(b.String(), 0, kbResultCap-kbMarkerRoom)
		return tools.Error(s)
	case errors.As(err, &check):
		return tools.Error("the page was not saved: " + kb.FormatProblems(check.Problems))
	}
	return kbToolErr(err)
}

func (t *kbToolSet) patch(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Page    string            `json:"page"`
		Patches []kb.SectionPatch `json:"patches"`
		Summary string            `json:"summary"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	if len(in.Patches) == 0 {
		return tools.Result{}, tools.Error("patches: give at least one")
	}
	for i, pt := range in.Patches {
		if (pt.Op == kb.PatchReplace || pt.Op == kb.PatchDelete) && pt.Version <= 0 {
			return tools.Result{}, tools.Error(fmt.Sprintf("patch %d: version is required (the v=N kb_read showed for section %s)", i+1, pt.ID))
		}
	}
	p, err := t.writable(ctx, in.Page)
	if err != nil {
		return tools.Result{}, err
	}
	ctx = withKnownFilter(ctx, t.hideUnseen(p.HTML))
	res, err := t.h.kbPatchPage(ctx, t.user(), in.Page, in.Patches, t.author(in.Summary))
	if err != nil {
		return tools.Result{}, t.saveErr(ctx, in.Page, err)
	}
	return tools.Result{Text: saveText("saved", res)}, nil
}

func (t *kbToolSet) create(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Type     string   `json:"type"`
		ID       string   `json:"id"`
		Path     string   `json:"path"`
		Title    string   `json:"title"`
		Item     string   `json:"item"`
		Sections []string `json:"sections"`
		Summary  string   `json:"summary"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	pt, ok := kb.LookupPageType(in.Type)
	if !ok {
		return tools.Result{}, tools.Error(fmt.Sprintf("type %q: one of %s", in.Type, strings.Join(kbTypeNames(), ", ")))
	}
	if strings.TrimSpace(in.Title) == "" {
		return tools.Result{}, tools.Error("title is required")
	}
	v, err := t.view(ctx)
	if err != nil {
		return tools.Result{}, err
	}
	var maps []string
	if in.Item != "" {
		ok, err := v.Item(ctx, in.Item)
		if err != nil || !ok {
			return tools.Result{}, notFound("no item " + in.Item + " (create it with kb_item op=create)")
		}
		ps, _ := t.h.kb.store.ItemPlacements(ctx, t.user(), in.Item)
		for _, p := range ps {
			maps = append(maps, p.MapID)
		}
	}
	r := t.reader()
	if d := kb.Decide(r.Scope, r.Provider, v.Rules, kb.Facts{Kind: kb.SubjectPage, Path: in.Path, Maps: maps, Label: kb.LabelNormal}); d.Verdict == kb.Deny {
		return tools.Result{}, tools.Error("this session may not write there: " + d.Reason)
	}
	src, err := composePage(pt, in.Title, in.Item, in.Sections)
	if err != nil {
		return tools.Result{}, err
	}
	ctx = withKnownFilter(ctx, t.hideUnseen(""))
	res, err := t.h.kbCreatePage(ctx, t.user(), kb.NewPage{ID: in.ID, Path: in.Path, Title: in.Title, Type: in.Type, HTML: src}, in.Item, t.author(in.Summary))
	if err != nil {
		return tools.Result{}, t.saveErr(ctx, in.ID, err)
	}
	return tools.Result{Text: saveText("created", res)}, nil
}

func (t *kbToolSet) propose(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in KBProposal
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	v, err := t.view(ctx)
	if err != nil {
		return tools.Result{}, err
	}
	vm, err := v.Visible(ctx, in.Map)
	if err != nil {
		return tools.Result{}, err
	}
	if vm == nil {
		return tools.Result{}, notFound("no map " + in.Map)
	}
	all, err := t.h.kb.store.Placements(ctx, t.user(), in.Map)
	if err != nil {
		return tools.Result{}, err
	}
	placed := map[string]bool{}
	kids := map[string][]string{}
	for _, p := range all {
		placed[p.ItemID] = true
		kids[p.Parent] = append(kids[p.Parent], p.ItemID)
	}
	in.Hidden = make([]int, len(in.Changes))
	for i, op := range in.Changes {
		for _, id := range append([]string{op.Item, op.Parent, op.To}, op.Order...) {
			if id == "" || !placed[id] {
				continue // a new item, or one the store reports as absent
			}
			if n := vm.ByID[id]; n == nil || n.Ask {
				return tools.Result{}, notFound("item " + id + " is not on map " + in.Map)
			}
		}
		if op.Op == kb.OpRemove && op.Subtree && placed[op.Item] {
			in.Hidden[i] = hiddenUnder(kids, vm, op.Item)
		}
	}
	r := t.reader()
	return t.h.kbProposeStructure(ctx, t.user(), r.SessionID, r.Model, in, "ja")
}

// hiddenUnder counts the nodes below id the reader cannot see: a removed subtree takes
// them too, and the owner's card says so.
func hiddenUnder(kids map[string][]string, vm *kb.VisibleMap, id string) int {
	n := 0
	for _, k := range kids[id] {
		if vm.ByID[k] == nil {
			n++
		}
		n += hiddenUnder(kids, vm, k)
	}
	return n
}

// status sets a node's status on a project map. Hidden and ask nodes read as absent,
// as in kb_propose; the store refuses subject maps and records the map event.
func (t *kbToolSet) status(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Map    string `json:"map"`
		Item   string `json:"item"`
		Status string `json:"status"`
		Note   string `json:"note"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	if in.Status == "" {
		return tools.Result{}, tools.Error("status: expected one of " + strings.Join(kb.NodeStatusNames(), ", "))
	}
	v, err := t.view(ctx)
	if err != nil {
		return tools.Result{}, err
	}
	vm, err := v.Visible(ctx, in.Map)
	if err != nil {
		return tools.Result{}, err
	}
	if vm == nil {
		return tools.Result{}, notFound("no map " + in.Map)
	}
	if n := vm.ByID[in.Item]; n == nil || n.Ask {
		return tools.Result{}, notFound("item " + in.Item + " is not on map " + in.Map)
	}
	ns, err := t.h.kb.store.SetNodeStatus(ctx, t.user(), in.Map, in.Item, in.Status, in.Note, t.author(""))
	if err != nil {
		return tools.Result{}, err
	}
	return tools.Result{Text: fmt.Sprintf("status of %s on map %s: %s", in.Item, in.Map, ns.Status)}, nil
}

func sortStrings(xs []string) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j] < xs[j-1]; j-- {
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
}
