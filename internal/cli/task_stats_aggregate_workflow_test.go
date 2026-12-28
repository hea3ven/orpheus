//go:build workflow

package cli_test

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/mattn/go-runewidth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskStatsAggregateSixTaskReconciliationAcrossAllSevenViews(t *testing.T) {
	t.Parallel()
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	fixture.options.Dependencies.Now = func() time.Time { return workflowTime("2026-07-15T12:00:00Z") }

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	tasks, states := buildSpecSixTaskWeekFixture(t, repo)
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: tasks}})
	for _, snap := range states {
		saveReaderHistory(t, fixture, snap)
	}

	windowArgs := []string{"--from", "2026-07-06", "--to", "2026-07-12"}

	// 0. Default weekly recap (compact + detail) reconciles with throughput, consumption, and review on the same selection.
	recap, stderr := fixture.mustExecute(append([]string{"task", "stats", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, recap, 80)
	is.Contains(recap, "Recap · completed tasks · UTC · by completion week")
	is.Regexp(`(?m)^2026-W28\s+6\s+42m\s+2/6\s+100k\s+\$2\.00$`, recap)
	is.Contains(recap, "Flow is median launch to closure. Estimated USD, not invoices.")
	is.NotContains(recap, "Flow: 2026-W28", "complete W28 flow needs no coverage warning")
	is.NotContains(recap, "Tokens: 2026-W28", "complete W28 tokens needs no coverage warning")
	is.NotContains(recap, "Cost: 2026-W28", "complete W28 cost needs no coverage warning")
	is.Contains(recap, "--detail  2026-W28")
	is.Contains(recap, "Flow mean 42m · median 42m · p75 50m · 6/6")
	is.Contains(recap, "Full mean 18h40m · median 18h · p75 24h · 6/6")
	is.Contains(recap, "Agent mean 15m · median 14m · p75 18m · 5/6")
	is.Contains(recap, "Tokens 600k (600000) known · mean 100k · median 100k · p75 120k · 6/6")
	is.Contains(recap, "Cost $12.00 known · mean $2.00 · median $2.00 · p75 $2.40 · 6/6")
	is.Contains(strings.Join(strings.Fields(recap), " "), "Reviewed 6/6 · first pass 3/6 · repaired 2/6 · repair cycles 2 total")

	// 1. Throughput (compact + detail)
	throughput, stderr := fixture.mustExecute(append([]string{"task", "stats", "--view", "throughput", "--group", "week", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, throughput, 80)
	is.Contains(throughput, "Throughput · completed tasks · UTC · by completion week")
	is.NotContains(throughput, "Estimated USD", "throughput does not display money")
	is.Regexp(`(?m)^2026-W28\s+6\s+18h\s+42m\s+14m\s+50m$`, throughput)
	is.Contains(throughput, "Agent: 2026-W28 5/6.")
	is.Contains(throughput, "--detail  2026-W28")
	is.Regexp(`(?m)^Full task\s+\S+\s+18h\s+24h\s+6/6$`, throughput)
	is.Regexp(`(?m)^Workflow\s+\S+\s+42m\s+50m\s+6/6$`, throughput)
	is.Regexp(`(?m)^Working\s+\S+\s+24m\s+30m\s+5/6$`, throughput)
	is.Regexp(`(?m)^  Agent\s+\S+\s+14m\s+18m\s+5/6$`, throughput)
	is.Regexp(`(?m)^  Tools\s+\S+\s+10m\s+12m\s+5/6$`, throughput)
	is.Regexp(`(?m)^Review intervals\s+\S+\s+10m\s+12m\s+6/6$`, throughput)

	// 2. Consumption (compact + detail)
	consumption, stderr := fixture.mustExecute(append([]string{"task", "stats", "--view", "consumption", "--group", "week", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, consumption, 80)
	is.Regexp(`(?m)^2026-W28\s+6\s+600k\s+100k\s+\$12\.00\s+\$2\.00$`, consumption)
	is.Contains(consumption, "Estimated USD, not invoices.")
	is.Regexp(`(?m)^Implementation\s+6\s+8\s+420k\s+\$8\.40$`, consumption)
	is.Regexp(`(?m)^AI review\s+5\s+8\s+170k\s+\$3\.40$`, consumption)
	is.Regexp(`(?m)^Sync conflict\s+1\s+1\s+10k\s+\$0\.20$`, consumption)
	is.Regexp(`(?m)^All roles\s+6\s+17\s+600k\s+\$12\.00$`, consumption)

	// 3. Implementation (compact + detail)
	implementation, stderr := fixture.mustExecute(append([]string{"task", "stats", "--view", "implementation", "--group", "week", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, implementation, 80)
	is.Regexp(`(?m)^2026-W28\s+6\s+6\s+23m\s+18m\s+0\s+\$1\.40$`, implementation)
	is.Contains(implementation, "Build working: 2026-W28 5/6.")
	is.Contains(implementation, "Implementation attempts 8 · failed 0 · interrupted 0 · built 6/6")
	is.Contains(implementation, "Handoff mean")
	is.Contains(implementation, "median 23m · p75 32m · 6/6")
	is.Contains(implementation, "Build tokens 420k (420000) known · mean 70k")
	is.Contains(implementation, "Build cost $8.40 known · mean $1.40")

	// 4. Review (compact + detail)
	review, stderr := fixture.mustExecute(append([]string{"task", "stats", "--view", "review", "--group", "week", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, review, 80)
	is.Regexp(`(?m)^2026-W28\s+6\s+6\s+10m\s+3/6\s+2/6\s+1$`, review)
	is.Contains(review, "Attempts 9 · blocked 2 · operational failures 1 · aborted 0 · paused 0")
	is.Contains(review, "AI-reviewed tasks 5 · manual-only 1 · repeat reviews 3")
	is.Contains(review, "repair cycles 2 total")
	is.Contains(review, "AI review tokens 170k (170000) known · mean 34k")
	is.Contains(review, "AI review cost $3.40 known · mean $0.68")

	// 5. Implementation model (compact + detail, explicit week)
	implModel, stderr := fixture.mustExecute(append([]string{"task", "stats", "--view", "implementation-model", "--group", "week", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, implModel, 80)
	is.Regexp(`(?m)^gpt-5@codex:h\s+2\s+45m\s+16m\s+110k\s+\$2\.20$`, implModel)
	is.Regexp(`(?m)^gpt-5@codex:xh\s+1\s+54m\s+22m\s+140k\s+\$2\.80$`, implModel)
	is.Regexp(`(?m)^gpt-5@pi:h\s+1\s+30m\s+12m\s+80k\s+\$1\.60$`, implModel)
	is.Regexp(`(?m)^gpt-5-mini\s+1\s+36m\s+10m\s+60k\s+\$1\.20$`, implModel)
	is.Regexp(`(?m)^mixed\s+1\s+44m\s+-\s+100k\s+\$2\.00$`, implModel)
	is.NotContains(implModel, "claude-sonnet", "mixed task usage must stay on mixed row, never spawn a zero-task model row")
	is.Contains(implModel, "Agent: mixed 0/1.")
	is.Contains(implModel, "h high, xh extra high.")
	is.Contains(implModel, "Model gpt-5 · codex · high")
	is.Contains(implModel, "Build-only (2/2 tasks, 3 execs)")
	is.Contains(implModel, "mean 75k")
	is.Contains(implModel, "mean $1.50")

	// Trailing empty period in a multi-week model view must still emit the cost disclaimer and effort legend.
	trailingEmpty, stderr := fixture.mustExecute("task", "stats", "--view", "implementation-model", "--group", "week", "--from", "2026-07-06", "--to", "2026-07-19")
	is.Empty(stderr)
	assertMaxDisplayWidth(t, trailingEmpty, 80)
	is.Contains(trailingEmpty, "2026-W29 (partial) · 0 completed tasks")
	is.Contains(trailingEmpty, "Estimated USD. Observed mix, not controlled benchmarks.")
	is.Contains(trailingEmpty, "h high, xh extra high.")

	// 6. Reviewer model (compact + detail, explicit week)
	revModel, stderr := fixture.mustExecute(append([]string{"task", "stats", "--view", "reviewer-model", "--group", "week", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, revModel, 80)
	is.Regexp(`(?m)^gpt-5\.5\s+5\s+44m\s+16m\s+108k\s+\$2\.16$`, revModel)
	is.Regexp(`(?m)^manual\s+1\s+36m\s+10m\s+60k\s+\$1\.20$`, revModel)
	is.Contains(revModel, "Agent: gpt-5.5 4/5.")
	is.Contains(revModel, "Model openai-codex/gpt-5.5 · pi · default")
	is.Contains(revModel, "AI review (5/5 tasks, 8 execs)")
	is.Contains(revModel, "AI review: not applicable (0/1 tasks)")

	// 7. Model pair (compact + detail, explicit week)
	pairModel, stderr := fixture.mustExecute(append([]string{"task", "stats", "--view", "model-pair", "--group", "week", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, pairModel, 80)
	is.Regexp(`(?m)^gpt-5@codex:h\s+gpt-5\.5\s+2\s+45m\s+16m\s+\$2\.20$`, pairModel)
	is.Regexp(`(?m)^gpt-5@codex:xh\s+gpt-5\.5\s+1\s+54m\s+22m\s+\$2\.80$`, pairModel)
	is.Regexp(`(?m)^gpt-5@pi:h\s+gpt-5\.5\s+1\s+30m\s+12m\s+\$1\.60$`, pairModel)
	is.Regexp(`(?m)^gpt-5-mini\s+manual\s+1\s+36m\s+10m\s+\$1\.20$`, pairModel)
	is.Regexp(`(?m)^mixed\s+gpt-5\.5\s+1\s+44m\s+-\s+\$2\.00$`, pairModel)
	is.Contains(pairModel, "Agent: mixed + gpt-5.5 0/1.")
	is.Contains(pairModel, "Implementer gpt-5 · codex · high")
	is.Contains(pairModel, "Reviewer openai-codex/gpt-5.5 · pi · default")
	is.Contains(pairModel, "Whole-task cost $4.40 known · mean $2.20")
	is.Contains(pairModel, "First pass 1/2 · repaired 1/2 · 1 cycles")
}

func TestIntegrationWorkflowTaskStatsAggregateSelectionCalendarAndPartialPeriods(t *testing.T) {
	t.Parallel()
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	fixture.options.Dependencies.Now = func() time.Time { return workflowTime("2026-07-15T12:00:00Z") } // Wed of 2026-W29

	repos := saveTaskWorkflowRepos(t, fixture,
		taskWorkflowRepoSpec("alpha", "Alpha", "op"),
		taskWorkflowRepoSpec("beta", "Beta", "bt"),
	)

	// Task op-boundary: $3 Sunday (2026-07-05, W27) + $1 Monday (2026-07-06, W28), closed Monday W28.
	boundaryClosed := workflowTime("2026-07-06T12:00:00Z")
	boundarySnap := newStatsWork(t, "alpha", "op-boundary", repos["alpha"], []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: workflowTime("2026-07-05T22:00:00Z"), doneAt: workflowTime("2026-07-05T22:10:00Z"), tokens: 150_000, costMicroUSD: 3_000_000, workMin: 10, toolMin: 4},
		{harness: "codex", model: "gpt-5", start: workflowTime("2026-07-06T10:00:00Z"), doneAt: workflowTime("2026-07-06T10:05:00Z"), tokens: 50_000, costMicroUSD: 1_000_000, workMin: 5, toolMin: 2},
	}, nil, nil, &boundaryClosed)

	// Cancelled task with an old closure event -> must be excluded.
	cancelledClosed := workflowTime("2026-07-07T12:00:00Z")
	cancelledSnap := newStatsWork(t, "alpha", "op-cancelled", repos["alpha"], []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: workflowTime("2026-07-07T10:00:00Z"), doneAt: workflowTime("2026-07-07T10:10:00Z"), tokens: 90_000, costMicroUSD: 9_000_000},
	}, nil, nil, &cancelledClosed)

	// Identical task ID "op-1" in BOTH alpha and beta -> both counted, no collision!
	// Alpha op-1 has finalization closure on 2026-06-24 (W26) overriding source ClosedAt on 2026-07-01 (W27).
	alphaFinClose := workflowTime("2026-06-24T12:00:00Z")
	alphaOp1Snap := newStatsWork(t, "alpha", "op-1", repos["alpha"], []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: workflowTime("2026-06-24T11:00:00Z"), doneAt: workflowTime("2026-06-24T11:20:00Z"), tokens: 40_000, costMicroUSD: 1_000_000},
	}, nil, nil, &alphaFinClose)

	// Beta op-1 uses CompletedAt fallback on 2026-06-25 (W26), no Orpheus executions.
	betaCompletedAt := workflowTime("2026-06-25T15:00:00Z")

	// Closed task with only agent done (no closure timestamp anywhere) -> counted in Excluded, not in periods.
	noDateSnap := newStatsWork(t, "alpha", "op-nodate", repos["alpha"], []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: workflowTime("2026-07-08T10:00:00Z"), doneAt: workflowTime("2026-07-08T10:10:00Z"), tokens: 10_000, costMicroUSD: 200_000},
	}, nil, nil, nil)

	withWorkflowSources(t, fixture, map[string]taskSourceResult{
		repos["alpha"]: {tasks: []taskmodel.Task{
			taskWFTask("op-boundary", "Boundary", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-06T12:00:00Z")),
			taskWFTask("op-cancelled", "Cancelled", taskmodel.StatusCancelled, taskmodel.IssueTypeTask, taskWFClosed("2026-07-07T12:00:00Z")),
			taskWFTask("op-open", "Open", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFClosed("2026-07-07T12:00:00Z")),
			taskWFTask("op-inprog", "InProg", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFClosed("2026-07-07T12:00:00Z")),
			taskWFTask("op-blocked", "Blocked", taskmodel.StatusBlocked, taskmodel.IssueTypeTask, taskWFClosed("2026-07-07T12:00:00Z")),
			taskWFTask("op-unknown", "Unknown", taskmodel.StatusUnknown, taskmodel.IssueTypeTask, taskWFClosed("2026-07-07T12:00:00Z")),
			taskWFTask("op-1", "Alpha dup", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-01T12:00:00Z")),
			taskWFTask("op-nodate", "No close date", taskmodel.StatusClosed, taskmodel.IssueTypeTask),
		}},
		repos["beta"]: {tasks: []taskmodel.Task{
			{ID: "op-1", Title: "Beta dup", Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask, CompletedAt: &betaCompletedAt},
		}},
	})
	saveReaderHistory(t, fixture, boundarySnap)
	saveReaderHistory(t, fixture, cancelledSnap)
	saveReaderHistory(t, fixture, alphaOp1Snap)
	saveReaderHistory(t, fixture, noDateSnap)

	// Default 4-week window (2026-06-22 to 2026-07-15): W26 (2 tasks: 1 with execs, 1 without), W27 (0 gap!), W28 (1 task, $4), W29 (0 partial!)
	out, stderr := fixture.mustExecute("task", "stats", "--view", "consumption", "--detail")
	is.Empty(stderr)
	is.Contains(out, "Window: 2026-06-22 to 2026-07-15 (default 4 weeks)")
	is.Contains(out, "Excluded: 1 closed task without completion date.")
	is.Regexp(`(?m)^2026-W26\s+2\s+40k\s+40k\s+\$1\.00\s+\$1\.00$`, out)
	is.Regexp(`(?m)^2026-W27\s+0\s+-\s+-\s+-\s+-$`, out, "Sunday execution must not leak into W27; W27 preserved as zero gap")
	is.Regexp(`(?m)^2026-W28\s+1\s+200k\s+200k\s+\$4\.00\s+\$4\.00$`, out, "Monday closure gets full $4 across Sunday+Monday")
	is.Regexp(`(?m)^2026-W29\s+0\s+-\s+-\s+-\s+-$`, out)
	is.Contains(out, "2026-W29 partial.")
	is.Contains(out, "2026-W26 1/2 (1 with execs)")
	// In W26 detail, All roles Tasks counts participating tasks (1), matching role rows, while coverage preserves "; 2 done".
	w26DetailIdx := strings.Index(out, "--detail  2026-W26")
	w28DetailIdx := strings.Index(out, "--detail  2026-W28")
	require.Greater(t, w26DetailIdx, 0)
	require.Greater(t, w28DetailIdx, w26DetailIdx)
	w26Detail := out[w26DetailIdx:w28DetailIdx]
	is.Regexp(`(?m)^Implementation\s+1\s+1\s+40k\s+\$1\.00$`, w26Detail)
	is.Regexp(`(?m)^All roles\s+1\s+1\s+40k\s+\$1\.00$`, w26Detail)
	is.Contains(strings.Join(strings.Fields(w26Detail), " "), "1/1 with executions; 2 done")

	// Pooled --group all computes true individual-task mean: ($1 + $4) / 2 = $2.50, tokens (40k + 200k) / 2 = 120k (2 tasks with execs, 3 completed)
	pooled, stderr := fixture.mustExecute("task", "stats", "--view", "consumption", "--group", "all", "--from", "2026-06-22", "--to", "2026-07-12")
	is.Empty(stderr)
	is.Regexp(`(?m)^All\s+3\s+240k\s+120k\s+\$5\.00\s+\$2\.50$`, pooled)

	// Open upper bound (--from only): starts at W26, ends at last observed W28 (no fabricated W29!).
	openUpper, stderr := fixture.mustExecute("task", "stats", "--view", "throughput", "--from", "2026-06-23")
	is.Empty(stderr)
	is.Contains(openUpper, "Window: from 2026-06-23")
	is.Contains(openUpper, "2026-W26 partial.")
	is.NotContains(openUpper, "2026-W29", "open upper bound must not manufacture periods beyond observed history")

	// Open lower bound (--to only): starts at earliest observed W26, ends at W28 (partial because truncated on 2026-07-08).
	openLower, stderr := fixture.mustExecute("task", "stats", "--view", "throughput", "--to", "2026-07-08")
	is.Empty(stderr)
	is.Contains(openLower, "Window: through 2026-07-08")
	is.Contains(openLower, "2026-W28 partial.")
	is.NotContains(openLower, "2026-W25")

	// Partial source and task-state failures: alpha has one readable task and one corrupt closed task while beta's source fails.
	// stdout keeps alpha's readable task (Done=1, never counting unreadable state as free work); stderr reports both failures; exit nonzero.
	writeMismatchedTaskState(t, fixture, "alpha", "op-corrupt")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{
		repos["alpha"]: {tasks: []taskmodel.Task{
			taskWFTask("op-boundary", "Boundary", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-06T12:00:00Z")),
			taskWFTask("op-corrupt", "Corrupt closed task", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-06T12:00:00Z")),
		}},
		repos["beta"]: {err: errors.New("beta source offline")},
	})
	partialOut, partialErr, err := fixture.execute("task", "stats", "--view", "consumption", "--from", "2026-07-06", "--to", "2026-07-12")
	require.Error(t, err)
	is.Regexp(`(?m)^2026-W28\s+1\s+200k\s+200k\s+\$4\.00\s+\$4\.00$`, partialOut, "unreadable task state must not be counted as free work")
	is.Contains(partialErr, "beta source offline")
	is.Contains(partialErr, "workflow document identity does not match alpha/op-corrupt")
}

func TestIntegrationWorkflowTaskStatsAggregateAttributionResetAndSpecialReviewers(t *testing.T) {
	t.Parallel()
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	closedW28 := workflowTime("2026-07-08T12:00:00Z")
	closedW29 := workflowTime("2026-07-14T12:00:00Z")

	// Reset task 1: W0 Review 1 blocked (NO follow-up in W0); Reset -> W1 Impl 1 + W1 Review 1 passed.
	// Must have 0 repair cycles, NOT first pass (W0 failed first pass), 0 repeat reviews!
	resetNoRepair := buildResetWork(t, repo, "op-reset-norepair", closedW28, false)
	// Reset task 2: W0 Review 1 blocked + 2 follow-up runs on same blocked review; Reset -> W1 Review 1 blocked + follow-up + W1 Review 2 passed.
	// Must have 2 distinct repair cycles (one in W0, one in W1), 1 repeat review (W1 has 2 reviews; W0 has 1), NOT first pass!
	resetTwoCycles := buildResetWork(t, repo, "op-reset-twocycles", closedW28, true)

	// Special reviewers + provider prefix collision + AI+manual participation + terminal sync conflict.
	checksOnly := newStatsWork(t, "alpha", "op-checks", repo, []statsRunSpec{
		{harness: "codex", model: "openai/gpt-5.5", start: workflowTime("2026-07-08T09:00:00Z"), doneAt: workflowTime("2026-07-08T09:10:00Z"), tokens: 50_000, costMicroUSD: 1_000_000},
	}, []statsReviewSpec{
		{kind: "check", start: workflowTime("2026-07-08T09:15:00Z"), end: workflowTime("2026-07-08T09:20:00Z"), passed: true},
	}, nil, &closedW28)

	unreviewed := newStatsWork(t, "alpha", "op-unreviewed", repo, []statsRunSpec{
		{harness: "codex", model: "azure/gpt-5.5", start: workflowTime("2026-07-08T09:00:00Z"), doneAt: workflowTime("2026-07-08T09:10:00Z"), tokens: 40_000, costMicroUSD: 800_000},
	}, nil, nil, nil)

	aiAndManual := newStatsWork(t, "alpha", "op-ai-manual", repo, []statsRunSpec{
		{harness: "pi", model: "openai-codex/gpt-5.6", start: workflowTime("2026-07-08T09:00:00Z"), doneAt: workflowTime("2026-07-08T09:10:00Z"), tokens: 60_000, costMicroUSD: 1_200_000},
	}, []statsReviewSpec{
		{kind: "agent+manual", harness: "pi", model: "openai-codex/gpt-5.6", start: workflowTime("2026-07-08T09:15:00Z"), end: workflowTime("2026-07-08T09:25:00Z"), tokens: 20_000, costMicroUSD: 400_000, passed: true},
	}, &statsSyncSpec{harness: "codex", model: "sync-model", start: workflowTime("2026-07-08T09:30:00Z"), end: workflowTime("2026-07-08T09:35:00Z"), tokens: 10_000, costMicroUSD: 200_000}, &closedW28)

	// W29 task uses gpt-5.6 on codex (whereas W28 used pi) -> BOTH weeks must show @pi / @codex consistently!
	week2HarnessVary := newStatsWork(t, "alpha", "op-w29", repo, []statsRunSpec{
		{harness: "codex", model: "openai-codex/gpt-5.6", start: workflowTime("2026-07-14T09:00:00Z"), doneAt: workflowTime("2026-07-14T09:10:00Z"), tokens: 50_000, costMicroUSD: 1_000_000},
	}, []statsReviewSpec{
		{kind: "agent-mixed-unknown", harness: "pi", model: "openai-codex/gpt-5.6", start: workflowTime("2026-07-14T09:15:00Z"), end: workflowTime("2026-07-14T09:25:00Z"), tokens: 10_000, costMicroUSD: 200_000, passed: true},
	}, nil, &closedW29)

	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{
		taskWFTask("op-reset-norepair", "Reset no repair", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-08T12:00:00Z")),
		taskWFTask("op-reset-twocycles", "Reset two cycles", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-08T12:00:00Z")),
		taskWFTask("op-checks", "Checks only", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-08T12:00:00Z")),
		taskWFTask("op-unreviewed", "Unreviewed", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-08T12:00:00Z")),
		taskWFTask("op-ai-manual", "AI+Manual", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-08T12:00:00Z")),
		taskWFTask("op-w29", "W29", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-14T12:00:00Z")),
	}}})
	for _, snap := range []workmodel.State{resetNoRepair, resetTwoCycles, checksOnly, unreviewed, aiAndManual, week2HarnessVary} {
		saveReaderHistory(t, fixture, snap)
	}

	// Verify reset review semantics (W28 only): 5 completed tasks, 4 reviewed (reset1, reset2, checks, ai+manual),
	// 2 first pass (checks, ai+manual — NEITHER reset task is first pass!), 1 repaired task (reset2 only), 2 repair cycles total, 1 repeat review!
	revOut, stderr := fixture.mustExecute("task", "stats", "--view", "review", "--group", "week", "--from", "2026-07-06", "--to", "2026-07-12", "--detail")
	is.Empty(stderr)
	is.Regexp(`(?m)^2026-W28\s+5\s+4\s+\S+\s+2/4\s+1/5\s+0$`, revOut)
	is.Contains(revOut, "checks-only 1 · repeat reviews 1")
	is.Contains(revOut, "repair cycles 2 total")

	// Verify provider collision keeps full prefix (openai/gpt-5.5 vs azure/gpt-5.5), unambiguous shortens (gpt-5.6),
	// and range-wide @harness qualifier applies consistently to BOTH W28 and W29!
	implOut, stderr := fixture.mustExecute("task", "stats", "--view", "implementation-model", "--group", "week", "--from", "2026-07-06", "--to", "2026-07-19", "--detail")
	is.Empty(stderr)
	is.Contains(implOut, "openai/gpt-5.5")
	is.Contains(implOut, "azure/gpt-5.5")
	is.Contains(implOut, "gpt-5.6@pi")
	is.Contains(implOut, "gpt-5.6@codex")
	// Sync conflict adds 10k / $0.20 to gpt-5.6@pi whole-task (60k + 20k + 10k = 90k, $1.80) without changing identity!
	is.Regexp(`(?m)^gpt-5\.6@pi\s+1\s+\S+\s+-\s+90k\s+\$1\.80$`, implOut)
	is.NotContains(implOut, "sync-model", "sync execution must not alter implementer identity")

	// Verify reviewer-model keeps manual, checks-only, unreviewed, mixed (known+unknown), and AI+manual participation!
	revModel, stderr := fixture.mustExecute("task", "stats", "--view", "reviewer-model", "--from", "2026-07-06", "--to", "2026-07-19", "--detail")
	is.Empty(stderr)
	is.Regexp(`(?m)^gpt-5\.6\s+1\s+`, revModel)
	is.Contains(revModel, "manual participation 1/1")
	is.Regexp(`(?m)^manual\s+2\s+`, revModel)
	is.Regexp(`(?m)^checks-only\s+1\s+`, revModel)
	is.Regexp(`(?m)^unreviewed\s+1\s+`, revModel)
	is.Regexp(`(?m)^mixed\s+1\s+`, revModel, "known + unknown AI reviewer steps must become mixed, not collapse to known")
}

func TestIntegrationWorkflowTaskStatsAggregateMissingPartialZeroAndCostBases(t *testing.T) {
	t.Parallel()
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	// Task A: $2.00 API-equivalent (complete), 100k tokens, 10m working.
	taskA := newStatsWork(t, "alpha", "op-a", repo, []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: workflowTime("2026-07-08T10:00:00Z"), doneAt: workflowTime("2026-07-08T10:15:00Z"), tokens: 100_000, costMicroUSD: 2_000_000, costKind: workmodel.UsageCostKindEstimatedAPIEquivalent, workMin: 10, toolMin: 4},
	}, nil, nil, nil)

	// Task B: run 1 has $1.00 Pi-reported + 50k tokens; run 2 has unknown cost (nil) + 50k tokens + interrupted (NOT failed!) + missing handoff.
	// Together with Task A: Known cost = $3.00* (partial), Mean cost = $2.00 (1/2 complete), Tokens = 200k known / 100k mean (2/2 complete!).
	taskB := newStatsWork(t, "alpha", "op-b", repo, []statsRunSpec{
		{harness: "pi", model: "gpt-5", start: workflowTime("2026-07-08T10:00:00Z"), doneAt: workflowTime("2026-07-08T10:10:00Z"), tokens: 50_000, costMicroUSD: 1_000_000, costKind: workmodel.UsageCostKindPiReportedEstimated, workMin: 5, toolMin: 2},
		{harness: "pi", model: "gpt-5", start: workflowTime("2026-07-08T10:20:00Z"), interrupted: true, tokens: 50_000, costMicroUSD: -1},
	}, nil, nil, nil)

	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{
		taskWFTask("op-a", "Complete", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-08T12:00:00Z")),
		taskWFTask("op-b", "Partial", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-08T12:00:00Z")),
	}}})
	saveReaderHistory(t, fixture, taskA)
	saveReaderHistory(t, fixture, taskB)

	out, stderr := fixture.mustExecute("task", "stats", "--view", "consumption", "--group", "week", "--from", "2026-07-06", "--to", "2026-07-12", "--detail")
	is.Empty(stderr)
	is.Regexp(`(?m)^2026-W28\s+2\s+200k\s+100k\s+\$3\.00\*\s+\$2\.00$`, out, "partial subtotal $3.00* must not distort mean $2.00; missing cost must not suppress tokens")
	is.Contains(out, "* partial subtotal.")
	is.Contains(out, "mixed (harness-reported + API-equivalent)")
	is.Contains(out, "Cost: 2026-W28 1/2.")
	is.Contains(out, "Whole-task cost $3.00 partial known · mean $2.00")

	// Implementation view distinguishes interrupted from failed and does not count missing handoff as failure.
	implOut, stderr := fixture.mustExecute("task", "stats", "--view", "implementation", "--group", "week", "--from", "2026-07-06", "--to", "2026-07-12", "--detail")
	is.Empty(stderr)
	is.Regexp(`(?m)^2026-W28\s+2\s+2\s+15m\s+10m\s+0\s+\$2\.00$`, implOut)
	is.Contains(implOut, "Implementation attempts 3 · failed 0 · interrupted 1 · built 2/2")
	is.Contains(implOut, "Handoff: 2026-W28 1/2.")

	// Explicit measured zero vs sub-cent / sub-second nonzero vs all-unknown execution (HasTotal == false)
	// plus failed implementation attempt and aborted/paused review attempts with missing FinishedAt.
	zeroSnap := newStatsWork(t, "alpha", "op-zero", repo, []statsRunSpec{
		{harness: "pi", model: "gpt-5", start: workflowTime("2026-07-09T11:00:00Z"), doneAt: workflowTime("2026-07-09T11:00:00Z"), tokens: 0, measuredZeroTokens: true, costMicroUSD: 0, costKind: workmodel.UsageCostKindPiReportedEstimated, zeroTiming: true},
	}, nil, nil, nil)
	tinySnap := newStatsWork(t, "alpha", "op-tiny", repo, []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: workflowTime("2026-07-10T11:00:00Z"), doneAt: workflowTime("2026-07-10T11:00:00Z").Add(250 * time.Millisecond), tokens: 42, costMicroUSD: 99, costKind: workmodel.UsageCostKindEstimatedAPIEquivalent, workMillis: 250, toolMillis: 50},
	}, nil, nil, nil)
	unmeasuredSnap := newStatsWork(t, "alpha", "op-unmeasured", repo, []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: workflowTime("2026-07-11T10:00:00Z"), failed: true, costMicroUSD: -1},
		{harness: "codex", model: "gpt-5", start: workflowTime("2026-07-11T10:15:00Z"), doneAt: workflowTime("2026-07-11T10:25:00Z"), costMicroUSD: -1},
	}, []statsReviewSpec{
		{kind: "aborted", start: workflowTime("2026-07-11T10:30:00Z"), end: workflowTime("2026-07-11T10:35:00Z")},
		{kind: "waiting-manual", start: workflowTime("2026-07-11T10:40:00Z")},
	}, nil, nil)
	autoPausedSnap := newStatsWork(t, "alpha", "op-auto-paused", repo, []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: workflowTime("2026-07-12T10:00:00Z"), doneAt: workflowTime("2026-07-12T10:10:00Z"), costMicroUSD: -1},
	}, []statsReviewSpec{
		{kind: "waiting-automated", start: workflowTime("2026-07-12T10:15:00Z"), end: workflowTime("2026-07-12T10:20:00Z")},
	}, nil, nil)

	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{
		taskWFTask("op-zero", "Zero", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-09T12:00:00Z")),
		taskWFTask("op-tiny", "Tiny", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-10T12:00:00Z")),
		taskWFTask("op-unmeasured", "Unmeasured", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-11T12:00:00Z")),
		taskWFTask("op-auto-paused", "Auto paused", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-12T12:00:00Z")),
	}}})
	saveReaderHistory(t, fixture, zeroSnap)
	saveReaderHistory(t, fixture, tinySnap)
	saveReaderHistory(t, fixture, unmeasuredSnap)
	saveReaderHistory(t, fixture, autoPausedSnap)

	consDaily, stderr := fixture.mustExecute("task", "stats", "--view", "consumption", "--group", "day", "--from", "2026-07-09", "--to", "2026-07-11", "--detail")
	is.Empty(stderr)
	is.Regexp(`(?m)^2026-07-09\s+1\s+0\s+0\s+\$0\.00\s+\$0\.00$`, consDaily, "measured zero must render as 0 and $0.00, not dashes")
	is.Regexp(`(?m)^2026-07-10\s+1\s+42\s+42\s+<\$0\.01\s+<\$0\.01$`, consDaily, "sub-cent nonzero must render as <$0.01, not $0.00")
	is.Regexp(`(?m)^2026-07-11\s+1\s+-\s+-\s+-\s+-$`, consDaily, "all-unknown execution must render dashes, never 0 or $0.00")
	is.Contains(consDaily, "Tokens: 2026-07-11 0/1.")
	is.Contains(consDaily, "Cost: 2026-07-11 0/1.")
	is.Contains(consDaily, "$0.000099")

	thruDaily, stderr := fixture.mustExecute("task", "stats", "--view", "throughput", "--group", "day", "--from", "2026-07-09", "--to", "2026-07-10")
	is.Empty(stderr)
	is.Regexp(`(?m)^2026-07-09\s+1\s+-\s+1h\s+0s\s+1h$`, thruDaily)
	is.Regexp(`(?m)^2026-07-10\s+1\s+-\s+1h\s+<1s\s+1h$`, thruDaily)

	// Failed implementation attempt counts in Fails and detail separately from interrupted.
	implFailOut, stderr := fixture.mustExecute("task", "stats", "--view", "implementation", "--group", "day", "--from", "2026-07-11", "--to", "2026-07-11", "--detail")
	is.Empty(stderr)
	is.Regexp(`(?m)^2026-07-11\s+1\s+1\s+-\s+-\s+1\s+-$`, implFailOut)
	is.Contains(implFailOut, "Implementation attempts 2 · failed 1 · interrupted 0 · built 1/1")

	// Aborted and paused review attempts (waiting_for_manual + waiting_for_automated_decision) keep distinct counts
	// and leave Review duration unknown ("-") when FinishedAt is absent.
	revOutcomeOut, stderr := fixture.mustExecute("task", "stats", "--view", "review", "--group", "week", "--from", "2026-07-11", "--to", "2026-07-12", "--detail")
	is.Empty(stderr)
	is.Regexp(`(?m)^2026-W28\s+2\s+2\s+-\s+0/2\s+0/2\s+0$`, revOutcomeOut)
	is.Contains(revOutcomeOut, "Review: 2026-W28 0/2.")
	is.Contains(revOutcomeOut, "Attempts 3 · blocked 0 · operational failures 0 · aborted 1 · paused 2")
}

func TestIntegrationWorkflowTaskStatsAggregateLayoutAndFlagValidation(t *testing.T) {
	t.Parallel()
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	longA := "enterprise-custom-provider/extremely-long-model-identifier-variant-alpha-2026"
	longB := "enterprise-custom-provider/extremely-long-model-identifier-variant-beta-2026"
	shortA := "extremely-long-model-identifier-variant-alpha-2026"
	shortB := "extremely-long-model-identifier-variant-beta-2026"
	snapA := newStatsWork(t, "alpha", "op-long-a", repo, []statsRunSpec{
		{harness: "antigravity", model: longA, start: workflowTime("2026-07-08T10:00:00Z"), doneAt: workflowTime("2026-07-08T10:15:00Z"), tokens: 100_000, costMicroUSD: 2_000_000},
	}, nil, nil, nil)
	snapB := newStatsWork(t, "alpha", "op-long-b", repo, []statsRunSpec{
		{harness: "antigravity", model: longB, start: workflowTime("2026-07-08T10:00:00Z"), doneAt: workflowTime("2026-07-08T10:20:00Z"), tokens: 80_000, costMicroUSD: 1_500_000},
	}, nil, nil, nil)
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{
		taskWFTask("op-long-a", "Long A", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-08T12:00:00Z")),
		taskWFTask("op-long-b", "Long B", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-08T12:00:00Z")),
	}}})
	saveReaderHistory(t, fixture, snapA)
	saveReaderHistory(t, fixture, snapB)

	// Default 80-col output wraps long model names without exceeding 80 columns, clipping text, or merging rows.
	wideOut, stderr := fixture.mustExecute("task", "stats", "--view", "implementation-model", "--from", "2026-07-06", "--to", "2026-07-12")
	is.Empty(stderr)
	is.Contains(wideOut, "pooled", "model views default to pooled grouping when --group is omitted")
	assertMaxDisplayWidth(t, wideOut, 80)
	wrappedRows := extractWrappedTableRows(t, wideOut, "Implementer")
	require.Len(t, wrappedRows, 2, "distinct long model IDs must stay on two separate rows")
	is.Equal(shortA, wrappedRows[0].firstCol)
	is.Regexp(`\b1\s+2h\s+-\s+100k\s+\$2\.00$`, wrappedRows[0].rest)
	is.Equal(shortB, wrappedRows[1].firstCol)
	is.Regexp(`\b1\s+2h\s+-\s+80k\s+\$1\.50$`, wrappedRows[1].rest)

	// Narrow 42-col terminal stacks rows cleanly without clipping identity headers or fields.
	originalOutputWidth := fixture.options.Dependencies.Terminal.OutputWidth
	fixture.options.Dependencies.Terminal.OutputWidth = func(io.Writer) (int, bool) { return 42, true }
	narrowOut, stderr := fixture.mustExecute("task", "stats", "--view", "model-pair", "--from", "2026-07-06", "--to", "2026-07-12")
	is.Empty(stderr)
	assertMaxDisplayWidth(t, narrowOut, 42)
	stackedBlocks := extractStackedBlocks(t, narrowOut, "Pooled · whole-task medians and mean estimated USD", 42)
	require.Len(t, stackedBlocks, 2)
	is.Equal(shortA+" + unreviewed", stackedBlocks[0].title)
	is.Contains(stackedBlocks[0].fields, "  Done: 1")
	is.Contains(stackedBlocks[0].fields, "  Flow: 2h")
	is.Contains(stackedBlocks[0].fields, "  Mean $: $2.00")
	is.Equal(shortB+" + unreviewed", stackedBlocks[1].title)
	is.Contains(stackedBlocks[1].fields, "  Done: 1")
	is.Contains(stackedBlocks[1].fields, "  Flow: 2h")
	is.Contains(stackedBlocks[1].fields, "  Mean $: $1.50")

	// Default bare / filter-only invocation selects recap by week; explicit --view throughput keeps throughput by week.
	fixture.options.Dependencies.Terminal.OutputWidth = originalOutputWidth
	defaultRecap, stderr := fixture.mustExecute("task", "stats", "--from", "2026-07-06", "--to", "2026-07-12", "--detail")
	is.Empty(stderr)
	is.Contains(defaultRecap, "Recap · completed tasks · UTC · by completion week")
	explicitThru, stderr := fixture.mustExecute("task", "stats", "--view", "throughput", "--from", "2026-07-06", "--to", "2026-07-12")
	is.Empty(stderr)
	is.Contains(explicitThru, "Throughput · completed tasks · UTC · by completion week")

	// Reject invalid flag combinations and bad inputs with actionable errors.
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"task id with --detail", []string{"task", "stats", "op-long-a", "--detail"}, "cannot be combined with a task id"},
		{"task id with --view", []string{"task", "stats", "op-long-a", "--view", "throughput"}, "cannot be combined with a task id"},
		{"multiple positional args", []string{"task", "stats", "op-long-a", "op-long-b"}, "accepts at most 1 arg(s)"},
		{"unknown view", []string{"task", "stats", "--view", "bogus"}, "unsupported stats view"},
		{"unsupported group", []string{"task", "stats", "--group", "quarter"}, "unsupported stats group"},
		{"malformed --from", []string{"task", "stats", "--from", "2026/07/01"}, "invalid --from date"},
		{"malformed --to", []string{"task", "stats", "--to", "not-a-date"}, "invalid --to date"},
		{"inverted range", []string{"task", "stats", "--from", "2026-07-10", "--to", "2026-07-01"}, "--from must be on or before --to"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := fixture.execute(tc.args...)
			require.Error(t, err)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

func TestIntegrationWorkflowTaskStatsBareRecapFiltersGroupingAndIncompleteData(t *testing.T) {
	t.Parallel()
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	fixture.options.Dependencies.Now = func() time.Time { return workflowTime("2026-07-15T12:00:00Z") } // Wed of 2026-W29

	repos := saveTaskWorkflowRepos(t, fixture,
		taskWorkflowRepoSpec("alpha", "Alpha", "op"),
		taskWorkflowRepoSpec("beta", "Beta", "bt"),
	)

	// W26 (alpha): op-w26-a built+repaired (Flow 30m, 40k tok, $1.00 API-eq); beta op-w26-b closed directly with no executions.
	cW26A := workflowTime("2026-06-24T12:00:00Z")
	sW26A := cW26A.Add(-30 * time.Minute)
	w26ASnap := newStatsWork(t, "alpha", "op-w26-a", repos["alpha"], []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: sW26A, doneAt: sW26A.Add(10 * time.Minute), tokens: 25_000, costMicroUSD: 600_000, costKind: workmodel.UsageCostKindEstimatedAPIEquivalent, workMin: 8, toolMin: 3},
		{harness: "codex", model: "gpt-5", start: sW26A.Add(18 * time.Minute), doneAt: sW26A.Add(24 * time.Minute), tokens: 15_000, costMicroUSD: 400_000, costKind: workmodel.UsageCostKindEstimatedAPIEquivalent, workMin: 6, toolMin: 2, followUpReviewIdx: 1},
	}, []statsReviewSpec{
		{kind: "manual", start: sW26A.Add(11 * time.Minute), end: sW26A.Add(15 * time.Minute), blocked: true},
		{kind: "manual", start: sW26A.Add(25 * time.Minute), end: sW26A.Add(28 * time.Minute), passed: true},
	}, nil, &cW26A)

	// W27: intentionally empty full week (0 tasks, NOT partial).

	// W28 (alpha):
	//   op-w28-a: Flow 1h, 100k tokens, $2.00 API-eq (complete).
	//   op-w28-b: Flow 2h, 100k tokens (50k+50k), $1.00 Pi-reported + unknown cost on 2nd run -> partial subtotal $3.00*, mean $2.00 (1/2 complete), mixed bases!
	cW28A := workflowTime("2026-07-08T12:00:00Z")
	w28ASnap := newStatsWork(t, "alpha", "op-w28-a", repos["alpha"], []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: cW28A.Add(-1 * time.Hour), doneAt: cW28A.Add(-45 * time.Minute), tokens: 100_000, costMicroUSD: 2_000_000, costKind: workmodel.UsageCostKindEstimatedAPIEquivalent, workMin: 10, toolMin: 4},
	}, nil, nil, &cW28A)

	cW28B := workflowTime("2026-07-09T12:00:00Z")
	w28BSnap := newStatsWork(t, "alpha", "op-w28-b", repos["alpha"], []statsRunSpec{
		{harness: "pi", model: "gpt-5", start: cW28B.Add(-2 * time.Hour), doneAt: cW28B.Add(-110 * time.Minute), tokens: 50_000, costMicroUSD: 1_000_000, costKind: workmodel.UsageCostKindPiReportedEstimated, workMin: 5, toolMin: 2},
		{harness: "pi", model: "gpt-5", start: cW28B.Add(-100 * time.Minute), interrupted: true, tokens: 50_000, costMicroUSD: -1},
	}, nil, nil, nil)

	// W29: empty current partial week.

	withWorkflowSources(t, fixture, map[string]taskSourceResult{
		repos["alpha"]: {tasks: []taskmodel.Task{
			taskWFTask("op-w26-a", "W26 built", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFCreated("2026-06-24T06:00:00Z"), taskWFClosed("2026-06-24T12:00:00Z")),
			taskWFTask("op-w28-a", "W28 complete", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFCreated("2026-07-08T00:00:00Z"), taskWFClosed("2026-07-08T12:00:00Z")),
			taskWFTask("op-w28-b", "W28 partial cost", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFCreated("2026-07-09T00:00:00Z"), taskWFClosed("2026-07-09T12:00:00Z")),
			taskWFTask("op-nodate", "No close date", taskmodel.StatusClosed, taskmodel.IssueTypeTask),
		}},
		repos["beta"]: {tasks: []taskmodel.Task{
			taskWFTask("bt-w26-b", "W26 manual close", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFCreated("2026-06-25T00:00:00Z"), taskWFClosed("2026-06-25T12:00:00Z")),
		}},
	})
	saveReaderHistory(t, fixture, w26ASnap)
	saveReaderHistory(t, fixture, w28ASnap)
	saveReaderHistory(t, fixture, w28BSnap)

	// 1. Bare `orpheus task stats` (zero args, zero flags): default 4-week recap distinguishing empty, partial, and incomplete weeks.
	bare, stderr := fixture.mustExecute("task", "stats")
	is.Empty(stderr)
	assertMaxDisplayWidth(t, bare, 80)
	is.Contains(bare, "Recap · completed tasks · UTC · by completion week")
	is.Contains(bare, "Window: 2026-06-22 to 2026-07-15 (default 4 weeks)")
	is.Contains(bare, "Excluded: 1 closed task without completion date.")
	is.Regexp(`(?m)^2026-W26\s+2\s+30m\s+1/2\s+40k\s+\$1\.00$`, bare)
	is.Regexp(`(?m)^2026-W27\s+0\s+-\s+-\s+-\s+-$`, bare, "empty full week shows 0 and dashes")
	is.Regexp(`(?m)^2026-W28\s+2\s+1h30m\s+0/2\s+100k\s+\$2\.00$`, bare)
	is.Regexp(`(?m)^2026-W29\s+0\s+-\s+-\s+-\s+-$`, bare, "empty current week shows 0 and dashes")
	is.Contains(bare, "2026-W29 partial.")
	is.NotContains(bare, "2026-W27 partial.")
	is.Contains(strings.Join(strings.Fields(bare), " "), "Cost bases: mixed (harness-reported + API-equivalent).")
	is.Contains(strings.Join(strings.Fields(bare), " "), "Flow: 2026-W26 1/2 (1 built).")
	is.Contains(strings.Join(strings.Fields(bare), " "), "Tokens: 2026-W26 1/2 (1 with execs).")
	is.Contains(strings.Join(strings.Fields(bare), " "), "Cost: 2026-W26 1/2 (1 with execs), 2026-W28 1/2.")

	// 2. Bare `orpheus task stats --detail` exposes exact totals, partial subtotal flag, distributions, and coverage.
	detailed, stderr := fixture.mustExecute("task", "stats", "--detail")
	is.Empty(stderr)
	assertMaxDisplayWidth(t, detailed, 80)
	is.Contains(detailed, "--detail  2026-W26")
	is.NotContains(detailed, "--detail  2026-W27")
	is.Contains(detailed, "--detail  2026-W28")
	is.NotContains(detailed, "--detail  2026-W29")
	flatDetail := strings.Join(strings.Fields(detailed), " ")
	is.Contains(flatDetail, "Flow mean 30m · median 30m · p75 30m · 1/1 built; 2 done")
	is.Contains(flatDetail, "Tokens 40k (40000) known · mean 40k · median 40k · p75 40k · 1/1 with executions; 2 done")
	is.Contains(flatDetail, "Cost $3.00 partial known · mean $2.00 · median $2.00 · p75 $2.00 · 1/2 · basis mixed (harness-reported + API-equivalent)")
	is.Contains(flatDetail, "Reviewed 1/2 · first pass 0/1 · repaired 1/2 · repair cycles 1 total")

	// 3. Pooled grouping (--group all) computes true individual-task means:
	// Tokens: (40k + 100k + 100k) / 3 = 80k (NOT (40k + 100k)/2 = 70k!).
	// Cost: ($1.00 + $2.00) / 2 = $1.50 (2 complete of 3 with execs, 4 done).
	// Flow: sorted [30m, 1h, 2h] -> median 1h (3 built of 4 done).
	pooled, stderr := fixture.mustExecute("task", "stats", "--group", "all", "--from", "2026-06-22", "--to", "2026-07-12")
	is.Empty(stderr)
	is.Contains(pooled, "Recap · completed tasks · UTC · pooled")
	is.Regexp(`(?m)^All\s+4\s+1h\s+1/4\s+80k\s+\$1\.50$`, pooled)

	// 4. Repository + date boundary truncation on recap marks truncated week partial and excludes beta.
	filtered, stderr := fixture.mustExecute("task", "stats", "--repo", "alpha", "--from", "2026-06-24", "--to", "2026-07-08")
	is.Empty(stderr)
	assertMaxDisplayWidth(t, filtered, 80)
	is.Contains(filtered, "Window: 2026-06-24 to 2026-07-08 · repo: alpha")
	is.Regexp(`(?m)^2026-W26\s+1\s+30m\s+1/1\s+40k\s+\$1\.00$`, filtered)
	is.Regexp(`(?m)^2026-W27\s+0\s+-\s+-\s+-\s+-$`, filtered)
	is.Regexp(`(?m)^2026-W28\s+1\s+1h\s+0/1\s+100k\s+\$2\.00$`, filtered)
	is.Contains(strings.Join(strings.Fields(filtered), " "), "2026-W26, 2026-W28 partial.")

	// 5. Direct single-task inspection remains reachable alongside bare recap.
	single, stderr := fixture.mustExecute("task", "stats", "op-w28-a")
	is.Empty(stderr)
	is.Contains(single, "Executions")
	is.Contains(single, "100000")

	// 6. Partial repo failure on bare `orpheus task stats` renders available recap on stdout, reports failure on stderr, and exits nonzero.
	withWorkflowSources(t, fixture, map[string]taskSourceResult{
		repos["alpha"]: {tasks: []taskmodel.Task{
			taskWFTask("op-w28-a", "W28 complete", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-08T12:00:00Z")),
		}},
		repos["beta"]: {err: errors.New("beta source offline")},
	})
	partialOut, partialErr, err := fixture.execute("task", "stats")
	require.Error(t, err)
	is.Regexp(`(?m)^2026-W28\s+1\s+1h\s+0/1\s+100k\s+\$2\.00$`, partialOut)
	is.Contains(partialErr, "beta source offline")
}

func assertMaxDisplayWidth(t *testing.T, text string, maxWidth int) {
	t.Helper()
	for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		w := runewidth.StringWidth(line)
		assert.LessOrEqualf(t, w, maxWidth, "line %d exceeds %d columns (%d): %q", i+1, maxWidth, w, line)
	}
}

type wrappedTableRow struct {
	firstCol string
	rest     string
}

func extractWrappedTableRows(t *testing.T, text string, headerPrefix string) []wrappedTableRow {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(line, headerPrefix) {
			start = i + 1
			break
		}
	}
	require.NotEqual(t, -1, start, "missing table header %q in:\n%s", headerPrefix, text)

	var rows []wrappedTableRow
	for _, line := range lines[start:] {
		if line == "" || strings.HasPrefix(line, "Agent:") || strings.HasPrefix(line, "Flow:") ||
			strings.HasPrefix(line, "Tokens:") || strings.HasPrefix(line, "Cost:") ||
			strings.HasPrefix(line, "Estimated USD") {
			break
		}
		fields := strings.Fields(line)
		if len(fields) > 1 {
			firstToken := fields[0]
			rows = append(rows, wrappedTableRow{
				firstCol: firstToken,
				rest:     strings.TrimSpace(line[len(firstToken):]),
			})
		} else if len(fields) == 1 && len(rows) > 0 {
			rows[len(rows)-1].firstCol += fields[0]
		}
	}
	return rows
}

