package kbimport

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/kinginu/mado/internal/kb"
)

// VaultOptions configure a vault import.
type VaultOptions struct {
	Source   string   // the import set's name (default "vault:" + the directory name)
	Prefix   string   // target path prefix
	Include  []string // globs on vault-relative paths (default: every .md)
	Exclude  []string
	Mapping  *Mapping
	TagItems bool // create an item per tag
}

// Mapping is the per-folder and per-file rule file (TOML, [[rule]] tables); the
// longest matching path wins.
type Mapping struct {
	Rules []MapRule `toml:"rule" json:"rules"`
}

// MapRule sets the page type and access label of a folder or file, or skips it. To
// replaces the matched path in the target (a folder renamed, a file moved).
type MapRule struct {
	Path  string `toml:"path" json:"path"`
	Type  string `toml:"type" json:"type,omitempty"`
	Label string `toml:"label" json:"label,omitempty"`
	Skip  bool   `toml:"skip" json:"skip,omitempty"`
	To    string `toml:"to" json:"to,omitempty"`
}

// ParseMapping reads a mapping file.
func ParseMapping(data string) (*Mapping, error) {
	var m Mapping
	md, err := toml.Decode(data, &m)
	if err != nil {
		return nil, err
	}
	if und := md.Undecoded(); len(und) > 0 {
		return nil, fmt.Errorf("mapping: unknown keys %v", und)
	}
	for _, r := range m.Rules {
		if r.Type != "" && r.Type != "note" && r.Type != "project" {
			return nil, fmt.Errorf("mapping %s: type %q: expected note or project", r.Path, r.Type)
		}
		if r.Label != "" && r.Label != kb.LabelNormal && r.Label != kb.LabelAsk && r.Label != kb.LabelNever {
			return nil, fmt.Errorf("mapping %s: label %q: expected normal, ask or never", r.Path, r.Label)
		}
	}
	return &m, nil
}

func (m *Mapping) rule(rel string) MapRule {
	var best MapRule
	bestLen := -1
	if m == nil {
		return best
	}
	for _, r := range m.Rules {
		p := strings.Trim(r.Path, "/")
		if p == "" || rel == p || strings.HasPrefix(rel, p+"/") {
			if len(p) > bestLen {
				best, bestLen = r, len(p)
			}
		}
	}
	return best
}

// target is the vault path the page's path is built from: To in place of Path. A To on
// a file names the file itself (its extension may be left out).
func (r MapRule) target(rel string) string {
	if strings.TrimSpace(r.To) == "" {
		return rel
	}
	to := strings.Trim(r.To, "/")
	p := strings.Trim(r.Path, "/")
	if p == "" {
		return to + "/" + rel
	}
	if rel == p {
		if ext := path.Ext(rel); !strings.HasSuffix(strings.ToLower(to), strings.ToLower(ext)) {
			to += ext
		}
		return to
	}
	return to + strings.TrimPrefix(rel, p)
}

