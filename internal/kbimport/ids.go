package kbimport

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

var nonSlugRe = regexp.MustCompile(`[^a-z0-9]+`)

// Slug is the ASCII slug of s: lower case, runs of other characters as one dash.
func Slug(s string) string {
	return strings.Trim(nonSlugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// Hash is a short stable hex hash.
func Hash(s string, n int) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])[:n]
}

// SectionID derives a stable section id from heading text: the ASCII slug when the
// heading is mostly ASCII, else its ASCII words (or "s") plus a short hash.
func SectionID(heading string) string {
	t := strings.TrimSpace(heading)
	slug := Slug(t)
	ascii := 0
	for _, r := range t {
		if r < 128 {
			ascii++
		}
	}
	if slug != "" && ascii*10 >= utf8.RuneCountInString(t)*9 {
		return clipID(fixStart(slug), 48)
	}
	prefix := "s"
	if slug != "" {
		prefix = clipID(fixStart(slug), 24)
	}
	return prefix + "-" + Hash(t, 6)
}

// PageID derives a page id from a name: the slug, else "n-" plus a hash of key.
func PageID(name, key string) string {
	slug := Slug(name)
	if slug == "" {
		return "n-" + Hash(key, 8)
	}
	return clipID(slug, 56)
}

func fixStart(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return "s-" + s
	}
	return s
}

func clipID(s string, n int) string {
	if len(s) > n {
		s = strings.TrimRight(s[:n], "-")
	}
	return s
}

// PlainText is the text of inline HTML (tags dropped, entities decoded, whitespace collapsed).
func PlainText(inline string) string {
	z := html.NewTokenizer(strings.NewReader(inline))
	var b strings.Builder
	for {
		switch z.Next() {
		case html.ErrorToken:
			return strings.Join(strings.Fields(b.String()), " ")
		case html.TextToken:
			b.Write(z.Text())
		case html.EndTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "li", "p", "td", "th", "dt", "dd", "tr", "div", "pre", "caption", "figcaption":
				b.WriteString(" ")
			}
		}
	}
}

// FirstItem is the text of the first list item of a list, else the text of h.
func FirstItem(h string) string {
	i := strings.Index(h, "<li>")
	if i < 0 {
		return PlainText(h)
	}
	j := strings.Index(h[i:], "</li>")
	k := strings.Index(h[i+4:], "<li>")
	if k >= 0 && (j < 0 || k+4 < j) {
		j = k + 4 // a nested list starts first
	}
	if j < 0 {
		return PlainText(h[i:])
	}
	return PlainText(h[i : i+j])
}

// Sentences splits text after Japanese full stops and after ". " (English).
func Sentences(t string) []string {
	var out []string
	rs := []rune(t)
	start := 0
	for i, r := range rs {
		end := r == '。' || r == '．' || r == '！' || r == '？'
		if (r == '.' || r == '!' || r == '?') && (i+1 == len(rs) || unicode.IsSpace(rs[i+1])) {
			end = true
		}
		if end {
			if s := strings.TrimSpace(string(rs[start : i+1])); s != "" {
				out = append(out, s)
			}
			start = i + 1
		}
	}
	if s := strings.TrimSpace(string(rs[start:])); s != "" {
		out = append(out, s)
	}
	return out
}

// SummaryText makes a 概要 from text: at most two sentences, at most about 200
// characters, ending with a full stop the checker counts.
func SummaryText(t string) string {
	ss := Sentences(t)
	if len(ss) == 0 {
		return ""
	}
	if len(ss) > 2 {
		ss = ss[:2]
	}
	out := ss[0]
	for _, x := range ss[1:] {
		if r, _ := utf8.DecodeLastRuneInString(out); r < 128 {
			out += " "
		}
		out += x
	}
	if rs := []rune(out); len(rs) > 200 {
		out = string(rs[:200]) + "…"
	}
	// count only Japanese stops: an English text keeps its own; make sure at most two
	n := strings.Count(out, "。") + strings.Count(out, "．") + strings.Count(out, "！") + strings.Count(out, "？")
	for n > 2 {
		i := strings.LastIndexAny(out, "。．！？")
		out = out[:i]
		n--
	}
	return out
}
