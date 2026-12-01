package kbimport

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/kinginu/mado/internal/kb"
)

// LatexOptions configure a lecture-notes import.
type LatexOptions struct {
	Source   string // the import set's name (default "latex:" + the book code)
	Prefix   string // default 講義
	Book     string // folder name and id prefix source (default \coursecode without spaces)
	Figures  bool   // compile TikZ figures
	Compiler Compiler
	English  bool  // also import the English edition under en/
	Map      bool  // create the draft map
	Chapters []int // only these chapter numbers (all when empty)
}

type glossEntry struct{ en, ja string }

type bibEntry struct {
	key, typ string
	f        map[string]string
}

// labelTarget is where a \label points: a page and a section or figure in it.
type labelTarget struct {
	page  *Page
	sec   string
	text  string // inline HTML for the link text
	kind  string // sec chap fig tab eq ex def lst other
	title string // plain
}

type texBook struct {
	fsys      fs.FS
	opt       LatexOptions
	rep       *Report
	lang      string // ja | en
	code      string // CS 6290
	slug      string // cs6290
	folder    string // CS6290
	title     string
	gloss     map[string]glossEntry // by ja term
	glossE    map[string]glossEntry // by lower-case en term
	bib       map[string]*bibEntry
	labels    map[string]*labelTarget
	enT       map[string]string // label -> English title
	enCh      map[int]string    // chapter -> English title
	items     map[string]*kb.Item
	order     []string // item ids in creation order
	pngs      map[string]*FigureOut
	jobs      []FigureJob
	figByName map[string]*texFigure
	figUses   []*figUse
	figRef    map[string]string   // figure label -> the sentence that refers to it
	secTerms  map[string][]string // section item -> the terms it introduces
	sumSrc    map[*Page]string    // generated 概要 source (HTML with link placeholders)
	termHome  map[string]string   // term item -> its section item
	chs       []*texChapter
	pages     []*Page
	idPfx     string // "" or "en-"
}

type texChapter struct {
	num      int
	file     string
	title    string
	label    string
	info     *tnode
	intro    []*tnode
	secs     []*texSection
	macros   map[string]texMacro
	macroSrc string
	keypts   [][]*tnode // keypoint bodies, converted again on the overview page
	kpSum    []bool     // per keypoint: titled as a summary of the chapter
	page     *Page
	item     string
}

type texSection struct {
	title  []*tnode
	label  string
	intro  []*tnode
	subs   []*texSub
	page   *Page
	item   string
	line   int
	titleP string
}

type texSub struct {
	title []*tnode
	label string
	body  []*tnode
	line  int
}

type texMacro struct {
	n    int
	body string
}

// ConvertLatex converts the Japanese edition of a lecture-notes book (and, with
// English, the English edition under en/) into pages, items and a draft map.
func ConvertLatex(ctx context.Context, fsys fs.FS, opt LatexOptions, rep *Report) (*Batch, error) {
	b := &texBook{fsys: fsys, opt: opt, rep: rep, lang: "ja", labels: map[string]*labelTarget{}, items: map[string]*kb.Item{},
		enT: map[string]string{}, enCh: map[int]string{}, pngs: map[string]*FigureOut{}, figRef: map[string]string{}}
	if err := b.loadMeta(); err != nil {
		return nil, err
	}
	if opt.Prefix == "" {
		opt.Prefix = "講義"
		b.opt.Prefix = opt.Prefix
	}
	b.loadEnglishTitles()
	files, err := fs.Glob(fsys, "ja/lessons/*.tex")
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	for _, f := range files {
		ch, err := b.readChapter(f)
		if err != nil {
			rep.errorf("%s: %v", f, err)
			continue
		}
		if ch == nil || !b.wanted(ch.num) {
			continue
		}
		b.chs = append(b.chs, ch)
	}
	// figures first: pages embed them
	b.collectFigures(b.chs)
	if opt.Figures {
		if err := b.compileFigures(ctx); err != nil {
			rep.errorf("figures: %v", err)
		}
	}
	for _, ch := range b.chs {
		b.convertChapter(ch)
	}
	b.fitPages(ctx)
	b.fillLinkTexts()
	b.fillSummaries()
	batch := &Batch{Kind: "latex", Source: b.opt.Source, Pages: b.pages}
	for _, id := range b.order {
		batch.Items = append(batch.Items, *b.items[id])
	}
	if opt.English {
		eb := b.english(ctx)
		batch.Pages = append(batch.Pages, eb.pages...)
		for k, v := range eb.labels {
			b.labels["en:"+k] = v
		}
	}
	if opt.Map {
		batch.Maps = append(batch.Maps, b.mapPlan())
	}
	labels := b.labels
	batch.Resolve = func(p *Page, l *Link) (string, bool) {
		key := l.Target
		if strings.HasPrefix(p.ID, "en-") {
			if _, ok := labels["en:"+key]; ok {
				key = "en:" + key
			}
		}
		t, ok := labels[key]
		if !ok || t.page == nil {
			return "", false
		}
		if t.page == p {
			if t.sec == "" {
				return "#summary", true // the page itself
			}
			return "#" + t.sec, true
		}
		if t.sec != "" {
			return "page:" + t.page.ID + "#" + t.sec, true
		}
		return "page:" + t.page.ID, true
	}
	return batch, nil
}

