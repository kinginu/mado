package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/inbox"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

// The hub tools of chats and code sessions (DESIGN §35.1): a few general verbs over
// the stores. Each dispatches to the store's own operation (kbToolSet, kbRecordSet,
// workTools, the inbox), so access labels, scopes and provenance stay where they were.
// The definitions are the same bytes for every session; what a session may reach is
// decided at run time.

// hubToolNames are the tools of the set, sorted.
var hubToolNames = []string{toolname.Guide, toolname.MapWrite, toolname.PageWrite, toolname.Propose, toolname.Read,
	toolname.RecordQuery, toolname.RecordWrite, toolname.Search}

func enumProp(desc string, values ...string) map[string]any {
	m := map[string]any{"type": "string", "enum": values}
	if desc != "" {
		m["description"] = desc
	}
	return m
}

var objProp = func(desc string) map[string]any { return map[string]any{"type": "object", "description": desc} }

// hubToolDefs are constant: no session, scope or project changes a byte.
var hubToolDefs = []messages.Tool{
	{Name: toolname.Search, Description: prompts.Search, InputSchema: kbSchema(map[string]any{
		"q":       strProp("Words; every word must occur. Empty lists the newest of one store."),
		"store":   enumProp("Only this store (default all).", "pages", "records", "inbox", "items"),
		"limit":   intProp("Hits per store, at most 50."),
		"prefix":  strProp("pages: only under this path."),
		"map":     strProp("pages: only those describing items on this map."),
		"type":    strProp("records: a type name; inbox: an item kind (mail, message, feed, mention)."),
		"project": strProp("records: a project page id."),
		"from":    strProp("records, inbox: first date YYYY-MM-DD."),
		"to":      strProp("records: last date YYYY-MM-DD."),
		"account": strProp("inbox: an account name.")})},
	{Name: toolname.Read, Description: prompts.Read, InputSchema: kbSchema(map[string]any{
		"handle": strProp("e.g. outline, map:os/vm-tlb, page:tlb#pitfalls, record:12, more:h-1."),
		"cursor": intProp("page, more: the byte offset to continue from."),
		"depth":  intProp("map: levels below the root (default all)."),
		"budget": intProp("outline: token budget, 200 to 8000 (default 1500).")}, "handle")},
	{Name: toolname.RecordWrite, Description: prompts.RecordWrite + recordsZoneNote, InputSchema: kbSchema(map[string]any{
		"op":         enumProp("", "add", "update", "delete"),
		"type":       strProp("add: the type name; work and attempt as described in guide topic=work."),
		"id":         intProp("update, delete: the record id."),
		"data":       objProp("The type's fields; on update only those to change (null removes one)."),
		"project":    strProp("A project page id; \"\" for none (a work item then sits in the inbox)."),
		"ts":         strProp("Event time: RFC 3339, or local \"YYYY-MM-DD HH:MM\". Omit for now."),
		"date":       strProp("Local date YYYY-MM-DD when only the day is known."),
		"tz":         strProp("IANA zone of the event when not the user's usual one."),
		"source_ref": strProp("add: a reference such as a URL or a message id.")}, "op")},
	{Name: toolname.RecordQuery, Description: prompts.RecordQuery + recordsZoneNote, InputSchema: kbSchema(map[string]any{
		"type":    strProp("One type name."),
		"types":   strList("Several type names."),
		"from":    strProp("First local date YYYY-MM-DD, inclusive."),
		"to":      strProp("Last local date YYYY-MM-DD, inclusive."),
		"q":       strProp("Words in the text fields."),
		"project": strProp("Only this project page id; * every project."),
		"where":   objProp("Field values to keep: {\"status\": [\"planned\", \"active\"]}."),
		"limit":   intProp("At most 200; default 50."),
		"aggregate": map[string]any{"type": "object", "description": "Aggregate one type instead of listing; a sum of durations counts each day's overlap.",
			"properties": map[string]any{
				"fn":    enumProp("", records.AggFns()...),
				"field": strProp("A numeric field, or list.field (items.kcal); not for count."),
				"group": enumProp("", records.AggGroups()...)}, "required": []string{"fn"}, "additionalProperties": false}})},
	{Name: toolname.PageWrite, Description: prompts.PageWrite, InputSchema: kbSchema(map[string]any{
		"op":       enumProp("", "create", "patch", "header", "verify", "correct"),
		"page":     strProp("The page id (create: the new id, [a-z0-9][a-z0-9-]*)."),
		"summary":  strProp("One line on what changed and why."),
		"type":     strProp("create: a page type (guide topic=types)."),
		"path":     strProp("create: folders and name, joined by /."),
		"title":    strProp("create, header: a short noun phrase."),
		"props":    objProp("create, header: {name: value} from the type's list; \"\" removes one."),
		"basis":    strProp("create, header: the page's default basis."),
		"item":     strProp("create: the item the page describes."),
		"sections": strList("create: <section id data-role> elements in skeleton order; missing ones start empty."),
		"patches":  map[string]any{"type": "array", "description": "patch: applied in order.", "items": kbPatchItem},
		"section":  strProp("verify, correct: the section id."),
		"evidence": strProp("verify, correct: a command, log, measurement or link."),
		"was":      strProp("correct: what the section said, in one sentence."),
		"now":      strProp("correct: what replaces it, in one sentence."),
		"html":     strProp("correct: the new section (omit when the page already says it)."),
		"version":  intProp("correct with html: the section's v=N.")}, "op", "page")},
	{Name: toolname.MapWrite, Description: prompts.MapWrite, InputSchema: kbSchema(map[string]any{
		"op":       enumProp("", "create", "update", "link", "status"),
		"item":     strProp("The item id [a-z0-9][a-z0-9-]*."),
		"ja":       strProp("create, update: Japanese label."),
		"en":       strProp("create, update: English label."),
		"gloss_ja": strProp("create, update: Japanese gloss."),
		"gloss_en": strProp("create, update: English gloss."),
		"page":     strProp("link: the page id."),
		"section":  strProp("link: the section id."),
		"version":  intProp("link: the section's v=N."),
		"map":      strProp("status: the project map id."),
		"status":   enumProp("status: verification, or progress for sequence steps.", kb.NodeStatusNames()...),
		"note":     strProp("status: what showed it, in one line.")}, "op", "item")},
	{Name: toolname.Propose, Description: prompts.Propose, InputSchema: kbSchema(map[string]any{
		"kind":         enumProp("", "record_type", "map", "session"),
		"definition":   objProp("record_type: the type definition."),
		"map":          strProp("map: the map id."),
		"changes":      map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "map: the structure operations."},
		"reason":       strProp("map: why, in one or two sentences, for the owner."),
		"session_kind": enumProp("session: a chat or a code session.", "chat", "code"),
		"item":         intProp("session: the work item id."),
		"approach":     strProp("session: the approach, in one line."),
		"brief":        strProp("session: the new session's first message, at most 4000 bytes."),
		"machine":      strProp("session: machine for a code session (default the project's)."),
		"cwd":          strProp("session: directory for a code session (default the project's)."),
		"profile":      strProp("session: profile."),
		"model":        strProp("session: main model.")}, "kind")},
	{Name: toolname.Guide, Description: prompts.Guide, InputSchema: kbSchema(map[string]any{
		"topic": strProp("A topic, e.g. workflow, work, record-types, type:concept.")})},
}

