package share

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// IndexFile is the name of a share's document in its directory.
const IndexFile = "index.html"

const (
	idChars = "abcdefghijklmnopqrstuvwxyz0123456789"
	idLen   = 24
)

var (
	idRe       = regexp.MustCompile(`^[a-z0-9]{22,64}$`)
	fileNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	// safePath is what a path may hold to go into an sftp batch line unquoted.
	safePath = regexp.MustCompile(`^/[A-Za-z0-9._/-]*$`)
	hostRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
	userRe   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
)

// NewID is a fresh share id: idLen characters of [a-z0-9] from crypto/rand.
func NewID() string {
	b := make([]byte, 0, idLen)
	var buf [1]byte
	for len(b) < idLen {
		rand.Read(buf[:])
		if buf[0] >= 252 { // 252 = 7*36: keep the draw uniform
			continue
		}
		b = append(b, idChars[int(buf[0])%len(idChars)])
	}
	return string(b)
}

// ValidID reports an id NewID could have made; nothing else reaches a remote command.
func ValidID(id string) bool { return idRe.MatchString(id) }

// Uploader publishes share directories on the static host.
type Uploader interface {
	// Put writes files (name -> content) as the directory id.
	Put(ctx context.Context, id string, files map[string][]byte) error
	// Delete removes the directory id; a missing one is no error.
	Delete(ctx context.Context, id string) error
	// List returns the share directories present (names that are valid ids).
	List(ctx context.Context) ([]string, error)
}

// Target is a parsed [share] target.
type Target struct {
	Scheme string // "dir" or "sftp"
	Dir    string // the absolute directory (local for dir, remote for sftp)
	User   string
	Host   string
	Port   int // 0: ssh's default
}

// ParseTarget reads "dir:/abs/path" or "sftp://user@host[:port]/abs/path".
func ParseTarget(s string) (Target, error) {
	if rest, ok := strings.CutPrefix(s, "dir:"); ok {
		if !filepath.IsAbs(rest) {
			return Target{}, errors.New("dir: target needs an absolute path")
		}
		return Target{Scheme: "dir", Dir: filepath.Clean(rest)}, nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "sftp" {
		return Target{}, errors.New(`target: "dir:/abs/path" or "sftp://user@host[:port]/abs/path"`)
	}
	t := Target{Scheme: "sftp", Host: u.Hostname(), Dir: path.Clean(u.Path)}
	if u.User != nil {
		t.User = u.User.Username()
		if _, has := u.User.Password(); has {
			return Target{}, errors.New("sftp target: no password in the URL; use key_file")
		}
	}
	switch {
	case !userRe.MatchString(t.User):
		return Target{}, errors.New("sftp target: user@ is required (letters, digits, . _ -)")
	case !hostRe.MatchString(t.Host):
		return Target{}, errors.New("sftp target: a host name or IPv4 address")
	case u.Path == "" || t.Dir == "/" || !safePath.MatchString(t.Dir):
		return Target{}, errors.New("sftp target: an absolute remote directory of A-Z a-z 0-9 . _ - /")
	case u.RawQuery != "" || u.Fragment != "":
		return Target{}, errors.New("sftp target: no query or fragment")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return Target{}, errors.New("sftp target: bad port")
		}
		t.Port = n
	}
	return t, nil
}

// SSHOptions are the client files an sftp uploader uses.
type SSHOptions struct {
	KeyFile        string
	KnownHostsFile string // "" is ssh's default
	Binary         string // "" is "sftp" on PATH
}

// NewUploader returns the uploader of a target.
func NewUploader(t Target, o SSHOptions) (Uploader, error) {
	switch t.Scheme {
	case "dir":
		return DirUploader{Dir: t.Dir}, nil
	case "sftp":
		if o.KeyFile == "" {
			return nil, errors.New("sftp target needs key_file")
		}
		return &SFTPUploader{T: t, O: o}, nil
	}
	return nil, fmt.Errorf("unknown target scheme %q", t.Scheme)
}

func checkFiles(id string, files map[string][]byte) error {
	if !ValidID(id) {
		return fmt.Errorf("invalid share id %q", id)
	}
	if len(files) == 0 {
		return errors.New("no files")
	}
	for n := range files {
		if !fileNameRe.MatchString(n) {
			return fmt.Errorf("invalid file name %q", n)
		}
	}
	return nil
}

// DirUploader writes into a local directory a static server serves.
type DirUploader struct{ Dir string }

