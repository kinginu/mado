package kb

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// The generated 関連 block of the reader view for models (DESIGN §33.3) and the
// section markers of reader text, for read auditing.

// maxRelated caps the siblings and children listed per map.
const maxRelated = 12

// Related is the 関連 block of a page for this reader: per visible placement of the
// page's item, its breadcrumb, parent, siblings, children and cross-links. Hidden
// nodes are left out without a trace.
func (v *AccessView) Related(ctx context.Context, p *Page) (string, error) {
	if p.Item == "" {
		return "", nil
	}
	ps, err := v.S.ItemPlacements(ctx, v.R.UserID, p.Item)
	if err != nil {
		return "", err
	}
	var blocks []string
	for _, pl := range ps {
		vm, err := v.visibleCached(ctx, pl.MapID)
		if err != nil {
			return "", err
		}
		if vm == nil {
			continue
		}
		n := vm.ByID[p.Item]
		if n == nil || n.Ask {
			continue
		}
		title := vm.Map.TitleJa
		if title == "" {
			title = vm.Map.TitleEn
		}
		var crumbs []string
		for x := vm.ByID[n.Parent]; x != nil; x = vm.ByID[x.Parent] {
			crumbs = append([]string{x.Ja}, crumbs...)
		}
		crumbs = append(crumbs, n.Ja)
		var b strings.Builder
		fmt.Fprintf(&b, "地図 %s %s: %s\n", vm.Map.ID, title, strings.Join(crumbs, " > "))
		if par := vm.ByID[n.Parent]; par != nil {
			fmt.Fprintf(&b, "- 親: item:%s %s\n", par.ItemID, par.Ja)
			var sibs []string
			for _, k := range par.Kids {
				if k != n.ItemID {
					sibs = append(sibs, nodeRef(vm.ByID[k]))
				}
			}
			if len(sibs) > 0 {
				fmt.Fprintf(&b, "- 兄弟%s: %s\n", groupSuffix(par.Placement), capList(sibs))
			}
		}
		if len(n.Kids) > 0 {
			var kids []string
			for _, k := range n.Kids {
				kids = append(kids, nodeRef(vm.ByID[k]))
			}
			fmt.Fprintf(&b, "- 子%s: %s\n", groupSuffix(n.Placement), capList(kids))
		}
		for _, l := range vm.Links {
			switch {
			case l.From == n.ItemID:
				fmt.Fprintf(&b, "- 関連線: → %s（%s）\n", nodeRef(vm.ByID[l.To]), l.Ja)
			case l.To == n.ItemID:
				fmt.Fprintf(&b, "- 関連線: ← %s（%s）\n", nodeRef(vm.ByID[l.From]), l.Ja)
			}
		}
		blocks = append(blocks, b.String())
	}
	if len(blocks) == 0 {
		return "", nil
	}
	return "## 関連 {#related}\n\n" + strings.Join(blocks, "\n"), nil
}

func (v *AccessView) visibleCached(ctx context.Context, mapID string) (*VisibleMap, error) {
	if v.maps == nil {
		v.maps = map[string]*VisibleMap{}
	}
	if vm, ok := v.maps[mapID]; ok {
		return vm, nil
	}
	vm, err := v.Visible(ctx, mapID)
	if err != nil {
		return nil, err
	}
	v.maps[mapID] = vm
	return vm, nil
}

func nodeRef(n *VisibleNode) string {
	s := "item:" + n.ItemID + " " + n.Ja
	if n.Ask {
		s += " [ask]"
	}
	return s
}

func groupSuffix(p Placement) string {
	if g := GroupMark(p); g != "" {
		return " " + g
	}
	return ""
}

func capList(xs []string) string {
	if len(xs) > maxRelated {
		return strings.Join(xs[:maxRelated], ", ") + fmt.Sprintf(", … (+%d)", len(xs)-maxRelated)
	}
	return strings.Join(xs, ", ")
}

var markerRe = regexp.MustCompile(`(?m)^#{2,} .*\{#([a-z][a-z0-9-]*)[ }]`)

// SectionsIn lists the section ids whose text appears in text[from:to] of a reader
// view: the markers in that range and the section the range starts in.
func SectionsIn(text string, from, to int) []string {
	from, to = max(0, min(from, len(text))), max(0, min(to, len(text)))
	var out []string
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && id != "related" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, m := range markerRe.FindAllStringSubmatchIndex(text, -1) {
		id := text[m[2]:m[3]]
		switch {
		case m[0] < from:
			out, seen = nil, map[string]bool{}
			add(id) // the section the range starts in, so far
		case m[0] < to:
			add(id)
		}
	}
	return out
}