// Glob matches a vault-relative path: * within a segment, ** across segments.
func Glob(pattern, rel string) bool {
	var b strings.Builder
	b.WriteString("^")
	pat := []rune(pattern) // runes, so a non-ASCII name matches itself
	for i := 0; i < len(pat); i++ {
		c := pat[i]
		switch {
		case c == '*' && i+1 < len(pat) && pat[i+1] == '*':
			b.WriteString(".*")
			i++
			if i+1 < len(pat) && pat[i+1] == '/' {
				i++
				b.WriteString("/?")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(rel)
}

// Batch is a converted import set, ready for Apply.
type Batch struct {
	Kind, Source string
	Pages        []*Page
	Items        []kb.Item
	Maps         []MapPlan
	// Resolve turns a pending link into an href once every page has its id.
	Resolve func(p *Page, l *Link) (string, bool)
}

// MapPlan is a draft map to create from an outline.
type MapPlan struct {
	ID      string
	TitleJa string
	TitleEn string
	Root    kb.OutlineNode
}

type vault struct {
	fsys  fs.FS
	opt   VaultOptions
	rep   *Report
	files map[string][]string // lower-case base name -> vault-relative paths (every file)
	tags  map[string]int
}

// ConvertVault converts the Markdown notes of a vault.
func ConvertVault(fsys fs.FS, opt VaultOptions, rep *Report) (*Batch, error) {
	v := &vault{fsys: fsys, opt: opt, rep: rep, files: map[string][]string{}, tags: map[string]int{}}
	var notes []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") && p != "." {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		v.files[strings.ToLower(path.Base(p))] = append(v.files[strings.ToLower(path.Base(p))], p)
		if strings.EqualFold(path.Ext(p), ".md") && v.selected(p) {
			notes = append(notes, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(notes)
	b := &Batch{Kind: "vault", Source: opt.Source}
	byName := map[string][]*Page{}
	byPath := map[string]*Page{}
	for _, rel := range notes {
		r := opt.Mapping.rule(rel)
		if r.Skip {
			rep.Note(rel, 0, "skipped-by-mapping", "")
			continue
		}
		data, err := fs.ReadFile(fsys, rel)
		if err != nil {
			rep.errorf("%s: %v", rel, err)
			continue
		}
		p, aliases := v.convert(rel, string(data), r)
		b.Pages = append(b.Pages, p)
		stem := strings.ToLower(strings.TrimSuffix(path.Base(rel), path.Ext(rel)))
		byName[stem] = append(byName[stem], p)
		for _, a := range aliases {
			byName[strings.ToLower(a)] = append(byName[strings.ToLower(a)], p)
		}
		byPath[strings.ToLower(strings.TrimSuffix(rel, path.Ext(rel)))] = p
	}
	for t, n := range v.tags {
		rep.Tags[t] += n
	}
	if opt.TagItems {
		var tags []string
		for t := range v.tags {
			tags = append(tags, t)
		}
		sort.Strings(tags)
		for _, t := range tags {
			b.Items = append(b.Items, kb.Item{ID: TagItemID(t), Ja: t, En: asciiOr(t, "")})
		}
	}
	b.Resolve = func(p *Page, l *Link) (string, bool) {
		target := p
		if l.Target != "" {
			key := strings.ToLower(strings.Trim(l.Target, "/"))
			if t, ok := byPath[key]; ok {
				target = t
			} else if cands := byName[strings.ToLower(path.Base(key))]; len(cands) > 0 {
				target = nearest(p, cands)
			} else {
				return "", false
			}
		}
		sec := ""
		if l.Anchor != "" {
			s, ok := target.SectionFor(l.Anchor)
			if !ok {
				rep.Note(l.File, l.Line, "anchor-missing", l.Target+"#"+l.Anchor+": linked to the page")
			}
			sec = s
		}
		if target == p {
			if sec == "" {
				return "", false
			}
			return "#" + sec, true
		}
		if sec != "" {
			return "page:" + target.ID + "#" + sec, true
		}
		return "page:" + target.ID, true
	}
	return b, nil
}

// nearest prefers a candidate in the same folder, then the shortest path.
func nearest(from *Page, cands []*Page) *Page {
	dir := path.Dir(from.Key)
	best := cands[0]
	for _, c := range cands {
		if path.Dir(c.Key) == dir {
			return c
		}
		if len(c.Key) < len(best.Key) {
			best = c
		}
	}
	return best
}

// TagItemID is the item id of a tag.
func TagItemID(tag string) string {
	if s := Slug(tag); s != "" && asciiOr(tag, "") != "" {
		return clipID("tag-"+s, 64)
	}
	return "tag-" + Hash(tag, 8)
}

func asciiOr(s, alt string) string {
	for _, r := range s {
		if r >= 128 {
			return alt
		}
	}
	return s
}

func (v *vault) selected(rel string) bool {
	if len(v.opt.Include) > 0 {
		ok := false
		for _, g := range v.opt.Include {
			if Glob(g, rel) {
				ok = true
			}
		}
		if !ok {
			return false
		}
	}
	for _, g := range v.opt.Exclude {
		if Glob(g, rel) {
			return false
		}
	}
	return true
}

// embed finds a file the way Obsidian does: an exact relative path, else by name.
func (v *vault) embed(from string) func(string) (string, []byte, bool) {
	return func(name string) (string, []byte, bool) {
		name = strings.TrimPrefix(path.Clean("/"+name), "/")
		cands := []string{path.Join(path.Dir(from), name), name}
		cands = append(cands, v.files[strings.ToLower(path.Base(name))]...)
		for _, c := range cands {
			if data, err := fs.ReadFile(v.fsys, c); err == nil {
				return c, data, true
			}
		}
		return "", nil, false
	}
}

// --- front matter

type fmEntry struct {
	key  string
	vals []string
	list bool
}

func splitFrontMatter(src string) (fm []fmEntry, body string, bodyLine int) {
	if !strings.HasPrefix(src, "---\n") {
		return nil, src, 1
	}
	end := strings.Index(src[4:], "\n---")
	if end < 0 {
		return nil, src, 1
	}
	block := src[4 : 4+end]
	rest := src[4+end+4:]
	if i := strings.IndexByte(rest, '\n'); i >= 0 {
		rest = rest[i+1:]
	} else {
		rest = ""
	}
	bodyLine = strings.Count(src[:len(src)-len(rest)], "\n") + 1
	var cur *fmEntry
	for _, ln := range strings.Split(block, "\n") {
		t := strings.TrimSpace(ln)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if strings.HasPrefix(t, "- ") && cur != nil {
			cur.vals = append(cur.vals, unquote(strings.TrimSpace(t[2:])))
			cur.list = true
			continue
		}
		k, val, ok := strings.Cut(ln, ":")
		if !ok || strings.HasPrefix(ln, " ") {
			continue
		}
		fm = append(fm, fmEntry{key: strings.TrimSpace(k)})
		cur = &fm[len(fm)-1]
		val = strings.TrimSpace(val)
		switch {
		case strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]"):
			cur.list = true
			for _, x := range strings.Split(val[1:len(val)-1], ",") {
				if x = unquote(strings.TrimSpace(x)); x != "" {
					cur.vals = append(cur.vals, x)
				}
			}
		case val != "":
			cur.vals = []string{unquote(val)}
		}
	}
	return fm, rest, bodyLine
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}

// --- project detection

type roleRule struct {
	role string
	re   *regexp.Regexp
}

var projectRoles = []roleRule{
	{"goal", regexp.MustCompile(`(?i)目的|ゴール|\bgoals?\b|objective|purpose`)},
	{"milestones", regexp.MustCompile(`(?i)マイルストーン|milestone`)},
	{"risks", regexp.MustCompile(`(?i)リスク|\brisks?\b|懸念|未確認`)},
	{"requirements", regexp.MustCompile(`(?i)要件|保証|requirement|guarantee`)},
	{"design", regexp.MustCompile(`(?i)設計|\bdesign\b|方式`)},
	{"progress", regexp.MustCompile(`(?i)進捗|progress|\bstatus\b`)},
	{"scope", regexp.MustCompile(`(?i)スコープ|範囲|\bscope\b`)},
	{"references", referencesRe},
}

var referencesRe = regexp.MustCompile(`(?i)^(参照|参考|参考文献|参考資料|出典|リンク|references?|sources?|links?|see also|関連リンク)$`)

func projectRole(heading string) string {
	for _, r := range projectRoles {
		if r.re.MatchString(heading) {
			return r.role
		}
	}
	return ""
}

// looksLikeProject: a goal heading and at least two other project roles.
func looksLikeProject(headings []string) bool {
	seen := map[string]bool{}
	for _, h := range headings {
		if r := projectRole(h); r != "" {
			seen[r] = true
		}
	}
	return seen["goal"] && len(seen) >= 3
}

var projectOrder = map[string]int{"goal": 1, "scope": 2, "requirements": 3, "design": 4, "risks": 5, "milestones": 6, "progress": 7, "references": 8}

// --- conversion of one note

type group struct {
	head   *mdBlock
	blocks []*mdBlock
	subs   []*group
}

func (v *vault) convert(rel, src string, r MapRule) (*Page, []string) {
	src = strings.ReplaceAll(strings.ReplaceAll(src, "\r\n", "\n"), "\r", "\n")
	fm, body, first := splitFrontMatter(src)
	blocks := parseMD(strings.Split(body, "\n"), first)
	stem := strings.TrimSuffix(path.Base(rel), path.Ext(rel))
	p := &Page{Key: rel, File: rel, Label: r.Label, SrcHash: Hash(src, 16)}
	if p.Label == "" {
		p.Label = kb.LabelNormal
	}
	c := &mdConv{page: p, rep: v.rep, file: rel, citeKeys: map[string]int{}, fnDefs: map[string]*mdBlock{}, tags: map[string]int{},
		embed: v.embed(rel)}
	var rest []*mdBlock
	for _, b := range blocks {
		if b.kind == "fndef" {
			c.fnDefs[b.fnID] = b
		} else {
			rest = append(rest, b)
		}
	}
	blocks = rest
	// title: the first heading when it is the first content and level 1
	title := ""
	for i, b := range blocks {
		if b.kind == "comment" {
			continue
		}
		if b.kind == "heading" && b.level == 1 {
			title = PlainText(c.inline(b.text))
			blocks = append(blocks[:i:i], blocks[i+1:]...)
		}
		break
	}
	var aliases []string
	var extra [][2]string
	props := map[string]string{}
	for _, e := range fm {
		k := strings.ToLower(e.key)
		val := strings.Join(e.vals, ", ")
		switch k {
		case "title":
			if title == "" {
				title = val
			}
		case "aliases", "alias":
			aliases = append(aliases, e.vals...)
			extra = append(extra, [2]string{e.key, val})
		case "tags", "tag":
			for _, t := range e.vals {
				for _, x := range strings.Fields(strings.ReplaceAll(t, ",", " ")) {
					c.tags[strings.TrimPrefix(x, "#")]++
				}
			}
		case "date", "created", "日付":
			props["日付"] = val
		case "chapter", "章":
			props["章"] = val
		case "status", "state", "状態":
			props["状態"] = val
		case "period", "期間", "dates":
			props["期間"] = val
		default:
			extra = append(extra, [2]string{e.key, val})
		}
	}
	if title == "" {
		title = stem
	}
	p.Title = title
	// heading levels and the type
	minLevel := 7
	for _, b := range blocks {
		if b.kind == "heading" {
			minLevel = min(minLevel, b.level)
		}
	}
	var tops []string
	for _, b := range blocks {
		if b.kind == "heading" && b.level == minLevel {
			tops = append(tops, b.text)
		}
	}
	p.Type = r.Type
	if p.Type == "" {
		p.Type = "note"
		if looksLikeProject(tops) {
			p.Type = "project"
		}
	}
	c.citeSec = "sources"
	if p.Type == "project" {
		c.citeSec = "references"
	}
	allowed := []string{"章", "日付"}
	if p.Type == "project" {
		allowed = []string{"状態", "期間"}
	}
	for k, val := range props {
		if contains(allowed, k) {
			p.Props = append(p.Props, [2]string{k, val})
		} else {
			extra = append(extra, [2]string{k, val})
		}
	}
	sort.Slice(p.Props, func(i, j int) bool { return p.Props[i][0] < p.Props[j][0] })
	// group the blocks under their headings
	var intro []*mdBlock
	var groups []*group
	for _, b := range blocks {
		switch {
		case b.kind == "heading" && b.level == minLevel:
			groups = append(groups, &group{head: b})
		case b.kind == "heading" && b.level == minLevel+1 && len(groups) > 0:
			g := groups[len(groups)-1]
			g.subs = append(g.subs, &group{head: b})
		case len(groups) == 0:
			intro = append(intro, b)
		default:
			g := groups[len(groups)-1]
			if len(g.subs) > 0 {
				s := g.subs[len(g.subs)-1]
				s.blocks = append(s.blocks, b)
			} else {
				g.blocks = append(g.blocks, b)
			}
		}
	}
	p.ids = map[string]bool{"summary": true, "checkpoints": true, "sources": true, "references": true, "meta": true}
	summary := &Sec{ID: "summary", Role: "summary", Heading: "概要"}
	p.Secs = append(p.Secs, summary)
	var checkpoints *Sec
	if p.Type == "project" {
		checkpoints = &Sec{ID: "checkpoints", Role: "checkpoints", Heading: "要点"}
		p.Secs = append(p.Secs, checkpoints)
	}
	var refSec *Sec
	if len(intro) > 0 {
		h := "本文"
		if len(groups) > 0 {
			h = "導入"
		}
		s := p.NewSec(map[bool]string{true: "body", false: "intro"}[len(groups) == 0], "part", h, intro[0].line)
		s.Blocks = c.blocks(intro, s.ID)
		if len(s.Blocks) > 0 {
			p.Secs = append(p.Secs, s)
		}
	}
	order := 0
	used := map[string]bool{}
	for _, g := range groups {
		c.line = g.head.line
		headHTML := c.inline(g.head.text)
		plain := PlainText(headHTML)
		role := ""
		if referencesRe.MatchString(strings.TrimSpace(plain)) && refSec == nil {
			role = c.citeSec
		} else if p.Type == "project" {
			if pr := projectRole(plain); pr != "" && pr != "references" && projectOrder[pr] >= order && (!used[pr] || pr == "design") {
				role = pr
			}
		}
		if role == c.citeSec {
			refSec = &Sec{ID: role, Role: role, Heading: kb.RoleHeading(role), Line: g.head.line}
			p.Anchor(plain, refSec.ID)
			c.citeInline = true
			all := append([]*mdBlock{}, g.blocks...)
			for _, sg := range g.subs {
				all = append(all, sg.head)
				all = append(all, sg.blocks...)
				p.Anchor(sg.head.text, refSec.ID)
			}
			refSec.Blocks = c.refItems(all)
			c.citeInline = false
			if plain != refSec.Heading {
				c.note("heading-fixed", plain+" → "+refSec.Heading)
			}
			continue
		}
		if role == "" {
			s := p.NewSec(SectionID(plain), "part", headHTML, g.head.line)
			p.Anchor(plain, s.ID)
			s.Blocks = c.blocks(g.blocks, s.ID)
			for _, sg := range g.subs {
				s.Kids = append(s.Kids, v.sub(p, c, sg, "part"))
			}
			p.Secs = append(p.Secs, s)
			continue
		}
		used[role] = true
		order = projectOrder[role]
		s := p.NewSec(role, role, kb.RoleHeading(role), g.head.line)
		p.Anchor(plain, s.ID)
		nestOK := role != "references"
		switch {
		case plain == s.Heading:
			s.Blocks = c.blocks(g.blocks, s.ID)
		case len(g.subs) == 0 && nestOK && len(g.blocks) > 0:
			// keep the author's heading as the one part of the role section
			k := p.NewSec(SectionID(plain), "part", headHTML, g.head.line)
			p.Anchor(plain, k.ID)
			k.Blocks = c.blocks(g.blocks, k.ID)
			s.Kids = append(s.Kids, k)
		default:
			s.Blocks = append([]*Block{{Kind: "p", HTML: P("<strong>" + headHTML + "</strong>"), Src: g.head.src, File: rel, Line: g.head.line}},
				c.blocks(g.blocks, s.ID)...)
		}
		for _, sg := range g.subs {
			s.Kids = append(s.Kids, v.sub(p, c, sg, "part"))
		}
		p.Secs = append(p.Secs, s)
	}
	// project: the goal section is required
	if p.Type == "project" && !used["goal"] {
		g := p.NewSec("goal", "goal", "目的", 0)
		g.Blocks = []*Block{{Kind: "p", HTML: P(Esc("（取り込み元に目的の節がない）")), File: rel}}
		c.note("project-goal-missing", "an empty 目的 was added")
		// goal comes right after the leads
		at := 1
		if checkpoints != nil {
			at = 2
		}
		p.Secs = append(p.Secs[:at], append([]*Sec{g}, p.Secs[at:]...)...)
	}
	// metadata
	for t, n := range c.tags {
		v.tags[t] += n
	}
	if len(extra) > 0 || len(c.tags) > 0 {
		m := &Sec{ID: "meta", Role: "part", Heading: "メタデータ"}
		var dl strings.Builder
		dl.WriteString("<dl>")
		for _, kv := range extra {
			dl.WriteString("<dt>" + Esc(kv[0]) + "</dt><dd>" + Esc(orDash(kv[1])) + "</dd>")
		}
		if len(c.tags) > 0 {
			var ts []string
			for t := range c.tags {
				ts = append(ts, t)
			}
			sort.Strings(ts)
			dl.WriteString("<dt>タグ</dt><dd>")
			for i, t := range ts {
				if i > 0 {
					dl.WriteString("，")
				}
				if v.opt.TagItems {
					dl.WriteString(`<a href="item:` + TagItemID(t) + `">#` + Esc(t) + `</a>`)
				} else {
					dl.WriteString("#" + Esc(t))
				}
			}
			dl.WriteString("</dd>")
		}
		dl.WriteString("</dl>")
		m.Blocks = []*Block{{Kind: "dl", HTML: dl.String(), Src: "front matter and tags", File: rel, Line: 1}}
		if len(fm) > 0 && len(extra) > 0 {
			c.note("front-matter-meta", "keys outside the type's properties in the メタデータ part")
		}
		p.Secs = append(p.Secs, m)
	}
	// references: the explicit list, then citations and footnotes collected from the text
	c.footnoteItems()
	if refSec == nil && len(c.cites) > 0 {
		refSec = &Sec{ID: c.citeSec, Role: c.citeSec, Heading: kb.RoleHeading(c.citeSec)}
	}
	if refSec != nil {
		refSec.Blocks = append(refSec.Blocks, c.cites...)
		if len(refSec.Blocks) > 0 {
			p.Secs = append(p.Secs, refSec)
		}
	}
	// 概要 (and 要点 for projects), generated
	sum := summaryFrom(p, title)
	summary.Blocks = []*Block{{Kind: "p", HTML: P(sum), Src: "（generated）", File: rel}}
	for i, s := range p.Secs {
		if (s.ID == "intro" || s.ID == "body") && len(s.Blocks) == 1 && len(s.Kids) == 0 && s.Blocks[0].HTML == P(sum) {
			p.Secs = append(p.Secs[:i], p.Secs[i+1:]...)
			break
		}
	}
	p.Rewrite = true
	if checkpoints != nil {
		for _, pt := range projectPoints(p) {
			checkpoints.Blocks = append(checkpoints.Blocks, &Block{Kind: "li", HTML: "<li>" + Esc(pt) + "</li>", Src: pt, File: rel})
		}
	}
	p.Path = notePath(v.opt.Prefix, r.target(rel))
	p.ID = PageID(stem, rel)
	return p, aliases
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func (v *vault) sub(p *Page, c *mdConv, g *group, role string) *Sec {
	c.line = g.head.line
	h := c.inline(g.head.text)
	s := p.NewSec(SectionID(PlainText(h)), role, h, g.head.line)
	p.Anchor(PlainText(h), s.ID)
	s.Blocks = c.blocks(g.blocks, s.ID)
	return s
}

// refItems turns a 参照 section into list items, keeping the first reference of each
// item in place.
func (c *mdConv) refItems(bs []*mdBlock) []*Block {
	var out []*Block
	add := func(inline string, b *mdBlock, line int) {
		if strings.TrimSpace(PlainText(inline)) == "" && !strings.Contains(inline, "<cite") {
			return
		}
		out = append(out, &Block{Kind: "li", HTML: "<li>" + inline + "</li>", Src: b.src, File: c.file, Line: line})
	}
	var items func(b *mdBlock, prefix string)
	items = func(b *mdBlock, prefix string) {
		for _, it := range b.items {
			c.line = it.line
			c.liCites = 0
			var parts []string
			var nested []*mdBlock
			for _, k := range it.blocks {
				switch k.kind {
				case "para":
					parts = append(parts, c.inline(k.text))
				case "list":
					nested = append(nested, k)
				default:
					parts = append(parts, Esc(strings.TrimSpace(k.src)))
				}
			}
			add(prefix+strings.Join(parts, " "), b, it.line)
			for _, n := range nested {
				items(n, prefix+"– ")
			}
		}
	}
	for _, b := range bs {
		c.line = b.line
		c.liCites = 0
		switch b.kind {
		case "list":
			items(b, "")
		case "para", "heading":
			for _, ln := range strings.Split(b.text, "\n") {
				c.liCites = 0
				add(c.inline(ln), b, b.line)
			}
		case "hr", "comment":
		default:
			c.note("references-block", b.kind+" in 参照 kept as text")
			add(Esc(strings.TrimSpace(b.src)), b, b.line)
		}
	}
	return out
}

// summaryFrom picks the first paragraph: as written when it is short and plain,
// else its first two sentences as text.
func summaryFrom(p *Page, title string) string {
	var first *Block
	var walk func(ss []*Sec)
	walk = func(ss []*Sec) {
		for _, s := range ss {
			if first != nil || s.Role == "summary" || s.Role == "checkpoints" || s.Role == "sources" || s.Role == "references" || s.ID == "meta" {
				continue
			}
			for _, b := range s.Blocks {
				if b.Kind == "p" && !strings.HasPrefix(b.HTML, "<p><strong>") && strings.TrimSpace(PlainText(b.HTML)) != "" {
					first = b
					break
				}
			}
			walk(s.subs())
		}
	}
	walk(p.Secs)
	if first != nil {
		inner := strings.TrimSuffix(strings.TrimPrefix(first.HTML, "<p>"), "</p>")
		plain := PlainText(inner)
		if !strings.Contains(inner, "<a ") && !strings.ContainsRune(inner, phOpen) && len(Sentences(plain)) <= 2 && utf8.RuneCountInString(plain) <= 200 {
			return strings.ReplaceAll(inner, "\n", " ")
		}
		plain = PlainText(p.linkTexts(inner))
		if s := SummaryText(plain); s != "" {
			return Esc(s)
		}
	}
	if asciiOr(title, "") != "" {
		return Esc("Notes on " + title + ".")
	}
	return Esc(title + "についてのメモ．")
}

var phRe = regexp.MustCompile("\uE000\\d+\uE001")

// linkTexts replaces link placeholders by their texts (for generated plain text).
func (p *Page) linkTexts(s string) string {
	return phRe.ReplaceAllStringFunc(s, func(m string) string {
		n, _ := strconv.Atoi(strings.Trim(m, string([]rune{phOpen, phClose})))
		if n >= 0 && n < len(p.Links) {
			return p.Links[n].Text
		}
		return ""
	})
}

var markerRe = regexp.MustCompile(`\[(注[^\]]*|\d+)\]|［未解決］`)

// projectPoints generates 3 to 6 要点 from the first sentence of the role sections.
func projectPoints(p *Page) []string {
	var pts []string
	firstSentence := func(s *Sec) string {
		var bs []*Block
		bs = append(bs, s.Blocks...)
		for _, k := range s.subs() {
			bs = append(bs, k.Blocks...)
		}
		for _, b := range bs {
			if b.Kind == "p" && strings.HasPrefix(b.HTML, "<p><strong>") {
				continue
			}
			if b.Kind == "pre" || b.Kind == "table" || b.Kind == "math" || b.Kind == "aside" {
				continue
			}
			t := PlainText(p.resolve(b.HTML))
			if b.Kind == "list" {
				t = FirstItem(p.resolve(b.HTML))
			}
			t = strings.TrimSpace(markerRe.ReplaceAllString(t, ""))
			if ss := Sentences(t); len(ss) > 0 {
				x := ss[0]
				if rs := []rune(x); len(rs) > 120 {
					x = string(rs[:120]) + "…"
				}
				return x
			}
		}
		return ""
	}
	for _, role := range []string{"goal", "scope", "requirements", "design", "risks", "milestones", "progress"} {
		for _, s := range p.Secs {
			if s.Role == role && len(pts) < 6 {
				if t := firstSentence(s); t != "" {
					pts = append(pts, kb.RoleHeading(role)+": "+t)
				}
				break
			}
		}
	}
	for _, s := range p.Secs {
		if len(pts) >= 3 {
			break
		}
		if s.Role == "part" && s.ID != "meta" {
			if t := firstSentence(s); t != "" {
				pts = append(pts, PlainText(s.Heading)+": "+t)
			}
		}
	}
	for len(pts) < 3 {
		pts = append(pts, "この計画の要点は取り込み時に生成できなかったので，書き直しが必要である．")
	}
	return pts
}

// notePath builds the page path from the prefix and the vault-relative path.
func notePath(prefix, rel string) string {
	var segs []string
	for _, s := range strings.Split(strings.Trim(prefix, "/"), "/") {
		if s = cleanSeg(s); s != "" {
			segs = append(segs, s)
		}
	}
	parts := strings.Split(strings.TrimSuffix(rel, path.Ext(rel)), "/")
	for _, s := range parts {
		if s = cleanSeg(s); s != "" {
			segs = append(segs, s)
		}
	}
	out := strings.Join(segs, "/")
	if utf8.RuneCountInString(out) > 400 {
		out = string([]rune(out)[:400])
		out = strings.TrimRight(out, "/ ")
	}
	return out
}

func cleanSeg(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > 100 {
		s = strings.TrimSpace(string([]rune(s)[:100]))
	}
	return s
}
