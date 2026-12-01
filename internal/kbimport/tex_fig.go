package kbimport

import (
	"context"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/kb"
)

// Figures of the lecture notes: TikZ sources found by \input{figures/…} inside
// figure environments, compiled to SVG, normalised to the whitelist and checked; a
// figure that cannot be inline becomes an image figure of a PNG attachment.

const (
	maxInlineFigure = 256 << 10 // bytes of one inline SVG
	maxPage         = 900 << 10 // the checker refuses pages over 1 MiB
)

type texFigure struct {
	name    string // job name
	svg     string // normalised, checked
	why     string // why it cannot be inline
	dropped []string
}

type figUse struct {
	page    *Page
	block   *Block
	sec     *Sec
	name    string
	id      string
	caption string
	desc    string
	label   *labelTarget
	file    string
}

func globEN(fsys fs.FS) ([]string, error) {
	files, err := fs.Glob(fsys, "en/lessons/*.tex")
	sort.Strings(files)
	return files, err
}

var inputFigRe = regexp.MustCompile(`^figures/([A-Za-z0-9_.-]+?)(\.tex)?$`)

// findFigureInput returns the figure file named by \input{figures/…} in nodes.
func findFigureInput(ns []*tnode) string {
	for _, n := range ns {
		if n.kind == tCmd && n.name == "input" && len(n.args) > 0 {
			if m := inputFigRe.FindStringSubmatch(strings.TrimSpace(rawText(n.args[0]))); m != nil {
				return m[1]
			}
		}
		var kids []*tnode
		kids = append(kids, n.kids...)
		for _, a := range n.args {
			kids = append(kids, a...)
		}
		if f := findFigureInput(kids); f != "" {
			return f
		}
	}
	return ""
}

func (b *texBook) collectFigures(chs []*texChapter) {
	if b.figByName == nil {
		b.figByName = map[string]*texFigure{}
	}
	seen := map[string]bool{}
	var walk func(ch *texChapter, ns []*tnode)
	walk = func(ch *texChapter, ns []*tnode) {
		for _, n := range ns {
			if n.kind == tEnv && (n.name == "figure" || n.name == "figure*" || n.name == "marginfigure") {
				if f := findFigureInput(n.kids); f != "" && !seen[f] {
					seen[f] = true
					data, err := fs.ReadFile(b.fsys, path.Join("figures", f+".tex"))
					if err != nil {
						b.rep.Note(ch.file, n.line, "figure-source-missing", f)
						continue
					}
					b.jobs = append(b.jobs, FigureJob{Name: figJobName(f), Source: string(data), Macros: ch.macroSrc, Lang: b.lang})
				}
			}
			walk(ch, n.kids)
		}
	}
	for _, ch := range chs {
		walk(ch, ch.intro)
		for _, s := range ch.secs {
			walk(ch, s.intro)
			for _, sub := range s.subs {
				walk(ch, sub.body)
			}
		}
	}
}

func figJobName(f string) string { return Slug(f) }

// compileFigures builds every figure as SVG, normalises and checks it, and builds PNGs
// for the ones that cannot be inline.
func (b *texBook) compileFigures(ctx context.Context) error {
	comp := b.opt.Compiler
	if comp.Image == "" {
		comp.Image = DefaultTeXImage
	}
	if err := comp.Available(ctx); err != nil {
		return err
	}
	outs, err := comp.Compile(ctx, b.jobs, true)
	if err != nil {
		return err
	}
	var needPNG []FigureJob
	for _, j := range b.jobs {
		f := &texFigure{name: j.Name}
		b.figByName[j.Name] = f
		o := outs[j.Name]
		if o == nil || o.Err != "" {
			if o != nil {
				f.why = "TeX: " + o.Err
			} else {
				f.why = "not built"
			}
			continue
		}
		svg, dropped, err := NormalizeSVG(o.SVG)
		f.dropped = dropped
		switch {
		case err != nil:
			f.why = "SVG: " + err.Error()
		case len(svg) > maxInlineFigure:
			f.why = "SVG too large for inline use"
		default:
			fig := `<figure id="fig-x">` + svg + `<figcaption>図</figcaption><p data-desc>説明．</p></figure>`
			if _, err := (kb.Checker{}).Check(ctx, "note", figurePage(fig)); err != nil {
				f.why = "checker: " + firstLine(err.Error())
			} else {
				f.svg = svg
			}
		}
		if f.svg == "" {
			needPNG = append(needPNG, j)
		}
	}
	return b.buildPNGs(ctx, needPNG)
}

func firstLine(s string) string {
	ls := strings.Split(s, "\n")
	if len(ls) > 1 {
		return strings.TrimSpace(ls[1])
	}
	return s
}

func (b *texBook) buildPNGs(ctx context.Context, jobs []FigureJob) error {
	if len(jobs) == 0 {
		return nil
	}
	comp := b.opt.Compiler
	if comp.Image == "" {
		comp.Image = DefaultTeXImage
	}
	outs, err := comp.Compile(ctx, jobs, false)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if o := outs[j.Name]; o != nil && o.Err == "" {
			b.pngs[j.Name] = o
		}
	}
	return nil
}

