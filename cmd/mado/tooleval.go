package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/kinginu/mado/internal/hub"
)

// runHubToolEval runs the hub tools' evaluation (DESIGN §35.1) against a real model: a
// router profile's upstream or a [[chat.models]] entry of hub.toml, on a throwaway hub,
// and prints per task the pass rate and the malformed calls. Only the model is called.
func runHubToolEval(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("hub tooleval", flag.ExitOnError)
	cfgPath := fs.String("config", "hub.toml", "hub config (for the model and its key)")
	profile := fs.String("profile", "", "a router profile; its main upstream is the model under test")
	upstream := fs.String("upstream", "", "with --profile: another upstream of the profile")
	chatModel := fs.String("chat-model", "", "a [[chat.models]] name instead of a profile")
	tasks := fs.String("tasks", "", "comma-separated task ids (default all)")
	repeat := fs.Int("repeat", 1, "runs per task")
	asJSON := fs.Bool("json", false, "print the results as JSON")
	fs.Parse(args)
	cfg, err := hub.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	var m hub.ChatModelConfig
	switch {
	case *chatModel != "":
		found := false
		for _, c := range cfg.Chat.Models {
			if c.Name == *chatModel {
				m, found = c, true
			}
		}
		if !found {
			return fmt.Errorf("no [[chat.models]] named %q", *chatModel)
		}
	case *profile != "":
		var p *hub.ProfileConfig
		for i := range cfg.Profiles {
			if cfg.Profiles[i].Name == *profile {
				p = &cfg.Profiles[i]
			}
		}
		if p == nil || len(p.Upstreams) == 0 {
			return fmt.Errorf("no router profile %q with upstreams", *profile)
		}
		name := *upstream
		if name == "" {
			name = p.Main
		}
		u, ok := p.Upstreams[name]
		if !ok {
			return fmt.Errorf("profile %q has no upstream %q", *profile, name)
		}
		m = hub.ChatModelConfig{BaseURL: u.BaseURL, Model: u.Model, KeyRef: u.KeyRef, AuthHeader: u.AuthHeader, Kind: u.Kind,
			ContextWindow: u.ContextWindow, MaxOutput: u.MaxOutput, TimeoutFirstByte: u.TimeoutFirstByte, TimeoutTotal: u.TimeoutTotal}
	default:
		return errors.New("usage: mado hub tooleval --profile NAME [--upstream U] | --chat-model NAME [--tasks a,b] [--repeat N] [--json] [--config hub.toml]")
	}
	secrets, err := hub.LoadSecrets(cfg.SecretsFile)
	if err != nil {
		return err
	}
	opt := hub.EvalOptions{Model: m, Keys: secrets.Keys, Repeat: *repeat}
	if *tasks != "" {
		opt.Tasks = strings.Split(*tasks, ",")
	}
	rs, err := hub.RunToolEval(ctx, opt)
	if err != nil {
		return err
	}
	if *asJSON {
		b, _ := json.MarshalIndent(rs, "", "  ")
		fmt.Fprintln(out, string(b))
		return nil
	}
	fmt.Fprintf(out, "model %s at %s\n%s", m.Model, m.BaseURL, hub.FormatEvalReport(rs))
	return nil
}
