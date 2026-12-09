package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	if np.Label == "" {
		np.Label = h.mountLabel(user, np.Path) // pages about people start as ask (DESIGN §41.4)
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

// --- record embeds (DESIGN §29, §38.2): "N" is one record, "type:NAME[@FROM..TO][?query]"
// the latest of a type, or with a query a live table (kb.ParseRecordRef)

// kbRecordRows caps a type embed without a query; a query table shows up to
// kbRecordQueryRows unless it sets its own limit.
const (
	kbRecordRows      = 50
	kbRecordQueryRows = 200
)

// RecordTable is a record embed resolved to compact rows.
type RecordTable struct {
	Ref     string     `json:"ref"`
	Type    string     `json:"type,omitempty"`
	Title   string     `json:"title,omitempty"`
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
	More    bool       `json:"more,omitempty"`
	Error   string     `json:"error,omitempty"`
	// A query table also names its columns' keys, each row's record id, the number
	// of matching records and the project it was resolved for.
	Keys    []string `json:"keys,omitempty"`
	IDs     []int64  `json:"ids,omitempty"`
	Total   int      `json:"total,omitempty"`
	Project string   `json:"project,omitempty"`
	Query   bool     `json:"query,omitempty"`
	// With view=map, the rows that have coordinates as pins (the rows stay the table).
	View   string        `json:"view,omitempty"`
	Points []RecordPoint `json:"points,omitempty"`
}

// RecordPoint places Rows[Row] at lat/lon; Lat2/Lon2 is a trip's end, drawn as a line.
type RecordPoint struct {
	Row  int      `json:"row"`
	ID   int64    `json:"id"`
	Lat  float64  `json:"lat"`
	Lon  float64  `json:"lon"`
	Lat2 *float64 `json:"lat2,omitempty"`
	Lon2 *float64 `json:"lon2,omitempty"`
}

// recordPoint reads a position by key convention (there is no geo field kind): lat/lon,
// else start_lat/start_lon with end_lat/end_lon as the line's end; false without a pair.
func recordPoint(data map[string]json.RawMessage) (p RecordPoint, ok bool) {
	pair := func(a, b string) (float64, float64, bool) {
		var lat, lon float64
		if json.Unmarshal(data[a], &lat) != nil || json.Unmarshal(data[b], &lon) != nil {
			return 0, 0, false
		}
		return lat, lon, lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180
	}
	if lat, lon, ok := pair("lat", "lon"); ok {
		return RecordPoint{Lat: lat, Lon: lon}, true
	}
	lat, lon, ok := pair("start_lat", "start_lon")
	if !ok {
		return p, false
	}
	p = RecordPoint{Lat: lat, Lon: lon}
	if lat2, lon2, ok := pair("end_lat", "end_lon"); ok {
		p.Lat2, p.Lon2 = &lat2, &lon2
	}
	return p, true
}

// recordRefType is the record type an embed shows, "" when unknown.
func (h *Hub) recordRefType(user, ref string) string {
	rr, err := kb.ParseRecordRef(ref)
	if err != nil {
		return ""
	}
	if rr.ID == 0 {
		return rr.Type
	}
	if h.records != nil {
		if r, err := h.records.Get(user, rr.ID); err == nil {
			return r.Type
		}
	}
	return ""
}

func (h *Hub) kbRecordExists(user, ref string) bool {
	if h.records == nil {
		return false
	}
	rr, err := kb.ParseRecordRef(ref)
	if err != nil {
		return false
	}
	if rr.ID != 0 {
		r, err := h.records.Get(user, rr.ID)
		return err == nil && r.DeletedAt == 0
	}
	_, err = h.records.Type(user, rr.Type)
	return err == nil
}

// kbRecordTable resolves one embed of page pageID for user (the person: no access filter).
func (h *Hub) kbRecordTable(user, pageID, ref string) RecordTable {
	out := RecordTable{Ref: ref, Columns: []string{}, Rows: [][]string{}}
	if h.records == nil {
		out.Error = "records are disabled on this hub"
		return out
	}
	rr, err := kb.ParseRecordRef(ref)
	if err != nil {
		out.Error = "no record " + ref
		return out
	}
	if rr.Query {
		return h.kbRecordQuery(user, pageID, ref, rr)
	}
	var recs []*records.Record
	if rr.ID != 0 {
		r, err := h.records.Get(user, rr.ID)
		if err != nil || r.DeletedAt != 0 {
			out.Error = "no record " + ref
			return out
		}
		recs = []*records.Record{r}
	} else {
		rs, more, err := h.records.Find(user, records.Query{Types: []string{rr.Type}, From: rr.From, To: rr.To, Limit: kbRecordRows})
		if err != nil {
			out.Error = err.Error()
			return out
		}
		recs, out.More = rs, more
	}
	if len(recs) == 0 {
		out.Type = rr.Type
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

// kbRecordQuery resolves a query table: the type's records of the project (the page's
// own for a project-scoped type unless the query names one), filtered, sorted and capped.
func (h *Hub) kbRecordQuery(user, pageID, ref string, rr kb.RecordRef) RecordTable {
	out := RecordTable{Ref: ref, Type: rr.Type, Columns: []string{}, Rows: [][]string{}, Keys: []string{}, IDs: []int64{}, Query: true}
	t, err := h.records.Type(user, rr.Type)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.Title = t.Title
	switch {
	case rr.Project == "*":
	case rr.Project != "":
		out.Project = rr.Project
	case t.ProjectScoped && pageID != "":
		out.Project = h.pageProject(context.Background(), user, pageID)
	}
	recs, _, err := h.records.Find(user, records.Query{Types: []string{rr.Type}, From: rr.From, To: rr.To, Project: out.Project, Limit: 5000})
	if err != nil {
		out.Error = err.Error()
		return out
	}
	cols := rr.Cols
	if len(cols) == 0 {
		cols = t.Views.Columns
	}
	fields := map[string]records.Field{}
	for _, f := range t.Fields {
		fields[f.Key] = f
	}
	for _, c := range cols {
		if _, ok := fields[c]; !ok && c != "date" {
			out.Error = "no field " + c + " in " + t.Name
			return out
		}
	}
	for _, f := range rr.Filters {
		if _, ok := fields[f.Key]; !ok {
			out.Error = "no field " + f.Key + " in " + t.Name
			return out
		}
	}
	if rr.View == "map" {
		num := func(k string) bool { return fields[k].Type == "number" }
		if !(num("lat") && num("lon") || num("start_lat") && num("start_lon")) {
			out.Error = "no number fields lat,lon or start_lat,start_lon in " + t.Name + " for view=map"
			return out
		}
		out.View, out.Points = "map", []RecordPoint{}
	}
	type row struct {
		r    *records.Record
		data map[string]json.RawMessage
	}
	var rows []row
	for _, r := range recs {
		var data map[string]json.RawMessage
		_ = json.Unmarshal(r.Data, &data)
		if recordFiltersMatch(rr.Filters, data) {
			rows = append(rows, row{r, data})
		}
	}
	if rr.Sort != "" && rr.Sort != "date" {
		if _, ok := fields[rr.Sort]; !ok {
			out.Error = "no field " + rr.Sort + " in " + t.Name
			return out
		}
	}
	if rr.Sort != "" {
		slices.SortStableFunc(rows, func(a, b row) int {
			var c int
			if rr.Sort == "date" {
				c = cmp.Compare(a.r.TS, b.r.TS)
			} else {
				c = compareCells(a.data[rr.Sort], b.data[rr.Sort])
			}
			if rr.Desc {
				c = -c
			}
			return c
		})
	}
	limit := rr.Limit
	if limit == 0 {
		limit = kbRecordQueryRows
	}
	out.Total = len(rows)
	if len(rows) > limit {
		rows, out.More = rows[:limit], true
	}
	for _, c := range cols {
		out.Keys = append(out.Keys, c)
		if c == "date" {
			out.Columns = append(out.Columns, "date")
		} else {
			out.Columns = append(out.Columns, fields[c].Label)
		}
	}
	for _, x := range rows {
		cells := make([]string, 0, len(cols))
		for _, c := range cols {
			if c == "date" {
				cells = append(cells, x.r.Date)
			} else {
				cells = append(cells, tableCell(x.data[c]))
			}
		}
		if out.View == "map" {
			if p, ok := recordPoint(x.data); ok {
				p.Row, p.ID = len(out.Rows), x.r.ID
				out.Points = append(out.Points, p)
			}
		}
		out.Rows = append(out.Rows, cells)
		out.IDs = append(out.IDs, x.r.ID)
	}
	return out
}

// recordFiltersMatch: every filter holds; a list matches when any element does.
func recordFiltersMatch(fs []kb.RecordFilter, data map[string]json.RawMessage) bool {
	for _, f := range fs {
		var vals []string
		var list []json.RawMessage
		if json.Unmarshal(data[f.Key], &list) == nil && list != nil {
			for _, e := range list {
				vals = append(vals, filterText(e))
			}
		} else {
			vals = []string{filterText(data[f.Key])}
		}
		hit := false
		for _, v := range vals {
			if slices.Contains(f.Values, v) {
				hit = true
			}
		}
		if hit == f.Not {
			return false
		}
	}
	return true
}

func filterText(v json.RawMessage) string {
	if len(v) == 0 || string(v) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	return string(v)
}

// compareCells orders numbers numerically and anything else as text; absent last.
func compareCells(a, b json.RawMessage) int {
	ea, eb := len(a) == 0 || string(a) == "null", len(b) == 0 || string(b) == "null"
	switch {
	case ea && eb:
		return 0
	case ea:
		return 1
	case eb:
		return -1
	}
	var fa, fb float64
	if json.Unmarshal(a, &fa) == nil && json.Unmarshal(b, &fb) == nil {
		return cmp.Compare(fa, fb)
	}
	return strings.Compare(tableCell(a), tableCell(b))
}

// tableCell is recordCell with lists of scalars joined and booleans as yes or no.
func tableCell(v json.RawMessage) string {
	var list []any
	if json.Unmarshal(v, &list) == nil && list != nil {
		parts := make([]string, 0, len(list))
		for _, e := range list {
			switch x := e.(type) {
			case string:
				parts = append(parts, x)
			case float64, bool:
				parts = append(parts, fmt.Sprint(x))
			default:
				return recordCell(v)
			}
		}
		return strings.Join(parts, ", ")
	}
	switch string(v) {
	case "true":
		return "yes"
	case "false":
		return "no"
	}
	return recordCell(v)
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
	rows := t.Rows
	if t.Query && len(rows) > kbReaderTableRows {
		rows = rows[:kbReaderTableRows]
	}
	for _, r := range rows {
		cells(r)
	}
	switch {
	case t.Query && len(rows) < t.Total:
		b.WriteString(fmt.Sprintf("（%d 件中 %d 件。続きは record_query type=%s", t.Total, len(rows), t.Type))
		if t.Project != "" {
			b.WriteString(" project=" + t.Project)
		}
		b.WriteString("）\n")
	case t.Query:
		b.WriteString(fmt.Sprintf("（%d 件）\n", t.Total))
	case t.More:
		b.WriteString(fmt.Sprintf("（最新の %d 件）\n", len(t.Rows)))
	}
	return b.String()
}

// kbReaderTableRows caps a query table in the reader view; the rest is counted.
const kbReaderTableRows = 30

// kbPersonReader is the reader view options for the person (every record visible).
func (h *Hub) kbPersonReader(user, pageID string) kb.ReaderOptions {
	return kb.ReaderOptions{Record: func(_ context.Context, ref string) (string, error) {
		t := h.kbRecordTable(user, pageID, ref)
		if t.Error != "" {
			return "", errors.New(t.Error)
		}
		return t.markdown(), nil
	}, Pages: h.kbPersonPages(user, pageID)}
}
