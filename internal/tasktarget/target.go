package tasktarget

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/pathutil"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskbranch"
	"github.com/hea3ven/orpheus/internal/taskstate"
)

// TargetKind identifies an Orpheus task execution target.
type TargetKind string

const (
	// TargetUnknown means a branch/worktree pair does not match a supported target.
	TargetUnknown TargetKind = ""

	// TargetWorktreeTeam means work runs in Orpheus' deterministic task worktree and becomes PR-ready.
	TargetWorktreeTeam TargetKind = "worktree"

	// TargetRepoRootTeam means work runs in the registered repo root on a task branch and becomes PR-ready.
	TargetRepoRootTeam TargetKind = "repo-root"

	// TargetMainSolo means work runs in the registered repo root and becomes local-review-ready.
	TargetMainSolo TargetKind = "main"
)

// DisplayName returns the agent/operator-facing target name.
func (k TargetKind) DisplayName() string {
	switch k {
	case TargetWorktreeTeam:
		return "worktree/team"
	case TargetRepoRootTeam:
		return "repo-root/team"
	case TargetMainSolo:
		return "main/solo"
	default:
		return string(k)
	}
}

// Target describes a concrete branch/worktree pair for a supported execution target.
type Target struct {
	Kind     TargetKind
	Branch   string
	Worktree string
}

// ExpectedTargets describes the supported execution targets for one task.
type ExpectedTargets struct {
	MainSolo     Target
	WorktreeTeam Target
	RepoRootTeam Target
	paths        state.Paths
}

// ExpectedTargetsForTask returns compatibility targets for a task. New
// workflows should call ExpectedTargetsForTaskItem to render the configured
// template, or ExpectedTargetsForTaskBranch when replaying recorded targets.
func ExpectedTargetsForTask(repo task.Repository, taskID string, paths state.Paths) (ExpectedTargets, error) {
	return ExpectedTargetsForTaskBranch(repo, taskID, "", paths)
}

// ExpectedTargetsForLegacyMainSolo returns the sole target supported by an
// older main/solo task state that predates work-directory selection.
func ExpectedTargetsForLegacyMainSolo(repo task.Repository) (ExpectedTargets, error) {
	repoTarget, err := gitmeta.ExpectedRepoRoot(gitmeta.RepoRootOptions{
		RepoID:        repo.ID,
		RepoName:      repo.Name,
		RepoPath:      repo.Path,
		DefaultBranch: repo.DefaultBranch,
	})
	if err != nil {
		return ExpectedTargets{}, fmt.Errorf("resolve registered repo-root target: %w", err)
	}
	return ExpectedTargets{MainSolo: Target{
		Kind:     TargetMainSolo,
		Branch:   repoTarget.Branch,
		Worktree: pathutil.CleanPath(repoTarget.WorktreePath, pathutil.CanonicalAbs),
	}}, nil
}

// ExpectedTargetsForTaskItem renders the effective repository branch template
// using task data before building strict execution targets.
func ExpectedTargetsForTaskItem(repo task.Repository, taskItem task.Task, paths state.Paths) (ExpectedTargets, error) {
	branch, err := taskbranch.Render(repo.BranchTemplate, taskbranch.Values{
		TaskID:      taskItem.ID,
		ExternalRef: taskItem.ExternalRef,
		TaskTitle:   taskItem.Title,
	})
	if err != nil {
		return ExpectedTargets{}, err
	}
	if branch == strings.TrimSpace(repo.DefaultBranch) {
		return ExpectedTargets{}, fmt.Errorf("rendered task branch %q matches registered default branch", branch)
	}
	return ExpectedTargetsForTaskBranch(repo, taskItem.ID, branch, paths)
}

// ExpectedTargetsForTaskOrRecordedBranch uses a prepared non-default
// branch from local Git facts or backend task metadata when present. Otherwise
// it renders the current configured template for a new task branch.
func ExpectedTargetsForTaskOrRecordedBranch(repo task.Repository, taskItem task.Task, recordedBranch string, paths state.Paths) (ExpectedTargets, error) {
	metadata := taskItem.OrpheusMetadata()
	for _, candidate := range []string{recordedBranch, metadata.Branch} {
		if branch := strings.TrimSpace(candidate); branch != "" && branch != strings.TrimSpace(repo.DefaultBranch) {
			return ExpectedTargetsForTaskBranch(repo, taskItem.ID, branch, paths)
		}
	}
	return ExpectedTargetsForTaskItem(repo, taskItem, paths)
}

