package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/kinginu/mado/internal/hub"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kbimport"
)

const kbImportUsage = `usage:
  mado hub kb-import vault <dir> --user <sub> [--config hub.toml] [--source name] [--prefix path]
        [--include glob]… [--exclude glob]… [--mapping rules.toml] [--tag-items] [--dry-run] [--report r.json]
  mado hub kb-import latex <dir> --user <sub> [--config hub.toml] [--book CS6290] [--prefix 講義]
        [--tex-image image | --no-figures] [--scratch dir] [--english] [--no-map] [--chapters 1,2]
        [--dry-run] [--report r.json]`

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// runHubKBImport imports a vault or a book into one user's knowledge base, with the
// real page checker, and prints the report (DESIGN §33.20).
func runHubKBImport(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "vault" && args[0] != "latex" {
		return errors.New(kbImportUsage)
	}
	kind := args[0]
	fs := flag.NewFlagSet("hub kb-import "+kind, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", "hub.toml", "hub config")
	user := fs.String("user", "", "the user's OIDC subject (users.sub)")
	source := fs.String("source", "", "the import set's name (re-imports with the same name update)")
	prefix := fs.String("prefix", "", "target path prefix")
	var include, exclude stringList
	fs.Var(&include, "include", "glob of vault paths to import (repeatable)")
	fs.Var(&exclude, "exclude", "glob of vault paths to skip (repeatable)")
	mapping := fs.String("mapping", "", "per-folder rules (TOML)")
	tagItems := fs.Bool("tag-items", false, "create an item per tag")
	book := fs.String("book", "", "book folder name (default the course code)")
	texImage := fs.String("tex-image", kbimport.DefaultTeXImage, "Docker image for TikZ figures")
	noFigures := fs.Bool("no-figures", false, "skip the figures")
	scratch := fs.String("scratch", "", "scratch directory for figure builds")
	english := fs.Bool("english", false, "also import the English edition under en/")
	noMap := fs.Bool("no-map", false, "do not create the draft map")
	chapters := fs.String("chapters", "", "only these chapter numbers (comma-separated)")
	dry := fs.Bool("dry-run", false, "convert and check, store nothing")
	reportPath := fs.String("report", "", "write the JSON report here")
	rest := args[1:]
	var dir string
	for {
		if err := fs.Parse(rest); err != nil {
			return fmt.Errorf("%v\n%s", err, kbImportUsage)
		}
		if fs.NArg() == 0 {
			break
		}
		if dir != "" {
			return fmt.Errorf("one directory, not %q and %q\n%s", dir, fs.Arg(0), kbImportUsage)
		}
		dir, rest = fs.Arg(0), fs.Args()[1:]
	}
	if *user == "" || dir == "" {
		return errors.New(kbImportUsage)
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
	req := hub.KBImportRequest{Kind: kind, Path: dir, Source: *source, Prefix: *prefix, Include: include, Exclude: exclude,
		TagItems: *tagItems, Book: *book, English: *english, DryRun: *dry, Scratch: *scratch}
	if *mapping != "" {
		data, err := os.ReadFile(*mapping)
		if err != nil {
			return err
		}
		req.Mapping = string(data)
	}
	if !*noFigures {
		req.TeXImage = *texImage
	}
	if *noMap {
		off := false
		req.Map = &off
	}
	for _, c := range strings.Split(*chapters, ",") {
		if c = strings.TrimSpace(c); c != "" {
			n, err := strconv.Atoi(c)
			if err != nil {
				return fmt.Errorf("--chapters: %q is not a number", c)
			}
			req.Chapters = append(req.Chapters, n)
		}
	}
	ks := store.KBStore()
	ks.Checker = kb.Checker{}
	rep, err := hub.RunKBImport(ctx, cfg, store, ks, *user, req, func(p hub.KBImportProgress) {
		if p.Phase == "store" && p.Total > 0 && (p.Done%50 == 0 || p.Done == p.Total) {
			fmt.Fprintf(os.Stderr, "stored %d/%d\n", p.Done, p.Total)
		} else if p.Phase != "store" {
			fmt.Fprintf(os.Stderr, "%s…\n", p.Phase)
		}
	})
	if rep != nil {
		fmt.Fprint(out, rep.Text())
		if *reportPath != "" {
			data, _ := json.MarshalIndent(rep, "", " ")
			if werr := os.WriteFile(*reportPath, data, 0o644); werr != nil {
				return werr
			}
		}
	}
	return err
}