type stackedBlock struct {
	title  string
	fields []string
}

func extractStackedBlocks(t *testing.T, text string, subtitle string, width int) []stackedBlock {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	start := -1
	for i := range lines {
		// Subtitle itself may wrap at narrow width; find the first line after the blank line following Window:.
		if strings.HasPrefix(lines[i], "Window:") {
			j := i + 1
			for j < len(lines) && lines[j] != "" {
				j++
			}
			// Skip blank line + wrapped subtitle lines.
			j++
			var seen strings.Builder
			for j < len(lines) && seen.Len() < len(subtitle) {
				if seen.Len() > 0 {
					seen.WriteByte(' ')
				}
				seen.WriteString(strings.TrimSpace(lines[j]))
				j++
			}
			if seen.String() == subtitle {
				start = j
				break
			}
		}
	}
	require.NotEqual(t, -1, start, "missing stacked subtitle %q in:\n%s", subtitle, text)

	var blocks []stackedBlock
	var current *stackedBlock
	prevTitleLineWidth := 0
	for _, line := range lines[start:] {
		if strings.HasPrefix(line, "Agent:") || strings.HasPrefix(line, "Flow:") ||
			strings.HasPrefix(line, "Cost:") || strings.HasPrefix(line, "Estimated USD") {
			break
		}
		if line == "" {
			if current != nil {
				blocks = append(blocks, *current)
				current = nil
			}
			prevTitleLineWidth = 0
			continue
		}
		if strings.HasPrefix(line, "  ") {
			require.NotNil(t, current, "field line %q without stacked title", line)
			current.fields = append(current.fields, line)
			continue
		}
		if current == nil {
			current = &stackedBlock{title: line}
		} else if prevTitleLineWidth == width {
			// Hard-wrapped mid-token at width without consuming a space.
			current.title += line
		} else {
			current.title += " " + line
		}
		prevTitleLineWidth = runewidth.StringWidth(line)
	}
	if current != nil {
		blocks = append(blocks, *current)
	}
	return blocks
}

