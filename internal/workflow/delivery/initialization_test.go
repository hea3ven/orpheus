package delivery_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Admission is separate from the complete publication journey: it must refuse
// a blocked or replaced review before observing inputs or saving a new phase.
func TestPublicationInitializationRequiresItsPassedReviewAndReservesSelectionBeforeAutomaticDelivery(t *testing.T) {
	current, err := testutil.DeliveredPRWork("repo", "op-1", "/fixture/task", "orpheus/op-1", "https://example.test/pr/1")
	require.NoError(t, err)
	current.Workflows[0].Phases = current.Workflows[0].Phases[:3]
	testutil.UseNativeOutput(&current)
	current.Version = 8
	reviewOwner := work.AttemptRef{RepositoryID: "repo", TaskID: "op-1", Phase: 2}
	paths, err := state.NewPaths(filepath.Join(testutil.CanonicalTempDir(t), "config"), filepath.Join(testutil.CanonicalTempDir(t), "data"))
	require.NoError(t, err)
	original, err := workstate.Encode(current)
	require.NoError(t, err)
	store := &initializationStore{data: original}
	runner := phaseexec.Runner{Paths: paths, Store: store, RepositoryID: "repo", TaskID: "op-1"}
	boundary := &initializationGit{checkout: testutil.RetainedCheckout{Branch: "orpheus/op-1"}}
	service := &delivery.Service{Task: task.Task{ID: "op-1", Status: task.StatusInProgress, Metadata: task.Metadata{task.MetadataBranch: "orpheus/op-1", task.MetadataWorktree: "/fixture/task"}}, Paths: paths, Git: boundary, Source: task.RepositorySource{Repository: task.Repository{ID: "repo", DefaultBranch: "main"}}}

	foreign := reviewOwner
	foreign.Workflow = 1
	service.StartAfter(foreign)
	current, err = runner.Execute(context.Background(), current, publicationReservation(t, service, current))
	require.ErrorIs(t, err, phaseexec.ErrStaleInput)
	assert.Zero(t, boundary.observed)
	assert.Equal(t, original, store.data)

	blocked, err := workstate.Decode(original)
	require.NoError(t, err)
	agentStep := blocked.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[0].(*work.AgentReviewStep)
	agentStep.Report = &work.ReviewReport{Findings: []work.Finding{{Classification: work.FindingBlocking, Title: "Unresolved issue", Description: "Requires repair", Dispositions: []work.FindingDisposition{&work.RepairRequired{At: agentStep.Execution.StartedAt}}}}}
	service.StartAfter(reviewOwner)
	_, err = runner.Execute(context.Background(), blocked, publicationReservation(t, service, blocked))
	require.ErrorContains(t, err, "complete passed review")
	assert.Zero(t, boundary.observed)
	assert.Equal(t, original, store.data)

	failedSave := errors.New("initial publication receipt unavailable")
	store.failure = failedSave
	returned, err := runner.Execute(context.Background(), current, publicationReservation(t, service, current))
	require.ErrorIs(t, err, failedSave)
	previous, err := workstate.Decode(original)
	require.NoError(t, err)
	assert.Equal(t, work.State{}, returned, "uncommitted phase cannot become the next selection")
	assert.Equal(t, original, store.data)

	store.failure = nil
	current, err = runner.Load(t.Context())
	require.NoError(t, err)
	reads := store.reads
	committed, err := runner.Execute(t.Context(), current, publicationReservation(t, service, current))
	require.NoError(t, err)
	require.Equal(t, work.StateVersion(9), committed.Version)
	assert.Equal(t, previous.Workflows[0].Phases, committed.Workflows[0].Phases[:3], "initialization leaves review and implementation history unchanged")
	p := committed.Workflows[0].Phases[3].(*work.PublicationPhase)
	assert.Equal(t, work.ReviewRef{Phase: 2}, p.Review)
	assert.IsType(t, &work.PullRequestTarget{}, p.Target)
	assert.Nil(t, p.Consent)
	assert.Nil(t, p.Delivery)
	assert.Equal(t, testutil.OutputCommit, p.Input.Code.Commit)
	assert.Equal(t, "main", p.Destination.Branch)
	assert.Equal(t, "destination", p.Destination.Commit)
	selected, err := service.Next(t.Context(), committed)
	require.NoError(t, err)
	_, ok := selected.Operation()
	require.True(t, ok, "delivery advances without an input request")
	assert.Equal(t, reads, store.reads, "a successful operation uses the saved state directly for the next selection")
}

func publicationReservation(t *testing.T, phase *delivery.Service, current work.State) phaseexec.Operation {
	t.Helper()
	selected, err := phase.Next(t.Context(), current)
	require.NoError(t, err)
	op, ok := selected.Operation()
	require.True(t, ok)
	return op
}

type initializationGit struct {
	delivery.Git
	observed int
	checkout testutil.RetainedCheckout
}

func (g *initializationGit) DirectRef(ctx context.Context, dir, ref string) (string, error) {
	g.observed++
	return g.checkout.DirectRef(ctx, dir, ref)
}

func (g *initializationGit) WorktreeRoot(_ context.Context, dir string) (string, error) {
	return dir, nil
}

func (g *initializationGit) CheckoutIdentity(ctx context.Context, dir string) (gitmeta.CheckoutIdentity, error) {
	return g.checkout.CheckoutIdentity(ctx, dir)
}

func (g *initializationGit) HasWorkingTreeChanges(context.Context, string) (bool, error) {
	return false, nil
}

func (g *initializationGit) CommitTree(context.Context, string, string) (string, error) {
	return testutil.OutputTree, nil
}

func (g *initializationGit) ObserveRemoteBranch(context.Context, string, string) (string, error) {
	return "destination", nil
}

type initializationStore struct {
	data    []byte
	failure error
	reads   int
}

func (s *initializationStore) Load(string, string) (work.State, error) {
	s.reads++
	return workstate.Decode(s.data)
}

func (s *initializationStore) Save(proposed work.State, expected work.StateVersion) (work.StateVersion, error) {
	if s.failure != nil {
		return 0, s.failure
	}
	previous, err := workstate.Decode(s.data)
	if err != nil {
		return 0, err
	}
	if previous.Version != expected || proposed.Version != expected {
		return 0, errors.New("wrong saved-state version")
	}
	if err := proposed.ValidateSuccessor(&previous); err != nil {
		return 0, err
	}
	proposed.Version++
	s.data, err = workstate.Encode(proposed)
	return proposed.Version, err
}
