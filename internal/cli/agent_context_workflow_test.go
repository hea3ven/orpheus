//go:build workflow

package cli_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	reviewphase "github.com/hea3ven/orpheus/internal/workflow/review"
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

func TestIntegrationWorkflowAgentContextRendersNonInteractiveRunGuidance(t *testing.T) {
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	setupOwnershipAgentImplementation(t, fixture, false, nil)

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
}

func TestIntegrationWorkflowAgentContextRendersReviewFollowUpCompletionHistory(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	f.options.Environment["ORPHEUS_EXPERIMENT_REVIEW_SCOPE"] = "full"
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
	saved, _ := f.loadFinalTask(id)
	repaired := saved.Runs[1].Completion.Commit
	output := f.agent.contexts[2]
	for _, want := range []string{
		"Original completion:", "- Local commit subject: " + original.CommitSubject,
		"- Local commit body: " + original.CommitBody, "- Technical explanation: " + original.TechnicalExplanation,
		"- Commit: " + initial,
		"Latest fix completion:", "- Local commit subject: " + repair.CommitSubject,
		"- Local commit body: " + repair.CommitBody, "- Technical explanation: " + repair.TechnicalExplanation,
		"- Commit: " + repaired,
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
	thread, _ := f.mustExecute("task", "show", "thread", id, "T-01", "--workflow", "1", "--json")
	assert.Contains(t, thread, aBlockingFinding().Description)
	scopeOutput, _ := f.mustExecute(scopeArgs...)
	scope := reviewScopeJSON(t, scopeOutput)
	assert.Equal(t, "Title: An open task\n\nDescription:\nMake the requested change.\n\nAcceptance criteria:\nThe change is ready for review.", scope["requirements"])
	assert.Equal(t, checkout.initial, scope["baseline"].(map[string]any)["commit"])
	assert.Equal(t, repaired, scope["revision"].(map[string]any)["commit"])
	assert.Equal(t, initial, scope["delta_from"].(map[string]any)["commit"])
}

func TestIntegrationWorkflowAgentContextUsesLastReviewedRevisionPerReviewer(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	f.options.Environment["ORPHEUS_EXPERIMENT_REVIEW_SCOPE"] = "incremental"
	id, checkout, a := f.withOperatorReviewCommit()
	f.options.Environment["ORPHEUS_EXPERIMENT_REVIEW_SCOPE"] = "full" // Resume uses the captured selection.
	f.configureReviewPipeline("standard", []reviewphase.Step{
		{Kind: reviewphase.KindAgentReview, Name: "correctness"},
		{Kind: reviewphase.KindAgentReview, Name: "usability"},
	})
	approve := semanticAgentOutcome{captureContext: true}
	sendBack := semanticAgentOutcome{captureContext: true, verdict: "send-back"}
	repair := aRepairCompletion()
	f.reviewers(approve, sendBack)
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair, mutateCandidate: func() { checkout.write("filters.conf", "B\n") }})
	f.reviewers(sendBack)
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair, mutateCandidate: func() { checkout.write("filters.conf", "C\n") }})
	f.reviewers(approve, approve)

	f.run("", "task", "run", id)

	saved, _ := f.loadFinalTask(id)
	c := saved.Runs[2].Completion.Commit
	b := checkout.commits[c].parent
	require.Equal(t, a, checkout.commits[b].parent)
	var reviews []string
	for _, output := range f.agent.contexts {
		if strings.Contains(output, "**Purpose:** review") {
			reviews = append(reviews, output)
		}
	}
	require.Len(t, reviews, 5)
	for _, output := range reviews[:2] {
		assertReviewAgentContract(t, output, id)
	}
	for i, want := range []struct{ step, previous, current string }{
		{"correctness", a, b},
		{"correctness", b, c},
		{"usability", a, c},
	} {
		output := reviews[i+2]
		assert.Contains(t, output, "(`"+want.step+"`)")
		assert.Contains(t, output, "git diff "+want.previous+" "+want.current)
		assert.Contains(t, output, "git diff "+checkout.initial+" "+want.current)
		assert.Contains(t, output, "report findings outside the incremental diff")
		assert.NotContains(t, output, "Cover the complete change set")
		assert.NotContains(t, output, "Any repair delta is additional context")
	}

	args := reviewScopeRead(t, reviews[4], []string{"task", "show", "review", id, "3", "--workflow", "1", "--json"})
	shown, _ := f.mustExecute(args...)
	scope := reviewScopeJSON(t, shown)
	assert.Equal(t, checkout.initial, workflowJSONObject(t, scope["baseline"])["commit"])
	assert.Equal(t, c, workflowJSONObject(t, scope["revision"])["commit"])
	assert.Equal(t, b, workflowJSONObject(t, scope["delta_from"])["commit"], "reviewer guidance must not replace the retained repair delta")
}

