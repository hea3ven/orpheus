package git

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func (c Commands) FastForwardFromOrigin(ctx context.Context, repoRoot string, branch string) error {
	remoteRef := "refs/remotes/origin/" + branch
	containsRemote, err := c.Contains(ctx, repoRoot, "HEAD", remoteRef)
	if err != nil {
		return fmt.Errorf("fast-forward task branch %q from origin/%s: inspect ancestry: %w", branch, branch, err)
	}
	if containsRemote {
		return nil
	}

	remoteContainsLocal, err := c.Contains(ctx, repoRoot, remoteRef, "HEAD")
	if err != nil {
		return fmt.Errorf("fast-forward task branch %q from origin/%s: inspect ancestry: %w", branch, branch, err)
	}
	if !remoteContainsLocal {
		return fmt.Errorf(
			"fast-forward task branch %q from origin/%s: local branch is divergent from origin/%s",
			branch,
			branch,
			branch,
		)
	}

	output, err := c.runGitContext(ctx, repoRoot, "merge", "--ff-only", remoteRef)
	if err != nil {
		return fmt.Errorf("fast-forward task branch %q from origin/%s: %w%s", branch, branch, err, gitOutputSuffix(output))
	}
	logMutation(ctx, repoRoot, "fast_forward", "branch fast-forwarded", slog.String("branch", branch), slog.String("source", remoteRef))
	return nil
}

func (c Commands) Contains(ctx context.Context, dir string, branch string, ref string) (bool, error) {
	output, err := c.runGitContext(ctx, dir, "merge-base", "--is-ancestor", ref, branch)
	if err == nil {
		return true, nil
	}
	if gitExitCode(err) == 1 {
		return false, nil
	}
	return false, fmt.Errorf("inspect whether %s contains %s: %w%s", branch, ref, err, gitOutputSuffix(output))
}

func (c Commands) CheckMerge(ctx context.Context, dir string, remoteRef string) error {
	output, err := c.runGitContext(ctx, dir, "merge-tree", "--write-tree", "HEAD", remoteRef)
	if err == nil {
		return nil
	}
	if gitExitCode(err) == 1 {
		return fmt.Errorf("%w: merge default branch %s into task branch would conflict; no changes were pushed%s", ErrMergeConflict, remoteRef, gitOutputSuffix(output))
	}
	return fmt.Errorf("preflight merge default branch %s into task branch: %w%s", remoteRef, err, gitOutputSuffix(output))
}

func (c Commands) Merge(ctx context.Context, dir, defaultBranch string, before CheckoutIdentity) (string, error) {
	remoteRef := "refs/remotes/origin/" + defaultBranch
	output, err := c.runGitContext(ctx, dir, "merge", "--no-edit", remoteRef)
	if err != nil {
		if gitExitCode(err) == 1 {
			return "", fmt.Errorf("%w: merge default branch %q into task branch%s", ErrMergeConflict, defaultBranch, gitOutputSuffix(output))
		}
		return "", fmt.Errorf("merge default branch %q into task branch for conflict resolution: %w%s", defaultBranch, err, gitOutputSuffix(output))
	}
	head, err := c.HeadCommit(ctx, dir)
	if err != nil || head != before.Commit {
		logMutation(ctx, dir, "merge", "branch merged", slog.String("branch", strings.TrimPrefix(before.Ref, "refs/heads/")), slog.String("source", remoteRef), commitAttr(head))
	}
	return head, err
}

func (c Commands) requireMergeInProgress(ctx context.Context, dir string) error {
	output, err := c.runGitContext(ctx, dir, "rev-parse", "--verify", "--quiet", "MERGE_HEAD")
	if err != nil {
		return fmt.Errorf("verify merge in progress: no merge is in progress%s", gitOutputSuffix(output))
	}
	if strings.TrimSpace(output) == "" {
		return errors.New("verify merge in progress: git returned an empty MERGE_HEAD")
	}
	return nil
}

func (c Commands) UnmergedFiles(ctx context.Context, dir string) ([]string, error) {
	output, err := c.runGitContext(ctx, dir, "diff", "--name-only", "--diff-filter=U", "-z")
	if err != nil {
		return nil, fmt.Errorf("inspect unresolved merge conflicts: %w%s", err, gitOutputSuffix(output))
	}
	return splitNULPaths(output), nil
}

