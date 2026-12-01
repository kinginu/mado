package records

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/tools"
)

// Tool names (DESIGN §29.4).
const (
	ToolTypes   = "record_types"
	ToolAdd     = "record_add"
	ToolQuery   = "record_query"
	ToolUpdate  = "record_update"
	ToolDelete  = "record_delete"
	ToolPropose = "propose_record_type"
)

// ChatToolNames are the records tools of chat and concierge sessions.
var ChatToolNames = []string{ToolTypes, ToolAdd, ToolQuery, ToolUpdate, ToolDelete, ToolPropose}

// ChatTools are the records tools of one chat turn, scoped to the session's owner.
type ChatTools struct {
	Store     *Store
	Owner     string
	SessionID string
	TZ        string // the owner's zone
	// Propose stores a type proposal and returns the card (the hub's part, §29.5);
	// nil leaves propose_record_type out.
	Propose func(ctx context.Context, def json.RawMessage) (tools.Result, error)
	// Restricted limits the tools to the types in Allowed (a session's restricted
	// scope, DESIGN §35): other types are neither listed, read nor written.
	Restricted bool
	Allowed    []string
}

// allows reports whether the session may see records of a type.
func (c ChatTools) allows(t string) bool { return !c.Restricted || slices.Contains(c.Allowed, t) }

func (c ChatTools) checkType(t string) error {
	if !c.allows(t) {
		return notFoundf("no record type %q", t)
	}
	return nil
}

// types are the owner's types the session may see.
func (c ChatTools) types() ([]*Type, error) {
	ts, err := c.Store.Types(c.Owner)
	if err != nil {
		return nil, err
	}
	out := ts[:0:0]
	for _, t := range ts {
		if c.allows(t.Name) {
			out = append(out, t)
		}
	}
	return out, nil
}

// checkRecord refuses a record of a type outside the scope as if it did not exist.
func (c ChatTools) checkRecord(id int64) error {
	if !c.Restricted {
		return nil
	}
	r, err := c.Store.Get(c.Owner, id)
	if err != nil {
		return err
	}
	if !c.allows(r.Type) {
		return notFoundf("no record %d", id) // the same words as an absent id
	}
	return nil
}

