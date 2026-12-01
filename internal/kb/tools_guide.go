package kb

import (
	_ "embed"
	"fmt"
	"sort"
	"strings"
)

// The writing guide models fetch with kb_guide (DESIGN §33.19): excerpts of the page
// vocabulary and the page types, generated from the embedded copy of
// docs/page-vocabulary.md and the type files, so it cannot drift from them.

//go:generate cp ../../docs/page-vocabulary.md tools_vocabulary.md

//go:embed tools_vocabulary.md
var vocabularyDoc string

// VocabularyDoc is the embedded copy of docs/page-vocabulary.md (a test keeps it equal).
func VocabularyDoc() string { return vocabularyDoc }

// excerpt is the part of the vocabulary from the line starting with from up to the
// line starting with to (exclusive; "" = the end).
func excerpt(from, to string) string {
	i := lineStart(vocabularyDoc, from, 0)
	if i < 0 {
		return ""
	}
	j := len(vocabularyDoc)
	if to != "" {
		if k := lineStart(vocabularyDoc, to, i+1); k >= 0 {
			j = k
		}
	}
	return strings.TrimSpace(vocabularyDoc[i:j]) + "\n"
}

func lineStart(doc, prefix string, from int) int {
	for i := from; i < len(doc); {
		if (i == 0 || doc[i-1] == '\n') && strings.HasPrefix(doc[i:], prefix) {
			return i
		}
		n := strings.IndexByte(doc[i:], '\n')
		if n < 0 {
			break
		}
		i += n + 1
	}
	return -1
}

// guideTopic is one topic: a one-line summary and its text.
type guideTopic struct {
	summary string
	text    func() string
}

const guideWorkflow = `Workflow with the knowledge tools:
1. kb_outline: the user's maps, one line per node. Start here; it is cheap.
2. kb_map map=<id> root=<item>: a subtree with each node's page#section and its version.
3. kb_read page=<id> section=<id>: the reader view; every section marker carries v=N, the version token for edits.
4. kb_patch page=<id> with section operations; quote the v=N you read, never invent one. A stale version answers with the current text: redo the edit on it.
5. New page: kb_page_create (type, id, path, title, item, sections). Read topic=type:<name> for its skeleton first.
6. Items: kb_item find before create; link a section to an item with kb_item op=link.
7. Map structure (add, move, remove nodes, group kinds, cross-links): kb_propose. The owner approves it; page content needs no approval.
Write in the fixed vocabulary (topics below). 要点 are complete statements; headings are short nouns.
A result over 16 KB ends with a handle: kb_more handle=… gives the rest. "not found" also covers what this session may not read.
[ask] marks content that needs the owner's approval: the read becomes a request and mado tells you the outcome.
`

var guideTopics = map[string]guideTopic{
	"workflow": {"the tools in order: outline, map, read, patch", func() string { return guideWorkflow }},
	"types":    {"the page types and their skeletons", guideTypes},
	"page": {"article, header, sections, ids and roles", func() string {
		return excerpt("## Page and sections", "Roles and their fixed headings")
	}},
	"headings": {"the fixed headings per role and the heading rule", func() string {
		return excerpt("Roles and their fixed headings", "### 要点")
	}},
	"checkpoints": {"the 要点 rule with a good and a bad point", func() string {
		return excerpt("### 要点", "**想起モード")
	}},
	"blocks": {"paragraphs, lists, tables, code, callouts, display math", func() string {
		return excerpt("## Block elements", "**Why no spans")
	}},
	"links": {"inline elements and item:, page:, #section, attachment: links", func() string {
		return excerpt("## Inline elements", "**Why math is TeX")
	}},
	"math": {"TeX in span and div class=\"math\"", func() string {
		return "Inline: <span class=\"math\">\\log_2 N</span>. Display: <div class=\"math\">TeX</div> as a block.\n" +
			excerpt("**Why math is TeX", "## References and attachments")
	}},
	"figures": {"figures, captions, descriptions, inline SVG", func() string {
		return excerpt("**Why the figure description", "**Why widgets are") + "\n" + excerpt("## Inline SVG", "## Per-user state")
	}},
	"widgets": {"interactive figures in template data-widget", func() string {
		return excerpt("**Why widgets are", "## Inline elements")
	}},
	"records": {"embedding life-log records in a page", func() string {
		return "<figure><div data-record=\"REF\"></div><figcaption>caption</figcaption></figure>\n" +
			"REF is a record id (N) or type:NAME[@YYYY-MM-DD..YYYY-MM-DD] (the latest 50 of a type in that range).\n" +
			"The reader view shows the rows, subject to the record type's access label; an unknown REF is a warning.\n"
	}},
	"citations": {"出典 and typed references (cite data-kind data-ref), attachments", func() string {
		return excerpt("## References and attachments", "## Inline SVG")
	}},
	"problems": {"checker problem codes and how to fix them", guideProblems},
}

