//go:build integration

package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	implementation "github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	reviewphase "github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowAgentContextIsCompactRegardlessOfRecordedSelection(t *testing.T) {
	for _, tc := range []struct {
		name       string
		selections map[string]string
	}{
		{"no selection", nil},
		{"recorded control", map[string]string{"agent_context": "control"}},
		{"recorded progressive", map[string]string{"agent_context": "progressive"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t)
			backend, _ := setupOwnershipAgentImplementation(t, f, true, tc.selections)
			f.options.Environment["ORPHEUS_EXPERIMENT_AGENT_CONTEXT"] = "invalid"
			store := workfixture.NewStore(f.paths)
			before, err := store.Load("alpha", "op-1")
			require.NoError(t, err)
			require.Equal(t, tc.selections, before.Work.ActiveWorkflow().Experiments)

			stdout, stderr := f.mustExecute("agent", "context")

			assert.Empty(t, stderr)
			assert.Contains(t, stdout, "- **Task:** `op-1` | Render context")
			assert.Contains(t, stdout, "orpheus task show op-1 --json")
			assert.Contains(t, stdout, "- **Interaction:** interactive")
			assert.Contains(t, stdout, "may ask the human operator for clarification or decisions")
			assert.NotContains(t, stdout, "Move detailed task instructions to agent context.")
			assert.Equal(t, []string{"op-1"}, backend.getCalls)
			assert.Zero(t, backend.listCalls)
			assert.Zero(t, backend.mutationCount())
			after, err := store.Load("alpha", "op-1")
			require.NoError(t, err)
			assert.Equal(t, before.Work, after.Work, "context leaves recorded selections unchanged")
			expected := map[string]any{}
			for name, variant := range tc.selections {
				expected[name] = variant
			}
			inspection := readWorkflowInspection(t, f, "op-1")
			assert.Equal(t, expected, inspection["experiments"])
			shown, _ := f.mustExecute("task", "show", "workflow", "op-1")
			if variant := tc.selections["agent_context"]; variant != "" {
				assert.Contains(t, shown, "Experiment: agent_context="+variant)
			} else {
				assert.Contains(t, shown, "Experiments: (none recorded)")
			}
		})
	}
}

func TestIntegrationWorkflowAgentContextRendersNonInteractiveRunGuidanceAfterProfileChanges(t *testing.T) {
	for _, omitted := range []bool{false, true} {
		t.Run(fmt.Sprintf("omitted_interactivity_%t", omitted), func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			is := assert.New(t)
			_, worktree := setupOwnershipAgentImplementation(t, fixture, false, nil)
			if omitted {
				seedOwnershipNoninteractiveAttempt(t, fixture, "op-1", "orpheus/op-1", worktree)
			}
			writeOwnershipAgentProfileConfig(t, fixture, "recorder", true)

			stdout, stderr := fixture.mustExecute("agent", "context")

			is.Empty(stderr)
			for _, want := range []string{
				"- **Interaction:** non-interactive",
				"non-interactive implementation session",
				"do not ask the human operator for clarification or decisions",
				"Decide independently when a reasonable, low-risk path exists",
				"fail clearly",
				"missing information",
				"summarize significant decisions in the visible terminal/session output",
			} {
				is.Contains(stdout, want)
			}
			is.NotContains(stdout, "attached interactive implementation session")
		})
	}
}

