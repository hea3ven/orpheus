package workstate_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStoreRoundTripRetainsOwnedHistoryAndIndependentSnapshots(t *testing.T) {
	disk, _ := newStore(t)
	store, err := disk.Acquire(t.Context(), "repo", "task", "update workflow")
	require.NoError(t, err)
	defer func() { require.NoError(t, store.Close()) }()
	original := retainedHistory(t)
	original.Workflows[0].Experiments = map[string]string{"agent_context": "progressive"}
	original.Workflows[1].Experiments = map[string]string{"agent_context": "control"}
	original.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Args = append(original.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Args, " - You are an agent dispatched by Orpheus.\n\nRun `orpheus agent context` now.\n")
	reviewer := &original.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[1].(*work.AgentReviewStep).Execution
	reviewer.Timing = &work.ExecutionTiming{WorkingMillis: 1400, ToolMillis: 250}
	reviewer.Usage = &work.Usage{}
	reviewer.Cost = &work.UsageCost{Kind: "pi_reported_estimated", Currency: "USD", Source: "Pi usage.cost.total"}
	encoded, err := workstate.Encode(original)
	require.NoError(t, err)
	decoded, err := workstate.Decode(encoded)
	require.NoError(t, err)
	require.Equal(t, original, decoded, "the standalone codec must use the same validated wire format as storage")
	version, err := store.Save(original, 0)
	require.NoError(t, err)
	require.Equal(t, work.StateVersion(1), version)
	require.Zero(t, original.Version, "save must not mutate its input")
	loaded, err := store.Load("repo", "task")
	require.NoError(t, err)
	original.Version = 1
	require.Equal(t, original, loaded)
	original.Workflows[0].Experiments["agent_context"] = "changed after save"
	original.Workflows[0].Publication.CommitSubject = "changed after save"
	w := &loaded.Workflows[0]
	assert.Equal(t, "feat: original intent", w.FeatureCompletion().CommitSubject)
	assert.Equal(t, "fix: unchanged assessment", w.Phases[7].(*work.ImplementationPhase).Completion.CommitSubject)
	output, ok := w.LatestOutput()
	require.True(t, ok)
	assert.Equal(t, work.OutputRef{Phase: 7}, output)
	code, err := w.Output(output)
	require.NoError(t, err)
	assert.Equal(t, "R2", code.Commit)
	public, ok := w.PublicCode(w.Phases[5].(*work.PublicationPhase))
	require.True(t, ok)
	assert.Equal(t, "P2", public.Commit)
	assert.Equal(t, "S1", w.Phases[6].(*work.ExternalReviewPhase).BranchSyncs[0].LocalCommit.Head)
	assert.Nil(t, loaded.ActiveWorkflow().FeatureCompletion(), "an empty current workflow must not inherit earlier intent")

	loaded.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Usage.TotalTokens++
	_, err = store.Save(loaded, loaded.Version)
	require.ErrorContains(t, err, "cannot be rewritten")

	// Recalculation must not grant write access to another execution or
	// allow the owning session to be replaced along with its measurements.
	ref := work.AttemptRef{RepositoryID: "repo", TaskID: "task", Workflow: 0, Phase: 1}
	other := &loaded.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[1].(*work.AgentReviewStep).Execution
	other.Cost.AmountMicroUSD++
	require.ErrorContains(t, store.SaveRecalculatedUsage(loaded, ref), "captured cost")
	other.Cost.AmountMicroUSD--
	other.Timing.ToolMillis++
	require.ErrorContains(t, store.SaveRecalculatedUsage(loaded, ref), "captured timing")
	other.Timing.ToolMillis--
	loaded.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Session.ID = "different-session"
	require.Error(t, store.SaveRecalculatedUsage(loaded, ref))

	loaded.Workflows[0].Experiments["agent_context"] = "control"
	loaded.Workflows[0].Publication.CommitBody = "Mutated independently loaded content"
	loaded.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Usage.TotalTokens = 99999
	loaded.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Cost.PricingContributors[0].Model = "mutated-model"
	loaded.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[1].(*work.AgentReviewStep).Report.Findings[0].Dispositions[0].(*work.RepairRequired).At = when(99)
	again, err := store.Load("repo", "task")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"agent_context": "progressive"}, again.Workflows[0].Experiments)
	assert.Equal(t, map[string]string{"agent_context": "control"}, again.Workflows[1].Experiments)
	assert.Nil(t, again.Workflows[2].Experiments)
	persisted, err := disk.Load("repo", "task")
	require.NoError(t, err)
	assert.Equal(t, persisted, again, "a rejected successor must not change the committed snapshot or version")
	assert.Equal(t, "Fixture commit body", again.Workflows[0].Publication.CommitBody)
	assert.Equal(t, int64(150), again.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Usage.TotalTokens)
	require.Len(t, again.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Cost.PricingContributors, 2)
	assert.Equal(t, "example-a", again.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Cost.PricingContributors[0].Model)
	assert.Zero(t, again.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[1].(*work.AgentReviewStep).Report.Findings[0].Dispositions[0].(*work.RepairRequired).At)
}

