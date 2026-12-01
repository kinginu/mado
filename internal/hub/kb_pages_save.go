package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/records"
)

// The pages save pipeline in the hub (DESIGN §33.3): target resolution for the
// checker, the save functions with an explicit author (the person through the
// browser, a model through the tools), session registration and record embeds.

// kbKnown resolves the targets named in htmls for the checker.
func (h *Hub) kbKnown(ctx context.Context, user, pageID string, htmls ...string) (context.Context, error) {
	t := kb.CollectTargets(htmls...)
	k, err := h.kb.store.ResolveKnown(ctx, user, pageID, t)
	if err != nil {
		return nil, err
	}
	k.Records = map[string]bool{}
	for _, ref := range t.Records {
		k.Records[ref] = h.kbRecordExists(user, ref)
	}
	if f := knownFilterFrom(ctx); f != nil {
		if err := f(ctx, k); err != nil {
			return nil, err
		}
	}
	return kb.WithKnown(ctx, k), nil
}

func saveOptions(a kb.Author) kb.SaveOptions {
	return kb.SaveOptions{MarkRead: a.Kind == kb.ActorPerson}
}

// kbCreatePage creates a page; without HTML it is the type's skeleton with the title
// (the last path segment when empty) and item.
func (h *Hub) kbCreatePage(ctx context.Context, user string, np kb.NewPage, item string, a kb.Author) (*kb.SaveResult, error) {
	if strings.TrimSpace(np.HTML) == "" {
		t, ok := kb.LookupPageType(np.Type)
		if !ok {
			return nil, kb.Error(fmt.Sprintf("page type %q: expected one of %s", np.Type, strings.Join(kbTypeNames(), ", ")))
		}
		title := np.Title
		if title == "" {
			title = np.Path[strings.LastIndex(np.Path, "/")+1:]
		}
		np.HTML = t.SkeletonHTML(title, item)
	}
	ctx, err := h.kbKnown(ctx, user, "", np.HTML)
	if err != nil {
		return nil, err
	}
	h.kbRegisterSession(ctx, user, a)
	return h.kb.store.CreatePageWith(ctx, user, np, a, saveOptions(a))
}

func kbTypeNames() []string {
	var out []string
	for _, t := range kb.PageTypes() {
		out = append(out, t.Name)
	}
	return out
}

// kbPatchPage applies section patches as author a.
func (h *Hub) kbPatchPage(ctx context.Context, user, pageID string, patches []kb.SectionPatch, a kb.Author) (*kb.SaveResult, error) {
	p, err := h.kb.store.Page(ctx, user, pageID)
	if err != nil {
		return nil, err
	}
	htmls := []string{p.HTML}
	for _, pt := range patches {
		htmls = append(htmls, pt.HTML)
	}
	if ctx, err = h.kbKnown(ctx, user, pageID, htmls...); err != nil {
		return nil, err
	}
	h.kbRegisterSession(ctx, user, a)
	return h.kb.store.PatchPage(ctx, user, pageID, patches, a, saveOptions(a))
}

// kbReplacePage replaces the whole page as author a, guarded by the page version.
func (h *Hub) kbReplacePage(ctx context.Context, user, pageID string, version int64, src string, a kb.Author) (*kb.SaveResult, error) {
	ctx, err := h.kbKnown(ctx, user, pageID, src)
	if err != nil {
		return nil, err
	}
	h.kbRegisterSession(ctx, user, a)
	return h.kb.store.ReplacePageWith(ctx, user, pageID, version, src, a, saveOptions(a))
}

// kbCorrectText fixes one passage of text in a section as author a.
func (h *Hub) kbCorrectText(ctx context.Context, user, pageID, sectionID string, version int64, old, neu string, a kb.Author) (*kb.SaveResult, error) {
	p, err := h.kb.store.Page(ctx, user, pageID)
	if err != nil {
		return nil, err
	}
	if ctx, err = h.kbKnown(ctx, user, pageID, p.HTML); err != nil {
		return nil, err
	}
	return h.kb.store.CorrectText(ctx, user, pageID, sectionID, version, old, neu, a, saveOptions(a))
}

// kbRegisterSession puts a mado chat session that writes a page into kb_sessions, so
// provenance views can name it. Other sessions are registered by their own tracks.
func (h *Hub) kbRegisterSession(ctx context.Context, user string, a kb.Author) {
	if a.SessionID == "" {
		return
	}
	if _, err := h.kb.store.Session(ctx, user, a.SessionID); err == nil {
		return
	}
	s, err := h.store.Session(a.SessionID)
	if err != nil || s.OwnerSub != user {
		return
	}
	started := int64(0)
	if t, err := time.Parse(time.RFC3339Nano, s.CreatedAt); err == nil {
		started = t.UnixMilli()
	}
	model := a.Model
	if model == "" {
		model = s.Model
	}
	_ = h.kb.store.PutSession(ctx, user, kb.SessionInfo{SessionID: s.ID, Source: kb.SourceMado, Title: s.Title,
		ActorKind: a.Kind, Model: model, StartedAt: started})
}

