//go:build integration

package git_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractHasStagedChangesDistinguishesChangesFromGitFailure(t *testing.T) {
	repoPath := newGitRepo(t)
	trackedPath := filepath.Join(repoPath, "tracked.txt")
	commitTrackedFile(t, repoPath, "tracked.txt", "base\n")

	got, err := (gitmeta.Commands{}).HasStagedChanges(context.Background(), repoPath)
	if err != nil {
		t.Fatalf("has staged changes before edit: %v", err)
	}
	if got {
		t.Fatal("has staged changes before edit = true, want false")
	}

	if err := os.WriteFile(trackedPath, []byte("changed\n"), 0o644); err != nil {
		t.Fatalf("change tracked file: %v", err)
	}
	runGit(t, repoPath, "add", "tracked.txt")

	got, err = (gitmeta.Commands{}).HasStagedChanges(context.Background(), repoPath)
	if err != nil {
		t.Fatalf("has staged changes after edit: %v", err)
	}
	if !got {
		t.Fatal("has staged changes after edit = false, want true")
	}

	got, err = (gitmeta.Commands{}).HasStagedChanges(context.Background(), testutil.CanonicalTempDir(t))
	if err == nil {
		t.Fatal("has staged changes outside repository succeeded, want error")
	}
	if got {
		t.Fatal("has staged changes outside repository = true, want false")
	}
	if !strings.Contains(err.Error(), "inspect staged changes: git diff --cached --quiet") {
		t.Fatalf("error = %v, want staged inspection context", err)
	}
}

