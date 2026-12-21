package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/hub"
	"github.com/kinginu/mado/internal/worker"
)

const eventUsage = `usage:
  mado event emit <name> --at <RFC 3339 time> [--hub URL] [--token T | --token-file F]
      (MADO_HUB_URL and MADO_EVENT_TOKEN stand in for --hub and --token)
  mado event job set <job> --event E --user <sub> --page P --section S --kind chat|code --item N
      [--profile P] [--folder F] [--config hub.toml]
  mado event job list [--event E] [--config hub.toml]
  mado event job rm <job> [--config hub.toml]
  mado event log [--event E] [--limit 50] [--config hub.toml]`

// emitTimeout is above a code session's 2-minute wait for its worker.
const emitTimeout = 6 * time.Minute

func runEvent(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(eventUsage)
	}
	switch args[0] {
	case "emit":
		return runEventEmit(ctx, args[1:], out)
	case "job":
		if len(args) < 2 {
			return errors.New(eventUsage)
		}
		return runEventJob(args[1], args[2:], out)
	case "log":
		return runEventLog(args[1:], out)
	}
	return errors.New(eventUsage)
}

// parseWithArg parses flags around at most one positional argument.
func parseWithArg(fs *flag.FlagSet, args []string) (string, error) {
	var arg string
	for {
		if err := fs.Parse(args); err != nil {
			return "", fmt.Errorf("%v\n%s", err, eventUsage)
		}
		if fs.NArg() == 0 {
			return arg, nil
		}
		if arg != "" {
			return "", errors.New(eventUsage)
		}
		arg, args = fs.Arg(0), fs.Args()[1:]
	}
}

func newEventFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func runEventEmit(ctx context.Context, args []string, out io.Writer) error {
	fs := newEventFlags("event emit")
	at := fs.String("at", "", "the scheduled time (RFC 3339)")
	hubURL := fs.String("hub", os.Getenv("MADO_HUB_URL"), "hub base URL")
	token := fs.String("token", os.Getenv("MADO_EVENT_TOKEN"), "the [events] key")
	tokenFile := fs.String("token-file", "", "a file holding the [events] key")
	name, err := parseWithArg(fs, args)
	if err != nil {
		return err
	}
	if name == "" || *at == "" {
		return errors.New(eventUsage)
	}
	if err := hub.CheckEventName("event", name); err != nil {
		return err
	}
	if _, err := hub.NormalizeEventTime(*at); err != nil {
		return err
	}
	tok := *token
	if *tokenFile != "" {
		b, err := os.ReadFile(worker.ExpandHome(*tokenFile))
		if err != nil {
			return err
		}
		tok = strings.TrimSpace(string(b))
	}
	if *hubURL == "" || tok == "" {
		return errors.New("the hub URL and the token are required (--hub/MADO_HUB_URL, --token/MADO_EVENT_TOKEN or --token-file)")
	}
	body, _ := json.Marshal(map[string]string{"name": name, "at": *at})
	ctx, cancel := context.WithTimeout(ctx, emitTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(*hubURL, "/")+"/api/events/emit", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct{ Error string }
		_ = json.Unmarshal(b, &e)
		return fmt.Errorf("emit refused: %s %s", resp.Status, e.Error)
	}
	var res hub.EmitResult
	if err := json.Unmarshal(b, &res); err != nil {
		return errors.New("bad emit response")
	}
	head := "fired"
	if res.Duplicate {
		head = "already fired; the earlier outcome"
		if !res.Done {
			head += " (still running)"
		}
	}
	fmt.Fprintf(out, "%s %s: %s\n", res.Event, res.At, head)
	failed := false
	for _, r := range res.Results {
		printLogRow(out, r, false)
		failed = failed || r.Outcome == hub.EventFailed
	}
	if failed {
		return errors.New("a job failed")
	}
	return nil
}