// --- record embeds (DESIGN §29): "N" is one record, "type:NAME[@FROM..TO]" the latest of a type

var recordTypeRefRe = regexp.MustCompile(`^type:([a-z][a-z0-9_]{1,39})(@(\d{4}-\d{2}-\d{2})\.\.(\d{4}-\d{2}-\d{2}))?$`)

// kbRecordRows caps a type embed.
const kbRecordRows = 50

// RecordTable is a record embed resolved to compact rows.
type RecordTable struct {
	Ref     string     `json:"ref"`
	Type    string     `json:"type,omitempty"`
	Title   string     `json:"title,omitempty"`
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
	More    bool       `json:"more,omitempty"`
	Error   string     `json:"error,omitempty"`
}

func (h *Hub) kbRecordExists(user, ref string) bool {
	if h.records == nil {
		return false
	}
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		r, err := h.records.Get(user, id)
		return err == nil && r.DeletedAt == 0
	}
	if m := recordTypeRefRe.FindStringSubmatch(ref); m != nil {
		_, err := h.records.Type(user, m[1])
		return err == nil
	}
	return false
}

// kbRecordTable resolves one embed for user (the person: no access filter).
func (h *Hub) kbRecordTable(user, ref string) RecordTable {
	out := RecordTable{Ref: ref, Columns: []string{}, Rows: [][]string{}}
	if h.records == nil {
		out.Error = "records are disabled on this hub"
		return out
	}
	var recs []*records.Record
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		r, err := h.records.Get(user, id)
		if err != nil || r.DeletedAt != 0 {
			out.Error = "no record " + ref
			return out
		}
		recs = []*records.Record{r}
	} else if m := recordTypeRefRe.FindStringSubmatch(ref); m != nil {
		q := records.Query{Types: []string{m[1]}, Limit: kbRecordRows}
		if m[2] != "" {
			q.From, q.To = m[3], m[4]
		}
		rs, more, err := h.records.Find(user, q)
		if err != nil {
			out.Error = err.Error()
			return out
		}
		recs, out.More = rs, more
	} else {
		out.Error = "no record " + ref
		return out
	}
	if len(recs) == 0 {
		if m := recordTypeRefRe.FindStringSubmatch(ref); m != nil {
			out.Type = m[1]
		}
		return out
	}
	t, err := h.records.Type(user, recs[0].Type)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.Type, out.Title = t.Name, t.Title
	out.Columns = append([]string{"日付"}, t.Views.Columns...)
	for _, r := range recs {
		var data map[string]json.RawMessage
		_ = json.Unmarshal(r.Data, &data)
		row := []string{r.Date}
		for _, c := range t.Views.Columns {
			row = append(row, recordCell(data[c]))
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}

// recordCell renders one value compactly: strings as they are, numbers and booleans as
// JSON, lists and objects as JSON cut at 60 characters.
func recordCell(v json.RawMessage) string {
	if len(v) == 0 || string(v) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return strings.ReplaceAll(s, "\n", " ")
	}
	t := string(v)
	if r := []rune(t); len(r) > 60 {
		t = string(r[:60]) + "…"
	}
	return t
}

// markdown renders a resolved embed for the reader view.
func (t RecordTable) markdown() string {
	if t.Error != "" {
		return "（" + t.Error + "）"
	}
	if len(t.Rows) == 0 {
		return "（記録なし）"
	}
	esc := func(s string) string { return strings.ReplaceAll(s, "|", `\|`) }
	var b strings.Builder
	cells := func(row []string) {
		b.WriteString("|")
		for _, c := range row {
			b.WriteString(" " + esc(c) + " |")
		}
		b.WriteString("\n")
	}
	cells(t.Columns)
	b.WriteString("|" + strings.Repeat("---|", len(t.Columns)) + "\n")
	for _, r := range t.Rows {
		cells(r)
	}
	if t.More {
		b.WriteString(fmt.Sprintf("（最新の %d 件）\n", len(t.Rows)))
	}
	return b.String()
}

// kbPersonReader is the reader view options for the person (every record visible).
func (h *Hub) kbPersonReader(user string) kb.ReaderOptions {
	return kb.ReaderOptions{Record: func(_ context.Context, ref string) (string, error) {
		t := h.kbRecordTable(user, ref)
		if t.Error != "" {
			return "", errors.New(t.Error)
		}
		return t.markdown(), nil
	}}
}
