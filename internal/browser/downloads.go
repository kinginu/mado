package browser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/browser/cdp"
)

// Downloads keeps the instance's downloads in quarantine (never executed, size
// capped) and answers the page's file chooser (DESIGN §36.8 rule 5, upload).
// Owned by the cdp-view track.
type Downloads interface {
	// List returns the downloads of this instance, newest first.
	List(ctx context.Context) ([]Download, error)
	// Open returns a finished download's bytes.
	Open(ctx context.Context, id string) (io.ReadCloser, Download, error)
	// Chooser reports a pending file chooser of the pinned tab (Page.fileChooserOpened);
	// nil when none is pending.
	Chooser(ctx context.Context) (*FileChooser, error)
	// SetFiles answers the pending chooser with files the worker wrote to a staging
	// directory the container can read (paths as the browser sees them).
	SetFiles(ctx context.Context, paths []string) error
}

// Download is one file the browser saved.
type Download struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	MIME     string    `json:"mime"`
	Size     int64     `json:"size"`
	SHA256   string    `json:"sha256,omitempty"`
	Host     string    `json:"host"`
	State    string    `json:"state"` // in_progress, done, refused (too large), failed
	Reason   string    `json:"reason,omitempty"`
	Finished time.Time `json:"finished,omitempty"`
	// Executable is set by name or content (an .exe, an ELF, a script); added by the
	// cdp-view track. Nothing is ever run or opened on the worker either way.
	Executable bool  `json:"executable,omitempty"`
	Received   int64 `json:"received,omitempty"` // in_progress: bytes so far
	// BrowserSessionID is the browser session the download belongs to.
	BrowserSessionID string    `json:"browser_session_id,omitempty"`
	Started          time.Time `json:"started"`
}

// Download states.
const (
	DownloadInProgress = "in_progress"
	DownloadDone       = "done"
	DownloadRefused    = "refused"
	DownloadFailed     = "failed"
)

// FileChooser is a pending chooser.
type FileChooser struct {
	Multiple bool   `json:"multiple"`
	Accept   string `json:"accept,omitempty"`
	Host     string `json:"host"`
}

// ErrNoChooser: SetFiles without a pending file chooser.
var ErrNoChooser = errStr("browser: no file chooser is pending")

// DownloadOptions configure a Keeper.
type DownloadOptions struct {
	// Dir is where the browser saves (Endpoint.DownloadsDir): the container writes
	// it, so the keeper reaches it only through an os.Root and copies a finished file
	// out before it reads it.
	Dir string
	// Quarantine is the worker's own directory for finished files and their sidecars
	// (Endpoint.QuarantineDir; default Dir + ".quarantine"); the container never sees it.
	Quarantine string
	BrowserDir string // the same directory as the browser sees it (default /downloads)
	UploadsDir string // where SetFiles paths must lie, as the browser sees it (default /uploads)
	MaxBytes   int64  // larger downloads are cancelled (refused)
	// MaxCount caps the downloads of one browser session (default 100) and MaxTotal
	// their bytes in quarantine (default 10 × MaxBytes); beyond them a download is
	// cancelled (refused: too_many, quota).
	MaxCount int
	MaxTotal int64
	// OnEvent is told about a download that began, finished, failed or was refused,
	// and about its progress at most once a second.
	OnEvent func(Download)
	// OnChooser is told when the page opened a file chooser (intercepted).
	OnChooser func(FileChooser)
}

// Keeper is the Downloads over CDP: Browser.setDownloadBehavior allowAndName saves
// each file under its GUID in a directory per browser session, so the page never
// chooses a name on the worker's disk; the suggested name is kept, sanitised, in a
// sidecar JSON.
type Keeper struct {
	conn cdp.Conn
	opt  DownloadOptions

	mu      sync.Mutex
	bsid    string
	tab     Tab
	tabSID  string
	root    *os.Root // Dir, opened at the first Start
	items   map[string]*Download
	notedAt map[string]time.Time
	chooser *pendingChooser
	unsub   []func()
}

type pendingChooser struct {
	sid     string
	backend int64
	fc      FileChooser
}

// NewDownloads builds the download keeper for the instance; Start makes it work.
func NewDownloads(conn cdp.Conn, dir string, maxBytes int64) Downloads {
	return NewKeeper(conn, DownloadOptions{Dir: dir, MaxBytes: maxBytes})
}

