package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInteractionResponsesPreservePendingWorkUntilAnExactLegalDecision(t *testing.T) {
	const interactionLimit = InteractionKind(review.LimitInputKind)
	for _, tc := range []struct {
		name           string
		kind           InteractionKind
		manual         review.ManualDecision
		rejected       review.ManualDecision
		route          work.LimitRoute
		rejectedRoute  work.LimitRoute
		wantNext       TaskRunAction
		wantPendingNew InteractionKind
		setup          func(*work.Workflow, *work.ReviewPhase)
	}{
		{name: "manual review", kind: InteractionManualReview, manual: review.ManualApprove, rejected: "continue", wantNext: TaskRunActionPreparePublication},
		{name: "manual handoff", kind: InteractionManualReview, manual: review.ManualApprove, rejected: "continue", wantNext: TaskRunActionPreparePublication, setup: seedCappedInteraction},
		{name: "sign-off after handoff", kind: InteractionManualReview, manual: review.ManualApprove, rejected: "continue", wantNext: TaskRunActionPreparePublication, setup: seedPostHandoffSignOff},
		{name: "kept-check assessment", kind: InteractionManualReview, manual: review.ManualRequestChanges, rejected: review.ManualApprove, wantNext: TaskRunActionTargetedRepair, setup: seedKeptCheckAssessment},
		{name: "failed check", kind: InteractionFindings, wantNext: TaskRunActionPreparePublication},
		{name: "repair limit direct to manual", kind: interactionLimit, route: work.LimitManual, rejectedRoute: work.LimitContinue, wantNext: TaskRunActionResumeReview, wantPendingNew: InteractionManualReview, setup: seedLimitBeforeManual},
		{name: "repair limit skip sender", kind: interactionLimit, route: work.LimitContinue, rejectedRoute: "pause", wantNext: TaskRunActionResumeReview, setup: seedLimitBeforeCheck},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind := tc.kind
			snapshot := interactionSnapshot(t, kind, tc.setup)
			closedView, err := interactionView(task.Task{ID: "op-review", Status: task.StatusClosed}, snapshot)
			require.NoError(t, err)
			assert.Nil(t, closedView.Pending, "closed tasks cannot request workflow decisions")
			assert.Equal(t, TaskRunActionCompleted, closedView.Next.Action)
			controller, store, boundary := interactionController(t, snapshot)
			view, err := controller.Inspect(context.Background(), "op-review")
			require.NoError(t, err)
			require.NotNil(t, view.Pending)
			assert.Equal(t, kind, view.Pending.ID.Kind)
			assert.Equal(t, "/fixture/task", view.Context.Directory)
			assert.Equal(t, testutil.OutputCommit, view.Revision.Code.Commit)
			before, err := store.Load("alpha", "op-review")
			require.NoError(t, err)
			originalID := view.Pending.ID
			view.Context.Directory = "caller mutation"
			preserved, err := store.Load("alpha", "op-review")
			require.NoError(t, err)
			assert.Equal(t, before, preserved)

			for _, change := range []string{"version", "workflow", "phase", "step", "kind"} {
				id := originalID
				switch change {
				case "version":
					id.Version++
				case "workflow":
					id.Owner.Workflow++
				case "phase":
					id.Owner.Phase++
				case "step":
					id.Owner.Step = routeNumber(999)
				case "kind":
					id.Kind = "another decision"
				}
				_, err := controller.Respond(context.Background(), id, PauseResponse{})
				require.ErrorIs(t, err, phaseexec.ErrStaleInput)
			}
			_, err = controller.Respond(context.Background(), originalID, delivery.RestoreAnswer{})
			require.ErrorContains(t, err, "does not match")
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err = controller.Respond(ctx, originalID, PauseResponse{})
			require.ErrorIs(t, err, context.Canceled)
			paused, err := controller.Respond(context.Background(), originalID, PauseResponse{})
			require.NoError(t, err)
			assert.Equal(t, originalID, paused.Pending.ID)
			assert.Empty(t, boundary.Directory, "refused and paused decisions must not inspect or mutate the checkout")
			preserved, err = store.Load("alpha", "op-review")
			require.NoError(t, err)
			assert.Equal(t, before, preserved)

			var response any
			if kind == InteractionManualReview {
				response = assertManualResponseRejected(t, controller, store, boundary, *view.Pending, before, tc.manual, tc.rejected)
			}
			if kind == interactionLimit {
				response = assertLimitRouteResponseRejected(t, controller, store, boundary, *view.Pending, before, tc.route, tc.rejectedRoute)
			}
			if kind == InteractionFindings {
				decisions := []review.FindingDecision{{Ref: view.Pending.Findings[0].Ref, Action: review.DecisionWaive, Reason: "Accepted risk"}, {Ref: view.Pending.Findings[1].Ref, Action: review.DecisionDowngrade}}
				_, err = controller.Respond(context.Background(), originalID, review.FindingsAnswer{Decisions: decisions})
				require.ErrorContains(t, err, "requires a reason")
				preserved, err = store.Load("alpha", "op-review")
				require.NoError(t, err)
				assert.Equal(t, before, preserved, "a bad second answer must not apply the first")
				decisions[1].Reason = "Advisory only"
				response = review.FindingsAnswer{Decisions: decisions}
			}
			if tc.manual != review.ManualRequestChanges {
				// The interaction version cannot detect operator configuration edits
				// made while its prompt was attached. Keep state storage fixed while
				// resolving an empty, isolated configuration at the response boundary.
				originalPaths := controller.Paths
				controller.Paths = newDispatchTestPaths(t)
				_, err = controller.Respond(context.Background(), originalID, response)
				require.ErrorContains(t, err, "recorded pipeline \"quality\"")
				preserved, err = store.Load("alpha", "op-review")
				require.NoError(t, err)
				assert.Equal(t, before, preserved)
				controller.Paths = originalPaths
			}
			{
				boundary.Err = errors.New("revision changed during the decision")
				_, err = controller.Respond(context.Background(), originalID, response)
				require.ErrorIs(t, err, boundary.Err)
				preserved, err = store.Load("alpha", "op-review")
				require.NoError(t, err)
				assert.Equal(t, before, preserved, "a response cannot approve or waive a different checkout")
				boundary.Err = nil
			}
			accepted, err := controller.Respond(context.Background(), originalID, response)
			require.NoError(t, err)
			if tc.wantPendingNew != "" {
				require.NotNil(t, accepted.Pending)
				assert.Equal(t, tc.wantPendingNew, accepted.Pending.ID.Kind)
			} else {
				assert.Nil(t, accepted.Pending)
			}
			assert.Equal(t, tc.wantNext, accepted.Next.Action)
			retained, err := store.Load("alpha", "op-review")
			require.NoError(t, err)
			assert.Equal(t, before.Version+1, retained.Version, "a complete answer is committed once")
			assert.Len(t, retained.Workflows[0].Phases, len(before.Workflows[0].Phases), "responding never advances phases")
			if kind == InteractionManualReview {
				threads := retained.ActiveWorkflow().Threads
				require.Len(t, threads, 1)
				assert.Equal(t, "Keep this assessment note", threads[0].Comments[0].Body)
			}
			_, err = controller.Respond(context.Background(), originalID, response)
			require.ErrorIs(t, err, phaseexec.ErrStaleInput)
			after, err := store.Load("alpha", "op-review")
			require.NoError(t, err)
			assert.Equal(t, retained, after)
		})
	}
}