// recordsZoneNote ends the record tools' descriptions; the zone is in record-types,
// so the definitions do not carry a per-owner value.
const recordsZoneNote = " Times are in the user's zone (guide topic=record-types)."

// hubTools is the set of one session. approved is the grant key the owner approved
// for this run (an ask read resumed by its approval).
type hubTools struct {
	h        *Hub
	c        toolCtx
	approved string
}

// generalTools is the registry's offer; nil when the hub keeps no knowledge at all.
func (h *Hub) generalTools(c toolCtx) chat.ToolSet {
	if c.S == nil || (h.kb == nil && h.records == nil && h.inbox == nil) {
		return nil
	}
	return &hubTools{h: h, c: c}
}

func (t *hubTools) Defs() []messages.Tool { return hubToolDefs }

func (t *hubTools) MaxToolRounds() int { return kbToolRounds }

func (t *hubTools) owner() string { return t.c.S.OwnerSub }

// --- the stores

var errNoStore = func(what string) error { return tools.Error(what + " are not available to this session") }

func (t *hubTools) kbSet() (*kbToolSet, error) {
	if t.h.kb == nil {
		return nil, errNoStore("pages and maps")
	}
	return &kbToolSet{h: t.h, c: t.c, approved: t.approved}, nil
}

func (t *hubTools) recSet() (*kbRecordSet, error) {
	rs := t.h.kbRecordTools(t.c)
	if rs == nil || t.h.kb == nil {
		return nil, errNoStore("records")
	}
	rs.approved = t.approved
	return rs, nil
}