var (
	crefFigRe   = regexp.MustCompile(`\\[cC]ref\{(fig:[^},]*)`)
	texCmdStrip = regexp.MustCompile(`\\[A-Za-z]+\*?(\[[^\]]*\])?`)
)

// figureSentences maps a figure label to the sentence that first refers to it.
func figureSentences(src string) map[string]string {
	out := map[string]string{}
	for _, m := range crefFigRe.FindAllStringSubmatchIndex(src, -1) {
		label := src[m[2]:m[3]]
		if _, ok := out[label]; ok {
			continue
		}
		start := m[0]
		for start > 0 && !strings.HasPrefix(src[start:], "．") && !strings.HasPrefix(src[start:], "。") && !strings.HasPrefix(src[start:], "\n\n") && m[0]-start < 600 {
			start--
		}
		end := m[1]
		for end < len(src) && !strings.HasPrefix(src[end:], "．") && !strings.HasPrefix(src[end:], "。") && !strings.HasPrefix(src[end:], "\n\n") && end-m[1] < 600 {
			end++
		}
		for start < len(src) && !utf8.RuneStart(src[start]) {
			start++
		}
		end = min(len(src), end+len("．"))
		for end < len(src) && !utf8.RuneStart(src[end]) {
			end++
		}
		s := strings.TrimPrefix(strings.TrimPrefix(src[start:end], "．"), "。")
		s = crefAnyRe.ReplaceAllString(s, "この図")
		s = commentRe.ReplaceAllString(s, "")
		// text outside math loses its commands; math keeps its TeX between $ signs
		parts := strings.Split(s, "$")
		for i := range parts {
			if i%2 == 0 {
				parts[i] = strings.NewReplacer("{", "", "}", "", "~", " ").Replace(texCmdStrip.ReplaceAllString(parts[i], ""))
			}
		}
		s = strings.ReplaceAll(strings.Join(parts, "$"), "\n", "")
		s = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
		if s != "" {
			out[label] = s
		}
	}
	return out
}

var (
	crefAnyRe = regexp.MustCompile(`\\[cC]ref\{[^}]*\}`)
	commentRe = regexp.MustCompile(`(?m)(^|[^\\])%.*$`)
)

// refCaption is a caption shortened for a cross-reference: its first sentence
// without the full stop, at most 24 characters.
func refCaption(caption string) string {
	first := caption
	if ss := Sentences(caption); len(ss) > 0 {
		first = ss[0]
	}
	return clipRunes(strings.TrimRight(first, "．。."), 24)
}

// figure converts a figure environment.
func (c *texConv) figure(n *tnode) {
	caption, label, tab := c.floatParts(n)
	name := findFigureInput(n.kids)
	if name == "" && tab != nil {
		c.emit(&Block{Kind: "table", HTML: c.tabular(tab, caption), Src: rawText(tab.kids), File: c.file, Line: n.line})
		if label != "" {
			c.b.registerLabel(label, &labelTarget{page: c.page, sec: c.cur.ID, kind: "fig", text: Esc("表"), title: "表"})
		}
		return
	}
	if name == "" {
		c.note(n.line, "figure-without-source", "no \\input{figures/…}")
		if caption != "" {
			c.emit(&Block{Kind: "p", HTML: P("<strong>図</strong>　" + caption), Src: caption, File: c.file, Line: n.line})
		}
		return
	}
	id := "fig-" + Slug(name)
	if label != "" {
		if l := labelSlug(label, c.ch.num); l != "" {
			id = "fig-" + l
		}
	}
	id = c.page.UniqueID(clipID(fixStart(id), 48))
	desc := strings.TrimSpace(PlainText(caption))
	if s := c.b.figRef[label]; s != "" {
		desc += " " + s
	}
	if desc == "" {
		desc = name
	}
	u := &figUse{page: c.page, sec: c.cur, name: figJobName(name), id: id, caption: caption, desc: desc, file: c.file}
	u.block = &Block{Kind: "figure", Src: caption, File: c.file, Line: n.line}
	txt := map[bool]string{true: "図", false: "figure"}[c.b.lang == "ja"]
	if pc := PlainText(caption); pc != "" {
		txt += "（" + refCaption(pc) + "）"
	}
	if label != "" {
		u.label = &labelTarget{page: c.page, sec: id, kind: "fig", text: Esc(txt), title: txt}
		c.b.registerLabel(label, u.label)
	}
	f := c.b.figByName[u.name]
	fr := FigureReport{File: c.file, Figure: name, Page: c.page.ID}
	switch {
	case f != nil && f.svg != "":
		u.block.HTML = `<figure id="` + id + `">` + f.svg + `<figcaption>` + caption + `</figcaption><p data-desc>` + Esc(desc) + `</p></figure>`
		fr.Mode, fr.Bytes = "inline", len(f.svg)
		if len(f.dropped) > 0 {
			c.note(n.line, "figure-approximated", name+": "+strings.Join(f.dropped, ", ")+" dropped; colours as theme classes")
		}
		c.b.figUses = append(c.b.figUses, u)
	default:
		why := "figures not compiled"
		if f != nil {
			why = f.why
		}
		c.b.attachFigure(u, why)
		fr.Mode, fr.Reason = u.block.Kind, why
		if u.block.Kind == "figattach" {
			fr.Mode = "attachment"
		} else {
			fr.Mode = "missing"
		}
	}
	c.b.rep.mu.Lock()
	c.b.rep.Figures = append(c.b.rep.Figures, fr)
	c.b.rep.mu.Unlock()
	c.emit(u.block)
}

