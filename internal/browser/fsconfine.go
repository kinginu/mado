package browser

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"time"
)

// The container writes the profile and downloads trees through bind mounts, so the
// worker treats everything in them as hostile: it reaches them only through an
// os.Root (no path leaves the tree, absolute symlinks are refused), accepts only
// regular files with one link, and bounds every walk in entries and time.

// ErrNotRegular is a planted symlink, FIFO, device, directory or hard link.
var ErrNotRegular = errors.New("browser: not a regular file")

// openRegular opens name below root for reading and checks the opened file itself:
// a regular file with one link and at most max bytes (max < 0: any size).
func openRegular(root *os.Root, name string, max int64) (*os.File, fs.FileInfo, error) {
	if fi, err := root.Lstat(name); err != nil {
		return nil, nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, nil, ErrNotRegular
	}
	f, err := root.OpenFile(name, openHostile, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || linkCount(fi) != 1 {
		f.Close()
		return nil, nil, ErrNotRegular
	}
	if max >= 0 && fi.Size() > max {
		f.Close()
		return nil, nil, errTooLarge
	}
	return f, fi, nil
}

var errTooLarge = errors.New("too_large")

// Usage is what a bounded walk of a tree found.
type Usage struct {
	Bytes   int64 // disk space of the files and directories seen
	Entries int
	Partial bool // stopped at the entry or time bound: the tree is at least this big
}

// TreeUsage sums the disk space below dir without following any symlink, through an
// os.Root; it stops after maxEntries entries or at the deadline (Partial).
func TreeUsage(dir string, maxEntries int, deadline time.Time) (Usage, error) {
	var u Usage
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return u, nil
		}
		return u, err
	}
	defer root.Close()
	stack := []string{"."}
	for len(stack) > 0 {
		d := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if fi, err := root.Lstat(d); err != nil || !fi.IsDir() {
			continue // replaced while walking
		} else {
			u.Bytes += diskBytes(fi)
		}
		f, err := root.Open(d)
		if err != nil {
			continue
		}
		for {
			ents, err := f.ReadDir(256)
			for _, e := range ents {
				u.Entries++
				if u.Entries > maxEntries || time.Now().After(deadline) {
					f.Close()
					u.Partial = true
					return u, nil
				}
				switch t := e.Type(); {
				case t.IsDir():
					stack = append(stack, path.Join(d, e.Name()))
				case t.IsRegular():
					if fi, err := e.Info(); err == nil { // lstat: never the target of a link
						u.Bytes += diskBytes(fi)
					}
				}
			}
			if err != nil || len(ents) == 0 {
				if err != nil && err != io.EOF {
					u.Partial = true
				}
				break
			}
		}
		f.Close()
	}
	return u, nil
}
