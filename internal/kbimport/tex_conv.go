package kbimport

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/kb"
)

// texConv converts the nodes of one page.
type texConv struct {
	b       *texBook
	ch      *texChapter
	page    *Page
	file    string
	cur     *Sec
	depth   int
	termSec *Sec
	secItem string // the section item new terms are filed under (map)

	para     strings.Builder
	paraLine int
	pending  []*Block
	cites    []*Block
	citeKeys map[string]int
	skipLbl  map[string]bool

	inStrong, inEm, inLink bool
}

func (b *texBook) newConv(ch *texChapter, p *Page) *texConv {
	return &texConv{b: b, ch: ch, page: p, file: ch.file, citeKeys: map[string]int{}, skipLbl: map[string]bool{}}
}

func (c *texConv) note(line int, kind, detail string) { c.b.rep.Note(c.file, line, kind, detail) }

func (b *texBook) newPage(key, id, path, title, item string, ch *texChapter) *Page {
	p := &Page{Key: key, File: ch.file, ID: id, Path: path, Title: title, Type: "note", Label: kb.LabelNormal, Item: item,
		Props: [][2]string{{"章", fmt.Sprint(ch.num)}}, Rewrite: true}
	p.ids = map[string]bool{"summary": true, "checkpoints": true, "sources": true}
	return p
}

// convertChapter makes the overview page and one page per section.
func (b *texBook) convertChapter(ch *texChapter) {
	chItem := fmt.Sprintf("%s-c%02d", b.slug, ch.num)
	ch.item = chItem
	if b.lang == "ja" {
		b.addItem(kb.Item{ID: chItem, Ja: ch.title, En: b.enCh[ch.num]})
	}
	folder := strings.Trim(b.opt.Prefix+"/"+b.folder+"/"+b.chapterFolder(ch), "/")
	if b.lang == "en" {
		folder = "en/" + folder
	}
	ovTitle := fmt.Sprintf("第%d章 %s", ch.num, ch.title)
	if b.lang == "en" {
		ovTitle = fmt.Sprintf("Chapter %d %s", ch.num, ch.title)
	}
	ov := b.newPage(fmt.Sprintf("%s/c%02d", b.lang, ch.num), b.idPfx+chItem, folder+"/00 概要", ovTitle, chItem, ch)
	ch.page = ov
	b.registerLabel(ch.label, &labelTarget{page: ov, kind: "chap", text: Esc(ovTitle), title: ovTitle})
	b.registerLabel("page:"+ov.Key, &labelTarget{page: ov, kind: "chap", text: Esc(ovTitle), title: ovTitle})
	// section pages
	for i, s := range ch.secs {
		title := strings.TrimSpace(PlainText(b.newConv(ch, ov).inline(s.title)))
		s.titleP = title
		id := fmt.Sprintf("%s-c%02d-s%d", b.slug, ch.num, i+1)
		if s.label != "" {
			id = clipID(b.slug+"-"+Slug(strings.TrimPrefix(s.label, "sec:")), 64)
		}
		s.item = id
		if b.lang == "ja" {
			b.addItem(kb.Item{ID: id, Ja: title, En: b.enT[s.label]})
		}
		path := folder + "/" + cleanSeg(fmt.Sprintf("%02d.%02d %s", ch.num, i+1, strings.ReplaceAll(title, "/", "／")))
		p := b.newPage(fmt.Sprintf("%s/c%02d/s%02d", b.lang, ch.num, i+1), b.idPfx+id, path, title, id, ch)
		s.page = p
		b.registerLabel(s.label, &labelTarget{page: p, kind: "sec", text: b.quote(Esc(title)), title: title})
		b.registerLabel("page:"+p.Key, &labelTarget{page: p, kind: "sec", text: Esc(title), title: title})
	}
	for _, s := range ch.secs {
		b.convertSection(ch, s)
	}
	b.convertOverview(ch, ov)
	b.pages = append(b.pages, ov)
	for _, s := range ch.secs {
		b.pages = append(b.pages, s.page)
	}
}

// quote marks a section title used as a cross-reference.
func (b *texBook) quote(h string) string {
	if b.lang == "ja" {
		return "「" + h + "」"
	}
	return "“" + h + "”"
}

func (b *texBook) registerLabel(label string, t *labelTarget) {
	if label == "" {
		return
	}
	if _, ok := b.labels[label]; !ok {
		b.labels[label] = t
	}
}

func (b *texBook) convertSection(ch *texChapter, s *texSection) {
	p := s.page
	c := b.newConv(ch, p)
	c.secItem = s.item
	c.skipLbl[s.label] = true
	summary := &Sec{ID: "summary", Role: "summary", Heading: "概要"}
	p.Secs = append(p.Secs, summary)
	if hasContent(s.intro) {
		h, id := "本文", "body"
		if len(s.subs) > 0 {
			h, id = "導入", "intro"
		}
		sec := p.NewSec(id, "part", h, s.line)
		c.into(sec, s.intro)
		if len(sec.Blocks) > 0 {
			p.Secs = append(p.Secs, sec)
		}
	}
	for _, sub := range s.subs {
		title := c.inline(sub.title)
		id := SectionID(PlainText(title))
		if sub.label != "" {
			if l := labelSlug(sub.label, ch.num); l != "" {
				id = clipID(fixStart(l), 48)
			}
		}
		sec := p.NewSec(id, "part", title, sub.line)
		c.skipLbl[sub.label] = true
		b.registerLabel(sub.label, &labelTarget{page: p, sec: sec.ID, kind: "sec", text: b.quote(title), title: PlainText(title)})
		c.into(sec, sub.body)
		p.Secs = append(p.Secs, sec)
	}
	c.finish(summary)
}

func hasContent(ns []*tnode) bool {
	for _, n := range ns {
		switch n.kind {
		case tText:
			if strings.TrimSpace(n.text) != "" {
				return true
			}
		case tCmd:
			if n.name != "label" && n.name != "index" {
				return true
			}
		case tPar:
		default:
			return true
		}
	}
	return false
}

// into converts nodes into a top-level part.
func (c *texConv) into(sec *Sec, ns []*tnode) {
	c.cur, c.termSec, c.depth = sec, sec, 0
	c.blocks(ns)
	c.flushPara()
	c.flushPending()
}

// finish adds the summary and the sources.
func (c *texConv) finish(summary *Sec) {
	p := c.page
	if len(c.cites) > 0 {
		p.Secs = append(p.Secs, &Sec{ID: "sources", Role: "sources", Heading: "出典", Blocks: c.cites})
	}
	summary.Blocks = nil // filled once the cross-references have their texts
}

// fillSummaries writes every page's generated 概要.
func (b *texBook) fillSummaries() {
	for _, p := range b.pages {
		for _, s := range p.Secs {
			if s.Role == "summary" && len(s.Blocks) == 0 {
				h := ""
				if src := b.sumSrc[p]; src != "" {
					if t := SummaryText(PlainText(p.resolve(src))); t != "" {
						h = Esc(t)
					}
				}
				if h == "" {
					h = summaryFrom(p, p.Title)
				}
				s.Blocks = []*Block{{Kind: "p", HTML: P(h), Src: "（generated）", File: p.File}}
			}
		}
	}
}