type statsRunSpec struct {
	harness            string
	model              string
	thinking           string
	start              time.Time
	doneAt             time.Time
	interrupted        bool
	failed             bool
	tokens             int64
	measuredZeroTokens bool
	costMicroUSD       int64 // -1 means nil cost
	costKind           string
	workMin            int64
	toolMin            int64
	workMillis         int64
	toolMillis         int64
	zeroTiming         bool
	followUpReviewIdx  int // 1-based review index in same workflow, 0 if none
}

type statsReviewSpec struct {
	kind         string // "agent", "manual", "check", "agent+manual", "agent-mixed-unknown"
	harness      string
	model        string
	thinking     string
	start        time.Time
	end          time.Time
	tokens       int64
	costMicroUSD int64
	costKind     string
	workMin      int64
	toolMin      int64
	passed       bool
	blocked      bool
	opFail       bool
}

type statsSyncSpec struct {
	harness      string
	model        string
	start        time.Time
	end          time.Time
	tokens       int64
	costMicroUSD int64
}

func newStatsWork(
	t *testing.T,
	repoID string,
	taskID string,
	repoDir string,
	runs []statsRunSpec,
	reviews []statsReviewSpec,
	sync *statsSyncSpec,
	closedAt *time.Time,
) workmodel.State {
	t.Helper()
	prepAt := workflowTime("2026-07-01T00:00:00Z")
	if len(runs) > 0 {
		prepAt = runs[0].start.Add(-time.Minute)
	}
	w := workmodel.Workflow{
		Phases: []workmodel.Phase{
			&workmodel.PreparationPhase{
				EstablishedAt: &prepAt,
				Context: &workmodel.WorkContext{
					Directory:     repoDir,
					TaskBranch:    "orpheus/" + taskID,
					CheckpointRef: "refs/orpheus/base",
					Baseline:      workmodel.CodeIdentity{Commit: "base", Tree: "tree-base"},
				},
			},
		},
	}

	lastImplPhase := -1
	for i := range runs {
		r := runs[i]
		if r.followUpReviewIdx > 0 {
			continue
		}
		lastImplPhase = len(w.Phases)
		w.Phases = append(w.Phases, buildImplPhase(r, nil))
	}
	lastReviewPhase := -1
	for ri, rev := range reviews {
		contractIdx := len(w.ReviewContracts)
		contract, phase := buildReviewPhase(contractIdx, lastImplPhase, rev)
		w.ReviewContracts = append(w.ReviewContracts, contract)
		revPhaseIdx := len(w.Phases)
		lastReviewPhase = revPhaseIdx
		w.Phases = append(w.Phases, phase)
		for _, r := range runs {
			if r.followUpReviewIdx == ri+1 {
				ref := &workmodel.ReviewRef{Phase: revPhaseIdx}
				lastImplPhase = len(w.Phases)
				w.Phases = append(w.Phases, buildImplPhase(r, ref))
			}
		}
	}

	snapshot := workmodel.State{
		RepositoryID: repoID,
		TaskID:       taskID,
		Workflows:    []workmodel.Workflow{w},
	}

	// Only attach Publication/Finalization when a passed review exists (or synthesize a
	// passed manual review only if closedAt is explicitly needed to test FinalizationFacts).
	if sync != nil || closedAt != nil {
		wf := &snapshot.Workflows[0]
		if lastReviewPhase < 0 && closedAt != nil && len(reviews) == 0 {
			// For tests specifically exercising finalization closure without explicit reviews,
			// keep source ClosedAt instead of fabricating a review, UNLESS closedAt differs from
			// source ClosedAt — attach a clean direct publication/finalization using a passed review.
			// When we need no reviews, callers pass closedAt == nil and rely on source ClosedAt!
			contractIdx := len(wf.ReviewContracts)
			endAt := closedAt.Add(-2 * time.Minute)
			contract, phase := buildReviewPhase(contractIdx, lastImplPhase, statsReviewSpec{
				kind: "manual", start: endAt.Add(-time.Minute), end: endAt, passed: true,
			})
			wf.ReviewContracts = append(wf.ReviewContracts, contract)
			lastReviewPhase = len(wf.Phases)
			wf.Phases = append(wf.Phases, phase)
		}
		if sync != nil {
			pubIdx := len(wf.Phases)
			pubPhase := &workmodel.PublicationPhase{
				Review: workmodel.ReviewRef{Phase: lastReviewPhase},
				Target: &workmodel.PullRequestTarget{},
			}
			wf.Phases = append(wf.Phases, pubPhase)
			testutil.SeedPublicationInputs(&snapshot)
			require.NoError(t, snapshot.AuthorizePublication(0, workmodel.PublicationRef{Phase: pubIdx}, sync.start.Add(-30*time.Second), "fixture"))
			pubPhase.Delivery = &workmodel.PullRequestDelivery{
				ObservedAt:  sync.start.Add(-15 * time.Second),
				PullRequest: workmodel.PullRequestRef{URL: "https://github.test/org/repo/pull/1"},
			}
			exitZero := 0
			ext := &workmodel.ExternalReviewPhase{
				Publication: workmodel.PublicationRef{Phase: pubIdx},
				BranchSyncs: []workmodel.BranchSync{{
					StartedAt:  sync.start,
					Checkpoint: workmodel.BranchSyncCheckpoint{LocalHead: "h1", RemoteHead: "h1", MergeSource: "dest"},
					ConflictResolution: &workmodel.ConflictResolution{
						Files: []string{"file.go"},
						Execution: workmodel.AgentExecution{
							Harness:   sync.harness,
							Model:     sync.model,
							StartedAt: sync.start,
							Process:   &workmodel.ExitedProcess{At: sync.end, Code: &exitZero},
							Usage:     &workmodel.Usage{TotalTokens: sync.tokens},
							Cost:      &workmodel.UsageCost{Kind: workmodel.UsageCostKindEstimatedAPIEquivalent, Currency: "USD", AmountMicroUSD: sync.costMicroUSD},
						},
					},
					LocalCommit: &workmodel.BranchSyncCommit{Head: "h2", ObservedAt: sync.end.Add(time.Second)},
					Push:        &workmodel.BranchSyncPush{ObservedAt: sync.end.Add(2 * time.Second)},
				}},
			}
			if closedAt != nil {
				ext.Outcome = &workmodel.PROutcome{State: workmodel.PRMerged, ObservedAt: closedAt.Add(-time.Second)}
			}
			wf.Phases = append(wf.Phases, ext)
			if closedAt != nil {
				intent := *closedAt
				wf.Phases = append(wf.Phases, &workmodel.FinalizationPhase{
					ClosureIntentAt: &intent,
					Closure:         &workmodel.TaskClosure{At: *closedAt, Reason: taskstate.CloseReasonPRMerged},
				})
			}
		} else if closedAt != nil {
			pubIdx := len(wf.Phases)
			pubPhase := &workmodel.PublicationPhase{
				Review: workmodel.ReviewRef{Phase: lastReviewPhase},
				Target: &workmodel.DirectMergeTarget{},
			}
			wf.Phases = append(wf.Phases, pubPhase)
			testutil.SeedPublicationInputs(&snapshot)
			require.NoError(t, snapshot.AuthorizePublication(0, workmodel.PublicationRef{Phase: pubIdx}, closedAt.Add(-2*time.Second), "fixture"))
			pubPhase.Delivery = &workmodel.DirectDelivery{ObservedAt: closedAt.Add(-time.Second)}
			testutil.SeedDirectCheckpoints(pubPhase, "out-commit", "merged-commit")
			intent := *closedAt
			wf.Phases = append(wf.Phases, &workmodel.FinalizationPhase{
				ClosureIntentAt: &intent,
				Closure:         &workmodel.TaskClosure{At: *closedAt, Reason: taskstate.CloseReasonDefaultBranchPublished},
			})
		}
	}
	return snapshot
}

