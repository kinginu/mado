package kb

import (
	"encoding/json"
	"slices"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/width"
)

// The width model of the grid (DESIGN §33.6, maps-backend notes). The server cannot
// measure text, so widths are counted in units: a half-width character is one unit,
// a full-width (East Asian wide) character two. A lane is LaneWidth units wide; an
// indent step is IndentStep units. The client renders into these numbers.

// GridParams is the layouter's parameters, stored as the map's layout JSON.
type GridParams struct {
	Version    int `json:"version"`
	LaneWidth  int `json:"lane_width"`  // units of a lane's content
	LaneGap    int `json:"lane_gap"`    // units between two lanes
	IndentStep int `json:"indent_step"` // units per indent step
	LaneSteps  int `json:"lane_steps"`  // indent steps across a lane (LaneWidth / IndentStep)
	// Row equivalents used by the stability metrics: a lane pitch and an indent step
	// counted in rows.
	LaneRows   float64 `json:"lane_rows"`
	IndentRows float64 `json:"indent_rows"`
	// PageLanes is the page width of the blocks arrangement in lanes.
	PageLanes int `json:"page_lanes,omitempty"`
	// Widths holds each item's label width in units: the larger of ja and en.
	Widths map[string]int `json:"widths"`
	// Plan pins a region's side and lane profile in the hybrid arrangement.
	Plan map[string]RegionPlan `json:"plan,omitempty"`
}

// RegionPlan is a hybrid territory's side, order in its side's stack and lane profile
// (relative lane heights from the hub side outward).
type RegionPlan struct {
	Side  string    `json:"side"`
	Ord   int       `json:"ord"`
	Shape []float64 `json:"shape,omitempty"`
}

const (
	defaultIndentStep = 2  // one full-width character
	minLaneWidth      = 28 // twelve full-width characters at two indents
	maxLaneWidth      = 40
	defaultLabelWidth = 16
)

// LabelUnits counts a label's width: two units for wide and full-width characters,
// one for every other printable character.
func LabelUnits(s string) int {
	n := 0
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if !unicode.IsPrint(r) {
			continue
		}
		switch width.LookupRune(r).Kind() {
		case width.EastAsianWide, width.EastAsianFullwidth:
			n += 2
		default:
			n++
		}
	}
	return n
}

// ItemUnits is an item's label width, the larger of its two labels.
func ItemUnits(it Item) int { return max(LabelUnits(it.Ja), LabelUnits(it.En)) }

// NewGridParams derives the width model of a map from its items' labels: the lane is
// as wide as the widest label at its indent (a sequence number takes two units more,
// a trade-off pair needs both halves), between minLaneWidth and maxLaneWidth.
func NewGridParams(t *MapTree, items map[string]Item) GridParams {
	p := defaultParams()
	for id, it := range items {
		p.Widths[id] = ItemUnits(it)
	}
	if t == nil {
		return p
	}
	if old := ParamsOf(t.Map); old.Plan != nil {
		p.Plan = old.Plan
	}
	p.FitLane(t)
	return p
}

// FitLane sets the lane width from the widths of the tree's labels.
func (p *GridParams) FitLane(t *MapTree) {
	tr := newLTree(t)
	need := minLaneWidth
	for _, id := range tr.order {
		n := tr.n[id]
		if n.depth < 2 {
			continue
		}
		par := tr.n[n.parent]
		ind := n.depth - 2
		w := p.width(id)
		if par.group == GroupSequence {
			w += 2
		}
		if tr.isPair(par.id) && len(par.kids) == 2 {
			half := max(p.width(par.kids[0]), p.width(par.kids[1])) + 2
			need = max(need, ind*p.IndentStep+2*half)
			continue
		}
		need = max(need, ind*p.IndentStep+w)
	}
	p.setLaneWidth(need)
}

func defaultParams() GridParams {
	p := GridParams{Version: 1, LaneGap: 4, IndentStep: defaultIndentStep, IndentRows: 0.7, Widths: map[string]int{}}
	p.setLaneWidth(minLaneWidth)
	return p
}

func (p *GridParams) setLaneWidth(need int) {
	w := min(max(need, minLaneWidth), maxLaneWidth)
	w += w % 2
	p.LaneWidth = w
	p.LaneSteps = w / p.IndentStep
	// A unit is about 7 px and a row about 22 px in the mock-ups.
	p.LaneRows = float64(int(float64(w+p.LaneGap)*7/22*10+0.5)) / 10
}

func (p GridParams) width(id string) int {
	if w, ok := p.Widths[id]; ok {
		return w
	}
	return defaultLabelWidth
}

// ParamsOf reads a map's stored parameters, defaults for what is missing.
func ParamsOf(m *Map) GridParams {
	p := defaultParams()
	if m == nil || len(m.Layout) == 0 {
		return p
	}
	var s GridParams
	if json.Unmarshal(m.Layout, &s) != nil || s.Version == 0 {
		return p
	}
	if s.IndentStep <= 0 {
		s.IndentStep = defaultIndentStep
	}
	if s.Widths == nil {
		s.Widths = map[string]int{}
	}
	if s.LaneRows <= 0 || s.LaneSteps <= 0 {
		s.setLaneWidth(s.LaneWidth)
	}
	if s.IndentRows <= 0 {
		s.IndentRows = 0.7
	}
	return s
}

// JSON returns the parameters as stored in kb_maps.layout.
func (p GridParams) JSON() json.RawMessage {
	if p.Widths == nil {
		p.Widths = map[string]int{}
	}
	b, _ := json.Marshal(p)
	return b
}

// withWidths returns p with the widths of items added (existing entries replaced).
func (p GridParams) withWidths(items map[string]Item) GridParams {
	w := make(map[string]int, len(p.Widths)+len(items))
	for k, v := range p.Widths {
		w[k] = v
	}
	for id, it := range items {
		w[id] = ItemUnits(it)
	}
	p.Widths = w
	return p
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}
