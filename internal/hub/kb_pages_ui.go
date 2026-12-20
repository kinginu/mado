package hub

import "net/http"

// Routes the page views need beyond §33.11's pages routes (DESIGN §33.18): the widget
// host document, bulk unread counts and a page's head for change polling.

func (h *Hub) kbPagesUIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /kb/widget-host", handleKBWidgetHost)
	h.drawioRoutes(mux) // kb_drawio.go
	mux.HandleFunc("GET /api/kb/marks/unread", h.requireAPI(h.apiKBUnread))
	mux.HandleFunc("GET /api/kb/pages/{id}/head", h.requireAPI(h.apiKBPageHead))
}

// kbWidgetHostCSP sandboxes the widget document: scripts run in an opaque origin and
// nothing can be loaded, sent or framed; only the hub's own pages may frame it.
const kbWidgetHostCSP = "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; " +
	"img-src data:; font-src 'none'; connect-src 'none'; media-src 'none'; frame-src 'none'; child-src 'none'; " +
	"worker-src 'none'; manifest-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"

// kbWidgetHostHTML waits for one widget document from its parent and replaces itself
// with it; the document keeps this response's policy.
const kbWidgetHostHTML = `<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>widget</title></head><body><script>
(function () {
  var done = false;
  addEventListener("message", function (e) {
    var d = e.data;
    if (done || e.source !== parent || !d || d.type !== "mado-widget-load" || typeof d.html !== "string") return;
    done = true;
    document.open();
    document.write(d.html);
    document.close();
  });
})();
</script></body></html>
`

// handleKBWidgetHost serves the constant widget host; it reads no user data, so it
// needs no session and sets no cookie.
func handleKBWidgetHost(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Security-Policy", kbWidgetHostCSP)
	hd.Set("X-Frame-Options", "SAMEORIGIN")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("Content-Type", "text/html; charset=utf-8")
	// ?v=<UI version> names this exact document: the browser may keep it, which is what
	// lets a widget run offline (a sandboxed frame's navigation bypasses the service worker)
	if r.URL.Query().Get("v") == uiVersion {
		hd.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		hd.Set("Cache-Control", "no-cache")
	}
	w.Write([]byte(kbWidgetHostHTML))
}

// apiKBUnread answers {pages: [PageUnread]} for the pages under prefix; sections=1
// adds every section's state.
func (h *Hub) apiKBUnread(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	q := r.URL.Query()
	ps, err := h.kb.store.UnreadCounts(r.Context(), ws.User.Sub, q.Get("prefix"), q.Get("sections") == "1")
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pages": ps})
}

func (h *Hub) apiKBPageHead(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	p, err := h.kb.store.PageHead(r.Context(), ws.User.Sub, r.PathValue("id"))
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}
