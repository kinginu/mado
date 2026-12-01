package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/tools"
)

// The records tools under the knowledge access rules (DESIGN §29.4, §33.19): one set of
// record_* tools, not a second kb_records. A type labelled never (or denied for the
// session's provider, or outside a restricted scope) is neither listed, read nor
// written; an ask type is listed and its reads become approval requests; record_query
// answers in compact rows.

// kbRecordSet wraps the records tools of a session.
type kbRecordSet struct {
	h        *Hub
	c        toolCtx
	full     records.ChatTools // propose_record_type and the scope's own restriction
	view     records.ChatTools // limited to the visible types
	verdicts map[string]kb.Decision
	approved string
}

// kbRecordTools are the session's records tools with access applied; nil when records
// are off.
func (h *Hub) kbRecordTools(c toolCtx) *kbRecordSet {
	ts := h.recordTools(c.S)
	rt, ok := ts.(records.ChatTools)
	if !ok {
		return nil
	}
	if c.Scope.Mode == ScopeRestricted {
		rt.Restricted, rt.Allowed = true, c.Scope.RecordTypes
	}
	return &kbRecordSet{h: h, c: c, full: rt}
}

// recordToolSet is the registry's offer: nil stays nil.
func (h *Hub) recordToolSet(c toolCtx) chat.ToolSet {
	if rs := h.kbRecordTools(c); rs != nil {
		return rs
	}
	return nil
}

// decide computes every type's verdict once per call.
func (k *kbRecordSet) decide(ctx context.Context) error {
	if k.verdicts != nil {
		return nil
	}
	ts, err := k.full.Store.Types(k.full.Owner)
	if err != nil {
		return err
	}
	v, err := kb.NewAccessView(ctx, k.h.kb.store, k.h.kb.access, k.h.kbReader(k.c))
	if err != nil {
		return err
	}
	k.verdicts = map[string]kb.Decision{}
	var visible []string
	for _, t := range ts {
		d, err := v.RecordType(ctx, t.Name)
		if err != nil {
			return err
		}
		k.verdicts[t.Name] = d
		if d.Verdict != kb.Deny {
			visible = append(visible, t.Name)
		}
	}
	k.view = k.full
	k.view.Restricted, k.view.Allowed, k.view.Propose = true, visible, nil
	return nil
}

// Defs do not depend on labels: hidden types are left out of results only.
func (k *kbRecordSet) Defs() []messages.Tool { return k.full.Defs() }

func (k *kbRecordSet) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	if err := k.decide(ctx); err != nil {
		return tools.Result{}, tools.Error("the records store failed")
	}
	switch name {
	case records.ToolPropose:
		return k.full.Run(ctx, name, input)
	case records.ToolQuery:
		return k.query(ctx, input)
	case records.ToolUpdate:
		return k.update(ctx, input)
	}
	return k.view.Run(ctx, name, input)
}

// update corrects a record. For an ask type the result is an acknowledgement only: the
// stored record holds fields the model did not supply, and echoing them would be a read.
func (k *kbRecordSet) update(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(input, &in)
	r, err := k.full.Store.Get(k.full.Owner, in.ID)
	if err != nil || k.verdicts[r.Type].Verdict != kb.Ask {
		return k.view.Run(ctx, records.ToolUpdate, input)
	}
	if _, err := k.view.Run(ctx, records.ToolUpdate, input); err != nil {
		return tools.Result{}, err
	}
	b, _ := json.Marshal(map[string]any{"updated": r.ID, "type": r.Type})
	return tools.Result{Text: string(b)}, nil
}

// queryIn is record_query's input (DESIGN §29.4).
type queryIn struct {
	Type      string            `json:"type"`
	Types     []string          `json:"types"`
	From      string            `json:"from"`
	To        string            `json:"to"`
	Q         string            `json:"q"`
	Limit     int               `json:"limit"`
	Aggregate *records.AggQuery `json:"aggregate"`
}