func buildImplPhase(r statsRunSpec, followUp *workmodel.ReviewRef) *workmodel.ImplementationPhase {
	exitAt := r.doneAt
	if exitAt.IsZero() {
		exitAt = r.start.Add(time.Minute)
	}
	var process workmodel.ProcessResult
	switch {
	case r.interrupted:
		process = &workmodel.InterruptedProcess{At: exitAt, Reason: "lost supervision"}
	case r.failed:
		code := 1
		process = &workmodel.ExitedProcess{At: exitAt, Code: &code}
	default:
		code := 0
		process = &workmodel.ExitedProcess{At: exitAt, Code: &code}
	}
	exec := workmodel.AgentExecution{
		Harness:   r.harness,
		Model:     r.model,
		Thinking:  r.thinking,
		StartedAt: r.start,
		Process:   process,
	}
	if r.tokens > 0 || r.measuredZeroTokens {
		exec.Usage = &workmodel.Usage{TotalTokens: r.tokens}
	}
	if r.costMicroUSD >= 0 && (r.costMicroUSD > 0 || r.costKind != "") {
		kind := r.costKind
		if kind == "" {
			kind = workmodel.UsageCostKindEstimatedAPIEquivalent
		}
		exec.Cost = &workmodel.UsageCost{Kind: kind, Currency: "USD", AmountMicroUSD: r.costMicroUSD}
	}
	if r.workMin > 0 || r.toolMin > 0 {
		exec.Timing = &workmodel.ExecutionTiming{WorkingMillis: r.workMin * 60_000, ToolMillis: r.toolMin * 60_000}
	} else if r.workMillis > 0 || r.toolMillis > 0 || r.zeroTiming {
		exec.Timing = &workmodel.ExecutionTiming{WorkingMillis: r.workMillis, ToolMillis: r.toolMillis}
	}
	phase := &workmodel.ImplementationPhase{
		FollowUp:  followUp,
		Execution: exec,
	}
	if !r.doneAt.IsZero() {
		phase.Completion = &workmodel.Completion{
			CompletedAt:          r.doneAt,
			CommitSubject:        "Fixture subject",
			CommitBody:           "Fixture body",
			TechnicalExplanation: "Fixture explanation",
		}
		if !r.interrupted && !r.failed {
			phase.Output = &workmodel.CodeOutput{
				CodeIdentity: workmodel.CodeIdentity{Commit: "out-commit", Tree: "out-tree"},
				RetainedRef:  "refs/orpheus/out",
			}
		}
	}
	return phase
}

