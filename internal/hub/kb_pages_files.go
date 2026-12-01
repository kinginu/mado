package hub

import (
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/kinginu/mado/internal/files"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/proto"
)

// Page attachments (DESIGN §33.3): the bytes are hub files (§17.4) without a session,
// recorded in kb_attachments; pages link them as attachment:NAME.

// kbAttachmentCSP is the policy of an image or text attachment opened on its own.
const kbAttachmentCSP = "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; sandbox; frame-ancestors 'none'"

func (h *Hub) kbAttachmentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/kb/pages/{id}/attachments", h.requireAPI(h.apiKBAttachments))
	mux.HandleFunc("POST /api/kb/pages/{id}/attachments", h.requireAPI(h.apiKBUploadAttachment))
	mux.HandleFunc("GET /api/kb/pages/{id}/attachments/{name}", h.requireAPI(h.apiKBAttachment))
	mux.HandleFunc("DELETE /api/kb/pages/{id}/attachments/{name}", h.requireAPI(h.apiKBDeleteAttachment))
}

func (h *Hub) apiKBAttachments(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	if _, err := h.kb.store.Page(ctx, sub, id); err != nil {
		kbError(w, err)
		return
	}
	as, err := h.kb.store.Attachments(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"attachments": as})
}

// apiKBUploadAttachment is multipart with one `file` and an optional `name`.
func (h *Hub) apiKBUploadAttachment(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	if _, err := h.kb.store.Page(ctx, sub, id); err != nil {
		kbError(w, err)
		return
	}
	limit := int64(h.cfg.Chat.MaxFileMB) << 20
	tooLarge := fmt.Sprintf("files are limited to %d MB", h.cfg.Chat.MaxFileMB)
	r.Body = http.MaxBytesReader(w, r.Body, limit+1<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		apiError(w, http.StatusBadRequest, "expected multipart/form-data")
		return
	}
	var name string
	var data []byte
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			apiError(w, http.StatusRequestEntityTooLarge, tooLarge)
			return
		}
		switch part.FormName() {
		case "name":
			b, _ := io.ReadAll(io.LimitReader(part, 400))
			name = string(b)
		case "file":
			if data != nil {
				apiError(w, http.StatusBadRequest, "one file per upload")
				return
			}
			if name == "" {
				name = part.FileName()
			}
			data, err = io.ReadAll(io.LimitReader(part, limit+1))
			if err != nil || int64(len(data)) > limit {
				apiError(w, http.StatusRequestEntityTooLarge, tooLarge)
				return
			}
		}
		part.Close()
	}
	name = cleanAttachmentName(name)
	if data == nil || name == "" {
		apiError(w, http.StatusBadRequest, "no file")
		return
	}
	if _, err := h.kb.store.Attachment(ctx, sub, id, name); err == nil {
		apiError(w, http.StatusConflict, "page "+id+" already has an attachment "+name)
		return
	}
	mimeType, _, err := files.Classify(name, data)
	if err != nil {
		apiError(w, http.StatusUnsupportedMediaType, userMessage(err, err.Error()))
		return
	}
	if used := h.store.UserFileBytes(sub); used+int64(len(data)) > int64(h.cfg.Chat.UserQuotaMB)<<20 {
		apiError(w, http.StatusInsufficientStorage, fmt.Sprintf("your files would exceed the %d MB quota", h.cfg.Chat.UserQuotaMB))
		return
	}
	sha, err := h.blobs.Put(data)
	if err != nil {
		h.log.Error("kb attachment", "err", err)
		apiError(w, http.StatusInternalServerError, "could not store the file")
		return
	}
	f := FileRow{ID: proto.NewID(), OwnerSub: sub, Name: name, Mime: mimeType, Size: int64(len(data)), SHA256: sha, Origin: "kb"}
	if err := h.store.InsertFile(f); err != nil {
		apiError(w, http.StatusInternalServerError, "could not store the file")
		return
	}
	at := kb.Attachment{PageID: id, Name: name, FileID: f.ID, Mime: mimeType, Size: f.Size, SHA256: sha}
	if err := h.kb.store.AddAttachment(ctx, sub, at); err != nil {
		h.kbDropFile(sub, f.ID)
		kbError(w, err)
		return
	}
	h.store.Audit(sub, "kb_attachment_add", id+" "+name+" size="+strconv.FormatInt(f.Size, 10))
	stored, err := h.kb.store.Attachment(ctx, sub, id, name)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, stored)
}

// apiKBAttachment serves the bytes: PDFs and images inline, the rest as a download.
func (h *Hub) apiKBAttachment(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	a, err := h.kb.store.Attachment(r.Context(), ws.User.Sub, r.PathValue("id"), r.PathValue("name"))
	if err != nil {
		kbError(w, err)
		return
	}
	data, err := h.blobs.Read(a.SHA256)
	if err != nil {
		apiError(w, http.StatusNotFound, "the file is gone")
		return
	}
	disp := "attachment"
	class := files.ClassOf(a.Mime)
	if class == files.ClassImage || class == files.ClassPDF {
		disp = "inline"
	}
	hd := w.Header()
	hd.Set("Content-Type", a.Mime)
	hd.Set("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": a.Name}))
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Cross-Origin-Resource-Policy", "same-origin")
	if class != files.ClassPDF {
		// opened on its own, an attachment is an inert document; browser PDF viewers
		// refuse a sandboxed document, so PDFs keep the app's policy
		hd.Set("Content-Security-Policy", kbAttachmentCSP)
	}
	hd.Set("Cache-Control", "private, max-age=86400")
	hd.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// apiKBDeleteAttachment refuses while a section links the attachment.
func (h *Hub) apiKBDeleteAttachment(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id, name := r.Context(), ws.User.Sub, r.PathValue("id"), r.PathValue("name")
	a, err := h.kb.store.Attachment(ctx, sub, id, name)
	if err != nil {
		kbError(w, err)
		return
	}
	secs, err := h.kb.store.AttachmentRefs(ctx, sub, id, name)
	if err != nil {
		kbError(w, err)
		return
	}
	if len(secs) > 0 {
		apiError(w, http.StatusConflict, "sections "+strings.Join(secs, ", ")+" link the attachment; remove the links first")
		return
	}
	if err := h.kb.store.RemoveAttachment(ctx, sub, id, name); err != nil {
		kbError(w, err)
		return
	}
	h.kbDropFile(sub, a.FileID)
	h.store.Audit(sub, "kb_attachment_delete", id+" "+name)
	w.WriteHeader(http.StatusNoContent)
}

// kbDropFile deletes an attachment's file row and, when unused, its blob.
func (h *Hub) kbDropFile(sub, fileID string) {
	f, err := h.store.File(fileID)
	if err != nil || f.OwnerSub != sub {
		return
	}
	orphan, err := h.store.DeleteFile(f)
	if err == nil && orphan {
		_ = h.blobs.Remove(f.SHA256)
	}
}
