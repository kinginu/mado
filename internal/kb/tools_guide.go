package kb

import (
	_ "embed"
	"fmt"
	"sort"
	"strings"

	"github.com/kinginu/mado/internal/prompts"
)

// The writing guide models fetch with the guide tool (DESIGN §33.19): excerpts of the page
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

var guideTopics = map[string]guideTopic{
	"workflow": {"the tools in order: outline, map, read, patch", func() string { return prompts.KBGuideWorkflow }},
	"types":    {"the page types and their skeletons", guideTypes},
	"page": {"article, header, sections, ids and roles", func() string {
		return excerpt("## Page and sections", "Roles and their fixed headings")
	}},
	"headings": {"the fixed headings per role", func() string {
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
		return excerpt("**Why the figure description", "**Why widgets are") + "\n" + excerpt("## Inline SVG", "## Diagrams (draw.io)")
	}},
	"diagrams": {"draw.io diagrams as text in pre data-diagram", func() string {
		return excerpt("## Diagrams (draw.io)", "## Per-user state")
	}},
	"widgets": {"interactive figures in template data-widget", func() string {
		return excerpt("**Why widgets are", "## Inline elements")
	}},
	"records": {"embedding records and page lists in a page", func() string {
		return prompts.KBGuideRecords
	}},
	"basis": {"the basis of statements: settled, observed, hypothesis, corrections", func() string {
		return excerpt("## Basis of statements", "## Inline elements")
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
		b.WriteString("guide topics (topic=<name>):\n")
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
		b.WriteString(prompts.KBGuideEmptyPage)
		b.WriteString(t.SkeletonHTML("タイトル", ""))
	}
	return b.String()
}

// ProblemCodes lists every checker problem code (the UI maps each to Japanese text).
func ProblemCodes() []string {
	out := make([]string, 0, len(prompts.KBProblemRules))
	for c := range prompts.KBProblemRules {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func guideProblems() string {
	var codes []string
	for c := range prompts.KBProblemRules {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	var b strings.Builder
	b.WriteString("Checker problem codes (errors refuse the save; warnings do not):\n")
	for _, c := range codes {
		fmt.Fprintf(&b, "%s: %s\n", c, prompts.KBProblemRules[c])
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
		if r, ok := prompts.KBProblemRules[c]; ok {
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