func assertManualResponseRejected(t *testing.T, controller Controller, store workstate.Store, boundary *candidateReadinessGit, pending Interaction, before work.State, accepted, rejected review.ManualDecision) review.ManualSubmission {
	t.Helper()
	actions := []DecisionAction{DecisionPause, "abort", "request_changes"}
	if accepted != review.ManualRequestChanges {
		actions = append(actions, DecisionAction(accepted))
	}
	assert.ElementsMatch(t, actions, pending.Actions)
	draft := review.ThreadEdits{Openings: [][]string{{"Keep this assessment note"}}}
	_, err := controller.Respond(t.Context(), pending.ID, review.ManualSubmission{Decision: rejected, Threads: draft})
	require.ErrorContains(t, err, "not available for this assessment")
	preserved, err := store.Load("alpha", "op-review")
	require.NoError(t, err)
	assert.Equal(t, before, preserved, "a wrong decision cannot save the assessment or its draft")
	assert.Empty(t, boundary.Directory, "the wrong decision is refused before checking the revision")
	return review.ManualSubmission{Decision: accepted, Threads: draft}
}

func assertLimitRouteResponseRejected(t *testing.T, controller Controller, store workstate.Store, boundary *candidateReadinessGit, pending Interaction, before work.State, accepted, rejected work.LimitRoute) review.RouteAnswer {
	t.Helper()
	actions := []DecisionAction{DecisionPause, DecisionAction(work.LimitRepair), DecisionAction(work.LimitManual)}
	if accepted == work.LimitContinue {
		actions = append(actions, DecisionAction(work.LimitContinue))
	}
	assert.ElementsMatch(t, actions, pending.Actions)
	for _, bad := range []any{
		review.RouteAnswer{Route: rejected},
		review.RouteAnswer{Route: "pause"},
		review.ManualSubmission{Decision: review.ManualApprove},
	} {
		_, err := controller.Respond(t.Context(), pending.ID, bad)
		require.ErrorContains(t, err, "does not match pending repair_limit interaction")
		preserved, loadErr := store.Load("alpha", "op-review")
		require.NoError(t, loadErr)
		assert.Equal(t, before, preserved, "illegal limit response must not mutate state")
		assert.Empty(t, boundary.Directory, "illegal limit response must be refused before checking the revision")
	}
	return review.RouteAnswer{Route: accepted}
}

