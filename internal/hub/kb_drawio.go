package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Page diagrams are drawn by draw.io, which is not part of this repository: the hub
// serves a copy unpacked on its host ([drawio] dir). Both the viewer and the editor run
// in frames with an opaque origin, so draw.io's code never sees the hub's cookies or API.

const (
	drawioViewerFile = "js/viewer-static.min.js"
	kbDiagramHost    = "/kb/diagram-host"
)

// drawioEditorCSP confines the editor to the files under /drawio/: no other host can be
// loaded from or sent to, and the sandbox gives the document an opaque origin.
// <ORIGIN> is the hub's own origin, which 'self' does not mean in a sandboxed document
// in every browser.
const drawioEditorCSP = "sandbox allow-scripts allow-modals allow-downloads; default-src 'none'; " +
	"script-src <ORIGIN> 'unsafe-inline' 'unsafe-eval'; style-src <ORIGIN> 'unsafe-inline'; " +
	"img-src <ORIGIN> data: blob:; font-src <ORIGIN> data:; connect-src <ORIGIN>; media-src 'none'; " +
	"frame-src 'none'; child-src blob:; worker-src blob:; manifest-src 'none'; form-action 'none'; " +
	"base-uri 'none'; frame-ancestors <ORIGIN>"

// kbDiagramHostCSP is the viewer's policy: like a widget's, plus eval for the viewer
// script that the page hands over as text.
const kbDiagramHostCSP = "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline' 'unsafe-eval'; " +
	"style-src 'unsafe-inline'; img-src data: blob:; font-src data:; connect-src 'none'; media-src 'none'; " +
	"frame-src 'none'; child-src 'none'; worker-src 'none'; manifest-src 'none'; form-action 'none'; " +
	"base-uri 'none'; frame-ancestors 'self'"

// kbDiagramHostHTML takes the viewer script and one diagram from its parent, draws the
// diagram and reports its height. What the policy refused is reported too, so a diagram
// that wants a file from the network is visible as such.
const kbDiagramHostHTML = `<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>diagram</title>
<style>html,body{margin:0;background:transparent}.mxgraph{max-width:100%}.geDiagramContainer{overflow:hidden!important}</style>
</head><body><script>
(function () {
  var done = false, last = 0;
  function say(m) { parent.postMessage(m, "*"); }
  function height() {
    var v = Math.ceil(document.documentElement.getBoundingClientRect().height);
    if (v !== last) { last = v; say({ type: "mado-diagram-height", h: v }); }
  }
  addEventListener("securitypolicyviolation", function (e) {
    say({ type: "mado-diagram-blocked", uri: String(e.blockedURI || ""), directive: String(e.violatedDirective || "") });
  });
  addEventListener("message", function (e) {
    var d = e.data;
    if (done || e.source !== parent || !d || d.type !== "mado-diagram-load" || typeof d.js !== "string" || typeof d.xml !== "string") return;
    done = true;
    try {
      var box = document.createElement("div");
      box.className = "mxgraph";
      box.setAttribute("data-mxgraph", JSON.stringify({ xml: d.xml, nav: false, resize: true, "auto-fit": true,
        "auto-crop": true, "auto-origin": true, toolbar: null, lightbox: false, edit: null, "dark-mode": d.dark ? "dark" : "light" }));
      document.body.appendChild(box);
      window.DRAWIO_BASE_URL = "about:invalid";
      window.mxLoadResources = false;
      window.mxLoadStylesheets = false;
      (0, eval)(d.js);
      if (window.ResizeObserver) new ResizeObserver(height).observe(document.documentElement);
      if (window.GraphViewer) GraphViewer.processElements();
      setTimeout(function () { height(); say({ type: "mado-diagram-drawn", ok: !!document.querySelector("svg") }); }, 0);
    } catch (err) {
      say({ type: "mado-diagram-drawn", ok: false, error: String(err) });
    }
  });
  say({ type: "mado-diagram-ready" });
})();
</script></body></html>
`

// drawio is the unpacked web app, nil when it is not installed.
type drawio struct {
	dir     string
	version string // names the viewer file, so browsers may keep it
	files   http.Handler
}

func openDrawio(dir string) *drawio {
	if dir == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(drawioViewerFile)))
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(b)
	return &drawio{dir: dir, version: hex.EncodeToString(sum[:])[:12], files: http.FileServer(http.Dir(dir))}
}

func (h *Hub) drawioRoutes(mux *http.ServeMux) {
	d := openDrawio(h.cfg.Drawio.Dir)
	mux.HandleFunc("GET /kb/diagram-host", handleKBDiagramHost)
	mux.HandleFunc("GET /api/kb/drawio", h.requireAPI(func(w http.ResponseWriter, r *http.Request, _ *WebSession) {
		v := ""
		if d != nil {
			v = d.version
		}
		writeJSON(w, http.StatusOK, map[string]any{"version": v})
	}))
	mux.HandleFunc("GET /drawio/{path...}", func(w http.ResponseWriter, r *http.Request) {
		p := r.PathValue("path")
		if d == nil || strings.HasSuffix(p, "/") || strings.HasPrefix(p, "WEB-INF/") || strings.HasPrefix(p, "META-INF/") {
			http.NotFound(w, r)
			return
		}
		origin := h.cfg.BaseURL
		hd := w.Header()
		hd.Set("Content-Security-Policy", strings.ReplaceAll(drawioEditorCSP, "<ORIGIN>", origin))
		hd.Del("X-Frame-Options") // frame-ancestors above decides
		hd.Set("Referrer-Policy", "no-referrer")
		// The files are draw.io's public release and carry no user data; the sandboxed
		// editor reads its language and shape files as another origin.
		hd.Set("Access-Control-Allow-Origin", "*")
		if r.URL.Query().Get("v") == d.version {
			hd.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			hd.Set("Cache-Control", "no-cache")
		}
		http.StripPrefix("/drawio", d.files).ServeHTTP(w, r)
	})
}

// handleKBDiagramHost serves the constant viewer host; like the widget host it reads
// no user data and is named by the UI version.
func handleKBDiagramHost(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Security-Policy", kbDiagramHostCSP)
	hd.Set("X-Frame-Options", "SAMEORIGIN")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("Content-Type", "text/html; charset=utf-8")
	if r.URL.Query().Get("v") == uiVersion {
		hd.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		hd.Set("Cache-Control", "no-cache")
	}
	w.Write([]byte(kbDiagramHostHTML))
}