func TestIntegrationWorkflowAgentContextRendersReviewFollowUpCompletionHistory(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	original, repair := aCompletion(), aRepairCompletion()
	repair.PRDescription = "Follow-up detailed PR body."
	f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "implementation\n") })
	checkout := f.captureImplementationBeforeReview(id, repo)
	initial := checkout.head
	f.configureReviewPipeline("standard", []reviewphase.Step{{Kind: reviewphase.KindAgentReview, Name: "correctness"}})
	f.reviewers(semanticAgentOutcome{findings: []taskstate.ReviewFinding{aBlockingFinding()}})
	f.queueRepair(repo, repair, func(w *memoryWorktree) { w.write("filters.conf", "repaired\n") })
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{review: true, captureContext: true})

	f.run("", "task", "run", id)

	require.Len(t, f.agent.contexts, 3)
	output := f.agent.contexts[2]
	for _, want := range []string{
		"Original completion:", "- Local commit subject: " + original.CommitSubject,
		"- Local commit body: " + original.CommitBody, "- Technical explanation: " + original.TechnicalExplanation,
		"- Commit: " + initial,
		"Latest fix completion:", "- Local commit subject: " + repair.CommitSubject,
		"- Local commit body: " + repair.CommitBody, "- Technical explanation: " + repair.TechnicalExplanation,
		"- Commit: " + checkout.head,
	} {
		assert.Contains(t, output, want)
	}
	assert.NotContains(t, output, "Latest completion:")
	scopeArgs := []string{"task", "show", "review", id, "2", "--workflow", "1", "--json"}
	scopeArgs = reviewScopeRead(t, output, scopeArgs)
	assertReviewAgentContract(t, output, id)
	assert.Contains(t, output, "- **Task:** `"+id+"` | An open task")
	assert.Contains(t, output, "- **Repository:** `alpha`")
	assert.Contains(t, output, "- **Purpose:** review\n- **Workflow:** 1\n- **Review attempt:** 2\n- **Step occurrence:** 1 (`correctness`)")
	assert.NotContains(t, output, repair.PRDescription)
	assert.NotContains(t, output, aBlockingFinding().Title)
	assert.NotContains(t, output, "Repair-delta input:")
	finding := readReviewInspectionJSON(t, f.workflowFixture, id, "1", "1", "--workflow", "1")
	assert.Equal(t, aBlockingFinding().Description, finding["description"])
	scopeOutput, _ := f.mustExecute(scopeArgs...)
	scope := reviewScopeJSON(t, scopeOutput)
	assert.Equal(t, "Title: An open task\n\nDescription:\nMake the requested change.\n\nAcceptance criteria:\nThe change is ready for review.", scope["requirements"])
	assert.Equal(t, checkout.initial, scope["baseline"].(map[string]any)["commit"])
	assert.Equal(t, checkout.head, scope["revision"].(map[string]any)["commit"])
	assert.Equal(t, initial, scope["delta_from"].(map[string]any)["commit"])
}

func assertReviewAgentContract(t *testing.T, output, id string) {
	t.Helper()
	for _, want := range []string{
		"Strictly read-only", "do not edit files, stage changes, commit", "Preserve your configured reviewer focus and supplemental instructions",
		"Cover the complete change set within that focus", "This read is required", "Any repair delta is additional context, not a substitute",
		"do not guess the scope", "orpheus agent review add --help", "one call per distinct finding",
		"keep report files outside the candidate worktree", "Exit 0 after a completed review", "exit nonzero only for an operational review failure",
		"Do not run `orpheus agent done`, advance the workflow, or publish", "## Supporting reads (only when relevant)",
		"orpheus task show review " + id + " --workflow 1 --json",
		"orpheus task show review " + id + " <attempt> <finding-number> --workflow 1 --json",
		"orpheus task show review " + id + " <attempt> --step <step-id> --workflow 1 --json",
		"Audit-only reports have no authoritative finding number",
	} {
		assert.Contains(t, output, want)
	}
	for _, hidden := range []string{
		"Work Directory:", "Current branch:", "Current directory:", "Registered root:",
		"Make the requested change.", "The change is ready for review.",
		"Workflow publication content:", aCompletion().PRDescription, "Prior authoritative findings:",
		"Finding examples:", "Finding validation rules:", "base64 --decode",
	} {
		assert.NotContains(t, output, hidden)
	}
}

