package worker

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/proto"
)

// Uploads (DESIGN §36.7): an approved upload carries the chat file; the
// worker stages it in the instance's uploads directory, which the browser sees
// read-only at /uploads, and gives the path to the open file chooser.

const (
	// maxUploadBytes is the hub's cap of a file sent inside browser_action.
	maxUploadBytes = 8 << 20
	// uploadKeep is how long a staged file stays: Chromium reads it when the page
	// submits the form or reads the File, which may be well after the choice.
	uploadKeep = 30 * time.Minute
	// browserUploads is the directory as the browser sees it.
	browserUploads = "/uploads"
)

// staged is one staged upload: its own directory under the uploads directory.
type staged struct {
	dir   string
	timer *time.Timer
}

// upload stages the file and hands it to the chooser.
func (m *browserManager) upload(ctx context.Context, in *browserInstance, act browser.Actor, dl browser.Downloads,
	a *actionArgs, requestID string) *proto.BrowserResult {
	if a.Data == "" {
		return failed(requestID, proto.BrowserBadRequest, "the file's content is missing")
	}
	data, err := base64.StdEncoding.DecodeString(a.Data)
	if err != nil {
		return failed(requestID, proto.BrowserBadRequest, "the file's content is not valid base64")
	}
	if len(data) > maxUploadBytes {
		return failed(requestID, proto.BrowserLimit, "the file is too large")
	}
	p, err := m.stage(in, a.Name, data)
	clear(data)
	if err != nil {
		m.log.Warn("browser upload staging", "err", err)
		return failed(requestID, proto.BrowserInternal, "the file could not be staged for the browser")
	}
	if err := dl.SetFiles(ctx, []string{p}); err != nil {
		m.unstage(in, path.Dir(p))
		if errors.Is(err, browser.ErrNoChooser) {
			return failed(requestID, proto.BrowserNoChooser, "no file chooser is open: click the page's upload control first")
		}
		return failed(requestID, proto.BrowserInternal, "the file could not be given to the page")
	}
	pi := pageOf(ctx, act, "", "")
	in.mu.Lock() // the approved upload covers the submission of its form (uploadCovers)
	in.uploaded = &uploadMark{tab: in.tab.ID, doc: pi.DocumentID, at: time.Now()}
	in.mu.Unlock()
	return dataResult(requestID, browser.ActionResult{Page: pi}, pi.Host)
}

// uploadWindow bounds the form submission an approved upload covers.
const uploadWindow = 2 * time.Minute

// uploadMark is an approved upload: the tab, the document and when.
type uploadMark struct {
	tab, doc string
	at       time.Time
}

// uploadCovers reports whether an approved upload on this tab and document is
// recent enough to cover the submission of its form; the mark is used once by the gate.
func (in *browserInstance) uploadCovers(pc browser.PageContext) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	u := in.uploaded
	return u != nil && u.tab == in.tab.ID && u.doc != "" && u.doc == pc.DocumentID && time.Since(u.at) < uploadWindow
}

// stage writes data as <uploads>/<random>/<sanitised name> (0700 directory, 0600
// file) and returns the path the browser sees; the file's visible name is the
// original's, sanitised.
func (m *browserManager) stage(in *browserInstance, name string, data []byte) (string, error) {
	in.mu.Lock()
	root := in.ep.UploadsDir
	in.mu.Unlock()
	if root == "" {
		return "", errors.New("no uploads directory")
	}
	name = browser.SanitizeName(name)
	if name == "" || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
		name = "upload"
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	sub := hex.EncodeToString(b[:])
	dir := filepath.Join(root, sub)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = f.Write(data)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	st := &staged{dir: dir}
	st.timer = time.AfterFunc(uploadKeep, func() { m.unstage(in, dir) })
	in.mu.Lock()
	in.uploads = append(in.uploads, st)
	in.mu.Unlock()
	return browserUploads + "/" + sub + "/" + name, nil
}

// unstage deletes one staged upload (a host path or the path the browser saw).
func (m *browserManager) unstage(in *browserInstance, dir string) {
	in.mu.Lock()
	if strings.HasPrefix(dir, browserUploads+"/") && in.ep.UploadsDir != "" {
		dir = filepath.Join(in.ep.UploadsDir, path.Base(dir))
	}
	for i, st := range in.uploads {
		if st.dir == dir {
			st.timer.Stop()
			in.uploads = append(in.uploads[:i], in.uploads[i+1:]...)
			break
		}
	}
	in.mu.Unlock()
	os.RemoveAll(dir)
}

// clearUploads deletes every staged upload of the instance (detach) and whatever an
// earlier run left in its uploads directory.
func (m *browserManager) clearUploads(in *browserInstance, root string) {
	in.mu.Lock()
	list := in.uploads
	in.uploads = nil
	in.mu.Unlock()
	for _, st := range list {
		st.timer.Stop()
		os.RemoveAll(st.dir)
	}
	if root == "" {
		return
	}
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		os.RemoveAll(filepath.Join(root, e.Name()))
	}
}