func assertReviewAgentContract(t *testing.T, output, id string) {
	t.Helper()
	for _, want := range []string{
		"Strictly read-only", "do not edit files, stage changes, commit", "Preserve your configured reviewer focus and supplemental instructions",
		"Cover the complete change set within that focus", "This read is required", "Any repair delta is additional context, not a substitute",
		"do not guess the scope", "orpheus agent thread --help", "--body-file` outside the checkout",
		"orpheus agent review verdict approve", "orpheus agent review verdict send-back", "The first verdict is final",
		"orpheus task show thread " + id + " --workflow 1 --json",
		"orpheus task show thread " + id + " <thread-id> --workflow 1 --json",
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

func TestIntegrationWorkflowAgentContextResolvesRepoRootSubdirectoryTargets(t *testing.T) {
	for _, tc := range []struct {
		name               string
		branch             string
		cwdRel             string
		wantDefaultWarning bool
	}{
		{name: "main", branch: "main", cwdRel: filepath.Join("cmd", "orpheus"), wantDefaultWarning: true},
		{name: "task branch", branch: "orpheus/op-1", cwdRel: filepath.Join("internal", "cli"), wantDefaultWarning: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t)
			repo := ownershipAuthoringRepo()
			backend := newOwnershipAuthoringBackend(taskmodel.Task{
				ID:        "op-1",
				Title:     "Repo root target",
				Status:    taskmodel.StatusInProgress,
				Priority:  2,
				IssueType: taskmodel.IssueTypeTask,
				Metadata: taskmodel.Metadata{
					taskmodel.MetadataBranch:   tc.branch,
					taskmodel.MetadataWorktree: repo.Path,
				},
			})
			setupOwnershipAuthoringWorkflow(t, f, repo, backend)
			_, err := workfixture.NewStore(f.paths).SeedImplementation("alpha", "op-1", implementation.Reservation{
				Context: &workmodel.WorkContext{
					Directory:     repo.Path,
					TaskBranch:    tc.branch,
					CheckpointRef: "refs/orpheus/fixture-baseline",
					Baseline:      workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"},
				},
				Agent:    "recorder",
				Branch:   tc.branch,
				Worktree: repo.Path,
			})
			require.NoError(t, err)
			f.options.AgentWorkingDirectory = filepath.Join(repo.Path, tc.cwdRel)
			setWorkflowEnvironment(t, f, "ORPHEUS_WORKFLOW", "0")
			setWorkflowEnvironment(t, f, "ORPHEUS_PHASE", "1")
			setWorkflowEnvironment(t, f, "ORPHEUS_REPO_ID", "alpha")
			setWorkflowEnvironment(t, f, "ORPHEUS_TASK_ID", "op-1")
			setWorkflowEnvironment(t, f, "ORPHEUS_WORKTREE", repo.Path)
			setWorkflowEnvironment(t, f, "ORPHEUS_BRANCH", tc.branch)

			stdout, stderr := f.mustExecute("agent", "context")

			assert.Empty(t, stderr)
			assert.Contains(t, stdout, "- **Task:** `op-1` | Repo root target")
			if tc.wantDefaultWarning {
				assert.Contains(t, stdout, "recorded default-branch context needs operator repair before publication")
			} else {
				assert.NotContains(t, stdout, "recorded default-branch context needs operator repair before publication")
			}
		})
	}
}

