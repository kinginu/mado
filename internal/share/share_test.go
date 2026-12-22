package share

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testDoc() Doc {
	return Doc{Kind: KindSession, Title: `A <b>"title"</b> & more`, Lang: "ja",
		Snapshot: time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC),
		Body:     []byte(`<section class="turn"><div class="md"><p>hello</p><svg><style>.x{}</style></svg></div></section>`)}
}

func TestBuildIsStandaloneWithoutScript(t *testing.T) {
	doc := string(Build(testDoc()))
	for _, want := range []string{"<!doctype html>", `<meta charset="utf-8">`, `name="viewport"`, DocCSP,
		"<title>A &lt;b&gt;&#34;title&#34;&lt;/b&gt; &amp; more</title>", `<main class="share share-session">`,
		"Snapshot of", "@media print", "<p>hello</p>", `<html lang="ja">`} {
		if !strings.Contains(doc, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(doc), "<script") {
		t.Error("the plaintext document has a script")
	}
	if !strings.Contains(DocCSP, "default-src 'none'") || strings.Contains(DocCSP, "script-src") {
		t.Error(DocCSP)
	}
	page := string(Build(Doc{Kind: KindPage, Title: "p", Body: []byte("<p>x</p>")}))
	if !strings.Contains(page, `class="share share-page"`) || strings.Contains(page, "Snapshot of") || strings.Contains(page, " lang=") {
		t.Error(page)
	}
}

// open is the reader's side of Seal, in Go: base64, AES-GCM, gunzip.
func open(t *testing.T, html []byte, key []byte) payload {
	t.Helper()
	m := regexp.MustCompile(`<script type="application/octet-stream" id="payload"[^>]*>([^<]*)</script>`).FindSubmatch(html)
	if m == nil {
		t.Fatal("no payload")
	}
	raw, err := base64.StdEncoding.DecodeString(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	blk, _ := aes.NewCipher(key)
	g, _ := cipher.NewGCM(blk)
	pt, err := g.Open(nil, raw[:12], raw[12:], nil)
	if err != nil {
		t.Fatal("decrypt:", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(pt))
	if err != nil {
		t.Fatal(err)
	}
	js, _ := io.ReadAll(zr)
	var p payload
	if err := json.Unmarshal(js, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func checkPayload(t *testing.T, p payload, d Doc) {
	t.Helper()
	if p.Title != d.Title || p.Lang != "ja" || p.CSS != CSS() || !strings.HasPrefix(p.Body, `<main class="share share-session">`) ||
		!strings.Contains(p.Body, string(d.Body)) || !strings.HasSuffix(p.Body, "</main>") {
		t.Fatalf("payload %+v", p)
	}
}

func TestSealKeyRoundTrip(t *testing.T) {
	d := testDoc()
	html, key, err := Seal(Build(d), SealOptions{})
	if err != nil {
		t.Fatal(err)
	}
	k, err := base64.RawURLEncoding.DecodeString(key)
	if err != nil || len(k) != 32 {
		t.Fatalf("key %q", key)
	}
	checkPayload(t, open(t, html, k), d)
	s := string(html)
	for _, want := range []string{`data-mode="key"`, `name="robots" content="noindex,nofollow"`, `name="referrer" content="no-referrer"`, ShellCSP()} {
		if !strings.Contains(s, want) {
			t.Errorf("shell lacks %q", want)
		}
	}
	if strings.Contains(s, "hello") || strings.Contains(s, "title") && strings.Contains(s, "&amp; more") {
		t.Error("plaintext in the shell")
	}
	if _, key2, _ := Seal(Build(d), SealOptions{}); key2 == key {
		t.Error("key reused")
	}
}

func TestSealPasswordRoundTrip(t *testing.T) {
	d := testDoc()
	html, key, err := Seal(Build(d), SealOptions{Password: "correct horse", Iterations: 1000})
	if err != nil || key != "" {
		t.Fatalf("%v %q", err, key)
	}
	m := regexp.MustCompile(`data-mode="password" data-salt="([A-Za-z0-9_-]+)" data-iter="(\d+)"`).FindSubmatch(html)
	if m == nil {
		t.Fatal("no salt/iter")
	}
	salt, _ := base64.RawURLEncoding.DecodeString(string(m[1]))
	iter, _ := strconv.Atoi(string(m[2]))
	if len(salt) != 16 || iter != 1000 {
		t.Fatalf("salt %d iter %d", len(salt), iter)
	}
	k, _ := pbkdf2.Key(sha256.New, "correct horse", salt, iter, 32)
	checkPayload(t, open(t, html, k), d)
	if _, _, err := Seal([]byte("<p>not a document</p>"), SealOptions{}); err == nil {
		t.Error("sealed a fragment")
	}
	h2, _, _ := Seal(Build(d), SealOptions{Password: "x"})
	if !strings.Contains(string(h2), `data-iter="600000"`) {
		t.Error("default iterations")
	}
}

func TestCSPHashMatchesScript(t *testing.T) {
	html, _, _ := Seal(Build(testDoc()), SealOptions{})
	m := regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindSubmatch(html)
	if m == nil {
		t.Fatal("no inline script")
	}
	sum := sha256.Sum256(m[1])
	want := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	if want != ScriptHash() || !strings.Contains(string(html), "script-src "+want+";") {
		t.Fatalf("hash %s vs %s", want, ScriptHash())
	}
	if n := strings.Count(string(html), "<script"); n != 2 {
		t.Fatalf("%d script elements", n)
	}
}

func TestIDs(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		id := NewID()
		if !ValidID(id) || len(id) != idLen || seen[id] {
			t.Fatalf("id %q", id)
		}
		seen[id] = true
	}
	for _, bad := range []string{"", "abc", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "aaaaaaaaaaaaaaaaaaaaaa/..", "aaaaaaaaaaaaaaaaaaaaaa\nrm x",
		"-aaaaaaaaaaaaaaaaaaaaaaa", "aaaaaaaaaaaaaaaaaaaaaa *"} {
		if ValidID(bad) {
			t.Errorf("%q valid", bad)
		}
	}
}

func TestDirUploader(t *testing.T) {
	dir := t.TempDir()
	u, err := NewUploader(Target{Scheme: "dir", Dir: dir}, SSHOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id := NewID()
	if err := u.Put(ctx, id, map[string][]byte{IndexFile: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, id, IndexFile)); string(b) != "x" {
		t.Fatal("not written")
	}
	os.Mkdir(filepath.Join(dir, "not-an-id"), 0o755)
	if ids, err := u.List(ctx); err != nil || !slices.Equal(ids, []string{id}) {
		t.Fatalf("list %v %v", ids, err)
	}
	if err := u.Put(ctx, "../x", map[string][]byte{IndexFile: nil}); err == nil {
		t.Error("bad id accepted")
	}
	if err := u.Put(ctx, NewID(), map[string][]byte{"../x": nil}); err == nil {
		t.Error("bad name accepted")
	}
	if err := u.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := u.Delete(ctx, id); err != nil {
		t.Fatal("missing dir:", err)
	}
	if ids, _ := u.List(ctx); len(ids) != 0 {
		t.Fatal(ids)
	}
}

func TestParseTarget(t *testing.T) {
	tg, err := ParseTarget("sftp://share@host.example.ts.net:2222/srv/share")
	if err != nil || tg != (Target{Scheme: "sftp", User: "share", Host: "host.example.ts.net", Port: 2222, Dir: "/srv/share"}) {
		t.Fatalf("%+v %v", tg, err)
	}
	if tg, err := ParseTarget("dir:/var/www/s/"); err != nil || tg.Dir != "/var/www/s" {
		t.Fatalf("%+v %v", tg, err)
	}
	for _, bad := range []string{"", "dir:rel", "http://x/y", "sftp://host/srv", "sftp://u@-oProxyCommand=x/srv", "sftp://u@h/",
		"sftp://u@h/srv dir", "sftp://u:pw@h/srv", "sftp://u@h:0/srv", "sftp://u@h/srv?x=1", "sftp://-u@h/srv"} {
		if _, err := ParseTarget(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSFTPScripts(t *testing.T) {
	id := "abcdefghijklmnopqrstuvwx"
	put, err := PutScript("/srv/share", id, map[string]string{IndexFile: "/tmp/mado-share-1/index.html"})
	want := "-mkdir /srv/share/" + id + "\nchmod 755 /srv/share/" + id + "\n" +
		"put /tmp/mado-share-1/index.html /srv/share/" + id + "/.index.html.tmp\n" +
		"chmod 644 /srv/share/" + id + "/.index.html.tmp\n" +
		"rename /srv/share/" + id + "/.index.html.tmp /srv/share/" + id + "/index.html\n"
	if err != nil || put != want {
		t.Fatalf("%v\n%s", err, put)
	}
	if _, err := PutScript("/srv/share", "x\nrm -r /", map[string]string{IndexFile: "/tmp/a"}); err == nil {
		t.Error("bad id")
	}
	if _, err := PutScript("/srv/share", id, map[string]string{IndexFile: "/tmp/a b"}); err == nil {
		t.Error("local path with a space")
	}
	del, err := DeleteScript("/srv/share", id)
	if err != nil || del != "-rm /srv/share/"+id+"/*\n-rm /srv/share/"+id+"/.*.tmp\n-rmdir /srv/share/"+id+"\n" {
		t.Fatalf("%v\n%s", err, del)
	}
	if _, err := DeleteScript("/srv/share", "../../etc"); err == nil {
		t.Error("bad id")
	}
	ls, _ := ListScript("/srv/share")
	if ls != "ls -1 /srv/share\n" {
		t.Fatal(ls)
	}
	got := ParseList("sftp> ls -1 /srv/share\n/srv/share/" + id + "\n/srv/share/index.html\nother\n")
	if !slices.Equal(got, []string{id}) {
		t.Fatal(got)
	}
	u := &SFTPUploader{T: Target{Scheme: "sftp", User: "share", Host: "vps", Port: 2222, Dir: "/srv/share"},
		O: SSHOptions{KeyFile: "/k/id", KnownHostsFile: "/k/known"}}
	args := strings.Join(u.Args(), " ")
	if args != "-q -b - -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=20 -i /k/id -o UserKnownHostsFile=/k/known -P 2222 -- share@vps" {
		t.Fatal(args)
	}
}
