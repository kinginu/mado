package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/render"
)

// The file viewer (DESIGN §27): a path in a code session's transcript opens in the
// right panel. The hub forwards the path with the session's cwd to the session's
// machine (fs_read) and renders Markdown with the transcript's renderer; the worker
// decides which files may be read.

const (
	fileViewWait     = 20 * time.Second
	fileDownloadWait = 60 * time.Second // 16 MiB over the worker's link
)

func (h *Hub) fileRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sessions/{id}/file", h.requireAPI(h.apiFileView))
	mux.HandleFunc("GET /api/sessions/{id}/file/download", h.requireAPI(h.apiFileDownload))
}

// apiFile is the view's JSON. Kind is markdown (HTML set), text (Text set) or binary.
type apiFile struct {
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Modified string `json:"modified,omitempty"`
	Mime     string `json:"mime,omitempty"`
	Kind     string `json:"kind"`
	HTML     string `json:"html,omitempty"`
	Text     string `json:"text,omitempty"`
}

// fileKind: markdown for .md/.markdown text, text for other text, binary otherwise.
func fileKind(f *proto.FSFile) string {
	switch {
	case f.Binary:
		return "binary"
	case strings.EqualFold(path.Ext(f.Path), ".md") || strings.EqualFold(path.Ext(f.Path), ".markdown"):
		return "markdown"
	}
	return "text"
}

// fileSession checks that the caller owns a session with a machine whose worker is
// online and offers capability; otherwise it writes the error and returns nil.
func (h *Hub) fileSession(w http.ResponseWriter, r *http.Request, ws *WebSession, capability string) *Session {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return nil
	}
	if s.IsChat() || s.MachineID == "" {
		apiError(w, http.StatusBadRequest, "files can be opened in code sessions only")
		return nil
	}
	wc := h.worker(s.MachineID)
	switch {
	case wc == nil:
		apiError(w, http.StatusServiceUnavailable, "the machine is offline")
		return nil
	case !h.hasCap(wc, capability):
		apiError(w, http.StatusServiceUnavailable, "the worker on this machine is too old to show files; update mado there")
		return nil
	}
	return s
}

// sessionCap reports that the session's worker is online and offers capability.
func (h *Hub) sessionCap(s *Session, capability string) bool {
	wc := h.worker(s.MachineID)
	return wc != nil && h.hasCap(wc, capability)
}

// queryPath is the request's path parameter, or "" after a 400.
func queryPath(w http.ResponseWriter, r *http.Request, key string) string {
	p := r.URL.Query().Get(key)
	if p == "" || len(p) > 4096 || strings.ContainsFunc(p, func(c rune) bool { return c < 0x20 || c == 0x7f }) {
		apiError(w, http.StatusBadRequest, key+" is missing or invalid")
		return ""
	}
	return p
}

// fsRefused writes a worker's refusal as an HTTP error.
func fsRefused(w http.ResponseWriter, res *proto.FSResult, download bool) {
	switch res.Code {
	case proto.FSCodeNotFound:
		msg := "no such file"
		if res.Error != "" && res.Error != msg {
			msg = res.Error
		}
		apiError(w, http.StatusNotFound, msg)
	case proto.FSCodeForbidden:
		msg := "outside the allowed directories"
		if res.Error != "" {
			msg = res.Error
		}
		apiError(w, http.StatusForbidden, msg)
	case proto.FSCodeExists:
		apiError(w, http.StatusConflict, "a file or folder with this name exists; nothing was overwritten")
	case proto.FSCodeTooLarge:
		var f proto.FSFile
		_ = json.Unmarshal(res.Data, &f)
		msg := fmt.Sprintf("too large to view (%d KB); download instead", (f.Size+1023)/1024)
		if download {
			msg = fmt.Sprintf("too large to download (%d KB, at most %d MB)", (f.Size+1023)/1024, proto.FSDownloadMax>>20)
		}
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": msg, "size": f.Size})
	case proto.FSCodeNotFile:
		apiError(w, http.StatusBadRequest, res.Error)
	default:
		apiError(w, http.StatusBadGateway, "the machine could not do it: "+res.Error)
	}
}

