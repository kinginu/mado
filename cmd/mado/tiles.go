package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/hub"
	"github.com/kinginu/mado/internal/pmtiles"
)

// mado hub tiles: the basemap files in the tiles directory (DESIGN §30.12). They work
// with the hub running or not; a running hub notices new files on its next look.

const tilesUsage = `usage:
  mado hub tiles fetch --bbox W,S,E,N [--max-zoom N] [--name NAME] [--source URL|PATH] [--dry-run] [--max-bytes N] [--config hub.toml]
  mado hub tiles list [--config hub.toml]
  mado hub tiles base [--world-zoom 8] [--dry-run] [--config hub.toml]`

// japanBBox is the area base keeps at every zoom.
var japanBBox = [4]float64{122, 20, 154, 46}

func runHubTiles(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		return errors.New(tilesUsage)
	}
	switch args[0] {
	case "fetch":
		return runTilesFetch(ctx, args[1:], out, errOut)
	case "list":
		return runTilesList(args[1:], out)
	case "base":
		return runTilesBase(ctx, args[1:], out, errOut)
	}
	return errors.New(tilesUsage)
}

func tilesConfig(path string) (*hub.Config, error) {
	cfg, err := hub.LoadConfig(path)
	if err != nil {
		return nil, err
	}
	hub.Version = version
	return cfg, nil
}

func parseBBox(s string) ([4]float64, error) {
	var b [4]float64
	parts := strings.Split(s, ",")
	if len(parts) != 4 {
		return b, errors.New("--bbox: four numbers W,S,E,N")
	}
	for i, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil {
			return b, fmt.Errorf("--bbox: %q is not a number", p)
		}
		b[i] = v
	}
	return b, nil
}

func runTilesFetch(ctx context.Context, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("hub tiles fetch", flag.ContinueOnError)
	fs.SetOutput(errOut)
	cfgPath := fs.String("config", "hub.toml", "hub config")
	bbox := fs.String("bbox", "", "area as W,S,E,N in degrees")
	maxZoom := fs.Int("max-zoom", 15, "deepest zoom (the source's deepest when above it)")
	minZoom := fs.Int("min-zoom", 0, "shallowest zoom")
	name := fs.String("name", "", "file name without .pmtiles (default from area, zooms and build)")
	source := fs.String("source", "", "archive URL or path (default [basemap] source, else the newest Protomaps build)")
	dry := fs.Bool("dry-run", false, "print the planned size; fetch no tile data")
	maxBytes := fs.Int64("max-bytes", 0, "refuse when the file would be larger (0: no limit)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *bbox == "" {
		return errors.New(tilesUsage)
	}
	b, err := parseBBox(*bbox)
	if err != nil {
		return err
	}
	cfg, err := tilesConfig(*cfgPath)
	if err != nil {
		return err
	}
	o := tileOptions(cfg, *source)
	o.BBox, o.MinZoom, o.MaxZoom, o.Name, o.DryRun, o.MaxBytes = b, *minZoom, *maxZoom, *name, *dry, *maxBytes
	_, err = fetchArea(ctx, o, out, errOut)
	return err
}

func tileOptions(cfg *hub.Config, source string) hub.TileFetchOptions {
	if source == "" {
		source = cfg.Basemap.Source
	}
	return hub.TileFetchOptions{Dir: cfg.TilesDir(), Source: source, IndexURL: cfg.Basemap.IndexURL}
}