func TestStoreSuccessorComparisonUsesPersistedClockObservations(t *testing.T) {
	store, _ := newStore(t)
	observed := time.Now()
	prepared := preparation()
	prepared.EstablishedAt = &observed
	proposed := work.State{RepositoryID: "repo", TaskID: "task", Workflows: []work.Workflow{{Phases: []work.Phase{prepared}}}}
	version, err := store.Save(proposed, 0)
	require.NoError(t, err)
	proposed.Version = version
	proposed.Workflows[0].Phases = append(proposed.Workflows[0].Phases, &work.PreparationPhase{})
	_, err = store.Save(proposed, version)
	require.NoError(t, err, "an unchanged in-memory time with monotonic data must match its persisted observation")
	reloaded, err := store.Load("repo", "task")
	require.NoError(t, err)
	assert.True(t, observed.Equal(*reloaded.Workflows[0].Phases[0].(*work.PreparationPhase).EstablishedAt))
	assert.Equal(t, work.StateVersion(2), reloaded.Version)
	require.Len(t, reloaded.Workflows[0].Phases, 2)
}

func rejectedWorkflowFiles() map[string]string {
	return map[string]string{
		"old records":            "version: 4\nrepo_id: repo\ntask_id: task\nruns: []\n",
		"empty file":             "",
		"null document":          "null\n",
		"previous format":        "format_version: 1\nstate: {}\n",
		"wrong format":           "format_version: 99\nstate: {}\n",
		"missing state version":  "format_version: 3\nstate: {repository_id: repo, task_id: task}\n",
		"null state version":     "format_version: 3\nstate: {version: null, repository_id: repo, task_id: task}\n",
		"stored zero version":    "format_version: 3\nstate: {version: 0, repository_id: repo, task_id: task}\n",
		"foreign task":           "format_version: 3\nstate: {version: 1, repository_id: repo, task_id: other}\n",
		"malformed YAML":         "format_version: 3\nstate: {version: 1, repository_id: repo, task_id: task}\nignored: [\n",
		"duplicate envelope key": "format_version: 3\nstate: {version: 1, repository_id: repo, task_id: task}\nignored: a\nignored: b\n",
		"trailing document":      "format_version: 3\nstate: {version: 1, repository_id: repo, task_id: task}\n---\nstate: {}\n",
	}
}

func TestDecodeDistinguishesMalformedDocumentsFromStorageConstraints(t *testing.T) {
	for name, data := range rejectedWorkflowFiles() {
		t.Run(name, func(t *testing.T) {
			got, err := workstate.Decode([]byte(data))
			switch name {
			case "stored zero version":
				require.NoError(t, err)
				assert.Zero(t, got.Version)
			case "foreign task":
				require.NoError(t, err)
				assert.Equal(t, "other", got.TaskID)
			default:
				require.Error(t, err)
			}
		})
	}
}

