//go:build linux

package reviewviewer

import "golang.org/x/sys/unix"

// viewerStopped reports whether child pid is currently stopped (e.g. via
// SIGTSTP) without reaping exited children or interfering with exec.Cmd.Wait.
func viewerStopped(pid int) bool {
	var info unix.Siginfo
	err := unix.Waitid(unix.P_PID, pid, &info, unix.WSTOPPED|unix.WNOHANG|unix.WNOWAIT, nil)
	return err == nil && info.Signo == int32(unix.SIGCHLD)
}