func (k *kbRecordSet) query(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in queryIn
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	types := in.Types
	if in.Type != "" {
		types = append(types, in.Type)
	}
	var skipped []string
	if len(types) == 0 {
		for _, t := range k.view.Allowed {
			if k.verdicts[t].Verdict == kb.Allow || k.approved == kbTypeGrant(t) {
				types = append(types, t)
			} else {
				skipped = append(skipped, t)
			}
		}
		if len(types) == 0 {
			return tools.Result{Text: "records 0\n" + skippedNote(skipped)}, nil
		}
	}
	for _, t := range types {
		d, ok := k.verdicts[t]
		if !ok || d.Verdict == kb.Deny {
			return tools.Result{}, tools.Error(fmt.Sprintf("no record type %q", t))
		}
		if d.Verdict == kb.Ask && k.approved != kbTypeGrant(t) {
			if len(types) > 1 {
				return tools.Result{}, tools.Error("type " + t + " needs the owner's approval: query it on its own")
			}
			title := t
			if rt, err := k.full.Store.Type(k.full.Owner, t); err == nil && rt.Title != "" {
				title = rt.Title + " (" + t + ")"
			}
			r := k.h.kbReader(k.c)
			span := "全期間"
			if in.From != "" || in.To != "" {
				span = in.From + " 〜 " + in.To
			}
			fields := []approval.Field{{Key: "記録の種類", Value: title}, {Key: "期間", Value: span}}
			if in.Q != "" {
				fields = append(fields, approval.Field{Key: "語", Value: in.Q})
			}
			fields = append(fields, askFields(r)...)
			if why := k.h.kbWhyAskedJa(ctx, k.full.Owner, d); why != "" {
				fields = append(fields, approval.Field{Key: "確認する理由", Value: why})
			}
			return kbAskRequest(k.c.S, records.ToolQuery, input, kbTypeGrant(t), "AI に記録「"+title+"」を読ませる", fields)
		}
	}
	st := k.full.Store
	owner := k.full.Owner
	if in.Aggregate != nil {
		if len(types) != 1 {
			return tools.Result{}, tools.Error("aggregate: give exactly one type")
		}
		a := *in.Aggregate
		a.Type, a.From, a.To = types[0], in.From, in.To
		res, err := st.Aggregate(owner, a)
		if err != nil {
			return tools.Result{}, recordsErr(err)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "aggregate %s %s %s by %s", res.Type, res.Fn, res.Field, res.Group)
		if res.From != "" || res.To != "" {
			fmt.Fprintf(&b, " %s..%s", res.From, res.To)
		}
		b.WriteString("\nperiod|from|to|n|value\n")
		for _, g := range res.Groups {
			fmt.Fprintf(&b, "%s|%s|%s|%d|%s\n", g.Period, g.From, g.To, g.N, trimFloat(g.Value))
		}
		return tools.Result{Text: b.String()}, nil
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	recs, more, err := st.Find(owner, records.Query{Types: types, From: in.From, To: in.To, Q: in.Q, Limit: min(limit, 200)})
	if err != nil {
		return tools.Result{}, recordsErr(err)
	}
	text := compactRecords(st, owner, k.full.TZ, recs, more) + skippedNote(skipped)
	if len(text) > kbResultCap-kbMarkerRoom {
		ts := &kbToolSet{h: k.h, c: k.c}
		part, _, err := ts.capText(ctx, text, 0, "")
		if err != nil {
			return tools.Result{}, err
		}
		text = part
	}
	return tools.Result{Text: text}, nil
}

func skippedNote(skipped []string) string {
	if len(skipped) == 0 {
		return ""
	}
	return "not included (need the owner's approval; query each type on its own): " + strings.Join(skipped, ", ") + "\n"
}

func recordsErr(err error) error {
	var e records.Error
	switch {
	case errors.As(err, &e), errors.Is(err, records.ErrNotFound):
		return tools.Error(err.Error())
	}
	return tools.Error("the records store failed")
}

// compactRecords renders records as one header line per type and one row per record:
// id|date|time|<the type's fields>|summary. Cells are cut at 60 characters.
func compactRecords(st *records.Store, owner, tz string, recs []*records.Record, more bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "records %d", len(recs))
	if more {
		b.WriteString(" (more: narrow the dates or raise limit)")
	}
	b.WriteString("\n")
	loc, _ := records.LoadZone(tz)
	byType := map[string][]*records.Record{}
	var order []string
	for _, r := range recs {
		if _, ok := byType[r.Type]; !ok {
			order = append(order, r.Type)
		}
		byType[r.Type] = append(byType[r.Type], r)
	}
	esc := strings.NewReplacer("|", `\|`, "\n", " ")
	for _, tn := range order {
		t, err := st.Type(owner, tn)
		if err != nil {
			continue
		}
		var keys []string
		for _, f := range t.Fields {
			keys = append(keys, f.Key)
		}
		fmt.Fprintf(&b, "type %s %s: id|date|time|%s|summary\n", t.Name, t.Title, strings.Join(keys, "|"))
		for _, r := range byType[tn] {
			var data map[string]json.RawMessage
			_ = json.Unmarshal(r.Data, &data)
			tm := r.Time()
			if loc != nil {
				tm = tm.In(loc)
			}
			row := []string{fmt.Sprint(r.ID), r.Date, tm.Format("15:04")}
			for _, k := range keys {
				row = append(row, esc.Replace(recordCell(data[k])))
			}
			row = append(row, esc.Replace(t.RenderSummary(r.Data)))
			b.WriteString(strings.Join(row, "|") + "\n")
		}
	}
	return b.String()
}

func trimFloat(f float64) string {
	s := fmt.Sprintf("%.4f", f)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "-0" {
		s = "0"
	}
	return s
}
