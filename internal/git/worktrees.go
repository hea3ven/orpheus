package git

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hea3ven/orpheus/internal/pathutil"
)

type Worktree struct {
	Path, Head, Branch string
	Locked             bool
	LockReason         string
}

func (c Commands) Worktrees(ctx context.Context, repoRoot string) ([]Worktree, error) {
	output, err := c.runGitContext(ctx, repoRoot, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, fmt.Errorf("list registered worktrees: %w%s", err, gitOutputSuffix(output))
	}

	var result []Worktree
	for _, record := range strings.Split(output, "\x00\x00") {
		var currentPath string
		reg := Worktree{}
		for _, field := range strings.Split(record, "\x00") {
			switch {
			case strings.HasPrefix(field, "worktree "):
				currentPath = strings.TrimPrefix(field, "worktree ")
			case strings.HasPrefix(field, "HEAD "):
				reg.Head = strings.TrimSpace(strings.TrimPrefix(field, "HEAD "))
			case strings.HasPrefix(field, "branch refs/heads/"):
				reg.Branch = strings.TrimPrefix(field, "branch refs/heads/")
			case field == "locked":
				reg.Locked = true
			case strings.HasPrefix(field, "locked "):
				reg.Locked = true
				reg.LockReason = strings.TrimSpace(strings.TrimPrefix(field, "locked "))
			}
		}

		if currentPath != "" {
			reg.Path = filepath.Clean(currentPath)
			result = append(result, reg)
		}
	}
	return result, nil
}

func (c Commands) RemoveWorktree(ctx context.Context, dir, path string) error {
	output, err := c.runGitContext(ctx, dir, "worktree", "remove", path)
	if err == nil {
		logMutation(ctx, dir, "remove_worktree", "worktree removed", slog.String("worktree", path))
	}
	return worktreeCommandError(output, err)
}

func (c Commands) CheckoutTaskBranchNoOverwriteIgnore(ctx context.Context, repoRoot, branch string) error {
	output, err := c.checkoutBranch(ctx, repoRoot, branch, "", "--no-overwrite-ignore")
	if err != nil {
		return fmt.Errorf("checkout task branch %q without overwriting ignored files: %w%s", branch, err, gitOutputSuffix(output))
	}
	return nil
}

func (c Commands) CheckoutDefaultBranchNoOverwriteIgnore(ctx context.Context, repoRoot, defaultBranch string) error {
	branchExists, err := c.LocalBranchExists(ctx, repoRoot, defaultBranch)
	if err != nil {
		return err
	}
	if branchExists {
		output, err := c.checkoutBranch(ctx, repoRoot, defaultBranch, "", "--no-overwrite-ignore", "--no-guess")
		if err != nil {
			return fmt.Errorf("checkout default branch %q without overwriting ignored files: %w%s", defaultBranch, err, gitOutputSuffix(output))
		}
		return nil
	}
	remoteBranch := "origin/" + defaultBranch
	output, err := c.checkoutBranch(ctx, repoRoot, defaultBranch, remoteBranch, "--no-overwrite-ignore")
	if err != nil {
		return fmt.Errorf("checkout default branch %q from %s without overwriting ignored files: %w%s", defaultBranch, remoteBranch, err, gitOutputSuffix(output))
	}
	return nil
}

// checkRepoRootIgnoredObstructions refuses destination-root migration when an
// ignored file or directory in repoPath collides with any path tracked by targetCommit.
func (c Commands) CheckRepoRootIgnoredObstructions(ctx context.Context, repoPath, targetCommit string) error {
	ignoredFilesOutput, err := c.runGitContext(ctx, repoPath, "ls-files", "--others", "--ignored", "--exclude-standard", "-z")
	if err != nil {
		return fmt.Errorf("inspect ignored files in repository root: %w%s", err, gitOutputSuffix(ignoredFilesOutput))
	}
	ignoredDirsOutput, err := c.runGitContext(ctx, repoPath, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return fmt.Errorf("inspect ignored directories in repository root: %w%s", err, gitOutputSuffix(ignoredDirsOutput))
	}
	ignoredFiles := splitNULPaths(ignoredFilesOutput)
	ignoredEntries := splitNULPaths(ignoredDirsOutput)
	if len(ignoredFiles) == 0 && len(ignoredEntries) == 0 {
		return nil
	}
	targetFiles, targetDirs, err := c.targetTreePaths(ctx, repoPath, targetCommit)
	if err != nil {
		return err
	}
	obstructed := findIgnoredObstructions(ignoredFiles, ignoredEntries, targetFiles, targetDirs)
	if len(obstructed) == 0 {
		return nil
	}
	return fmt.Errorf("cannot migrate workflow reset to repository root: ignored path(s) in repository root would be overwritten by reset baseline: %s", strings.Join(obstructed, ", "))
}

