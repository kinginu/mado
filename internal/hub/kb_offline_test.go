package hub

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// The offline track (DESIGN §33.22): the settings view is a shell route, the worker keeps
// KaTeX and the widget host for reading offline, and the lists the sync compares carry
// what it needs to fetch only what changed.

func TestKBOfflineShellAndWorker(t *testing.T) {
	x, _ := newKBHub(t)
	resp, err := x.c.Get(x.srv.URL + "/kb/offline")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("X-Mado-Shell") != uiVersion {
		t.Errorf("/kb/offline: %s %v", resp.Status, resp.Header)
	}
	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if r, _ := anon.Get(x.srv.URL + "/kb/offline"); r == nil || r.StatusCode != http.StatusSeeOther {
		t.Errorf("anonymous /kb/offline: %v", r)
	}
	r, err := anon.Get(x.srv.URL + "/sw.js")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	sw := string(b)
	for _, want := range []string{`"vendor/katex.mjs"`, `"kb/offline.js"`, `"/kb/widget-host"`} {
		if !strings.Contains(sw, want) {
			t.Errorf("sw.js lacks %s", want)
		}
	}
	for _, not := range []string{"maplibre", `"/api`} {
		if strings.Contains(sw, not) {
			t.Errorf("sw.js names %s", not)
		}
	}
}

func TestKBOfflineChangeLists(t *testing.T) {
	x, _ := newKBHub(t)
	var pl struct {
		Pages []struct {
			ID        string
			Path      string
			HTML      string
			Version   int64
			UpdatedAt int64 `json:"updated_at"`
		}
	}
	if st := x.getJSON(t, "/api/kb/pages", &pl); st != 200 || len(pl.Pages) == 0 {
		t.Fatalf("pages %d", st)
	}
	for _, p := range pl.Pages {
		if p.Version <= 0 || p.UpdatedAt <= 0 || p.Path == "" || p.HTML != "" {
			t.Errorf("page row %+v", p)
		}
	}
	var ml struct {
		Maps []struct {
			ID        string
			UpdatedAt int64 `json:"updated_at"`
		}
	}
	if st := x.getJSON(t, "/api/kb/maps", &ml); st != 200 || len(ml.Maps) == 0 {
		t.Fatalf("maps %d", st)
	}
	for _, m := range ml.Maps {
		if m.UpdatedAt <= 0 {
			t.Errorf("map row %+v", m)
		}
	}
	// a page's version in the list moves with a change, so the sync refetches it
	id := pl.Pages[0].ID
	var head struct{ Version int64 }
	x.getJSON(t, "/api/kb/pages/"+id+"/head", &head)
	if head.Version != pl.Pages[0].Version {
		t.Errorf("head %d, list %d", head.Version, pl.Pages[0].Version)
	}
}
