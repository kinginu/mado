package hub

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
)

// The records pages and the installable web app (DESIGN §29.9): the shell routes of
// the records UI, the web manifest and the service worker. Manifest and worker sit at
// the root (a worker's scope is its own directory) and are public: browsers fetch the
// manifest without cookies, and neither holds user data.

func init() {
	shellRoutes = append(shellRoutes, "GET /day", "GET /day/{date}", "GET /records", "GET /records/{type}", "GET /records/id/{id}",
		"GET /approvals") // the pending approvals (DESIGN §31.10)
}

var (
	uiAppOnce            sync.Once
	uiManifest, uiWorker []byte
)

// loadUIApp fills the version and the file list in; it runs after ui.go's init.
func loadUIApp() {
	m, err := fs.ReadFile(uiFiles, "manifest.webmanifest")
	if err != nil {
		panic(err)
	}
	uiManifest = bytes.ReplaceAll(m, []byte("{{VERSION}}"), []byte(uiVersion))
	// The worker precaches the static files: modules, stylesheet, vendored code, icons.
	var shell []string
	_ = fs.WalkDir(uiFiles, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			switch path.Ext(p) {
			case ".js", ".mjs", ".css", ".png", ".svg":
				// KaTeX (vendor/katex.mjs) is kept so math renders offline (DESIGN §33.22); MapLibre
				// and the basemap style, sprites and fonts are fetched only when a map is shown.
				if p != "sw.js" && !strings.HasPrefix(p, "vendor/maplibre-") && !strings.HasPrefix(p, "vendor/protomaps-") {
					shell = append(shell, p)
				}
			}
		}
		return err
	})
	list, _ := json.Marshal(shell)
	w, err := fs.ReadFile(uiFiles, "sw.js")
	if err != nil {
		panic(err)
	}
	w = bytes.ReplaceAll(w, []byte("{{VERSION}}"), []byte(uiVersion))
	uiWorker = bytes.ReplaceAll(w, []byte("{{FILES}}"), list)
}

func (h *Hub) appRoutes(mux *http.ServeMux) {
	uiAppOnce.Do(loadUIApp)
	mux.HandleFunc("GET /manifest.webmanifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/manifest+json")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(uiManifest)
	})
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(uiWorker)
	})
}

// isShellFile: files under /ui/ that only the hub's own routes serve.
func isShellFile(p string) bool {
	return p == "index.html" || p == "sw.js" || strings.HasSuffix(p, ".webmanifest")
}
