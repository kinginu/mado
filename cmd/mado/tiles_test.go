package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/pmtiles"
)

func TestHubTilesCLI(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "planet.pmtiles")
	var tiles []pmtiles.Tile
	for z := uint8(0); z <= 3; z++ {
		for x := range uint32(1) << z {
			for y := range uint32(1) << z {
				tiles = append(tiles, pmtiles.Tile{Z: z, X: x, Y: y, Data: []byte{byte(z), byte(x), byte(y)}})
			}
		}
	}
	if _, err := pmtiles.WriteFile(src, pmtiles.WriteOptions{TileType: pmtiles.TileTypeMVT, TileCompression: pmtiles.CompressionGzip,
		Bounds: [4]float64{-180, -85, 180, 85}, Metadata: []byte(`{"version":"4.2.0"}`)}, tiles); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "hub.toml")
	db := filepath.Join(dir, "hub.db")
	os.WriteFile(cfg, []byte("base_url = \"https://mado.example.org\"\ndb_path = \""+db+"\"\n[basemap]\nsource = \""+src+"\"\n"), 0o600)
	ctx := context.Background()
	run := func(args ...string) (string, error) {
		var out, errOut bytes.Buffer
		err := runHubTiles(ctx, append(args, "--config", cfg), &out, &errOut)
		return out.String(), err
	}

	if out, err := run("list"); err != nil || !strings.Contains(out, "no tiles directory") {
		t.Fatalf("list before: %v %q", err, out)
	}
	out, err := run("fetch", "--bbox", "139.7,35.6,139.8,35.7", "--dry-run")
	if err != nil || !strings.Contains(out, "planned area_139.700_35.600_139.800_35.700_z0-15_planet.pmtiles") || !strings.Contains(out, "basemap 4.2.0") {
		t.Fatalf("dry run: %v %q", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "tiles")); !os.IsNotExist(err) {
		t.Errorf("a dry run made the directory: %v", err)
	}
	if out, err := run("fetch", "--bbox", "139.7,35.6,139.8,35.7", "--max-zoom", "3", "--name", "tokyo"); err != nil || !strings.Contains(out, "wrote tokyo.pmtiles") {
		t.Fatalf("fetch: %v %q", err, out)
	}
	if out, err := run("fetch", "--bbox", "139.7,35.6,139.8,35.7", "--max-bytes", "10"); err == nil || !strings.Contains(err.Error(), "--max-bytes") {
		t.Errorf("max-bytes: %v %q", err, out)
	}
	if _, err := run("fetch", "--bbox", "139.7,35.6"); err == nil {
		t.Errorf("short bbox accepted")
	}
	out, err = run("base", "--world-zoom", "2", "--dry-run")
	if err != nil || !strings.Contains(out, "planned base_world.pmtiles") || !strings.Contains(out, "planned base_japan.pmtiles") || !strings.Contains(out, "total") {
		t.Fatalf("base dry run: %v %q", err, out)
	}
	out, err = run("list")
	if err != nil || !strings.Contains(out, "tokyo.pmtiles  z0-3  139.7000,35.6000,139.8000,35.7000") || strings.Contains(out, "base_") {
		t.Fatalf("list: %v %q", err, out)
	}
	if _, err := run("nope"); err == nil {
		t.Errorf("unknown subcommand accepted")
	}
}
