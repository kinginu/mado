package kb

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// Text helpers shared by the checker and the reader view.

// isKanaKanji: hiragana, katakana and CJK ideographs (U+3040–U+30FF, U+3400–U+9FFF).
func isKanaKanji(r rune) bool { return r >= 0x3040 && r <= 0x30ff || r >= 0x3400 && r <= 0x9fff }

// isWidePunct: CJK symbols and full-width punctuation.
func isWidePunct(r rune) bool {
	return r >= 0x3000 && r <= 0x303f || r >= 0xff01 && r <= 0xff0f || r >= 0xff1a && r <= 0xff20 ||
		r >= 0xff3b && r <= 0xff40 || r >= 0xff5b && r <= 0xff65
}

func isSpace(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r' }

// norm collapses whitespace the way the renderer shows it: a source line break inside
// Japanese prose disappears (between two CJK characters or next to full-width
// punctuation), any other run of whitespace becomes one space.
func norm(s string) string {
	if !strings.ContainsAny(s, " \t\n\f\r") {
		return s
	}
	rs := []rune(s)
	var b strings.Builder
	for i := 0; i < len(rs); {
		if !isSpace(rs[i]) {
			b.WriteRune(rs[i])
			i++
			continue
		}
		j := i
		nl := false
		for j < len(rs) && isSpace(rs[j]) {
			if rs[j] == '\n' {
				nl = true
			}
			j++
		}
		tight := false
		if nl {
			var a, c rune
			if i > 0 {
				a = rs[i-1]
			}
			if j < len(rs) {
				c = rs[j]
			}
			switch {
			case a == 0:
				tight = c != 0 && isWidePunct(c)
			case c == 0:
				tight = isWidePunct(a)
			default:
				tight = isKanaKanji(a) && isKanaKanji(c) || isWidePunct(a) || isWidePunct(c)
			}
		}
		if !tight {
			b.WriteByte(' ')
		}
		i = j
	}
	return b.String()
}

// rawText is the concatenated text of n (template contents excluded).
func rawText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			switch {
			case c.Type == html.TextNode:
				b.WriteString(c.Data)
			case c.Type == html.ElementNode && c.Data == "template" && c.Namespace == "":
			case c.Type == html.ElementNode:
				walk(c)
			}
		}
	}
	walk(n)
	return b.String()
}

// collapse trims and collapses all whitespace runs to single spaces.
func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

// jwidth counts Japanese characters, ASCII as one half.
func jwidth(t string) float64 {
	w := 0.0
	for _, r := range t {
		if r > 0x2e7f {
			w++
		} else {
			w += 0.5
		}
	}
	return w
}

// HeadingMax is the heading rule's length limit in Japanese characters.
const HeadingMax = 16

var headBadEnds = []string{"ない", "ます", "です"}

// headingWarning applies the heading rule; "" when the heading is a noun phrase.
func headingWarning(text string) string {
	t := collapse(text)
	if t == "" {
		return ""
	}
	last, _ := utf8.DecodeLastRuneInString(t)
	if strings.ContainsRune("はがをにでとのもへやかよねぞ", last) || strings.ContainsRune("るうくすつぬむぶぐ", last) ||
		last == 'た' || last == 'だ' || strings.ContainsRune("。．、，？！?!:：", last) {
		return "ends in a particle, a verb ending or punctuation (use a noun phrase)"
	}
	for _, e := range headBadEnds {
		if strings.HasSuffix(t, e) {
			return "ends in a particle, a verb ending or punctuation (use a noun phrase)"
		}
	}
	if w := jwidth(t); w > HeadingMax {
		return "longer than 16 Japanese characters"
	}
	return ""
}

var pointTopicEnds = []string{"こと", "理由", "方法", "違い", "か", "とは"}
var pointCountNouns = []string{"理由", "方法", "違い", "条件", "手順", "特徴", "利点", "欠点"}

// pointWarning is the 要点 heuristic; "" when the point reads as a statement.
func pointWarning(text string) string {
	t := strings.TrimRightFunc(strings.TrimSpace(norm(text)), func(r rune) bool { return isSpace(r) || r == '．' || r == '。' })
	if announcesCount(t) {
		return "announces a count instead of stating its content"
	}
	for _, e := range pointTopicEnds {
		if strings.HasSuffix(t, e) {
			return "ends like a topic or a question (こと／理由／方法／違い／か／とは); state the fact itself"
		}
	}
	if last, _ := utf8.DecodeLastRuneInString(t); t != "" && !(last >= 0x3040 && last <= 0x309f) {
		return "no predicate at the end (a bare noun phrase); write a statement"
	}
	return ""
}

// announcesCount finds "3 つの理由" and the like: digits or kanji numerals, つ/個/種類, の, a topic noun.
func announcesCount(t string) bool {
	rs := []rune(t)
	isNum := func(r rune) bool {
		return unicode.IsDigit(r) || strings.ContainsRune("０１２３４５６７８９一二三四五六七八九十", r)
	}
	for i := 0; i < len(rs); i++ {
		if !isNum(rs[i]) || i > 0 && isNum(rs[i-1]) {
			continue
		}
		j := i
		for j < len(rs) && isNum(rs[j]) {
			j++
		}
		for j < len(rs) && isSpace(rs[j]) {
			j++
		}
		rest := string(rs[j:])
		for _, c := range []string{"つの", "個の", "種類の"} {
			if strings.HasPrefix(rest, c) {
				after := strings.TrimPrefix(rest, c)
				for _, n := range pointCountNouns {
					if strings.HasPrefix(after, n) {
						return true
					}
				}
			}
		}
	}
	return false
}

// sentenceCount counts sentence ends in a summary.
func sentenceCount(t string) int {
	n := 0
	for _, r := range t {
		if r == '。' || r == '．' || r == '！' || r == '？' {
			n++
		}
	}
	return n
}