// GuideTopics lists the topic names, sorted, then type:<name> per page type.
func GuideTopics() []string {
	var out []string
	for k := range guideTopics {
		out = append(out, k)
	}
	sort.Strings(out)
	for _, t := range PageTypes() {
		out = append(out, "type:"+t.Name)
	}
	return out
}

// Guide returns one topic; "" lists the topics.
func Guide(topic string) (string, error) {
	topic = strings.TrimSpace(topic)
	if topic == "" || topic == "index" {
		var b strings.Builder
		b.WriteString("kb_guide topics (topic=<name>):\n")
		names := GuideTopics()
		for _, n := range names {
			if t, ok := guideTopics[n]; ok {
				fmt.Fprintf(&b, "- %s: %s\n", n, t.summary)
			}
		}
		var types []string
		for _, t := range PageTypes() {
			types = append(types, "type:"+t.Name)
		}
		fmt.Fprintf(&b, "- %s: one page type's skeleton and an empty page\n", strings.Join(types, ", "))
		return b.String(), nil
	}
	if name, ok := strings.CutPrefix(topic, "type:"); ok {
		t, found := LookupPageType(name)
		if !found {
			return "", errorf("no page type %q; topic=types lists them", name)
		}
		return guideType(t, true), nil
	}
	if t, ok := LookupPageType(topic); ok {
		return guideType(t, true), nil
	}
	if t, ok := guideTopics[topic]; ok {
		return t.text(), nil
	}
	return "", errorf("no topic %q: one of %s", topic, strings.Join(GuideTopics(), ", "))
}

func guideTypes() string {
	var b strings.Builder
	b.WriteString("Page types (skeleton in order; ? optional, * repeatable, (nest: …) roles of nested sections):\n")
	for _, t := range PageTypes() {
		b.WriteString(guideType(t, false))
	}
	return b.String()
}

func guideType(t *PageType, full bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s): %s\n", t.Name, t.Title, t.Description)
	if len(t.Properties) > 0 {
		fmt.Fprintf(&b, "  header properties: %s\n", strings.Join(t.Properties, ", "))
	}
	for _, e := range t.Skeleton {
		mark := ""
		switch {
		case e.Repeat && !e.Required:
			mark = "*"
		case e.Repeat:
			mark = "+"
		case !e.Required:
			mark = "?"
		}
		line := fmt.Sprintf("  %s%s %s", e.Role, mark, e.Heading)
		if len(e.Nest) > 0 {
			line += " (nest: " + strings.Join(e.Nest, ", ") + ")"
		}
		if e.MinParts > 0 {
			line += fmt.Sprintf(" (at least %d parts)", e.MinParts)
		}
		if e.Hint != "" && full {
			line += " — " + e.Hint
		}
		b.WriteString(line + "\n")
	}
	if full {
		b.WriteString("Empty page of this type (fill the sections; summary is one p of 1 to 2 sentences, checkpoints one ul of 3 to 6 points):\n")
		b.WriteString(t.SkeletonHTML("タイトル", ""))
	}
	return b.String()
}