func (d DirUploader) Put(ctx context.Context, id string, files map[string][]byte) error {
	if err := checkFiles(id, files); err != nil {
		return err
	}
	dir := filepath.Join(d.Dir, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// a restrictive umask must not hide the files from the web server
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	for n, b := range files {
		tmp := filepath.Join(dir, "."+n+".tmp")
		if err := os.WriteFile(tmp, b, 0o644); err != nil {
			return err
		}
		if err := os.Chmod(tmp, 0o644); err != nil {
			os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, filepath.Join(dir, n)); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	return ctx.Err()
}

func (d DirUploader) Delete(_ context.Context, id string) error {
	if !ValidID(id) {
		return fmt.Errorf("invalid share id %q", id)
	}
	return os.RemoveAll(filepath.Join(d.Dir, id))
}

func (d DirUploader) List(_ context.Context) ([]string, error) {
	es, err := os.ReadDir(d.Dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range es {
		if e.IsDir() && ValidID(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// SFTPUploader runs the system sftp client in batch mode with a key and strict host
// checking. Batch lines are built from validated ids, names and paths only.
type SFTPUploader struct {
	T Target
	O SSHOptions
}

// Args are the sftp command line arguments.
func (s *SFTPUploader) Args() []string {
	a := []string{"-q", "-b", "-", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes",
		"-o", "ConnectTimeout=20", "-i", s.O.KeyFile}
	if s.O.KnownHostsFile != "" {
		a = append(a, "-o", "UserKnownHostsFile="+s.O.KnownHostsFile)
	}
	if s.T.Port != 0 {
		a = append(a, "-P", strconv.Itoa(s.T.Port))
	}
	// "--" ends the options, so no host can be read as one (the regexp already refuses "-").
	return append(a, "--", s.T.User+"@"+s.T.Host)
}

// PutScript is the batch that uploads local files (name -> local path) as directory id.
// Each file goes to a temporary name and is renamed into place.
func PutScript(remoteDir, id string, local map[string]string) (string, error) {
	if !ValidID(id) || !safePath.MatchString(remoteDir) {
		return "", errors.New("invalid id or remote directory")
	}
	names := make([]string, 0, len(local))
	for n, p := range local {
		if !fileNameRe.MatchString(n) || !safePath.MatchString(p) {
			return "", fmt.Errorf("invalid file %q", n)
		}
		names = append(names, n)
	}
	slices.Sort(names)
	dir := path.Join(remoteDir, id)
	var b strings.Builder
	fmt.Fprintf(&b, "-mkdir %s\nchmod 755 %s\n", dir, dir)
	for _, n := range names {
		tmp := path.Join(dir, "."+n+".tmp")
		fmt.Fprintf(&b, "put %s %s\nchmod 644 %s\nrename %s %s\n", local[n], tmp, tmp, tmp, path.Join(dir, n))
	}
	return b.String(), nil
}

// DeleteScript is the batch that removes directory id; every step may fail (gone already).
func DeleteScript(remoteDir, id string) (string, error) {
	if !ValidID(id) || !safePath.MatchString(remoteDir) {
		return "", errors.New("invalid id or remote directory")
	}
	dir := path.Join(remoteDir, id)
	return fmt.Sprintf("-rm %s/*\n-rm %s/.*.tmp\n-rmdir %s\n", dir, dir, dir), nil
}

// ListScript is the batch that lists the remote directory.
func ListScript(remoteDir string) (string, error) {
	if !safePath.MatchString(remoteDir) {
		return "", errors.New("invalid remote directory")
	}
	return "ls -1 " + remoteDir + "\n", nil
}

// ParseList takes the ids from the output of ListScript.
func ParseList(out string) []string {
	var ids []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "sftp>") {
			continue
		}
		if n := path.Base(l); ValidID(n) {
			ids = append(ids, n)
		}
	}
	return ids
}

func (s *SFTPUploader) run(ctx context.Context, script string) (string, error) {
	bin := s.O.Binary
	if bin == "" {
		bin = "sftp"
	}
	cmd := exec.CommandContext(ctx, bin, s.Args()...)
	cmd.Stdin = strings.NewReader(script)
	cmd.WaitDelay = 5 * time.Second // an ssh child holding the pipes cannot outlive the timeout
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("sftp: %w", ctx.Err())
		}
		msg := strings.TrimSpace(errb.String())
		if len(msg) > 500 {
			msg = msg[:500] + "…"
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("sftp: %s", msg)
	}
	return out.String(), nil
}

func (s *SFTPUploader) Put(ctx context.Context, id string, files map[string][]byte) error {
	if err := checkFiles(id, files); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "mado-share-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	local := map[string]string{}
	for n, b := range files {
		p := filepath.Join(tmp, n)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return err
		}
		local[n] = p
	}
	script, err := PutScript(s.T.Dir, id, local)
	if err != nil {
		return fmt.Errorf("%w (the temporary directory %s must be a plain path)", err, tmp)
	}
	_, err = s.run(ctx, script)
	return err
}

func (s *SFTPUploader) Delete(ctx context.Context, id string) error {
	script, err := DeleteScript(s.T.Dir, id)
	if err != nil {
		return err
	}
	if _, err := s.run(ctx, script); err != nil {
		return err
	}
	ids, err := s.List(ctx)
	if err != nil {
		return err
	}
	if slices.Contains(ids, id) {
		return errors.New("the directory is still on the host after the delete")
	}
	return nil
}

func (s *SFTPUploader) List(ctx context.Context) ([]string, error) {
	script, err := ListScript(s.T.Dir)
	if err != nil {
		return nil, err
	}
	out, err := s.run(ctx, script)
	if err != nil {
		return nil, err
	}
	return ParseList(out), nil
}
