package chat

import (
	"time"

	"github.com/kinginu/mado/internal/prompts"
)

// DateLine states today's date in now's location and names the zone.
func DateLine(now time.Time) string { return prompts.DateLine(now) }

// ConciergeSystem is the system prompt of a concierge session (DESIGN §20.4).
func ConciergeSystem() string { return prompts.Concierge() }
