//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package cli

import (
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// flushTerminalInput reports whether it flushed a terminal. It leaves all other input unread.
func flushTerminalInput(input io.Reader) (bool, error) {
	file, ok := input.(*os.File)
	if !ok {
		return false, nil
	}
	conn, err := file.SyscallConn()
	if err != nil {
		return false, err
	}
	var flushed bool
	var flushErr error
	// Control keeps the descriptor valid without switching it to blocking mode.
	if err := conn.Control(func(fd uintptr) {
		_, err := unix.IoctlGetWinsize(int(fd), unix.TIOCGWINSZ)
		if errors.Is(err, unix.ENOTTY) {
			return
		}
		if err != nil {
			flushErr = err
			return
		}
		flushErr = flushTTYInput(int(fd))
		flushed = flushErr == nil
	}); err != nil {
		return false, err
	}
	return flushed, flushErr
}
