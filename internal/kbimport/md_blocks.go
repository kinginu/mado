package kbimport

import (
	"regexp"
	"strconv"
	"strings"
)

// A small Markdown block parser for Obsidian notes: enough of CommonMark and the
// Obsidian extensions (callouts, $$ math, %% comments, footnotes, block ids) to keep
// the structure, with source line numbers for the report.

type mdBlock struct {
	kind  string // heading para list code math quote table hr html fndef comment
	line  int
	level int    // heading level
	text  string // heading or paragraph inline source
	src   string // the raw source lines
	lang  string // code
	code  string // code or math body

	ordered bool
	start   int
	items   []*mdItem

	kids             []*mdBlock // quote
	callout, ctitle  string
	head             []string // table
	rows             [][]string
	fnID             string
	setextUnderlined bool
}

type mdItem struct {
	line   int
	task   string // "", " " (open) or "x" (done)
	blocks []*mdBlock
}

var (
	fenceRe   = regexp.MustCompile("^( {0,3})(`{3,}|~{3,})\\s*([^`\\s]*)?.*$")
	headingRe = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?))?[ \t]*$`)
	hrRe      = regexp.MustCompile(`^ {0,3}([-*_])([ \t]*([-*_]))+[ \t]*$`)
	listRe    = regexp.MustCompile(`^([ \t]*)([-*+]|\d{1,9}[.)])([ \t]+|$)(.*)$`)
	delimRe   = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$`)
	htmlRe    = regexp.MustCompile(`^ {0,3}<(/?[A-Za-z][A-Za-z0-9-]*[\s/>]|/?[A-Za-z][A-Za-z0-9-]*$|!--)`)
	fnDefRe   = regexp.MustCompile(`^\[\^([^\]\s]+)\]:[ \t]?(.*)$`)
	taskRe    = regexp.MustCompile(`^\[([ xX])\][ \t]+`)
	calloutRe = regexp.MustCompile(`^\[!([A-Za-z-]+)\]([+-]?)[ \t]*(.*)$`)
)

func indentOf(s string) int {
	n := 0
	for _, r := range s {
		switch r {
		case ' ':
			n++
		case '\t':
			n += 4 - n%4
		default:
			return n
		}
	}
	return n
}

