package implementation_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOutputCaptureRefusesUnsafeOrStaleEffortsBeforeGitOrPersistence(t *testing.T) {
	for _, scenario := range []string{"running with handoff", "failed process", "interrupted process", "no handoff", "handoff after exit", "wrong workflow", "wrong task", "wrong phase", "review step callback"} {
		t.Run(scenario, func(t *testing.T) {
			snapshot := outputCaptureSnapshot()
			phase := snapshot.Workflows[0].Phases[1].(*work.ImplementationPhase)
			ref := work.AttemptRef{RepositoryID: "repo", TaskID: "task", Phase: 1}
			switch scenario {
			case "running with handoff":
				phase.Execution.Process = &work.RunningProcess{}
			case "failed process":
				phase.Execution.Process.(*work.ExitedProcess).Code = captureNumber(1)
			case "interrupted process":
				phase.Execution.Process = &work.InterruptedProcess{At: captureTime(3), Reason: "supervision lost"}
			case "no handoff":
				phase.Completion = nil
			case "handoff after exit":
				phase.Completion.CompletedAt = captureTime(4)
			case "wrong workflow":
				ref.Workflow = 1
			case "wrong task":
				ref.TaskID = "another task"
			case "wrong phase":
				ref.Phase = 0
			case "review step callback":
				ref.Step = captureNumber(0)
			}
			writes, gitEffects := 0, 0
			store := outputCaptureStore{load: func(string, string) (work.State, error) { return snapshot, nil }, save: func(work.State, work.StateVersion) (work.StateVersion, error) { writes++; return 0, nil }}
			git := &outputCaptureGit{captures: &gitEffects}
			service := implementation.Service{Paths: outputCapturePaths(t), Store: store, Git: git}

			result, err := service.Capture(context.Background(), ref)

			require.Error(t, err)
			assert.Empty(t, result.Commit)
			assert.Zero(t, writes)
			assert.Zero(t, gitEffects)
			assert.Nil(t, phase.Output)
			assert.Equal(t, work.StateVersion(1), snapshot.Version)
		})
	}
}

func TestOutputCaptureRetainsGitRecoveryAndOwnHandoffsWithoutPublication(t *testing.T) {
	saveFailure := errors.New("atomic save unavailable")
	gitFailure := errors.New("hook failure")
	verifyFailure := errors.New("owned retention ref differs from output")
	ref := work.AttemptRef{RepositoryID: "repo", TaskID: "task", Phase: 1}
	var recorded *work.CodeOutput
	version, captures, verifications, commits := work.StateVersion(1), 0, 0, 0
	repair, persistedRepair := false, false
	store := outputCaptureStore{
		load: func(string, string) (work.State, error) {
			snapshot := outputCaptureSnapshot()
			snapshot.Version = version
			if recorded != nil {
				captured := *recorded
				snapshot.Workflows[0].Phases[1].(*work.ImplementationPhase).Output = &captured
			}
			if repair {
				p := *snapshot.Workflows[0].Phases[1].(*work.ImplementationPhase)
				p.Input, p.Output = &work.OutputRef{Phase: 1}, nil
				completion := *p.Completion
				completion.CommitSubject, completion.CommitBody = "fix: unchanged assessment", "Repair rationale"
				completion.CompletedAt = captureTime(5)
				p.Completion = &completion
				p.Execution.StartedAt = captureTime(4)
				p.Execution.Process = &work.ExitedProcess{At: captureTime(6), Code: captureNumber(0)}
				if persistedRepair {
					p.Output = &work.ReusedOutput{Input: *p.Input}
				}
				snapshot.Workflows[0].Phases = append(snapshot.Workflows[0].Phases, &p)
			}
			return snapshot, nil
		},
		save: func(snapshot work.State, basis work.StateVersion) (work.StateVersion, error) {
			require.Equal(t, version, basis)
			require.NoError(t, snapshot.Validate())
			if saveFailure != nil {
				return 0, saveFailure
			}
			if repair {
				require.Equal(t, &work.ReusedOutput{Input: work.OutputRef{Phase: 1}}, snapshot.Workflows[0].Phases[2].(*work.ImplementationPhase).Output)
				persistedRepair = true
			} else {
				captured := *snapshot.Workflows[0].Phases[1].(*work.ImplementationPhase).Output.(*work.CodeOutput)
				recorded = &captured
			}
			version++
			return version, nil
		},
	}
	git := &outputCaptureGit{t: t, head: baseCommit, refs: map[string]string{}, captures: &captures, verifications: &verifications, commits: &commits, gitFailure: &gitFailure, verifyFailure: &verifyFailure}
	service := implementation.Service{Paths: outputCapturePaths(t), Store: store, Git: git}
	_, err := service.Capture(context.Background(), ref)
	require.ErrorIs(t, err, gitFailure)
	assert.Nil(t, recorded)
	assert.Zero(t, verifications)
	gitFailure = nil
	_, err = service.Capture(context.Background(), ref)
	require.ErrorIs(t, err, verifyFailure)
	assert.Nil(t, recorded)
	verifyFailure = nil
	_, err = service.Capture(context.Background(), ref)
	require.ErrorIs(t, err, saveFailure)
	assert.ErrorContains(t, err, "retained Git output could not be saved")
	assert.Nil(t, recorded)
	unchanged, err := store.Load("repo", "task")
	require.NoError(t, err)
	assert.Nil(t, unchanged.Workflows[0].Phases[1].(*work.ImplementationPhase).Output)
	saveFailure = nil
	result, err := service.Capture(context.Background(), ref)
	require.NoError(t, err)
	assert.Equal(t, work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: testutil.OutputCommit, Tree: testutil.OutputTree}, RetainedRef: "refs/orpheus/revisions/7265706f/7461736b/0/1/output"}, result)
	assert.Equal(t, 1, commits, "a save failure leaves the same recoverable Git output")
	assert.Equal(t, work.StateVersion(2), version)
	captureCount := captures
	_, err = service.Capture(context.Background(), ref)
	require.NoError(t, err)
	assert.Equal(t, captureCount, captures, "already recorded output verifies retention only, not recaptured")
	assert.Equal(t, work.StateVersion(2), version, "a read-only retry must not save another version")

	repair, ref.Phase = true, 2
	_, err = service.Capture(context.Background(), ref)
	require.NoError(t, err)
	snapshot, err := store.Load("repo", "task")
	require.NoError(t, err)
	assert.Equal(t, "feat: original intent", snapshot.Workflows[0].FeatureCompletion().CommitSubject)
	assert.Equal(t, "fix: unchanged assessment", snapshot.Workflows[0].Phases[2].(*work.ImplementationPhase).Completion.CommitSubject)
	latest, ok := snapshot.Workflows[0].LatestOutput()
	require.True(t, ok)
	assert.Equal(t, work.OutputRef{Phase: 2}, latest)
	assert.Equal(t, work.StateVersion(3), version)
	assert.Equal(t, 1, commits)
	assert.Equal(t, testutil.OutputCommit, git.refs["refs/orpheus/revisions/7265706f/7461736b/0/2/input"])
	require.Len(t, snapshot.Workflows[0].Phases, 3, "capture/reuse must not invent review approval, consent, delivery or finalization")
}

