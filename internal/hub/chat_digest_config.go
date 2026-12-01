package hub

import (
	"fmt"
	"time"

	"github.com/kinginu/mado/internal/chat"
)

// RecordsDigestConfig is [records.digest] (DESIGN §29.10): chat digests as records.
// Without a model the feature is off.
type RecordsDigestConfig struct {
	// Enabled defaults to true; the feature also needs Model.
	Enabled *bool `toml:"enabled"`
	// Model is a [[chat.models]] name.
	Model string `toml:"model"`
	// Idle is how long a session must be quiet before it is digested (default 30m).
	Idle string `toml:"idle"`
	// DailyAt is the local time (HH:MM, the owner's zone) at which everything still
	// pending is digested, idle or not (default 03:00).
	DailyAt string `toml:"daily_at"`
	// MaxInputTokens caps the transcript of one day (bytes/3 estimate, default 24000).
	MaxInputTokens int `toml:"max_input_tokens"`
	// IncludeCodeSessions digests coding-agent sessions too (default true).
	IncludeCodeSessions *bool `toml:"include_code_sessions"`
	// IncludeExternalSessions digests the sessions ingested from Claude Code
	// transcripts (DESIGN §34.8) under the same rules (default true).
	IncludeExternalSessions *bool `toml:"include_external_sessions"`
	// The skip rule: a day's part with fewer user messages or fewer bytes of user and
	// assistant text gets no model call and no record (defaults 1 and 200).
	MinUserMessages int `toml:"min_user_messages"`
	MinBytes        int `toml:"min_bytes"`
	// BackfillDays: at hub start, sessions never seen by the digester count only
	// their events of the last this many days (default 3; 0 = none of the past).
	BackfillDays *int `toml:"backfill_days"`
	// MaxAttempts failed attempts in a row stop the retries until new activity or a
	// manual run (default 5).
	MaxAttempts int `toml:"max_attempts"`

	idle    time.Duration
	dailyAt [2]int // hour, minute
}

func (c *RecordsDigestConfig) applyDefaults() error {
	if c.Enabled == nil {
		on := true
		c.Enabled = &on
	}
	if c.Model != "" && !chat.ValidModelName(c.Model) {
		return fmt.Errorf("[records.digest] model must be a [[chat.models]] name")
	}
	if c.Idle == "" {
		c.Idle = "30m"
	}
	d, err := time.ParseDuration(c.Idle)
	if err != nil || d < time.Minute {
		return fmt.Errorf("[records.digest] idle: a duration of at least 1m, such as 30m")
	}
	c.idle = d
	if c.DailyAt == "" {
		c.DailyAt = "03:00"
	}
	t, err := time.Parse("15:04", c.DailyAt)
	if err != nil {
		return fmt.Errorf("[records.digest] daily_at: a local time HH:MM")
	}
	c.dailyAt = [2]int{t.Hour(), t.Minute()}
	if c.MaxInputTokens == 0 {
		c.MaxInputTokens = 24000
	}
	if c.MaxInputTokens < 1000 {
		return fmt.Errorf("[records.digest] max_input_tokens: at least 1000")
	}
	if c.IncludeCodeSessions == nil {
		on := true
		c.IncludeCodeSessions = &on
	}
	if c.IncludeExternalSessions == nil {
		on := true
		c.IncludeExternalSessions = &on
	}
	if c.MinUserMessages == 0 {
		c.MinUserMessages = 1
	}
	if c.MinBytes == 0 {
		c.MinBytes = 200
	}
	if c.MinUserMessages < 0 || c.MinBytes < 0 {
		return fmt.Errorf("[records.digest] min_user_messages and min_bytes: not negative")
	}
	if c.BackfillDays == nil {
		n := 3
		c.BackfillDays = &n
	}
	if *c.BackfillDays < 0 {
		return fmt.Errorf("[records.digest] backfill_days: not negative")
	}
	if c.MaxAttempts == 0 {
		c.MaxAttempts = 5
	}
	if c.MaxAttempts < 1 {
		return fmt.Errorf("[records.digest] max_attempts: at least 1")
	}
	return nil
}

// on reports whether digests run: enabled and a model named.
func (c *RecordsDigestConfig) on() bool { return c.Enabled != nil && *c.Enabled && c.Model != "" }