func (b *texBook) convertOverview(ch *texChapter, p *Page) {
	c := b.newConv(ch, p)
	c.skipLbl[ch.label] = true
	summary := &Sec{ID: "summary", Role: "summary", Heading: "概要"}
	p.Secs = append(p.Secs, summary)
	// 要点 from the chapter's keypoints
	c.cur, c.termSec = &Sec{ID: "checkpoints"}, nil
	var kps []string
	for _, k := range ch.keypts {
		kps = append(kps, strings.TrimSpace(c.inlineFlat(k)))
	}
	points := kps
	if len(points) < 3 || len(points) > 6 {
		var sents []string
		for _, k := range kps {
			sents = append(sents, Sentences(PlainText(p.resolve(k)))...)
		}
		switch {
		case len(points) > 6:
			points = points[:6]
		case len(sents) >= 3 && len(sents) <= 6:
			points = nil
			for _, s := range sents {
				points = append(points, Esc(s))
			}
		case len(sents) > 6 && len(kps) > 0:
			points = nil
			for _, s := range sents[:6] {
				points = append(points, Esc(s))
			}
		default:
			points = nil
		}
	}
	if len(points) >= 3 {
		cp := &Sec{ID: "checkpoints", Role: "checkpoints", Heading: "要点"}
		for _, pt := range points {
			cp.Blocks = append(cp.Blocks, &Block{Kind: "li", HTML: "<li>" + pt + "</li>", Src: PlainText(pt), File: ch.file})
		}
		p.Secs = append(p.Secs, cp)
	}
	if ch.info != nil {
		info := p.NewSec("lesson-info", "part", map[bool]string{true: "講義情報", false: "Lesson information"}[b.lang == "ja"], ch.info.line)
		c.cur, c.termSec = info, info
		info.Blocks = append(info.Blocks, &Block{Kind: "dl", HTML: c.lessonInfo(ch.info), Src: strings.Join(ch.info.raw, ""), File: ch.file, Line: ch.info.line})
		p.Secs = append(p.Secs, info)
	}
	if hasContent(ch.intro) {
		sec := p.NewSec("intro", "part", "導入", 0)
		c.into(sec, ch.intro)
		if len(sec.Blocks) > 0 {
			p.Secs = append(p.Secs, sec)
		}
	}
	if len(ch.secs) > 0 {
		list := p.NewSec("sections", "part", map[bool]string{true: "節", false: "Sections"}[b.lang == "ja"], 0)
		var ul strings.Builder
		ul.WriteString("<ol>")
		for _, s := range ch.secs {
			ul.WriteString("<li>" + p.AddLink(&Link{Target: "page:" + s.page.Key, Text: Esc(s.titleP), File: ch.file}) + "</li>")
		}
		ul.WriteString("</ol>")
		list.Blocks = []*Block{{Kind: "list", HTML: ul.String(), Src: "sections", File: ch.file}}
		p.Secs = append(p.Secs, list)
	}
	if len(points) < 3 && len(kps) > 0 {
		sum := p.NewSec("chapter-summary", "part", map[bool]string{true: "章のまとめ", false: "Chapter summary"}[b.lang == "ja"], 0)
		for _, k := range kps {
			sum.Blocks = append(sum.Blocks, &Block{Kind: "aside", HTML: `<aside data-kind="note">` + P(k) + `</aside>`, Src: PlainText(k), File: ch.file})
		}
		p.Secs = append(p.Secs, sum)
	}
	if src := b.overviewSummary(ch, p, kps); src != "" {
		if b.sumSrc == nil {
			b.sumSrc = map[*Page]string{}
		}
		b.sumSrc[p] = src
	}
	c.finish(summary)
}

// overviewSummary is the source of a chapter's 概要: the topics from the lesson
// keywords, then the chapter's summary keypoint (else its last one).
func (b *texBook) overviewSummary(ch *texChapter, p *Page, kps []string) string {
	var out string
	if s := p.Find("lesson-info"); s != nil && len(s.Blocks) > 0 {
		if kws := keywordsOf(s.Blocks[0].HTML); len(kws) > 0 {
			more := len(kws) > 5
			if more {
				kws = kws[:5]
			}
			if b.lang == "ja" {
				list := strings.Join(kws, "，")
				if more {
					list += "など"
				} else if r, _ := utf8.DecodeLastRuneInString(list); r < 128 {
					list += " "
				}
				out = Esc("この章では，" + list + "を扱う．")
			} else {
				list := strings.Join(kws, ", ")
				if more {
					list += " and more"
				}
				out = Esc("This chapter covers " + list + ". ")
			}
		}
	}
	if len(kps) > 0 {
		k := kps[len(kps)-1]
		for i, sum := range ch.kpSum {
			if sum && i < len(kps) {
				k = kps[i]
				break
			}
		}
		out += k
	}
	return out
}

// keywordsOf reads the keywords out of a rendered lesson-info dl.
func keywordsOf(dl string) []string {
	for _, dt := range []string{"<dt>キーワード</dt><dd>", "<dt>Keywords</dt><dd>"} {
		_, rest, ok := strings.Cut(dl, dt)
		if !ok {
			continue
		}
		dd, _, _ := strings.Cut(rest, "</dd>")
		var out []string
		for _, k := range strings.FieldsFunc(PlainText(dd), func(r rune) bool { return r == '，' || r == '、' || r == ',' }) {
			if k = strings.TrimSpace(k); k != "" {
				out = append(out, k)
			}
		}
		return out
	}
	return nil
}

// lessonInfo renders \lessoninfo{video=…, sources=…, textbook=…, keywords=…} as a dl.
func (c *texConv) lessonInfo(n *tnode) string {
	names := map[string]string{"video": "講義動画", "sources": "資料", "textbook": "教科書", "keywords": "キーワード"}
	if c.b.lang == "en" {
		names = map[string]string{"video": "Lecture", "sources": "Sources", "textbook": "Textbook", "keywords": "Keywords"}
	}
	var b strings.Builder
	b.WriteString("<dl>")
	for _, kv := range splitKeyVals(n.raw[0]) {
		label, ok := names[kv[0]]
		if !ok || strings.TrimSpace(kv[1]) == "" {
			continue
		}
		b.WriteString("<dt>" + Esc(label) + "</dt><dd>" + strings.TrimSpace(c.inline(parseTeX(kv[1]))) + "</dd>")
	}
	b.WriteString("</dl>")
	if b.Len() == len("<dl></dl>") {
		return P(Esc("（講義情報なし）"))
	}
	return b.String()
}

// splitKeyVals splits key=value pairs at top-level commas, unwrapping braced values.
func splitKeyVals(s string) [][2]string {
	var out [][2]string
	depth, start := 0, 0
	add := func(part string) {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return
		}
		v = strings.TrimSpace(v)
		if strings.HasPrefix(v, "{") && strings.HasSuffix(v, "}") {
			v = v[1 : len(v)-1]
		}
		out = append(out, [2]string{strings.TrimSpace(k), v})
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '{':
			depth++
		case '}':
			depth--
		case ',':
			if depth == 0 {
				add(s[start:i])
				start = i + 1
			}
		}
	}
	add(s[start:])
	return out
}

// --- blocks

func (c *texConv) emit(b *Block) {
	c.cur.Blocks = append(c.cur.Blocks, b)
}

func (c *texConv) flushPara() {
	h := strings.TrimSpace(c.para.String())
	c.para.Reset()
	if h != "" && strings.TrimSpace(PlainText(h)) != "" || strings.Contains(h, "<span") || strings.Contains(h, "<a ") {
		c.emit(&Block{Kind: "p", HTML: P(h), Src: PlainText(h), File: c.file, Line: c.paraLine})
	}
	c.flushPending()
}

