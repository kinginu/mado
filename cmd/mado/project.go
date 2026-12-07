package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/hub"
)

const projectUsage = `usage:
  mado hub project list --user <sub> [--config hub.toml] [--all]
  mado hub project plan <project> --user <sub> [--scope all|sessions] [--config hub.toml]
  mado hub project archive <project> --user <sub> [--scope all|sessions] [--config hub.toml]
  mado hub project restore <archive-id> | --file <bundle> --user <sub> [--config hub.toml]
  mado hub project delete <project> --user <sub> --confirm <title> [--bundle] [--config hub.toml]
  mado hub compact [--config hub.toml]   (with the hub stopped: VACUUM and incremental auto_vacuum)`

// runHubProject is the owner's CLI for project archives (DESIGN §38.6). It works on the
// database directly, like the other hub subcommands; run it while the project is idle.
func runHubProject(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(projectUsage)
	}
	verb := args[0]
	fs := flag.NewFlagSet("hub project "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", "hub.toml", "hub config")
	user := fs.String("user", "", "the owner's OIDC subject (users.sub)")
	scope := fs.String("scope", hub.ArchiveAll, "all or sessions")
	file := fs.String("file", "", "a bundle file")
	confirm := fs.String("confirm", "", "the project's title")
	bundle := fs.Bool("bundle", false, "write a bundle before deleting")
	all := fs.Bool("all", false, "list restored and deleted projects too")
	var arg string
	rest := args[1:]
	for {
		if err := fs.Parse(rest); err != nil {
			return fmt.Errorf("%v\n%s", err, projectUsage)
		}
		if fs.NArg() == 0 {
			break
		}
		if arg != "" {
			return errors.New(projectUsage)
		}
		arg, rest = fs.Arg(0), fs.Args()[1:]
	}
	if *user == "" {
		return errors.New(projectUsage)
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
	a, err := hub.NewArchiver(store, cfg.Chat.DataDir, cfg.Archive.Dir)
	if err != nil {
		return err
	}
	show := func(v any) {
		b, _ := json.MarshalIndent(v, "", "  ")
		fmt.Fprintln(out, string(b))
	}
	switch verb {
	case "list":
		var rows []*hub.ArchiveRow
		if *all {
			rows, err = a.List(ctx, *user)
		} else {
			rows, err = a.List(ctx, *user, "archived")
		}
		if err != nil {
			return err
		}
		for _, r := range rows {
			found := "bundle not found"
			if r.BundleFound {
				found = r.Bundle
			} else if r.Bundle == "" {
				found = "no bundle"
			}
			fmt.Fprintf(out, "%s  %-9s %-8s %s  %s  %d bytes  %s\n", r.ID, r.State, r.Scope,
				time.UnixMilli(r.CreatedAt).UTC().Format("2006-01-02"), r.Title, r.Size, found)
		}
		return nil
	case "plan", "archive", "delete":
		if arg == "" {
			return errors.New(projectUsage)
		}
		sc := *scope
		if verb == "delete" {
			sc = hub.ArchiveAll
		}
		pl, err := a.Plan(ctx, *user, arg, sc)
		if err != nil {
			return err
		}
		if verb == "plan" {
			show(pl)
			return nil
		}
		opt := hub.ArchiveOptions{}
		if verb == "delete" {
			if strings.TrimSpace(*confirm) != pl.Title {
				return fmt.Errorf("give --confirm %q to delete the project for good", pl.Title)
			}
			opt = hub.ArchiveOptions{Delete: true, NoBundle: !*bundle}
		}
		row, err := a.Archive(ctx, pl, opt)
		if err != nil {
			return err
		}
		store.Audit("cli", "project_"+verb, pl.Project+" "+row.ID+" "+row.Bundle)
		show(row)
		return nil
	case "restore":
		if (arg == "") == (*file == "") {
			return errors.New(projectUsage)
		}
		row, err := a.Restore(ctx, *user, arg, *file)
		if err != nil {
			return err
		}
		store.Audit("cli", "project_restore", row.Project+" "+row.ID)
		show(row)
		return nil
	}
	return errors.New(projectUsage)
}

// runHubCompact rewrites the database once with VACUUM, which also turns on
// incremental auto_vacuum, so later archives return their space at once.
func runHubCompact(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("hub compact", flag.ContinueOnError)
	cfgPath := fs.String("config", "hub.toml", "hub config")
	if err := fs.Parse(args); err != nil {
		return err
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
	before, after, err := store.Compact(ctx)
	if err != nil {
		return err
	}
	store.Audit("cli", "db_compact", fmt.Sprintf("%d -> %d", before, after))
	fmt.Fprintf(out, "database %d -> %d bytes\n", before, after)
	return nil
}
