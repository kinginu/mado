package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/tools"
)

// A model's structure changes to a map (DESIGN §33.1 "structure needs consent",
// §33.10 kb_propose): validated and laid out as a preview, stored as a §31 approval
// request, applied in one transaction once the owner approves. A rejected or expired
// proposal never touches the map.

// kbProposeTool is the tool name the request and its handler are registered under.
const kbProposeTool = "kb_propose"

func init() {
	kbSetups = append(kbSetups, func(h *Hub) { h.registerApproval(kbProposeTool, kbProposeHandler{h}) })
}

// KBProposal is the input of kb_propose.
type KBProposal struct {
	Map     string           `json:"map"`
	Changes []kb.StructureOp `json:"changes"`
	Reason  string           `json:"reason"`
	// Hidden counts, per change, the nodes a subtree removal takes that the proposing
	// session could not see (set by the tool, not the model).
	Hidden []int `json:"-"`
}

// kbProposalCont is the request's continuation: everything the handler needs.
type kbProposalCont struct {
	User      string           `json:"user"`
	Map       string           `json:"map"`
	Changes   []kb.StructureOp `json:"changes"`
	Reason    string           `json:"reason"`
	SessionID string           `json:"session_id"`
	Model     string           `json:"model"`
	Hidden    []int            `json:"hidden,omitempty"`
}

// kbProposeStructure is the entry point for the ai-tools track: it validates the
// proposal against the owner's map, lays it out, and returns the tool result that
// asks for approval (the approval gate stores it under kbProposeTool). lang ("ja" or
// "en") is the language of the card. Invalid proposals return a tools.Error naming
// the problem; nothing is stored either way.
func (h *Hub) kbProposeStructure(ctx context.Context, owner, sessionID, model string, p KBProposal, lang string) (tools.Result, error) {
	if lang != "ja" {
		lang = "en"
	}
	if p.Map == "" || len(p.Changes) == 0 {
		return tools.Result{}, tools.Error("give the map and at least one change")
	}
	m, err := h.kb.store.Map(ctx, owner, p.Map)
	if err != nil {
		return tools.Result{}, tools.Error(err.Error())
	}
	res, err := h.kb.store.PreviewStructure(ctx, owner, p.Map, p.Changes)
	if err != nil {
		return tools.Result{}, tools.Error("the proposal does not apply: " + err.Error())
	}
	labels, err := h.kb.store.MapItems(ctx, owner, p.Map)
	if err != nil {
		return tools.Result{}, err
	}
	for _, it := range res.Created {
		labels[it.ID] = it
	}
	label := func(id string) string {
		it, ok := labels[id]
		if !ok { // an existing item not yet on this map
			if x, err := h.kb.store.Item(ctx, owner, id); err == nil {
				it, ok = *x, true
			}
		}
		switch {
		case !ok:
			return id
		case lang == "ja" && it.Ja != "":
			return it.Ja
		case it.En != "":
			return it.En
		}
		return it.Ja
	}
	title := m.TitleEn
	if lang == "ja" || title == "" {
		title = m.TitleJa
	}
	req := approval.Request{
		Title:    words(lang, "地図「"+title+"」の構造を変える", "Change the structure of the map “"+title+"”"),
		Risk:     approval.Other,
		Scopes:   []approval.Scope{approval.Session, approval.Timed},
		GrantKey: "kb_structure:" + p.Map,
	}
	if len([]rune(req.Title)) > 120 {
		req.Title = string([]rune(req.Title)[:119]) + "…"
	}
	var lines []string
	hidden := 0
	for i, op := range p.Changes {
		l := fmt.Sprintf("%d. %s", i+1, op.Describe(lang, label))
		if i < len(p.Hidden) && p.Hidden[i] > 0 {
			l += words(lang, fmt.Sprintf("（他に %d 個の非表示の項目を含む）", p.Hidden[i]), fmt.Sprintf(" (and %d hidden node(s))", p.Hidden[i]))
			hidden += p.Hidden[i]
		}
		lines = append(lines, l)
	}
	fields := []approval.Field{{Key: words(lang, "地図", "Map"), Value: title + " (" + p.Map + ")"}}
	if len(lines) <= 12 {
		for i, l := range lines {
			fields = append(fields, approval.Field{Key: words(lang, fmt.Sprintf("変更 %d", i+1), fmt.Sprintf("Change %d", i+1)), Value: l[strings.Index(l, " ")+1:]})
		}
	}
	if hidden > 0 {
		fields = append(fields, approval.Field{Key: words(lang, "非表示の項目", "Hidden nodes"), Value: words(lang,
			fmt.Sprintf("他に %d 個の非表示の項目を含む（AI には見えない枝ごと外れる）", hidden),
			fmt.Sprintf("%d node(s) the model cannot see are removed with their branch", hidden))})
	}
	st := res.Metrics
	if m.State == kb.MapFrozen {
		fields = append(fields,
			approval.Field{Key: words(lang, "動く項目", "Nodes that move"), Value: words(lang,
				fmt.Sprintf("%d / %d（最大 %d 行）", st.Moved, st.Common, st.MaxRows), fmt.Sprintf("%d of %d (at most %d rows)", st.Moved, st.Common, st.MaxRows))},
			approval.Field{Key: words(lang, "順序の入れ替わり", "Order flips"), Value: fmt.Sprint(st.OrderViolations)})
	} else {
		fields = append(fields, approval.Field{Key: words(lang, "配置", "Layout"), Value: words(lang, "下書きの地図：全体を配置し直す", "a draft map: laid out afresh")})
	}
	if len(res.Overflow) > 0 {
		fields = append(fields, approval.Field{Key: words(lang, "あふれる領域", "Overflowing regions"), Value: strings.Join(mapLabels(res.Overflow, label), ", ")})
	}
	text := strings.TrimSpace(p.Reason)
	if len(lines) > 12 {
		text = strings.TrimSpace(text + "\n\n" + strings.Join(lines, "\n"))
	}
	if len(text) > 3900 {
		text = text[:3900] + "…"
	}
	req.Detail = approval.Detail{Fields: fields, Text: text}
	cont, _ := json.Marshal(kbProposalCont{User: owner, Map: p.Map, Changes: p.Changes, Reason: p.Reason, SessionID: sessionID, Model: model, Hidden: p.Hidden})
	if len(cont) > 60<<10 {
		return tools.Result{}, tools.Error("the proposal is too large; split it")
	}
	req.Continuation = cont
	return tools.Result{Approval: &req}, nil
}

