package history

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"time"
)

// Entry is what the continuous ingestion (DESIGN §34) reads from one transcript line.
// Every field is optional: the format is Claude Code's internal one, so a missing or
// differently typed field leaves its zero value and never fails the line.
type Entry struct {
	Type        string
	UUID        string    // the line's "uuid", "" when absent
	TS          time.Time // the line's "timestamp" (RFC 3339), zero when absent or unparsable
	CWD         string
	Model       string // message.model of an assistant line
	CustomTitle string // a custom-title line (/rename)
	Prompt      string // the typed text of a human user line, "" otherwise
	Human       bool   // a user line typed by a person (not meta, not a tool result, not a wrapper)
	Valid       bool   // the line is a JSON object
}

type rawEntry struct {
	Type        string          `json:"type"`
	UUID        json.RawMessage `json:"uuid"`
	Timestamp   json.RawMessage `json:"timestamp"`
	CWD         json.RawMessage `json:"cwd"`
	CustomTitle json.RawMessage `json:"customTitle"`
	IsMeta      bool            `json:"isMeta"`
	IsSidechain bool            `json:"isSidechain"`
	Message     *struct {
		Model   json.RawMessage `json:"model"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

func str(m json.RawMessage) string {
	var s string
	if json.Unmarshal(m, &s) != nil {
		return ""
	}
	return s
}

// ParseEntry reads one transcript line. Leading NUL bytes (crash residue, DESIGN §14)
// are ignored.
func ParseEntry(line []byte) Entry {
	line = bytes.TrimLeft(line, "\x00")
	var r rawEntry
	if json.Unmarshal(line, &r) != nil {
		return Entry{}
	}
	e := Entry{Type: r.Type, UUID: str(r.UUID), CWD: str(r.CWD), CustomTitle: cleanTitle(str(r.CustomTitle)), Valid: true}
	if ts := str(r.Timestamp); ts != "" {
		if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			e.TS = t.UTC()
		}
	}
	if r.Message != nil {
		if r.Type == "assistant" {
			e.Model = str(r.Message.Model)
		}
		if r.Type == "user" && !r.IsMeta && !r.IsSidechain {
			if p := promptText(r.Message.Content); strings.TrimSpace(p) != "" {
				e.Prompt, e.Human = p, true
			}
		}
	}
	return e
}

// Key identifies a line across files and rewrites: its uuid when it has one (a line
// copied into another file keeps its uuid), else a hash of the session id and the bytes.
func Key(sessionID string, line []byte, e Entry) []byte {
	h := sha256.New()
	if e.UUID != "" {
		h.Write([]byte("u\x00" + e.UUID))
	} else {
		h.Write([]byte("h\x00" + sessionID + "\x00"))
		h.Write(bytes.TrimLeft(line, "\x00"))
	}
	return h.Sum(nil)
}

// CleanTitle is the session title rule of the import: whitespace folded, at most 120
// characters.
func CleanTitle(s string) string { return cleanTitle(s) }