// dedent removes n columns of leading whitespace.
func dedent(s string, n int) string {
	col := 0
	for i, r := range s {
		if col >= n {
			return s[i:]
		}
		switch r {
		case ' ':
			col++
		case '\t':
			col += 4 - col%4
		default:
			return s[i:]
		}
	}
	return ""
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// parseMD parses lines; first is the line number of lines[0].
func parseMD(lines []string, first int) []*mdBlock {
	var out []*mdBlock
	i := 0
	for i < len(lines) {
		ln := lines[i]
		no := first + i
		switch {
		case blank(ln):
			i++
		case strings.HasPrefix(strings.TrimSpace(ln), "%%"):
			j := i
			t := strings.TrimSpace(ln)[2:]
			if !strings.Contains(t, "%%") {
				for j = i + 1; j < len(lines) && !strings.Contains(lines[j], "%%"); j++ {
				}
			}
			end := min(j+1, len(lines))
			out = append(out, &mdBlock{kind: "comment", line: no, src: strings.Join(lines[i:end], "\n")})
			i = end
		case fenceRe.MatchString(ln):
			m := fenceRe.FindStringSubmatch(ln)
			ind, fence := len(m[1]), m[2]
			var body []string
			j := i + 1
			for ; j < len(lines); j++ {
				t := strings.TrimSpace(lines[j])
				if strings.HasPrefix(t, fence[:3]) && strings.Trim(t, fence[:1]) == "" && len(t) >= len(fence) {
					break
				}
				body = append(body, dedent(lines[j], ind))
			}
			end := min(j+1, len(lines))
			out = append(out, &mdBlock{kind: "code", line: no, lang: m[3], code: strings.Join(body, "\n"), src: strings.Join(lines[i:end], "\n")})
			i = end
		case strings.HasPrefix(strings.TrimSpace(ln), "$$"):
			t := strings.TrimSpace(ln)
			if len(t) > 4 && strings.HasSuffix(t, "$$") {
				out = append(out, &mdBlock{kind: "math", line: no, code: t[2 : len(t)-2], src: ln})
				i++
				continue
			}
			body := []string{t[2:]}
			j := i + 1
			for ; j < len(lines); j++ {
				if k := strings.Index(lines[j], "$$"); k >= 0 {
					body = append(body, lines[j][:k])
					break
				}
				body = append(body, lines[j])
			}
			end := min(j+1, len(lines))
			out = append(out, &mdBlock{kind: "math", line: no, code: strings.Join(body, "\n"), src: strings.Join(lines[i:end], "\n")})
			i = end
		case headingRe.MatchString(ln) && !strings.HasPrefix(strings.TrimSpace(ln), "#!"):
			m := headingRe.FindStringSubmatch(ln)
			text := strings.TrimRight(m[2], "#")
			text = strings.TrimSpace(text)
			out = append(out, &mdBlock{kind: "heading", line: no, level: len(m[1]), text: text, src: ln})
			i++
		case hrRe.MatchString(ln):
			out = append(out, &mdBlock{kind: "hr", line: no, src: ln})
			i++
		case strings.HasPrefix(strings.TrimLeft(ln, " "), ">") && indentOf(ln) < 4:
			var body []string
			j := i
			for ; j < len(lines) && strings.HasPrefix(strings.TrimLeft(lines[j], " "), ">"); j++ {
				t := strings.TrimLeft(lines[j], " ")[1:]
				t = strings.TrimPrefix(t, " ")
				body = append(body, t)
			}
			b := &mdBlock{kind: "quote", line: no, src: strings.Join(lines[i:j], "\n")}
			if len(body) > 0 {
				if m := calloutRe.FindStringSubmatch(strings.TrimSpace(body[0])); m != nil {
					b.callout, b.ctitle = strings.ToLower(m[1]), m[3]
					body = body[1:]
					b.kids = parseMD(body, no+1)
				} else {
					b.kids = parseMD(body, no)
				}
			}
			out = append(out, b)
			i = j
		case i+1 < len(lines) && strings.Contains(ln, "|") && delimRe.MatchString(lines[i+1]) && strings.Contains(lines[i+1], "-"):
			b := &mdBlock{kind: "table", line: no, head: splitRow(ln)}
			j := i + 2
			for ; j < len(lines) && strings.Contains(lines[j], "|") && !blank(lines[j]); j++ {
				b.rows = append(b.rows, splitRow(lines[j]))
			}
			b.src = strings.Join(lines[i:j], "\n")
			out = append(out, b)
			i = j
		case listRe.MatchString(ln) && indentOf(ln) < 4:
			b, j := parseList(lines, i, first)
			out = append(out, b)
			i = j
		case fnDefRe.MatchString(ln):
			m := fnDefRe.FindStringSubmatch(ln)
			body := []string{m[2]}
			j := i + 1
			for ; j < len(lines); j++ {
				if blank(lines[j]) {
					if j+1 < len(lines) && indentOf(lines[j+1]) >= 4 {
						body = append(body, "")
						continue
					}
					break
				}
				if indentOf(lines[j]) < 4 {
					break
				}
				body = append(body, dedent(lines[j], 4))
			}
			out = append(out, &mdBlock{kind: "fndef", line: no, fnID: m[1], text: strings.Join(body, "\n"), src: strings.Join(lines[i:j], "\n")})
			i = j
		case htmlRe.MatchString(ln):
			j := i
			for ; j < len(lines) && !blank(lines[j]); j++ {
			}
			src := strings.Join(lines[i:j], "\n")
			kind := "html"
			if strings.HasPrefix(strings.TrimSpace(src), "<!--") {
				kind = "comment"
			}
			out = append(out, &mdBlock{kind: kind, line: no, src: src, code: src})
			i = j
		case indentOf(ln) >= 4:
			var body []string
			j := i
			for ; j < len(lines) && (indentOf(lines[j]) >= 4 || blank(lines[j])); j++ {
				body = append(body, dedent(lines[j], 4))
			}
			for len(body) > 0 && blank(body[len(body)-1]) {
				body = body[:len(body)-1]
			}
			out = append(out, &mdBlock{kind: "code", line: no, code: strings.Join(body, "\n"), src: strings.Join(lines[i:j], "\n")})
			i = j
		default:
			j := i + 1
			for ; j < len(lines); j++ {
				l := lines[j]
				if blank(l) || interrupts(l) || isSetext(l) {
					break
				}
			}
			para := lines[i:j]
			// setext heading: a single paragraph line underlined with === or ---
			if j < len(lines) && len(para) == 1 && isSetext(lines[j]) {
				lvl := 2
				if strings.Contains(lines[j], "=") {
					lvl = 1
				}
				out = append(out, &mdBlock{kind: "heading", line: no, level: lvl, text: strings.TrimSpace(ln), src: ln + "\n" + lines[j]})
				i = j + 1
				continue
			}
			if j < len(lines) && strings.Trim(strings.TrimSpace(lines[j]), "=") == "" && !blank(lines[j]) {
				para = append(para, lines[j]) // a stray === line is text
				j++
			}
			trimmed := make([]string, len(para))
			for k, l := range para {
				trimmed[k] = strings.TrimLeft(l, " \t")
			}
			out = append(out, &mdBlock{kind: "para", line: no, text: strings.Join(trimmed, "\n"), src: strings.Join(para, "\n")})
			i = j
		}
	}
	return out
}

func isSetext(l string) bool {
	t := strings.TrimSpace(l)
	return t != "" && (strings.Trim(t, "=") == "" || strings.Trim(t, "-") == "" && len(t) >= 2)
}

// interrupts reports whether a line starts a new block inside a paragraph.
func interrupts(l string) bool {
	t := strings.TrimSpace(l)
	if indentOf(l) >= 4 {
		return false
	}
	return headingRe.MatchString(l) && !strings.HasPrefix(t, "#!") || fenceRe.MatchString(l) || strings.HasPrefix(t, ">") ||
		strings.HasPrefix(t, "$$") || hrRe.MatchString(l) && !isSetext(l) || listRe.MatchString(l) || htmlRe.MatchString(l)
}

// splitRow splits a table row on unescaped pipes outside code spans.
func splitRow(l string) []string {
	t := strings.TrimSpace(l)
	t = strings.TrimPrefix(t, "|")
	if strings.HasSuffix(t, "|") && !strings.HasSuffix(t, `\|`) {
		t = t[:len(t)-1]
	}
	var cells []string
	var b strings.Builder
	code := false
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case c == '\\' && i+1 < len(t) && t[i+1] == '|':
			b.WriteByte('|')
			i++
		case c == '`':
			code = !code
			b.WriteByte(c)
		case c == '|' && !code:
			cells = append(cells, strings.TrimSpace(b.String()))
			b.Reset()
		default:
			b.WriteByte(c)
		}
	}
	cells = append(cells, strings.TrimSpace(b.String()))
	return cells
}