func interactionSnapshot(t *testing.T, kind InteractionKind, setupManual func(*work.Workflow, *work.ReviewPhase)) work.State {
	t.Helper()
	snapshot := testutil.ReviewableWork("alpha", "op-review", "/fixture/task", "orpheus/op-review")
	testutil.UseNativeOutput(&snapshot)
	switch kind {
	case InteractionManualReview:
		phase := appendRouteReview(&snapshot.Workflows[0], true)
		phase.Steps = []work.ReviewStep{&work.ManualReviewStep{Slot: 0}}
		if setupManual != nil {
			setupManual(snapshot.ActiveWorkflow(), phase)
		}
	case InteractionKind(review.LimitInputKind):
		phase := appendRouteReview(&snapshot.Workflows[0], true)
		setupManual(snapshot.ActiveWorkflow(), phase)
	case InteractionFindings:
		phase := appendRouteReview(&snapshot.Workflows[0], false)
		phase.Steps = []work.ReviewStep{&work.CheckStep{Slot: 0, Result: &work.CheckResult{ExitCode: routeNumber(7), FinishedAt: routeAt(7)}, Findings: []work.Finding{routeFinding(), routeFinding()}}}
	}
	return snapshot
}

func seedLimitBeforeManual(w *work.Workflow, phase *work.ReviewPhase) {
	w.ReviewContracts[phase.Contract].Slots = []work.ReviewSlot{
		{Kind: work.ReviewAgent, ConfigKey: "reviewer"},
		{Kind: work.ReviewManual, ConfigKey: "inspect"},
	}
	at := routeAt(7)
	phase.Steps = []work.ReviewStep{
		&work.AgentReviewStep{Slot: 0, CheckoutVerifiedAt: &at,
			Execution: work.AgentExecution{StartedAt: routeAt(6), Process: &work.ExitedProcess{At: at, Code: new(0)}},
			Verdict:   &work.ReviewVerdict{At: routeAt(6), Decision: work.VerdictSendBack}},
	}
	phase.RepairBudgetStops = []work.RepairBudgetStop{{At: at, Used: 1, Maximum: 1, ReviewerStep: 0}}
}

func seedLimitBeforeCheck(w *work.Workflow, phase *work.ReviewPhase) {
	seedLimitBeforeManual(w, phase)
	w.ReviewContracts[phase.Contract].Slots = []work.ReviewSlot{
		{Kind: work.ReviewAgent, ConfigKey: "reviewer"},
		{Kind: work.ReviewCheck, ConfigKey: "unrun"},
		{Kind: work.ReviewManual, ConfigKey: "inspect"},
	}
}

func seedCappedInteraction(w *work.Workflow, phase *work.ReviewPhase) {
	w.ReviewContracts[phase.Contract].Slots = []work.ReviewSlot{
		{Kind: work.ReviewAgent, ConfigKey: "reviewer"},
		{Kind: work.ReviewCheck, ConfigKey: "unrun"},
		{Kind: work.ReviewManual, ConfigKey: "inspect"},
	}
	at := routeAt(7)
	phase.Steps = []work.ReviewStep{
		&work.AgentReviewStep{Slot: 0, CheckoutVerifiedAt: &at,
			Execution:     work.AgentExecution{StartedAt: routeAt(6), Process: &work.ExitedProcess{At: at, Code: new(0)}},
			Verdict:       &work.ReviewVerdict{At: routeAt(6), Decision: work.VerdictSendBack},
			LimitDecision: &work.LimitDecision{At: at, Route: work.LimitManual}},
		&work.ManualReviewStep{Slot: 2},
	}
	phase.RepairBudgetStops = []work.RepairBudgetStop{{At: at, Used: 1, Maximum: 1, ReviewerStep: 0}}
	phase.AgentHandoff = &work.AgentReviewHandoff{At: at, ReviewerStep: 0, ManualStep: 1}
}

func seedPostHandoffSignOff(w *work.Workflow, phase *work.ReviewPhase) {
	seedCappedInteraction(w, phase)
	contract := &w.ReviewContracts[phase.Contract]
	contract.Slots = append(contract.Slots,
		work.ReviewSlot{Kind: work.ReviewCheck, ConfigKey: "final-check"},
		work.ReviewSlot{Kind: work.ReviewManual, ConfigKey: "sign-off"})
	phase.Steps[1].(*work.ManualReviewStep).Decision = &work.ApprovedReview{At: routeAt(8)}
	phase.Steps = append(phase.Steps,
		&work.CheckStep{Slot: 3, Result: &work.CheckResult{ExitCode: new(0), FinishedAt: routeAt(9)}},
		&work.ManualReviewStep{Slot: 4})
}

