//go:build workflow

package state

import (
	"errors"
	"path/filepath"
	"strings"
)

// SeedMemoryConfigYAML seeds configuration for cross-package workflow fixtures.
// It is excluded from normal builds and refuses OS-backed paths.
func SeedMemoryConfigYAML(paths Paths, rel string, value any) error {
	if _, ok := paths.backend.(*memoryBackend); !ok {
		return errors.New("config fixture requires memory-backed paths")
	}
	path, err := paths.ConfigPath(rel)
	if err != nil {
		return err
	}
	return writeYAML(paths.backend, "config", rel, path, value)
}

// AfterNextMemoryMutationUnlock runs a competing command immediately after
// the next successful shared mutation releases its lock, before its caller resumes.
func AfterNextMemoryMutationUnlock(paths Paths, after func()) error {
	backend, ok := paths.backend.(*memoryBackend)
	if !ok {
		return errors.New("mutation unlock hook requires memory-backed paths")
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	backend.afterMutationUnlock = after
	return nil
}

// SetMemoryConfigReadError injects an error when reading from the config root.
func SetMemoryConfigReadError(paths Paths, fail func(string) error) error {
	return setMemoryReadError(paths, paths.configRoot, fail)
}

// SetMemoryDataReadError injects an error when reading from the data root.
func SetMemoryDataReadError(paths Paths, fail func(string) error) error {
	return setMemoryReadError(paths, paths.dataRoot, fail)
}

// SetMemoryDataListError injects an error when listing files under the data root.
func SetMemoryDataListError(paths Paths, fail func(string) error) error {
	backend, ok := paths.backend.(*memoryBackend)
	if !ok {
		return errors.New("list fault requires memory-backed paths")
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	backend.listError = nil
	if fail != nil {
		backend.listError = func(path string) error {
			rel, err := filepath.Rel(paths.dataRoot, path)
			if err != nil || !filepath.IsLocal(rel) {
				return nil
			}
			return fail(rel)
		}
	}
	return nil
}

func setMemoryReadError(paths Paths, root string, fail func(string) error) error {
	backend, ok := paths.backend.(*memoryBackend)
	if !ok {
		return errors.New("read fault requires memory-backed paths")
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	backend.readError = func(path string) error {
		rel, err := filepath.Rel(root, path)
		if err != nil || !filepath.IsLocal(rel) || fail == nil {
			return nil
		}
		return fail(rel)
	}
	return nil
}

// SetMemoryDataWriteError injects failures at the storage boundary while keeping
// real serializers and stores in workflow tests. The callback receives a relative
// data path and a copy of the proposed bytes. It must not reenter these Paths.
// A nil callback clears the fault. OS-backed paths are refused.
func SetMemoryDataWriteError(paths Paths, fail func(string, []byte) error) error {
	backend, ok := paths.backend.(*memoryBackend)
	if !ok {
		return errors.New("write fault requires memory-backed paths")
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if fail == nil {
		backend.writeError = nil
		return nil
	}
	backend.writeError = func(path string, data []byte) error {
		rel, err := filepath.Rel(paths.dataRoot, path)
		if err != nil {
			return err
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil
		}
		return fail(rel, data)
	}
	return nil
}

// SetMemoryDataRemoveError injects a recursive-deletion failure. The callback
// receives a relative data path and must not reenter these Paths.
func SetMemoryDataRemoveError(paths Paths, fail func(string) error) error {
	backend, ok := paths.backend.(*memoryBackend)
	if !ok {
		return errors.New("remove fault requires memory-backed paths")
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	backend.removeError = nil
	if fail != nil {
		backend.removeError = func(path string) error {
			rel, err := filepath.Rel(paths.dataRoot, path)
			if err != nil {
				return err
			}
			return fail(rel)
		}
	}
	return nil
}
