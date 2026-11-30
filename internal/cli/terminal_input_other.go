//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly

package cli

import "io"

func flushTerminalInput(io.Reader) (bool, error) {
	return false, nil
}
