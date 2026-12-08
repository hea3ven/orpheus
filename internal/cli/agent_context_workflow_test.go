//go:build integration

package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"strings"
	"testing"
	"time"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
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

// After a reset, an assignment must point to the owning review, not the latest
// review or an identically numbered archived one. Ambiguous audit reports
// cannot be looked up by finding number; only the assigned text belongs inline.
func TestIntegrationWorkflowRepairContextPointsToTheAssignedEvidence(t *testing.T) {
	f := newCommandWorkflow(t)
	dir := setupTaskShowReviewWorkflowRepo(t, f, "op-1", taskmodel.StatusInProgress)
	history := repairAssignmentHistory(dir)
	saveReaderHistory(t, f, history)
	f.options.AgentWorkingDirectory = dir
	maps.Copy(f.options.Environment, map[string]string{
		"ORPHEUS_REPO_ID": "alpha", "ORPHEUS_TASK_ID": "op-1", "ORPHEUS_BRANCH": "main", "ORPHEUS_WORKTREE": dir,
		"ORPHEUS_WORKFLOW": "1", "ORPHEUS_PHASE": "4",
	})
	rendered, _ := f.mustExecute("agent", "context")
	for _, want := range []string{
		"- **Workflow:** 2", "- **Implementation attempt:** 2", "## Repair assignment",
		"do not reimplement the original task. Fix every assigned required finding.",
		"Optional work is best-effort: only address it when applicable, task-scoped, and safe.",
		"A failed required read is a blocker; do not guess the assignment.",
		"Keep the assigned audit description inline.", "Retain the exception.",
	} {
		assert.Contains(t, rendered, want)
	}
	for _, absent := range []string{"Fix the regression.", "Extract a helper.", "Unassigned open blocker", "Do not include the unassigned audit details.", "This audit detail is available through the step read."} {
		assert.NotContains(t, rendered, absent)
	}
	for _, tc := range []struct{ label, read, evidence string }{
		{"Required, workflow 2, review attempt 1, finding 1:** Required repair", "1 1 --workflow 2", "Fix the regression."},
		{"Optional, workflow 2, review attempt 1, finding 2:** Optional cleanup", "1 2 --workflow 2", "Simplify the path."},
		{"Optional, workflow 2, review attempt 1, step 1 audit report:** Unique audit report", "1 --step 1 --workflow 2", "This audit detail is available through the step read."},
	} {
		_, section, ok := strings.Cut(rendered, "**"+tc.label+"\n\n  ~~~sh\n  ")
		require.True(t, ok, "missing evidence link for %s", tc.label)
		line, _, ok := strings.Cut(section, "\n  ~~~")
		require.True(t, ok)
		require.Equal(t, "orpheus task show review op-1 "+tc.read+" --json", line)
		out, _ := f.mustExecute(strings.Fields(line)[1:]...)
		assert.Contains(t, out, tc.evidence)
	}
	// The previous handoff does not authorize a reviewer while repair is active.
	f.options.Environment["ORPHEUS_AGENT_PURPOSE"] = "review"
	f.options.Environment["ORPHEUS_REVIEW_ATTEMPT"] = "1"
	f.options.Environment["ORPHEUS_REVIEW_STEP"] = "reviewer"
	f.options.Environment["ORPHEUS_STEP_INDEX"] = "0"
	out, _, err := f.execute("agent", "context")
	require.ErrorContains(t, err, "current implementation completion is required")
	assert.Empty(t, out)
	after, err := workstate.NewStore(f.paths).Load("alpha", "op-1")
	require.NoError(t, err)
	assert.Equal(t, history.Workflows, after.Workflows)
}

