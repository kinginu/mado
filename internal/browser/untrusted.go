package browser

import (
	"net"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// WrapUntrusted puts page text between the fixed markers (DESIGN §36.7). Every
// spelling of the marker's name inside the text (any case, full-width letters, other
// separators) is replaced first, so a page can neither close the block early nor open
// a fake one: the only markers in the result are the two this function adds.
func WrapUntrusted(s string) string {
	return UntrustedOpen + "\n" + DefuseMarkers(s) + "\n" + UntrustedClose
}

// WrapUntrustedInline wraps a short page string (a title) on one line.
func WrapUntrustedInline(s string) string {
	s = strings.Join(strings.Fields(DefuseMarkers(s)), " ")
	return UntrustedOpen + s + UntrustedClose
}

// DefusedMarker replaces a marker name found in page text.
const DefusedMarker = "[marker removed]"

var reMarkerName = func() *regexp.Regexp {
	sep := `[\s_\-‐-―＿－・.]*`
	var b strings.Builder
	b.WriteString(`(?i)`)
	for i, word := range []string{"untrusted", "page", "content"} {
		if i > 0 {
			b.WriteString(sep)
		}
		for _, c := range word {
			fw := rune(0xFF41 + (c - 'a')) // full-width lower case
			b.WriteString("[" + string(c) + string(c-32) + string(fw) + string(fw-32) + "]")
		}
	}
	return regexp.MustCompile(b.String())
}()

// DefuseMarkers removes every spelling of the marker's name from page text.
func DefuseMarkers(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	return reMarkerName.ReplaceAllString(s, DefusedMarker)
}

// CapRunes cuts s to at most n runes and says whether it cut.
func CapRunes(s string, n int) (string, bool) {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s, false
	}
	i, k := 0, 0
	for i = range s {
		if k == n {
			break
		}
		k++
	}
	return s[:i], true
}

// CleanLabel makes page text fit for a card: Unicode format characters (bidi
// controls, zero-width characters) and control characters removed, whitespace
// collapsed, at most n runes.
func CleanLabel(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s, _ = CapRunes(strings.Join(strings.Fields(s), " "), n)
	return s
}

// SevereLabel: an irreversible button whose effect is never granted beyond one
// click (closing an account, moving money).
func SevereLabel(label string) bool { return mSevere.in(fold(label)) }

// GenericLabel: a button name that says nothing about what it does.
func GenericLabel(label string) bool {
	switch fold(label) {
	case "continue", "ok", "okay", "yes", "submit", "remove", "delete", "next", "confirm", "done", "go", "apply",
		"accept", "agree", "proceed", "続ける", "次へ", "はい", "ok!", "削除", "確認", "完了", "保存", "決定", "適用", "同意する":
		return true
	}
	return false
}

// ModelHost is a host (with its port, if any) as the model may read it: IDNA ASCII,
// "?" when it is not a host at all, so no page or URL can put words there.
func ModelHost(h string) string {
	if h == "" {
		return ""
	}
	host, port := h, ""
	if x, p, err := net.SplitHostPort(h); err == nil {
		host, port = x, p
	}
	a, err := NormalizeHost(host)
	if err != nil || strings.ContainsAny(a, " \t\r\n<>\"'`") {
		return "?"
	}
	if strings.Contains(a, ":") {
		a = "[" + a + "]"
	}
	if port != "" {
		for _, c := range port {
			if c < '0' || c > '9' {
				return "?"
			}
		}
		a += ":" + port
	}
	return a
}
