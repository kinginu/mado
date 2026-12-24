//go:build !unix

package browser

import "errors"

func mkfifo(string) error { return errors.New("no FIFOs here") }
