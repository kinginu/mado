package worker

import (
	"fmt"
	"path/filepath"
	"time"
)

// IngestConfig is worker.toml's [ingest] (DESIGN §34): Claude Code transcripts on this
// machine, including sessions started outside mado, shipped continuously to the hub.
type IngestConfig struct {
	// Enabled defaults to true (the hub keeps the complete record); `mado local`
	// defaults to false.
	Enabled *bool `toml:"enabled"`
	// ConfigDirs are Claude config dirs scanned besides claude_home (for example
	// another CLAUDE_CONFIG_DIR used in a terminal); never one inside chat_dir.
	ConfigDirs []string `toml:"config_dirs"`
	// MadoConfigDirs also scans <claude_config_base>/claude-*, mado's per-profile
	// dirs (default true; their mado-started conversations are not stored twice).
	MadoConfigDirs *bool `toml:"mado_config_dirs"`
	// Include and Exclude are path patterns matched against a transcript's cwd and
	// path: a directory (or dir/**) covers everything below it, else a glob.
	Include []string `toml:"include"`
	Exclude []string `toml:"exclude"`
	// BackfillDays: at first sight, files not modified for this many days are skipped
	// up to their current end. 0 (default) = everything.
	BackfillDays int `toml:"backfill_days"`
	// Poll is the scan interval (default 10s, at least 1s).
	Poll string `toml:"poll"`
	// Pace is "auto" (default: batch sizes follow the link, live frames first) or
	// "fixed" (every batch batch_kb).
	Pace string `toml:"pace"`
	// BatchKB caps one batch (default 1024, 16..8192).
	BatchKB int `toml:"batch_kb"`
	// MaxKBPerSec caps the shipping rate (default 0 or -1: no cap beyond the automatic pacing).
	MaxKBPerSec int `toml:"max_kb_per_sec"`
	// StateFile keeps offsets and file identities (default $XDG_STATE_HOME/mado/ingest.json).
	StateFile string `toml:"state_file"`

	poll time.Duration
}

// On reports whether the ingestion runs.
func (c *IngestConfig) On() bool { return c.Enabled != nil && *c.Enabled }

// PollEvery is the parsed poll interval.
func (c *IngestConfig) PollEvery() time.Duration { return c.poll }

func (c *IngestConfig) normalize(state string) error {
	if c.Enabled == nil {
		on := true
		c.Enabled = &on
	}
	if c.MadoConfigDirs == nil {
		on := true
		c.MadoConfigDirs = &on
	}
	for i, d := range c.ConfigDirs {
		d = filepath.Clean(ExpandHome(d))
		if !filepath.IsAbs(d) {
			return fmt.Errorf("[ingest] config_dirs: %q is not absolute", d)
		}
		c.ConfigDirs[i] = d
	}
	for _, ps := range [][]string{c.Include, c.Exclude} {
		for i, p := range ps {
			p = ExpandHome(p)
			if !filepath.IsAbs(p) {
				return fmt.Errorf("[ingest] include/exclude: %q is not an absolute path or pattern", p)
			}
			if _, err := filepath.Match(p, ""); err != nil {
				return fmt.Errorf("[ingest] include/exclude: %q: %v", p, err)
			}
			ps[i] = p
		}
	}
	if c.BackfillDays < 0 {
		return fmt.Errorf("[ingest] backfill_days: not negative (0 = everything)")
	}
	if c.Poll == "" {
		c.Poll = "10s"
	}
	d, err := time.ParseDuration(c.Poll)
	if err != nil || d < time.Second {
		return fmt.Errorf("[ingest] poll: a duration of at least 1s, such as 10s")
	}
	c.poll = d
	if c.BatchKB == 0 {
		c.BatchKB = 1024
	}
	if c.BatchKB < 16 || c.BatchKB > 8192 {
		return fmt.Errorf("[ingest] batch_kb: 16..8192")
	}
	if c.MaxKBPerSec < -1 {
		return fmt.Errorf("[ingest] max_kb_per_sec: a positive cap, or 0 / -1 for none")
	}
	switch c.Pace {
	case "":
		c.Pace = "auto"
	case "auto", "fixed":
	default:
		return fmt.Errorf(`[ingest] pace: "auto" or "fixed"`)
	}
	if c.StateFile == "" {
		c.StateFile = filepath.Join(ExpandHome(state), "mado", "ingest.json")
	}
	c.StateFile = filepath.Clean(ExpandHome(c.StateFile))
	return nil
}
