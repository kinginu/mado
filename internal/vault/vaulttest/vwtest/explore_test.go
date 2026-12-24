package vwtest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestExplore brings a populated server up and leaves it running, for hand probing:
// MADO_VW_EXPLORE=<scratch dir> [MADO_VW_HTTP_URL=http://127.0.0.1:port to use a running server].
func TestExplore(t *testing.T) {
	dir := os.Getenv("MADO_VW_EXPLORE")
	if dir == "" {
		t.Skip("MADO_VW_EXPLORE not set")
	}
	var s *Server
	if u := os.Getenv("MADO_VW_HTTP_URL"); u != "" {
		s = Attach(u)
	} else {
		var err error
		if s, err = Start(context.Background(), dir, Image, "mado-bw-explore"); err != nil {
			t.Fatal(err)
		}
	}
	sc, err := Populate(s, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.MarshalIndent(map[string]any{"url": s.URL, "ca": s.CAFile, "scenario": sc, "agent_password": sc.Agent.Password,
		"owner_password": sc.Owner.Password}, "", " ")
	if err := os.WriteFile(filepath.Join(dir, "scenario.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("server %s; scenario in %s", s.URL, filepath.Join(dir, "scenario.json"))
}
