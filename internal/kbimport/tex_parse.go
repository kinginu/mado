package kbimport

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// A small TeX reader for the lecture-notes class: it builds a tree of text, commands
// with their arguments (by a signature table), groups, environments and math, keeping
// math and verbatim bodies as source text.

type tkind int

const (
	tText tkind = iota
	tCmd
	tGroup
	tEnv
	tMath
	tPar
	tAmp // & in a tabular
)

type tnode struct {
	kind    tkind
	text    string // text, math TeX, verbatim body
	name    string // command or environment
	star    bool
	bang    bool
	opts    [][]*tnode // optional arguments in order (nil when absent)
	rawOpts []string
	args    [][]*tnode
	raw     []string // the source of each mandatory argument
	kids    []*tnode // group or environment body
	display bool
	line    int
}

// signatures: s star, ! bang, o optional, m mandatory, p a parenthesised optional, v verbatim.
var texSig = map[string]string{
	"chapter": "som", "section": "som", "subsection": "som", "subsubsection": "som", "paragraph": "som",
	"label": "m", "cref": "m", "Cref": "m", "ref": "m", "eqref": "m", "labelcref": "m", "autoref": "m", "nameref": "m",
	"cite": "om", "index": "m", "term": "s!omo",
	"emph": "m", "textbf": "m", "textit": "m", "texttt": "m", "textsf": "m", "textrm": "m", "textsc": "m", "textup": "m",
	"underline": "m", "mbox": "m", "text": "m", "enquote": "m", "url": "m", "href": "mm", "footnote": "m",
	"sidenote": "m", "margin": "m", "source": "m", "tip": "m", "caution": "m", "input": "m", "include": "m", "caption": "om",
	"lessoninfo": "m", "SI": "omm", "si": "om", "num": "om", "SIrange": "ommm", "numrange": "ommm", "qty": "omm",
	"includegraphics": "om", "resizebox": "smmm", "scalebox": "mom", "texorpdfstring": "mm", "shortstack": "om",
	"multicolumn": "mmm", "multirow": "mmm", "cmidrule": "pm", "needspace": "m", "Needspace": "sm", "setlength": "mm",
	"hspace": "sm", "vspace": "sm", "addlinespace": "o", "iflangja": "mm", "ja": "m", "en": "m", "phantom": "m",
	"hphantom": "m", "vphantom": "m", "textsuperscript": "m", "textsubscript": "m", "hyperref": "om", "item": "o",
	"newcommand": "smom", "renewcommand": "smom", "providecommand": "smom", "DeclareMathOperator": "smm",
	"textcolor": "mm", "colorbox": "mm", "fbox": "m", "makebox": "oom", "parbox": "omm", "raisebox": "mom",
	"lstinline": "v", "verb": "v", "subfile": "m", "documentclass": "om", "usepackage": "om", "addbibresource": "m",
	"marginnote": "m", "footnotetext": "m", "textsl": "m", "textmd": "m", "textnormal": "m", "uline": "m",
	"definecolor": "mmm", "colorlet": "mm", "pagebreak": "o", "linebreak": "o", "nolinebreak": "o",
}

// envSig are the arguments after \begin{name}.
var envSig = map[string]string{
	"figure": "o", "figure*": "o", "table": "o", "table*": "o", "marginfigure": "o", "margintable": "o", "tabular": "om",
	"tabular*": "mom", "tabularx": "mom", "definition": "o", "example": "o", "note": "o", "keypoint": "o", "itemize": "o",
	"enumerate": "o", "description": "o", "minipage": "oom", "center": "", "quote": "", "quotation": "", "equation": "",
	"equation*": "", "align": "", "align*": "", "aligned": "o", "gather": "", "gather*": "", "multline": "", "multline*": "",
	"split": "", "cases": "", "array": "om", "subfigure": "om", "flushleft": "", "flushright": "", "small": "",
	"algorithmic": "o", "algorithm": "o", "theorem": "o", "lemma": "o", "proof": "o", "verbatim": "", "lstlisting": "o",
	"tikzpicture": "o", "document": "",
}

var mathEnvs = map[string]bool{"equation": true, "equation*": true, "align": true, "align*": true, "gather": true,
	"gather*": true, "multline": true, "multline*": true, "displaymath": true, "math": true}

var verbatimEnvs = map[string]bool{"lstlisting": true, "verbatim": true, "tikzpicture": true}

type texReader struct {
	s    string
	i    int
	line int
}