// ExpectedTargetsForTaskBranch uses a recorded task branch when one exists.
// An empty branch preserves the historical orpheus/<task-id> convention.
func ExpectedTargetsForTaskBranch(repo task.Repository, taskID string, branch string, paths state.Paths) (ExpectedTargets, error) {
	branch = strings.TrimSpace(branch)
	if branch != "" {
		if err := taskbranch.ValidateBranch(branch); err != nil {
			return ExpectedTargets{}, fmt.Errorf("validate task branch: %w", err)
		}
	}

	repoTarget, err := gitmeta.ExpectedRepoRoot(gitmeta.RepoRootOptions{
		Paths:         paths,
		RepoID:        repo.ID,
		RepoName:      repo.Name,
		RepoPath:      repo.Path,
		DefaultBranch: repo.DefaultBranch,
	})
	if err != nil {
		return ExpectedTargets{}, fmt.Errorf("resolve registered repo-root target: %w", err)
	}
	worktreeTarget, err := gitmeta.ExpectedTaskWorktree(gitmeta.TaskWorktreeOptions{
		RepoID:        repo.ID,
		RepoName:      repo.Name,
		RepoPath:      repo.Path,
		DefaultBranch: repo.DefaultBranch,
		TaskID:        taskID,
		Branch:        branch,
		Paths:         paths,
	})
	if err != nil {
		return ExpectedTargets{}, fmt.Errorf("resolve deterministic task worktree target: %w", err)
	}
	repoRootTaskTarget, err := gitmeta.ExpectedRepoRootTaskBranch(gitmeta.TaskWorktreeOptions{
		RepoID:        repo.ID,
		RepoName:      repo.Name,
		RepoPath:      repo.Path,
		DefaultBranch: repo.DefaultBranch,
		TaskID:        taskID,
		Branch:        branch,
		Paths:         paths,
	})
	if err != nil {
		return ExpectedTargets{}, fmt.Errorf("resolve repo-root task branch target: %w", err)
	}

	return ExpectedTargets{
		paths: paths,
		MainSolo: Target{
			Kind:     TargetMainSolo,
			Branch:   repoTarget.Branch,
			Worktree: pathutil.CleanPath(repoTarget.WorktreePath, paths.CanonicalPath),
		},
		WorktreeTeam: Target{
			Kind:     TargetWorktreeTeam,
			Branch:   worktreeTarget.Branch,
			Worktree: pathutil.CleanPath(worktreeTarget.WorktreePath, paths.CanonicalPath),
		},
		RepoRootTeam: Target{
			Kind:     TargetRepoRootTeam,
			Branch:   repoRootTaskTarget.Branch,
			Worktree: pathutil.CleanPath(repoRootTaskTarget.WorktreePath, paths.CanonicalPath),
		},
	}, nil
}

// ClassifyMetadataTarget matches Orpheus task metadata against exact expected execution targets.
func ClassifyMetadataTarget(metadata task.OrpheusMetadata, targets ExpectedTargets) (Target, error) {
	targets = cleanExpectedTargets(targets)
	if !metadata.HasBranch || strings.TrimSpace(metadata.Branch) == "" {
		return Target{}, fmt.Errorf("%s is missing", task.MetadataBranch)
	}
	if !metadata.HasWorktree || strings.TrimSpace(metadata.Worktree) == "" {
		return Target{}, fmt.Errorf("%s is missing", task.MetadataWorktree)
	}

	metadataWorktree, err := cleanAbsPath(targets.paths, task.MetadataWorktree, metadata.Worktree)
	if err != nil {
		return Target{}, err
	}
	metadataBranch := strings.TrimSpace(metadata.Branch)

	matchesMain := metadataBranch == targets.MainSolo.Branch && metadataWorktree == targets.MainSolo.Worktree
	matchesWorktree := metadataBranch == targets.WorktreeTeam.Branch &&
		metadataWorktree == targets.WorktreeTeam.Worktree
	matchesRepoRootTeam := metadataBranch == targets.RepoRootTeam.Branch &&
		metadataWorktree == targets.RepoRootTeam.Worktree
	matchCount := 0
	for _, matches := range []bool{matchesMain, matchesWorktree, matchesRepoRootTeam} {
		if matches {
			matchCount++
		}
	}
	switch {
	case matchCount > 1:
		return Target{}, fmt.Errorf(
			"%s and %s match multiple supported execution targets",
			task.MetadataBranch,
			task.MetadataWorktree,
		)
	case matchesMain:
		return targets.MainSolo, nil
	case matchesWorktree:
		return targets.WorktreeTeam, nil
	case matchesRepoRootTeam:
		return targets.RepoRootTeam, nil
	default:
		return Target{}, fmt.Errorf(
			"%s=%q and %s=%q do not match repo-root default target (%s=%q, %s=%q), worktree target (%s=%q, %s=%q), or repo-root task branch target (%s=%q, %s=%q)",
			task.MetadataBranch,
			metadata.Branch,
			task.MetadataWorktree,
			metadata.Worktree,
			task.MetadataBranch,
			targets.MainSolo.Branch,
			task.MetadataWorktree,
			targets.MainSolo.Worktree,
			task.MetadataBranch,
			targets.WorktreeTeam.Branch,
			task.MetadataWorktree,
			targets.WorktreeTeam.Worktree,
			task.MetadataBranch,
			targets.RepoRootTeam.Branch,
			task.MetadataWorktree,
			targets.RepoRootTeam.Worktree,
		)
	}
}

