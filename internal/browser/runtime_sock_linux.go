//go:build linux

package browser

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// checkedDialer dials the socket name in dir only when it is a socket owned by uid:
// the file is opened with O_PATH|O_NOFOLLOW, checked on that descriptor, and dialed
// through /proc/self/fd, so a symlink or a swap after the check is never followed.
func checkedDialer(dir, name string, uid int) func(ctx context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		fd, err := unix.Open(filepath.Join(dir, name), unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, err
		}
		defer syscall.Close(fd)
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil {
			return nil, err
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFSOCK || int(st.Uid) != uid {
			return nil, errNotOurSocket
		}
		var d net.Dialer
		return d.DialContext(ctx, "unix", "/proc/self/fd/"+strconv.Itoa(fd))
	}
}

var errNotOurSocket = errors.New("browser: the DevTools socket is not a socket of the expected owner")

// regularFile reports a regular file (not a link to one) at path.
func regularFile(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}
