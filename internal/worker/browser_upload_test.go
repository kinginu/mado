package worker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
)

// chooserDownloads has an open chooser and records SetFiles.
type chooserDownloads struct {
	browser.Downloads
	mu    sync.Mutex
	paths []string
}

func (c *chooserDownloads) Chooser(context.Context) (*browser.FileChooser, error) {
	return &browser.FileChooser{Host: "a.example"}, nil
}

func (c *chooserDownloads) SetFiles(_ context.Context, p []string) error {
	c.mu.Lock()
	c.paths = append(c.paths, p...)
	c.mu.Unlock()
	return nil
}

func uploadArgs(name, data string, person bool) map[string]any {
	return map[string]any{"file_id": "f1", "name": name, "mime": "text/plain", "data": base64.StdEncoding.EncodeToString([]byte(data)), "person": person}
}

func TestUploadStagedAndGated(t *testing.T) {
	pg := &browsertest.Page{URL: "https://a.example/upload", Title: "Upload"}
	dl := &chooserDownloads{}
	m, in := actionManager(t, pg.Snapshotter(), pg.Actor(), dl)
	root := t.TempDir()
	in.mu.Lock()
	in.ep.UploadsDir, in.control = root, proto.ControlAgent
	in.mu.Unlock()
	send := func(args any, ap *proto.BrowserApproved) *proto.BrowserResult {
		b, _ := json.Marshal(args)
		return m.action(context.Background(), in, &proto.BrowserAction{RequestID: "r", User: "alice", BrowserSessionID: "b1",
			Action: "upload", Args: b, Approved: ap})
	}
	// The model's upload needs the owner; approved, it is staged and given to the chooser.
	r := send(map[string]string{"file_id": "f1"}, nil)
	if r.Code != proto.BrowserNeedsApproval || r.Pending == nil || r.Pending.Reason != browser.ReasonUpload {
		t.Fatalf("%+v", r)
	}
	r = send(uploadArgs("../../etc/ré sumé.txt", "hello", false), &proto.BrowserApproved{ApprovalID: "a1", Fingerprint: r.Pending.Fingerprint})
	if !r.OK || len(dl.paths) != 1 {
		t.Fatalf("%+v %v", r, dl.paths)
	}
	p := dl.paths[0]
	if !strings.HasPrefix(p, "/uploads/") || filepath.Base(p) != "ré sumé.txt" || strings.Count(p, "/") != 3 {
		t.Fatalf("path %q", p)
	}
	host := filepath.Join(root, strings.TrimPrefix(p, "/uploads/"))
	fi, err := os.Stat(host)
	b, _ := os.ReadFile(host)
	di, _ := os.Stat(filepath.Dir(host))
	if err != nil || fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 || string(b) != "hello" {
		t.Fatalf("staged %v %v %q", fi, err, b)
	}
	// In human control: the owner's own choice runs, the model's does not.
	m.control(context.Background(), in, &proto.BrowserControl{Control: proto.ControlHuman})
	if r := send(uploadArgs("a.txt", "x", false), &proto.BrowserApproved{ApprovalID: "a2"}); r.Code != proto.BrowserOwnerControl {
		t.Fatalf("model in human control: %+v", r)
	}
	if r := send(uploadArgs("b.txt", "yy", true), &proto.BrowserApproved{ApprovalID: "p1"}); !r.OK || len(dl.paths) != 2 {
		t.Fatalf("person: %+v", r)
	}
	if r := send(uploadArgs("b.txt", "yy", true), &proto.BrowserApproved{ApprovalID: "p1"}); r.OK {
		t.Fatalf("person approval twice: %+v", r)
	}
	if r := send(uploadArgs("c.txt", "z", true), nil); r.OK {
		t.Fatalf("person without approval: %+v", r)
	}
	// Bad content.
	if r := send(map[string]any{"file_id": "f1", "data": "%%%", "person": true}, &proto.BrowserApproved{ApprovalID: "p3"}); r.Code != proto.BrowserBadRequest {
		t.Fatalf("bad base64: %+v", r)
	}
	big := map[string]any{"file_id": "f1", "data": strings.Repeat("A", base64.StdEncoding.EncodedLen(maxUploadBytes)+4), "person": true}
	if r := send(big, &proto.BrowserApproved{ApprovalID: "p4"}); r.Code != proto.BrowserBadRequest {
		t.Fatalf("too large: %+v", r)
	}
	// Detach deletes every staged file.
	m.detach(in)
	if ents, _ := os.ReadDir(root); len(ents) != 0 {
		t.Fatalf("left %v", ents)
	}
}