func (b *texBook) wanted(n int) bool {
	if len(b.opt.Chapters) == 0 {
		return true
	}
	for _, c := range b.opt.Chapters {
		if c == n {
			return true
		}
	}
	return false
}

var (
	coursecodeRe = regexp.MustCompile(`\\coursecode\{([^}]*)\}`)
	titleRe      = regexp.MustCompile(`\\title\{([^}]*)\}`)
	bibResRe     = regexp.MustCompile(`\\addbibresource\{(?:\\subfix\{)?([^}]*)\}`)
)

func (b *texBook) loadMeta() error {
	main, err := fs.ReadFile(b.fsys, "ja/main.tex")
	if err != nil {
		return fmt.Errorf("ja/main.tex: %w", err)
	}
	if m := coursecodeRe.FindSubmatch(main); m != nil {
		b.code = string(m[1])
	}
	if m := titleRe.FindSubmatch(main); m != nil {
		b.title = string(m[1])
	}
	if b.opt.Book != "" {
		b.folder = b.opt.Book
	} else {
		b.folder = strings.ReplaceAll(b.code, " ", "")
	}
	if b.folder == "" {
		b.folder = "book"
	}
	b.slug = Slug(b.folder)
	if b.opt.Source == "" {
		b.opt.Source = "latex:" + b.folder
	}
	// glossary
	b.gloss, b.glossE = map[string]glossEntry{}, map[string]glossEntry{}
	if data, err := fs.ReadFile(b.fsys, "glossary.tsv"); err == nil {
		for i, ln := range strings.Split(string(data), "\n") {
			cols := strings.Split(ln, "\t")
			if i == 0 || len(cols) < 2 || cols[0] == "" {
				continue
			}
			g := glossEntry{en: strings.TrimSpace(cols[0]), ja: strings.TrimSpace(cols[1])}
			if _, ok := b.gloss[g.ja]; !ok {
				b.gloss[g.ja] = g
			}
			if _, ok := b.glossE[strings.ToLower(g.en)]; !ok {
				b.glossE[strings.ToLower(g.en)] = g
			}
		}
	}
	// bibliography: every resource named by ja/main.tex
	b.bib = map[string]*bibEntry{}
	for _, m := range bibResRe.FindAllSubmatch(main, -1) {
		p := path.Clean(path.Join("ja", string(m[1])))
		data, err := fs.ReadFile(b.fsys, p)
		if err != nil {
			continue
		}
		for _, e := range parseBib(string(data)) {
			b.bib[e.key] = e
		}
	}
	return nil
}

var (
	chapterRe = regexp.MustCompile(`\\chapter\*?(?:\[[^\]]*\])?\{`)
	numRe     = regexp.MustCompile(`^(\d+)-`)
)

