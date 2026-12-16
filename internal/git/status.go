package git

import (
	"bytes"
	"context"
	"fmt"
	"strings"
)

// HasStagedChanges reports whether dir has changes staged in the Git index.
func (Commands) HasStagedChanges(ctx context.Context, dir string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := runGitContext(ctx, dir, "diff", "--cached", "--quiet", "--")
	if err == nil {
		return false, nil
	}
	if gitExitCode(err) == 1 {
		return true, nil
	}
	return false, fmt.Errorf("inspect staged changes: git diff --cached --quiet: %w: %s", err, strings.TrimSpace(output))
}

// ShortStatus returns git status --short output for dir.
func (Commands) ShortStatus(ctx context.Context, dir string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := runGitContext(ctx, dir, "status", "--short")
	if err != nil {
		return "", fmt.Errorf("git status --short: %w: %s", err, strings.TrimSpace(output))
	}
	return output, nil
}

// DiffStat returns the cumulative file and change counts between two commits.
// It does not include index or working-tree changes or invoke external diff tools.
func (Commands) DiffStat(ctx context.Context, dir, baseline, revision string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(baseline) == "" || strings.TrimSpace(revision) == "" {
		return "", fmt.Errorf("git diff stat requires baseline and revision commits")
	}
	output, err := runGitContext(ctx, dir, "diff", "--stat", "--no-color", "--no-ext-diff", "--no-textconv", baseline, revision, "--")
	if err != nil {
		return "", fmt.Errorf("git diff --stat %s %s: %w: %s", baseline, revision, err, strings.TrimSpace(output))
	}
	return output, nil
}

// Status returns the porcelain status used to detect review candidate changes.
func (ops Commands) Status(ctx context.Context, dir string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := runGitContextLogger(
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
func (ops Commands) UntrackedFiles(ctx context.Context, dir string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := runGitContextLogger(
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
func (ops Commands) CleanUntrackedFiles(ctx context.Context, dir string) error {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := runGitContextLogger(
		ctx,
		loggerFromContext(ctx),
		dir,
		"candidate_clean_untracked",
		"clean",
		"-fd",
		"--",
	)
	if err != nil {
		return fmt.Errorf("remove new untracked files: %w: %s", err, strings.TrimSpace(output))
	}
	return nil
}
