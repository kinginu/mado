package inbox

import (
	"time"

	"github.com/kinginu/mado/internal/prompts"
)

// DigestPrompt is the system prompt of a digest run (DESIGN §23.5).
func DigestPrompt(language string, now time.Time, loc *time.Location) string {
	return prompts.InboxDigest(language, now, loc)
}