func printLogRow(out io.Writer, r hub.EventLogRow, withEvent bool) {
	line := "  "
	if withEvent {
		line = time.UnixMilli(r.CreatedAt).Local().Format("2006-01-02 15:04:05") + "  " + r.Event + " " + r.At + "  "
	}
	job := r.Job
	if job == "" {
		job = "-"
	}
	line += fmt.Sprintf("%-20s %-18s", job, r.Outcome)
	if r.SessionID != "" {
		line += " session=" + r.SessionID
	}
	if r.ApprovalID != "" {
		line += " approval=" + r.ApprovalID
	}
	if r.Detail != "" {
		line += "  " + r.Detail
	}
	if r.UpdatedAt != r.CreatedAt {
		line += "  (updated " + time.UnixMilli(r.UpdatedAt).Local().Format("2006-01-02 15:04:05") + ")"
	}
	fmt.Fprintln(out, line)
}

func openHubStore(cfgPath string) (*hub.Store, error) {
	cfg, err := hub.LoadConfig(cfgPath)
	if err != nil {
		return nil, err
	}
	return hub.OpenStore(cfg.DBPath)
}

func runEventJob(verb string, args []string, out io.Writer) error {
	fs := newEventFlags("event job " + verb)
	cfgPath := fs.String("config", "hub.toml", "hub config")
	event := fs.String("event", "", "the event name")
	user := fs.String("user", "", "the owner's OIDC subject (users.sub)")
	page := fs.String("page", "", "the page holding the brief")
	section := fs.String("section", "", "the section id of the brief")
	kind := fs.String("kind", "", "chat or code")
	item := fs.Int64("item", 0, "the work item id")
	profile := fs.String("profile", "", "the session profile")
	folder := fs.String("folder", "", "the session's folder")
	name, err := parseWithArg(fs, args)
	if err != nil {
		return err
	}
	store, err := openHubStore(*cfgPath)
	if err != nil {
		return err
	}
	defer store.Close()
	switch verb {
	case "list":
		jobs, err := store.EventJobs(*event)
		if err != nil {
			return err
		}
		for _, j := range jobs {
			approved := "unapproved"
			if j.ApprovedVersion > 0 {
				approved = fmt.Sprintf("approved v=%d", j.ApprovedVersion)
			}
			fmt.Fprintf(out, "%s  event=%s  %s#%s  %s item=%d  owner=%s  profile=%s  folder=%s  rev=%d  %s  last=%s\n",
				j.Name, j.Event, j.Page, j.Section, j.Kind, j.Item, j.Owner, j.Profile, j.Folder, j.Rev, approved, j.LastSession)
		}
		return nil
	case "rm":
		if name == "" {
			return errors.New(eventUsage)
		}
		ok, err := store.RemoveEventJob(name, "cli")
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no job %q", name)
		}
		fmt.Fprintf(out, "removed job %q\n", name)
		return nil
	case "set":
		if name == "" {
			return errors.New(eventUsage)
		}
		j := &hub.EventJob{Name: name}
		if old, err := store.EventJob(name); err == nil {
			*j = *old
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		// Flags given replace the stored fields; the others keep them.
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "event":
				j.Event = *event
			case "user":
				j.Owner = *user
			case "page":
				j.Page = *page
			case "section":
				j.Section = *section
			case "kind":
				j.Kind = *kind
			case "item":
				j.Item = *item
			case "profile":
				j.Profile = *profile
			case "folder":
				j.Folder = *folder
			}
		})
		changed, err := store.SetEventJob(j, "cli")
		if err != nil {
			return err
		}
		if !changed {
			fmt.Fprintf(out, "job %q unchanged (rev %d)\n", name, j.Rev)
			return nil
		}
		fmt.Fprintf(out, "job %q saved (rev %d); unapproved until the owner approves its card\n", name, j.Rev)
		return nil
	}
	return errors.New(eventUsage)
}

func runEventLog(args []string, out io.Writer) error {
	fs := newEventFlags("event log")
	cfgPath := fs.String("config", "hub.toml", "hub config")
	event := fs.String("event", "", "only this event")
	limit := fs.Int("limit", 50, "the newest rows")
	if _, err := parseWithArg(fs, args); err != nil {
		return err
	}
	store, err := openHubStore(*cfgPath)
	if err != nil {
		return err
	}
	defer store.Close()
	rows, err := store.EventLog(*event, *limit)
	if err != nil {
		return err
	}
	for _, r := range rows {
		printLogRow(out, r, true)
	}
	return nil
}