// ClassifyRunTarget classifies a branch/worktree pair using repository-level target rules.
func ClassifyRunTarget(paths state.Paths, repo task.Repository, branch string, worktree string) TargetKind {
	defaultBranch := strings.TrimSpace(repo.DefaultBranch)
	repoRoot := pathutil.CleanPath(repo.Path, paths.CanonicalPath)
	branch = strings.TrimSpace(branch)
	worktree = pathutil.CleanPath(worktree, paths.CanonicalPath)

	if branch == "" || worktree == "" || defaultBranch == "" || repoRoot == "" {
		return TargetUnknown
	}
	if branch == defaultBranch && worktree == repoRoot {
		return TargetMainSolo
	}
	if branch != defaultBranch && worktree == repoRoot {
		return TargetRepoRootTeam
	}
	if branch != defaultBranch && worktree != repoRoot {
		return TargetWorktreeTeam
	}
	return TargetUnknown
}

// ClassifyGitFacts matches current taskstate Git facts against exact expected execution targets.
func ClassifyGitFacts(taskTarget taskstate.GitFacts, targets ExpectedTargets) (Target, error) {
	targets = cleanExpectedTargets(targets)
	branch := strings.TrimSpace(taskTarget.Branch)
	if branch == "" {
		return Target{}, errors.New("taskstate target branch is missing")
	}
	worktree, err := cleanAbsPath(targets.paths, "taskstate target worktree", taskTarget.Worktree)
	if err != nil {
		return Target{}, err
	}

	switch {
	case branch == targets.MainSolo.Branch && worktree == targets.MainSolo.Worktree:
		return targets.MainSolo, nil
	case branch == targets.WorktreeTeam.Branch && worktree == targets.WorktreeTeam.Worktree:
		return targets.WorktreeTeam, nil
	case branch == targets.RepoRootTeam.Branch && worktree == targets.RepoRootTeam.Worktree:
		return targets.RepoRootTeam, nil
	default:
		return Target{}, fmt.Errorf(
			"taskstate target branch/worktree %q/%q does not match an expected workflow target",
			taskTarget.Branch,
			taskTarget.Worktree,
		)
	}
}

func cleanExpectedTargets(targets ExpectedTargets) ExpectedTargets {
	targets.MainSolo.Worktree = pathutil.CleanPath(targets.MainSolo.Worktree, targets.paths.CanonicalPath)
	targets.WorktreeTeam.Worktree = pathutil.CleanPath(targets.WorktreeTeam.Worktree, targets.paths.CanonicalPath)
	targets.RepoRootTeam.Worktree = pathutil.CleanPath(targets.RepoRootTeam.Worktree, targets.paths.CanonicalPath)
	return targets
}

func cleanAbsPath(paths state.Paths, label string, path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("%s is required", label)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s must be absolute, got %q", label, path)
	}
	canonicalPath, err := paths.CanonicalPath(path)
	if err != nil {
		return "", fmt.Errorf("normalize %s %q: %w", label, path, err)
	}
	return canonicalPath, nil
}
