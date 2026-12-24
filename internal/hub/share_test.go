package hub

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/files"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/share"
)

type shareHub struct {
	*testHub
	dir string // the dir: target
}

func newShareHub(t *testing.T, on bool) *shareHub {
	t.Helper()
	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	tmp := t.TempDir()
	out := filepath.Join(tmp, "public")
	os.Mkdir(out, 0o755)
	cfg := &Config{BaseURL: srv.URL, Listen: "127.0.0.1:0", Chat: ChatConfig{DataDir: filepath.Join(tmp, "files")}}
	if on {
		cfg.Share = ShareConfig{BaseURL: "https://share.example.org/s/", Target: "dir:" + out}
	}
	store, err := OpenStore(filepath.Join(tmp, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	h, err := New(cfg, store, &Secrets{Keys: map[string]string{}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	h.blobs = files.Blobs{Dir: filepath.Join(tmp, "files")}
	handler = h.Handler()
	return &shareHub{testHub: &testHub{h: h, srv: srv, store: store}, dir: out}
}

// login is a browser with sub's web session and its CSRF token.
func (x *shareHub) login(t *testing.T, sub string) (*http.Client, string) {
	t.Helper()
	x.store.UpsertUser(User{Sub: sub, Email: sub + "@example.org"})
	id, err := x.store.CreateWebSession(sub, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c := browser()
	u, _ := url.Parse(x.srv.URL)
	c.Jar.SetCookies(u, []*http.Cookie{{Name: cookieSession, Value: id, Path: "/"}})
	return c, apiCSRF(t, c, x.srv.URL)
}

// openShare decrypts a key-sealed file as the reader's script does.
func openShare(t *testing.T, html []byte, key string) string {
	t.Helper()
	m := regexp.MustCompile(`id="payload"[^>]*>([^<]*)</script>`).FindSubmatch(html)
	if m == nil {
		t.Fatal("no payload")
	}
	raw, _ := base64.StdEncoding.DecodeString(string(m[1]))
	k, _ := base64.RawURLEncoding.DecodeString(key)
	blk, _ := aes.NewCipher(k)
	g, _ := cipher.NewGCM(blk)
	pt, err := g.Open(nil, raw[:12], raw[12:], nil)
	if err != nil {
		t.Fatal(err)
	}
	zr, _ := gzip.NewReader(bytes.NewReader(pt))
	js, _ := io.ReadAll(zr)
	var p struct{ T, B string }
	json.Unmarshal(js, &p)
	return p.T + "\n" + p.B
}

type previewOut struct {
	Token, SHA256, Title string
	Size                 int
	Warnings             []shareWarning
	Error                string
}

func waitShareState(t *testing.T, st *Store, owner, id, want string) *ShareRow {
	t.Helper()
	for range 200 {
		r, err := st.Share(owner, id)
		if err == nil && r.State == want {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	r, _ := st.Share(owner, id)
	t.Fatalf("share %s: %+v, want %s", id, r, want)
	return nil
}

func TestSharePagePublishRevoke(t *testing.T) {
	x := newShareHub(t, true)
	base := x.srv.URL
	c, csrf := x.login(t, "u1")
	ctx := context.Background()
	if _, err := x.h.kb.store.CreatePage(ctx, "u1", kb.NewPage{ID: "mood", Path: "notes/Mood", Title: "Mood", HTML: plainPageHTML, Label: kb.LabelAsk},
		kb.Author{Kind: kb.ActorPerson}); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"kind": "page", "ref": "mood", "html": `<article><h1>Mood</h1><p>calm</p></article>`}
	var pv previewOut
	if st := apiDo(t, c, base, csrf, "POST", "/api/shares/preview", body, &pv); st != 200 || pv.Token == "" || pv.Title != "Mood" {
		t.Fatalf("preview %d %+v", st, pv)
	}
	if len(pv.Warnings) != 1 || pv.Warnings[0].Code != "label_ask" {
		t.Errorf("warnings %+v", pv.Warnings)
	}
	bad := map[string]any{"kind": "page", "ref": "mood", "html": `<p>x</p><SCRIPT>alert(1)</SCRIPT>`}
	if st := apiDo(t, c, base, csrf, "POST", "/api/shares/preview", bad, nil); st != 400 {
		t.Errorf("script accepted: %d", st)
	}
	if st := apiDo(t, c, base, csrf, "POST", "/api/shares/preview", map[string]any{"kind": "page", "ref": "nope", "html": "<p>x</p>"}, nil); st != 404 {
		t.Errorf("unknown page: %d", st)
	}

	// The preview tab: the plaintext document, sandboxed.
	resp, err := c.Get(base + "/share-preview/" + pv.Token)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(doc), "<p>calm</p>") || !strings.HasPrefix(resp.Header.Get("Content-Security-Policy"), "sandbox;") ||
		resp.Header.Get("Cache-Control") != "no-store" || len(doc) != pv.Size {
		t.Fatalf("preview get %d %v", resp.StatusCode, resp.Header)
	}
	resp, _ = c.Get(base + "/share-preview/" + pv.Token + "?download=1")
	resp.Body.Close()
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, "Mood.html") {
		t.Errorf("download %q", cd)
	}

	// Another user sees nothing of it.
	c2, csrf2 := x.login(t, "u2")
	if resp, _ := c2.Get(base + "/share-preview/" + pv.Token); resp.StatusCode != 404 {
		t.Errorf("other user's preview: %d", resp.StatusCode)
	}
	if st := apiDo(t, c2, base, csrf2, "POST", "/api/shares", map[string]any{"token": pv.Token}, nil); st != 409 {
		t.Errorf("other user's publish: %d", st)
	}
	if st := apiDo(t, c2, base, csrf2, "POST", "/api/shares/preview", body, nil); st != 404 {
		t.Errorf("other user's page: %d", st)
	}

	// Publish, then the file is on the host and opens with the link's key.
	var pub struct{ ID, URL, State string }
	if st := apiDo(t, c, base, csrf, "POST", "/api/shares", map[string]any{"token": pv.Token}, &pub); st != 202 || pub.State != ShareUploading {
		t.Fatalf("publish %d %+v", st, pub)
	}
	if !share.ValidID(pub.ID) || !strings.HasPrefix(pub.URL, "https://share.example.org/s/"+pub.ID+"/#k=") {
		t.Fatalf("url %q", pub.URL)
	}
	row := waitShareState(t, x.store, "u1", pub.ID, ShareLive)
	file, err := os.ReadFile(filepath.Join(x.dir, pub.ID, "index.html"))
	if err != nil || int64(len(file)) != row.Size {
		t.Fatalf("file %v %d/%d", err, len(file), row.Size)
	}
	if got := openShare(t, file, strings.SplitN(pub.URL, "#k=", 2)[1]); !strings.Contains(got, "<p>calm</p>") || !strings.HasPrefix(got, "Mood\n") {
		t.Fatalf("decrypted %q", got)
	}
	if strings.Contains(string(file), "calm") {
		t.Error("plaintext on the host")
	}

	var list struct {
		Enabled bool
		BaseURL string `json:"base_url"`
		Items   []apiShare
	}
	apiDo(t, c, base, csrf, "GET", "/api/shares", nil, &list)
	if !list.Enabled || list.BaseURL != "https://share.example.org/s" || len(list.Items) != 1 || list.Items[0].URL != pub.URL ||
		list.Items[0].State != ShareLive || list.Items[0].Kind != "page" || list.Items[0].Ref != "mood" {
		t.Fatalf("list %+v", list)
	}
	var other struct{ Items []apiShare }
	apiDo(t, c2, base, csrf2, "GET", "/api/shares", nil, &other)
	if len(other.Items) != 0 {
		t.Errorf("other user's list %+v", other.Items)
	}
	if st := apiDo(t, c2, base, csrf2, "DELETE", "/api/shares/"+pub.ID, nil, nil); st != 404 {
		t.Errorf("other user's revoke: %d", st)
	}

	// A password share carries no key in its link.
	var pub2 struct{ ID, URL string }
	apiDo(t, c, base, csrf, "POST", "/api/shares", map[string]any{"token": pv.Token, "password": "pw"}, &pub2)
	if pub2.URL != "https://share.example.org/s/"+pub2.ID+"/" {
		t.Errorf("password url %q", pub2.URL)
	}
	waitShareState(t, x.store, "u1", pub2.ID, ShareLive)

	// check: an orphan directory and a live row whose file is gone.
	orphan := share.NewID()
	os.Mkdir(filepath.Join(x.dir, orphan), 0o755)
	os.RemoveAll(filepath.Join(x.dir, pub2.ID))
	var chk struct{ Missing, Orphans []string }
	if st := apiDo(t, c, base, csrf, "POST", "/api/shares/check", map[string]any{}, &chk); st != 200 ||
		len(chk.Missing) != 1 || chk.Missing[0] != pub2.ID || len(chk.Orphans) != 1 || chk.Orphans[0] != orphan {
		t.Fatalf("check %d %+v", st, chk)
	}
	if _, err := os.Stat(filepath.Join(x.dir, orphan)); err != nil {
		t.Error("check deleted something")
	}

	// Revoke removes the file and forgets the key.
	var rv apiShare
	if st := apiDo(t, c, base, csrf, "DELETE", "/api/shares/"+pub.ID, nil, &rv); st != 200 || rv.State != ShareRevoked || rv.RevokedAt == 0 || rv.URL != "" {
		t.Fatalf("revoke %d %+v", st, rv)
	}
	if _, err := os.Stat(filepath.Join(x.dir, pub.ID)); !os.IsNotExist(err) {
		t.Error("file still there")
	}
	if r, _ := x.store.Share("u1", pub.ID); r.Key != "" {
		t.Error("key kept after revoke")
	}
	audit, _ := x.store.AuditFor("u1", 50)
	var acts []string
	for _, a := range audit {
		acts = append(acts, a.Action+" "+a.Detail)
		if strings.Contains(a.Detail, row.Key) {
			t.Error("key in the audit log")
		}
	}
	if j := strings.Join(acts, "\n"); !strings.Contains(j, "share_create page mood "+pub.ID) || !strings.Contains(j, "share_revoke page mood "+pub.ID) {
		t.Errorf("audit %s", j)
	}

	// A failed upload's row can be deleted too; an interrupted one fails on restart.
	x.store.InsertShare(&ShareRow{ID: share.NewID(), Owner: "u1", Kind: "page", Ref: "mood", State: ShareUploading, CreatedAt: 1})
	if err := x.h.setupShare(); err != nil {
		t.Fatal(err)
	}
	rows, _ := x.store.Shares("u1")
	for _, r := range rows {
		if r.State == ShareUploading {
			t.Errorf("still uploading after restart: %+v", r)
		}
		if r.CreatedAt == 1 {
			if r.State != ShareFailed || r.LastError != "interrupted by restart" {
				t.Errorf("interrupted %+v", r)
			}
			if st := apiDo(t, c, base, csrf, "DELETE", "/api/shares/"+r.ID, nil, nil); st != 200 {
				t.Errorf("delete failed row: %d", st)
			}
		}
	}
}

func TestShareDisabled(t *testing.T) {
	x := newShareHub(t, false)
	c, csrf := x.login(t, "u1")
	var list struct {
		Enabled bool
		Items   []apiShare
	}
	if st := apiDo(t, c, x.srv.URL, csrf, "GET", "/api/shares", nil, &list); st != 200 || list.Enabled || list.Items == nil {
		t.Fatalf("list %d %+v", st, list)
	}
	if _, err := x.h.kb.store.CreatePage(context.Background(), "u1", kb.NewPage{ID: "mood", Path: "notes/Mood", Title: "Mood", HTML: plainPageHTML},
		kb.Author{Kind: kb.ActorPerson}); err != nil {
		t.Fatal(err)
	}
	// Preview, print and download work without a host; publishing does not.
	var pv previewOut
	body := map[string]any{"kind": "page", "ref": "mood", "html": `<article><p>calm</p><p>http://nas.local/x</p></article>`}
	if st := apiDo(t, c, x.srv.URL, csrf, "POST", "/api/shares/preview", body, &pv); st != 200 || pv.Token == "" {
		t.Fatalf("preview %d %+v", st, pv)
	}
	if len(pv.Warnings) != 1 || pv.Warnings[0].Code != "private_links" || pv.Warnings[0].Detail != "1" {
		t.Errorf("warnings %+v", pv.Warnings)
	}
	resp, err := c.Get(x.srv.URL + "/share-preview/" + pv.Token)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(doc), "<p>calm</p>") {
		t.Errorf("preview get %d", resp.StatusCode)
	}
	resp, _ = c.Get(x.srv.URL + "/share-preview/" + pv.Token + "?download=1")
	resp.Body.Close()
	if cd := resp.Header.Get("Content-Disposition"); resp.StatusCode != 200 || !strings.Contains(cd, "Mood.html") {
		t.Errorf("download %d %q", resp.StatusCode, cd)
	}
	if st := apiDo(t, c, x.srv.URL, csrf, "POST", "/api/shares", map[string]any{"token": pv.Token}, nil); st != 404 {
		t.Errorf("publish: %d", st)
	}
	if st := apiDo(t, c, x.srv.URL, csrf, "POST", "/api/shares/check", nil, nil); st != 404 {
		t.Errorf("check: %d", st)
	}
	if st := apiDo(t, c, x.srv.URL, csrf, "DELETE", "/api/shares/x", nil, nil); st != 404 {
		t.Errorf("revoke: %d", st)
	}
	if rows, _ := x.store.Shares("u1"); len(rows) != 0 {
		t.Errorf("rows %+v", rows)
	}
	if resp, _ := c.Get(x.srv.URL + "/share-preview/x"); resp.StatusCode != 404 {
		t.Errorf("unknown preview: %d", resp.StatusCode)
	}
}

func TestShareSessionExport(t *testing.T) {
	x := newShareHub(t, true)
	c, csrf := x.login(t, "u1")
	sid := proto.NewID()
	x.store.CreateSession(Session{ID: sid, OwnerSub: "u1", Kind: KindChat, Title: "Trip plan"})
	sha, _ := x.h.blobs.Put([]byte("\x89PNG\r\n\x1a\nfake"))
	x.store.InsertFile(FileRow{ID: "f1", OwnerSub: "u1", SessionID: sid, Name: "map.png", Mime: "image/png", Size: 12, SHA256: sha})
	for _, ev := range []string{
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Plan **Kyoto**, see ~/notes/kyoto.md"},{"type":"mado_file","file_id":"f1","name":"map.png","mime":"image/png"},{"type":"mado_file","file_id":"f2","name":"list.pdf","mime":"application/pdf"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"secret thoughts"},{"type":"text","text":"Day one: <b>temples</b>"},{"type":"tool_use","id":"t1","name":"web_search","input":{"query":"kyoto temples"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"RESULT-BODY"}]}}`,
		`{"type":"assistant","parent_tool_use_id":"t1","message":{"role":"assistant","content":[{"type":"text","text":"SUBAGENT-TEXT"}]}}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"META-LINE"}}`,
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"COMPACT-SUMMARY"}}`,
		`{"type":"user","message":{"role":"user","content":"<command-name>/clear</command-name>\n<command-message>clear</command-message>"}}`,
		`{"type":"user","mado_note":"kb read","message":{"role":"user","content":"NOTE-TEXT"}}`,
		`{"type":"system","subtype":"init","model":"x"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Day two: Nara"}]}}`,
	} {
		if _, err := x.store.AppendEvent(sid, []byte(ev)); err != nil {
			t.Fatal(err)
		}
	}
	x.store.SetSessionScope(sid, Scope{Mode: ScopeUnrecorded})
	x.store.db.Exec(`INSERT INTO tool_approvals(id, session_id, owner_sub, tool, req, state, created_at) VALUES('a1',?,'u1','read',?,?,1)`,
		sid, `{"grant_key":"read:page:mood"}`, apDone)
	x.store.db.Exec(`INSERT INTO tool_approvals(id, session_id, owner_sub, tool, req, state, created_at) VALUES('a2',?,'u1','read',?,?,1)`,
		sid, `{"grant_key":"read:page:diary"}`, apRejected)
	x.store.db.Exec(`INSERT INTO vault_releases(approval_id, owner_sub, session_id, machine_id, vault_user, ref, origin, decided_by, sent_at)
		VALUES('v1','u1',?,'m','vu','r','o','u1',1)`, sid)

	preview := func(tools bool) (previewOut, string) {
		var pv previewOut
		if st := apiDo(t, c, x.srv.URL, csrf, "POST", "/api/shares/preview",
			map[string]any{"kind": "session", "ref": sid, "options": map[string]any{"tools": tools}}, &pv); st != 200 {
			t.Fatalf("preview %d %+v", st, pv)
		}
		resp, _ := c.Get(x.srv.URL + "/share-preview/" + pv.Token)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return pv, string(b)
	}
	pv, doc := preview(false)
	if pv.Title != "Trip plan" {
		t.Errorf("title %q", pv.Title)
	}
	codes := map[string]string{}
	for _, w := range pv.Warnings {
		codes[w.Code] = w.Detail
	}
	if _, ok := codes["scope_unrecorded"]; !ok || codes["restricted_reads"] != "1" || codes["vault_releases"] != "1" {
		t.Errorf("warnings %+v", pv.Warnings)
	}
	for _, want := range []string{"<strong>Kyoto</strong>", "~/notes/kyoto.md", "Day one: &lt;b&gt;temples&lt;/b&gt;", "Day two: Nara",
		`src="data:image/png;base64,`, "Attached file: list.pdf", `class="turn turn-user"`, `class="turn turn-assistant"`, `<div class="day">`} {
		if !strings.Contains(doc, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, bad := range []string{"secret thoughts", "SUBAGENT-TEXT", "META-LINE", "COMPACT-SUMMARY", "command-name", "NOTE-TEXT",
		"RESULT-BODY", "web_search", "fpath", "data-path", "<script"} {
		if strings.Contains(doc, bad) {
			t.Errorf("leaked %q", bad)
		}
	}
	// The two assistant messages around the hidden events stay one turn.
	if n := strings.Count(doc, `class="turn turn-assistant"`); n != 1 {
		t.Errorf("%d assistant turns", n)
	}
	_, doc = preview(true)
	for _, want := range []string{`<details class="tool"><summary><span class="tool-name">web_search</span>`, "RESULT-BODY"} {
		if !strings.Contains(doc, want) {
			t.Errorf("tools: missing %q", want)
		}
	}
	// Someone else's session is not found.
	c2, csrf2 := x.login(t, "u2")
	if st := apiDo(t, c2, x.srv.URL, csrf2, "POST", "/api/shares/preview", map[string]any{"kind": "session", "ref": sid}, nil); st != 404 {
		t.Errorf("other user's session: %d", st)
	}
}

// Sidechain lines, a tool's images (unless tools are asked for), secrets, links into the
// hub and remote images stay out of a session export; private hosts are warned about.
func TestShareSessionFilters(t *testing.T) {
	x := newShareHub(t, true)
	c, csrf := x.login(t, "u1")
	sid := proto.NewID()
	x.store.CreateSession(Session{ID: sid, OwnerSub: "u1", Kind: KindChat, Title: "Filters"})
	sha, _ := x.h.blobs.Put([]byte("\x89PNG\r\n\x1a\ngenerated"))
	x.store.InsertFile(FileRow{ID: "g1", OwnerSub: "u1", SessionID: sid, Name: "gen.png", Mime: "image/png", Size: 17, SHA256: sha})
	user, _ := json.Marshal("key sk-ABCDEFGHIJKLMNOPQRSTUV [rel](/kb/pages/x) [hub](" + x.srv.URL + "/s/abc) [ext](https://example.org/a) " +
		"[frag](#top) ![pic](https://example.org/p.png) see http://box.example.ts.net/x and http://192.168.1.5/y and http://nas/z")
	for _, ev := range []string{
		`{"type":"user","message":{"role":"user","content":` + string(user) + `}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}},{"type":"text","text":"look"}]}}`,
		`{"type":"assistant","isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"SIDECHAIN-TEXT"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"generate_image","input":{"prompt":"p"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"made ghp_abcdefghijklmnopqrstuvwxyz"},{"type":"mado_file","file_id":"g1","name":"gen.png","mime":"image/png","origin":"generated"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`,
	} {
		if _, err := x.store.AppendEvent(sid, []byte(ev)); err != nil {
			t.Fatal(err)
		}
	}
	preview := func(tools bool) (previewOut, string) {
		var pv previewOut
		if st := apiDo(t, c, x.srv.URL, csrf, "POST", "/api/shares/preview",
			map[string]any{"kind": "session", "ref": sid, "options": map[string]any{"tools": tools}}, &pv); st != 200 {
			t.Fatalf("preview %d %+v", st, pv)
		}
		resp, _ := c.Get(x.srv.URL + "/share-preview/" + pv.Token)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return pv, string(b)
	}
	pv, doc := preview(false)
	for _, want := range []string{"[redacted]", `<a href="https://example.org/a" rel="noopener noreferrer">ext</a>`, "(image omitted)", "look", "done",
		`<html lang="en">`} {
		if !strings.Contains(doc, want) {
			t.Errorf("missing %q", want)
		}
	}
	if n := strings.Count(doc, "(image omitted)"); n != 2 {
		t.Errorf("%d images omitted, want the remote one and the inline one", n)
	}
	for _, bad := range []string{"SIDECHAIN-TEXT", "sk-ABCDEFGHIJ", `href="/kb`, `href="` + x.srv.URL, `href="#top"`, "https://example.org/p.png", "data:image/png", "gen.png"} {
		if strings.Contains(doc, bad) {
			t.Errorf("leaked %q", bad)
		}
	}
	got := ""
	for _, w := range pv.Warnings {
		if w.Code == "private_links" {
			got = w.Detail
		}
	}
	if got != "3" {
		t.Errorf("private_links %q, warnings %+v", got, pv.Warnings)
	}
	_, doc = preview(true)
	img := strings.Index(doc, "data:image/png")
	if img < 0 || strings.LastIndex(doc, "turn-user") > img || strings.Contains(doc, "ghp_abcdef") {
		t.Errorf("tools: the generated image belongs to the assistant, secrets masked: %s", doc[strings.Index(doc, "<main"):])
	}
}

func TestShareHelpers(t *testing.T) {
	for h, want := range map[string]bool{"box.example.ts.net": true, "nas": true, "localhost": true, "127.0.0.1": true, "10.1.2.3": true,
		"fe80::1": true, "example.org": false, "8.8.8.8": false, "": false} {
		if privateHost(h) != want {
			t.Errorf("privateHost(%q) = %v", h, !want)
		}
	}
	if docLang("Plan", []byte("<p>京都</p>")) != "ja" || docLang("Plan", []byte("<p>Kyoto</p>")) != "en" {
		t.Error("docLang")
	}
	if got := staticHTML(`<p><a href="https://hub.example/kb">in</a> <a href="https://x.example/">out</a> <img src="https://x.example/i.png"></p>`, "https://hub.example"); got !=
		`<p>in <a href="https://x.example/" rel="noopener noreferrer">out</a> <span class="att-file">(image omitted)</span></p>` {
		t.Errorf("staticHTML %s", got)
	}
}

func TestShareIsNoTool(t *testing.T) {
	for _, p := range toolProviders() {
		if strings.Contains(p.name, "share") {
			t.Errorf("tool provider %q", p.name)
		}
	}
	x := newShareHub(t, true)
	sid := proto.NewID()
	x.store.CreateSession(Session{ID: sid, OwnerSub: "u1", Kind: KindChat})
	s, _ := x.store.Session(sid)
	for _, k := range []string{tkChat, tkConcierge, tkClaudeChat, tkCode, tkJob} {
		defs := x.h.toolsFor(toolCtx{S: s, Kind: k, Scope: Scope{Mode: ScopeNormal}}).defs
		if k == tkChat && len(defs) == 0 {
			t.Fatal("no tools offered at all")
		}
		for _, d := range defs {
			if strings.Contains(d.Name, "share") {
				t.Errorf("%s offers %q", k, d.Name)
			}
		}
	}
}

func TestShareConfig(t *testing.T) {
	key := filepath.Join(t.TempDir(), "id")
	os.WriteFile(key, []byte("k"), 0o600)
	for _, c := range []struct {
		cfg ShareConfig
		ok  bool
	}{
		{ShareConfig{}, true},
		{ShareConfig{BaseURL: "https://s.example.org", Target: "dir:/srv/s"}, true},
		{ShareConfig{BaseURL: "http://127.0.0.1:8080", Target: "dir:/srv/s"}, true},
		{ShareConfig{BaseURL: "http://s.example.org", Target: "dir:/srv/s"}, false},
		{ShareConfig{BaseURL: "https://s.example.org"}, false},
		{ShareConfig{Target: "dir:/srv/s"}, false},
		{ShareConfig{BaseURL: "https://s.example.org", Target: "sftp://u@h/srv/s"}, false},
		{ShareConfig{BaseURL: "https://s.example.org", Target: "sftp://u@h/srv/s", KeyFile: key}, true},
		{ShareConfig{BaseURL: "https://s.example.org", Target: "sftp://u@h/srv/s", KeyFile: key + "x"}, false},
		{ShareConfig{BaseURL: "https://s.example.org", Target: "dir:/srv/s", Timeout: "soon"}, false},
	} {
		if err := c.cfg.applyDefaults(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.cfg, err)
		}
	}
}

// The browser's calls stay out of a session export even with tools on: page text, typed
// values and screenshots, in a light chat and through Claude Code's MCP names alike, and
// the rest of a page read through a browser handle.
func TestShareSessionLeavesOutBrowser(t *testing.T) {
	x := newShareHub(t, true)
	c, csrf := x.login(t, "u1")
	sid := proto.NewID()
	x.store.CreateSession(Session{ID: sid, OwnerSub: "u1", Kind: KindChat, Title: "Browser"})
	sha, _ := x.h.blobs.Put([]byte("\x89PNG\r\n\x1a\nscreenshot"))
	x.store.InsertFile(FileRow{ID: "s1", OwnerSub: "u1", SessionID: sid, Name: "image-1.png", Mime: "image/png", Size: 18, SHA256: sha})
	for _, ev := range []string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"b1","name":"browser_look","input":{}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"b1","content":"PAGE-TEXT"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"b2","name":"mcp__mado__browser_act","input":{"do":"type","ref":"e1","text":"TYPED-VALUE"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"b2","content":"TYPE-RESULT"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"b3","name":"browser_look","input":{"mode":"screenshot"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"b3","content":"shot"},{"type":"mado_file","file_id":"s1","name":"image-1.png","mime":"image/png","origin":"generated"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"b4","name":"read","input":{"handle":"more:hb-0123456789abcdef","cursor":16000}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"b4","content":"MORE-PAGE-TEXT"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"b5","name":"mcp__mado__read","input":{"handle":" more:hb-fedcba9876543210"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"b5","content":"MORE-PAGE-TEXT-2"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"k1","name":"read","input":{"handle":"more:h-0123456789abcdef","cursor":16000}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"k1","content":"KB-MORE-TEXT"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"w1","name":"web_search","input":{"query":"q"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"w1","content":"SEARCH-RESULT"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`,
	} {
		if _, err := x.store.AppendEvent(sid, []byte(ev)); err != nil {
			t.Fatal(err)
		}
	}
	var pv previewOut
	if st := apiDo(t, c, x.srv.URL, csrf, "POST", "/api/shares/preview",
		map[string]any{"kind": "session", "ref": sid, "options": map[string]any{"tools": true}}, &pv); st != 200 {
		t.Fatalf("preview %d %+v", st, pv)
	}
	resp, _ := c.Get(x.srv.URL + "/share-preview/" + pv.Token)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	doc := string(b)
	for _, bad := range []string{"PAGE-TEXT", "TYPED-VALUE", "TYPE-RESULT", "browser_", "data:image/png", "image-1.png", "hb-"} {
		if strings.Contains(doc, bad) {
			t.Errorf("leaked %q", bad)
		}
	}
	for _, want := range []string{"SEARCH-RESULT", "KB-MORE-TEXT", "done"} {
		if !strings.Contains(doc, want) {
			t.Errorf("missing %q", want)
		}
	}
	got := ""
	for _, w := range pv.Warnings {
		if w.Code == "browser_omitted" {
			got = w.Detail
		}
	}
	if got != "5" {
		t.Errorf("browser_omitted %q, warnings %+v", got, pv.Warnings)
	}
}
