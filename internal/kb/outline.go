package kb

import (
	"context"
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The compact outline of the user's maps that a model reads first (DESIGN §33.10,
// §33.19): one line per node, deterministic, within a token budget.

// Outline budgets in estimated tokens.
const (
	DefaultOutlineBudget = 1500
	MinOutlineBudget     = 200
	MaxOutlineBudget     = 8000
)

// Token estimate without a tokenizer: measured about 0.6 to 0.8 tokens per Japanese
// character and 0.3 per ASCII character, so these constants err on the high side.
const (
	TokensPerWide  = 0.85
	TokensPerASCII = 0.35
)

// EstimateTokens is a conservative token count for mixed Japanese and ASCII text.
func EstimateTokens(s string) int {
	var wide, ascii int
	for _, r := range s {
		if r < utf8.RuneSelf {
			ascii++
		} else {
			wide++
		}
	}
	return int(math.Ceil(float64(wide)*TokensPerWide + float64(ascii)*TokensPerASCII))
}

// Outliner renders the outline for a reader within budget tokens.
type Outliner interface {
	Outline(ctx context.Context, r Reader, budget int) (string, error)
}

// MapStatus gives a project map's kind and a status per node (shown as status=…);
// "" and nil for a subject map. Set to projectStatus (maps_project.go).
var MapStatus func(ctx context.Context, s *Store, user string, m *Map) (kind string, status map[string]string, err error)

type outliner struct {
	s *Store
	a Access
}

// NewOutliner returns the Outliner the hub uses.
var NewOutliner = func(s *Store, a Access) Outliner { return outliner{s, a} }

// OutlineLegend is the outline's first line; constant, so it caches.
const OutlineLegend = "Outline of the user's maps. Each line: item id, label; indent = child of the line above; " +
	"{alt|seq|parts|A ⇄ B} = how its children relate; p = has a page; u = the person has unread text there; " +
	"k/v = the person knows / vaguely knows it; [ask] = reading needs the owner's approval; " +
	"(+N) = N descendants not shown (kb_map map=… root=… shows them); " +
	"a project map (| kind project) shows status=… per node, none meaning unverified or todo."

type outlineMap struct {
	vm     *VisibleMap
	kind   string
	status map[string]string
	depth  map[string]int
	max    int // deepest level
	limit  int // levels shown: depth <= limit
}

func (o outliner) Outline(ctx context.Context, r Reader, budget int) (string, error) {
	if budget <= 0 {
		budget = DefaultOutlineBudget
	}
	budget = min(max(budget, MinOutlineBudget), MaxOutlineBudget)
	v, err := NewAccessView(ctx, o.s, o.a, r)
	if err != nil {
		return "", err
	}
	if r.Scope.Mode == ScopeNone || r.Scope.Mode == ScopeUnrecorded {
		return OutlineLegend + "\n(no maps)\n", nil
	}
	vms, err := v.VisibleMaps(ctx)
	if err != nil {
		return "", err
	}
	var oms []*outlineMap
	for _, vm := range vms {
		om := &outlineMap{vm: vm, depth: map[string]int{}}
		for _, n := range vm.Nodes {
			d := 0
			if p, ok := om.depth[n.Parent]; ok && n.Parent != "" {
				d = p + 1
			}
			om.depth[n.ItemID] = d
			om.max = max(om.max, d)
		}
		om.limit = om.max
		if MapStatus != nil {
			if om.kind, om.status, err = MapStatus(ctx, o.s, r.UserID, vm.Map); err != nil {
				return "", err
			}
		}
		oms = append(oms, om)
	}
	render := func() string {
		var b strings.Builder
		b.WriteString(OutlineLegend + "\n")
		if len(oms) == 0 {
			b.WriteString("(no maps)\n")
		}
		for _, om := range oms {
			om.write(&b)
		}
		return b.String()
	}
	out := render()
	for EstimateTokens(out) > budget {
		// Prune the deepest shown level of the largest map that still shows more than
		// its root and regions.
		var pick *outlineMap
		for _, om := range oms {
			if om.limit > 1 && (pick == nil || om.shown() > pick.shown()) {
				pick = om
			}
		}
		if pick == nil {
			out += "(the outline is over its budget even at the top levels; use kb_map per map)\n"
			break
		}
		pick.limit--
		out = render()
	}
	return out, nil
}

func (om *outlineMap) shown() int {
	n := 0
	for _, x := range om.vm.Nodes {
		if om.depth[x.ItemID] <= om.limit {
			n++
		}
	}
	return n
}

// hiddenUnder counts the visible descendants of a node below the shown levels.
func (om *outlineMap) hiddenUnder(id string) int {
	n := 0
	for _, k := range om.vm.ByID[id].Kids {
		n += 1 + om.hiddenUnder(k)
	}
	return n
}

func (om *outlineMap) write(b *strings.Builder) {
	m := om.vm.Map
	title := m.TitleJa
	if title == "" {
		title = m.TitleEn
	}
	head := fmt.Sprintf("## map %s %s | %s | %d nodes", m.ID, title, m.State, len(om.vm.Nodes))
	if om.kind != "" {
		head += " | kind " + om.kind
	}
	b.WriteString(head + "\n")
	cut := 0
	for _, n := range om.vm.Nodes {
		d := om.depth[n.ItemID]
		if d > om.limit {
			cut++
			continue
		}
		b.WriteString(strings.Repeat(" ", d))
		b.WriteString(NodeLine(n, om.status[n.ItemID]))
		if d == om.limit && len(n.Kids) > 0 {
			fmt.Fprintf(b, " (+%d)", om.hiddenUnder(n.ItemID))
		}
		b.WriteByte('\n')
	}
	if cut > 0 {
		fmt.Fprintf(b, "(%d nodes below level %d not shown: kb_map map=%s root=<id>)\n", cut, om.limit, m.ID)
	}
}

// NodeLine is one node: id, label, the kind of its child list and its flags.
func NodeLine(n *VisibleNode, status string) string {
	var b strings.Builder
	b.WriteString(n.ItemID + " " + Label(n.Ja, n.En))
	if g := GroupMark(n.Placement); g != "" && len(n.Kids) > 0 {
		b.WriteString(" " + g)
	}
	if n.Ask {
		b.WriteString(" [ask]")
		return b.String()
	}
	flags := ""
	if n.PageID != "" {
		flags += "p"
	}
	if n.Unread {
		flags += "u"
	}
	switch n.Level {
	case Known:
		flags += "k"
	case Vague:
		flags += "v"
	}
	if flags != "" {
		b.WriteString(" " + flags)
	}
	if status != "" {
		b.WriteString(" status=" + status)
	}
	return b.String()
}

// GroupMark is the outline's mark for the kind of a placement's child list.
func GroupMark(p Placement) string {
	switch p.Group {
	case GroupAlternatives:
		return "{alt}"
	case GroupSequence:
		return "{seq}"
	case GroupParts:
		return "{parts}"
	case GroupTradeoff:
		if p.AxisJa != "" {
			return "{" + p.AxisJa + "}"
		}
		if p.AxisEn != "" {
			return "{" + p.AxisEn + "}"
		}
		return "{tradeoff}"
	}
	return ""
}

// Label is the Japanese label, with the English one only when it adds an acronym the
// Japanese lacks (変換索引バッファ (TLB)); the English one alone when there is no
// Japanese.
func Label(ja, en string) string {
	if ja == "" {
		return en
	}
	if en == "" || en == ja {
		return ja
	}
	for _, w := range strings.FieldsFunc(en, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		upper := 0
		for _, r := range w {
			if unicode.IsUpper(r) {
				upper++
			}
		}
		if upper >= 2 && !strings.Contains(ja, w) {
			return ja + " (" + en + ")"
		}
	}
	return ja
}
