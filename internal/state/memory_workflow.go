//go:build workflow

package state

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// NewMemoryPaths validates already-resolved Orpheus roots and returns isolated,
// in-process state for workflow fixtures. It is excluded from normal builds.
// Paths copied from the returned value share that state.
func NewMemoryPaths(configRoot, dataRoot string) (Paths, error) {
	return newPaths(configRoot, dataRoot, newMemoryBackend())
}

type memoryBackend struct {
	mu          sync.Mutex
	readError   func(string) error
	listError   func(string) error
	writeError  func(string, []byte) error
	removeError func(string) error
	files       map[string][]byte
	locks       map[string]chan struct{}
	dirs        map[string]struct{}

	afterMutationUnlock func()
}

func newMemoryBackend() *memoryBackend {
	return &memoryBackend{
		files: make(map[string][]byte),
		locks: make(map[string]chan struct{}),
		dirs:  make(map[string]struct{}),
	}
}

func (*memoryBackend) canonicalPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("virtual path %q must be absolute", path)
	}
	return filepath.Clean(path), nil
}

func (b *memoryBackend) readFile(path string) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.readError != nil {
		if err := b.readError(path); err != nil {
			return nil, err
		}
	}
	data, ok := b.files[path]
	if !ok {
		return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
	}
	return append([]byte(nil), data...), nil
}

func (b *memoryBackend) listFiles(path string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.listError != nil {
		if err := b.listError(path); err != nil {
			return nil, err
		}
	}
	if _, ok := b.dirs[path]; !ok {
		return nil, &os.PathError{Op: "readdir", Path: path, Err: os.ErrNotExist}
	}
	names := []string{}
	for file := range b.files {
		if filepath.Dir(file) == path {
			names = append(names, filepath.Base(file))
		}
	}
	for lock := range b.locks {
		if filepath.Dir(lock) == path {
			names = append(names, filepath.Base(lock))
		}
	}
	sort.Strings(names)
	return names, nil
}

func (b *memoryBackend) makeDir(path string, _ os.FileMode) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.recordDirTree(path)
	return nil
}

func (b *memoryBackend) makeParentDirs(path string, _ os.FileMode) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.recordParentDirs(path)
	return nil
}

// recordParentDirs requires b.mu to be held.
func (b *memoryBackend) recordParentDirs(path string) {
	b.recordDirTree(filepath.Dir(path))
}

// recordDirTree requires b.mu to be held.
func (b *memoryBackend) recordDirTree(path string) {
	for dir := filepath.Clean(path); ; dir = filepath.Dir(dir) {
		b.dirs[dir] = struct{}{}
		if parent := filepath.Dir(dir); parent == dir {
			return
		}
	}
}

func (b *memoryBackend) replaceFile(path string, data []byte, _ os.FileMode) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.writeError != nil {
		if err := b.writeError(path, append([]byte(nil), data...)); err != nil {
			return err
		}
	}
	b.files[path] = append([]byte(nil), data...)
	return nil
}

func (b *memoryBackend) acquireLock(path string, _, _ os.FileMode) (func() error, error) {
	release, err := b.acquireProcessLock(path, false)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	after := b.afterMutationUnlock
	b.afterMutationUnlock = nil
	b.mu.Unlock()
	if after == nil {
		return release, nil
	}
	return func() error {
		if err := release(); err != nil {
			return err
		}
		after()
		return nil
	}, nil
}

func (b *memoryBackend) acquireProcessLock(path string, wait bool) (func() error, error) {
	b.mu.Lock()
	for b.locks[path] != nil {
		released := b.locks[path]
		b.mu.Unlock()
		if !wait {
			return nil, errLockBusy
		}
		<-released
		b.mu.Lock()
	}
	b.recordParentDirs(path)
	b.locks[path] = make(chan struct{})
	b.mu.Unlock()

	return func() error {
		b.mu.Lock()
		defer b.mu.Unlock()
		close(b.locks[path])
		delete(b.locks, path)
		return nil
	}, nil
}

func (b *memoryBackend) checkTree(string) error { return nil }

func (b *memoryBackend) removeTree(path string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.removeError != nil {
		if err := b.removeError(path); err != nil {
			return err
		}
	}
	for file := range b.files {
		if file == path || strings.HasPrefix(file, path+string(filepath.Separator)) {
			delete(b.files, file)
		}
	}
	for dir := range b.dirs {
		if dir == path || strings.HasPrefix(dir, path+string(filepath.Separator)) {
			delete(b.dirs, dir)
		}
	}
	return nil
}