func (t *hubTools) workSet() (*workTools, error) {
	w := t.h.workToolSet(t.c)
	if w == nil {
		return nil, errNoStore("work items")
	}
	return w, nil
}

func (t *hubTools) inboxSet() (inbox.ChatTools, error) {
	if t.h.inbox == nil || t.c.Scope.Mode == ScopeRestricted { // inbox items have no scope of their own
		return inbox.ChatTools{}, errNoStore("inbox items")
	}
	return inbox.ChatTools{Store: t.h.inbox.store, Owner: t.owner()}, nil
}

// sub encodes an internal operation's input, leaving out empty values.
func sub(m map[string]any) json.RawMessage {
	out := map[string]any{}
	for k, v := range m {
		switch x := v.(type) {
		case nil:
			continue
		case string:
			if x == "" {
				continue
			}
		case int:
			if x == 0 {
				continue
			}
		case int64:
			if x == 0 {
				continue
			}
		case json.RawMessage:
			if len(bytes.TrimSpace(x)) == 0 {
				continue
			}
		case []string:
			if x == nil {
				continue
			}
		}
		out[k] = v
	}
	b, _ := json.Marshal(out)
	return b
}

func (t *hubTools) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	var res tools.Result
	var err error
	switch name {
	case toolname.Search:
		res, err = t.search(ctx, input)
	case toolname.Read:
		res, err = t.read(ctx, input)
	case toolname.RecordWrite:
		res, err = t.recordWrite(ctx, input)
	case toolname.RecordQuery:
		res, err = t.recordQuery(ctx, input)
	case toolname.PageWrite:
		res, err = t.pageWrite(ctx, input)
	case toolname.MapWrite:
		res, err = t.mapWrite(ctx, input)
	case toolname.Propose:
		res, err = t.propose(ctx, input)
	case toolname.Guide:
		res, err = t.guide(ctx, input)
	default:
		return tools.Result{}, tools.Error("unknown tool " + name)
	}
	if err != nil {
		return tools.Result{}, err
	}
	if res.Approval != nil && name != toolname.Propose {
		// An ask read resumes as the call the model made, not the operation behind it.
		var a kbAskCont
		if json.Unmarshal(res.Approval.Continuation, &a) == nil && a.Key != "" {
			a.Tool, a.Input = name, input
			res.Approval.Continuation, _ = json.Marshal(a)
		}
	}
	return res, nil
}

// --- search

type searchIn struct {
	Q       string `json:"q"`
	Store   string `json:"store"`
	Limit   int    `json:"limit"`
	Prefix  string `json:"prefix"`
	Map     string `json:"map"`
	Type    string `json:"type"`
	Project string `json:"project"`
	From    string `json:"from"`
	To      string `json:"to"`
	Account string `json:"account"`
}

var searchStores = []string{"pages", "records", "inbox", "items"}

func (t *hubTools) search(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in searchIn
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	in.Q = strings.TrimSpace(in.Q)
	stores := searchStores
	if in.Store != "" {
		if !slices.Contains(searchStores, in.Store) {
			return tools.Result{}, tools.Error("store: one of " + strings.Join(searchStores, ", "))
		}
		stores = []string{in.Store}
	} else if in.Q == "" {
		return tools.Result{}, tools.Error("q: give words, or name a store to list its newest")
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 10
		if len(stores) > 1 {
			limit = 5
		}
	}
	limit = min(limit, 50)
	var parts []string
	for _, st := range stores {
		var text string
		var err error
		switch st {
		case "pages":
			text, err = t.searchPages(ctx, in, limit)
		case "records":
			var res tools.Result
			res, err = t.searchRecords(ctx, in, limit)
			if res.Approval != nil {
				return res, nil
			}
			text = res.Text
		case "inbox":
			text, err = t.searchInbox(ctx, in, limit)
		case "items":
			text, err = t.searchItems(ctx, in)
		}
		if err != nil {
			if len(stores) == 1 {
				return tools.Result{}, err
			}
			text = st + ": " + err.Error() + "\n"
		}
		parts = append(parts, text)
	}
	ts := &kbToolSet{h: t.h, c: t.c}
	out := strings.Join(parts, "")
	if t.h.kb == nil || slices.Equal(stores, []string{"pages"}) { // the page search caps itself
		return tools.Result{Text: out}, nil
	}
	part, _, err := ts.capText(ctx, out, 0, "")
	return tools.Result{Text: part}, err
}