// Context must not disclose instructions to a stale or misdirected child.
func TestIntegrationWorkflowAgentContextRequiresTheActiveOwnerAndCheckout(t *testing.T) {
	for _, tc := range []struct{ field, value, want string }{
		{"ORPHEUS_WORKFLOW", "", "ORPHEUS_WORKFLOW"}, {"ORPHEUS_WORKFLOW", "null", "ORPHEUS_WORKFLOW"}, {"ORPHEUS_WORKFLOW", "-1", "ORPHEUS_WORKFLOW"},
		{"ORPHEUS_WORKFLOW", "1", "active last work"}, {"ORPHEUS_PHASE", "", "ORPHEUS_PHASE"}, {"ORPHEUS_PHASE", "0", "active last work"},
		{"ORPHEUS_STEP_INDEX", "0", "workflow-owned address"}, {"ORPHEUS_BRANCH_SYNC_INDEX", "0", "workflow-owned address"}, {"ORPHEUS_WORKTREE", "/another", "ORPHEUS_WORKTREE"},
		{"cwd", "/outside", "outside the worktree"}, {"closed", "", "task op-1 is closed"}, {"metadata", "other", "inconsistent Orpheus metadata"},
		{"metadata", "main", "does not match taskstate target"}, {"local_default_backend_branch", "feature/Original-branch", `metadata target "feature/Original-branch"`},
		{"taskstate_target", "/fixture/manual-worktree", "does not match an expected workflow target"},
		{"exited", "", "active last work"}, {"absent", "", "load task op-1 in repo alpha"},
	} {
		t.Run(tc.field+"="+tc.value, func(t *testing.T) {
			f := newCommandWorkflow(t)
			var backend *ownershipAuthoringBackend
			switch tc.field {
			case "taskstate_target":
				repo := ownershipAuthoringRepo()
				expectedWorktree, err := f.paths.DataPath("repos/alpha/worktrees/op-1")
				require.NoError(t, err)
				backend = newOwnershipAuthoringBackend(taskmodel.Task{
					ID:        "op-1",
					Title:     "Render context",
					Status:    taskmodel.StatusInProgress,
					Priority:  2,
					IssueType: taskmodel.IssueTypeTask,
					Metadata: taskmodel.Metadata{
						taskmodel.MetadataBranch:   "orpheus/op-1",
						taskmodel.MetadataWorktree: expectedWorktree,
					},
				})
				setupOwnershipAuthoringWorkflow(t, f, repo, backend)
				_, err = workfixture.NewStore(f.paths).SeedImplementation("alpha", "op-1", implementation.Reservation{
					Context: &workmodel.WorkContext{
						Directory:     tc.value,
						TaskBranch:    "orpheus/op-1",
						CheckpointRef: "refs/orpheus/fixture-baseline",
						Baseline:      workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"},
					},
					Agent:    "recorder",
					Branch:   "orpheus/op-1",
					Worktree: tc.value,
				})
				require.NoError(t, err)
				f.options.AgentWorkingDirectory = tc.value
				setWorkflowEnvironment(t, f, "ORPHEUS_WORKFLOW", "0")
				setWorkflowEnvironment(t, f, "ORPHEUS_PHASE", "1")
				setWorkflowEnvironment(t, f, "ORPHEUS_REPO_ID", "alpha")
				setWorkflowEnvironment(t, f, "ORPHEUS_TASK_ID", "op-1")
				setWorkflowEnvironment(t, f, "ORPHEUS_WORKTREE", tc.value)
				setWorkflowEnvironment(t, f, "ORPHEUS_BRANCH", "orpheus/op-1")
			case "local_default_backend_branch":
				repo := ownershipAuthoringRepo()
				repo.BranchTemplate = "changed/{{task_title}}"
				backend = newOwnershipAuthoringBackend(taskmodel.Task{
					ID:        "op-1",
					Title:     "Original branch",
					Status:    taskmodel.StatusInProgress,
					Priority:  2,
					IssueType: taskmodel.IssueTypeTask,
					Metadata: taskmodel.Metadata{
						taskmodel.MetadataBranch:   tc.value,
						taskmodel.MetadataWorktree: repo.Path,
					},
				})
				setupOwnershipAuthoringWorkflow(t, f, repo, backend)
				_, err := workfixture.NewStore(f.paths).SeedImplementation("alpha", "op-1", implementation.Reservation{
					Context: &workmodel.WorkContext{
						Directory:     repo.Path,
						TaskBranch:    "main",
						CheckpointRef: "refs/orpheus/fixture-baseline",
						Baseline:      workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"},
					},
					Agent:    "recorder",
					Branch:   "main",
					Worktree: repo.Path,
				})
				require.NoError(t, err)
				f.options.AgentWorkingDirectory = repo.Path
				setWorkflowEnvironment(t, f, "ORPHEUS_WORKFLOW", "0")
				setWorkflowEnvironment(t, f, "ORPHEUS_PHASE", "1")
				setWorkflowEnvironment(t, f, "ORPHEUS_REPO_ID", "alpha")
				setWorkflowEnvironment(t, f, "ORPHEUS_TASK_ID", "op-1")
				setWorkflowEnvironment(t, f, "ORPHEUS_WORKTREE", repo.Path)
				setWorkflowEnvironment(t, f, "ORPHEUS_BRANCH", "main")
			default:
				backend, _ = setupOwnershipAgentImplementation(t, f, true, nil)
			}
			store := workfixture.NewStore(f.paths)
			item := backend.task("op-1")
			switch tc.field {
			case "taskstate_target", "local_default_backend_branch":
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
			if tc.field == "taskstate_target" {
				assert.ErrorContains(t, err, "inconsistent taskstate target")
			}
			if tc.field == "local_default_backend_branch" {
				assert.ErrorContains(t, err, "does not match taskstate target")
				assert.NotContains(t, err.Error(), "inconsistent Orpheus metadata", "backend-recorded branch must take precedence over changed branch template after local default")
			}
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