// problemRules are short, actionable rules per checker code, with the guide topic.
var problemRules = map[string]string{
	"heading-text":            "a role's heading is fixed: write exactly the heading of that role (topic=headings)",
	"heading-missing":         "every section starts with its heading: h2 for a top-level section, h3 for a nested one (topic=page)",
	"heading-misplaced":       "h1 only in the header, h2 opens a top-level section, h3 a nested one (topic=page)",
	"heading-style":           "headings are short nouns: no trailing particle, no verb or copula ending, no punctuation, at most 16 characters (topic=headings)",
	"heading-empty":           "write the heading text (topic=headings)",
	"role-missing":            "every section needs data-role (topic=page)",
	"role-unknown":            "data-role must be one of the vocabulary's roles or part (topic=headings)",
	"role-type":               "this role is not in the page type's skeleton (topic=type:<name>)",
	"skeleton-order":          "sections follow the type's skeleton order (topic=type:<name>)",
	"section-missing":         "a required section of the type is missing (topic=type:<name>)",
	"section-repeated":        "this role may appear once (topic=type:<name>)",
	"section-id":              "a section id is [a-z][a-z0-9-]* (topic=page)",
	"duplicate-id":            "section and figure ids are unique in the page",
	"nest-depth":              "sections nest one level only",
	"nest-role":               "nested sections are part or example as the type allows (topic=type:<name>)",
	"part-position":           "a top-level part comes after the summary and checkpoints (topic=type:<name>)",
	"parts-few":               "this section wants more part sections (topic=type:<name>)",
	"summary-shape":           "概要 is exactly one p (topic=page)",
	"summary-sentences":       "概要 is 1 to 2 sentences",
	"checkpoints-shape":       "要点 is exactly one ul (topic=checkpoints)",
	"checkpoints-count":       "要点 has 3 to 6 points (topic=checkpoints)",
	"point-statement":         "each 要点 is a complete statement with the fact itself, not a topic or a count of things (topic=checkpoints)",
	"sources-shape":           "出典 is one ul; each li has free text and at most one cite (topic=citations)",
	"empty-section":           "the section has only its heading; fill it before the page is done",
	"unknown-element":         "only the vocabulary's elements are allowed (topic=blocks, topic=links)",
	"misplaced-element":       "this element is not allowed here (topic=blocks)",
	"text-not-allowed":        "wrap text in p, li or another block (topic=blocks)",
	"unknown-attribute":       "only the attributes the vocabulary lists are allowed",
	"style-attribute":         "no style attributes",
	"event-attribute":         "no event attributes",
	"class-value":             "class is only math (span, div) and the SVG classes (topic=figures)",
	"attribute-value":         "the attribute's value is not allowed",
	"pre-code":                "pre holds exactly one code with plain text (topic=blocks)",
	"th-scope":                "every th has scope=col or scope=row (topic=blocks)",
	"table-span":              "no colspan or rowspan; split the table or use a dl (topic=blocks)",
	"table-cells":             "every row has the same number of cells (topic=blocks)",
	"table-shape":             "table: optional caption, thead, tbody with tr (topic=blocks)",
	"aside-kind":              "aside has data-kind caution, tip or note (topic=blocks)",
	"dl-shape":                "dl holds dt/dd pairs (topic=blocks)",
	"math-class":              "math is span class=\"math\" inline or div class=\"math\" as a block (topic=math)",
	"math-empty":              "write the TeX source (topic=math)",
	"tex-braces":              "the TeX braces do not balance (topic=math)",
	"figure-media":            "a figure holds exactly one svg, template data-widget or div data-record (topic=figures)",
	"figure-caption":          "a figure needs a figcaption after its medium (topic=figures)",
	"figure-desc":             "a figure needs p data-desc describing its meaning in words (topic=figures)",
	"figure-order":            "figure: medium, figcaption, then p data-desc (topic=figures)",
	"figure-extra":            "nothing else inside a figure (topic=figures)",
	"svg-element":             "only svg, g, rect, line, path, circle, text, tspan (topic=figures)",
	"svg-viewbox":             "svg needs a viewBox (topic=figures)",
	"link-malformed":          "href is item:ID, page:ID, page:ID#section, #section or attachment:NAME (topic=links)",
	"link-free-url":           "no free URLs in links; put web references in 出典 as cite (topic=citations)",
	"link-unsafe":             "this link target is not allowed (topic=links)",
	"link-item-unknown":       "the item does not exist: find or create it with kb_item first",
	"link-page-unknown":       "the page does not exist (page:ID uses the page id)",
	"link-section-unknown":    "the section id does not exist in that page",
	"link-attachment-unknown": "the attachment does not exist on this page",
	"cite-kind":               "cite data-kind is issue, pr, paper, book, web or session (topic=citations)",
	"cite-ref":                "data-ref does not fit its kind (topic=citations)",
	"cite-misplaced":          "cite only inside a li of 出典 (topic=citations)",
	"cite-repeated":           "at most one cite per li (topic=citations)",
	"item-id":                 "data-item holds item ids [a-z0-9][a-z0-9-]* separated by spaces",
	"item-unknown":            "the item does not exist: find or create it with kb_item first",
	"type-missing":            "article needs data-type (topic=types)",
	"type-unknown":            "unknown page type (topic=types)",
	"type-mismatch":           "a page keeps its type",
	"header":                  "header: h1, then at most one dl of properties (topic=page)",
	"header-h1":               "header starts with h1 (topic=page)",
	"header-dl":               "header properties are one dl (topic=page)",
	"property-unknown":        "this property is not one of the type's (topic=type:<name>)",
	"record-misplaced":        "div data-record only as a figure's medium (topic=records)",
	"record-content":          "div data-record is empty (topic=records)",
	"record-unknown":          "the record or type does not exist (topic=records)",
	"widget-misplaced":        "template data-widget only as a figure's medium (topic=widgets)",
	"parse-mismatch":          "write explicit, properly nested tags (no implied tbody, no p around lists)",
	"unclosed":                "close every element explicitly",
	"end-tag-mismatch":        "end tags must match the open element",
	"self-closing":            "no self-closing tags outside SVG",
	"stray-end-tag":           "remove the end tag that has no open element",
	"article":                 "the page is exactly one article (topic=page)",
	"text-outside-article":    "nothing outside the article (topic=page)",
	"comment":                 "no comments",
	"doctype":                 "a page is a fragment: no doctype",
	"encoding":                "the page is UTF-8",
	"control-char":            "no control characters",
	"parse":                   "the HTML could not be read",
	"too-large":               "the page is too large; split it",
	"too-deep":                "elements nest too deeply",
	"unstable":                "the page does not read back the same; write explicit, properly nested tags",
	"duplicate-attribute":     "each attribute once per element",
	"attribute-too-long":      "the attribute value is too long",
	"property-repeated":       "each header property once (topic=page)",
	"desc-misplaced":          "p data-desc only inside a figure (topic=figures)",
	"code-lang":               "data-lang only on the code of a pre: a language name (topic=blocks)",
	"img-misplaced":           "img only as a figure's medium (topic=figures)",
	"img-src":                 "img src is attachment:NAME (topic=figures)",
	"img-alt":                 "img needs a short alt saying what it shows (topic=figures)",
	"img-size":                "img width and height are pixel counts (topic=figures)",
	"img-type":                "an image attachment is PNG, JPEG, WebP, GIF or AVIF (topic=figures)",
	"img-attachment-unknown":  "the image is not an attachment of this page; upload it first",
	"svg-defs":                "defs sits directly in the svg and each child has an id (topic=figures)",
	"svg-id":                  "an SVG id is [A-Za-z][A-Za-z0-9_-]* (topic=figures)",
	"svg-id-misplaced":        "only children of defs carry an id (topic=figures)",
	"svg-id-duplicate":        "SVG ids are unique within a figure (topic=figures)",
	"svg-stroke":              "stroke attributes are plain numbers within bounds (topic=figures)",
	"svg-transform":           "transform is a list of translate, scale, rotate or matrix with numbers (topic=figures)",
	"clip-ref":                "clip-path is url(#id) of a clipPath in the same figure's defs (topic=figures)",
	"use-href":                "use has href=\"#id\" of the same figure (topic=figures)",
	"use-target":              "use names a drawable element in the same figure's defs (topic=figures)",
	"use-cycle":               "use must not refer to itself, directly or not (topic=figures)",
	"use-depth":               "use nests too deeply (topic=figures)",
	"use-count":               "too many use elements in the figure or page (topic=figures)",
	"widget-attr":             "template only with data-widget (topic=widgets)",
	"widget-height":           "a widget needs data-height in px (topic=widgets)",
	"widget-load":             "a widget loads nothing: inline scripts only, no forms or frames (topic=widgets)",
	"widget-foreign-raw":      "no script or style inside SVG or MathML in a widget (topic=widgets)",
	"widget-template":         "no nested template in a widget (topic=widgets)",
	"widget-empty":            "the widget is empty (topic=widgets)",
}