func seedKeptCheckAssessment(w *work.Workflow, phase *work.ReviewPhase) {
	w.ReviewContracts[phase.Contract].Slots = []work.ReviewSlot{
		{Kind: work.ReviewCheck, ConfigKey: "inspect"},
		{Kind: work.ReviewManual, ConfigKey: "repair-assessment", RepairAssessment: true},
	}
	finding := routeFinding()
	finding.Dispositions = append(finding.Dispositions, &work.RepairRequired{At: routeAt(8)})
	phase.Steps = []work.ReviewStep{
		&work.CheckStep{Slot: 0, Result: &work.CheckResult{ExitCode: routeNumber(7), FinishedAt: routeAt(7)}, Findings: []work.Finding{finding}},
		&work.ManualReviewStep{Slot: 1},
	}
}

func interactionController(t *testing.T, snapshot work.State) (Controller, workstate.Store, *candidateReadinessGit) {
	t.Helper()
	root := testutil.CanonicalTempDir(t)
	configDir := filepath.Join(root, "config")
	paths, err := state.NewPaths(configDir, filepath.Join(root, "data"))
	require.NoError(t, err)
	if phase, ok := snapshot.Workflows[0].LastPhase().(*work.ReviewPhase); ok {
		var steps []map[string]string
		for _, slot := range snapshot.Workflows[0].ReviewContracts[phase.Contract].Slots {
			step := map[string]string{"name": slot.ConfigKey, "kind": string(slot.Kind)}
			if slot.Kind == work.ReviewCheck {
				step["command"] = "unused-check"
			}
			steps = append(steps, step)
		}
		config, err := json.Marshal(map[string]any{
			"reviews": map[string]any{"pipelines": map[string]any{"quality": map[string]any{"steps": steps}}},
			"agents": map[string]any{
				"defaults": map[string]any{"implementer": "fixture", "reviewer": "fixture"},
				"profiles": map[string]any{"fixture": map[string]any{"harness": "pi", "model": "fixture-model"}},
			},
		})
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(configDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(configDir, "config.yaml"), config, 0o600))
	}
	store := workstate.NewStore(paths)
	_, err = store.Save(snapshot, 0)
	require.NoError(t, err)
	boundary := &candidateReadinessGit{&testutil.RetainedCheckout{Branch: "orpheus/op-review"}}
	backend := interactionBackend{item: task.Task{ID: "op-review", Title: "Task intent", Metadata: task.Metadata{task.MetadataBranch: "orpheus/op-review", task.MetadataWorktree: "/fixture/task"}, IssueType: task.IssueTypeTask, Status: task.StatusInProgress}}
	controller := Controller{
		Paths:          paths,
		RunStore:       taskstate.NewStore(paths),
		WorkStore:      store,
		CandidateGit:   boundary,
		PublicationGit: interactionPublicationGit{boundary: boundary},
		Sources:        []task.RepositorySource{{Repository: task.Repository{ID: "alpha", TaskIDPrefix: "op"}}},
		BackendFactory: func(task.RepositorySource) (ControllerBackend, error) { return backend, nil },
	}
	return controller, store, boundary
}

type interactionBackend struct {
	ControllerBackend
	item task.Task
}

func (b interactionBackend) Get(context.Context, string) (task.Task, error) {
	return b.item.Clone(), nil
}

type interactionPublicationGit struct {
	delivery.Git
	boundary *candidateReadinessGit
}

func (g interactionPublicationGit) WorktreeRoot(_ context.Context, dir string) (string, error) {
	return dir, nil
}

func (g interactionPublicationGit) CheckoutIdentity(ctx context.Context, dir string) (gitmeta.CheckoutIdentity, error) {
	return g.boundary.CheckoutIdentity(ctx, dir)
}

func (g interactionPublicationGit) HasWorkingTreeChanges(context.Context, string) (bool, error) {
	return false, nil
}

func (g interactionPublicationGit) CommitTree(context.Context, string, string) (string, error) {
	return testutil.OutputTree, nil
}

func (g interactionPublicationGit) DirectRef(ctx context.Context, dir, ref string) (string, error) {
	return g.boundary.DirectRef(ctx, dir, ref)
}

func (b interactionBackend) List(context.Context) ([]task.Task, error) {
	return []task.Task{b.item.Clone()}, nil
}

func (g interactionPublicationGit) ObserveRemoteBranch(ctx context.Context, dir, branch string) (string, error) {
	return g.boundary.ObserveRemoteBranch(ctx, dir, branch)
}