func (c *texConv) flushPending() {
	if c.para.Len() > 0 && strings.TrimSpace(c.para.String()) != "" {
		return // still inside a paragraph
	}
	for _, b := range c.pending {
		c.emit(b)
	}
	c.pending = nil
}

func (c *texConv) addPara(h string, line int) {
	if c.para.Len() == 0 || strings.TrimSpace(c.para.String()) == "" {
		c.paraLine = line
	}
	c.para.WriteString(h)
}

func (c *texConv) blocks(ns []*tnode) {
	for _, n := range ns {
		switch n.kind {
		case tPar:
			c.flushPara()
		case tText:
			c.addPara(texText(n.text), n.line)
		case tAmp:
			c.addPara(" ", n.line)
		case tMath:
			if n.display {
				c.flushPara()
				c.emit(c.mathBlock(n))
				c.flushPending()
			} else {
				c.addPara(c.math(n.text, n.line), n.line)
			}
		case tGroup:
			if containsBlockEnv(n.kids) {
				c.blocks(n.kids)
			} else {
				c.addPara(c.inline(n.kids), n.line)
			}
		case tCmd:
			c.blockCmd(n)
		case tEnv:
			c.flushPara()
			c.env(n)
			c.flushPending()
		}
	}
}

func containsBlockEnv(ns []*tnode) bool {
	for _, n := range ns {
		if n.kind == tEnv || n.kind == tPar || n.kind == tMath && n.display {
			return true
		}
	}
	return false
}

func (c *texConv) blockCmd(n *tnode) {
	switch n.name {
	case "par":
		c.flushPara()
	case "paragraph", "subsubsection":
		c.flushPara()
		c.emit(&Block{Kind: "p", HTML: P("<strong>" + c.inline(n.args[0]) + "</strong>"), Src: rawText(n.args[0]), File: c.file, Line: n.line})
		if n.name == "subsubsection" {
			c.note(n.line, "subsubsection-flattened", "as a bold paragraph")
		}
	case "input", "include":
		c.note(n.line, "input-ignored", rawText(n.args[0]))
	case "item":
		c.note(n.line, "stray-item", "")
	default:
		c.addPara(c.inlineCmd(n), n.line)
	}
}

func (c *texConv) env(n *tnode) {
	switch n.name {
	case "itemize", "enumerate", "description":
		var hoisted []*Block
		h := c.list(n, &hoisted)
		c.emit(&Block{Kind: "list", HTML: h, Src: rawText(n.kids), File: c.file, Line: n.line})
		for _, b := range hoisted {
			c.emit(b)
		}
	case "definition":
		c.definition(n)
	case "example":
		c.example(n)
	case "keypoint":
		title := keypointTitle(c.b.lang, n)
		html := c.aside("note", n.kids, title)
		c.emit(&Block{Kind: "aside", HTML: html, Src: rawText(n.kids), File: c.file, Line: n.line})
		sum := summaryKeypoint(n)
		c.ch.keypts = append(c.ch.keypts, n.kids)
		c.ch.kpSum = append(c.ch.kpSum, sum)
		// the section's own first keypoint feeds its 概要 (the title prefix cut off)
		if c.page != c.ch.page && !sum && c.b.sumSrc[c.page] == "" {
			if c.b.sumSrc == nil {
				c.b.sumSrc = map[*Page]string{}
			}
			inner := strings.TrimSuffix(strings.TrimPrefix(html, `<aside data-kind="note">`), `</aside>`)
			c.b.sumSrc[c.page] = strings.TrimPrefix(inner, "<p><strong>"+title+"</strong>　")
		}
	case "note", "quote", "quotation":
		title := ""
		if n.name == "note" {
			title = map[bool]string{true: "注", false: "Note"}[c.b.lang == "ja"]
			if len(n.opts) > 0 && n.opts[0] != nil {
				title += "（" + c.inline(n.opts[0]) + "）"
			}
		}
		c.emit(&Block{Kind: "aside", HTML: c.aside("note", n.kids, title), Src: rawText(n.kids), File: c.file, Line: n.line})
	case "figure", "figure*", "marginfigure":
		c.figure(n)
	case "table", "table*", "margintable":
		c.table(n)
	case "tabular", "tabular*", "tabularx":
		c.emit(&Block{Kind: "table", HTML: c.tabular(n, ""), Src: rawText(n.kids), File: c.file, Line: n.line})
	case "lstlisting", "verbatim":
		c.listing(n)
	case "center", "minipage", "flushleft", "flushright", "small":
		c.blocks(n.kids)
	case "tikzpicture":
		c.note(n.line, "tikz-inline", "an inline tikzpicture is not compiled")
	case "algorithm", "algorithmic":
		c.note(n.line, "algorithm-as-code", "")
		c.emit(&Block{Kind: "pre", HTML: Pre(rawText(n.kids)), Src: rawText(n.kids), File: c.file, Line: n.line})
	default:
		c.note(n.line, "env-unknown", n.name)
		c.blocks(n.kids)
		c.flushPara()
	}
}

// summaryKeypoint tells a keypoint titled as the chapter's summary (まとめ, Summary).
func summaryKeypoint(n *tnode) bool {
	if len(n.opts) == 0 || n.opts[0] == nil {
		return false
	}
	t := strings.ToLower(rawText(n.opts[0]))
	return strings.Contains(t, "まとめ") || strings.Contains(t, "summary")
}

func keypointTitle(lang string, n *tnode) string {
	t := map[bool]string{true: "要点", false: "Key point"}[lang == "ja"]
	if len(n.opts) > 0 && n.opts[0] != nil {
		t += " — " + rawText(n.opts[0])
	}
	return Esc(t)
}

// aside renders a callout of paragraphs and lists; other blocks become text.
func (c *texConv) aside(kind string, ns []*tnode, title string) string {
	var b strings.Builder
	b.WriteString(`<aside data-kind="` + kind + `">`)
	var para strings.Builder
	first := true
	flush := func() {
		h := strings.TrimSpace(para.String())
		para.Reset()
		if h == "" && !(first && title != "") {
			return
		}
		if first && title != "" {
			h = "<strong>" + title + "</strong>　" + h
		}
		first = false
		b.WriteString(P(h))
	}
	for _, n := range ns {
		switch {
		case n.kind == tPar:
			flush()
		case n.kind == tEnv && (n.name == "itemize" || n.name == "enumerate" || n.name == "description"):
			flush()
			var hoisted []*Block
			b.WriteString(c.list(n, &hoisted))
			if len(hoisted) > 0 {
				c.note(n.line, "callout-block-dropped", "a block inside a list inside a callout")
			}
		case n.kind == tMath && n.display:
			para.WriteString(" " + c.math(n.text, n.line) + " ")
		case n.kind == tEnv:
			c.note(n.line, "callout-env-text", n.name+" inside a callout kept as text")
			para.WriteString(Esc(strings.TrimSpace(rawText(n.kids))))
		default:
			para.WriteString(c.inline([]*tnode{n}))
		}
	}
	flush()
	b.WriteString(`</aside>`)
	return b.String()
}