func chapterNum(file string) int {
	m := numRe.FindStringSubmatch(path.Base(file))
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// readChapter splits a chapter into its title, lesson info, intro, sections and subsections.
func (b *texBook) readChapter(file string) (*texChapter, error) {
	data, err := fs.ReadFile(b.fsys, file)
	if err != nil {
		return nil, err
	}
	src := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !chapterRe.MatchString(src) {
		return nil, nil
	}
	for k, v := range figureSentences(src) {
		if _, ok := b.figRef[k]; !ok {
			b.figRef[k] = v
		}
	}
	nodes := parseTeX(src)
	ch := &texChapter{num: chapterNum(file), file: file, macros: map[string]texMacro{}}
	var body []*tnode
	for _, n := range nodes {
		switch {
		case n.kind == tEnv && n.name == "document":
			body = n.kids
		case n.kind == tCmd && (n.name == "newcommand" || n.name == "renewcommand" || n.name == "providecommand"):
			b.defineMacro(ch, n) // the chapter's preamble
		}
	}
	if body == nil {
		body = nodes
	}
	var sec *texSection
	var sub *texSub
	pendingLabel := func(ns []*tnode) string {
		for _, n := range ns {
			if n.kind == tCmd && n.name == "label" {
				return strings.TrimSpace(rawText(n.args[0]))
			}
			if n.kind == tText && strings.TrimSpace(n.text) != "" || n.kind == tEnv || n.kind == tMath {
				return ""
			}
		}
		return ""
	}
	for i, n := range body {
		if n.kind == tCmd {
			switch n.name {
			case "chapter":
				ch.title = strings.TrimSpace(rawText(n.args[0]))
				ch.label = pendingLabel(body[i+1:])
				continue
			case "lessoninfo":
				ch.info = n
				continue
			case "section":
				sec = &texSection{title: n.args[0], label: pendingLabel(body[i+1:]), line: n.line}
				ch.secs = append(ch.secs, sec)
				sub = nil
				continue
			case "subsection":
				if sec == nil {
					sec = &texSection{title: []*tnode{{kind: tText, text: ch.title}}, line: n.line}
					ch.secs = append(ch.secs, sec)
				}
				sub = &texSub{title: n.args[0], label: pendingLabel(body[i+1:]), line: n.line}
				sec.subs = append(sec.subs, sub)
				continue
			case "newcommand", "renewcommand", "providecommand":
				b.defineMacro(ch, n)
				continue
			}
		}
		switch {
		case sub != nil:
			sub.body = append(sub.body, n)
		case sec != nil:
			sec.intro = append(sec.intro, n)
		default:
			ch.intro = append(ch.intro, n)
		}
	}
	return ch, nil
}

var macroNameRe = regexp.MustCompile(`^\\([A-Za-z@]+)$`)

func (b *texBook) defineMacro(ch *texChapter, n *tnode) {
	name := strings.TrimSpace(n.text)
	m := macroNameRe.FindStringSubmatch(name)
	if m == nil || len(n.raw) < 2 {
		return
	}
	k := 0
	if len(n.opts) > 0 && n.opts[0] != nil {
		k, _ = strconv.Atoi(strings.TrimSpace(rawText(n.opts[0])))
	}
	ch.macros[m[1]] = texMacro{n: k, body: n.raw[1]}
	star := ""
	if n.star {
		star = "*"
	}
	ch.macroSrc += fmt.Sprintf("\\providecommand%s{\\%s}[%d]{%s}\n", star, m[1], k, n.raw[1])
}

// loadEnglishTitles reads chapter and section titles of the English edition by label.
func (b *texBook) loadEnglishTitles() {
	files, _ := fs.Glob(b.fsys, "en/lessons/*.tex")
	for _, f := range files {
		data, err := fs.ReadFile(b.fsys, f)
		if err != nil {
			continue
		}
		nodes := parseTeX(string(data))
		var walk func(ns []*tnode)
		lastTitle := ""
		walk = func(ns []*tnode) {
			for _, n := range ns {
				switch {
				case n.kind == tEnv && n.name == "document":
					walk(n.kids)
				case n.kind == tCmd && n.name == "chapter":
					b.enCh[chapterNum(f)] = strings.TrimSpace(rawText(n.args[0]))
					lastTitle = b.enCh[chapterNum(f)]
				case n.kind == tCmd && (n.name == "section" || n.name == "subsection"):
					lastTitle = strings.TrimSpace(rawText(n.args[0]))
				case n.kind == tCmd && n.name == "label":
					if lastTitle != "" {
						b.enT[strings.TrimSpace(rawText(n.args[0]))] = lastTitle
						lastTitle = ""
					}
				case n.kind == tText && strings.TrimSpace(n.text) != "":
					lastTitle = ""
				}
			}
		}
		walk(nodes)
	}
}

// --- ids and items

func (b *texBook) chapterFolder(ch *texChapter) string {
	return cleanSeg(fmt.Sprintf("%02d-%s", ch.num, strings.ReplaceAll(ch.title, "/", "／")))
}

func labelSlug(label string, chNum int) string {
	l := label
	if i := strings.IndexByte(l, ':'); i >= 0 {
		l = l[i+1:]
	}
	s := Slug(l)
	for _, pre := range []string{fmt.Sprintf("l%02d-", chNum), fmt.Sprintf("l%d-", chNum)} {
		s = strings.TrimPrefix(s, pre)
	}
	return s
}

func (b *texBook) addItem(it kb.Item) string {
	if old, ok := b.items[it.ID]; ok {
		if old.En == "" {
			old.En = it.En
		}
		return it.ID
	}
	b.items[it.ID] = &it
	b.order = append(b.order, it.ID)
	return it.ID
}

// termItem registers a \term and returns its item id (from the glossary's English
// term when known).
func (b *texBook) termItem(word, gloss string) string {
	word = strings.TrimSpace(word)
	ja, en := word, strings.TrimSpace(gloss)
	if g, ok := b.gloss[word]; ok {
		en = g.en
	} else if g, ok := b.glossE[strings.ToLower(en)]; ok && en != "" {
		ja = word
		en = g.en
	}
	if b.lang == "en" {
		if g, ok := b.glossE[strings.ToLower(word)]; ok {
			ja, en = g.ja, g.en
		} else {
			ja, en = gloss, word
		}
	}
	id := Slug(en)
	if id == "" {
		id = "t-" + Hash(word, 8)
	}
	id = clipID(id, 64)
	if b.lang == "en" {
		return id // the Japanese pass registered it
	}
	if ja == "" {
		ja = en
	}
	return b.addItem(kb.Item{ID: id, Ja: ja, En: en})
}

// --- bibliography

var bibEntryRe = regexp.MustCompile(`@([A-Za-z]+)\s*\{\s*([^,\s]+)\s*,`)

func parseBib(src string) []*bibEntry {
	var out []*bibEntry
	for _, m := range bibEntryRe.FindAllStringSubmatchIndex(src, -1) {
		typ := strings.ToLower(src[m[2]:m[3]])
		if typ == "comment" || typ == "string" || typ == "preamble" {
			continue
		}
		e := &bibEntry{key: src[m[4]:m[5]], typ: typ, f: map[string]string{}}
		i := m[1]
		depth := 1
		// fields until the entry's closing brace
		for i < len(src) && depth > 0 {
			for i < len(src) && (src[i] == ' ' || src[i] == '\n' || src[i] == '\t' || src[i] == ',' || src[i] == '\r') {
				i++
			}
			if i >= len(src) || src[i] == '}' {
				break
			}
			j := i
			for j < len(src) && src[j] != '=' && src[j] != '}' {
				j++
			}
			if j >= len(src) || src[j] == '}' {
				i = j
				break
			}
			name := strings.ToLower(strings.TrimSpace(src[i:j]))
			j++
			for j < len(src) && (src[j] == ' ' || src[j] == '\n' || src[j] == '\t') {
				j++
			}
			var val string
			switch {
			case j < len(src) && src[j] == '{':
				d, k := 1, j+1
				for k < len(src) && d > 0 {
					if src[k] == '{' {
						d++
					} else if src[k] == '}' {
						d--
					}
					k++
				}
				val, i = src[j+1:k-1], k
			case j < len(src) && src[j] == '"':
				k := j + 1
				for k < len(src) && src[k] != '"' {
					k++
				}
				val, i = src[j+1:k], k+1
			default:
				k := j
				for k < len(src) && src[k] != ',' && src[k] != '}' && src[k] != '\n' {
					k++
				}
				val, i = strings.TrimSpace(src[j:k]), k
			}
			e.f[name] = strings.Join(strings.Fields(val), " ")
		}
		out = append(out, e)
	}
	return out
}

var bibCmdRe = regexp.MustCompile(`\\[A-Za-z]+\s*|[{}]`)

func bibClean(s string) string {
	s = strings.NewReplacer(`\&`, "&", `\%`, "%", `\_`, "_", "--", "–", `\"`, "", `\'`, "", "~", " ").Replace(s)
	return strings.TrimSpace(bibCmdRe.ReplaceAllString(s, ""))
}

// citation formats a bibliography entry as a 出典 list item.
func (e *bibEntry) citation() string {
	authors := bibClean(e.f["author"])
	if authors == "" {
		authors = bibClean(e.f["editor"])
	}
	if as := strings.Split(authors, " and "); len(as) > 2 {
		authors = strings.TrimSpace(as[0]) + " et al."
	} else {
		authors = strings.Join(as, " and ")
	}
	year := bibClean(firstNonEmpty(e.f["year"], e.f["date"]))
	title := bibClean(e.f["title"])
	venue := bibClean(firstNonEmpty(e.f["journal"], e.f["booktitle"], e.f["publisher"], e.f["howpublished"], e.f["institution"]))
	var parts []string
	if authors != "" {
		parts = append(parts, authors)
	}
	if year != "" {
		parts = append(parts, "("+year+")")
	}
	head := strings.Join(parts, " ")
	text := title
	if head != "" {
		text = head + ". " + title
	}
	if venue != "" {
		text += ". " + venue
	}
	text = strings.TrimSpace(text)
	kind, ref := e.ref()
	if kind == "" {
		return Esc(text)
	}
	return `<cite data-kind="` + kind + `" data-ref="` + EscAttr(ref) + `">` + Esc(text) + `</cite>`
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

var (
	doiRe   = regexp.MustCompile(`^10\.\d{4,9}/\S+$`)
	arxivRe = regexp.MustCompile(`^\d{4}\.\d{4,5}(v\d+)?$`)
	isbnRe  = regexp.MustCompile(`^[0-9][0-9-]{8,16}[0-9Xx]$`)
)

// ref picks the typed reference: DOI or arXiv as paper, an https URL by its kind, an
// ISBN as book; "" when nothing machine-readable is there.
func (e *bibEntry) ref() (kind, ref string) {
	if d := strings.TrimSpace(bibClean(e.f["doi"])); doiRe.MatchString(d) {
		return "paper", "doi:" + d
	}
	if x := strings.TrimSpace(bibClean(e.f["eprint"])); arxivRe.MatchString(x) {
		return "paper", "arxiv:" + x
	}
	if u := strings.TrimSpace(e.f["url"]); u != "" {
		if k, r, ok := ClassifyURL(u); ok {
			if k == "web" && e.typ != "online" && e.typ != "misc" && e.typ != "manual" && e.typ != "software" && e.typ != "techreport" {
				k = "paper"
			}
			return k, r
		}
	}
	if i := strings.ReplaceAll(strings.TrimSpace(bibClean(e.f["isbn"])), " ", ""); isbnRe.MatchString(i) {
		return "book", "isbn:" + i
	}
	if e.typ == "book" {
		t := strings.ReplaceAll(bibClean(e.f["title"]), ":", "：")
		if t != "" && len(t) <= 300 {
			return "book", t
		}
	}
	return "", ""
}
