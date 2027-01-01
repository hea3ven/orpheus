package git

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
)

// HasStagedChanges reports whether dir has changes staged in the Git index.
func (c Commands) HasStagedChanges(ctx context.Context, dir string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := c.runGitContext(ctx, dir, "diff", "--cached", "--quiet", "--")
	if err == nil {
		return false, nil
	}
	if gitExitCode(err) == 1 {
		return true, nil
	}
	return false, fmt.Errorf("inspect staged changes: git diff --cached --quiet: %w: %s", err, strings.TrimSpace(output))
}

// ShortStatus returns git status --short output for dir.
func (c Commands) ShortStatus(ctx context.Context, dir string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := c.runGitContext(ctx, dir, "status", "--short")
	if err != nil {
		return "", fmt.Errorf("git status --short: %w: %s", err, strings.TrimSpace(output))
	}
	return output, nil
}

type DiffFile struct {
	Path           string
	Added, Deleted int
	Binary         bool
}

func (c Commands) CommitSubject(ctx context.Context, dir, commit string) (string, error) {
	result, err := c.runCommandResult(ctx, loggerFromContext(ctx), "show", gitCommand{directory: dir, args: []string{"show", "-s", "--format=%s", commit, "--"}})
	return strings.TrimSpace(result.stdout), err
}

// DiffFiles deliberately treats renames as delete/add, so every path is a
// literal, independently selectable file even with tabs or newlines.
func (c Commands) DiffFiles(ctx context.Context, dir, from, to string) ([]DiffFile, error) {
	if from == "" || to == "" {
		return nil, fmt.Errorf("git diff requires both commits")
	}
	result, err := c.runCommandResult(ctx, loggerFromContext(ctx), "diff", gitCommand{directory: dir, args: []string{"diff", "--numstat", "-z", "--no-renames", "--no-color", "--no-ext-diff", "--no-textconv", from, to, "--"}})
	if err != nil {
		return nil, fmt.Errorf("git diff --numstat %s %s: %w: %s", from, to, err, strings.TrimSpace(result.stderr))
	}
	var files []DiffFile
	for _, entry := range splitNUL([]byte(result.stdout)) {
		a, rest, _ := strings.Cut(entry, "\t")
		d, path, _ := strings.Cut(rest, "\t")
		added, e1 := strconv.Atoi(a)
		deleted, e2 := strconv.Atoi(d)
		binary := a == "-" && d == "-"
		if path == "" || (!binary && (e1 != nil || e2 != nil)) {
			return nil, fmt.Errorf("invalid git numstat record %q", entry)
		}
		files = append(files, DiffFile{Path: path, Added: added, Deleted: deleted, Binary: binary})
	}
	return files, nil
}

// Status returns the porcelain status used to detect review candidate changes.
func (c Commands) Status(ctx context.Context, dir string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := c.runGitContextLogger(
		ctx,
		loggerFromContext(ctx),
		dir,
		"candidate_status",
		"status",
		"--porcelain=v1",
		"-z",
		"--untracked-files=normal",
	)
	if err != nil {
		return nil, fmt.Errorf("read candidate status: %w: %s", err, strings.TrimSpace(output))
	}
	return []byte(output), nil
}

func splitNUL(output []byte) []string {
	if len(output) == 0 {
		return nil
	}
	parts := bytes.Split(output, []byte{0})
	paths := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		paths = append(paths, string(part))
	}
	return paths
}

// UntrackedFiles returns unignored untracked file paths using slash-separated Git paths.
func (c Commands) UntrackedFiles(ctx context.Context, dir string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := c.runGitContextLogger(
		ctx,
		loggerFromContext(ctx),
		dir,
		"candidate_untracked",
		"ls-files",
		"--others",
		"--exclude-standard",
		"-z",
	)
	if err != nil {
		return nil, fmt.Errorf("list untracked candidate files: %w: %s", err, strings.TrimSpace(output))
	}
	return splitNUL([]byte(output)), nil
}

// CleanUntrackedFiles removes untracked files and directories from dir.
func (c Commands) CleanUntrackedFiles(ctx context.Context, dir string) error {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := c.runClean(ctx, dir, "candidate_clean_untracked", "--")
	if err != nil {
		return fmt.Errorf("remove new untracked files: %w: %s", err, strings.TrimSpace(output))
	}
	return nil
}