func buildReviewPhase(contractIdx int, outputPhase int, rev statsReviewSpec) (workmodel.ReviewContract, *workmodel.ReviewPhase) {
	phase := &workmodel.ReviewPhase{
		Contract:  contractIdx,
		StartedAt: rev.start,
		Scope: workmodel.ReviewScope{
			Requirements: "Fixture requirements",
			Output:       workmodel.OutputRef{Phase: outputPhase},
			Destination:  &workmodel.Destination{Remote: "origin", Branch: "main", Commit: "dest"},
		},
	}
	exitZero := 0
	exitOne := 1
	costKind := rev.costKind
	if costKind == "" {
		costKind = workmodel.UsageCostKindEstimatedAPIEquivalent
	}

	makeAgentStep := func(slot int, model string, harness string, thinking string) *workmodel.AgentReviewStep {
		exec := workmodel.AgentExecution{
			Harness:   harness,
			Model:     model,
			Thinking:  thinking,
			StartedAt: rev.start,
			Process:   &workmodel.ExitedProcess{At: rev.end, Code: &exitZero},
		}
		if rev.tokens > 0 {
			exec.Usage = &workmodel.Usage{TotalTokens: rev.tokens}
		}
		if rev.costMicroUSD > 0 {
			exec.Cost = &workmodel.UsageCost{Kind: costKind, Currency: "USD", AmountMicroUSD: rev.costMicroUSD}
		}
		if rev.workMin > 0 || rev.toolMin > 0 {
			exec.Timing = &workmodel.ExecutionTiming{WorkingMillis: rev.workMin * 60_000, ToolMillis: rev.toolMin * 60_000}
		}
		step := &workmodel.AgentReviewStep{Slot: slot, Execution: exec}
		if rev.opFail {
			step.Execution.Process = &workmodel.ExitedProcess{At: rev.end, Code: &exitOne}
			step.ExecutionFailure = &workmodel.ReviewExecutionFailure{At: rev.end, Reason: "reviewer crashed"}
		} else if rev.blocked {
			step.Report = &workmodel.ReviewReport{Findings: []workmodel.Finding{{Title: "Fix", Description: "Needs fix.", Classification: workmodel.FindingBlocking}}}
		}
		return step
	}

	switch rev.kind {
	case "manual":
		contract := workmodel.ReviewContract{
			PipelineKey:   "manual",
			BuiltinManual: true,
			Slots:         []workmodel.ReviewSlot{{Kind: workmodel.ReviewManual, ConfigKey: "approval"}},
		}
		var decision workmodel.ManualAssessment = &workmodel.ApprovedReview{At: rev.end}
		var findings []workmodel.Finding
		if rev.blocked {
			decision = &workmodel.RequestedChanges{At: rev.end}
			findings = []workmodel.Finding{{Title: "Fix", Description: "Needs fix.", Classification: workmodel.FindingBlocking}}
		}
		phase.Steps = []workmodel.ReviewStep{&workmodel.ManualReviewStep{Slot: 0, Decision: decision, Findings: findings}}
		return contract, phase
	case "aborted":
		contract := workmodel.ReviewContract{
			PipelineKey:   "manual",
			BuiltinManual: true,
			Slots:         []workmodel.ReviewSlot{{Kind: workmodel.ReviewManual, ConfigKey: "approval"}},
		}
		phase.Abort = &workmodel.AbortedReview{At: rev.end, Reason: "operator aborted"}
		return contract, phase
	case "waiting-manual":
		contract := workmodel.ReviewContract{
			PipelineKey:   "manual",
			BuiltinManual: true,
			Slots:         []workmodel.ReviewSlot{{Kind: workmodel.ReviewManual, ConfigKey: "approval"}},
		}
		phase.Steps = []workmodel.ReviewStep{&workmodel.ManualReviewStep{Slot: 0}}
		return contract, phase
	case "waiting-automated":
		contract := workmodel.ReviewContract{
			PipelineKey: "checks",
			Slots:       []workmodel.ReviewSlot{{Kind: workmodel.ReviewCheck, ConfigKey: "test"}},
		}
		phase.Steps = []workmodel.ReviewStep{&workmodel.CheckStep{
			Slot:     0,
			Command:  "go test",
			Result:   &workmodel.CheckResult{ExitCode: &exitOne, FinishedAt: rev.end},
			Findings: []workmodel.Finding{{Title: "Failing check", Description: "Check failed.", Classification: workmodel.FindingBlocking}},
		}}
		return contract, phase
	case "check":
		contract := workmodel.ReviewContract{
			PipelineKey: "checks",
			Slots:       []workmodel.ReviewSlot{{Kind: workmodel.ReviewCheck, ConfigKey: "test"}},
		}
		phase.Steps = []workmodel.ReviewStep{&workmodel.CheckStep{Slot: 0, Command: "go test", Result: &workmodel.CheckResult{ExitCode: &exitZero, FinishedAt: rev.end}}}
		return contract, phase
	case "agent+manual":
		contract := workmodel.ReviewContract{
			PipelineKey: "standard",
			Slots: []workmodel.ReviewSlot{
				{Kind: workmodel.ReviewAgent, ConfigKey: "ai"},
				{Kind: workmodel.ReviewManual, ConfigKey: "approval"},
			},
		}
		phase.Steps = []workmodel.ReviewStep{
			makeAgentStep(0, rev.model, rev.harness, rev.thinking),
			&workmodel.ManualReviewStep{Slot: 1, Decision: &workmodel.ApprovedReview{At: rev.end}},
		}
		return contract, phase
	case "agent-mixed-unknown":
		contract := workmodel.ReviewContract{
			PipelineKey: "dual",
			Slots: []workmodel.ReviewSlot{
				{Kind: workmodel.ReviewAgent, ConfigKey: "ai-known"},
				{Kind: workmodel.ReviewAgent, ConfigKey: "ai-unknown"},
			},
		}
		phase.Steps = []workmodel.ReviewStep{
			makeAgentStep(0, rev.model, rev.harness, rev.thinking),
			makeAgentStep(1, "", "", ""),
		}
		return contract, phase
	default:
		contract := workmodel.ReviewContract{
			PipelineKey: "ai",
			Slots:       []workmodel.ReviewSlot{{Kind: workmodel.ReviewAgent, ConfigKey: "ai"}},
		}
		phase.Steps = []workmodel.ReviewStep{makeAgentStep(0, rev.model, rev.harness, rev.thinking)}
		return contract, phase
	}
}

