package hub

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Imports through the routes (DESIGN §33.20): server paths under [kb_import] allow,
// uploaded vault zips, progress, reports, one run at a time.

func newImportHub(t *testing.T) (*chatHub, string, string) {
	t.Helper()
	x := newChatHub(t)
	var me struct{ Sub string }
	x.getJSON(t, "/api/me", &me)
	td, err := filepath.Abs("../kbimport/testdata")
	if err != nil {
		t.Fatal(err)
	}
	x.h.cfg.KBImport.Allow = []string{td}
	x.h.cfg.KBImport.Scratch = t.TempDir()
	return x, me.Sub, td
}

func (x *chatHub) waitImport(t *testing.T, id string) KBImportRun {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		var r KBImportRun
		if st := x.getJSON(t, "/api/kb/import/runs/"+id, &r); st != 200 {
			t.Fatalf("run %s: %d", id, st)
		}
		if r.State != "running" {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s still running: %+v", id, r)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestKBImportVaultRoute(t *testing.T) {
	x, _, td := newImportHub(t)
	mapping, _ := os.ReadFile(filepath.Join(td, "mapping.toml"))
	var started struct{ Run KBImportRun }
	if st := x.do(t, "POST", "/api/kb/import/markdown", map[string]any{"path": filepath.Join(td, "vault"), "prefix": "メモ",
		"mapping": string(mapping), "tag_items": true}, &started); st != 202 || started.Run.ID == "" {
		t.Fatalf("start %d %+v", st, started)
	}
	run := x.waitImport(t, started.Run.ID)
	if run.State != "done" || run.Counts["created"] != 20 {
		t.Fatalf("run %+v", run)
	}
	var rep struct {
		Pages  []struct{ ID, Status string }
		Counts map[string]int
	}
	if st := x.getJSON(t, "/api/kb/import/runs/"+run.ID+"/report", &rep); st != 200 || rep.Counts["created"] != 20 {
		t.Fatalf("report %d %+v", st, rep.Counts)
	}
	resp, err := x.c.Get(x.srv.URL + "/api/kb/import/runs/" + run.ID + "/report?format=text")
	if err != nil {
		t.Fatal(err)
	}
	text, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(text), "pages: created 20") || !strings.Contains(string(text), "unresolved links") {
		t.Errorf("text report:\n%s", text)
	}
	// the page is served, with its attachment stored as a hub file
	var page struct {
		Page        struct{ Path, HTML string }
		Attachments []struct{ Name string }
	}
	if st := x.getJSON(t, "/api/kb/pages/deltafs", &page); st != 200 || page.Page.Path != "メモ/Projects/DeltaFS 移植計画" || len(page.Attachments) != 1 {
		t.Fatalf("page %d %+v", st, page.Attachments)
	}
	resp, err = x.c.Get(x.srv.URL + "/api/kb/pages/deltafs/attachments/paper.pdf")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.HasPrefix(body, []byte("%PDF-")) {
		t.Errorf("attachment %d %q", resp.StatusCode, body[:min(len(body), 10)])
	}
	// the version history names the import
	var vs struct {
		Versions []struct {
			AuthorKind     string `json:"author_kind"`
			Model, Summary string
		}
	}
	x.getJSON(t, "/api/kb/pages/deltafs/versions", &vs)
	if len(vs.Versions) != 1 || vs.Versions[0].AuthorKind != "import" || vs.Versions[0].Model != "" || !strings.HasPrefix(vs.Versions[0].Summary, "import: ") {
		t.Errorf("versions %+v", vs)
	}
	// a second run updates nothing
	x.do(t, "POST", "/api/kb/import/markdown", map[string]any{"path": filepath.Join(td, "vault"), "prefix": "メモ", "mapping": string(mapping), "tag_items": true}, &started)
	if run := x.waitImport(t, started.Run.ID); run.Counts["unchanged"] != 20 {
		t.Errorf("re-run %+v", run)
	}
	var runs struct{ Runs []KBImportRun }
	if x.getJSON(t, "/api/kb/import/runs", &runs); len(runs.Runs) != 2 {
		t.Errorf("runs %+v", runs)
	}
	// only a stopped run resumes
	if st := x.do(t, "POST", "/api/kb/import/runs/"+run.ID+"/resume", nil, nil); st != 409 {
		t.Errorf("resume of a finished run: %d", st)
	}
}

