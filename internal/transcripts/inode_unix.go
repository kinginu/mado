//go:build unix

package transcripts

import (
	"os"
	"syscall"
)

// inode is the file's device and inode number.
func inode(fi os.FileInfo) (dev, ino uint64) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev), uint64(st.Ino)
	}
	return 0, 0
}