// The test site's upload form receives the staged file, chosen by the model (after
// approval) and by the owner in human control, in the runtime's real image.
func TestUploadRealRuntime(t *testing.T) {
	site := testsite.Start()
	defer site.Close()
	m, in, hub := realManager(t, site, time.Hour)
	ctx := context.Background()
	v := in.viewOf()
	submit := func() {
		t.Helper()
		sid := v.targetSession(v.pinnedID())
		if err := cdp.Evaluate(ctx, v.conn, sid, `document.querySelector('form').submit()`, nil); err != nil {
			t.Fatal(err)
		}
	}
	waitUploads := func(n int) {
		t.Helper()
		waitUntil(t, "the upload posted", 10*time.Second, func() bool { return len(site.Site.Uploads()) >= n })
	}
	openChooser := func() {
		t.Helper()
		doActionOK(t, m, in, "open", map[string]string{"url": site.URL + "/upload"})
		ref := realRef(t, m, in, "button", "File")
		if r := doAction(m, in, "click", map[string]string{"ref": ref}); !r.OK {
			t.Fatalf("click the file input: %+v", r)
		}
		waitUntil(t, "the chooser event", 5*time.Second, func() bool { return hub.has(proto.EvFileChooser, "") })
	}
	send := func(args any, ap *proto.BrowserApproved) *proto.BrowserResult {
		b, _ := json.Marshal(args)
		return m.action(ctx, in, &proto.BrowserAction{RequestID: "r", User: "alice", BrowserSessionID: cvBSID, Action: "upload", Args: b, Approved: ap})
	}

	openChooser()
	r := send(map[string]string{"file_id": "f1"}, nil)
	if r.Code != proto.BrowserNeedsApproval || r.Pending == nil {
		t.Fatalf("unapproved: %+v", r)
	}
	if r := send(uploadArgs("notes ü 資料.txt", "hello world", false), &proto.BrowserApproved{ApprovalID: "a1", Fingerprint: r.Pending.Fingerprint}); !r.OK {
		t.Fatalf("approved: %+v", r)
	}
	submit()
	waitUploads(1)
	if got := site.Site.Uploads()[0]; got != "notes ü 資料.txt:11" {
		t.Fatalf("uploaded %q", got)
	}
	// The owner's own choice while holding control.
	openChooser()
	m.control(ctx, in, &proto.BrowserControl{BrowserSessionID: cvBSID, Control: proto.ControlHuman})
	if r := send(uploadArgs("mine.txt", "abc", false), &proto.BrowserApproved{ApprovalID: "a2"}); r.Code != proto.BrowserOwnerControl {
		t.Fatalf("the model's upload in human control: %+v", r)
	}
	if r := send(uploadArgs("mine.txt", "abc", true), &proto.BrowserApproved{ApprovalID: "p1"}); !r.OK {
		t.Fatalf("person: %+v", r)
	}
	submit()
	waitUploads(2)
	if got := site.Site.Uploads()[1]; got != "mine.txt:3" {
		t.Fatalf("uploaded %q", got)
	}
	// Staged files live until the detach.
	in.mu.Lock()
	root := in.ep.UploadsDir
	in.mu.Unlock()
	if ents, _ := os.ReadDir(root); len(ents) != 2 {
		t.Fatalf("staged %d", len(ents))
	}
	m.close()
	if ents, _ := os.ReadDir(root); len(ents) != 0 {
		t.Fatalf("left %d after the shutdown", len(ents))
	}
}

func doActionOK(t *testing.T, m *browserManager, in *browserInstance, action string, args any) {
	t.Helper()
	if r := doAction(m, in, action, args); !r.OK {
		t.Fatalf("%s: %+v", action, r)
	}
}
