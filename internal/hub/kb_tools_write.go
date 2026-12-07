package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/tools"
)

// page_write op=create's page assembly and the item operations (DESIGN §33.19).

var sectionOpenRe = regexp.MustCompile(`^\s*<section\b([^>]*)>`)
var attrRe = regexp.MustCompile(`\b(id|data-role|data-item)="([^"]*)"`)

// sectionAttrs reads id, data-role and data-item from a section's opening tag.
func sectionAttrs(src string) (attrs map[string]string, ok bool) {
	m := sectionOpenRe.FindStringSubmatch(src)
	if m == nil {
		return nil, false
	}
	attrs = map[string]string{}
	for _, a := range attrRe.FindAllStringSubmatch(m[1], -1) {
		attrs[a[1]] = a[2]
	}
	return attrs, true
}

// composePage builds a new page: the type's header with the title and item, the given
// sections in skeleton order (a part follows the section given before it), and the
// required sections the model left out, empty.
func composePage(t *kb.PageType, title, item string, sections []string) (string, error) {
	skel := t.SkeletonHTML(title, item)
	cut := strings.Index(skel, "\n<section")
	if cut < 0 {
		cut = strings.LastIndex(skel, "</article>")
	}
	head := skel[:cut]
	index := map[string]int{}
	for i, e := range t.Skeleton {
		index[e.Role] = i
	}
	type piece struct {
		key  int
		html string
	}
	var pieces []piece
	given := map[string]bool{}
	prev := -1
	for _, e := range t.Skeleton {
		if e.Lead {
			prev = index[e.Role]
		}
	}
	for i, s := range sections {
		attrs, ok := sectionAttrs(s)
		if !ok || attrs["id"] == "" || attrs["data-role"] == "" {
			return "", tools.Error(fmt.Sprintf("sections[%d]: each entry is one <section id=\"…\" data-role=\"…\"> element", i))
		}
		k, ok := index[attrs["data-role"]]
		if !ok {
			k = prev // a part or a nested role: after the section before it
		}
		prev = k
		given[attrs["data-role"]] = true
		pieces = append(pieces, piece{k, strings.TrimSpace(s)})
	}
	for i, e := range t.Skeleton {
		if e.Required && !given[e.Role] {
			pieces = append(pieces, piece{i, fmt.Sprintf("<section id=\"%s\" data-role=\"%s\">\n  <h2>%s</h2>\n</section>", e.Role, e.Role, e.Heading)})
		}
	}
	sort.SliceStable(pieces, func(i, j int) bool { return pieces[i].key < pieces[j].key })
	var b strings.Builder
	b.WriteString(head + "\n")
	for _, p := range pieces {
		b.WriteString("\n" + p.html + "\n")
	}
	b.WriteString("</article>\n")
	return b.String(), nil
}