func parseTeX(src string) []*tnode {
	r := &texReader{s: src, line: 1}
	nodes, _ := r.until("")
	return nodes
}

func (r *texReader) eof() bool { return r.i >= len(r.s) }

func (r *texReader) peek() byte {
	if r.eof() {
		return 0
	}
	return r.s[r.i]
}

func (r *texReader) adv(n int) {
	for k := 0; k < n && r.i < len(r.s); k++ {
		if r.s[r.i] == '\n' {
			r.line++
		}
		r.i++
	}
}

// skipComment drops % to the end of the line and the newline with the next line's
// leading spaces, as TeX does.
func (r *texReader) skipComment() {
	for !r.eof() && r.s[r.i] != '\n' {
		r.i++
	}
	if !r.eof() {
		r.adv(1)
		for !r.eof() && (r.s[r.i] == ' ' || r.s[r.i] == '\t') {
			r.i++
		}
	}
}

// until parses nodes until stop: "}" (a group), "]" (an optional argument), "env:NAME"
// (\end{NAME}) or "" (the end). It returns whether stop was found.
func (r *texReader) until(stop string) ([]*tnode, bool) {
	var out []*tnode
	var text strings.Builder
	textLine := r.line
	flush := func() {
		if text.Len() > 0 {
			out = append(out, &tnode{kind: tText, text: text.String(), line: textLine})
			text.Reset()
		}
	}
	depthBracket := 0
	for !r.eof() {
		c := r.s[r.i]
		if text.Len() == 0 {
			textLine = r.line
		}
		switch {
		case c == '%':
			r.skipComment()
		case c == '}':
			if stop == "}" {
				r.adv(1)
				flush()
				return out, true
			}
			r.adv(1) // stray
		case c == ']' && stop == "]" && depthBracket == 0:
			r.adv(1)
			flush()
			return out, true
		case c == '[' && stop == "]":
			depthBracket++
			text.WriteByte(c)
			r.adv(1)
		case c == ']' && stop == "]":
			depthBracket--
			text.WriteByte(c)
			r.adv(1)
		case c == '{':
			flush()
			line := r.line
			r.adv(1)
			kids, _ := r.until("}")
			out = append(out, &tnode{kind: tGroup, kids: kids, line: line})
		case c == '$':
			flush()
			out = append(out, r.mathDollar())
		case c == '&':
			flush()
			out = append(out, &tnode{kind: tAmp, line: r.line})
			r.adv(1)
		case c == '~':
			text.WriteByte(' ')
			r.adv(1)
		case c == '\n':
			// a blank line ends the paragraph
			j := r.i + 1
			for j < len(r.s) && (r.s[j] == ' ' || r.s[j] == '\t') {
				j++
			}
			if j < len(r.s) && r.s[j] == '\n' {
				flush()
				out = append(out, &tnode{kind: tPar, line: r.line})
				for r.i < len(r.s) && (r.s[r.i] == '\n' || r.s[r.i] == ' ' || r.s[r.i] == '\t') {
					r.adv(1)
				}
				continue
			}
			text.WriteString(r.joinNewline())
			r.adv(1)
			for !r.eof() && (r.s[r.i] == ' ' || r.s[r.i] == '\t') {
				r.i++
			}
		case c == '\\':
			flush()
			n, end := r.command(stop)
			if end {
				return out, true
			}
			if n != nil {
				out = append(out, n)
			}
		default:
			_, w := utf8.DecodeRuneInString(r.s[r.i:])
			text.WriteString(r.s[r.i : r.i+w])
			r.i += w
		}
	}
	flush()
	return out, stop == ""
}

// joinNewline decides what a single newline becomes: nothing between Japanese
// characters, a space otherwise.
func (r *texReader) joinNewline() string {
	prev, _ := utf8.DecodeLastRuneInString(strings.TrimRight(r.s[:r.i], " \t"))
	j := r.i + 1
	for j < len(r.s) && (r.s[j] == ' ' || r.s[j] == '\t') {
		j++
	}
	next, _ := utf8.DecodeRuneInString(r.s[j:])
	if isCJK(prev) || isCJK(next) {
		return ""
	}
	return " "
}

func isCJK(r rune) bool {
	return r >= 0x3000 && r <= 0x30ff || r >= 0x3400 && r <= 0x9fff || r >= 0xf900 && r <= 0xfaff || r >= 0xff00 && r <= 0xffef
}

