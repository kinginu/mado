package worker

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// The Files tab (DESIGN §40.2): fs_list lists one directory with fs_read's scope, and
// fs_write creates one new file below the session's cwd.

// ListDir answers fs_list. Symlinks are reported, not followed: a link's Target says
// what it points to only when that resolves inside the allowed directories.
func ListDir(m *proto.FSList, home string, roots []string) (*proto.FSListing, error) {
	dir, real, fi, err := resolveAllowed(m.Path, m.CWD, home, roots)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, readErr(proto.FSCodeNotFile, "a file, not a directory")
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, readErr(proto.FSCodeForbidden, "cannot read the directory")
	}
	out := &proto.FSListing{Path: dir, Entries: []proto.FSEntry{}}
	if len(des) > proto.FSListMax {
		des, out.Truncated = des[:proto.FSListMax], true
	}
	for _, de := range des {
		e := proto.FSEntry{Name: de.Name(), Kind: "other"}
		info, err := de.Info()
		if err != nil {
			continue // removed meanwhile
		}
		e.Modified = info.ModTime().UTC().Format(time.RFC3339)
		switch t := de.Type(); {
		case t.IsDir():
			e.Kind = "dir"
		case t.IsRegular():
			e.Kind, e.Size = "file", info.Size()
		case t&fs.ModeSymlink != 0:
			e.Kind = "link"
			full := filepath.Join(dir, de.Name())
			if r, err := filepath.EvalSymlinks(full); err == nil && insideAny(r, real) {
				if ti, err := os.Stat(r); err == nil && ti.IsDir() {
					e.Target = "dir"
				} else if err == nil && ti.Mode().IsRegular() {
					e.Target, e.Size = "file", ti.Size()
				}
			}
		}
		out.Entries = append(out.Entries, e)
	}
	slices.SortFunc(out.Entries, func(a, b proto.FSEntry) int {
		if ad, bd := a.Kind == "dir" || a.Target == "dir", b.Kind == "dir" || b.Target == "dir"; ad != bd {
			if ad {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out, nil
}

// validName accepts one path element: no separators, not "." or "..", no control
// characters, at most 255 bytes.
func validName(n string) bool {
	if n == "" || n == "." || n == ".." || len(n) > 255 || strings.ContainsAny(n, `/\`) {
		return false
	}
	return !strings.ContainsFunc(n, func(c rune) bool { return c < 0x20 || c == 0x7f })
}

// upload is one file being written; its pieces arrive in order.
type upload struct {
	root    *os.Root // the session's cwd: nothing below it leads out
	rel     string   // the file, relative to root
	f       *os.File
	written int64
	idle    *time.Timer
}

// uploadIdle drops an upload whose next piece does not come.
const uploadIdle = 2 * time.Minute

// Uploads holds the open uploads of one worker.
type Uploads struct {
	mu sync.Mutex
	m  map[string]*upload
}

func writeErr(code, msg string) error { return &fsReadError{code: code, msg: msg} }

// open checks the first piece's target and creates the file with O_EXCL, so an existing
// name (a file, a directory or a symlink) fails atomically.
func openUpload(m *proto.FSWrite, home string) (*upload, error) {
	if !proto.CleanAbs(m.CWD) {
		return nil, writeErr(proto.FSCodeForbidden, "the session has no working directory")
	}
	if !validName(m.Name) {
		return nil, writeErr(proto.FSCodeForbidden, "not a valid file name")
	}
	root, err := os.OpenRoot(m.CWD)
	if err != nil {
		return nil, writeErr(proto.FSCodeNotFound, "the working directory does not exist")
	}
	fail := func(err error) (*upload, error) { root.Close(); return nil, err }
	var rel string
	if m.Inbox {
		for _, d := range []string{".mado", proto.FSInbox} {
			if err := root.Mkdir(d, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return fail(writeErr(proto.FSCodeForbidden, "cannot create "+proto.FSInbox))
			}
		}
		rel = proto.FSInbox
	} else {
		dir, err := ExpandPath(m.Dir, m.CWD, home)
		if err != nil {
			return fail(err)
		}
		realCWD, err1 := filepath.EvalSymlinks(m.CWD)
		realDir, err2 := filepath.EvalSymlinks(dir)
		if err1 != nil || err2 != nil {
			return fail(writeErr(proto.FSCodeNotFound, "no such folder"))
		}
		if !insideDir(realDir, realCWD) {
			return fail(writeErr(proto.FSCodeForbidden, "outside the working directory"))
		}
		rel, _ = filepath.Rel(realCWD, realDir)
	}
	rel = filepath.Join(rel, m.Name)
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
	switch {
	case errors.Is(err, fs.ErrExist):
		return fail(writeErr(proto.FSCodeExists, "a file or folder with this name exists"))
	case errors.Is(err, fs.ErrNotExist):
		return fail(writeErr(proto.FSCodeNotFound, "no such folder"))
	case err != nil:
		// os.Root refuses a path that leaves it through a symlink or ".."
		return fail(writeErr(proto.FSCodeForbidden, "outside the working directory"))
	}
	return &upload{root: root, rel: rel, f: f}, nil
}

// drop closes an upload and removes its partial file.
func (u *upload) drop() {
	u.idle.Stop()
	u.f.Close()
	_ = u.root.Remove(u.rel)
	u.root.Close()
}

// Write answers one fs_write piece.
func (us *Uploads) Write(m *proto.FSWrite, home string) (*proto.FSFile, error) {
	us.mu.Lock()
	defer us.mu.Unlock()
	if us.m == nil {
		us.m = map[string]*upload{}
	}
	u := us.m[m.Upload]
	if m.Off == 0 && u == nil && !m.Abort {
		var err error
		if u, err = openUpload(m, home); err != nil {
			return nil, err
		}
		id := m.Upload
		u.idle = time.AfterFunc(uploadIdle, func() {
			us.mu.Lock()
			defer us.mu.Unlock()
			if us.m[id] == u {
				delete(us.m, id)
				u.drop()
			}
		})
		us.m[id] = u
	}
	if u == nil {
		return nil, writeErr(proto.FSCodeNotFound, "no such upload")
	}
	failed := func(err error) (*proto.FSFile, error) {
		delete(us.m, m.Upload)
		u.drop()
		return nil, err
	}
	switch {
	case m.Abort:
		return failed(writeErr(proto.FSCodeForbidden, "upload aborted"))
	case m.Off != u.written:
		return failed(writeErr(proto.FSCodeForbidden, "a piece is missing"))
	case u.written+int64(len(m.Data)) > proto.FSUploadMax:
		return failed(writeErr(proto.FSCodeTooLarge, "too large"))
	}
	if _, err := u.f.Write(m.Data); err != nil {
		return failed(writeErr(proto.FSCodeForbidden, "cannot write the file"))
	}
	u.written += int64(len(m.Data))
	u.idle.Reset(uploadIdle)
	if !m.Last {
		return &proto.FSFile{Size: u.written}, nil
	}
	delete(us.m, m.Upload)
	u.idle.Stop()
	defer u.root.Close()
	if err := u.f.Close(); err != nil {
		_ = u.root.Remove(u.rel)
		return nil, writeErr(proto.FSCodeForbidden, "cannot write the file")
	}
	return &proto.FSFile{Path: filepath.Join(m.CWD, u.rel), Size: u.written}, nil
}

func (d *Daemon) fsList(m *proto.FSList) *proto.FSResult {
	home, _ := os.UserHomeDir()
	l, err := ListDir(m, home, d.cfg.ProjectRoots)
	return d.fsAnswer(m.RequestID, m.SessionID, m.Path, l, err)
}

func (d *Daemon) fsWrite(m *proto.FSWrite) *proto.FSResult {
	home, _ := os.UserHomeDir()
	f, err := d.uploads.Write(m, home)
	if err == nil && m.Last {
		d.log.Info("file uploaded", "session", m.SessionID, "path", f.Path, "size", f.Size)
	}
	return d.fsAnswer(m.RequestID, m.SessionID, m.Name, f, err)
}

// fsAnswer is the fs_result of a Files tab frame: the data, or the error with its code.
func (d *Daemon) fsAnswer(reqID, session, path string, data any, err error) *proto.FSResult {
	if err == nil {
		return fsReply(reqID, data, nil)
	}
	r := &proto.FSResult{RequestID: reqID, Error: err.Error(), Code: proto.FSCodeForbidden}
	var re *fsReadError
	if errors.As(err, &re) {
		r.Code = re.code
	}
	d.log.Info("file request refused", "session", session, "path", path, "err", err)
	return r
}