func (t *hubTools) searchPages(ctx context.Context, in searchIn, limit int) (string, error) {
	ks, err := t.kbSet()
	if err != nil {
		return "", err
	}
	if in.Q == "" { // a listing: every page unless a limit is given
		limit = in.Limit
	} else {
		limit = min(limit, 20)
	}
	res, err := ks.Run(ctx, toolname.KBSearch, sub(map[string]any{"q": in.Q, "prefix": in.Prefix, "map": in.Map, "limit": limit}))
	if err != nil {
		return "", err
	}
	return "pages: " + res.Text, nil
}

func (t *hubTools) searchItems(ctx context.Context, in searchIn) (string, error) {
	ks, err := t.kbSet()
	if err != nil {
		return "", err
	}
	res, err := ks.Run(ctx, toolname.KBItem, sub(map[string]any{"op": "find", "q": in.Q}))
	if err != nil {
		return "", err
	}
	return "items: " + res.Text, nil
}

func (t *hubTools) searchInbox(ctx context.Context, in searchIn, limit int) (string, error) {
	ib, err := t.inboxSet()
	if err != nil {
		return "", err
	}
	res, err := ib.Run(ctx, toolname.SearchInbox, sub(map[string]any{"query": in.Q, "account": in.Account, "kind": in.Type,
		"since": in.From, "limit": limit}))
	if err != nil {
		return "", err
	}
	var out struct {
		Items []struct {
			ID                                     int64
			TS, Account, Kind, Author, Title, Text string
			URL                                    string
		}
	}
	_ = json.Unmarshal([]byte(res.Text), &out)
	var b strings.Builder
	fmt.Fprintf(&b, "inbox: %d item(s) of third-party text. %s\n", len(out.Items), prompts.Untrusted("their text"))
	for _, it := range out.Items {
		fmt.Fprintf(&b, "inbox:%d %s %s %s: %s", it.ID, it.TS, it.Account, it.Author, oneLine(it.Title))
		if it.Text != "" {
			b.WriteString(" | " + oneLine(it.Text))
		}
		if it.URL != "" {
			b.WriteString(" | " + it.URL)
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func clipLine(s string, n int) string {
	s = oneLine(s)
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n-1]) + "…"
	}
	return s
}