func reviewScopeRead(t *testing.T, output string, expected []string) []string {
	t.Helper()
	_, section, ok := strings.Cut(output, "## Read before reviewing\n\n~~~sh\n")
	require.True(t, ok, "mandatory scope read section")
	line, _, ok := strings.Cut(section, "\n~~~\n")
	require.True(t, ok, "mandatory scope read command fence")
	require.Equal(t, "orpheus "+strings.Join(expected, " "), line)
	return strings.Fields(line)[1:]
}

func reviewScopeJSON(t *testing.T, output string) map[string]any {
	t.Helper()
	var detail struct {
		Scope map[string]any
	}
	require.NoError(t, json.Unmarshal([]byte(output), &detail))
	require.NotNil(t, detail.Scope)
	return detail.Scope
}

func TestIntegrationWorkflowAgentReviewAddRecordsFindingTypesAndRejectsStaleAttempt(t *testing.T) {
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	_, _, review := setupOwnershipActiveReview(t, fixture, "op-review")
	// These are external report files; the semantic reader keeps the workflow off disk.
	const details = "Keep `literal` and $(commands) for O'Brien.\nEOF\nSecond line."
	const proposal = "Create a shared helper.\n\nKeep `existing callers`."
	const acceptance = "- Callers use the shared helper."
	files := map[string]string{"/fixture/report/finding.md": details, "/fixture/report/task.md": proposal, "/fixture/report/acceptance.md": acceptance}
	fixture.options.Dependencies.ReadAgentInputFile = func(path string) ([]byte, error) {
		content, ok := files[path]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return []byte(content), nil
	}

	stdout, stderr := fixture.mustExecute(
		"agent", "review", "add",
		"--type", "blocking",
		"--title", "Missing validation",
		"--description", "Empty IDs are accepted.",
		"--suggested-action", "Reject empty IDs and add tests.",
	)
	is.Empty(stderr)
	is.Contains(stdout, "Recorded blocking review finding 1 for op-review.")

	stdout, stderr = fixture.mustExecute(
		"agent", "review", "add",
		"--type", "advisory",
		"--title", "Small cleanup",
		"--description", "A helper could be renamed later.",
	)
	is.Empty(stderr)
	is.Contains(stdout, "Recorded advisory review finding 2 for op-review.")

	stdout, stderr = fixture.mustExecute(
		"agent", "review", "add",
		"--type", "separate-task",
		"--title", "Duplicate validation helper",
		"--description-file", "/fixture/report/finding.md",
		"--task-title", "Extract O'Brien validation helper",
		"--task-description-file", "/fixture/report/task.md",
		"--task-acceptance-criteria-file", "/fixture/report/acceptance.md",
	)
	is.Empty(stderr)
	is.Contains(stdout, "Recorded separate-task review finding 3 for op-review.")

	store := workfixture.NewStore(fixture.paths)
	state, err := store.Load("alpha", "op-review")
	require.NoError(t, err)
	latest, ok := taskstate.LatestReview(state)
	require.True(t, ok)
	require.Len(t, latest.Findings, 3)
	is.Equal(taskstate.FindingTypeBlocking, latest.Findings[0].Type)
	is.Equal("ai-review", latest.Findings[0].Step)
	is.Equal("Reject empty IDs and add tests.", latest.Findings[0].SuggestedAction)
	is.Equal(taskstate.FindingTypeAdvisory, latest.Findings[1].Type)
	is.Equal(taskstate.FindingTypeSeparateTask, latest.Findings[2].Type)
	is.Equal(details, latest.Findings[2].Description)
	is.Equal("Extract O'Brien validation helper", latest.Findings[2].TaskProposal.Title)
	is.Equal(proposal, latest.Findings[2].TaskProposal.Description)
	is.Equal(acceptance, latest.Findings[2].TaskProposal.AcceptanceCriteria)

	actor := latest.Steps[0].Address
	_, err = (phaseexec.Runner{Paths: fixture.paths, Store: workstate.NewStore(fixture.paths), RepositoryID: "alpha", TaskID: "op-review"}).Commit(context.Background(), reviewphase.ProcessChange(review.Attempt, "ai-review", reviewphase.ProcessObservation{Address: actor, Process: &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: time.Now().UTC()}}))
	require.NoError(t, err)

	stdout, stderr, err = fixture.execute(
		"agent", "review", "add",
		"--type", "blocking",
		"--title", "Too late",
		"--description", "This should not write.",
		"--suggested-action", "Do not record.",
	)

	require.Error(t, err)
	is.Empty(stdout)
	is.Empty(stderr)
	is.ErrorContains(err, "attempt does not own the active last work")
	state, err = store.Load("alpha", "op-review")
	require.NoError(t, err)
	latest, ok = taskstate.LatestReview(state)
	require.True(t, ok)
	is.Len(latest.Findings, 3)
}

