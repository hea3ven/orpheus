package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/hea3ven/orpheus/internal/pathutil"
	"golang.org/x/sys/unix"
)

// Only a conflicting exclusive create or flock signals contention. Errors
// preparing the lock directory or opening a task file must not be retried.
var errLockBusy = fmt.Errorf("lock held: %w", os.ErrExist)

type backend interface {
	canonicalPath(path string) (string, error)
	checkTree(path string) error
	removeTree(path string) error
	readFile(path string) ([]byte, error)
	listFiles(path string) ([]string, error)
	makeDir(path string, mode os.FileMode) error
	makeParentDirs(path string, mode os.FileMode) error
	replaceFile(path string, data []byte, mode os.FileMode) error
	acquireProcessLock(path string, wait bool) (func() error, error)
	acquireLock(path string, directoryMode, fileMode os.FileMode) (func() error, error)
}

type osBackend struct{}

func (osBackend) canonicalPath(path string) (string, error) {
	return pathutil.CanonicalAbs(path)
}

func (osBackend) readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

// listFiles returns sorted names of direct non-directory entries.
func (osBackend) listFiles(path string) ([]string, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func (osBackend) makeDir(path string, mode os.FileMode) error {
	return os.MkdirAll(path, mode)
}

func (b osBackend) makeParentDirs(path string, mode os.FileMode) error {
	return b.makeDir(filepath.Dir(path), mode)
}

func (osBackend) replaceFile(path string, data []byte, mode os.FileMode) error {
	return writeFileAtomically(path, data, mode)
}

func (osBackend) acquireLock(path string, dirMode, lockMode os.FileMode) (func() error, error) {
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}

	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, lockMode)
	if errors.Is(err, os.ErrExist) {
		return nil, errLockBusy
	}
	if err != nil {
		return nil, err
	}

	return func() error {
		var releaseErr error
		if err := file.Close(); err != nil {
			releaseErr = errors.Join(releaseErr, fmt.Errorf("close global mutation lock %s: %w", path, err))
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			releaseErr = errors.Join(releaseErr, fmt.Errorf("remove global mutation lock %s: %w", path, err))
		}
		return releaseErr
	}, nil
}

// Never unlink the inode: a waiter may already have it open. Go opens the
// descriptor close-on-exec, so an attached child cannot retain ownership.
func (osBackend) acquireProcessLock(path string, wait bool) (func() error, error) {
	if err := os.MkdirAll(filepath.Dir(path), directoryMode); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, fileMode)
	if err != nil {
		return nil, err
	}
	flags := unix.LOCK_EX
	if !wait {
		flags |= unix.LOCK_NB
	}
	for {
		err = unix.Flock(int(file.Fd()), flags)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		_ = file.Close()
		if !wait && errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errLockBusy
		}
		return nil, err
	}
	return file.Close, nil
}

// checkTree refuses symlinked ancestors so recursive deletion cannot be redirected
// outside the named data tree. Missing trees are safe for retry.
func (osBackend) checkTree(path string) error {
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			return fmt.Errorf("%q is not an unambiguous directory; repair the path before retrying", current)
		}
		if filepath.Dir(current) == current {
			return nil
		}
	}
}

func (b osBackend) removeTree(path string) error {
	if err := b.checkTree(path); err != nil {
		return err
	}
	return os.RemoveAll(path)
}