type outputCaptureStore struct {
	load func(string, string) (work.State, error)
	save func(work.State, work.StateVersion) (work.StateVersion, error)
}

func (s outputCaptureStore) Load(repo, task string) (work.State, error) { return s.load(repo, task) }
func (s outputCaptureStore) Save(value work.State, version work.StateVersion) (work.StateVersion, error) {
	return s.save(value, version)
}

const baseCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type outputCaptureGit struct {
	t                                *testing.T
	refs                             map[string]string
	head, action                     string
	captures, verifications, commits *int
	gitFailure, verifyFailure        *error
}

func (g *outputCaptureGit) CheckRefFormat(context.Context, string, string) error {
	*g.captures++
	return nil
}

func (g *outputCaptureGit) WorktreeRoot(_ context.Context, dir string) (string, error) {
	assert.Equal(g.t, "/fixture/work", dir)
	return dir, nil
}

func (g *outputCaptureGit) DirectRef(_ context.Context, dir, ref string) (string, error) {
	if g.refs[ref] != "" && strings.HasSuffix(ref, "/output") {
		*g.verifications++
		return g.refs[ref], *g.verifyFailure
	}
	return g.refs[ref], nil
}

func (g *outputCaptureGit) CreateRef(_ context.Context, _, ref, commit string) error {
	g.refs[ref] = commit
	return nil
}

func (g *outputCaptureGit) CommitTree(_ context.Context, _, commit string) (string, error) {
	if commit == baseCommit {
		return strings.Repeat("c", 40), nil
	}
	return testutil.OutputTree, nil
}

func (g *outputCaptureGit) CheckoutIdentity(context.Context, string) (gitmeta.CheckoutIdentity, error) {
	return gitmeta.CheckoutIdentity{Commit: g.head, Ref: "refs/heads/task-branch"}, nil
}

func (g *outputCaptureGit) CheckNoOperation(context.Context, string) error { return nil }
func (g *outputCaptureGit) StageAll(context.Context, string) error         { return nil }
func (g *outputCaptureGit) IndexTree(context.Context, string) (string, error) {
	return testutil.OutputTree, nil
}

func (g *outputCaptureGit) CommitIndex(_ context.Context, dir string, _ gitmeta.CheckoutIdentity, message, action string) (string, error) {
	assert.Equal(g.t, "feat: original intent\n\nFeature rationale", message)
	if *g.gitFailure != nil {
		return "", *g.gitFailure
	}
	*g.commits++
	g.head, g.action = testutil.OutputCommit, action
	return g.head, nil
}

func (g *outputCaptureGit) CommitParents(context.Context, string, string) ([]string, error) {
	return []string{baseCommit}, nil
}

func (g *outputCaptureGit) LatestReflogEntry(context.Context, string, string) (gitmeta.ReflogEntry, error) {
	return gitmeta.ReflogEntry{Commit: g.head, Action: g.action}, nil
}

func captureTime(minute int) time.Time { return time.Date(2026, 1, 1, 0, minute, 0, 0, time.UTC) }
func captureNumber(n int) *int         { return &n }

func outputCaptureSnapshot() work.State {
	preparedAt := captureTime(0)
	return work.State{RepositoryID: "repo", TaskID: "task", Version: 1, Workflows: []work.Workflow{{Phases: []work.Phase{
		&work.PreparationPhase{Context: &work.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/checkpoint/task", Baseline: work.CodeIdentity{Commit: baseCommit, Tree: "TB"}}, EstablishedAt: &preparedAt},
		&work.ImplementationPhase{Execution: work.AgentExecution{Profile: "implementer", Command: "pi", StartedAt: captureTime(1), Process: &work.ExitedProcess{At: captureTime(3), Code: captureNumber(0)}}, Completion: &work.Completion{CommitSubject: "feat: original intent", CommitBody: "Feature rationale", TechnicalExplanation: "Implementation notes", CompletedAt: captureTime(2)}},
	}}}}
}

func outputCapturePaths(t *testing.T) state.Paths {
	t.Helper()
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	return paths
}