func repairAssignmentHistory(dir string) workmodel.State {
	history := testutil.ReviewableWork("alpha", "op-1", dir, "main")
	archived := testutil.ReviewableWork("alpha", "op-1", dir, "main").Workflows[0]
	w := &history.Workflows[0]
	at := w.Phases[1].(*workmodel.ImplementationPhase).Execution.StartedAt.Add(5 * time.Second)
	w.ReviewContracts = []workmodel.ReviewContract{{PipelineKey: "standard", Slots: []workmodel.ReviewSlot{
		{Kind: workmodel.ReviewAgent, ConfigKey: "reviewer"}, {Kind: workmodel.ReviewManual, ConfigKey: "inspect"},
	}}}
	audit := workmodel.Finding{Classification: workmodel.FindingBlocking, Title: "Repeated audit title", Description: "Keep the assigned audit description inline.", SuggestedAction: "Retain the exception."}
	interrupted := &workmodel.AgentReviewStep{Slot: 0, Execution: workmodel.AgentExecution{StartedAt: at, Process: &workmodel.ExitedProcess{At: at.Add(time.Second), Code: fixtureExitCode(1)}}, Report: &workmodel.ReviewReport{Findings: []workmodel.Finding{
		audit, {Classification: workmodel.FindingBlocking, Title: audit.Title, Description: "Do not include the unassigned audit details."},
		{Classification: workmodel.FindingAdvisory, Title: "Unique audit report", Description: "This audit detail is available through the step read."},
	}}}
	passed := &workmodel.AgentReviewStep{Slot: 0, Execution: workmodel.AgentExecution{StartedAt: at.Add(2 * time.Second), Process: &workmodel.ExitedProcess{At: at.Add(3 * time.Second), Code: fixtureExitCode(0)}}}
	manual := &workmodel.ManualReviewStep{Slot: 1, Findings: []workmodel.Finding{
		{Classification: workmodel.FindingBlocking, Title: "Required repair", Description: "Fix the regression.", SuggestedAction: "Add the guard."},
		{Classification: workmodel.FindingBlocking, Title: "Optional cleanup", Description: "Simplify the path.", SuggestedAction: "Extract a helper.",
			Dispositions: []workmodel.FindingDisposition{&workmodel.DowngradedFinding{Waiver: workmodel.Waiver{At: at.Add(4 * time.Second), Reason: "Cleanup is useful but not required."}}},
		},
		{Classification: workmodel.FindingBlocking, Title: "Unassigned open blocker", Description: "Not part of this effort."},
	}, Decision: &workmodel.RequestedChanges{At: at.Add(5 * time.Second)}}
	scope := workmodel.ReviewScope{Requirements: "Retained requirements", Output: workmodel.OutputRef{Phase: 1}, Destination: &workmodel.Destination{Remote: "origin", Branch: "main", Commit: "destination"}}
	review := &workmodel.ReviewPhase{Scope: scope, StartedAt: at, Steps: []workmodel.ReviewStep{interrupted, passed, manual}}
	later := &workmodel.ReviewPhase{Scope: scope, StartedAt: at.Add(time.Minute)}
	repair := &workmodel.ImplementationPhase{
		TargetFindings:   []workmodel.FindingRef{{Phase: 2, Step: 2, Finding: 0}, {Phase: 2, Step: 0, Finding: 0}},
		AdvisoryFindings: []workmodel.FindingRef{{Phase: 2, Step: 2, Finding: 1}, {Phase: 2, Step: 0, Finding: 2}},
		Execution:        workmodel.AgentExecution{StartedAt: at.Add(2 * time.Minute), Process: &workmodel.RunningProcess{}},
	}
	w.Phases = append(w.Phases, review, later, repair)
	archived.ReviewContracts = w.ReviewContracts
	archived.Phases = append(archived.Phases, &workmodel.ReviewPhase{Scope: scope, StartedAt: at, Steps: []workmodel.ReviewStep{&workmodel.AgentReviewStep{Execution: passed.Execution, Report: &workmodel.ReviewReport{Findings: []workmodel.Finding{{Title: "Archived note", Description: "Not this assignment", Classification: workmodel.FindingAdvisory}}}}}})
	history.Workflows = []workmodel.Workflow{archived, *w}
	return history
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

// Context must not disclose instructions to a stale or misdirected child.
func TestIntegrationWorkflowAgentContextRequiresTheActiveOwnerAndCheckout(t *testing.T) {
	for _, tc := range []struct{ field, value, want string }{
		{"ORPHEUS_WORKFLOW", "", "ORPHEUS_WORKFLOW"}, {"ORPHEUS_WORKFLOW", "null", "ORPHEUS_WORKFLOW"}, {"ORPHEUS_WORKFLOW", "-1", "ORPHEUS_WORKFLOW"},
		{"ORPHEUS_WORKFLOW", "1", "active last work"}, {"ORPHEUS_PHASE", "", "ORPHEUS_PHASE"}, {"ORPHEUS_PHASE", "0", "active last work"},
		{"ORPHEUS_STEP_INDEX", "0", "workflow-owned address"}, {"ORPHEUS_BRANCH_SYNC_INDEX", "0", "workflow-owned address"}, {"ORPHEUS_WORKTREE", "/another", "ORPHEUS_WORKTREE"},
		{"cwd", "/outside", "outside the worktree"}, {"closed", "", "task op-1 is closed"}, {"metadata", "other", "inconsistent Orpheus metadata"},
		{"metadata", "main", "does not match taskstate target"}, {"exited", "", "active last work"}, {"absent", "", "load task op-1 in repo alpha"},
	} {
		t.Run(tc.field+"="+tc.value, func(t *testing.T) {
			f := newCommandWorkflow(t)
			backend, _ := setupOwnershipAgentImplementation(t, f, true, nil)
			store := workfixture.NewStore(f.paths)
			item := backend.task("op-1")
			switch tc.field {
			case "cwd":
				f.options.AgentWorkingDirectory = tc.value
			case "closed":
				item.Status = taskmodel.StatusClosed
				backend.tasks[item.ID] = item
			case "metadata":
				item.Metadata[taskmodel.MetadataBranch] = tc.value
				if tc.value == "main" {
					item.Metadata[taskmodel.MetadataWorktree] = ownershipAuthoringRepo().Path
				}
				backend.tasks[item.ID] = item
			case "exited":
				_, err := seedFixtureExit(store, "alpha", item.ID, 1, 0)
				require.NoError(t, err)
			case "absent":
				delete(backend.tasks, item.ID)
			default:
				f.options.Environment[tc.field] = tc.value
			}
			before, err := store.Load("alpha", item.ID)
			require.NoError(t, err)
			stdout, stderr, err := f.execute("agent", "context")
			require.ErrorContains(t, err, tc.want)
			if tc.field == "absent" {
				assert.ErrorIs(t, err, taskmodel.ErrNotFound)
			}
			assert.Empty(t, stdout)
			assert.Empty(t, stderr)
			after, err := store.Load("alpha", item.ID)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			assert.Zero(t, backend.mutationCount())
		})
	}
}
