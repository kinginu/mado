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

	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

// ChatTools are the records operations behind the hub's record tools, scoped to the
// session's owner; the operations keep their earlier tool names (record_add, …).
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
	// Project is the session's primary project: the default of record_add for a
	// project-scoped type.
	Project string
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

// checkRecord refuses a record of a type outside the scope as if it did not exist, and
// a write to a managed type (attempts have their own tool).
func (c ChatTools) checkRecord(id int64) error {
	r, err := c.Store.Get(c.Owner, id)
	if err != nil {
		return err
	}
	if c.Restricted && !c.allows(r.Type) {
		return notFoundf("no record %d", id) // the same words as an absent id
	}
	return c.checkManaged(r.Type)
}

// checkManaged refuses the generic writes for a type the hub manages.
func (c ChatTools) checkManaged(typ string) error {
	if t, err := c.Store.Type(c.Owner, typ); err == nil && t.Managed {
		return errorf("%s records are written by mado: a session updates its own attempt with record_write type=attempt", t.Name)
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

// recordView is the compact form of a record for the model.
type recordView struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
	Time    string          `json:"time"`
	Date    string          `json:"date"`
	Summary string          `json:"summary,omitempty"`
	Project string          `json:"project,omitempty"`
	Data    json.RawMessage `json:"data"`
}

func (c ChatTools) view(r *Record) recordView {
	v := recordView{ID: r.ID, Type: r.Type, Time: r.Time().Format(time.RFC3339), Date: r.Date, Project: r.Project, Data: r.Data}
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
	case toolname.RecordTypes:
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
	case toolname.RecordAdd:
		var in struct {
			Type      string          `json:"type"`
			Data      json.RawMessage `json:"data"`
			SourceRef string          `json:"source_ref"`
			Project   string          `json:"project"`
			When
		}
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		if err := c.checkType(in.Type); err != nil {
			return tools.Result{}, err
		}
		if err := c.checkManaged(in.Type); err != nil {
			return tools.Result{}, err
		}
		if in.Project == "" && c.Project != "" {
			if t, err := c.Store.Type(c.Owner, in.Type); err == nil && t.ProjectScoped {
				in.Project = c.Project
			}
		}
		r, err := c.Store.Add(c.Owner, c.TZ, NewRecord{Type: in.Type, Data: in.Data, When: in.When, SourceKind: SourceChat,
			SourceSessionID: c.SessionID, SourceRef: in.SourceRef, Project: in.Project}, c.editor())
		if err != nil {
			return tools.Result{}, err
		}
		return jsonResult(map[string]any{"record": c.view(r)}), nil
	case toolname.RecordQuery:
		var in struct {
			Type      string    `json:"type"`
			Types     []string  `json:"types"`
			From      string    `json:"from"`
			To        string    `json:"to"`
			Q         string    `json:"q"`
			Project   string    `json:"project"`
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
		recs, more, err := c.Store.Find(c.Owner, Query{Types: types, From: in.From, To: in.To, Q: in.Q, Project: in.Project, Limit: min(limit, 200)})
		if err != nil {
			return tools.Result{}, err
		}
		out := []recordView{}
		for _, r := range recs {
			out = append(out, c.view(r))
		}
		return jsonResult(map[string]any{"records": out, "more": more}), nil
	case toolname.RecordUpdate:
		var in struct {
			ID      int64           `json:"id"`
			Data    json.RawMessage `json:"data"`
			Project *string         `json:"project"`
			When
		}
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		if string(bytes.TrimSpace(in.Data)) == "null" {
			in.Data = nil
		}
		if len(in.Data) == 0 && in.When.IsZero() && in.Project == nil {
			return tools.Result{}, Error("nothing to change: give data, ts, date, tz or project")
		}
		if err := c.checkRecord(in.ID); err != nil {
			return tools.Result{}, err
		}
		r, err := c.Store.Update(c.Owner, in.ID, Patch{Data: in.Data, When: in.When, Project: in.Project}, c.editor())
		if err != nil {
			return tools.Result{}, err
		}
		return jsonResult(map[string]any{"record": c.view(r)}), nil
	case toolname.RecordDelete:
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
	case toolname.ProposeRecordType:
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
