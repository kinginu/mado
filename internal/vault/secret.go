package vault

import (
	"errors"
	"log/slog"
	"unicode/utf16"
	"unicode/utf8"
)

// Secret is a secret value held as bytes so it can be overwritten after use. Go
// strings cannot be; DESIGN §32.9 lists where a copy still escapes into one.
type Secret []byte

// Zero overwrites the bytes.
func (s Secret) Zero() {
	for i := range s {
		s[i] = 0
	}
}

// Empty reports no value.
func (s Secret) Empty() bool { return len(s) == 0 }

// UnmarshalJSON decodes a JSON string (or null) into fresh bytes without making a Go
// string of it.
func (s *Secret) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*s = nil
		return nil
	}
	out, err := unquoteJSON(b)
	if err != nil {
		return err
	}
	*s = out
	return nil
}

// MarshalJSON never writes the value.
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"[redacted]"`), nil }

// String keeps a Secret out of logs and fmt output.
func (Secret) String() string { return "[redacted]" }

// LogValue keeps a Secret out of slog output.
func (Secret) LogValue() slog.Value { return slog.StringValue("[redacted]") }

var errBadString = errors.New("vault: bad JSON string")

// unquoteJSON decodes a JSON string literal (with its quotes) into new bytes.
func unquoteJSON(b []byte) ([]byte, error) {
	if len(b) < 2 || b[0] != '"' || b[len(b)-1] != '"' {
		return nil, errBadString
	}
	b = b[1 : len(b)-1]
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c != '\\' {
			if c < 0x20 {
				return nil, errBadString
			}
			out = append(out, c)
			continue
		}
		i++
		if i >= len(b) {
			return nil, errBadString
		}
		switch b[i] {
		case '"', '\\', '/':
			out = append(out, b[i])
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			r, ok := hex4(b, i+1)
			if !ok {
				return nil, errBadString
			}
			i += 4
			if utf16.IsSurrogate(r) {
				if i+6 < len(b) && b[i+1] == '\\' && b[i+2] == 'u' {
					if r2, ok := hex4(b, i+3); ok {
						if d := utf16.DecodeRune(r, r2); d != utf8.RuneError {
							r = d
							i += 6
						}
					}
				}
				if utf16.IsSurrogate(r) {
					r = utf8.RuneError
				}
			}
			out = utf8.AppendRune(out, r)
		default:
			return nil, errBadString
		}
	}
	return out, nil
}

func hex4(b []byte, at int) (rune, bool) {
	if at+4 > len(b) {
		return 0, false
	}
	var r rune
	for _, c := range b[at : at+4] {
		r <<= 4
		switch {
		case c >= '0' && c <= '9':
			r |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			r |= rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			r |= rune(c-'A') + 10
		default:
			return 0, false
		}
	}
	return r, true
}
