package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	brw "github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/files"
	"github.com/kinginu/mado/internal/proto"
)

// Downloads on the hub (DESIGN §36.8 rule 5, §36.20). Owned by the cdp-view track:
// fetch a quarantined download from the worker (browser_query download, then
// MediaBlob chunks through browserBlobs), store it as a chat file and record it
// attached. Only an explicit attach request (the tool or the settings page) calls it.

// downloadWait bounds the worker's answer, chunks included.
const downloadWait = 2 * time.Minute

// browserAttachDownload attaches a download to the chat; it returns the file id.
func (h *Hub) browserAttachDownload(ctx context.Context, s *Session, bs brw.Session, id string) (string, error) {
	f, _, err := h.browserFetchDownload(ctx, s, bs, id)
	if err != nil {
		return "", err
	}
	return f.ID, nil
}

// AttachedDownload is what an attach produced.
type AttachedDownload struct {
	File       *FileRow
	Download   brw.Download
	Executable bool // by name or content; such a download is refused
}

// browserFetchDownload is browserAttachDownload with the details. The MIME type is
// files.Classify's (sniffed, not the server's); a file the chat cannot take and an
// executable (flagged by the worker or by its header) are refused.
func (h *Hub) browserFetchDownload(ctx context.Context, s *Session, bs brw.Session, id string) (*FileRow, AttachedDownload, error) {
	var out AttachedDownload
	if h.br == nil || bs.EndedAt != 0 || bs.OwnerSub != s.OwnerSub {
		return nil, out, userError("the browser is not running")
	}
	t := h.browserTargetFor(bs.OwnerSub)
	if t == nil || t.machineID != bs.MachineID {
		return nil, out, userError("the browser's machine is offline")
	}
	reqID := proto.NewID()
	chunks, cancel := h.browserBlobs(reqID, bs.MachineID)
	defer cancel()
	args, _ := json.Marshal(map[string]string{"id": id})
	res, code := h.browserAsk(ctx, bs.MachineID, reqID, &proto.BrowserQuery{RequestID: reqID, User: t.user,
		BrowserSessionID: bs.ID, Kind: proto.QueryDownload, Args: args}, downloadWait)
	if res == nil {
		return nil, out, userError("the browser did not answer (" + code + ")")
	}
	if !res.OK {
		if res.Code == proto.BrowserBadRequest {
			return nil, out, userError("no such download")
		}
		return nil, out, userError("the download cannot be attached (" + res.Code + ")")
	}
	var meta struct {
		Download brw.Download `json:"download"`
	}
	if err := json.Unmarshal(res.Data, &meta); err != nil || meta.Download.ID != id {
		return nil, out, errors.New("browser download: bad answer")
	}
	limit := int64(h.cfg.Chat.MaxFileMB) << 20
	data, err := collectBlob(chunks, limit)
	if err != nil {
		return nil, out, err
	}
	d := meta.Download
	sum := sha256.Sum256(data)
	if d.SHA256 != "" && d.SHA256 != hex.EncodeToString(sum[:]) {
		return nil, out, errors.New("browser download: damaged in transfer")
	}
	name := cleanFileName(brw.SanitizeName(d.Name))
	if name == "" {
		name = "download"
	}
	head := data[:min(len(data), 512)]
	out.Executable = d.Executable || isExecutable(head)
	if out.Executable {
		return nil, out, userError(name + " is an executable: it stays in quarantine and is not attached")
	}
	// Only types the chat can read become chat files: chat expansion sends any other
	// stored type to the model as text.
	mimeType, _, err := files.Classify(name, data)
	if err != nil {
		return nil, out, userError(name + ": " + err.Error())
	}
	if used := h.store.UserFileBytes(s.OwnerSub); used+int64(len(data)) > int64(h.cfg.Chat.UserQuotaMB)<<20 {
		return nil, out, userError(fmt.Sprintf("your files would exceed the %d MB quota", h.cfg.Chat.UserQuotaMB))
	}
	sha, err := h.blobs.Put(data)
	if err != nil {
		return nil, out, errors.New("could not store the file")
	}
	f := FileRow{ID: proto.NewID(), OwnerSub: s.OwnerSub, SessionID: s.ID, Name: name, Mime: mimeType,
		Size: int64(len(data)), SHA256: sha, Origin: "browser"}
	if err := h.store.InsertFile(f); err != nil {
		return nil, out, errors.New("could not store the file")
	}
	row := brw.DownloadRow{ID: d.ID, OwnerSub: s.OwnerSub, BrowserSessionID: bs.ID, SessionID: s.ID, Name: name,
		MIME: mimeType, Size: f.Size, SHA256: sha, Host: d.Host, State: brw.DownloadDone}
	if err := h.br.store.PutDownload(row); err == nil {
		_ = h.br.store.AttachDownload(s.OwnerSub, d.ID, f.ID)
	}
	h.store.Audit(s.OwnerSub, "browser_download_attach", s.ID+" "+f.ID+" size="+strconv.FormatInt(f.Size, 10)+
		" executable="+strconv.FormatBool(out.Executable))
	stored, err := h.store.File(f.ID)
	if err != nil {
		return nil, out, err
	}
	out.File, out.Download = stored, d
	return stored, out, nil
}

// collectBlob reads the chunks of one download in order (Seq from 0, the last
// flagged); a gap, a foreign message or more than limit bytes fails.
func collectBlob(chunks <-chan []byte, limit int64) ([]byte, error) {
	var buf bytes.Buffer
	t := time.NewTimer(10 * time.Second)
	defer t.Stop()
	for want := int64(0); ; want++ {
		var b []byte
		select {
		case b = <-chunks:
		case <-t.C:
			return nil, errors.New("browser download: incomplete")
		}
		kind, hd, payload, err := proto.DecodeMedia(b)
		if err != nil || kind != proto.MediaBlob || hd.Seq != want {
			return nil, errors.New("browser download: chunks out of order")
		}
		if int64(buf.Len()+len(payload)) > limit {
			return nil, userError(fmt.Sprintf("the download is over the %d MB file limit", limit>>20))
		}
		buf.Write(payload)
		if hd.Last {
			return buf.Bytes(), nil
		}
	}
}

// isExecutable recognises executable headers (the worker flags names as well).
func isExecutable(head []byte) bool {
	for _, p := range [][]byte{[]byte("MZ"), []byte("\x7fELF"), []byte("#!"), {0xfe, 0xed, 0xfa, 0xce}, {0xfe, 0xed, 0xfa, 0xcf},
		{0xce, 0xfa, 0xed, 0xfe}, {0xcf, 0xfa, 0xed, 0xfe}, {0xca, 0xfe, 0xba, 0xbe}} {
		if bytes.HasPrefix(head, p) {
			return true
		}
	}
	return false
}
