package hub

import (
	"fmt"
	"time"

	"github.com/kinginu/mado/internal/location"
)

// LocationConfig is [location] (DESIGN §30.8): the location history. Optional.
type LocationConfig struct {
	// Enabled defaults to true; it also needs [records] enabled.
	Enabled *bool `toml:"enabled"`
	// Thinning: a point closer than both to the previous kept one is not stored.
	MinInterval  string  `toml:"min_interval"`   // default 10s
	MinDistanceM float64 `toml:"min_distance_m"` // default 15
	// Detection (DESIGN §30.6).
	MaxAccuracyM float64 `toml:"max_accuracy_m"` // default 200
	StayRadiusM  float64 `toml:"stay_radius_m"`  // default 100
	StayMin      string  `toml:"stay_min"`       // default 5m
	MergeGap     string  `toml:"merge_gap"`      // default 15m
	Silence      string  `toml:"silence"`        // default 60m
	DetectDelay  string  `toml:"detect_delay"`   // after the last ingest, default 30s
	// Limits.
	MaxImportMB   int `toml:"max_import_mb"`   // per uploaded file, default 1024
	MaxBodyKB     int `toml:"max_body_kb"`     // per ingest request, default 4096
	PathMaxPoints int `toml:"path_max_points"` // per day of GET /api/loc/days, default 2000
	// Map is [location.map], the tile proxy (DESIGN §30.12).
	Map LocationMapConfig `toml:"map"`

	thin   location.Thinning
	params location.Params
	delay  time.Duration
}

func (c *LocationConfig) applyDefaults() error {
	if c.Enabled == nil {
		on := true
		c.Enabled = &on
	}
	d := location.DefaultParams()
	durs := []struct {
		name string
		s    *string
		def  time.Duration
		out  *time.Duration
	}{
		{"min_interval", &c.MinInterval, 10 * time.Second, &c.thin.MinInterval},
		{"stay_min", &c.StayMin, d.MinStay, &c.params.MinStay},
		{"merge_gap", &c.MergeGap, d.MergeGap, &c.params.MergeGap},
		{"silence", &c.Silence, d.Silence, &c.params.Silence},
		{"detect_delay", &c.DetectDelay, 30 * time.Second, &c.delay},
	}
	for _, x := range durs {
		if *x.s == "" {
			*x.out = x.def
			*x.s = x.def.String()
			continue
		}
		v, err := time.ParseDuration(*x.s)
		if err != nil || v < 0 {
			return fmt.Errorf("[location] %s: a duration such as 10s or 5m", x.name)
		}
		*x.out = v
	}
	nums := []struct {
		name string
		v    *float64
		def  float64
	}{
		{"min_distance_m", &c.MinDistanceM, 15},
		{"max_accuracy_m", &c.MaxAccuracyM, d.MaxAccuracyM},
		{"stay_radius_m", &c.StayRadiusM, d.RadiusM},
	}
	for _, x := range nums {
		if *x.v == 0 {
			*x.v = x.def
		}
		if *x.v < 0 {
			return fmt.Errorf("[location] %s: not negative", x.name)
		}
	}
	c.thin.MinDistanceM = c.MinDistanceM
	c.params.MaxAccuracyM, c.params.RadiusM = c.MaxAccuracyM, c.StayRadiusM
	if c.MaxImportMB <= 0 {
		c.MaxImportMB = 1024
	}
	if c.MaxBodyKB <= 0 {
		c.MaxBodyKB = 4096
	}
	if c.PathMaxPoints <= 0 {
		c.PathMaxPoints = 2000
	}
	return c.Map.applyDefaults()
}