// NewKeeper is NewDownloads with options and the concrete type.
func NewKeeper(conn cdp.Conn, opt DownloadOptions) *Keeper {
	if opt.BrowserDir == "" {
		opt.BrowserDir = "/downloads"
	}
	if opt.UploadsDir == "" {
		opt.UploadsDir = "/uploads"
	}
	if opt.MaxBytes <= 0 {
		opt.MaxBytes = 50 << 20
	}
	if opt.MaxCount <= 0 {
		opt.MaxCount = 100
	}
	if opt.MaxTotal <= 0 {
		opt.MaxTotal = 10 * opt.MaxBytes
	}
	if opt.Quarantine == "" {
		opt.Quarantine = filepath.Clean(opt.Dir) + ".quarantine"
	}
	return &Keeper{conn: conn, opt: opt, items: map[string]*Download{}, notedAt: map[string]time.Time{}}
}

var reGUID = regexp.MustCompile(`^[0-9A-Za-z-]{1,64}$`)

// Start points the browser's downloads at the browser session's quarantine directory
// and intercepts the tab's file chooser. Calling it again for another session or tab
// moves both.
func (k *Keeper) Start(ctx context.Context, bsid string, tab Tab) error {
	if !reGUID.MatchString(bsid) {
		return errors.New("browser: bad browser session id")
	}
	root, err := k.openRoot()
	if err != nil {
		return err
	}
	if err := sessionDir(root, bsid); err != nil {
		return err
	}
	qdir := filepath.Join(k.opt.Quarantine, bsid)
	if err := os.MkdirAll(qdir, 0o700); err != nil {
		return err
	}
	k.mu.Lock()
	first := k.unsub == nil
	k.bsid = bsid
	k.mu.Unlock()
	if first {
		k.subscribe()
	}
	k.load(qdir, bsid)
	if err := k.conn.Call(ctx, "", "Browser.setDownloadBehavior", map[string]any{"behavior": "allowAndName",
		"downloadPath": path.Join(k.opt.BrowserDir, bsid), "eventsEnabled": true}, nil); err != nil {
		return err
	}
	return k.SetTab(ctx, tab)
}

// openRoot opens Dir as an os.Root once.
func (k *Keeper) openRoot() (*os.Root, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.root != nil {
		return k.root, nil
	}
	if err := os.MkdirAll(k.opt.Dir, 0o700); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(k.opt.Dir)
	if err != nil {
		return nil, err
	}
	k.root = r
	return r, nil
}

// sessionDir makes <bsid> a real directory below root: a symlink or a file the
// container left there is removed (the link itself, never its target) first.
func sessionDir(root *os.Root, bsid string) error {
	fi, err := root.Lstat(bsid)
	if err == nil && fi.IsDir() {
		return nil
	}
	if err == nil {
		if err := root.Remove(bsid); err != nil {
			return errors.New("browser: the download directory was replaced and cannot be restored")
		}
	}
	if err := root.Mkdir(bsid, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if fi, err := root.Lstat(bsid); err != nil || !fi.IsDir() {
		return errors.New("browser: the download directory is not a directory")
	}
	return nil
}

// SetTab intercepts the file chooser of another tab.
func (k *Keeper) SetTab(ctx context.Context, tab Tab) error {
	sid, err := k.conn.Attach(ctx, tab.ID)
	if err != nil {
		return err
	}
	k.mu.Lock()
	k.tab, k.tabSID = tab, sid
	if k.chooser != nil && k.chooser.sid != sid {
		k.chooser = nil
	}
	k.mu.Unlock()
	if err := k.conn.Call(ctx, sid, "Page.enable", nil, nil); err != nil {
		return err
	}
	return k.conn.Call(ctx, sid, "Page.setInterceptFileChooserDialog", map[string]any{"enabled": true}, nil)
}

// Session is the browser session the keeper saves for ("" before Start).
func (k *Keeper) Session() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.bsid
}

// Close stops listening; files stay in quarantine.
func (k *Keeper) Close() {
	k.mu.Lock()
	unsub, root := k.unsub, k.root
	k.unsub, k.root = nil, nil
	k.mu.Unlock()
	for _, u := range unsub {
		u()
	}
	if root != nil {
		root.Close()
	}
}