// attachFigure turns a figure into a caption paragraph linking a PNG attachment (or
// into its caption alone when there is no PNG).
func (b *texBook) attachFigure(u *figUse, why string) {
	png := b.pngs[u.name]
	fig := map[bool]string{true: "図", false: "Figure"}[b.lang == "ja"]
	if u.label != nil {
		u.label.sec = u.sec.ID
	}
	if png == nil || len(png.PNG) == 0 {
		u.block.Kind = "figmissing"
		u.block.HTML = P("<strong>"+fig+"</strong>　"+u.caption+Esc("（図は取り込まれていない）")) + P(Esc(u.desc))
		b.rep.Note(u.file, u.block.Line, "figure-missing", u.name+": "+why)
		return
	}
	an := CleanAttachmentName(u.id + ".png")
	found := false
	for _, a := range u.page.Attach {
		if a.Name == an {
			found = true
		}
	}
	if !found {
		u.page.Attach = append(u.page.Attach, &Attachment{Name: an, Mime: "image/png", Data: png.PNG})
	}
	if u.label != nil {
		u.label.sec = u.id
	}
	u.block.Kind = "figattach"
	u.block.HTML = `<figure id="` + u.id + `">` + ImageTag(an, clipRunes(PlainText(u.caption), 200), png.PNG, pngDPI) +
		`<figcaption>` + u.caption + `</figcaption><p data-desc>` + Esc(u.desc) + `</p></figure>`
	b.rep.Note(u.file, u.block.Line, "figure-attachment", u.name+": "+why)
}

// pngDPI is the resolution of the figure PNGs (the Ghostscript pass in tikz.go).
const pngDPI = 160

// ImageTag is an <img> of an attachment; a PNG gets its display size in CSS pixels
// (its pixels at dpi, shown at 96 dpi), other data none.
func ImageTag(name, alt string, data []byte, dpi int) string {
	if strings.TrimSpace(alt) == "" {
		alt = name
	}
	tag := `<img src="attachment:` + EscAttr(name) + `" alt="` + EscAttr(alt) + `"`
	if w, h := pngSize(data); w > 0 && h > 0 && dpi > 0 {
		cw, ch := (w*96+dpi/2)/dpi, (h*96+dpi/2)/dpi
		if cw >= 1 && ch >= 1 && cw <= 9999 && ch <= 9999 {
			tag += ` width="` + strconv.Itoa(cw) + `" height="` + strconv.Itoa(ch) + `"`
		}
	}
	return tag + `>`
}

// pngSize reads the width and height of a PNG's header (0, 0 for anything else).
func pngSize(b []byte) (int, int) {
	if len(b) < 24 || string(b[:8]) != "\x89PNG\r\n\x1a\n" || string(b[12:16]) != "IHDR" {
		return 0, 0
	}
	be := func(x []byte) int { return int(x[0])<<24 | int(x[1])<<16 | int(x[2])<<8 | int(x[3]) }
	return be(b[16:20]), be(b[20:24])
}

// fitPages moves the largest inline figures of an oversized page to attachments.
func (b *texBook) fitPages(ctx context.Context) {
	var need []*figUse
	for _, p := range b.pages {
		html, _ := p.render()
		size := len(html)
		if size <= maxPage {
			continue
		}
		var uses []*figUse
		for _, u := range b.figUses {
			if u.page == p && u.block.Kind == "figure" {
				uses = append(uses, u)
			}
		}
		sort.Slice(uses, func(i, j int) bool { return len(uses[i].block.HTML) > len(uses[j].block.HTML) })
		for _, u := range uses {
			if size <= maxPage {
				break
			}
			size -= len(u.block.HTML)
			need = append(need, u)
		}
	}
	if len(need) == 0 {
		return
	}
	var jobs []FigureJob
	for _, j := range b.jobs {
		for _, u := range need {
			if u.name == j.Name && b.pngs[j.Name] == nil {
				jobs = append(jobs, j)
				break
			}
		}
	}
	if err := b.buildPNGs(ctx, jobs); err != nil {
		b.rep.errorf("figure PNGs: %v", err)
	}
	for _, u := range need {
		b.attachFigure(u, "the page would exceed the size limit")
		for i := range b.rep.Figures {
			if b.rep.Figures[i].Page == u.page.ID && figJobName(b.rep.Figures[i].Figure) == u.name {
				b.rep.Figures[i].Mode, b.rep.Figures[i].Reason = map[bool]string{true: "attachment", false: "missing"}[u.block.Kind == "figattach"], "page size"
			}
		}
	}
}