func schema(props map[string]any, required ...string) json.RawMessage {
	if required == nil {
		required = []string{}
	}
	b, _ := json.Marshal(map[string]any{"type": "object", "properties": props, "required": required})
	return b
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func jsonResult(v any) tools.Result {
	b, _ := marshal(v)
	return tools.Result{Text: string(b)}
}

func decodeInput(input json.RawMessage, v any) error {
	if len(bytes.TrimSpace(input)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return tools.Error("the tool input does not match the schema: " + strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

// toolErr turns a records error into text for the model; anything else is generic.
func toolErr(err error) error {
	var e Error
	var te tools.Error
	switch {
	case errors.As(err, &e), errors.Is(err, ErrNotFound):
		return tools.Error(err.Error())
	case errors.As(err, &te):
		return te
	}
	return tools.Error("the records store failed")
}

// Defs are constant for a session: the type list is in record_types' result, not here,
// so a label or type change mid-session keeps the definitions' bytes.
func (c ChatTools) Defs() []messages.Tool {
	when := map[string]any{
		"ts":   str("Event time: RFC 3339, or local time \"YYYY-MM-DD HH:MM\" in the user's zone. Omit for now."),
		"date": str("Local date YYYY-MM-DD when only the day is known (optional)."),
		"tz":   str("IANA zone the event happened in, when not the user's usual one (optional)."),
	}
	add := map[string]any{
		"type":       str("The record type name."),
		"data":       map[string]any{"type": "object", "description": "The fields of the type (see record_types); unknown keys are refused."},
		"source_ref": str("Optional reference, e.g. a URL or a message id."),
	}
	for k, v := range when {
		add[k] = v
	}
	upd := map[string]any{
		"id":   map[string]any{"type": "integer"},
		"data": map[string]any{"type": "object", "description": "Only the fields to change; null removes a field."},
	}
	for k, v := range when {
		upd[k] = v
	}
	agg := map[string]any{"type": "object", "description": "Aggregate instead of listing records. A sum of a stay's or trip's duration counts the time on each day it overlaps.",
		"properties": map[string]any{
			"fn":    map[string]any{"type": "string", "enum": aggFns},
			"field": str("Numeric field, or list.field inside a list of objects (e.g. items.kcal); not needed for count."),
			"group": map[string]any{"type": "string", "enum": aggGroups},
		}, "required": []string{"fn"}}
	zone := " Times are in the user's zone " + c.TZ + "."
	defs := []messages.Tool{
		{Name: ToolTypes, Description: "List the record types of the user's life log with their fields, and the current local time. " +
			"Call it to learn which types exist before the first record_add of a type.",
			InputSchema: schema(map[string]any{"type": str("One type name (optional; default all).")})},
		{Name: ToolAdd, Description: "Record a fact in the user's life log when the user reports it (a weight, a meal, a workout, …). " +
			"Record each fact once, right when the user tells it; check the fields with record_types first if unsure. " +
			"Errors name the field to fix." + zone,
			InputSchema: schema(add, "type", "data")},
		{Name: ToolQuery, Description: "Read the user's life log: list records or aggregate a field per day, week or month. " +
			"Query instead of guessing or relying on the conversation when the user asks about past records. " +
			"Past conversations are chat_digest records (summary, decisions, facts, tasks), one per session and day: " +
			"for \"what did we decide about X\" query type chat_digest with q and a date range." + zone,
			InputSchema: schema(map[string]any{
				"type":      str("One type name (optional)."),
				"types":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Several type names (optional)."},
				"from":      str("First local date YYYY-MM-DD, inclusive (optional)."),
				"to":        str("Last local date YYYY-MM-DD, inclusive (optional)."),
				"q":         str("Words to find in the text fields (optional)."),
				"limit":     map[string]any{"type": "integer", "description": "At most 200; default 50."},
				"aggregate": agg,
			})},
		{Name: ToolUpdate, Description: "Correct a record (from record_add or record_query) when the user corrects a value or its time.",
			InputSchema: schema(upd, "id")},
		{Name: ToolDelete, Description: "Delete a record the user wants removed (it can be restored in mado).",
			InputSchema: schema(map[string]any{"id": map[string]any{"type": "integer"}}, "id")},
	}
	if c.Propose != nil && !c.Restricted {
		defs = append(defs, messages.Tool{Name: ToolPropose,
			Description: "Propose a new record type when the user wants to track something no type covers (or a change of one of the user's own types). " +
				"The user approves or rejects it on a card; it is not usable before mado tells you it was approved. " +
				"definition: {name (a-z0-9_), title, icon?, description?, fields: [{key, label?, type: number|integer|text|bool|enum|date|time|duration|list|object, " +
				"unit?, required?, values? (enum), min?, max?, of? (list of scalars), fields? (list of objects, object), description?}], " +
				"views?: {columns?, chart?: {fields, agg}}, summary? (template like \"{systolic}/{diastolic} mmHg[ · {note}]\")}.",
			InputSchema: schema(map[string]any{"definition": map[string]any{"type": "object", "description": "The type definition."}}, "definition")})
	}
	return defs
}

// recordView is the compact form of a record for the model.
type recordView struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
	Time    string          `json:"time"`
	Date    string          `json:"date"`
	Summary string          `json:"summary,omitempty"`
	Data    json.RawMessage `json:"data"`
}

func (c ChatTools) view(r *Record) recordView {
	v := recordView{ID: r.ID, Type: r.Type, Time: r.Time().Format(time.RFC3339), Date: r.Date, Data: r.Data}
	if t, err := c.Store.Type(c.Owner, r.Type); err == nil {
		v.Summary = t.RenderSummary(r.Data)
	}
	return v
}

func (c ChatTools) editor() Editor { return Editor{Kind: EditorAssistant, SessionID: c.SessionID} }

func (c ChatTools) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	res, err := c.run(ctx, name, input)
	if err != nil {
		return tools.Result{}, toolErr(err)
	}
	return res, nil
}

func (c ChatTools) run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	switch name {
	case ToolTypes:
		var in struct {
			Type string `json:"type"`
		}
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		ts, err := c.types()
		if err != nil {
			return tools.Result{}, err
		}
		out := []map[string]any{}
		for _, t := range ts {
			if in.Type != "" && t.Name != in.Type {
				continue
			}
			out = append(out, map[string]any{"name": t.Name, "title": t.Title, "description": t.Description,
				"builtin": t.Builtin, "summary": t.Summary, "fields": compactFields(t.Fields)})
		}
		if in.Type != "" && len(out) == 0 {
			return tools.Result{}, notFoundf("no record type %q", in.Type)
		}
		now := time.Now()
		if c.Store.Now != nil {
			now = c.Store.Now()
		}
		if loc, err := LoadZone(c.TZ); err == nil {
			now = now.In(loc)
		}
		return jsonResult(map[string]any{"now": now.Format("2006-01-02 15:04 (Mon) MST"), "today": now.Format("2006-01-02"),
			"timezone": c.TZ, "types": out}), nil
	case ToolAdd:
		var in struct {
			Type      string          `json:"type"`
			Data      json.RawMessage `json:"data"`
			SourceRef string          `json:"source_ref"`
			When
		}
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		if err := c.checkType(in.Type); err != nil {
			return tools.Result{}, err
		}
		r, err := c.Store.Add(c.Owner, c.TZ, NewRecord{Type: in.Type, Data: in.Data, When: in.When, SourceKind: SourceChat,
			SourceSessionID: c.SessionID, SourceRef: in.SourceRef}, c.editor())
		if err != nil {
			return tools.Result{}, err
		}
		return jsonResult(map[string]any{"record": c.view(r)}), nil
	case ToolQuery:
		var in struct {
			Type      string    `json:"type"`
			Types     []string  `json:"types"`
			From      string    `json:"from"`
			To        string    `json:"to"`
			Q         string    `json:"q"`
			Limit     int       `json:"limit"`
			Aggregate *AggQuery `json:"aggregate"`
		}
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		types := in.Types
		if in.Type != "" {
			types = append(types, in.Type)
		}
		for _, t := range types {
			if err := c.checkType(t); err != nil {
				return tools.Result{}, err
			}
		}
		if c.Restricted && len(types) == 0 {
			if len(c.Allowed) == 0 {
				return jsonResult(map[string]any{"records": []recordView{}, "more": false}), nil
			}
			types = c.Allowed
		}
		if in.Aggregate != nil {
			if len(types) != 1 {
				return tools.Result{}, Error("aggregate: give exactly one type")
			}
			a := *in.Aggregate
			a.Type, a.From, a.To = types[0], in.From, in.To
			res, err := c.Store.Aggregate(c.Owner, a)
			if err != nil {
				return tools.Result{}, err
			}
			return jsonResult(map[string]any{"aggregate": res}), nil
		}
		for _, t := range types {
			if _, err := c.Store.Type(c.Owner, t); err != nil {
				return tools.Result{}, err
			}
		}
		limit := in.Limit
		if limit <= 0 {
			limit = 50
		}
		recs, more, err := c.Store.Find(c.Owner, Query{Types: types, From: in.From, To: in.To, Q: in.Q, Limit: min(limit, 200)})
		if err != nil {
			return tools.Result{}, err
		}
		out := []recordView{}
		for _, r := range recs {
			out = append(out, c.view(r))
		}
		return jsonResult(map[string]any{"records": out, "more": more}), nil
	case ToolUpdate:
		var in struct {
			ID   int64           `json:"id"`
			Data json.RawMessage `json:"data"`
			When
		}
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		if string(bytes.TrimSpace(in.Data)) == "null" {
			in.Data = nil
		}
		if len(in.Data) == 0 && in.When.IsZero() {
			return tools.Result{}, Error("nothing to change: give data, ts, date or tz")
		}
		if err := c.checkRecord(in.ID); err != nil {
			return tools.Result{}, err
		}
		r, err := c.Store.Update(c.Owner, in.ID, Patch{Data: in.Data, When: in.When}, c.editor())
		if err != nil {
			return tools.Result{}, err
		}
		return jsonResult(map[string]any{"record": c.view(r)}), nil
	case ToolDelete:
		var in struct {
			ID int64 `json:"id"`
		}
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		if err := c.checkRecord(in.ID); err != nil {
			return tools.Result{}, err
		}
		if _, err := c.Store.Delete(c.Owner, in.ID, c.editor()); err != nil {
			return tools.Result{}, err
		}
		return tools.Result{Text: `{"deleted":` + strconv.FormatInt(in.ID, 10) + `}`}, nil
	case ToolPropose:
		if c.Propose == nil || c.Restricted {
			break
		}
		var in struct {
			Definition json.RawMessage `json:"definition"`
		}
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		if len(in.Definition) == 0 {
			return tools.Result{}, Error("definition is required")
		}
		return c.Propose(ctx, in.Definition)
	}
	return tools.Result{}, tools.Error("unknown tool " + name)
}

// compactField is the field schema for the model, without the defaults it can infer.
type compactField struct {
	Key         string         `json:"key"`
	Type        string         `json:"type"`
	Label       string         `json:"label,omitempty"`
	Unit        string         `json:"unit,omitempty"`
	Required    bool           `json:"required,omitempty"`
	Values      []string       `json:"values,omitempty"`
	Min         *float64       `json:"min,omitempty"`
	Max         *float64       `json:"max,omitempty"`
	Of          string         `json:"of,omitempty"`
	Fields      []compactField `json:"fields,omitempty"`
	Description string         `json:"description,omitempty"`
}

func compactFields(fs []Field) []compactField {
	out := make([]compactField, 0, len(fs))
	for _, f := range fs {
		c := compactField{Key: f.Key, Type: f.Type, Unit: f.Unit, Required: f.Required, Values: f.Values, Min: f.Min, Max: f.Max,
			Of: f.Of, Description: f.Description}
		if f.Label != f.Key {
			c.Label = f.Label
		}
		if len(f.Fields) > 0 {
			c.Fields = compactFields(f.Fields)
		}
		out = append(out, c)
	}
	return out
}
