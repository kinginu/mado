//go:build unix

package browser

import (
	"io/fs"
	"os"
	"syscall"
)

// openHostile is the flag set for opening a file in a tree the container writes:
// O_NONBLOCK so that a FIFO planted there cannot block the worker.
const openHostile = os.O_RDONLY | syscall.O_NONBLOCK

// linkCount is the file's hard-link count (1 when unknown).
func linkCount(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}

// diskBytes is the space a file takes on disk (sparse files count what they use).
func diskBytes(fi fs.FileInfo) int64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Blocks * 512
	}
	return fi.Size()
}