func TestKBImportRefusals(t *testing.T) {
	x, sub, td := newImportHub(t)
	var e struct{ Error string }
	for _, p := range []string{"/etc", "relative/path", filepath.Join(td, "..", "..", "kb")} {
		if st := x.do(t, "POST", "/api/kb/import/markdown", map[string]any{"path": p}, &e); st != 400 {
			t.Errorf("path %s: %d %s", p, st, e.Error)
		}
	}
	if st := x.do(t, "POST", "/api/kb/import/markdown", map[string]any{"path": filepath.Join(td, "vault"), "mapping": "[[rule]]\npath = 1"}, &e); st != 400 {
		t.Errorf("bad mapping: %d", st)
	}
	// one import at a time per user
	kbImports.Lock()
	kbImports.running[sub] = "imp-busy"
	kbImports.Unlock()
	if st := x.do(t, "POST", "/api/kb/import/latex", map[string]any{"path": filepath.Join(td, "book")}, &e); st != 409 {
		t.Errorf("second run: %d %s", st, e.Error)
	}
	kbImports.Lock()
	delete(kbImports.running, sub)
	kbImports.Unlock()
	if st := x.getJSON(t, "/api/kb/import/runs/imp-none", nil); st != 404 {
		t.Errorf("unknown run: %d", st)
	}
}

func TestKBImportLatexRoute(t *testing.T) {
	x, _, td := newImportHub(t)
	var started struct{ Run KBImportRun }
	if st := x.do(t, "POST", "/api/kb/import/latex", map[string]any{"path": filepath.Join(td, "book")}, &started); st != 202 {
		t.Fatalf("start %d", st)
	}
	run := x.waitImport(t, started.Run.ID)
	if run.State != "done" || run.Counts["created"] != 3 {
		t.Fatalf("run %+v", run)
	}
	var m struct{ Map struct{ ID, State string } }
	if st := x.getJSON(t, "/api/kb/maps/cs1000-import", &m); st != 200 || m.Map.State != "draft" {
		t.Errorf("map %d %+v", st, m)
	}
}

func TestKBImportZipUpload(t *testing.T) {
	x, _, td := newImportHub(t)
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	root := filepath.Join(td, "vault")
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		w, _ := zw.Create(filepath.ToSlash(filepath.Join("my vault", rel)))
		data, _ := os.ReadFile(p)
		w.Write(data)
		return nil
	})
	zw.Close()
	post := func(data []byte) (int, KBImportRun) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		mw.WriteField("options", `{"prefix":"取り込み","exclude":["my vault/Templates/**"]}`)
		fw, _ := mw.CreateFormFile("file", "vault.zip")
		fw.Write(data)
		mw.Close()
		req, _ := http.NewRequest("POST", x.srv.URL+"/api/kb/import/markdown", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Origin", x.srv.URL)
		req.Header.Set("X-CSRF-Token", x.csrf)
		resp, err := x.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct{ Run KBImportRun }
		b, _ := io.ReadAll(resp.Body)
		_ = json.Unmarshal(b, &out)
		return resp.StatusCode, out.Run
	}
	st, run := post(zbuf.Bytes())
	if st != 202 {
		t.Fatalf("upload %d", st)
	}
	run = x.waitImport(t, run.ID)
	if run.State != "done" || run.Counts["created"] != 20 {
		t.Fatalf("run %+v", run)
	}
	var page struct{ Page struct{ Path string } }
	if x.getJSON(t, "/api/kb/pages/tlb", &page); page.Page.Path != "取り込み/my vault/Notes/TLB" {
		t.Errorf("path %q", page.Page.Path)
	}
	// a zip that escapes its directory is refused
	var evil bytes.Buffer
	zw = zip.NewWriter(&evil)
	w, _ := zw.Create("../escape.md")
	w.Write([]byte("# x"))
	zw.Close()
	if st, _ := post(evil.Bytes()); st != 400 {
		t.Errorf("unsafe zip: %d", st)
	}
	if entries, _ := os.ReadDir(x.h.cfg.KBImport.Scratch); len(entries) != 0 {
		t.Errorf("scratch left behind: %v", entries)
	}
}
