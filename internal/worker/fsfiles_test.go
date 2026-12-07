package worker

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kinginu/mado/internal/proto"
)

// The Files tab's worker side (DESIGN §40.2) on a real file system.

type fsFixture struct {
	base, cwd, other, home string
}

func newFSFixture(t *testing.T) fsFixture {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	x := fsFixture{base: base, cwd: filepath.Join(base, "work"), other: filepath.Join(base, "other"), home: filepath.Join(base, "home")}
	for _, d := range []string{x.cwd, x.other, x.home, filepath.Join(x.cwd, "sub", "deep")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, s := range map[string]string{filepath.Join(x.cwd, "a.txt"): "a", filepath.Join(x.other, "secret.txt"): "no"} {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return x
}

func (x fsFixture) put(t *testing.T, us *Uploads, m proto.FSWrite, data []byte) (*proto.FSFile, error) {
	t.Helper()
	if m.CWD == "" {
		m.CWD = x.cwd
	}
	if m.Upload == "" {
		m.Upload = proto.NewID()
	}
	for off := 0; ; off += proto.FSChunk {
		end := min(off+proto.FSChunk, len(data))
		p := m
		p.Off, p.Data, p.Last = int64(off), data[off:end], end == len(data)
		if off > 0 {
			p.Dir, p.Name = "", ""
		}
		f, err := us.Write(&p, x.home)
		if err != nil || p.Last {
			return f, err
		}
	}
}

func TestUploadWrites(t *testing.T) {
	x := newFSFixture(t)
	var us Uploads
	data := bytes.Repeat([]byte("0123456789"), proto.FSChunk/4) // several pieces
	f, err := x.put(t, &us, proto.FSWrite{Dir: "sub", Name: "big.bin"}, data)
	if err != nil || f.Path != filepath.Join(x.cwd, "sub", "big.bin") || f.Size != int64(len(data)) {
		t.Fatalf("upload: %+v %v", f, err)
	}
	got, _ := os.ReadFile(f.Path)
	fi, _ := os.Stat(f.Path)
	if !bytes.Equal(got, data) || fi.Mode().Perm()&^0o022 != 0o644&^0o022 {
		t.Fatalf("content or mode wrong: %d bytes, %v", len(got), fi.Mode())
	}
	// absolute dir inside the cwd, an empty file
	if f, err := x.put(t, &us, proto.FSWrite{Dir: filepath.Join(x.cwd, "sub", "deep"), Name: "empty"}, nil); err != nil || f.Size != 0 {
		t.Fatalf("empty file: %+v %v", f, err)
	}
	// the inbox, created on first use
	if f, err := x.put(t, &us, proto.FSWrite{Inbox: true, Name: "drop.png"}, []byte("png")); err != nil || f.Path != filepath.Join(x.cwd, ".mado", "inbox", "drop.png") {
		t.Fatalf("inbox: %+v %v", f, err)
	}
	if len(us.m) != 0 {
		t.Fatalf("uploads left open: %d", len(us.m))
	}
}

func TestUploadRefusals(t *testing.T) {
	x := newFSFixture(t)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Symlink(x.other, filepath.Join(x.cwd, "out")))                                    // a parent that leads out
	must(os.Symlink(filepath.Join(x.other, "secret.txt"), filepath.Join(x.cwd, "link.txt")))  // a link at the target name
	must(os.Symlink(filepath.Join(x.other, "nothing"), filepath.Join(x.cwd, "dangling.txt"))) // a dangling one
	missing := filepath.Join(x.base, "gone")
	var us Uploads
	cases := []struct {
		name string
		m    proto.FSWrite
		code string
	}{
		{"traversal in dir", proto.FSWrite{Dir: "../other", Name: "x.txt"}, proto.FSCodeForbidden},
		{"traversal in name", proto.FSWrite{Dir: ".", Name: ".."}, proto.FSCodeForbidden},
		{"separator in name", proto.FSWrite{Dir: ".", Name: "sub/x.txt"}, proto.FSCodeForbidden},
		{"backslash in name", proto.FSWrite{Dir: ".", Name: `a\b`}, proto.FSCodeForbidden},
		{"control character", proto.FSWrite{Dir: ".", Name: "a\nb"}, proto.FSCodeForbidden},
		{"dot", proto.FSWrite{Dir: ".", Name: "."}, proto.FSCodeForbidden},
		{"absolute outside", proto.FSWrite{Dir: x.other, Name: "x.txt"}, proto.FSCodeForbidden},
		{"home", proto.FSWrite{Dir: "~", Name: "x.txt"}, proto.FSCodeForbidden},
		{"symlinked parent", proto.FSWrite{Dir: "out", Name: "x.txt"}, proto.FSCodeForbidden},
		{"symlink at the name", proto.FSWrite{Dir: ".", Name: "link.txt"}, proto.FSCodeExists},
		{"dangling symlink at the name", proto.FSWrite{Dir: ".", Name: "dangling.txt"}, proto.FSCodeExists},
		{"existing file", proto.FSWrite{Dir: ".", Name: "a.txt"}, proto.FSCodeExists},
		{"existing directory", proto.FSWrite{Dir: ".", Name: "sub"}, proto.FSCodeExists},
		{"missing folder", proto.FSWrite{Dir: "nope", Name: "x.txt"}, proto.FSCodeNotFound},
		{"cwd missing", proto.FSWrite{CWD: missing, Dir: ".", Name: "x.txt"}, proto.FSCodeNotFound},
		{"no cwd", proto.FSWrite{CWD: "relative", Dir: ".", Name: "x.txt"}, proto.FSCodeForbidden},
	}
	for _, c := range cases {
		_, err := x.put(t, &us, c.m, []byte("hi"))
		if got := readCode(err); got != c.code {
			t.Errorf("%s: code %q (%v), want %q", c.name, got, err, c.code)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(x.other, "secret.txt")); string(b) != "no" {
		t.Fatalf("the target of a link was written: %q", b)
	}
	if es, _ := os.ReadDir(x.other); len(es) != 1 {
		t.Fatalf("something was created outside: %v", es)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Fatal("the missing cwd was created")
	}

	// The inbox does not follow a .mado that leads out.
	must(os.Symlink(x.other, filepath.Join(x.cwd, ".mado")))
	if _, err := x.put(t, &us, proto.FSWrite{Inbox: true, Name: "x.txt"}, []byte("hi")); readCode(err) != proto.FSCodeForbidden {
		t.Fatalf("inbox through a symlink: %v", err)
	}
	if _, err := os.Stat(filepath.Join(x.other, "inbox")); err == nil {
		t.Fatal("the inbox was created outside")
	}
}

func TestUploadPieces(t *testing.T) {
	x := newFSFixture(t)
	var us Uploads
	first := proto.FSWrite{Upload: "u1", CWD: x.cwd, Dir: ".", Name: "p.txt", Data: []byte("abc")}
	if _, err := us.Write(&first, x.home); err != nil {
		t.Fatal(err)
	}
	// a gap drops the upload and its partial file
	if _, err := us.Write(&proto.FSWrite{Upload: "u1", Off: 10, Data: []byte("x"), Last: true}, x.home); err == nil {
		t.Fatal("a gap was accepted")
	}
	if _, err := os.Lstat(filepath.Join(x.cwd, "p.txt")); err == nil {
		t.Fatal("the partial file stayed")
	}
	// an abort too
	first.Upload = "u2"
	us.Write(&first, x.home)
	us.Write(&proto.FSWrite{Upload: "u2", Abort: true}, x.home)
	if _, err := os.Lstat(filepath.Join(x.cwd, "p.txt")); err == nil || len(us.m) != 0 {
		t.Fatal("the aborted file stayed")
	}
	// over the cap
	big := proto.FSWrite{Upload: "u3", CWD: x.cwd, Dir: ".", Name: "big", Data: make([]byte, proto.FSChunk)}
	var err error
	for off := int64(0); err == nil && off <= proto.FSUploadMax; off += proto.FSChunk {
		big.Off = off
		_, err = us.Write(&big, x.home)
	}
	if readCode(err) != proto.FSCodeTooLarge {
		t.Fatalf("over the cap: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(x.cwd, "big")); err == nil {
		t.Fatal("the oversized file stayed")
	}
}

func TestUploadSameNameOnce(t *testing.T) {
	x := newFSFixture(t)
	var us Uploads
	const n = 16
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = x.put(t, &us, proto.FSWrite{Dir: ".", Name: "race.txt"}, []byte(strings.Repeat("x", i+1)))
		}()
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch readCode(err) {
		case "":
			won++
		case proto.FSCodeExists:
		default:
			t.Errorf("unexpected: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d uploads won", won)
	}
}

func TestListDir(t *testing.T) {
	x := newFSFixture(t)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Symlink(x.other, filepath.Join(x.cwd, "out")))
	must(os.Symlink("sub", filepath.Join(x.cwd, "in")))
	must(os.Symlink("loop2", filepath.Join(x.cwd, "loop1")))
	must(os.Symlink("loop1", filepath.Join(x.cwd, "loop2")))
	must(os.Symlink(".", filepath.Join(x.cwd, "sub", "self")))
	list := func(p string) (*proto.FSListing, error) {
		return ListDir(&proto.FSList{Path: p, CWD: x.cwd}, x.home, nil)
	}
	l, err := list(".")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]proto.FSEntry{}
	var order []string
	for _, e := range l.Entries {
		got[e.Name] = e
		order = append(order, e.Name)
	}
	if l.Path != x.cwd || got["sub"].Kind != "dir" || got["a.txt"].Kind != "file" || got["a.txt"].Size != 1 ||
		got["in"].Kind != "link" || got["in"].Target != "dir" || got["out"].Kind != "link" || got["out"].Target != "" ||
		got["loop1"].Kind != "link" || got["loop1"].Target != "" {
		t.Fatalf("listing: %+v", l.Entries)
	}
	if order[0] != "in" || order[1] != "sub" { // directories (and links to them) first
		t.Fatalf("order: %v", order)
	}
	// a link to a directory inside lists; its loop does not recurse
	if l, err := list("sub/self"); err != nil || l.Path != filepath.Join(x.cwd, "sub") {
		t.Fatalf("self link: %+v %v", l, err)
	}
	for _, p := range []string{"out", x.other, "..", "loop1", "a.txt", "nope"} {
		if _, err := list(p); err == nil {
			t.Errorf("%s was listed", p)
		}
	}
	if _, err := list(x.other); readCode(err) != proto.FSCodeForbidden {
		t.Errorf("outside: %v", err)
	}
}

func TestListDirCap(t *testing.T) {
	x := newFSFixture(t)
	d := filepath.Join(x.cwd, "many")
	os.Mkdir(d, 0o755)
	for i := range proto.FSListMax + 5 {
		os.WriteFile(filepath.Join(d, fmt.Sprintf("f%05d", i)), nil, 0o644)
	}
	l, err := ListDir(&proto.FSList{Path: "many", CWD: x.cwd}, x.home, nil)
	if err != nil || !l.Truncated || len(l.Entries) != proto.FSListMax {
		t.Fatalf("cap: %d %v %v", len(l.Entries), l.Truncated, err)
	}
}
