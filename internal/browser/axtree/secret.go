package axtree

import (
	"regexp"
	"strings"
)

// Secret kinds of a field (DESIGN §36.8 rule 3).
const (
	SecretNone     = ""
	SecretPassword = "password"  // type=password or a *-password autocomplete token
	SecretCard     = "card"      // card number or security code: never typed by the model
	SecretCardMeta = "card_meta" // expiry: the value is hidden, typing is the classifier's call
	SecretOTP      = "otp"       // one-time-code: the value is hidden
)

// Field is what decides whether a field is secret.
type Field struct {
	Tag, Type, Autocomplete, Name, ID, Label string
	Role                                     string // the accessible role (combobox, searchbox, …)
	Masked                                   bool   // drawn as dots (-webkit-text-security)
}

var cardNameRE = regexp.MustCompile(`(?i)(card.?num|cc.?num|cardnumber|credit.?card|\bcvc\b|\bcvv\b|\bcsc\b|security.?code|card.?code|カード番号|セキュリティ.?コード|セキュリティー.?コード)`)

// SecretKind classifies a field from its tag, type, autocomplete tokens, name, id
// and label.
func SecretKind(f Field) string {
	tag := strings.ToLower(f.Tag)
	if tag != "" && tag != "input" && tag != "textarea" {
		return SecretNone
	}
	typ := strings.ToLower(f.Type)
	if typ == "hidden" || typ == "submit" || typ == "button" || typ == "checkbox" || typ == "radio" || typ == "file" || typ == "image" || typ == "reset" {
		return SecretNone
	}
	ac := " " + strings.ToLower(f.Autocomplete) + " "
	switch {
	case typ == "password", f.Masked, strings.Contains(ac, " current-password "):
		return SecretPassword
	case strings.Contains(ac, " new-password "):
		// Sites put new-password on search boxes to stop autofill: a visible search
		// field is not a password field; anything else with it is.
		if !SearchLike(typ, f.Role, f.Name) {
			return SecretPassword
		}
	case strings.Contains(ac, " cc-number "), strings.Contains(ac, " cc-csc "):
		return SecretCard
	case strings.Contains(ac, " cc-exp"):
		return SecretCardMeta
	case strings.Contains(ac, " one-time-code "):
		return SecretOTP
	}
	if cardNameRE.MatchString(f.Name) || cardNameRE.MatchString(f.ID) || cardNameRE.MatchString(f.Label) {
		return SecretCard
	}
	return SecretNone
}

// SearchLike: a search box by type, role or one of the usual names.
func SearchLike(typ, role, name string) bool {
	switch strings.ToLower(role) {
	case "combobox", "searchbox":
		return true
	}
	if strings.EqualFold(typ, "search") {
		return true
	}
	switch strings.ToLower(name) {
	case "q", "query", "search", "keyword", "keywords", "p", "k", "s":
		return true
	}
	return false
}

// TypingRefused reports whether the model may never type into a field of this kind.
func TypingRefused(kind string) bool { return kind == SecretPassword || kind == SecretCard }

// ValueHidden reports whether a field's value never leaves the page.
func ValueHidden(kind string) bool { return kind != SecretNone }

var cardRunRE = regexp.MustCompile(`\d(?:[ \-]?\d){11,18}`)

// RedactCards replaces digit runs that look like card numbers (13 to 19 digits with
// optional spaces or dashes, passing the Luhn check) with a marker.
func RedactCards(s string) string {
	if !strings.ContainsAny(s, "0123456789") {
		return s
	}
	return cardRunRE.ReplaceAllStringFunc(s, func(m string) string {
		d := make([]byte, 0, 19)
		for i := 0; i < len(m); i++ {
			if m[i] >= '0' && m[i] <= '9' {
				d = append(d, m[i])
			}
		}
		if len(d) < 13 || len(d) > 19 || !luhn(d) {
			return m
		}
		return "[card number hidden]"
	})
}

// LooksLikeCard reports whether s holds a card-number-like run.
func LooksLikeCard(s string) bool { return RedactCards(s) != s }

func luhn(d []byte) bool {
	sum, alt := 0, false
	for i := len(d) - 1; i >= 0; i-- {
		n := int(d[i] - '0')
		if alt {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		sum += n
		alt = !alt
	}
	return sum%10 == 0
}

// priceRE finds amounts as shops print them: a currency symbol before the number
// (¥3,980, $ 12.50, €9), "円" or a code after it (3,980円, 12.50 USD), and 税込 forms.
var priceRE = regexp.MustCompile(`(?:[¥￥$€£]\s?\d[\d,]*(?:\.\d+)?|\d[\d,]*(?:\.\d+)?\s?(?:円|JPY|USD|EUR|GBP|ドル|ユーロ))`)

// Prices returns the distinct amounts found in s, in order, at most 5.
func Prices(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range priceRE.FindAllString(s, -1) {
		m = strings.TrimSpace(m)
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
		if len(out) == 5 {
			break
		}
	}
	return out
}