// ProblemCodes lists every checker problem code (the UI maps each to Japanese text).
func ProblemCodes() []string {
	out := make([]string, 0, len(problemRules))
	for c := range problemRules {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func guideProblems() string {
	var codes []string
	for c := range problemRules {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	var b strings.Builder
	b.WriteString("Checker problem codes (errors refuse the save; warnings do not):\n")
	for _, c := range codes {
		fmt.Fprintf(&b, "%s: %s\n", c, problemRules[c])
	}
	return b.String()
}

// FormatProblems renders checker problems for a model: one line each (severity,
// section, line, code, message), then the rule of every code once.
func FormatProblems(ps []Problem) string {
	var b strings.Builder
	errs, warns := 0, 0
	var codes []string
	for _, p := range ps {
		if p.Severity == "warning" {
			warns++
		} else {
			errs++
		}
		sec := p.Section
		if sec == "" {
			sec = "-"
		}
		fmt.Fprintf(&b, "%s section=%s line=%d %s: %s\n", p.Severity, sec, p.Line, p.Code, p.Message)
		if p.Code != "" && !contains(codes, p.Code) {
			codes = append(codes, p.Code)
		}
	}
	head := fmt.Sprintf("%d error(s), %d warning(s)\n", errs, warns)
	var rules []string
	for _, c := range codes {
		if r, ok := problemRules[c]; ok {
			rules = append(rules, "- "+c+": "+r)
		}
	}
	if len(rules) > 0 {
		b.WriteString("rules:\n" + strings.Join(rules, "\n") + "\n")
	}
	return head + b.String()
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