func (k *Keeper) subscribe() {
	var unsub []func()
	unsub = append(unsub, k.conn.Subscribe("Browser.downloadWillBegin", k.willBegin))
	unsub = append(unsub, k.conn.Subscribe("Browser.downloadProgress", k.progress))
	unsub = append(unsub, k.conn.Subscribe("Page.fileChooserOpened", k.chooserOpened))
	unsub = append(unsub, k.conn.Subscribe("Page.frameNavigated", func(sid string, p json.RawMessage) {
		var v struct {
			Frame struct {
				ParentID string `json:"parentId"`
			} `json:"frame"`
		}
		if json.Unmarshal(p, &v) == nil && v.Frame.ParentID == "" {
			k.mu.Lock()
			if k.chooser != nil && k.chooser.sid == sid {
				k.chooser = nil
			}
			k.mu.Unlock()
		}
	}))
	k.mu.Lock()
	k.unsub = unsub
	k.mu.Unlock()
}

func (k *Keeper) note(d Download, force bool) {
	if k.opt.OnEvent == nil {
		return
	}
	k.mu.Lock()
	if !force && time.Since(k.notedAt[d.ID]) < time.Second {
		k.mu.Unlock()
		return
	}
	k.notedAt[d.ID] = time.Now()
	k.mu.Unlock()
	k.opt.OnEvent(d)
}

func (k *Keeper) willBegin(_ string, p json.RawMessage) {
	var v struct {
		GUID              string `json:"guid"`
		URL               string `json:"url"`
		SuggestedFilename string `json:"suggestedFilename"`
	}
	if json.Unmarshal(p, &v) != nil || !reGUID.MatchString(v.GUID) {
		return
	}
	d := &Download{ID: v.GUID, Name: SanitizeName(v.SuggestedFilename), Host: capStr(hostOf(v.URL), 253), State: DownloadInProgress,
		Started: time.Now()}
	d.Executable = executableName(d.Name)
	k.mu.Lock()
	if old := k.items[d.ID]; old != nil {
		k.mu.Unlock()
		return // a GUID is announced once; a repeat is not a new download
	}
	d.BrowserSessionID = k.bsid
	n := k.countLocked(d.BrowserSessionID)
	if n >= 2*k.opt.MaxCount {
		k.mu.Unlock()
		k.cancel(d.ID)
		return
	}
	if n >= k.opt.MaxCount {
		d.State, d.Reason, d.Finished = DownloadRefused, "too_many", time.Now()
	}
	k.items[d.ID] = d
	cp := *d
	k.mu.Unlock()
	if cp.State == DownloadRefused {
		k.cancel(cp.ID)
		k.removeFile(cp.BrowserSessionID, cp.ID)
	}
	k.note(cp, true)
}

// countLocked is the number of downloads a browser session has; k.mu is held.
func (k *Keeper) countLocked(bsid string) int {
	n := 0
	for _, d := range k.items {
		if d.BrowserSessionID == bsid {
			n++
		}
	}
	return n
}

// keptLocked is the bytes a browser session keeps in quarantine; k.mu is held.
func (k *Keeper) keptLocked(bsid string) int64 {
	var n int64
	for _, d := range k.items {
		if d.BrowserSessionID == bsid && d.State == DownloadDone {
			n += d.Size
		}
	}
	return n
}

func (k *Keeper) cancel(guid string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = k.conn.Call(ctx, "", "Browser.cancelDownload", map[string]any{"guid": guid}, nil)
	cancel()
}

// removeFile deletes the browser's copy through the root: a link is removed itself,
// and nothing outside Dir can be named.
func (k *Keeper) removeFile(bsid, id string) {
	k.mu.Lock()
	root := k.root
	k.mu.Unlock()
	if root != nil && reGUID.MatchString(bsid) && reGUID.MatchString(id) {
		_ = root.Remove(bsid + "/" + id)
	}
}

// byteCount is a size from a CDP event, clamped to [0, 1<<53].
func byteCount(f float64) int64 {
	if !(f > 0) {
		return 0
	}
	return int64(min(f, 1<<53))
}

