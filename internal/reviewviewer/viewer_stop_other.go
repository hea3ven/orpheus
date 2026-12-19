//go:build !linux && !darwin

package reviewviewer

func viewerStopped(int) bool {
	return false
}
