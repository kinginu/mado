//go:build !unix

package browser

import (
	"io/fs"
	"os"
)

const openHostile = os.O_RDONLY

func linkCount(fs.FileInfo) uint64 { return 1 }

func diskBytes(fi fs.FileInfo) int64 { return fi.Size() }
