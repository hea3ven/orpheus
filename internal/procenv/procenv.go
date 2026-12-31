// Package procenv provides shared scoped process environment conversion and
// executable lookup for external command adapters.
package procenv

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Snapshot returns the current process environment as a new map.
func Snapshot() map[string]string {
	entries := os.Environ()
	values := make(map[string]string, len(entries))
	for _, entry := range entries {
		if key, value, ok := strings.Cut(entry, "="); ok {
			values[key] = value
		}
	}
	return values
}

// Resolve returns a copy of environment, or a snapshot of the current process
// environment when environment is nil.
func Resolve(environment map[string]string) map[string]string {
	if environment == nil {
		return Snapshot()
	}
	return maps.Clone(environment)
}

// Merge starts from Resolve(base) and applies overrides in order, returning a
// new map without mutating any input.
func Merge(base map[string]string, overrides ...map[string]string) map[string]string {
	merged := Resolve(base)
	for _, override := range overrides {
		maps.Copy(merged, override)
	}
	return merged
}

// Entries converts an environment map into sorted KEY=VALUE entries for exec.Cmd.
// A nil map returns nil so exec.Cmd inherits the current process environment;
// a non-nil empty map returns a non-nil empty slice to preserve isolation.
func Entries(values map[string]string) []string {
	if values == nil {
		return nil
	}
	entries := make([]string, 0, len(values))
	for key, value := range values {
		entries = append(entries, key+"="+value)
	}
	slices.Sort(entries)
	return entries
}

// LookPath resolves name against environment's PATH.
//
// Explicit paths containing a path separator are returned unchanged so exec.Cmd
// resolves them directly (including paths relative to cmd.Dir). When
// environment is nil, lookup uses the current process PATH. When environment is
// non-nil, lookup searches only environment["PATH"] and never falls back to the
// host PATH, including when PATH is absent or empty.
func LookPath(environment map[string]string, name string) (string, error) {
	if name == "" {
		return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
	}
	if filepath.IsAbs(name) || strings.ContainsRune(name, os.PathSeparator) {
		return name, nil
	}
	pathValue := os.Getenv("PATH")
	if environment != nil {
		pathValue = environment["PATH"]
	}
	for _, directory := range filepath.SplitList(pathValue) {
		if directory == "" {
			continue
		}
		candidate := filepath.Join(directory, name)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			continue
		}
		if filepath.IsAbs(candidate) {
			return filepath.Clean(candidate), nil
		}
		if absolute, absErr := filepath.Abs(candidate); absErr == nil {
			return absolute, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}