// searchRecords lists matching records as handles with their summaries, under the
// access labels: an ask type is skipped unless named, then it asks.
func (t *hubTools) searchRecords(ctx context.Context, in searchIn, limit int) (tools.Result, error) {
	rs, err := t.recSet()
	if err != nil {
		return tools.Result{}, err
	}
	if err := rs.decide(ctx); err != nil {
		return tools.Result{}, tools.Error("the records store failed")
	}
	q := queryIn{Type: in.Type, From: in.From, To: in.To, Q: in.Q, Project: in.Project}
	raw, _ := json.Marshal(q)
	types, skipped, ask, err := rs.queryTypes(ctx, q, raw)
	if err != nil || ask != nil {
		if ask != nil {
			return *ask, nil
		}
		return tools.Result{}, err
	}
	if len(types) == 0 {
		return tools.Result{Text: "records: 0\n" + skippedNote(skipped)}, nil
	}
	project := in.Project
	if project == "*" {
		project = ""
	}
	recs, more, err := rs.full.Store.Find(t.owner(), records.Query{Types: types, From: in.From, To: in.To, Q: in.Q, Project: project, Limit: limit})
	if err != nil {
		return tools.Result{}, recordsErr(err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "records: %d", len(recs))
	if more {
		b.WriteString(" (more: narrow it, or use record_query)")
	}
	b.WriteString("\n")
	for _, r := range recs {
		summary := ""
		if ty, err := rs.full.Store.Type(t.owner(), r.Type); err == nil {
			summary = ty.RenderSummary(r.Data)
		}
		fmt.Fprintf(&b, "record:%d %s %s", r.ID, r.Type, r.Date)
		if r.Project != "" {
			b.WriteString(" [" + r.Project + "]")
		}
		b.WriteString(" " + clipLine(summary, 200) + "\n")
	}
	b.WriteString(skippedNote(skipped))
	return tools.Result{Text: b.String()}, nil
}

// --- read

type readIn struct {
	Handle string `json:"handle"`
	Cursor int    `json:"cursor"`
	Depth  int    `json:"depth"`
	Budget int    `json:"budget"`
}

const readHandles = "outline, map:ID[/ITEM], page:ID[#SECTION], record:N, inbox:N, session:ID, more:H"

func (t *hubTools) read(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in readIn
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	h := strings.TrimSpace(in.Handle)
	kind, rest, _ := strings.Cut(h, ":")
	if h == "outline" {
		kind = "outline"
	}
	num := func() (int64, error) {
		n, err := strconv.ParseInt(rest, 10, 64)
		if err != nil || n <= 0 {
			return 0, tools.Error(kind + ":N takes a number, e.g. " + kind + ":12")
		}
		return n, nil
	}
	switch kind {
	case "outline", "map", "page", "more":
		ks, err := t.kbSet()
		if err != nil {
			return tools.Result{}, err
		}
		switch kind {
		case "outline":
			return ks.Run(ctx, toolname.KBOutline, sub(map[string]any{"budget": in.Budget}))
		case "map":
			m, root, _ := strings.Cut(rest, "/")
			return ks.Run(ctx, toolname.KBMap, sub(map[string]any{"map": m, "root": root, "depth": in.Depth}))
		case "page":
			p, sec, _ := strings.Cut(rest, "#")
			if p == "" {
				return tools.Result{}, tools.Error("page:ID takes a page id")
			}
			return ks.Run(ctx, toolname.KBRead, sub(map[string]any{"page": p, "section": sec, "cursor": in.Cursor}))
		default:
			return ks.Run(ctx, toolname.KBMore, sub(map[string]any{"handle": rest, "cursor": in.Cursor}))
		}
	case "record":
		id, err := num()
		if err != nil {
			return tools.Result{}, err
		}
		return t.readRecord(ctx, id)
	case "inbox":
		id, err := num()
		if err != nil {
			return tools.Result{}, err
		}
		ib, err := t.inboxSet()
		if err != nil {
			return tools.Result{}, err
		}
		res, err := ib.Run(ctx, toolname.GetItem, sub(map[string]any{"id": id}))
		if err == nil {
			res.Text = prompts.Untrusted("the item's text") + "\n" + res.Text
		}
		return res, err
	case "session":
		if t.c.S.Concierge { // the sessions this concierge started; "" lists them all
			return t.h.sessionStatus(t.c.S.ID, t.owner(), rest)
		}
		w, err := t.workSet()
		if err != nil {
			return tools.Result{}, err
		}
		return w.Run(ctx, toolname.SessionStatus, sub(map[string]any{"session": rest}))
	}
	return tools.Result{}, tools.Error("handle: one of " + readHandles)
}

// readRecord reads one record: a work item with its attempts, an attempt in full,
// any other record as stored; an ask type asks first.
func (t *hubTools) readRecord(ctx context.Context, id int64) (tools.Result, error) {
	rs, err := t.recSet()
	if err != nil {
		return tools.Result{}, err
	}
	if err := rs.decide(ctx); err != nil {
		return tools.Result{}, tools.Error("the records store failed")
	}
	r, err := rs.full.Store.Get(t.owner(), id)
	if err != nil || r.DeletedAt != 0 {
		return tools.Result{}, notFound(fmt.Sprintf("no record %d", id))
	}
	d, ok := rs.verdicts[r.Type]
	if !ok || d.Verdict == kb.Deny || !slices.Contains(rs.view.Allowed, r.Type) {
		return tools.Result{}, notFound(fmt.Sprintf("no record %d", id))
	}
	switch r.Type {
	case workType, attemptType:
		w, err := t.workSet()
		if err != nil {
			return tools.Result{}, err
		}
		in := map[string]any{"id": r.ID}
		if r.Type == attemptType {
			in = map[string]any{"id": iOf(dataOf(r), "item"), "attempt": r.ID}
		}
		return w.Run(ctx, toolname.WorkItem, sub(in))
	}
	if d.Verdict == kb.Ask && t.approved != kbTypeGrant(r.Type) {
		raw, _ := json.Marshal(queryIn{Type: r.Type})
		_, _, ask, err := rs.queryTypes(ctx, queryIn{Type: r.Type}, raw)
		if err != nil {
			return tools.Result{}, err
		}
		if ask != nil {
			return *ask, nil
		}
	}
	v := map[string]any{"id": r.ID, "type": r.Type, "time": r.Time().Format(time.RFC3339), "date": r.Date, "data": r.Data}
	if r.Project != "" {
		v["project"] = r.Project
	}
	if ty, err := rs.full.Store.Type(t.owner(), r.Type); err == nil {
		if s := ty.RenderSummary(r.Data); s != "" {
			v["summary"] = s
		}
	}
	b, _ := json.Marshal(map[string]any{"record": v})
	return tools.Result{Text: string(b)}, nil
}

// --- records

type recordWriteIn struct {
	Op        string          `json:"op"`
	Type      string          `json:"type"`
	ID        int64           `json:"id"`
	Data      json.RawMessage `json:"data"`
	Project   *string         `json:"project"`
	TS        json.RawMessage `json:"ts"`
	Date      string          `json:"date"`
	TZ        string          `json:"tz"`
	SourceRef string          `json:"source_ref"`
}

func (t *hubTools) recordWrite(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in recordWriteIn
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	rs, err := t.recSet()
	if err != nil {
		return tools.Result{}, err
	}
	typ := t.typeName(in.Type)
	if in.ID != 0 && in.Op != "add" {
		r, err := rs.full.Store.Get(t.owner(), in.ID)
		if err == nil && r.DeletedAt == 0 && (r.Type == workType || r.Type == attemptType) {
			typ = r.Type
		}
	}
	when := map[string]any{"ts": in.TS, "date": in.Date, "tz": in.TZ}
	switch in.Op {
	case "add", "update":
	case "delete":
		if in.ID == 0 {
			return tools.Result{}, tools.Error("delete: give id")
		}
		return rs.Run(ctx, toolname.RecordDelete, sub(map[string]any{"id": in.ID}))
	default:
		return tools.Result{}, tools.Error("op: add, update or delete")
	}
	switch typ {
	case attemptType:
		w, err := t.workSet()
		if err != nil {
			return tools.Result{}, err
		}
		if in.ID != 0 { // a session writes only its own attempt
			if own := t.h.sessionAttempt(t.owner(), t.c.S.ID); own == nil || own.ID != in.ID {
				return tools.Result{}, tools.Error(fmt.Sprintf("attempt %d is not this session's: a session writes only its own (type attempt, no id)", in.ID))
			}
		}
		return w.Run(ctx, toolname.AttemptUpdate, in.Data)
	case workType:
		w, err := t.workSet()
		if err != nil {
			return tools.Result{}, err
		}
		if in.Op == "update" && in.ID == 0 {
			return tools.Result{}, tools.Error("update: give id")
		}
		data := in.Data
		if in.Op == "add" && in.Type == "issue" {
			data = withDefault(data, "kind", "issue")
		}
		return w.saveItem(map[string]bool{"add": false, "update": true}[in.Op], in.ID, in.Project, data)
	}
	if in.Op == "add" {
		if in.Type == "" {
			return tools.Result{}, tools.Error("add: give type (guide topic=record-types lists them)")
		}
		m := map[string]any{"type": in.Type, "data": in.Data, "source_ref": in.SourceRef}
		if in.Project != nil {
			m["project"] = *in.Project
		}
		for k, v := range when {
			m[k] = v
		}
		return rs.Run(ctx, toolname.RecordAdd, sub(m))
	}
	if in.ID == 0 {
		return tools.Result{}, tools.Error("update: give id")
	}
	m := map[string]any{"id": in.ID, "data": in.Data}
	for k, v := range when {
		m[k] = v
	}
	raw := sub(m)
	if in.Project != nil { // "" moves the record out of its project, so it is kept
		var x map[string]any
		_ = json.Unmarshal(raw, &x)
		x["project"] = *in.Project
		raw, _ = json.Marshal(x)
	}
	return rs.Run(ctx, toolname.RecordUpdate, raw)
}

// typeName is the type a name reads as: issue is a work item unless the owner has a
// type of their own by that name.
func (t *hubTools) typeName(name string) string {
	if t.h.records == nil || name == "" {
		return name
	}
	if ty, err := t.h.records.Type(t.owner(), name); err == nil {
		return ty.Name
	}
	return name
}

// withDefault sets key in a JSON object unless it is there.
func withDefault(data json.RawMessage, key string, v any) json.RawMessage {
	m := map[string]json.RawMessage{}
	if len(data) > 0 && json.Unmarshal(data, &m) != nil {
		return data
	}
	if _, ok := m[key]; !ok {
		m[key], _ = json.Marshal(v)
	}
	b, _ := json.Marshal(m)
	return b
}

func (t *hubTools) recordQuery(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in queryIn
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	types := in.Types
	if in.Type != "" {
		types = append(slices.Clone(types), in.Type)
	}
	if len(types) == 1 && t.typeName(types[0]) == workType && in.Aggregate == nil {
		w, err := t.workSet()
		if err != nil {
			return tools.Result{}, err
		}
		where := in.Where
		if types[0] == "issue" {
			where = withWhere(where, "kind", "issue")
		}
		return w.list(in.Project, where, in.Q, in.Limit)
	}
	rs, err := t.recSet()
	if err != nil {
		return tools.Result{}, err
	}
	return rs.Run(ctx, toolname.RecordQuery, input)
}

func withWhere(w map[string]any, k string, v any) map[string]any {
	out := map[string]any{k: v}
	for x, y := range w {
		out[x] = y
	}
	return out
}

// --- pages and maps

type pageWriteIn struct {
	Op       string             `json:"op"`
	Page     string             `json:"page"`
	Summary  string             `json:"summary"`
	Type     string             `json:"type"`
	Path     string             `json:"path"`
	Title    string             `json:"title"`
	Item     string             `json:"item"`
	Sections []string           `json:"sections"`
	Patches  []json.RawMessage  `json:"patches"`
	Section  string             `json:"section"`
	Evidence string             `json:"evidence"`
	Was      string             `json:"was"`
	Now      string             `json:"now"`
	HTML     string             `json:"html"`
	Version  int64              `json:"version"`
	Props    map[string]*string `json:"props"`
	Basis    *string            `json:"basis"`
}

func (t *hubTools) pageWrite(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in pageWriteIn
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	ks, err := t.kbSet()
	if err != nil {
		return tools.Result{}, err
	}
	switch in.Op {
	case "create":
		m := map[string]any{"type": in.Type, "id": in.Page, "path": in.Path, "title": in.Title,
			"item": in.Item, "sections": in.Sections, "summary": in.Summary}
		if in.Props != nil {
			m["props"] = in.Props
		}
		if in.Basis != nil {
			m["basis"] = *in.Basis
		}
		return ks.Run(ctx, toolname.KBPageCreate, sub(m))
	case "header":
		var title *string
		if in.Title != "" {
			title = &in.Title
		}
		res, err := ks.header(ctx, in.Page, in.Summary, kb.HeaderEdit{Title: title, Props: in.Props, Basis: in.Basis})
		if err != nil {
			return tools.Result{}, kbToolErr(err)
		}
		return res, nil
	case "patch":
		m := map[string]any{"page": in.Page, "patches": in.Patches, "summary": in.Summary}
		if in.Patches == nil {
			m["patches"] = []any{}
		}
		return ks.Run(ctx, toolname.KBPatch, sub(m))
	case "verify":
		return ks.Run(ctx, toolname.KBVerify, sub(map[string]any{"page": in.Page, "section": in.Section, "evidence": in.Evidence}))
	case "correct":
		return ks.Run(ctx, toolname.KBCorrect, sub(map[string]any{"page": in.Page, "section": in.Section, "was": in.Was, "now": in.Now,
			"evidence": in.Evidence, "html": in.HTML, "version": in.Version}))
	}
	return tools.Result{}, tools.Error("op: create, patch, header, verify or correct")
}

type mapWriteIn struct {
	Op      string  `json:"op"`
	Item    string  `json:"item"`
	Ja      *string `json:"ja"`
	En      *string `json:"en"`
	GlossJa *string `json:"gloss_ja"`
	GlossEn *string `json:"gloss_en"`
	Page    string  `json:"page"`
	Section string  `json:"section"`
	Version int64   `json:"version"`
	Map     string  `json:"map"`
	Status  string  `json:"status"`
	Note    string  `json:"note"`
}

func (t *hubTools) mapWrite(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in mapWriteIn
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	ks, err := t.kbSet()
	if err != nil {
		return tools.Result{}, err
	}
	switch in.Op {
	case "create", "update", "link":
		m := map[string]any{"op": in.Op, "id": in.Item, "page": in.Page, "section": in.Section, "version": in.Version}
		raw := sub(m)
		var x map[string]any
		_ = json.Unmarshal(raw, &x)
		for k, p := range map[string]*string{"ja": in.Ja, "en": in.En, "gloss_ja": in.GlossJa, "gloss_en": in.GlossEn} {
			if p != nil { // "" clears a label, so it is kept
				x[k] = *p
			}
		}
		raw, _ = json.Marshal(x)
		return ks.Run(ctx, toolname.KBItem, raw)
	case "status":
		return ks.Run(ctx, toolname.KBStatus, sub(map[string]any{"map": in.Map, "item": in.Item, "status": in.Status, "note": in.Note}))
	}
	return tools.Result{}, tools.Error("op: create, update, link or status (find items with search store=items)")
}

// --- propose

type proposeIn struct {
	Kind        string          `json:"kind"`
	Definition  json.RawMessage `json:"definition"`
	Map         string          `json:"map"`
	Changes     json.RawMessage `json:"changes"`
	Reason      string          `json:"reason"`
	SessionKind string          `json:"session_kind"`
	Item        int64           `json:"item"`
	Approach    string          `json:"approach"`
	Brief       string          `json:"brief"`
	Machine     string          `json:"machine"`
	CWD         string          `json:"cwd"`
	Profile     string          `json:"profile"`
	Model       string          `json:"model"`
}

// proposeCont wraps the continuation of the request behind a propose call, so one
// handler can hand it to the kind's own.
type proposeCont struct {
	Kind string          `json:"kind"`
	Cont json.RawMessage `json:"cont,omitempty"`
}

// Proposal kinds.
const (
	proposeRecordType = "record_type"
	proposeMap        = "map"
	proposeSession    = "session"
)

func (t *hubTools) propose(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in proposeIn
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	var res tools.Result
	var err error
	switch in.Kind {
	case proposeRecordType:
		rs, e := t.recSet()
		if e != nil {
			return tools.Result{}, e
		}
		if rs.full.Propose == nil || rs.full.Restricted {
			return tools.Result{}, tools.Error("record types cannot be proposed in this session's scope")
		}
		res, err = rs.full.Run(ctx, toolname.ProposeRecordType, sub(map[string]any{"definition": in.Definition}))
	case proposeMap:
		ks, e := t.kbSet()
		if e != nil {
			return tools.Result{}, e
		}
		res, err = ks.Run(ctx, toolname.KBPropose, sub(map[string]any{"map": in.Map, "changes": in.Changes, "reason": in.Reason}))
	case proposeSession:
		w, e := t.workSet()
		if e != nil {
			return tools.Result{}, e
		}
		res, err = w.Run(ctx, toolname.SessionStart, sub(map[string]any{"kind": in.SessionKind, "item": in.Item, "approach": in.Approach,
			"brief": in.Brief, "machine": in.Machine, "cwd": in.CWD, "profile": in.Profile, "model": in.Model}))
	default:
		return tools.Result{}, tools.Error("kind: record_type, map or session")
	}
	if err != nil || res.Approval == nil {
		return res, err
	}
	// A proposal always raises the owner's card: no grant key, so no grant covers it.
	res.Approval.GrantKey, res.Approval.Scopes = "", nil
	res.Approval.Continuation, _ = json.Marshal(proposeCont{Kind: in.Kind, Cont: res.Approval.Continuation})
	return res, nil
}

// --- guide

// hubGuideTopics are the guide topics of the hub besides the page vocabulary's.
var hubGuideTopics = [][2]string{
	{"work", "work items, attempts and starting a session"},
	{"record-types", "the user's record types with their fields, and the time now (record-type:NAME for one)"},
	{"define-record-type", "the definition propose kind=record_type takes"},
	{"map-changes", "the changes propose kind=map takes"},
	{"people", "person records and meeting pages"},
}

func (t *hubTools) guide(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Topic string `json:"topic"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	topic := strings.TrimSpace(in.Topic)
	switch {
	case topic == "work":
		return tools.Result{Text: prompts.GuideWork}, nil
	case topic == "define-record-type":
		return tools.Result{Text: prompts.GuideDefineRecordType}, nil
	case topic == "map-changes":
		return tools.Result{Text: prompts.GuideMapChanges}, nil
	case topic == "people":
		return tools.Result{Text: prompts.GuidePeople}, nil
	case topic == "record-types" || strings.HasPrefix(topic, "record-type:"):
		rs, err := t.recSet()
		if err != nil {
			return tools.Result{}, err
		}
		_, name, _ := strings.Cut(topic, ":")
		return rs.Run(ctx, toolname.RecordTypes, sub(map[string]any{"type": name}))
	}
	s, err := kb.Guide(topic)
	if err != nil {
		var names []string
		for _, x := range hubGuideTopics {
			names = append(names, x[0])
		}
		return tools.Result{}, tools.Error(err.Error() + ", " + strings.Join(names, ", "))
	}
	if topic == "" || topic == "index" {
		var b strings.Builder
		b.WriteString(s)
		for _, x := range hubGuideTopics {
			fmt.Fprintf(&b, "- %s: %s\n", x[0], x[1])
		}
		s = b.String()
	}
	return tools.Result{Text: s}, nil
}