func (k *Keeper) progress(_ string, p json.RawMessage) {
	var v struct {
		GUID          string  `json:"guid"`
		TotalBytes    float64 `json:"totalBytes"`
		ReceivedBytes float64 `json:"receivedBytes"`
		State         string  `json:"state"`
	}
	if json.Unmarshal(p, &v) != nil {
		return
	}
	k.mu.Lock()
	d := k.items[v.GUID]
	if d == nil || d.State != DownloadInProgress {
		k.mu.Unlock()
		return
	}
	d.Received, d.Size = byteCount(v.ReceivedBytes), byteCount(v.TotalBytes)
	over := d.Received > k.opt.MaxBytes || d.Size > k.opt.MaxBytes
	switch {
	case over:
		d.State, d.Reason, d.Finished = DownloadRefused, "too_large", time.Now()
	case v.State == "completed":
		d.State, d.Finished = DownloadDone, time.Now()
	case v.State == "canceled":
		d.State, d.Reason, d.Finished = DownloadFailed, "canceled", time.Now()
	}
	cp := *d
	k.mu.Unlock()
	switch cp.State {
	case DownloadInProgress:
		k.note(cp, false)
		return
	case DownloadRefused:
		k.cancel(cp.ID)
		k.removeFile(cp.BrowserSessionID, cp.ID)
		go func() { time.Sleep(2 * time.Second); k.removeFile(cp.BrowserSessionID, cp.ID) }() // a write that raced the cancel
	case DownloadDone:
		if err := k.capture(&cp); err != nil {
			cp.State, cp.Reason = DownloadFailed, err.Error()
			if err == errTooLarge || err == errQuota {
				cp.State = DownloadRefused
			}
		}
		k.removeFile(cp.BrowserSessionID, cp.ID)
	case DownloadFailed:
		k.removeFile(cp.BrowserSessionID, cp.ID)
	}
	k.mu.Lock()
	if d := k.items[cp.ID]; d != nil {
		*d = cp
	}
	k.mu.Unlock()
	k.save(cp)
	k.note(cp, true)
}

var errQuota = errors.New("quota")

