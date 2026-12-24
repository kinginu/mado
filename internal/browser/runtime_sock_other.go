//go:build !linux

package browser

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
)

// checkedDialer dials the socket name in dir after checking it is a socket (not a
// link); without O_PATH a swap between the check and the dial is possible here.
func checkedDialer(dir, name string, _ int) func(ctx context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		p := filepath.Join(dir, name)
		fi, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, errNotOurSocket
		}
		var d net.Dialer
		return d.DialContext(ctx, "unix", p)
	}
}

var errNotOurSocket = errors.New("browser: the DevTools socket is not a socket")

func regularFile(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}
