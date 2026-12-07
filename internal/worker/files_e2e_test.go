package worker

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/proto"
)

// The Files tab (DESIGN §40.2) end to end: the real hub and daemon, a code session, and
// uploads, listings and downloads over the worker's WebSocket in pieces.
func TestFilesTabThroughWorker(t *testing.T) {
	r := newRig(t, newUpstream(t))
	project := filepath.Join(r.cfg.ProjectRoots[0], "p")
	os.MkdirAll(filepath.Join(project, "sub"), 0o755)
	os.WriteFile(filepath.Join(project, "a.txt"), []byte("a"), 0o644)
	r.startDaemon()
	ms, _ := r.store.Machines()
	sid := r.newSession(ms[0].ID, project)
	base := "/api/sessions/" + sid

	raw := func(method, path string, body []byte) (int, []byte) {
		var me struct{ CSRF string }
		json.Unmarshal([]byte(r.get("/api/me")), &me)
		req, _ := http.NewRequest(method, r.hubURL+path, bytes.NewReader(body))
		req.Header.Set("Origin", r.hubURL)
		req.Header.Set("X-CSRF-Token", me.CSRF)
		resp, err := r.web.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, out
	}

	code, out := raw("GET", base+"/files/list?path=.", nil)
	var l proto.FSListing
	json.Unmarshal(out, &l)
	if code != 200 || len(l.Entries) != 2 || l.Entries[0].Name != "sub" || l.Entries[1].Name != "a.txt" {
		t.Fatalf("list %d %s", code, out)
	}

	data := bytes.Repeat([]byte("0123456789abcdef"), proto.FSChunk/5) // a few pieces
	if code, out := raw("POST", base+"/files/upload?dir="+url.QueryEscape(filepath.Join(project, "sub"))+"&name=x.bin", data); code != 201 {
		t.Fatalf("upload %d %s", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(project, "sub", "x.bin")); !bytes.Equal(b, data) {
		t.Fatalf("uploaded %d bytes, want %d", len(b), len(data))
	}
	if code, out := raw("POST", base+"/files/upload?dir=sub&name=x.bin", []byte("other")); code != 409 {
		t.Fatalf("existing name %d %s", code, out)
	}
	if code, out := raw("POST", base+"/files/upload?dir=..&name=y", []byte("y")); code != 403 {
		t.Fatalf("outside %d %s", code, out)
	}
	if code, out := raw("POST", base+"/files/upload?inbox=1&name=drop.txt", []byte("dropped")); code != 201 || !strings.Contains(string(out), `"rel":".mado/inbox/drop.txt"`) {
		t.Fatalf("inbox %d %s", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(project, ".mado", "inbox", "drop.txt")); string(b) != "dropped" {
		t.Fatalf("inbox file %q", b)
	}
	if code, out := raw("GET", base+"/file/download?path=sub/x.bin", nil); code != 200 || !bytes.Equal(out, data) {
		t.Fatalf("download %d, %d bytes", code, len(out))
	}
	rows, _ := r.store.AuditFor("local", 20)
	var acts []string
	for _, a := range rows {
		acts = append(acts, a.Action)
	}
	if !strings.Contains(strings.Join(acts, " "), "file_download file_upload file_upload") {
		t.Errorf("audit %v", acts)
	}
}
