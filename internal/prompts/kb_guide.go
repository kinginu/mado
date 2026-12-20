package prompts

import "strconv"

// The knowledge tools' texts. guide's other topics are excerpts of
// docs/page-vocabulary.md, cut by internal/kb/tools_guide.go.

// KBResultCap is the most a hub tool result carries before its continuation marker.
const KBResultCap = 16 << 10

// KBGuideWorkflow is guide topic=workflow.
var KBGuideWorkflow = `Workflow with the hub tools:
1. read handle=outline: the user's maps, one line per node. Start here; it is cheap.
2. read handle=map:<id>/<item>: a subtree with each node's page#section and its version.
3. read handle=page:<id>#<section>: the reader view; every section marker carries v=N, the version token for edits.
4. page_write op=patch page=<id> with section operations; quote the v=N you read, never invent one. A stale version answers with the current text: redo the edit on it.
5. New page: page_write op=create (type, page, path, title, item, sections, props). Read topic=type:<name> for its skeleton first. The header properties (状態 of a project, 日付 of a meeting) change with page_write op=header props={NAME: value}; mado lists them per folder, so keep them current instead of writing status tables.
6. Items: search store=items before map_write op=create; link a section to an item with map_write op=link.
7. Map structure (add, move, remove nodes, group kinds, cross-links): propose kind=map (topic=map-changes). The owner approves it; page content needs no approval.
8. A section's basis (topic=basis): page_write op=verify when you re-checked an observed one; op=correct when you overturn one, so history is kept. ` + RecordsBasis + `
Write in the fixed vocabulary (topics below). 要点 are complete statements; headings are short nouns.
A result over ` + strconv.Itoa(KBResultCap>>10) + ` KB ends with a marker: read handle=more:<h> cursor=<n> gives the rest. "not found" also covers what this session may not read.
[ask] marks content that needs the owner's approval: the read becomes a request and mado tells you the outcome.
`

// KBGuideRecords is guide topic=records.
const KBGuideRecords = "<figure><div data-record=\"REF\"></div><figcaption>caption</figcaption></figure>\n" +
	"REF is a record id (N) or type:NAME[@YYYY-MM-DD..YYYY-MM-DD] (the latest 50 of a type in that range).\n" +
	"A query after ? makes a live table: type:issue?status=active,waiting&amp;sort=-updated&amp;cols=number,title,status&amp;limit=100\n" +
	"(project=ID or project=* every project; a project-scoped type defaults to the page's project; KEY=v1,v2 keeps, KEY!=v1,v2 drops; view=map pins rows with number fields lat,lon or start_lat,start_lon).\n" +
	"The reader view shows the rows, subject to the record type's access label; an unknown REF is a warning.\n" +
	"<div data-pages=\"FOLDER?type=project&amp;sort=status&amp;cols=title,status,updated\"></div> in a figure lists pages with their header properties, live (. = this page's folder; recursive=1 adds sub-folders).\n"

// The counts the page checker warns outside of; the guide quotes them.
const (
	KBSummarySentencesMax = 2 // 概要
	KBPointsMin           = 3 // 要点
	KBPointsMax           = 6
)

// KBGuideEmptyPage leads the empty page in guide topic=type:<name>.
var KBGuideEmptyPage = "Empty page of this type (fill the sections; summary is one p of 1 to " + strconv.Itoa(KBSummarySentencesMax) +
	" sentences, checkpoints one ul of " + strconv.Itoa(KBPointsMin) + " to " + strconv.Itoa(KBPointsMax) + " points):\n"