func TestIntegrationAdapterContractCandidateGitOperationsInspectChangesAndCleanOnlyUntracked(t *testing.T) {
	repoPath := newGitRepo(t)
	trackedPath := filepath.Join(repoPath, "tracked.txt")
	commitTrackedFile(t, repoPath, "tracked.txt", "base\n")

	if err := os.WriteFile(trackedPath, []byte("changed\n"), 0o644); err != nil {
		t.Fatalf("change tracked file: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(repoPath, "nested"), 0o755); err != nil {
		t.Fatalf("create nested dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoPath, "nested", "new.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatalf("write untracked file: %v", err)
	}

	status, err := (gitmeta.Commands{}).Status(context.Background(), repoPath)
	if err != nil {
		t.Fatalf("candidate status: %v", err)
	}
	if !strings.Contains(string(status), " M tracked.txt\x00") ||
		!strings.Contains(string(status), "?? nested/\x00") {
		t.Fatalf("candidate status = %q, want tracked entry and untracked directory", status)
	}

	untracked, err := (gitmeta.Commands{}).UntrackedFiles(context.Background(), repoPath)
	if err != nil {
		t.Fatalf("untracked files: %v", err)
	}
	if len(untracked) != 1 || untracked[0] != "nested/new.txt" {
		t.Fatalf("untracked files = %#v, want nested/new.txt", untracked)
	}

	if err := (gitmeta.Commands{}).CleanUntrackedFiles(context.Background(), repoPath); err != nil {
		t.Fatalf("clean untracked files: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoPath, "nested", "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("cleaned untracked path stat = %v, want absent", err)
	}
	tracked, err := os.ReadFile(trackedPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(tracked) != "changed\n" {
		t.Fatalf("tracked bytes = %q, want preserved change", tracked)
	}
	if got := strings.TrimSpace(runGit(t, repoPath, "status", "--short")); got != "M tracked.txt" {
		t.Fatalf("status after clean = %q, want tracked modification", got)
	}
}

func TestIntegrationAdapterContractDiffFilesAndCommitSubjectReadCommittedRanges(t *testing.T) {
	repoPath := newGitRepo(t)
	ctx := context.Background()
	commitTrackedFile(t, repoPath, "tracked.txt", "before\n")
	commitTrackedFile(t, repoPath, "rename-src.txt", "same line 1\nsame line 2\nsame line 3\n")
	baseline := strings.TrimSpace(runGit(t, repoPath, "rev-parse", "HEAD"))
	commitTrackedFile(t, repoPath, "tracked.txt", "after\n")
	commitTrackedFile(t, repoPath, "original.txt", "one\ntwo\n")

	// Rename an existing file so --no-renames must emit separate delete and add entries.
	runGit(t, repoPath, "mv", "rename-src.txt", "rename-dst.txt")
	// Add a binary file and a path with spaces/quotes that Git C-quotes without -z.
	require.NoError(t, os.WriteFile(filepath.Join(repoPath, "blob.bin"), []byte{0x00, 0x01, 0x02, 0xff}, 0o644))
	specialDir := filepath.Join(repoPath, "dir with spaces")
	require.NoError(t, os.MkdirAll(specialDir, 0o755))
	specialPath := `dir with spaces/[file] "quoted".txt`
	require.NoError(t, os.WriteFile(filepath.Join(repoPath, specialPath), []byte("quoted\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repoPath, "repair.txt"), []byte("repair\n"), 0o644))
	runGit(t, repoPath, "add", "blob.bin", specialPath, "repair.txt")
	runGit(t, repoPath,
		"-c", "user.name=Orpheus Test",
		"-c", "user.email=orpheus@example.com",
		"commit", "-m", "feat: retain literal paths\n\nBody paragraph must not appear in CommitSubject.",
	)
	revision := strings.TrimSpace(runGit(t, repoPath, "rev-parse", "HEAD"))

	subject, err := (gitmeta.Commands{}).CommitSubject(ctx, repoPath, revision)
	require.NoError(t, err)
	assert.Equal(t, "feat: retain literal paths", subject)
	_, err = (gitmeta.Commands{}).CommitSubject(ctx, repoPath, "missing-revision")
	require.Error(t, err)

	status, err := (gitmeta.Commands{}).ShortStatus(ctx, repoPath)
	require.NoError(t, err)
	require.Empty(t, status)

	stat, err := (gitmeta.Commands{}).DiffFiles(ctx, repoPath, baseline, revision)
	require.NoError(t, err)
	assert.Equal(t, []gitmeta.DiffFile{
		{Path: "blob.bin", Binary: true},
		{Path: specialPath, Added: 1},
		{Path: "original.txt", Added: 2},
		{Path: "rename-dst.txt", Added: 3},
		{Path: "rename-src.txt", Deleted: 3},
		{Path: "repair.txt", Added: 1},
		{Path: "tracked.txt", Added: 1, Deleted: 1},
	}, stat)

	commitTrackedFile(t, repoPath, "later.txt", "not reviewed\n")
	require.NoError(t, os.WriteFile(filepath.Join(repoPath, "original.txt"), []byte("staged outside scope\n"), 0o644))
	runGit(t, repoPath, "add", "original.txt")
	require.NoError(t, os.WriteFile(filepath.Join(repoPath, "repair.txt"), []byte("unstaged outside scope\n"), 0o644))
	beforeStatus := runGit(t, repoPath, "status", "--short")

	retainedStat, err := (gitmeta.Commands{}).DiffFiles(ctx, repoPath, baseline, revision)
	require.NoError(t, err)
	assert.Equal(t, stat, retainedStat)
	unchanged, err := (gitmeta.Commands{}).DiffFiles(ctx, repoPath, baseline, baseline)
	require.NoError(t, err)
	assert.Empty(t, unchanged)
	_, err = (gitmeta.Commands{}).DiffFiles(ctx, repoPath, "", revision)
	require.ErrorContains(t, err, "git diff requires both commits")
	_, err = (gitmeta.Commands{}).DiffFiles(ctx, repoPath, baseline, "")
	require.ErrorContains(t, err, "git diff requires both commits")
	_, err = (gitmeta.Commands{}).DiffFiles(ctx, repoPath, baseline, "missing-revision")
	require.ErrorContains(t, err, "git diff --numstat")
	assert.Equal(t, beforeStatus, runGit(t, repoPath, "status", "--short"))
	assert.Equal(t, "staged outside scope\n", runGit(t, repoPath, "show", ":original.txt"))
	contents, err := os.ReadFile(filepath.Join(repoPath, "repair.txt"))
	require.NoError(t, err)
	assert.Equal(t, "unstaged outside scope\n", string(contents))
}

func commitTrackedFile(t *testing.T, repoPath string, name string, contents string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(repoPath, name), []byte(contents), 0o644); err != nil {
		t.Fatalf("write tracked file: %v", err)
	}
	runGit(t, repoPath, "add", name)
	runGit(t, repoPath,
		"-c", "user.name=Orpheus Test",
		"-c", "user.email=orpheus@example.com",
		"commit", "-m", "add tracked",
	)
}