func buildResetWork(t *testing.T, repoDir string, taskID string, closedAt time.Time, repairBoth bool) workmodel.State {
	t.Helper()
	t0 := closedAt.Add(-3 * time.Hour)
	t1 := closedAt.Add(-1 * time.Hour)
	// Workflow 0: impl 1 -> review 1 (blocked) [-> optional 2 follow-ups on same blocked review]
	w0Runs := []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: t0, doneAt: t0.Add(10 * time.Minute), tokens: 20_000, costMicroUSD: 400_000},
	}
	if repairBoth {
		w0Runs = append(w0Runs,
			statsRunSpec{harness: "codex", model: "gpt-5", start: t0.Add(25 * time.Minute), doneAt: t0.Add(30 * time.Minute), tokens: 10_000, costMicroUSD: 200_000, followUpReviewIdx: 1},
			statsRunSpec{harness: "codex", model: "gpt-5", start: t0.Add(35 * time.Minute), doneAt: t0.Add(40 * time.Minute), tokens: 10_000, costMicroUSD: 200_000, followUpReviewIdx: 1},
		)
	}
	w0Revs := []statsReviewSpec{
		{kind: "manual", start: t0.Add(12 * time.Minute), end: t0.Add(20 * time.Minute), blocked: true},
	}
	w0 := newStatsWork(t, "alpha", taskID, repoDir, w0Runs, w0Revs, nil, nil).Workflows[0]

	// Workflow 1 (after reset): impl 1 -> review 1 (passed if !repairBoth, or blocked -> follow-up -> review 2 passed)
	w1Runs := []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: t1, doneAt: t1.Add(10 * time.Minute), tokens: 20_000, costMicroUSD: 400_000},
	}
	var w1Revs []statsReviewSpec
	if repairBoth {
		w1Runs = append(w1Runs, statsRunSpec{harness: "codex", model: "gpt-5", start: t1.Add(25 * time.Minute), doneAt: t1.Add(30 * time.Minute), tokens: 10_000, costMicroUSD: 200_000, followUpReviewIdx: 1})
		w1Revs = []statsReviewSpec{
			{kind: "manual", start: t1.Add(12 * time.Minute), end: t1.Add(20 * time.Minute), blocked: true},
			{kind: "manual", start: t1.Add(32 * time.Minute), end: t1.Add(40 * time.Minute), passed: true},
		}
	} else {
		w1Revs = []statsReviewSpec{
			{kind: "manual", start: t1.Add(12 * time.Minute), end: t1.Add(20 * time.Minute), passed: true},
		}
	}
	w1 := newStatsWork(t, "alpha", taskID, repoDir, w1Runs, w1Revs, nil, nil).Workflows[0]

	return workmodel.State{
		RepositoryID: "alpha",
		TaskID:       taskID,
		Workflows:    []workmodel.Workflow{w0, w1},
	}
}