// definition: a nested part with the defined terms as its items, or a dl when nesting
// is no longer possible.
func (c *texConv) definition(n *tnode) {
	title := ""
	if len(n.opts) > 0 && n.opts[0] != nil {
		title = c.inline(n.opts[0])
	}
	label := firstLabel(n.kids)
	if c.depth >= 1 {
		dt := title
		if dt == "" {
			dt = "定義"
		}
		saveTerm := c.termSec
		html := "<dl><dt>" + dt + "</dt><dd>" + c.itemContent(n.kids, nil) + "</dd></dl>"
		c.termSec = saveTerm
		c.emit(&Block{Kind: "dl", HTML: html, Src: rawText(n.kids), File: c.file, Line: n.line})
		if label != "" {
			c.b.registerLabel(label, &labelTarget{page: c.page, sec: c.cur.ID, kind: "def", text: orText(title, "定義"), title: PlainText(title)})
		}
		return
	}
	id := "def-" + Hash(rawText(n.kids), 6)
	if t := firstTerm(n.kids); t != nil {
		gloss := ""
		if len(t.opts) > 1 && t.opts[1] != nil {
			gloss = rawText(t.opts[1])
		}
		id = clipID("def-"+c.b.termItem(rawText(t.args[0]), gloss), 48)
	}
	if label != "" {
		if l := labelSlug(label, c.ch.num); l != "" {
			id = clipID("def-"+l, 48)
		}
	} else if t := Slug(PlainText(title)); t != "" && asciiOr(PlainText(title), "") != "" {
		id = clipID("def-"+t, 48)
	}
	h := title
	if PlainText(h) == "" {
		h = map[bool]string{true: "定義", false: "Definition"}[c.b.lang == "ja"]
	}
	sub := c.page.NewSec(id, "part", h, n.line)
	c.nested(sub, n.kids)
	if label != "" {
		c.b.registerLabel(label, &labelTarget{page: c.page, sec: sub.ID, kind: "def", text: orText(title, "定義"), title: PlainText(title)})
	}
}

func firstTerm(ns []*tnode) *tnode {
	for _, n := range ns {
		if n.kind == tCmd && n.name == "term" && !n.star && len(n.args) > 0 {
			return n
		}
		if f := firstTerm(n.kids); f != nil {
			return f
		}
		for _, a := range n.args {
			if f := firstTerm(a); f != nil {
				return f
			}
		}
	}
	return nil
}

func orText(h, alt string) string {
	if strings.TrimSpace(PlainText(h)) == "" {
		return Esc(alt)
	}
	return h
}

func (c *texConv) example(n *tnode) {
	label := firstLabel(n.kids)
	title := ""
	if len(n.opts) > 0 && n.opts[0] != nil {
		title = c.inline(n.opts[0])
	}
	if c.depth >= 1 {
		c.emit(&Block{Kind: "p", HTML: P("<strong>" + map[bool]string{true: "例", false: "Example"}[c.b.lang == "ja"] + "</strong>　" + title),
			Src: "example", File: c.file, Line: n.line})
		c.blocks(n.kids)
		c.flushPara()
		if label != "" {
			c.b.registerLabel(label, &labelTarget{page: c.page, sec: c.cur.ID, kind: "ex", text: Esc("例"), title: "例"})
		}
		c.note(n.line, "example-flattened", "an example inside a nested section")
		return
	}
	id := "ex-" + Hash(rawText(n.kids), 6)
	if label != "" {
		if l := labelSlug(label, c.ch.num); l != "" {
			id = clipID("ex-"+l, 48)
		}
	}
	sub := c.page.NewSec(id, "example", "例", n.line)
	if title != "" {
		sub.Blocks = append(sub.Blocks, &Block{Kind: "p", HTML: P("<strong>" + title + "</strong>"), Src: "title", File: c.file, Line: n.line})
	}
	c.nested(sub, n.kids)
	if label != "" {
		txt := "例"
		if title != "" {
			txt = "例（" + PlainText(title) + "）"
		}
		c.b.registerLabel(label, &labelTarget{page: c.page, sec: sub.ID, kind: "ex", text: Esc(txt), title: txt})
	}
}

// nested converts a body into a section nested at this point of the current part.
func (c *texConv) nested(sub *Sec, ns []*tnode) {
	parent, saveTerm, savePending := c.cur, c.termSec, c.pending
	c.pending = nil
	parent.Blocks = append(parent.Blocks, &Block{Kind: "sec", Sub: sub, File: c.file, Line: sub.Line})
	c.cur, c.termSec, c.depth = sub, sub, 1
	c.blocks(ns)
	c.flushPara()
	c.flushPending()
	if len(sub.Blocks) == 0 {
		sub.Blocks = append(sub.Blocks, &Block{Kind: "p", HTML: P(Esc("（空）")), Src: "", File: c.file})
	}
	c.cur, c.termSec, c.depth, c.pending = parent, saveTerm, 0, savePending
}

func firstLabel(ns []*tnode) string {
	for _, n := range ns {
		if n.kind == tCmd && n.name == "label" {
			return strings.TrimSpace(rawText(n.args[0]))
		}
		if n.kind == tGroup {
			if l := firstLabel(n.kids); l != "" {
				return l
			}
		}
	}
	return ""
}

// --- lists

func (c *texConv) list(n *tnode, hoisted *[]*Block) string {
	tag := "ul"
	switch n.name {
	case "enumerate":
		tag = "ol"
	case "description":
		tag = "dl"
	}
	_, parts, heads := splitTop(n.kids, func(x *tnode) bool { return x.kind == tCmd && x.name == "item" })
	var b strings.Builder
	b.WriteString("<" + tag + ">")
	for i, part := range parts {
		label := ""
		if len(heads[i].opts) > 0 && heads[i].opts[0] != nil {
			label = c.inline(heads[i].opts[0])
		}
		if tag == "dl" {
			if strings.TrimSpace(PlainText(label)) == "" {
				label = "—"
			}
			b.WriteString("<dt>" + label + "</dt><dd>" + c.itemContent(part, hoisted) + "</dd>")
			continue
		}
		b.WriteString("<li>")
		if label != "" {
			b.WriteString("<strong>" + label + "</strong> ")
		}
		b.WriteString(c.itemContent(part, hoisted) + "</li>")
	}
	if len(parts) == 0 {
		if tag == "dl" {
			b.WriteString("<dt>—</dt><dd>—</dd>")
		} else {
			b.WriteString("<li>" + Esc(strings.TrimSpace(rawText(n.kids))) + "</li>")
		}
	}
	b.WriteString("</" + tag + ">")
	return b.String()
}

// itemContent renders an item body: inline text, paragraphs, nested lists and display
// math; other blocks are hoisted after the list.
func (c *texConv) itemContent(ns []*tnode, hoisted *[]*Block) string {
	var chunks []string
	var para strings.Builder
	flush := func() {
		if h := strings.TrimSpace(para.String()); h != "" {
			chunks = append(chunks, "p:"+h)
		}
		para.Reset()
	}
	for _, n := range ns {
		switch {
		case n.kind == tPar:
			flush()
		case n.kind == tEnv && (n.name == "itemize" || n.name == "enumerate" || n.name == "description"):
			flush()
			chunks = append(chunks, "b:"+c.list(n, hoisted))
		case n.kind == tMath && n.display:
			flush()
			chunks = append(chunks, "b:"+c.mathDiv(n))
		case n.kind == tEnv:
			flush()
			if hoisted == nil {
				chunks = append(chunks, "p:"+Esc(strings.TrimSpace(rawText(n.kids))))
				c.note(n.line, "block-in-definition-text", n.name)
				continue
			}
			c.note(n.line, "list-block-hoisted", n.name+" inside a list item moved after the list")
			para.WriteString(Esc(map[bool]string{true: "（リストの後に掲載）", false: " (shown after the list)"}[c.b.lang == "ja"]))
			save := c.cur.Blocks
			c.cur.Blocks = nil
			c.env(n)
			*hoisted = append(*hoisted, c.cur.Blocks...)
			c.cur.Blocks = save
		default:
			para.WriteString(c.inline([]*tnode{n}))
		}
	}
	flush()
	paras := 0
	for _, ch := range chunks {
		if strings.HasPrefix(ch, "p:") {
			paras++
		}
	}
	var b strings.Builder
	for _, ch := range chunks {
		if strings.HasPrefix(ch, "p:") {
			if paras > 1 || len(chunks) > 1 && b.Len() > 0 {
				b.WriteString(P(ch[2:]))
			} else {
				b.WriteString(ch[2:])
			}
		} else {
			b.WriteString(ch[2:])
		}
	}
	return b.String()
}

