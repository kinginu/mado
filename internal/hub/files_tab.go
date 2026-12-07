package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// The Files tab of a code session (DESIGN §40.2): a directory listing with the file
// viewer's scope, and uploads of new files below the session's cwd. The worker decides
// what may be listed or written; the hub checks the owner, the capability and the size.

const fileListWait = 20 * time.Second

func (h *Hub) filesTabRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sessions/{id}/files/list", h.requireAPI(h.apiFilesList))
	mux.HandleFunc("POST /api/sessions/{id}/files/upload", h.requireAPI(h.apiFilesUpload))
}

// apiFilesList: GET /api/sessions/{id}/files/list?path=… → the listing and the upload cap.
func (h *Hub) apiFilesList(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.fileSession(w, r, ws, proto.CapFSList)
	if s == nil {
		return
	}
	p := queryPath(w, r, "path")
	if p == "" {
		return
	}
	id := proto.NewID()
	var l proto.FSListing
	if !h.fsAsk(w, r, s, id, &proto.FSList{RequestID: id, SessionID: s.ID, Path: p, CWD: s.CWD}, fileListWait, false, &l) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": l.Path, "entries": l.Entries, "truncated": l.Truncated,
		"cwd": s.CWD, "upload_max": proto.FSUploadMax, "writable": h.sessionCap(s, proto.CapFSWrite)})
}

// apiFilesUpload: POST /api/sessions/{id}/files/upload?dir=…&name=… (or ?inbox=1&name=…)
// with the file as the body. 201 {path, size}; 409 when the name exists.
func (h *Hub) apiFilesUpload(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.fileSession(w, r, ws, proto.CapFSWrite)
	if s == nil {
		return
	}
	q := r.URL.Query()
	inbox := q.Get("inbox") == "1"
	name := queryPath(w, r, "name")
	if name == "" {
		return
	}
	dir := ""
	if !inbox {
		if dir = queryPath(w, r, "dir"); dir == "" {
			return
		}
	}
	if s.CWD == "" {
		apiError(w, http.StatusBadRequest, "the session has no working directory")
		return
	}
	tooLarge := fmt.Sprintf("too large (at most %d MB)", proto.FSUploadMax>>20)
	if r.ContentLength > proto.FSUploadMax {
		apiError(w, http.StatusRequestEntityTooLarge, tooLarge)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, proto.FSUploadMax))
	if err != nil {
		var mb *http.MaxBytesError
		if errors.As(err, &mb) {
			apiError(w, http.StatusRequestEntityTooLarge, tooLarge)
		} else {
			apiError(w, http.StatusBadRequest, "the upload was cut off")
		}
		return
	}
	upload := proto.NewID()
	var f proto.FSFile
	// One piece in flight: a live frame to this worker waits for at most one piece.
	for off := 0; ; off += proto.FSChunk {
		end := min(off+proto.FSChunk, len(data))
		m := &proto.FSWrite{RequestID: proto.NewID(), Upload: upload, SessionID: s.ID, Off: int64(off), Data: data[off:end], Last: end == len(data)}
		if off == 0 {
			m.CWD, m.Dir, m.Inbox, m.Name = s.CWD, dir, inbox, name
		}
		f = proto.FSFile{}
		if !h.fsAsk(w, r, s, m.RequestID, m, fileListWait, false, &f) {
			if wc := h.worker(s.MachineID); wc != nil && off > 0 { // the worker drops a refused upload itself
				_ = wc.send(r.Context(), &proto.FSWrite{RequestID: proto.NewID(), Upload: upload, SessionID: s.ID, Abort: true})
			}
			return
		}
		if m.Last {
			break
		}
	}
	sum := sha256.Sum256(data)
	h.store.Audit(ws.User.Sub, "file_upload", fmt.Sprintf("%s %s %d sha256:%s", s.ID, f.Path, len(data), hex.EncodeToString(sum[:])))
	rel := f.Path
	if inbox {
		rel = path.Join(proto.FSInbox, name)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"path": f.Path, "rel": rel, "size": len(data)})
}