func (t *kbToolSet) item(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Op      string  `json:"op"`
		Q       string  `json:"q"`
		ID      string  `json:"id"`
		Ja      *string `json:"ja"`
		En      *string `json:"en"`
		GlossJa *string `json:"gloss_ja"`
		GlossEn *string `json:"gloss_en"`
		Page    string  `json:"page"`
		Section string  `json:"section"`
		Version int64   `json:"version"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	st := t.h.kb.store
	user := t.user()
	v, err := t.view(ctx)
	if err != nil {
		return tools.Result{}, err
	}
	visible := func(id string) error {
		if ok, err := v.Item(ctx, id); err != nil || !ok {
			return notFound("no item " + id)
		}
		return nil
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return strings.TrimSpace(*p)
	}
	switch in.Op {
	case "find":
		its, err := st.Items(ctx, user, strings.TrimSpace(in.Q))
		if err != nil {
			return tools.Result{}, err
		}
		var b strings.Builder
		n := 0
		for _, it := range its {
			if n >= 30 {
				b.WriteString("(more: narrow q)\n")
				break
			}
			if visible(it.ID) != nil {
				continue
			}
			n++
			line := "item:" + it.ID + " " + kb.Label(it.Ja, it.En)
			if it.En != "" && it.En != it.Ja {
				line = "item:" + it.ID + " " + it.Ja + " / " + it.En
			}
			if g := it.GlossJa; g != "" {
				line += " | " + g
			}
			var maps []string
			ps, _ := st.ItemPlacements(ctx, user, it.ID)
			for _, p := range ps {
				if t, err := st.Tree(ctx, user, p.MapID); err == nil {
					if d, err := v.Branch(ctx, t, it.ID); err == nil && d.Verdict != kb.Deny {
						maps = append(maps, p.MapID)
					}
				}
			}
			if len(maps) > 0 {
				line += " | maps: " + strings.Join(maps, ",")
			}
			if links, err := st.ItemLinks(ctx, user, it.ID); err == nil {
				for _, l := range links {
					if d, err := v.Page(ctx, l.PageID); err == nil && d.Verdict != kb.Deny {
						ref := l.PageID
						if l.SectionID != "" {
							ref += "#" + l.SectionID
						}
						line += " | page: " + ref
						break
					}
				}
			}
			b.WriteString(line + "\n")
		}
		if n == 0 {
			return tools.Result{Text: "no items match; create one with map_write op=create\n"}, nil
		}
		return tools.Result{Text: fmt.Sprintf("%d item(s)\n", n) + b.String()}, nil
	case "create":
		it, err := st.CreateItem(ctx, user, kb.Item{ID: in.ID, Ja: str(in.Ja), En: str(in.En), GlossJa: str(in.GlossJa), GlossEn: str(in.GlossEn)})
		if err != nil {
			return tools.Result{}, err
		}
		return tools.Result{Text: "created item " + it.ID + " " + kb.Label(it.Ja, it.En) + "\n"}, nil
	case "update":
		if err := visible(in.ID); err != nil {
			return tools.Result{}, err
		}
		it, err := st.Item(ctx, user, in.ID)
		if err != nil {
			return tools.Result{}, err
		}
		relabel := false
		if in.Ja != nil {
			it.Ja, relabel = str(in.Ja), true
		}
		if in.En != nil {
			it.En, relabel = str(in.En), true
		}
		if in.GlossJa != nil {
			it.GlossJa = str(in.GlossJa)
		}
		if in.GlossEn != nil {
			it.GlossEn = str(in.GlossEn)
		}
		if it, err = st.UpdateItem(ctx, user, *it, t.author("")); err != nil {
			return tools.Result{}, err
		}
		if relabel {
			_ = st.RefreshWidths(ctx, user, it.ID)
		}
		return tools.Result{Text: "updated item " + it.ID + " " + kb.Label(it.Ja, it.En) + "\n"}, nil
	case "link":
		if err := visible(in.ID); err != nil {
			return tools.Result{}, err
		}
		if in.Page == "" || in.Section == "" || in.Version <= 0 {
			return tools.Result{}, tools.Error("link: give page, section and the section's version")
		}
		if _, err := t.writable(ctx, in.Page); err != nil {
			return tools.Result{}, err
		}
		sec, err := st.GetSection(ctx, user, in.Page, in.Section)
		if err != nil {
			return tools.Result{}, notFound("no section " + in.Section + " in page " + in.Page)
		}
		src, changed := withItem(sec.HTML, in.ID)
		if !changed {
			return tools.Result{Text: "section " + in.Section + " already describes " + in.ID + "\n"}, nil
		}
		res, err := t.h.kbPatchPage(ctx, user, in.Page, []kb.SectionPatch{{Op: kb.PatchReplace, ID: in.Section, Version: in.Version, HTML: src}},
			t.author("link "+in.Section+" to item "+in.ID))
		if err != nil {
			return tools.Result{}, t.saveErr(ctx, in.Page, err)
		}
		return tools.Result{Text: saveText("linked "+in.ID+" in", res)}, nil
	}
	return tools.Result{}, tools.Error("op: find, create, update or link")
}

// withItem adds an item id to the data-item of a section's opening tag.
func withItem(src, item string) (string, bool) {
	m := sectionOpenRe.FindStringSubmatchIndex(src)
	if m == nil {
		return src, false
	}
	open := src[m[0]:m[1]]
	if am := regexp.MustCompile(`\bdata-item="([^"]*)"`).FindStringSubmatchIndex(open); am != nil {
		ids := strings.Fields(open[am[2]:am[3]])
		for _, id := range ids {
			if id == item {
				return src, false
			}
		}
		ids = append(ids, item)
		open = open[:am[2]] + strings.Join(ids, " ") + open[am[3]:]
	} else {
		open = strings.TrimSuffix(open, ">") + ` data-item="` + item + `">`
	}
	return src[:m[0]] + open + src[m[1]:], true
}