// fetchArea runs one fetch with progress on errOut and the result on out.
func fetchArea(ctx context.Context, o hub.TileFetchOptions, out, errOut io.Writer) (hub.TileFetchResult, error) {
	start := time.Now()
	var last time.Time
	o.Progress = func(done, total int64) {
		if time.Since(last) < time.Second && done < total {
			return
		}
		last = time.Now()
		fmt.Fprintf(errOut, "\r%s / %s", sizeText(done), sizeText(total))
		if done >= total {
			fmt.Fprintln(errOut)
		}
	}
	res, err := hub.FetchTiles(ctx, o)
	var tl *pmtiles.TooLargeError
	if errors.As(err, &tl) {
		return res, fmt.Errorf("the file would be %s, above --max-bytes %s", sizeText(tl.Planned), sizeText(tl.Max))
	}
	if err != nil {
		return res, err
	}
	if res.Version != "" {
		fmt.Fprintf(out, "source %s (basemap %s)\n", res.Source, res.Version)
	} else {
		fmt.Fprintf(out, "source %s\n", res.Source)
	}
	if o.DryRun {
		fmt.Fprintf(out, "planned %s: %s, %d tiles, zooms %d-%d (dry run, nothing written)\n",
			res.File, sizeText(res.Planned), res.Tiles, res.Extract.Header.MinZoom, res.Extract.Header.MaxZoom)
		return res, nil
	}
	fmt.Fprintf(out, "wrote %s: %s, %d tiles, zooms %d-%d, %s transferred in %s\n", res.File, sizeText(res.Planned), res.Tiles,
		res.Extract.Header.MinZoom, res.Extract.Header.MaxZoom, sizeText(res.Extract.Transferred), time.Since(start).Round(time.Second))
	return res, nil
}

func runTilesList(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("hub tiles list", flag.ContinueOnError)
	cfgPath := fs.String("config", "hub.toml", "hub config")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := tilesConfig(*cfgPath)
	if err != nil {
		return err
	}
	dir := cfg.TilesDir()
	set, skipped, err := pmtiles.OpenSet(dir)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(out, "%s: no tiles directory yet\n", dir)
		return nil
	}
	if err != nil {
		return err
	}
	defer set.Close()
	fmt.Fprintln(out, dir)
	for _, c := range set.Coverage() {
		fmt.Fprintf(out, "  %s  z%d-%d  %.4f,%.4f,%.4f,%.4f  %s\n", c.Name, c.MinZoom, c.MaxZoom,
			c.Bounds[0], c.Bounds[1], c.Bounds[2], c.Bounds[3], sizeText(c.Size))
	}
	if len(set.Coverage()) == 0 {
		fmt.Fprintln(out, "  (no basemap files)")
	}
	for _, s := range skipped {
		fmt.Fprintf(out, "  skipped %s: %v\n", s.Name, s.Err)
	}
	return nil
}

// runTilesBase fetches the two files a hub always keeps: the world at low zoom and
// Japan at every zoom.
func runTilesBase(ctx context.Context, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("hub tiles base", flag.ContinueOnError)
	fs.SetOutput(errOut)
	cfgPath := fs.String("config", "hub.toml", "hub config")
	worldZoom := fs.Int("world-zoom", 8, "deepest zoom of the world file")
	source := fs.String("source", "", "archive URL or path (default [basemap] source, else the newest Protomaps build)")
	dry := fs.Bool("dry-run", false, "print the planned sizes; fetch no tile data")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := tilesConfig(*cfgPath)
	if err != nil {
		return err
	}
	world := tileOptions(cfg, *source)
	world.BBox, world.MaxZoom, world.Name, world.DryRun = [4]float64{-180, -85.0511, 180, 85.0511}, *worldZoom, "base_world", *dry
	japan := tileOptions(cfg, *source)
	japan.BBox, japan.MaxZoom, japan.Name, japan.DryRun = japanBBox, 15, "base_japan", *dry
	var total int64
	resolved := ""
	for _, o := range []hub.TileFetchOptions{world, japan} {
		if o.Source == "" {
			o.Source = resolved // the build of the first file: the index is read once
		}
		res, err := fetchArea(ctx, o, out, errOut)
		if err != nil {
			return fmt.Errorf("%s: %w", o.Name, err)
		}
		resolved = res.Source
		total += res.Planned
	}
	fmt.Fprintf(out, "total %s\n", sizeText(total))
	return nil
}

func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.1f KB", float64(n)/1024)
}
