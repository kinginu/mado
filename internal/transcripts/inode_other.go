//go:build !unix

package transcripts

import "os"

// inode is unknown here; rotation is then caught by the head and tail hashes only.
func inode(fi os.FileInfo) (dev, ino uint64) { return 0, 0 }