// --- math

var (
	labelInMath = regexp.MustCompile(`\\label\{([^}]*)\}`)
	noNumber    = regexp.MustCompile(`\\(nonumber|notag)\b`)
)

func (c *texConv) prepMath(tex string, line int) string {
	for _, m := range labelInMath.FindAllStringSubmatch(tex, -1) {
		if !c.skipLbl[m[1]] {
			c.b.registerLabel(m[1], &labelTarget{page: c.page, sec: c.cur.ID, kind: "eq", text: Esc(map[bool]string{true: "式", false: "equation"}[c.b.lang == "ja"]), title: "式"})
		}
	}
	tex = labelInMath.ReplaceAllString(tex, "")
	tex = noNumber.ReplaceAllString(tex, "")
	tex = c.expandMacros(tex)
	tex = c.siInMath(tex)
	return strings.TrimSpace(strings.Join(strings.Fields(tex), " "))
}

func (c *texConv) math(tex string, line int) string {
	t := c.prepMath(tex, line)
	if t == "" {
		return ""
	}
	if !TexBalanced(t) {
		c.note(line, "math-braces", "unbalanced braces kept as code: "+t)
		return "<code>" + Esc("$"+t+"$") + "</code>"
	}
	return MathInline(t)
}

func (c *texConv) mathDiv(n *tnode) string {
	t := c.prepMath(n.text, n.line)
	switch n.name {
	case "align", "align*", "multline", "multline*":
		t = `\begin{aligned}` + t + `\end{aligned}`
	case "gather", "gather*":
		t = `\begin{gathered}` + t + `\end{gathered}`
	}
	if t == "" || !TexBalanced(t) {
		c.note(n.line, "math-braces", "display math kept as code")
		return Pre(t)
	}
	return MathBlock(t)
}

func (c *texConv) mathBlock(n *tnode) *Block {
	h := c.mathDiv(n)
	kind := "math"
	if strings.HasPrefix(h, "<pre>") {
		kind = "pre"
	}
	return &Block{Kind: kind, HTML: h, Src: n.text, File: c.file, Line: n.line}
}

