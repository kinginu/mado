package hub

import (
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
)

// The draw.io files are served only below the configured directory, to a sandboxed
// document that may load from the hub alone.
func TestDrawioRoutes(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"index.html": "<!DOCTYPE html>editor", "js/viewer-static.min.js": "viewer()", "WEB-INF/web.xml": "<web-app/>"} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	serve := func(dir string) *httptest.Server {
		mux := http.NewServeMux()
		(&Hub{cfg: &Config{BaseURL: "https://hub.example", Drawio: DrawioConfig{Dir: dir}}}).drawioRoutes(mux)
		srv := httptest.NewServer(securityHeaders(mux))
		t.Cleanup(srv.Close)
		return srv
	}
	srv := serve(dir)
	get := func(srv *httptest.Server, path string) *http.Response {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	ver := openDrawio(dir).version
	resp := get(srv, "/drawio/?embed=1")
	csp := resp.Header.Get("Content-Security-Policy")
	if resp.StatusCode != 200 || resp.Header.Get("X-Frame-Options") != "" || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("editor document: %d %v", resp.StatusCode, resp.Header)
	}
	for _, d := range []string{"sandbox allow-scripts allow-modals allow-downloads;", "default-src 'none'", "connect-src https://hub.example;",
		"frame-ancestors https://hub.example"} {
		if !strings.Contains(csp, d) {
			t.Errorf("CSP lacks %q: %s", d, csp)
		}
	}
	if strings.Contains(csp, "allow-same-origin") || strings.Contains(csp, "*") || strings.Contains(csp, "<ORIGIN>") {
		t.Errorf("CSP too wide: %s", csp)
	}
	if resp := get(srv, "/drawio/js/viewer-static.min.js?v="+ver); resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") ||
		resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("viewer: %d %v", resp.StatusCode, resp.Header)
	}
	for _, p := range []string{"/drawio/WEB-INF/web.xml", "/drawio/js/", "/drawio/../hub.toml", "/drawio/none.js"} {
		if resp := get(srv, p); resp.StatusCode == 200 {
			t.Errorf("%s is served", p)
		}
	}
	if resp := get(srv, "/kb/diagram-host"); resp.Header.Get("Content-Security-Policy") != kbDiagramHostCSP || len(resp.Header.Values("Set-Cookie")) != 0 {
		t.Errorf("diagram host: %v", resp.Header)
	}
	if strings.Contains(kbDiagramHostCSP, "allow-same-origin") || !strings.Contains(kbDiagramHostCSP, "connect-src 'none'") {
		t.Errorf("diagram host CSP too wide: %s", kbDiagramHostCSP)
	}
	// not installed: no files, and the host document still answers
	none := serve("")
	if resp := get(none, "/drawio/"); resp.StatusCode != 404 {
		t.Errorf("without draw.io: %d", resp.StatusCode)
	}
}

// A diagram goes through the same routes as any section: saved with the section's
// version, refused when stale, and read back as the XML that was saved.
func TestDiagramSaveAndReadBack(t *testing.T) {
	x, _ := newKBHub(t)
	model := func(label string) string {
		return `<mxGraphModel dx="800" dy="600"><root><mxCell id="0"/><mxCell id="1" parent="0"/>` +
			`<mxCell id="a" parent="1" style="rounded=1;html=1;" value="` + label + `" vertex="1">` +
			`<mxGeometry height="60" width="120" x="40" y="40" as="geometry"/></mxCell></root></mxGraphModel>`
	}
	section := func(xml string) string {
		return `<section id="walk" data-role="part"><h2>変換の流れ</h2><figure id="fig-walk"><pre data-diagram="drawio"><code>` +
			html.EscapeString(xml) + `</code></pre><figcaption>アドレス変換</figcaption><p data-desc>TLB を引く．</p></figure></section>`
	}
	first := model("TLB &lt;b&gt;hit&lt;/b&gt; &amp;amp; miss")
	page := `<article data-type="note"><header><h1>図の試験</h1></header><section id="summary" data-role="summary"><h2>概要</h2><p>図を持つ．</p></section>` +
		section(first) + `</article>`
	var res saveRes
	if st := x.do(t, "POST", "/api/kb/pages", map[string]any{"id": "dgm", "path": "メモ/図の試験", "html": page}, &res); st != 201 {
		t.Fatalf("create %d %+v", st, res)
	}
	readBack := func() string {
		var out struct{ Text string }
		if st := x.getJSON(t, "/api/kb/pages/dgm/reader?section=walk", &out); st != 200 {
			t.Fatalf("reader %d", st)
		}
		_, after, _ := strings.Cut(out.Text, "```xml\n")
		xml, _, _ := strings.Cut(after, "\n```")
		return xml
	}
	if got := readBack(); got != first {
		t.Fatalf("read back\n%s\nwant\n%s", got, first)
	}
	v := x.section(t, "dgm", "walk").Version
	second := model("ページ表")
	patch := func(version int64, xml string) int {
		return x.do(t, "PATCH", "/api/kb/pages/dgm", map[string]any{"summary": "図", "patches": []kb.SectionPatch{{Op: "replace", ID: "walk", Version: version, HTML: section(xml)}}}, nil)
	}
	if st := patch(v, second); st != 200 {
		t.Fatalf("save %d", st)
	}
	if got := readBack(); got != second {
		t.Fatalf("read back after the save\n%s", got)
	}
	if st := patch(v, first); st != 409 {
		t.Fatalf("stale save: %d, want 409", st)
	}
	if got := readBack(); got != second {
		t.Fatalf("a refused save changed the diagram\n%s", got)
	}
	if st := patch(x.section(t, "dgm", "walk").Version, `<mxfile><diagram>`+first+`</diagram></mxfile>`); st != 422 {
		t.Fatalf("an mxfile wrapper: %d, want 422", st)
	}
}