func (r *texReader) mathDollar() *tnode {
	line := r.line
	display := strings.HasPrefix(r.s[r.i:], "$$")
	d := "$"
	if display {
		d = "$$"
	}
	r.adv(len(d))
	start := r.i
	for !r.eof() {
		if r.s[r.i] == '\\' {
			r.adv(2)
			continue
		}
		if r.s[r.i] == '%' {
			r.skipComment()
			continue
		}
		if strings.HasPrefix(r.s[r.i:], d) {
			tex := r.s[start:r.i]
			r.adv(len(d))
			return &tnode{kind: tMath, text: stripTeXComments(tex), display: display, line: line}
		}
		r.adv(1)
	}
	return &tnode{kind: tMath, text: stripTeXComments(r.s[start:]), display: display, line: line}
}

// mathUntil reads math source until the closing delimiter.
func (r *texReader) mathUntil(close string) string {
	start := r.i
	for !r.eof() {
		if strings.HasPrefix(r.s[r.i:], close) {
			tex := r.s[start:r.i]
			r.adv(len(close))
			return stripTeXComments(tex)
		}
		if r.s[r.i] == '\\' {
			r.adv(2)
			continue
		}
		r.adv(1)
	}
	return stripTeXComments(r.s[start:])
}

func stripTeXComments(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for _, ln := range strings.SplitAfter(s, "\n") {
		cut := len(ln)
		for k := 0; k < len(ln); k++ {
			if ln[k] == '\\' {
				k++
				continue
			}
			if ln[k] == '%' {
				cut = k
				break
			}
		}
		b.WriteString(ln[:cut])
		if cut < len(ln) && strings.HasSuffix(ln, "\n") {
			b.WriteString(" ")
		}
	}
	return b.String()
}

