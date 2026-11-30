//go:build darwin || freebsd || openbsd || netbsd || dragonfly

package cli

import "golang.org/x/sys/unix"

func flushTTYInput(fd int) error {
	const fRead = 1 // TIOCFLUSH takes a pointer to the FREAD input-queue flag.
	return unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, fRead)
}