// capture copies a finished file out of the browser's directory into the worker's
// quarantine, measuring, hashing and sniffing the bytes it copies; everything later
// reads that copy. The source must be a regular file with one link below Dir.
func (k *Keeper) capture(d *Download) error {
	k.mu.Lock()
	root := k.root
	room := k.opt.MaxTotal - k.keptLocked(d.BrowserSessionID)
	k.mu.Unlock()
	if root == nil || !reGUID.MatchString(d.BrowserSessionID) {
		return errors.New("missing")
	}
	if fi, err := root.Lstat(d.BrowserSessionID); err != nil || !fi.IsDir() {
		return errors.New("missing")
	}
	f, _, err := openRegular(root, d.BrowserSessionID+"/"+d.ID, k.opt.MaxBytes)
	if err == errTooLarge {
		return errTooLarge
	}
	if errors.Is(err, ErrNotRegular) {
		return errors.New("not a file")
	}
	if err != nil {
		return errors.New("missing")
	}
	defer f.Close()
	qdir := filepath.Join(k.opt.Quarantine, d.BrowserSessionID)
	if err := os.MkdirAll(qdir, 0o700); err != nil {
		return errors.New("quarantine")
	}
	tmp, err := os.CreateTemp(qdir, ".part-*")
	if err != nil {
		return errors.New("quarantine")
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	head := &headBuf{}
	n, err := io.Copy(io.MultiWriter(tmp, h, head), io.LimitReader(f, k.opt.MaxBytes+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return errors.New("copy")
	case n > k.opt.MaxBytes:
		return errTooLarge
	case n > room:
		return errQuota
	}
	if err := os.Rename(tmp.Name(), filepath.Join(qdir, d.ID)); err != nil {
		return errors.New("quarantine")
	}
	d.Size, d.Received, d.SHA256 = n, n, hex.EncodeToString(h.Sum(nil))
	d.MIME = SniffMIME(d.Name, head.b)
	d.Executable = d.Executable || executableContent(head.b)
	return nil
}

// headBuf keeps the first 512 bytes written to it.
type headBuf struct{ b []byte }

func (w *headBuf) Write(p []byte) (int, error) {
	if room := 512 - len(w.b); room > 0 {
		w.b = append(w.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// save writes the sidecar of a finished download (<id>.json) into the quarantine, so
// a restarted worker still lists it.
func (k *Keeper) save(d Download) {
	if d.State == DownloadInProgress || !reGUID.MatchString(d.BrowserSessionID) {
		return
	}
	b, err := json.Marshal(d)
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(k.opt.Quarantine, d.BrowserSessionID, d.ID+".json"), b, 0o600)
}

// load reads the sidecars of a session's quarantine (bounded in count and size).
func (k *Keeper) load(dir, bsid string) {
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	ents, _ := f.ReadDir(4 * k.opt.MaxCount)
	f.Close()
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !reGUID.MatchString(id) || !e.Type().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil || len(b) > 64<<10 {
			continue
		}
		var d Download
		if json.Unmarshal(b, &d) != nil || d.ID != id {
			continue
		}
		d.BrowserSessionID = bsid
		k.mu.Lock()
		if k.items[id] == nil {
			k.items[id] = &d
		}
		k.mu.Unlock()
	}
}

// List implements Downloads: the current browser session's downloads, newest first.
func (k *Keeper) List(context.Context) ([]Download, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []Download
	for _, d := range k.items {
		if d.BrowserSessionID == k.bsid {
			out = append(out, *d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Started.Equal(out[j].Started) {
			return out[i].Started.After(out[j].Started)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// Open implements Downloads.
func (k *Keeper) Open(_ context.Context, id string) (io.ReadCloser, Download, error) {
	if !reGUID.MatchString(id) {
		return nil, Download{}, os.ErrNotExist
	}
	k.mu.Lock()
	d := k.items[id]
	var cp Download
	if d != nil {
		cp = *d
	}
	bsid := k.bsid
	k.mu.Unlock()
	if d == nil || cp.BrowserSessionID != bsid {
		return nil, Download{}, os.ErrNotExist
	}
	if cp.State != DownloadDone {
		return nil, cp, errors.New("browser: the download is not finished")
	}
	f, err := k.openQuarantined(cp)
	if err != nil {
		return nil, cp, err
	}
	return f, cp, nil
}

// openQuarantined opens the worker's copy and checks, on the descriptor it returns,
// that its size and hash are still the ones recorded.
func (k *Keeper) openQuarantined(d Download) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Join(k.opt.Quarantine, d.BrowserSessionID))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, fi, err := openRegular(root, d.ID, k.opt.MaxBytes)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err == nil && (n != d.Size || fi.Size() != d.Size || hex.EncodeToString(h.Sum(nil)) != d.SHA256) {
		err = errors.New("browser: the download changed in quarantine")
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (k *Keeper) chooserOpened(sid string, p json.RawMessage) {
	var v struct {
		Mode          string `json:"mode"`
		BackendNodeID int64  `json:"backendNodeId"`
	}
	if json.Unmarshal(p, &v) != nil {
		return
	}
	k.mu.Lock()
	if sid != k.tabSID {
		k.mu.Unlock()
		return
	}
	tabID := k.tab.ID
	k.mu.Unlock()
	fc := FileChooser{Multiple: v.Mode == "selectMultiple"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if ts, err := k.conn.Targets(ctx); err == nil {
		for _, t := range ts {
			if t.TargetID == tabID {
				fc.Host = hostOf(t.URL)
			}
		}
	}
	var acc string
	if v.BackendNodeID != 0 {
		var r struct {
			Object struct {
				ObjectID string `json:"objectId"`
			} `json:"object"`
		}
		if k.conn.Call(ctx, sid, "DOM.resolveNode", map[string]any{"backendNodeId": v.BackendNodeID}, &r) == nil && r.Object.ObjectID != "" {
			var res struct {
				Result struct {
					Value string `json:"value"`
				} `json:"result"`
			}
			if k.conn.Call(ctx, sid, "Runtime.callFunctionOn", map[string]any{"objectId": r.Object.ObjectID,
				"functionDeclaration": "function(){return String(this.accept||'')}", "returnByValue": true}, &res) == nil {
				acc = res.Result.Value
			}
		}
	}
	if len(acc) > 200 || !utf8.ValidString(acc) {
		acc = ""
	}
	fc.Accept = acc
	k.mu.Lock()
	k.chooser = &pendingChooser{sid: sid, backend: v.BackendNodeID, fc: fc}
	k.mu.Unlock()
	if k.opt.OnChooser != nil {
		k.opt.OnChooser(fc)
	}
}

// Chooser implements Downloads.
func (k *Keeper) Chooser(context.Context) (*FileChooser, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.chooser == nil {
		return nil, nil
	}
	fc := k.chooser.fc
	return &fc, nil
}

// SetFiles implements Downloads: the paths must lie in UploadsDir; a single chooser
// takes one file.
func (k *Keeper) SetFiles(ctx context.Context, paths []string) error {
	k.mu.Lock()
	pc := k.chooser
	k.mu.Unlock()
	if pc == nil {
		return ErrNoChooser
	}
	if len(paths) == 0 || (!pc.fc.Multiple && len(paths) > 1) || len(paths) > 20 {
		return errors.New("browser: wrong number of files for the chooser")
	}
	root := path.Clean(k.opt.UploadsDir) + "/"
	for _, p := range paths {
		if path.Clean(p) != p || !strings.HasPrefix(p, root) {
			return errors.New("browser: upload path outside the staging directory")
		}
	}
	if err := k.conn.Call(ctx, pc.sid, "DOM.setFileInputFiles", map[string]any{"files": paths,
		"backendNodeId": pc.backend}, nil); err != nil {
		return err
	}
	k.mu.Lock()
	if k.chooser == pc {
		k.chooser = nil
	}
	k.mu.Unlock()
	return nil
}

// --- names and types

// SanitizeName keeps a suggested file name safe to show and store: the base name,
// printable, no leading dot, at most 200 bytes; "download" when nothing is left.
func SanitizeName(name string) string {
	name = strings.ReplaceAll(name, `\`, "/")
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		switch {
		case r < 0x20 || r == 0x7f || r == utf8.RuneError:
			return -1
		case strings.ContainsRune(`<>:"|?*`, r), r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
			return '_'
		}
		return r
	}, name)
	name = strings.TrimLeft(strings.TrimSpace(name), ".")
	for len(name) > 200 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	if name == "" {
		return "download"
	}
	return name
}

var execExts = []string{".exe", ".msi", ".msix", ".bat", ".cmd", ".com", ".scr", ".pif", ".cpl", ".ps1", ".psm1", ".vbs",
	".vbe", ".js", ".jse", ".wsf", ".wsh", ".hta", ".jar", ".apk", ".app", ".dmg", ".pkg", ".deb", ".rpm", ".sh", ".bash",
	".run", ".bin", ".appimage", ".dll", ".so", ".dylib", ".lnk", ".reg", ".command", ".py", ".pl", ".rb", ".elf", ".iso",
	".img", ".xll", ".docm", ".xlsm", ".pptm"}

func executableName(name string) bool {
	return slices.Contains(execExts, strings.ToLower(filepath.Ext(name)))
}

// executableContent recognises PE, ELF, Mach-O and script headers.
func executableContent(head []byte) bool {
	s := string(head)
	for _, p := range []string{"MZ", "\x7fELF", "#!", "\xfe\xed\xfa\xce", "\xfe\xed\xfa\xcf", "\xce\xfa\xed\xfe", "\xcf\xfa\xed\xfe",
		"\xca\xfe\xba\xbe"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// SniffMIME is the content's type (http.DetectContentType), refined by the name only
// for types the sniffer cannot tell (an Office file is a zip).
func SniffMIME(name string, head []byte) string {
	m := http.DetectContentType(head)
	if executableContent(head) {
		return "application/octet-stream"
	}
	if m == "application/zip" {
		switch strings.ToLower(filepath.Ext(name)) {
		case ".docx":
			return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
		case ".xlsx":
			return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
		case ".pptx":
			return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
		}
	}
	if i := strings.IndexByte(m, ';'); i >= 0 && !strings.HasPrefix(m, "text/") {
		m = m[:i]
	}
	return m
}

// hostOf is a URL's host name, "" for none (data:, blob: of an opaque origin).
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.Scheme == "blob" {
		if v, err := url.Parse(u.Opaque); err == nil {
			return v.Hostname()
		}
	}
	return u.Hostname()
}