// fsAsk sends one fs frame and decodes the data of a successful answer into out;
// otherwise it writes the error and returns false.
func (h *Hub) fsAsk(w http.ResponseWriter, r *http.Request, s *Session, id string, f proto.Frame, wait time.Duration, download bool, out any) bool {
	ctx, cancel := context.WithTimeout(r.Context(), wait+time.Second)
	defer cancel()
	res, err := h.fsRequest(ctx, s.MachineID, id, f, wait)
	if err != nil {
		apiError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	if !res.OK {
		fsRefused(w, res, download)
		return false
	}
	if err := json.Unmarshal(res.Data, out); err != nil {
		apiError(w, http.StatusBadGateway, "the machine sent a bad reply")
		return false
	}
	return true
}

// readSessionFile checks the session and the request, asks the worker and writes the
// error response itself; nil means it did.
func (h *Hub) readSessionFile(w http.ResponseWriter, r *http.Request, ws *WebSession, download bool) (*Session, *proto.FSFile) {
	s := h.fileSession(w, r, ws, proto.CapFSRead)
	if s == nil {
		return nil, nil
	}
	p := queryPath(w, r, "path")
	if p == "" {
		return nil, nil
	}
	maxBytes, wait := int64(proto.FSViewMax), fileViewWait
	if download {
		maxBytes, wait = proto.FSDownloadMax, fileDownloadWait
	}
	id := proto.NewID()
	var f proto.FSFile
	if !h.fsAsk(w, r, s, id, &proto.FSRead{RequestID: id, SessionID: s.ID, Path: p, CWD: s.CWD,
		MaxBytes: maxBytes, Download: download}, wait, download, &f) {
		return nil, nil
	}
	return s, &f
}

// apiFileView: GET /api/sessions/{id}/file?path=… (DESIGN §27.2).
func (h *Hub) apiFileView(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s, f := h.readSessionFile(w, r, ws, false)
	if f == nil {
		return
	}
	out := apiFile{Path: f.Path, Size: f.Size, Modified: f.Modified, Mime: f.Mime, Kind: fileKind(f)}
	switch out.Kind {
	case "markdown":
		out.HTML = string(render.Markdown(f.Text))
	case "text":
		out.Text = f.Text
	}
	h.store.Audit(ws.User.Sub, "file_view", s.ID+" "+f.Path)
	writeJSON(w, http.StatusOK, out)
}

// apiFileDownload: GET /api/sessions/{id}/file/download?path=… streams the bytes as an
// attachment; from a worker with fs_range in pieces of proto.FSChunk (DESIGN §40.2).
func (h *Hub) apiFileDownload(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if s := h.fileSession(w, r, ws, proto.CapFSRead); s == nil {
		return
	} else if h.sessionCap(s, proto.CapFSRange) {
		h.downloadPieces(w, r, ws, s)
		return
	}
	s, f := h.readSessionFile(w, r, ws, true)
	if f == nil {
		return
	}
	h.store.Audit(ws.User.Sub, "file_download", s.ID+" "+f.Path)
	downloadHeaders(w, f.Path, f.Size)
	_, _ = w.Write(f.Bytes)
}

func downloadHeaders(w http.ResponseWriter, p string, size int64) {
	hd := w.Header()
	hd.Set("Content-Type", "application/octet-stream")
	hd.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(p)}))
	hd.Set("Content-Length", strconv.FormatInt(size, 10))
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Cache-Control", "no-store")
}

// downloadPieces asks for one piece at a time; a file that changes size or time on
// the way ends the response early, so the browser sees a failed download.
func (h *Hub) downloadPieces(w http.ResponseWriter, r *http.Request, ws *WebSession, s *Session) {
	p := queryPath(w, r, "path")
	if p == "" {
		return
	}
	id := proto.NewID()
	var f proto.FSFile
	read := func(off int64) *proto.FSRead {
		return &proto.FSRead{RequestID: id, SessionID: s.ID, Path: p, CWD: s.CWD, MaxBytes: proto.FSDownloadMax,
			Download: true, Offset: off, Chunk: proto.FSChunk}
	}
	if !h.fsAsk(w, r, s, id, read(0), fileViewWait, true, &f) {
		return
	}
	h.store.Audit(ws.User.Sub, "file_download", s.ID+" "+f.Path)
	downloadHeaders(w, f.Path, f.Size)
	first := f
	for off := int64(0); ; {
		if _, err := w.Write(f.Bytes); err != nil {
			return
		}
		off += int64(len(f.Bytes))
		if off >= first.Size || len(f.Bytes) == 0 {
			return // a short body fails the download in the browser
		}
		id = proto.NewID()
		res, err := h.fsRequest(r.Context(), s.MachineID, id, read(off), fileViewWait)
		f = proto.FSFile{}
		if err != nil || !res.OK || json.Unmarshal(res.Data, &f) != nil ||
			f.Size != first.Size || f.Modified != first.Modified || f.Path != first.Path {
			return
		}
	}
}