func TestIntegrationWorkflowAgentReviewAddRejectsInvalidFindingWithoutWriting(t *testing.T) {
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	setupOwnershipActiveReview(t, fixture, "op-review")

	stdout, stderr, err := fixture.execute(
		"agent", "review", "add",
		"--type", "blocking",
		"--title", "Missing suggested action",
		"--description", "Blocking findings need remediation guidance.",
	)

	require.Error(t, err)
	is.Empty(stdout)
	is.Empty(stderr)
	is.ErrorContains(err, "blocking findings require --suggested-action")

	state, err := workfixture.NewStore(fixture.paths).Load("alpha", "op-review")
	require.NoError(t, err)
	latest, ok := taskstate.LatestReview(state)
	require.True(t, ok)
	is.Empty(latest.Findings)
}

func TestIntegrationWorkflowAgentContextFailsBeforeRenderingWhenRunIsStale(t *testing.T) {
	fixture := newCommandWorkflow(t)
	is := assert.New(t)

	repo := ownershipAuthoringRepo()
	worktree, err := fixture.paths.DataPath("repos/alpha/worktrees/op-1")
	require.NoError(t, err)
	backend := newOwnershipAuthoringBackend(taskmodel.Task{
		ID:        "op-1",
		Title:     "Render context",
		Status:    taskmodel.StatusInProgress,
		Priority:  2,
		IssueType: taskmodel.IssueTypeTask,
		Metadata: taskmodel.Metadata{
			taskmodel.MetadataBranch:   "orpheus/op-1",
			taskmodel.MetadataWorktree: worktree,
		},
	})
	setupOwnershipAuthoringWorkflow(t, fixture, repo, backend)
	store := workfixture.NewStore(fixture.paths)
	_, err = store.SeedImplementation("alpha", "op-1", implementation.Reservation{Context: &workmodel.WorkContext{Directory: worktree, TaskBranch: "orpheus/op-1", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Branch: "orpheus/op-1", Worktree: worktree})
	require.NoError(t, err)
	_, err = seedFixtureExit(store, "alpha", "op-1", 1, 0)
	require.NoError(t, err)
	fixture.options.AgentWorkingDirectory = worktree
	setWorkflowEnvironment(t, fixture, "ORPHEUS_WORKFLOW", "0")
	setWorkflowEnvironment(t, fixture, "ORPHEUS_PHASE", "1")
	setWorkflowEnvironment(t, fixture, "ORPHEUS_REPO_ID", "alpha")
	setWorkflowEnvironment(t, fixture, "ORPHEUS_TASK_ID", "op-1")
	setWorkflowEnvironment(t, fixture, "ORPHEUS_WORKTREE", worktree)
	setWorkflowEnvironment(t, fixture, "ORPHEUS_BRANCH", "orpheus/op-1")

	stdout, stderr, err := fixture.execute("agent", "context")

	require.Error(t, err)
	is.Empty(stdout)
	is.Empty(stderr)
	is.Contains(err.Error(), "agent context:")
	is.Contains(err.Error(), "attempt does not own the active last work")
	is.NotContains(err.Error(), "# Orpheus agent context")
}