type marker struct {
	indent  int // columns before the marker
	content int // column where the content starts
	ordered bool
	bullet  byte
	num     int
	rest    string
}

func listMarker(l string) (marker, bool) {
	m := listRe.FindStringSubmatch(l)
	if m == nil {
		return marker{}, false
	}
	mk := marker{indent: indentOf(m[1]), rest: m[4]}
	sp := len(m[3])
	if sp > 4 || m[4] == "" {
		sp = 1
	}
	mk.content = mk.indent + len(m[2]) + sp
	if c := m[2][len(m[2])-1]; c == '.' || c == ')' {
		mk.ordered = true
		mk.num, _ = strconv.Atoi(m[2][:len(m[2])-1])
		mk.bullet = c
	} else {
		mk.bullet = m[2][0]
	}
	return mk, true
}

// parseList parses a list starting at lines[i]; returns the block and the next line.
func parseList(lines []string, i, first int) (*mdBlock, int) {
	mk0, _ := listMarker(lines[i])
	b := &mdBlock{kind: "list", line: first + i, ordered: mk0.ordered, start: mk0.num}
	j := i
	for j < len(lines) {
		mk, ok := listMarker(lines[j])
		if !ok || mk.ordered != mk0.ordered || mk.bullet != mk0.bullet || mk.indent >= mk0.content || mk.indent < mk0.indent-3 {
			break
		}
		start := j
		body := []string{mk.rest}
		j++
		for j < len(lines) {
			l := lines[j]
			if blank(l) {
				// continue only when the next non-blank line belongs to this item
				k := j + 1
				for k < len(lines) && blank(lines[k]) {
					k++
				}
				if k < len(lines) && indentOf(lines[k]) >= mk.content {
					for ; j < k; j++ {
						body = append(body, "")
					}
					continue
				}
				break
			}
			if indentOf(l) >= mk.content {
				body = append(body, dedent(l, mk.content))
				j++
				continue
			}
			if _, isItem := listMarker(l); isItem || interrupts(l) {
				break
			}
			body = append(body, strings.TrimLeft(l, " \t")) // lazy continuation
			j++
		}
		it := &mdItem{line: first + start}
		if m := taskRe.FindStringSubmatch(body[0]); m != nil {
			it.task = strings.ToLower(m[1])
			body[0] = body[0][len(m[0]):]
		}
		it.blocks = parseMD(body, first+start)
		b.items = append(b.items, it)
		b.src += strings.Join(lines[start:j], "\n") + "\n"
		// a blank line between items keeps the list going
		k := j
		for k < len(lines) && blank(lines[k]) {
			k++
		}
		if k < len(lines) && k > j {
			if mk2, ok := listMarker(lines[k]); ok && mk2.ordered == mk0.ordered && mk2.bullet == mk0.bullet && mk2.indent < mk0.content && mk2.indent >= mk0.indent-3 {
				j = k
			}
		}
	}
	b.src = strings.TrimRight(b.src, "\n")
	return b, j
}