// buildSpecSixTaskWeekFixture constructs the exact six-task 2026-W28 reconciliation
// fixture from the task statistics redesign specification (A through F).
func buildSpecSixTaskWeekFixture(t *testing.T, repoDir string) ([]taskmodel.Task, []workmodel.State) {
	t.Helper()
	closed := func(day int) time.Time { return time.Date(2026, 7, day, 12, 0, 0, 0, time.UTC) }
	makeTask := func(id string, fullHours int, closedAt time.Time) taskmodel.Task {
		created := closedAt.Add(-time.Duration(fullHours) * time.Hour)
		return taskmodel.Task{
			ID:        id,
			Title:     "Task " + id,
			Status:    taskmodel.StatusClosed,
			IssueType: taskmodel.IssueTypeTask,
			CreatedAt: &created,
			ClosedAt:  &closedAt,
		}
	}
	const revModel = "openai-codex/gpt-5.5"

	// Task A: Full 24h, Flow 40m, Work 24m (Build 16m, Rev 8m), Agent 14m (Build 10m, Rev 4m),
	// Tools 10m (Build 6m, Rev 4m), Review 8m, Handoff 22m, Build 70k ($1.40), Rev 30k ($0.60).
	cA := closed(6)
	sA := cA.Add(-40 * time.Minute)
	snapA := newStatsWork(t, "alpha", "op-A", repoDir, []statsRunSpec{
		{harness: "codex", model: "gpt-5", thinking: "high", start: sA, doneAt: sA.Add(22 * time.Minute), tokens: 70_000, costMicroUSD: 1_400_000, workMin: 16, toolMin: 6},
	}, []statsReviewSpec{
		{kind: "agent", harness: "pi", model: revModel, start: sA.Add(25 * time.Minute), end: sA.Add(33 * time.Minute), tokens: 30_000, costMicroUSD: 600_000, workMin: 8, toolMin: 4, passed: true},
	}, nil, &cA)

	// Task B: Full 32h, Flow 50m, Work 30m (Build 20m = 12+8, Rev 10m = 5+5), Agent 18m (Build 12m, Rev 6m),
	// Tools 12m (Build 8m = 5+3, Rev 4m = 2+2), Review 12m (6+6), Handoff 32m (20+12),
	// Build 80k ($1.60 = 50k+30k), Rev 40k ($0.80 = 20k+20k). Blocked -> repair -> passed.
	cB := closed(7)
	sB := cB.Add(-50 * time.Minute)
	snapB := newStatsWork(t, "alpha", "op-B", repoDir, []statsRunSpec{
		{harness: "codex", model: "gpt-5", thinking: "high", start: sB, doneAt: sB.Add(20 * time.Minute), tokens: 50_000, costMicroUSD: 1_000_000, workMin: 12, toolMin: 5},
		{harness: "codex", model: "gpt-5", thinking: "high", start: sB.Add(28 * time.Minute), doneAt: sB.Add(40 * time.Minute), tokens: 30_000, costMicroUSD: 600_000, workMin: 8, toolMin: 3, followUpReviewIdx: 1},
	}, []statsReviewSpec{
		{kind: "agent", harness: "pi", model: revModel, start: sB.Add(21 * time.Minute), end: sB.Add(27 * time.Minute), tokens: 20_000, costMicroUSD: 400_000, workMin: 5, toolMin: 2, blocked: true},
		{kind: "agent", harness: "pi", model: revModel, start: sB.Add(41 * time.Minute), end: sB.Add(47 * time.Minute), tokens: 20_000, costMicroUSD: 400_000, workMin: 5, toolMin: 2, passed: true},
	}, nil, &cB)

	// Task C: Full 12h, Flow 54m, Work 34m (Build 24m, Rev 10m), Agent 22m (Build 16m, Rev 6m),
	// Tools 12m (Build 8m, Rev 4m), Review 10m, Handoff 34m, Build 100k ($2.00), Rev 40k ($0.80).
	cC := closed(8)
	sC := cC.Add(-54 * time.Minute)
	snapC := newStatsWork(t, "alpha", "op-C", repoDir, []statsRunSpec{
		{harness: "codex", model: "gpt-5", thinking: "xhigh", start: sC, doneAt: sC.Add(34 * time.Minute), tokens: 100_000, costMicroUSD: 2_000_000, workMin: 24, toolMin: 8},
	}, []statsReviewSpec{
		{kind: "agent", harness: "pi", model: revModel, start: sC.Add(36 * time.Minute), end: sC.Add(46 * time.Minute), tokens: 40_000, costMicroUSD: 800_000, workMin: 10, toolMin: 4, passed: true},
	}, nil, &cC)

	// Task D: Full 8h, Flow 30m, Work 20m (Build 14m, Rev 6m = 2+4), Agent 12m (Build 8m, Rev 4m = 1+3),
	// Tools 8m (Build 6m, Rev 2m = 1+1), Review 6m (2+4), Handoff 18m, Build 50k ($1.00), Rev 30k ($0.60 = 10k+20k). Op fail then pass.
	cD := closed(9)
	sD := cD.Add(-30 * time.Minute)
	snapD := newStatsWork(t, "alpha", "op-D", repoDir, []statsRunSpec{
		{harness: "pi", model: "gpt-5", thinking: "high", start: sD, doneAt: sD.Add(18 * time.Minute), tokens: 50_000, costMicroUSD: 1_000_000, workMin: 14, toolMin: 6},
	}, []statsReviewSpec{
		{kind: "agent", harness: "pi", model: revModel, start: sD.Add(19 * time.Minute), end: sD.Add(21 * time.Minute), tokens: 10_000, costMicroUSD: 200_000, workMin: 2, toolMin: 1, opFail: true},
		{kind: "agent", harness: "pi", model: revModel, start: sD.Add(22 * time.Minute), end: sD.Add(26 * time.Minute), tokens: 20_000, costMicroUSD: 400_000, workMin: 4, toolMin: 1, passed: true},
	}, nil, &cD)

	// Task E: Full 14h, Flow 36m, Work 18m (Build 18m), Agent 10m (Build 10m), Tools 8m (Build 8m),
	// Review 14m (manual-only), Handoff 20m, Build 60k ($1.20), Rev 0. First pass.
	cE := closed(10)
	sE := cE.Add(-36 * time.Minute)
	snapE := newStatsWork(t, "alpha", "op-E", repoDir, []statsRunSpec{
		{harness: "codex", model: "gpt-5-mini", start: sE, doneAt: sE.Add(20 * time.Minute), tokens: 60_000, costMicroUSD: 1_200_000, workMin: 18, toolMin: 8},
	}, []statsReviewSpec{
		{kind: "manual", start: sE.Add(21 * time.Minute), end: sE.Add(35 * time.Minute), passed: true},
	}, nil, &cE)

	// Task F: Full 22h, Flow 44m, Work unknown (nil timing), Review 10m (5+5), Handoff 24m (14+10),
	// Build 60k ($1.20: 35k gpt-5 + 25k claude-sonnet -> mixed), Rev 30k ($0.60 = 15k+15k), Sync 10k ($0.20). Blocked -> repair -> passed.
	cF := closed(11)
	sF := cF.Add(-44 * time.Minute)
	snapF := newStatsWork(t, "alpha", "op-F", repoDir, []statsRunSpec{
		{harness: "codex", model: "gpt-5", thinking: "high", start: sF, doneAt: sF.Add(14 * time.Minute), tokens: 35_000, costMicroUSD: 700_000},
		{harness: "pi", model: "claude-sonnet", thinking: "high", start: sF.Add(22 * time.Minute), doneAt: sF.Add(32 * time.Minute), tokens: 25_000, costMicroUSD: 500_000, followUpReviewIdx: 1},
	}, []statsReviewSpec{
		{kind: "agent", harness: "pi", model: revModel, start: sF.Add(15 * time.Minute), end: sF.Add(20 * time.Minute), tokens: 15_000, costMicroUSD: 300_000, blocked: true},
		{kind: "agent", harness: "pi", model: revModel, start: sF.Add(33 * time.Minute), end: sF.Add(38 * time.Minute), tokens: 15_000, costMicroUSD: 300_000, passed: true},
	}, &statsSyncSpec{
		harness: "codex", model: "gpt-5", start: sF.Add(39 * time.Minute), end: sF.Add(42 * time.Minute), tokens: 10_000, costMicroUSD: 200_000,
	}, &cF)

	tasks := []taskmodel.Task{
		makeTask("op-A", 24, cA),
		makeTask("op-B", 32, cB),
		makeTask("op-C", 12, cC),
		makeTask("op-D", 8, cD),
		makeTask("op-E", 14, cE),
		makeTask("op-F", 22, cF),
	}
	return tasks, []workmodel.State{snapA, snapB, snapC, snapD, snapE, snapF}
}
