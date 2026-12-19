//go:build darwin

package reviewviewer

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// viewerStopped reports whether child pid is currently stopped (e.g. via
// SIGTSTP) without reaping exited children or interfering with exec.Cmd.Wait.
func viewerStopped(pid int) bool {
	// Darwin's siginfo_t begins with si_signo (int32); P_PID is 1.
	var info [16]int64
	_, _, errno := syscall.Syscall6(
		unix.SYS_WAITID,
		1,
		uintptr(pid),
		uintptr(unsafe.Pointer(&info[0])),
		unix.WSTOPPED|unix.WNOHANG|unix.WNOWAIT,
		0,
		0,
	)
	if errno != 0 {
		return false
	}
	return int32(info[0]) == int32(unix.SIGCHLD)
}