func words(lang, ja, en string) string {
	if lang == "ja" {
		return ja
	}
	return en
}

func mapLabels(ids []string, label func(string) string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = label(id)
	}
	return out
}

type kbProposeHandler struct{ h *Hub }

// Resume applies an approved proposal against the map as it is now, in one
// transaction with a provenance event naming the model and session.
func (k kbProposeHandler) Resume(ctx context.Context, c approval.Call) (approval.Outcome, error) {
	var p kbProposalCont
	if err := json.Unmarshal(c.Continuation, &p); err != nil || p.User != c.Owner {
		return approval.Outcome{}, tools.Error("the proposal could not be read")
	}
	a := kb.Author{Kind: kb.ActorModel, Model: p.Model, SessionID: p.SessionID, Summary: p.Reason}
	if a.Model == "" {
		a.Model = "model"
	}
	res, err := k.h.kb.store.ApplyStructure(ctx, p.User, p.Map, p.Changes, a)
	if err != nil {
		return approval.Outcome{}, tools.Error("the map changed and the proposal no longer applies: " + err.Error())
	}
	_ = k.h.kbFillHues(ctx, p.User, p.Map)
	text := fmt.Sprintf("Applied %d change(s) to map %s: %d node(s) moved, at most %d row(s), %d order flip(s).",
		len(p.Changes), p.Map, res.Metrics.Moved, res.Metrics.MaxRows, res.Metrics.OrderViolations)
	if len(res.Overflow) > 0 {
		text += " Regions over their reservation: " + strings.Join(res.Overflow, ", ") + "."
	}
	return approval.Outcome{Text: text}, nil
}