func (c Commands) targetTreePaths(ctx context.Context, repoPath, targetCommit string) (map[string]bool, map[string]bool, error) {
	output, err := c.runGitContext(ctx, repoPath, "ls-tree", "-r", "-z", "--name-only", targetCommit)
	if err != nil {
		return nil, nil, fmt.Errorf("inspect reset baseline paths at %s: %w%s", targetCommit, err, gitOutputSuffix(output))
	}
	files := make(map[string]bool)
	dirs := make(map[string]bool)
	for _, entry := range splitNULPaths(output) {
		files[entry] = true
		for dir := path.Dir(entry); dir != "." && dir != "/"; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	return files, dirs, nil
}

func findIgnoredObstructions(ignoredFiles, ignoredEntries []string, targetFiles, targetDirs map[string]bool) []string {
	obstructed := make(map[string]bool)
	for _, file := range ignoredFiles {
		if targetFiles[file] || targetDirs[file] || hasTrackedAncestor(file, targetFiles) {
			obstructed[file] = true
		}
	}
	for _, entry := range ignoredEntries {
		if dir, isDir := strings.CutSuffix(entry, "/"); isDir && targetFiles[dir] {
			obstructed[entry] = true
		}
	}
	if len(obstructed) == 0 {
		return nil
	}
	paths := make([]string, 0, len(obstructed))
	for p := range obstructed {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}

func hasTrackedAncestor(file string, targetFiles map[string]bool) bool {
	for dir := path.Dir(file); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if targetFiles[dir] {
			return true
		}
	}
	return false
}

// RemovePartialWorktree removes the authorized remnants of an interrupted checkout.
func (Commands) RemovePartialWorktree(ctx context.Context, repoRoot, worktreePath string) error {
	if err := os.RemoveAll(worktreePath); err != nil {
		return err
	}
	logMutation(ctx, repoRoot, "remove_directory", "partial worktree directory removed", slog.String("worktree", worktreePath))
	return nil
}

// RemoveOwnedWorktreeRegistration removes only the Git administrative metadata
// directory under <commonDir>/worktrees whose gitdir file points to worktreePath/.git.
// It never prunes unrelated worktree registrations.
func (Commands) RemoveOwnedWorktreeRegistration(ctx context.Context, commonDir, worktreePath string) error {
	worktreesDir := filepath.Join(commonDir, "worktrees")
	entries, err := os.ReadDir(worktreesDir)
	if err != nil {
		return fmt.Errorf("inspect Git worktree registrations in %q: %w", worktreesDir, err)
	}
	want := pathutil.CleanPath(worktreePath, pathutil.CanonicalAbs)
	removed := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		adminDir := filepath.Join(worktreesDir, entry.Name())
		matched, err := worktreeAdminMatchesPath(adminDir, want)
		if err != nil || !matched {
			continue
		}
		if _, err := os.Lstat(filepath.Join(adminDir, "locked")); err == nil {
			return fmt.Errorf("task worktree %q is locked; refusing to remove its Git registration", worktreePath)
		}
		if err := os.RemoveAll(adminDir); err != nil {
			return fmt.Errorf("remove stale Git worktree registration %q: %w", adminDir, err)
		}
		logMutation(ctx, commonDir, "remove_registration", "stale worktree registration removed", slog.String("worktree", worktreePath))
		removed++
	}
	if removed == 0 {
		return fmt.Errorf("could not locate Git administrative registration for worktree %q", worktreePath)
	}
	return nil
}

func worktreeAdminMatchesPath(adminDir, wantPath string) (bool, error) {
	raw, err := os.ReadFile(filepath.Join(adminDir, "gitdir"))
	if err != nil {
		return false, err
	}
	gitdir := strings.TrimSpace(string(raw))
	if gitdir == "" {
		return false, nil
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(adminDir, gitdir)
	}
	if filepath.Base(gitdir) != ".git" {
		return false, nil
	}
	return pathutil.CleanPath(filepath.Dir(gitdir), pathutil.CanonicalAbs) == wantPath, nil
}