func (c Commands) inspectResolutionStatus(ctx context.Context, dir string) ([]statusEntry, error) {
	output, err := c.runGitContext(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files=normal")
	if err != nil {
		return nil, fmt.Errorf("inspect resolved merge status: %w%s", err, gitOutputSuffix(output))
	}
	return parseStatusPorcelainZ(output), nil
}

func requireStagedResolutionChanges(entries []statusEntry) error {
	unexpected := map[string]bool{}
	for _, entry := range entries {
		if !entry.hasWorktreeChange() {
			continue
		}
		for _, file := range entry.contentPaths() {
			if path, ok := cleanGitPath(file); ok {
				file = path
			}
			unexpected[file] = true
		}
	}
	if len(unexpected) == 0 {
		return nil
	}

	files := make([]string, 0, len(unexpected))
	for file := range unexpected {
		files = append(files, file)
	}
	sort.Strings(files)
	return fmt.Errorf(
		"complete conflict resolution: unstaged or untracked changes remain: %s; "+
			"stage all changes needed for the resolution or clean up extra files before retrying",
		strings.Join(files, ", "),
	)
}

type statusEntry struct {
	x     byte
	y     byte
	paths []string
}

func (e statusEntry) hasWorktreeChange() bool {
	return e.y != ' '
}

func (e statusEntry) contentPaths() []string {
	if !e.isRenameOrCopy() || len(e.paths) <= 1 {
		return e.paths
	}
	return e.paths[:1]
}

func (e statusEntry) isRenameOrCopy() bool {
	return e.x == 'R' || e.x == 'C' || e.y == 'R' || e.y == 'C'
}

func parseStatusPorcelainZ(output string) []statusEntry {
	records := splitNULPaths(output)
	entries := make([]statusEntry, 0, len(records))
	for i := 0; i < len(records); i++ {
		record := records[i]
		if len(record) < 4 {
			continue
		}
		entry := statusEntry{
			x:     record[0],
			y:     record[1],
			paths: []string{record[3:]},
		}
		if entry.isRenameOrCopy() && i+1 < len(records) {
			entry.paths = append(entry.paths, records[i+1])
			i++
		}
		entries = append(entries, entry)
	}
	return entries
}

func splitNULPaths(output string) []string {
	parts := strings.Split(output, "\x00")
	paths := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			paths = append(paths, part)
		}
	}
	return paths
}

func cleanGitPath(file string) (string, bool) {
	if file == "" || filepath.IsAbs(file) {
		return "", false
	}
	path := filepath.ToSlash(filepath.Clean(file))
	if path == "." || path == ".." || strings.HasPrefix(path, "../") {
		return "", false
	}
	return path, true
}

func rejectConflictMarkers(dir string, conflictFiles []string) error {
	for _, file := range conflictFiles {
		path, ok := cleanGitPath(file)
		if !ok {
			continue
		}
		content, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("inspect resolved conflict file %q: %w", file, err)
		}
		if hasConflictMarker(content) {
			return fmt.Errorf("resolved conflict file %q still contains conflict markers", file)
		}
	}
	return nil
}

func hasConflictMarker(content []byte) bool {
	for _, line := range strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "<<<<<<< ") ||
			trimmed == "=======" ||
			strings.HasPrefix(trimmed, ">>>>>>> ") {
			return true
		}
	}
	return false
}

func (c Commands) CommitResolution(ctx context.Context, dir, branch string, conflictFiles []string) (string, []string, error) {
	unresolved, err := c.verifyResolution(ctx, dir, conflictFiles)
	if err != nil || len(unresolved) > 0 {
		return "", unresolved, err
	}
	output, err := c.runGitContext(ctx, dir, "commit", "--no-edit")
	if err != nil {
		return "", nil, fmt.Errorf("commit resolved merge: %w%s", err, gitOutputSuffix(output))
	}
	head, err := c.HeadCommit(ctx, dir)
	logCommit(ctx, dir, "conflict_resolution", branch, head)
	return head, nil, err
}

func (c Commands) verifyResolution(ctx context.Context, dir string, conflictFiles []string) ([]string, error) {
	if err := c.requireMergeInProgress(ctx, dir); err != nil {
		return nil, err
	}
	unresolved, err := c.UnmergedFiles(ctx, dir)
	if err != nil {
		return nil, err
	}
	if len(unresolved) > 0 {
		return unresolved, nil
	}
	entries, err := c.inspectResolutionStatus(ctx, dir)
	if err != nil {
		return nil, err
	}
	if err := requireStagedResolutionChanges(entries); err != nil {
		return nil, err
	}
	if err := rejectConflictMarkers(dir, conflictFiles); err != nil {
		return nil, err
	}
	return nil, nil
}

func (c Commands) AbortMerge(ctx context.Context, dir string) error {
	_, err := c.runGitContext(ctx, dir, "merge", "--abort")
	if err == nil {
		logMutation(ctx, dir, "merge_abort", "merge aborted")
	}
	return err
}

func (c Commands) ResetHard(ctx context.Context, dir, commit string) error {
	_, err := c.runGitContext(ctx, dir, "reset", "--hard", commit)
	if err == nil {
		logReset(ctx, dir, "hard", commit)
	}
	return err
}

func (c Commands) CleanFiles(ctx context.Context, dir string) error {
	_, err := c.runClean(ctx, dir, "clean_untracked")
	return err
}

func (c Commands) MergeActive(ctx context.Context, dir string) bool {
	_, err := c.runGitContext(ctx, dir, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	return err == nil
}

func (c Commands) RemoteHead(ctx context.Context, dir, branch string) (string, error) {
	return c.remoteHead(ctx, dir, branch)
}

func (c Commands) remoteHead(ctx context.Context, dir, branch string) (string, error) {
	output, err := c.runGitContext(ctx, dir, "ls-remote", "--heads", "origin", "refs/heads/"+branch)
	if err != nil {
		return "", fmt.Errorf("inspect remote task branch: %w", err)
	}
	fields := strings.Fields(output)
	if len(fields) == 0 {
		return "", fmt.Errorf("inspect remote task branch: remote branch %q was not found", branch)
	}
	return fields[0], nil
}

func (c Commands) ResolveRef(ctx context.Context, dir, ref string) (string, error) {
	output, err := c.runGitContext(ctx, dir, "rev-parse", "--verify", ref)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(output), nil
}