func TestStorePathRejectsInvalidTaskIdentities(t *testing.T) {
	store, _ := newStore(t)
	for _, id := range []string{"", "..", "a/b", `a\b`, " spaced ", "a\x00b"} {
		_, err := store.Path("repo", id)
		require.Error(t, err)
	}
}

func newStore(t *testing.T) (workstate.Store, state.Paths) {
	t.Helper()
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	return workstate.NewStore(paths), paths
}

func when(minute int) time.Time { return time.Date(2026, 1, 1, 0, minute, 0, 0, time.UTC) }
func number(n int) *int         { return &n }

func effort(summary, revision string, start int) *work.ImplementationPhase {
	return &work.ImplementationPhase{
		Execution:  work.AgentExecution{Profile: "implementer", Harness: "pi", Model: "example", Thinking: "high", Interactive: true, Command: "pi", Args: []string{"--task"}, StartedAt: when(start), Process: &work.ExitedProcess{At: when(start + 2), Code: number(0)}, Session: &work.Session{ID: "native-session", LogPath: "/fixture/session.jsonl"}, Launch: &work.FreshExecution{}, SupervisorPID: 123, ChildPID: 456, Usage: &work.Usage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}, Cost: &work.UsageCost{Kind: "estimated", Currency: "USD", AmountMicroUSD: 42, Source: "rates", Pricing: &work.UsagePricing{Model: "aggregate", InputUSDPerMillionTokens: ""}, PricingContributors: []work.UsagePricing{{Provider: "google", Model: "example-a", InputUSDPerMillionTokens: "0.1"}, {Provider: "anthropic", Model: "example-b", InputUSDPerMillionTokens: "0.2"}}}, UsageCapture: work.UsageCapture{Status: work.UsageCaptured, CapturedAt: timePointer(when(start + 3))}},
		Completion: &work.Completion{CommitSubject: summary, CommitBody: "Effort rationale", TechnicalExplanation: "Implementation rationale", CompletedAt: when(start + 1)},
		Output:     &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: revision, Tree: "tree-" + revision}, RetainedRef: "refs/orpheus/revisions/" + revision},
	}
}

func timePointer(at time.Time) *time.Time { return &at }

func preparation() *work.PreparationPhase {
	return &work.PreparationPhase{EstablishedAt: timePointer(when(0)), Context: &work.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/checkpoint/task", Baseline: work.CodeIdentity{Commit: "B", Tree: "tree-B"}}}
}

func review(output, start int) *work.ReviewPhase {
	return &work.ReviewPhase{StartedAt: when(start), Scope: work.ReviewScope{Requirements: "Feature requirements", Output: work.OutputRef{Phase: output}, Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: "D"}}, Steps: []work.ReviewStep{&work.CheckStep{Slot: 0, Result: &work.CheckResult{ExitCode: number(0), FinishedAt: when(start + 1)}}, &work.AgentReviewStep{Slot: 1, Execution: effort("review", "unused", start+2).Execution, Report: &work.ReviewReport{}}, &work.ManualReviewStep{Slot: 2, Decision: &work.ApprovedReview{At: when(start + 5)}}}}
}

