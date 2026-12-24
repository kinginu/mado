package browser

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A hostile tree: links to big host files and to the root, a link loop, a sparse
// file, many entries. The walk follows no link, counts what is on disk and stops at
// its bounds.
func TestTreeUsageHostileTree(t *testing.T) {
	host := t.TempDir()
	big := filepath.Join(host, "big")
	if err := os.WriteFile(big, make([]byte, 4<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	os.Symlink(big, filepath.Join(dir, "big-link"))
	os.Symlink("/", filepath.Join(dir, "root-link"))
	os.Mkdir(filepath.Join(dir, "d"), 0o700)
	os.Symlink("..", filepath.Join(dir, "d", "loop"))
	os.WriteFile(filepath.Join(dir, "d", "small"), make([]byte, 10000), 0o600)
	sp, _ := os.Create(filepath.Join(dir, "sparse"))
	sp.Truncate(1 << 40) // 1 TiB apparent, nothing on disk
	sp.Close()
	u, err := TreeUsage(dir, 1000, time.Now().Add(5*time.Second))
	if err != nil || u.Partial {
		t.Fatalf("%+v %v", u, err)
	}
	if u.Bytes > 1<<20 || u.Bytes < 10000 {
		t.Fatalf("counted %d bytes: followed a link or the sparse size", u.Bytes)
	}
	// Many entries: stopped at the bound, reported partial.
	many := filepath.Join(dir, "many")
	os.Mkdir(many, 0o700)
	for i := range 300 {
		os.WriteFile(filepath.Join(many, fmt.Sprint(i)), nil, 0o600)
	}
	if u, _ := TreeUsage(dir, 100, time.Now().Add(5*time.Second)); !u.Partial || u.Entries > 101 {
		t.Fatalf("entry bound: %+v", u)
	}
	if u, _ := TreeUsage(dir, 1000, time.Now().Add(-time.Second)); !u.Partial {
		t.Fatalf("time bound: %+v", u)
	}
	if u, err := TreeUsage(filepath.Join(dir, "missing"), 10, time.Now().Add(time.Second)); err != nil || u.Bytes != 0 {
		t.Fatalf("missing: %+v %v", u, err)
	}
}

// openRegular refuses everything but a regular file with one link and never blocks.
func TestOpenRegularRefusals(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ok"), []byte("x"), 0o600)
	os.Link(filepath.Join(dir, "ok"), filepath.Join(dir, "hard"))
	os.WriteFile(filepath.Join(dir, "single"), []byte("y"), 0o600)
	os.Symlink("single", filepath.Join(dir, "link"))
	os.Mkdir(filepath.Join(dir, "dir"), 0o700)
	if err := mkfifo(filepath.Join(dir, "fifo")); err != nil {
		t.Skip(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, n := range []string{"hard", "ok", "link", "dir", "fifo", "missing"} {
		if f, _, err := openRegular(root, n, -1); err == nil {
			f.Close()
			t.Errorf("%s opened", n)
		}
	}
	f, _, err := openRegular(root, "single", -1)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, _, err := openRegular(root, "single", 0); err != errTooLarge {
		t.Fatalf("size cap: %v", err)
	}
}