// command reads one command at \; end is true at the \end of the awaited environment.
func (r *texReader) command(stop string) (*tnode, bool) {
	line := r.line
	r.adv(1)
	if r.eof() {
		return nil, false
	}
	c := r.s[r.i]
	if !isLetter(c) {
		r.adv(1)
		switch c {
		case '(':
			return &tnode{kind: tMath, text: r.mathUntil(`\)`), line: line}, false
		case '[':
			return &tnode{kind: tMath, text: r.mathUntil(`\]`), display: true, line: line}, false
		case '\\':
			r.skipSpaces()
			r.skipStar()
			if r.peek() == '[' {
				r.optional()
			}
			return &tnode{kind: tCmd, name: `\`, line: line}, false
		case '\n':
			return &tnode{kind: tText, text: " ", line: line}, false
		}
		return &tnode{kind: tCmd, name: string(c), line: line}, false
	}
	j := r.i
	for j < len(r.s) && isLetter(r.s[j]) {
		j++
	}
	name := r.s[r.i:j]
	r.i = j
	switch name {
	case "begin":
		r.skipSpaces()
		env := r.braceText()
		return r.environment(env, line), false
	case "end":
		r.skipSpaces()
		env := r.braceText()
		if stop == "env:"+env {
			return nil, true
		}
		return nil, false
	}
	n := &tnode{kind: tCmd, name: name, line: line}
	sig, known := texSig[name]
	if !known {
		r.skipSpaces()
		return n, false
	}
	for _, k := range sig {
		switch k {
		case 's':
			if r.peek() == '*' {
				n.star = true
				r.adv(1)
			}
		case '!':
			if r.peek() == '!' {
				n.bang = true
				r.adv(1)
			}
		case 'o':
			if r.peek() == '[' {
				n.opts = append(n.opts, r.optional())
			} else {
				n.opts = append(n.opts, nil)
			}
		case 'p':
			if r.peek() == '(' {
				for !r.eof() && r.s[r.i] != ')' {
					r.adv(1)
				}
				r.adv(1)
			}
		case 'm':
			r.skipSpaces()
			start := r.i
			if r.peek() == '{' {
				r.adv(1)
				kids, _ := r.until("}")
				n.args = append(n.args, kids)
				n.raw = append(n.raw, r.s[start+1:max(start+1, r.i-1)])
			} else if r.peek() == '\\' {
				k, _ := r.command("")
				n.args = append(n.args, []*tnode{k})
				n.raw = append(n.raw, r.s[start:r.i])
			} else if !r.eof() {
				_, w := utf8.DecodeRuneInString(r.s[r.i:])
				t := r.s[r.i : r.i+w]
				r.adv(w)
				n.args = append(n.args, []*tnode{{kind: tText, text: t, line: r.line}})
				n.raw = append(n.raw, t)
			}
		case 'v':
			if r.peek() == '[' {
				r.optional()
			}
			if r.eof() {
				break
			}
			d := r.s[r.i]
			closer := d
			if d == '{' {
				closer = '}'
			}
			r.adv(1)
			start := r.i
			for !r.eof() && r.s[r.i] != closer {
				r.adv(1)
			}
			n.text = r.s[start:r.i]
			r.adv(1)
		}
	}
	if name == "newcommand" || name == "renewcommand" || name == "providecommand" {
		// \newcommand{\name}[n][default]{body}: raw[0] is the name, raw[1] the body
		n.text = strings.TrimSpace(n.raw[0])
	}
	return n, false
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '@' }

func (r *texReader) skipSpaces() {
	for !r.eof() {
		c := r.s[r.i]
		if c == ' ' || c == '\t' {
			r.i++
			continue
		}
		if c == '\n' {
			// a single newline only, never a paragraph break
			j := r.i + 1
			for j < len(r.s) && (r.s[j] == ' ' || r.s[j] == '\t') {
				j++
			}
			if j < len(r.s) && r.s[j] == '\n' {
				return
			}
			r.adv(1)
			continue
		}
		if c == '%' {
			r.skipComment()
			continue
		}
		return
	}
}

func (r *texReader) skipStar() {
	if r.peek() == '*' {
		r.adv(1)
	}
}

func (r *texReader) optional() []*tnode {
	kids, _ := r.optionalRaw()
	return kids
}

func (r *texReader) optionalRaw() ([]*tnode, string) {
	r.adv(1)
	start := r.i
	kids, _ := r.until("]")
	return kids, r.s[start:max(start, r.i-1)]
}

func (r *texReader) braceText() string {
	if r.peek() != '{' {
		return ""
	}
	r.adv(1)
	start := r.i
	for !r.eof() && r.s[r.i] != '}' {
		r.adv(1)
	}
	t := r.s[start:r.i]
	r.adv(1)
	return strings.TrimSpace(t)
}

func (r *texReader) environment(name string, line int) *tnode {
	n := &tnode{kind: tEnv, name: name, line: line}
	if sig, ok := envSig[name]; ok {
		for _, k := range sig {
			switch k {
			case 'o':
				save, saveLine := r.i, r.line
				r.skipSpaces()
				if r.peek() == '[' {
					kids, raw := r.optionalRaw()
					n.opts = append(n.opts, kids)
					n.rawOpts = append(n.rawOpts, raw)
				} else {
					r.i, r.line = save, saveLine
					n.opts = append(n.opts, nil)
					n.rawOpts = append(n.rawOpts, "")
				}
			case 'm':
				r.skipSpaces()
				start := r.i
				if r.peek() == '{' {
					r.adv(1)
					kids, _ := r.until("}")
					n.args = append(n.args, kids)
					n.raw = append(n.raw, r.s[start+1:max(start+1, r.i-1)])
				}
			}
		}
	}
	if mathEnvs[name] || verbatimEnvs[name] {
		end := `\end{` + name + `}`
		k := strings.Index(r.s[r.i:], end)
		if k < 0 {
			k = len(r.s) - r.i
		}
		body := r.s[r.i : r.i+k]
		r.adv(k + len(end))
		if mathEnvs[name] {
			n.kind, n.text, n.display = tMath, stripTeXComments(body), true
			n.name = name
			return n
		}
		n.text = body
		return n
	}
	n.kids, _ = r.until("env:" + name)
	return n
}

// --- helpers over the tree

// rawText is the plain text of nodes with commands dropped (labels, keys).
func rawText(ns []*tnode) string {
	var b strings.Builder
	for _, n := range ns {
		switch n.kind {
		case tText:
			b.WriteString(n.text)
		case tGroup, tEnv:
			b.WriteString(rawText(n.kids))
		case tMath:
			b.WriteString(n.text)
		case tCmd:
			for _, a := range n.args {
				b.WriteString(rawText(a))
			}
			if len(n.name) == 1 && !unicode.IsLetter(rune(n.name[0])) {
				b.WriteString(n.name)
			}
		}
	}
	return b.String()
}

// splitTop splits nodes at a predicate (used for \item and table rows).
func splitTop(ns []*tnode, at func(*tnode) bool) (pre []*tnode, parts [][]*tnode, heads []*tnode) {
	cur := &pre
	for _, n := range ns {
		if at(n) {
			parts = append(parts, nil)
			heads = append(heads, n)
			cur = &parts[len(parts)-1]
			continue
		}
		*cur = append(*cur, n)
	}
	return
}