func retainedHistory(t *testing.T) work.State {
	t.Helper()
	contract := work.ReviewContract{PipelineKey: "default", Slots: []work.ReviewSlot{{Kind: work.ReviewCheck, ConfigKey: "tests"}, {Kind: work.ReviewAgent, ConfigKey: "security"}, {Kind: work.ReviewManual, ConfigKey: "operator"}}}
	first := review(1, 10)
	first.Steps = first.Steps[:2]
	first.Steps[1].(*work.AgentReviewStep).Report.Findings = []work.Finding{{Title: "Unsafe input", Description: "Validate the input", Classification: work.FindingBlocking, Dispositions: []work.FindingDisposition{&work.RepairRequired{}}}}
	repair := effort("fix: repair input validation", "R2", 20)
	repair.Input = &work.OutputRef{Phase: 1}
	repair.TargetFindings = []work.FindingRef{{Phase: 2, Step: 1, Finding: 0}}
	repair.Execution.Launch = &work.ResumedExecution{From: work.ExecutionRef{Phase: 1}}
	repair.Execution.Usage = nil
	repair.Execution.UsageCapture = work.UsageCapture{Status: work.UsageUnknown, Reason: "Incremental counters unavailable"}
	second := review(3, 30)
	second.Scope.DeltaFrom = &work.OutputRef{Phase: 1}
	pub := &work.PublicationPhase{Review: work.ReviewRef{Phase: 4}, Target: &work.PullRequestTarget{}}
	original := work.Workflow{ReviewContracts: []work.ReviewContract{contract}, Phases: []work.Phase{preparation(), effort("feat: original intent", "R1", 1), first, repair, second, pub}}
	s := work.State{RepositoryID: "repo", TaskID: "task", Workflows: []work.Workflow{original}}
	testutil.SeedPublicationInputs(&s)
	require.NoError(t, s.AuthorizePublication(0, work.PublicationRef{Phase: 5}, when(40), "Operator explicitly authorizes PR publication"))
	pub.Operation = &work.PublicationOperation{StartedAt: when(40), Ref: "refs/orpheus/public", Public: &work.CodeIdentity{Commit: "P2", Tree: pub.Input.Code.Tree}}
	pub.Delivery = &work.PullRequestDelivery{PullRequest: work.PullRequestRef{URL: "https://example.test/pull/1"}, ObservedAt: when(41)}
	maintenance := &work.ExternalReviewPhase{Publication: work.PublicationRef{Phase: 5}, BranchSyncs: []work.BranchSync{{StartedAt: when(42), Checkpoint: work.BranchSyncCheckpoint{LocalHead: "P2", RemoteHead: "P2", MergeSource: "D2"}, LocalCommit: &work.BranchSyncCommit{Head: "S1", ObservedAt: when(43)}, Push: &work.BranchSyncPush{ObservedAt: when(44)}}}}
	unchanged := effort("fix: unchanged assessment", "unused", 45)
	unchanged.Input = &work.OutputRef{Phase: 3}
	unchanged.Output = &work.ReusedOutput{Input: work.OutputRef{Phase: 3}}
	s.Workflows[0].Phases = append(s.Workflows[0].Phases, maintenance, unchanged)
	direct := &work.PublicationPhase{Review: work.ReviewRef{Phase: 2}, Target: &work.DirectMergeTarget{}}
	s.Workflows = append(s.Workflows, work.Workflow{ReviewContracts: []work.ReviewContract{contract}, Phases: []work.Phase{preparation(), effort("feat: second workflow", "R3", 50), review(1, 53), direct}})
	testutil.SeedPublicationInputs(&s)
	require.NoError(t, s.AuthorizePublication(1, work.PublicationRef{Phase: 3}, when(60), "Operator explicitly authorizes direct delivery"))
	direct.Delivery = &work.DirectDelivery{ObservedAt: when(61)}
	testutil.SeedDirectCheckpoints(direct, "P3", "M3")
	intent := when(62)
	s.Workflows[1].Phases = append(s.Workflows[1].Phases, &work.FinalizationPhase{ClosureIntentAt: &intent, Closure: &work.TaskClosure{At: when(62), Reason: "delivered"}, Cleanup: []work.CleanupObservation{&work.WorktreeRetained{At: when(63), Reason: "Dirty files", Evidence: "Cleanup refused"}, &work.WorktreeRemoved{At: when(64), Evidence: "Removed"}}})
	s.Workflows = append(s.Workflows, work.Workflow{})
	require.NoError(t, s.Validate())
	return s
}