// KBProblemRules are short, actionable rules per page checker code, with the guide
// topic; page_write results and guide topic=problems quote them.
var KBProblemRules = map[string]string{
	"heading-text":            "a role's heading is fixed: write exactly the heading of that role (topic=headings)",
	"heading-missing":         "every section starts with its heading: h2 for a top-level section, h3 for a nested one (topic=page)",
	"heading-misplaced":       "h1 only in the header, h2 opens a top-level section, h3 a nested one (topic=page)",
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
	"summary-sentences":       "概要 is 1 to " + strconv.Itoa(KBSummarySentencesMax) + " sentences, so it stays a summary (a warning)",
	"checkpoints-shape":       "要点 is exactly one ul (topic=checkpoints)",
	"checkpoints-count":       "要点 has " + strconv.Itoa(KBPointsMin) + " to " + strconv.Itoa(KBPointsMax) + " points, enough to carry the topic and few enough to remember (a warning; topic=checkpoints)",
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
	"figure-media":            "a figure holds exactly one medium (topic=figures)",
	"figure-caption":          "a figure needs a figcaption after its medium (topic=figures)",
	"figure-desc":             "a figure needs p data-desc describing its meaning in words (topic=figures)",
	"figure-order":            "figure: medium, figcaption, then p data-desc (topic=figures)",
	"figure-extra":            "nothing else inside a figure (topic=figures)",
	"svg-element":             "only svg, g, rect, line, path, circle, text, tspan (topic=figures)",
	"svg-viewbox":             "svg needs a viewBox (topic=figures)",
	"link-malformed":          "href is item:ID, page:ID, page:ID#section, #section, attachment:NAME or record:N (topic=links)",
	"link-free-url":           "no free URLs in links; put web references in 出典 as cite (topic=citations)",
	"link-unsafe":             "this link target is not allowed (topic=links)",
	"link-item-unknown":       "the item does not exist: find it with search store=items or create it with map_write first",
	"link-page-unknown":       "the page does not exist (page:ID uses the page id)",
	"link-section-unknown":    "the section id does not exist in that page",
	"link-attachment-unknown": "the attachment does not exist on this page",
	"cite-kind":               "cite data-kind is issue, pr, paper, book, web or session (topic=citations)",
	"cite-ref":                "data-ref does not fit its kind (topic=citations)",
	"cite-misplaced":          "cite only inside a li of 出典 (topic=citations)",
	"cite-repeated":           "at most one cite per li (topic=citations)",
	"item-id":                 "data-item holds item ids [a-z0-9][a-z0-9-]* separated by spaces",
	"item-unknown":            "the item does not exist: find it with search store=items or create it with map_write first",
	"type-missing":            "article needs data-type (topic=types)",
	"type-unknown":            "unknown page type (topic=types)",
	"type-mismatch":           "a page keeps its type",
	"header":                  "header: h1, then at most one dl of properties (topic=page)",
	"header-h1":               "header starts with h1 (topic=page)",
	"header-dl":               "header properties are one dl (topic=page)",
	"property-unknown":        "this property is not one of the type's (topic=type:<name>)",
	"record-misplaced":        "div data-record/data-pages only as a figure's medium (topic=records)",
	"record-content":          "div data-record/data-pages is empty (topic=records)",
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
	"basis":                   "the basis attributes of a section: data-basis settled|observed|hypothesis and the facts of an observation (topic=basis)",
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
	"diagram-xml":             "one mxGraphModel (topic=diagrams)",
	"widget-height":           "a widget needs data-height in px (topic=widgets)",
	"widget-load":             "a widget loads nothing: inline scripts only, no forms or frames (topic=widgets)",
	"widget-foreign-raw":      "no script or style inside SVG or MathML in a widget (topic=widgets)",
	"widget-template":         "no nested template in a widget (topic=widgets)",
	"widget-empty":            "the widget is empty (topic=widgets)",
}

// KBOutlineLegend is the outline's first line; constant, so it caches.
const KBOutlineLegend = "Outline of the user's maps. Each line: item id, label; indent = child of the line above; " +
	"{alt|seq|parts|A ⇄ B} = how its children relate; p = has a page; u = the person has unread text there; " +
	"k/v = the person knows / vaguely knows it; [ask] = reading needs the owner's approval; " +
	"(+N) = N descendants not shown (read handle=map:MAP/ITEM shows them); " +
	"a project map (| kind project) shows status=… per node, none meaning unverified or todo."