// expandMacros replaces the chapter's \newcommand macros (up to 9 arguments).
func (c *texConv) expandMacros(tex string) string {
	if len(c.ch.macros) == 0 {
		return tex
	}
	for round := 0; round < 4; round++ {
		changed := false
		for name, m := range c.ch.macros {
			re := regexp.MustCompile(`\\` + name + `([^A-Za-z@]|$)`)
			for {
				loc := re.FindStringIndex(tex)
				if loc == nil {
					break
				}
				end := loc[0] + 1 + len(name)
				args := []string{}
				j := end
				for k := 0; k < m.n; k++ {
					for j < len(tex) && tex[j] == ' ' {
						j++
					}
					if j < len(tex) && tex[j] == '{' {
						d, s := 1, j+1
						j++
						for j < len(tex) && d > 0 {
							if tex[j] == '{' {
								d++
							} else if tex[j] == '}' {
								d--
							}
							j++
						}
						args = append(args, tex[s:j-1])
					} else if j < len(tex) {
						args = append(args, tex[j:j+1])
						j++
					}
				}
				body := m.body
				for k, a := range args {
					body = strings.ReplaceAll(body, fmt.Sprintf("#%d", k+1), a)
				}
				tex = tex[:loc[0]] + "{" + body + "}" + tex[j:]
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	return tex
}

// --- tables

func (c *texConv) table(n *tnode) {
	caption, label, tab := c.floatParts(n)
	if tab == nil {
		c.note(n.line, "table-without-tabular", "")
		c.blocks(n.kids)
		return
	}
	c.emit(&Block{Kind: "table", HTML: c.tabular(tab, caption), Src: rawText(tab.kids), File: c.file, Line: n.line})
	if label != "" {
		txt := map[bool]string{true: "表", false: "table"}[c.b.lang == "ja"]
		if pc := PlainText(caption); pc != "" {
			txt += "（" + refCaption(pc) + "）"
		}
		c.b.registerLabel(label, &labelTarget{page: c.page, sec: c.cur.ID, kind: "tab", text: Esc(txt), title: txt})
	}
}

func clipRunes(s string, n int) string {
	rs := []rune(s)
	if len(rs) > n {
		return string(rs[:n]) + "…"
	}
	return s
}

// floatParts finds the caption, label, tabular and figure input of a float.
func (c *texConv) floatParts(n *tnode) (caption, label string, tab *tnode) {
	var walk func(ns []*tnode)
	walk = func(ns []*tnode) {
		for _, x := range ns {
			switch {
			case x.kind == tCmd && x.name == "caption" && caption == "":
				caption = strings.TrimSpace(c.inline(x.args[0]))
			case x.kind == tCmd && x.name == "label" && label == "":
				label = strings.TrimSpace(rawText(x.args[0]))
			case x.kind == tEnv && strings.HasPrefix(x.name, "tabular") && tab == nil:
				tab = x
			case x.kind == tEnv || x.kind == tGroup:
				walk(x.kids)
			case x.kind == tCmd:
				for _, a := range x.args {
					walk(a)
				}
			}
		}
	}
	walk(n.kids)
	return
}

func (c *texConv) tabular(n *tnode, caption string) string {
	var rows [][]*tnode
	var cur []*tnode
	headerEnd := -1
	sawTop := false
	for _, x := range n.kids {
		if x.kind == tCmd {
			switch x.name {
			case `\`, "tabularnewline":
				rows = append(rows, cur)
				cur = nil
				continue
			case "toprule":
				sawTop = true
				continue
			case "midrule", "hline":
				if headerEnd < 0 && len(rows) > 0 && (sawTop || x.name == "hline") {
					headerEnd = len(rows)
				}
				sawTop = true
				continue
			case "bottomrule", "cmidrule", "addlinespace", "cline":
				continue
			}
		}
		cur = append(cur, x)
	}
	if hasContent(cur) {
		rows = append(rows, cur)
	}
	var cells [][]string
	ragged := false
	for _, r := range rows {
		if !hasContent(r) {
			continue
		}
		_, parts, _ := splitTop(append([]*tnode{{kind: tAmp}}, r...), func(x *tnode) bool { return x.kind == tAmp })
		var row []string
		for _, p := range parts {
			if mc := multicolumn(p); mc != nil {
				span := 1
				fmt.Sscanf(strings.TrimSpace(rawText(mc.args[0])), "%d", &span)
				row = append(row, strings.TrimSpace(c.inline(mc.args[2])))
				for k := 1; k < span; k++ {
					row = append(row, "")
				}
				c.note(mc.line, "table-multicolumn", fmt.Sprintf("a cell spanning %d columns split into empty cells", span))
				continue
			}
			row = append(row, strings.TrimSpace(c.inline(p)))
		}
		cells = append(cells, row)
	}
	if Ragged(cells) {
		ragged = true
	}
	if ragged {
		c.note(n.line, "table-ragged", "rows padded to the widest row")
	}
	var head, body [][]string
	if headerEnd > 0 && headerEnd <= len(cells) {
		head, body = cells[:headerEnd], cells[headerEnd:]
	} else {
		body = cells
	}
	h := Table(caption, head, body)
	if h == "" {
		return P(Esc("（空の表）"))
	}
	return h
}

func multicolumn(ns []*tnode) *tnode {
	for _, n := range ns {
		if n.kind == tCmd && (n.name == "multicolumn" || n.name == "multirow") {
			return n
		}
		if n.kind == tText && strings.TrimSpace(n.text) != "" {
			return nil
		}
	}
	return nil
}

// --- code listings

var lstOptRe = regexp.MustCompile(`(?s)(language|caption|label)\s*=\s*(\{(?:[^{}]|\{[^{}]*\})*\}|[^,]*)`)

func (c *texConv) listing(n *tnode) {
	opts := ""
	if len(n.rawOpts) > 0 {
		opts = n.rawOpts[0]
	}
	var lang, caption, label string
	for _, m := range lstOptRe.FindAllStringSubmatch(opts, -1) {
		v := strings.TrimSpace(m[2])
		if strings.HasPrefix(v, "{") && strings.HasSuffix(v, "}") {
			v = v[1 : len(v)-1]
		}
		switch m[1] {
		case "language":
			lang = v
		case "caption":
			caption = c.inline(parseTeX(v))
		case "label":
			label = v
		}
	}
	code := dedentBlock(n.text)
	if caption != "" {
		c.emit(&Block{Kind: "p", HTML: P("<strong>" + map[bool]string{true: "コード", false: "Listing"}[c.b.lang == "ja"] + "</strong>　" + caption),
			Src: opts, File: c.file, Line: n.line})
	}
	dl := CodeLang(lang)
	c.emit(&Block{Kind: "pre", HTML: PreLang(code, dl), Src: code, File: c.file, Line: n.line})
	if lang != "" && dl == "" {
		c.note(n.line, "code-language", lang+" is not a language name data-lang accepts")
	}
	if label != "" {
		c.b.registerLabel(label, &labelTarget{page: c.page, sec: c.cur.ID, kind: "lst", text: Esc(map[bool]string{true: "コード", false: "listing"}[c.b.lang == "ja"]), title: "コード"})
	}
}

func dedentBlock(s string) string {
	s = strings.Trim(s, "\n")
	lines := strings.Split(s, "\n")
	minInd := 1 << 30
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		minInd = min(minInd, indentOf(l))
	}
	if minInd == 1<<30 {
		minInd = 0
	}
	for i, l := range lines {
		lines[i] = strings.TrimRight(dedent(l, minInd), " \t")
	}
	return strings.Join(lines, "\n")
}

// --- inline

func texText(s string) string {
	s = strings.NewReplacer("---", "—", "--", "–", "``", "“", "''", "”").Replace(s)
	return Esc(s)
}

func (c *texConv) inline(ns []*tnode) string {
	var b strings.Builder
	for _, n := range ns {
		switch n.kind {
		case tText:
			b.WriteString(texText(n.text))
		case tMath:
			b.WriteString(c.math(n.text, n.line))
		case tGroup:
			b.WriteString(c.inline(n.kids))
		case tCmd:
			b.WriteString(c.inlineCmd(n))
		case tEnv:
			if mathEnvs[n.name] {
				b.WriteString(c.math(n.text, n.line))
			} else {
				c.note(n.line, "env-inline", n.name+" inside running text kept as its text")
				b.WriteString(c.inline(n.kids))
			}
		case tPar, tAmp:
			b.WriteString(" ")
		}
	}
	return b.String()
}

// inlineFlat is inline with paragraph breaks as spaces (keypoints).
func (c *texConv) inlineFlat(ns []*tnode) string {
	saveP := c.pending
	h := c.inline(ns)
	c.pending = saveP
	return h
}

func (c *texConv) wrap(tag string, ns []*tnode) string {
	flag := &c.inStrong
	if tag == "em" {
		flag = &c.inEm
	}
	if *flag || c.inLink && tag == "a" {
		return c.inline(ns)
	}
	*flag = true
	h := c.inline(ns)
	*flag = false
	if strings.TrimSpace(h) == "" {
		return h
	}
	return "<" + tag + ">" + h + "</" + tag + ">"
}

var silent = map[string]bool{"centering": true, "small": true, "footnotesize": true, "scriptsize": true, "tiny": true, "large": true,
	"Large": true, "LARGE": true, "normalsize": true, "raggedright": true, "raggedleft": true, "noindent": true, "indent": true,
	"allowbreak": true, "leavevmode": true, "medskip": true, "bigskip": true, "smallskip": true, "clearpage": true, "newpage": true,
	"pagebreak": true, "linebreak": true, "nolinebreak": true, "needspace": true, "Needspace": true, "setlength": true, "hspace": true,
	"vspace": true, "addlinespace": true, "toprule": true, "midrule": true, "bottomrule": true, "hline": true, "cmidrule": true,
	"arraybackslash": true, "relax": true, "sffamily": true, "ttfamily": true, "bfseries": true, "itshape": true, "rmfamily": true,
	"normalfont": true, "color": true, "inhibitglue": true, "protect": true, "nobreak": true, "hfill": true, "vfill": true,
	"null": true, "strut": true, "emergencystretch": true, "frenchspacing": true, "phantom": true, "hphantom": true, "vphantom": true,
	"index": true, "includegraphics": true, "-": true, "/": true, "@": true, "tabcolsep": true,
	"baselineskip": true, "linewidth": true, "textwidth": true, "mdseries": true, "upshape": true, "displaystyle": true,
	"definecolor": true, "colorlet": true, "documentclass": true, "usepackage": true, "addbibresource": true, "subfile": true,
	"newcommand": true, "renewcommand": true, "providecommand": true, "DeclareMathOperator": true, "footnotetext": false,
	"selectfont": true, "fontsize": true, "the": true}

var symbols = map[string]string{"&": "&amp;", "%": "%", "$": "$", "#": "#", "_": "_", "{": "{", "}": "}", ",": " ", " ": " ", ";": " ",
	":": " ", "!": "", "ldots": "…", "dots": "…", "cdots": "⋯", "LaTeX": "LaTeX", "TeX": "TeX", "textasciitilde": "~",
	"textbackslash": `\`, "S": "§", "P": "¶", "copyright": "©", "textregistered": "®", "dag": "†", "ddag": "‡", "textendash": "–",
	"textemdash": "—", "textbullet": "•", "quad": " ", "qquad": " ", "enspace": " ", "enskip": " ", "thinspace": " ", "newline": " ",
	`\`: " ", "textless": "&lt;", "textgreater": "&gt;", "textbar": "|", "textasciicircum": "^", "today": "", "textdegree": "°",
	"times": "×", "to": "→", "textquotesingle": "'", "slash": "/", "ss": "ß", "o": "ø", "ae": "æ", "'": "", "`": "", "^": "",
	"\"": "", "~": "", "=": "", ".": "", "u": "", "v": "", "H": "", "c": "", "item": "", "par": " "}

func (c *texConv) arg(n *tnode, i int) []*tnode {
	if i < len(n.args) {
		return n.args[i]
	}
	return nil
}

func (c *texConv) inlineCmd(n *tnode) string {
	if s, ok := symbols[n.name]; ok && len(n.args) == 0 {
		return s
	}
	if silent[n.name] {
		return ""
	}
	switch n.name {
	case "emph", "textit", "textsl":
		return c.wrap("em", c.arg(n, 0))
	case "textbf":
		return c.wrap("strong", c.arg(n, 0))
	case "texttt":
		t := PlainText(c.inline(c.arg(n, 0)))
		if t == "" {
			return ""
		}
		return "<code>" + Esc(strings.NewReplacer("–", "--", "—", "---", "“", "``", "”", "''").Replace(t)) + "</code>"
	case "textsf", "textrm", "textup", "textmd", "textnormal", "textsc", "mbox", "text", "underline", "uline", "fbox", "hyperref", "textcolor",
		"colorbox", "makebox", "parbox", "raisebox", "scalebox", "resizebox":
		return c.inline(c.arg(n, len(n.args)-1))
	case "enquote":
		if c.b.lang == "ja" {
			return "「" + c.inline(c.arg(n, 0)) + "」"
		}
		return "“" + c.inline(c.arg(n, 0)) + "”"
	case "term":
		return c.term(n)
	case "label":
		l := strings.TrimSpace(rawText(c.arg(n, 0)))
		if !c.skipLbl[l] {
			c.b.registerLabel(l, &labelTarget{page: c.page, sec: c.cur.ID, kind: "other", text: c.cur.Heading, title: PlainText(c.cur.Heading)})
		}
		return ""
	case "cref", "Cref", "ref", "eqref", "labelcref", "autoref", "nameref":
		return c.cref(n)
	case "cite":
		return c.cite(strings.Split(rawText(c.arg(n, 0)), ","), n.line)
	case "url":
		u := strings.TrimSpace(rawText(c.arg(n, 0)))
		return c.urlCite(u, Esc(ShortURL(u)), n.line)
	case "href":
		u := strings.TrimSpace(rawText(c.arg(n, 0)))
		return c.urlCite(u, c.inline(c.arg(n, 1)), n.line)
	case "footnote", "sidenote", "margin", "marginnote", "footnotetext":
		c.pending = append(c.pending, &Block{Kind: "aside", HTML: c.aside("note", c.arg(n, 0), ""), Src: rawText(c.arg(n, 0)), File: c.file, Line: n.line})
		return ""
	case "tip":
		c.pending = append(c.pending, &Block{Kind: "aside", HTML: c.aside("tip", c.arg(n, 0), ""), Src: rawText(c.arg(n, 0)), File: c.file, Line: n.line})
		return ""
	case "caution":
		c.pending = append(c.pending, &Block{Kind: "aside", HTML: c.aside("caution", c.arg(n, 0), ""), Src: rawText(c.arg(n, 0)), File: c.file, Line: n.line})
		return ""
	case "source":
		c.source(c.arg(n, 0), n.line)
		return ""
	case "SI", "qty":
		return Esc(siText(rawText(c.arg(n, 0)), c.argRaw(n, 1), false))
	case "si":
		return Esc(siUnit(c.argRaw(n, 0), false))
	case "num":
		return Esc(siNum(rawText(c.arg(n, 0)), false))
	case "SIrange":
		return Esc(siNum(rawText(c.arg(n, 0)), false) + "–" + siText(rawText(c.arg(n, 1)), c.argRaw(n, 2), false))
	case "numrange":
		return Esc(siNum(rawText(c.arg(n, 0)), false) + "–" + siNum(rawText(c.arg(n, 1)), false))
	case "iflangja":
		if c.b.lang == "ja" {
			return c.inline(c.arg(n, 0))
		}
		return c.inline(c.arg(n, 1))
	case "ja":
		if c.b.lang == "ja" {
			return c.inline(c.arg(n, 0))
		}
		return ""
	case "en":
		if c.b.lang == "en" {
			return c.inline(c.arg(n, 0))
		}
		return ""
	case "texorpdfstring":
		return c.inline(c.arg(n, 0))
	case "shortstack":
		return c.inline(c.arg(n, 0))
	case "multicolumn", "multirow":
		return c.inline(c.arg(n, 2))
	case "textsuperscript":
		return MathInline("^{" + PlainText(c.inline(c.arg(n, 0))) + "}")
	case "textsubscript":
		return MathInline("_{" + PlainText(c.inline(c.arg(n, 0))) + "}")
	case "lstinline", "verb":
		return "<code>" + Esc(n.text) + "</code>"
	case "caption":
		return ""
	case "item":
		return ""
	}
	if len(n.name) == 1 {
		return Esc(n.name)
	}
	c.note(n.line, "tex-unknown-command", `\`+n.name)
	var b strings.Builder
	for _, a := range n.args {
		b.WriteString(c.inline(a))
	}
	return b.String()
}

func (c *texConv) argRaw(n *tnode, i int) string {
	if i < len(n.raw) {
		return n.raw[i]
	}
	return ""
}

// term emphasises a defined word and files its item under the current section.
func (c *texConv) term(n *tnode) string {
	word := c.arg(n, 0)
	gloss := ""
	if len(n.opts) > 1 && n.opts[1] != nil {
		gloss = rawText(n.opts[1])
	}
	h := c.wrap("strong", word)
	if n.star {
		return h
	}
	id := c.b.termItem(rawText(word), gloss)
	if id == "" || c.b.lang == "en" && c.b.items[id] == nil {
		return h
	}
	if c.termSec != nil && !contains(c.termSec.Items, id) {
		c.termSec.Items = append(c.termSec.Items, id)
	}
	if c.b.secTerms == nil {
		c.b.secTerms = map[string][]string{}
		c.b.termHome = map[string]string{}
	}
	if _, ok := c.b.termHome[id]; !ok && c.secItem != "" {
		c.b.termHome[id] = c.secItem
		c.b.secTerms[c.secItem] = append(c.b.secTerms[c.secItem], id)
	}
	return h
}

func (c *texConv) cref(n *tnode) string {
	var parts []string
	for _, l := range strings.Split(rawText(c.arg(n, 0)), ",") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		parts = append(parts, c.page.AddLink(&Link{Target: l, File: c.file, Line: n.line}))
	}
	return strings.Join(parts, "，")
}

// cite adds bibliography entries to 出典 and leaves numbered markers.
func (c *texConv) cite(keys []string, line int) string {
	var marks []string
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		e := c.b.bib[k]
		if e == nil {
			c.note(line, "cite-unknown", k)
			marks = append(marks, Esc("["+k+"]"))
			continue
		}
		n := c.addSource("bib:"+k, e.citation(), line)
		marks = append(marks, c.marker(n))
	}
	return strings.Join(marks, "")
}

func (c *texConv) marker(n int) string {
	if c.inLink {
		return fmt.Sprintf("[%d]", n)
	}
	return fmt.Sprintf(`<a href="#sources">[%d]</a>`, n)
}

func (c *texConv) addSource(key, li string, line int) int {
	if n, ok := c.citeKeys[key]; ok {
		return n
	}
	c.cites = append(c.cites, &Block{Kind: "li", HTML: "<li>" + li + "</li>", Src: PlainText(li), File: c.file, Line: line})
	c.citeKeys[key] = len(c.cites)
	return len(c.cites)
}

func (c *texConv) urlCite(u, text string, line int) string {
	kind, ref, ok := ClassifyURL(u)
	if !ok {
		c.note(line, "url-not-citable", u)
		return text + "（" + Esc(u) + "）"
	}
	title := PlainText(text)
	if title == "" {
		title = u
	}
	n := c.addSource(kind+" "+ref, `<cite data-kind="`+kind+`" data-ref="`+EscAttr(ref)+`">`+Esc(title)+`</cite>`, line)
	return text + c.marker(n)
}

// source turns \source{…} into a 出典 item (citations inside get their own items).
func (c *texConv) source(ns []*tnode, line int) {
	saveP := c.pending
	h := strings.TrimSpace(c.inline(ns))
	c.pending = saveP
	if PlainText(h) == "" {
		return
	}
	c.addSource("src:"+PlainText(h), h, line)
}

// --- siunitx

var siUnits = map[string]string{"second": "s", "metre": "m", "meter": "m", "gram": "g", "hertz": "Hz", "watt": "W", "volt": "V",
	"ampere": "A", "joule": "J", "byte": "B", "bit": "bit", "flop": "FLOP", "hour": "h", "minute": "min", "day": "d",
	"celsius": "°C", "kelvin": "K", "ohm": "Ω", "decibel": "dB", "percent": "%", "degree": "°", "farad": "F", "coulomb": "C",
	"newton": "N", "pascal": "Pa", "litre": "L", "liter": "L", "bel": "B", "baud": "Bd", "cycle": "cycle", "neper": "Np"}

var siPrefixes = map[string]string{"yocto": "y", "zepto": "z", "atto": "a", "femto": "f", "pico": "p", "nano": "n", "micro": "µ",
	"milli": "m", "centi": "c", "deci": "d", "kilo": "k", "mega": "M", "giga": "G", "tera": "T", "peta": "P", "exa": "E",
	"kibi": "Ki", "mebi": "Mi", "gibi": "Gi", "tebi": "Ti", "pebi": "Pi", "exbi": "Ei"}

var siTokRe = regexp.MustCompile(`\\([A-Za-z]+)|([^\\\s]+)`)

// siUnit renders a siunitx unit (per-mode=symbol: \per is a slash).
func siUnit(u string, math bool) string {
	var b strings.Builder
	for _, m := range siTokRe.FindAllStringSubmatch(u, -1) {
		switch {
		case m[1] == "per":
			b.WriteString("/")
		case m[1] == "squared":
			b.WriteString(map[bool]string{true: "^2", false: "²"}[math])
		case m[1] == "cubed":
			b.WriteString(map[bool]string{true: "^3", false: "³"}[math])
		case m[1] == "square":
			b.WriteString("")
		case m[1] != "":
			if p, ok := siPrefixes[m[1]]; ok {
				b.WriteString(p)
			} else if s, ok := siUnits[m[1]]; ok {
				b.WriteString(s)
			} else {
				b.WriteString(m[1])
			}
		default:
			b.WriteString(strings.Trim(m[2], "{}"))
		}
	}
	return b.String()
}

func siNum(v string, math bool) string {
	v = strings.TrimSpace(v)
	if m, e, ok := strings.Cut(strings.ToLower(v), "e"); ok && m != "" && e != "" && strings.Trim(m, "0123456789.-+") == "" {
		if math {
			return m + `\times 10^{` + e + `}`
		}
		return m + " × 10^" + e
	}
	return v
}

func siText(v, unit string, math bool) string {
	u := siUnit(unit, math)
	if u == "%" || u == "°" {
		return siNum(v, math) + u
	}
	return siNum(v, math) + " " + u
}

var siMathRe = regexp.MustCompile(`\\(SI|si|num|qty)\s*(\[[^\]]*\])?\s*\{([^{}]*)\}(\s*\{((?:[^{}]|\{[^{}]*\})*)\})?`)

// siInMath expands siunitx in math as upright text.
func (c *texConv) siInMath(tex string) string {
	return siMathRe.ReplaceAllStringFunc(tex, func(s string) string {
		m := siMathRe.FindStringSubmatch(s)
		switch m[1] {
		case "SI", "qty":
			return siNum(m[3], true) + `\,\mathrm{` + strings.ReplaceAll(siUnit(m[5], true), "%", `\%`) + `}`
		case "si":
			return `\mathrm{` + strings.ReplaceAll(siUnit(m[3], true), "%", `\%`) + `}`
		default:
			return siNum(m[3], true)
		}
	})
}

// --- the map

func (b *texBook) mapPlan() MapPlan {
	root := kb.OutlineNode{ID: b.slug, Ja: strings.TrimSpace(b.code + " " + b.title), En: strings.TrimSpace(b.code + " " + b.title)}
	b.addItem(kb.Item{ID: b.slug, Ja: root.Ja, En: root.En})
	budget := 990
	count := 1
	for _, ch := range b.chs {
		count += 1 + len(ch.secs)
	}
	for _, ch := range b.chs {
		cn := kb.OutlineNode{ID: ch.item}
		for _, s := range ch.secs {
			sn := kb.OutlineNode{ID: s.item}
			for _, t := range b.secTerms[s.item] {
				if count >= budget {
					b.rep.Note(ch.file, 0, "map-terms-dropped", "the outline reached 1000 nodes")
					break
				}
				sn.Children = append(sn.Children, kb.OutlineNode{ID: t})
				count++
			}
			cn.Children = append(cn.Children, sn)
		}
		root.Children = append(root.Children, cn)
	}
	return MapPlan{ID: clipID(b.slug+"-import", 64), TitleJa: b.code + "（取り込み下書き）", TitleEn: b.code + " (imported draft)", Root: root}
}

// --- the English edition

func (b *texBook) english(ctx context.Context) *texBook {
	eb := &texBook{fsys: b.fsys, opt: b.opt, rep: b.rep, lang: "en", idPfx: "en-", code: b.code, slug: b.slug, folder: b.folder,
		title: b.title, gloss: b.gloss, glossE: b.glossE, bib: b.bib, labels: map[string]*labelTarget{}, items: b.items,
		enT: b.enT, enCh: b.enCh, pngs: map[string]*FigureOut{}, figRef: map[string]string{}}
	eb.opt.Map, eb.opt.English = false, false
	files, _ := globEN(b.fsys)
	for _, f := range files {
		ch, err := eb.readChapter(f)
		if err != nil || ch == nil || !eb.wanted(ch.num) {
			continue
		}
		eb.chs = append(eb.chs, ch)
	}
	eb.collectFigures(eb.chs)
	if eb.opt.Figures {
		if err := eb.compileFigures(ctx); err != nil {
			b.rep.errorf("English figures: %v", err)
		}
	}
	for _, ch := range eb.chs {
		eb.convertChapter(ch)
	}
	eb.fitPages(ctx)
	eb.fillLinkTexts()
	eb.fillSummaries()
	return eb
}

// fillLinkTexts gives cross-reference links the text of their target.
func (b *texBook) fillLinkTexts() {
	src := map[*Link]*Page{}
	for _, p := range b.pages {
		for _, l := range p.Links {
			if l.Text != "" {
				continue
			}
			if t, ok := b.labels[l.Target]; ok && t.text != "" {
				l.Text = t.text
				if t.page != nil {
					src[l] = t.page
				}
			} else {
				l.Text = Esc(l.Target)
			}
		}
	}
	// a target's text (a caption) can hold its own page's link placeholders: give their text
	for l, tp := range src {
		l.Text = tp.linkTexts(l.Text)
	}
}
