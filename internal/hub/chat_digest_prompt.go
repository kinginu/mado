package hub

import (
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/prompts"
)

// ChatDigestPrompt is the system prompt of the chat digest model (DESIGN §29.10).
var ChatDigestPrompt = prompts.ChatDigest

// chatDigestRepair is the second user message after an invalid answer.
func chatDigestRepair(err error) string { return prompts.ChatDigestRepair(err) }

// chatDigestMessage is the user message: a header naming the session, the day and the
// zone, then the transcript.
func chatDigestMessage(s *Session, modelLabel, date string, loc *time.Location, otherDays bool, transcript string) string {
	var b strings.Builder
	switch {
	case s.Kind == KindCode:
		fmt.Fprintf(&b, "Conversation: a coding session in the project %q", path.Base(s.CWD))
	case modelLabel != "":
		fmt.Fprintf(&b, "Conversation: a chat with the model %s", modelLabel)
	default:
		b.WriteString("Conversation: a chat")
	}
	if t := strings.TrimSpace(s.Title); t != "" {
		fmt.Fprintf(&b, ", titled %q", t)
	}
	b.WriteString(".\n")
	if d, err := time.ParseInLocation("2006-01-02", date, loc); err == nil {
		fmt.Fprintf(&b, "Day: %s (%s), time zone %s; the times below are local.\n", date, d.Weekday(), loc.String())
	}
	if otherDays {
		b.WriteString("The conversation continues on other days; only this day's part is below and only it is to be digested.\n")
	}
	b.WriteString("\n<transcript>\n")
	b.WriteString(transcript)
	b.WriteString("\n</transcript>\n\nWrite the digest of this transcript as the JSON object described in your instructions.")
	return b.String()
}
