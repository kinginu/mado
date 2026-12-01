package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/kinginu/mado/internal/hub"
	"github.com/kinginu/mado/internal/kb"
)

// runHubKBFixtures loads the knowledge-base sample content (DESIGN §33.13) into one
// user's knowledge base and lays out and freezes both maps, for scratch hubs. It fails
// if any of it already exists.
func runHubKBFixtures(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("hub kb-fixtures", flag.ExitOnError)
	cfgPath := fs.String("config", "hub.toml", "hub config")
	user := fs.String("user", "", "the user's OIDC subject (users.sub)")
	fs.Parse(args)
	if *user == "" {
		return errors.New("usage: mado hub kb-fixtures --user <sub> [--config hub.toml]")
	}
	cfg, err := hub.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	store, err := hub.OpenStore(cfg.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()
	ctx := context.Background()
	if err := kb.LoadFixtures(ctx, store.KBStore(), *user, nil); err != nil {
		return fmt.Errorf("loading the fixtures: %w", err)
	}
	if err := kb.LayOutFixtures(ctx, store.KBStore(), *user); err != nil {
		return fmt.Errorf("laying out the fixture maps: %w", err)
	}
	fmt.Fprintf(out, "loaded the knowledge fixtures (maps ca and os, laid out and frozen; 4 pages) for %s\n", *user)
	return nil
}
