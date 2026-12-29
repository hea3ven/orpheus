//go:build workflow

package cli_test

import (
	"io"
	"strings"
	"testing"
	"time"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskStatsExperimentHistoricalMultiVariantAndWorkedBands(t *testing.T) {
	t.Parallel()
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	fixture.options.Dependencies.Now = func() time.Time { return workflowTime("2026-07-15T12:00:00Z") }

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	type expTaskSpec struct {
		id         string
		arm        string
		flowMin    int
		workMin    int
		toolMin    int
		revMin     int
		tokens     int64
		costMicro  int64
		costKind   string
		repaired   bool
		unreviewed bool
		closedDay  int
	}
	makeExpTask := func(spec expTaskSpec) (taskmodel.Task, workmodel.State) {
		closedAt := time.Date(2026, 7, spec.closedDay, 12, 0, 0, 0, time.UTC)
		createdAt := closedAt.Add(-6 * time.Hour)
		start := closedAt.Add(-time.Duration(spec.flowMin) * time.Minute)

		runs := []statsRunSpec{{
			harness:      "codex",
			model:        "gpt-5",
			start:        start,
			doneAt:       start.Add(15 * time.Minute),
			tokens:       spec.tokens,
			costMicroUSD: spec.costMicro,
			costKind:     spec.costKind,
			workMin:      int64(spec.workMin),
			toolMin:      int64(spec.toolMin),
		}}
		var reviews []statsReviewSpec
		if !spec.unreviewed {
			if spec.repaired {
				runs = append(runs, statsRunSpec{
					harness:           "codex",
					model:             "gpt-5",
					start:             start.Add(22 * time.Minute),
					doneAt:            start.Add(27 * time.Minute),
					tokens:            0,
					costMicroUSD:      0,
					followUpReviewIdx: 1,
				})
				// Split work/tokens/cost so task totals stay exact across the 2 runs.
				runs[0].tokens = spec.tokens / 2
				runs[1].tokens = spec.tokens - runs[0].tokens
				runs[0].costMicroUSD = spec.costMicro / 2
				runs[1].costMicroUSD = spec.costMicro - runs[0].costMicroUSD
				runs[0].costKind = spec.costKind
				runs[1].costKind = spec.costKind
				runs[0].workMin = int64(spec.workMin / 2)
				runs[1].workMin = int64(spec.workMin) - runs[0].workMin
				runs[0].toolMin = int64(spec.toolMin / 2)
				runs[1].toolMin = int64(spec.toolMin) - runs[0].toolMin
				reviews = []statsReviewSpec{
					{kind: "manual", start: start.Add(16 * time.Minute), end: start.Add(16*time.Minute + time.Duration(spec.revMin/2)*time.Minute), blocked: true},
					{kind: "manual", start: start.Add(28 * time.Minute), end: start.Add(28*time.Minute + time.Duration(spec.revMin-spec.revMin/2)*time.Minute), passed: true},
				}
			} else {
				reviews = []statsReviewSpec{
					{kind: "manual", start: start.Add(16 * time.Minute), end: start.Add(16*time.Minute + time.Duration(spec.revMin)*time.Minute), passed: true},
				}
			}
		}

		var finalClose *time.Time
		if !spec.unreviewed {
			finalClose = &closedAt
		}
		snap := newStatsWork(t, "alpha", spec.id, repo, runs, reviews, nil, finalClose)
		if spec.arm != "" {
			snap.Workflows[0].Experiments = map[string]string{"context_pack": spec.arm}
		}
		task := taskmodel.Task{
			ID:        spec.id,
			Title:     "Task " + spec.id,
			Status:    taskmodel.StatusClosed,
			IssueType: taskmodel.IssueTypeTask,
			CreatedAt: &createdAt,
			ClosedAt:  &closedAt,
		}
		return task, snap
	}

	// Standard (n=3):
	//   Flow: [40m, 50m, 60m] -> mean 50m, median 50m, SD 10m
	//   Working: [24m, 30m, 36m] -> mean 30m
	//   Review: [8m, 12m] (2/3 reviewed, 1 unreviewed) -> mean 10m
	//   Executions: [2, 1, 1] -> mean 1.333... (repaired=1/3)
	//   Tokens: [90k, 100k, 110k] -> mean 100k
	//   Cost: [$1.80, $2.00, $2.20] -> mean $2.00 (harness-reported)
	// Brief (n=3):
	//   Flow: [34m, 40m, 46m] -> mean 40m, SD 6m -> band [34m, 46m] (-32% to -8%), lift -20%, Control 50m is OUT
	//   Working: [24m, 27m, 30m] -> mean 27m, SD 3m -> band [24m, 30m] (-20% to 0%), lift -10%, Control 30m is IN (exact endpoint!)
	//   Review: [10m, 11m, 12m] -> mean 11m, lift +10%
	//   Executions: [1, 1, 1] -> mean 1.0, SD 0.0 (point-width), repaired=0/3 (-33.3 pp)
	//   Tokens: [100k, 100.4k, 100.8k] -> mean 100.4k -> near-zero lift (+0.4%), triggers ~ on plot!
	//   Cost: [$1.50, $1.80, $2.10] -> mean $1.80, SD $0.30 -> band [$1.50, $2.10] (-25% to +5%), lift -10%, Control $2.00 is IN
	// Indexed (n=2):
	//   Flow: [50m, 58m] -> mean 54m (+8%)
	//   Working: [22m, 26m] -> mean 24m (-20%)
	//   Review: [8m, 8m] -> mean 8m (-20%), SD 0s (point-width), Control 10m is OUT
	//   Executions: [2, 2] -> mean 2.0 (+50%), repaired=2/2 (+66.7 pp)
	//   Tokens: [100k, 120k] -> mean 110k (+10%)
	//   Cost: [$2.40, $2.60] -> mean $2.50 (+25%), SD ~$0.14 -> Control $2.00 is OUT (API-equivalent -> mixed pricing bases!)
	specs := []expTaskSpec{
		{id: "op-s1", arm: "Standard", flowMin: 40, workMin: 24, toolMin: 10, revMin: 8, tokens: 90_000, costMicro: 1_800_000, costKind: workmodel.UsageCostKindPiReportedEstimated, repaired: true, closedDay: 6},
		{id: "op-s2", arm: "Standard", flowMin: 50, workMin: 30, toolMin: 12, revMin: 12, tokens: 100_000, costMicro: 2_000_000, costKind: workmodel.UsageCostKindPiReportedEstimated, closedDay: 7},
		{id: "op-s3", arm: "Standard", flowMin: 60, workMin: 36, toolMin: 14, tokens: 110_000, costMicro: 2_200_000, costKind: workmodel.UsageCostKindPiReportedEstimated, unreviewed: true, closedDay: 8},

		{id: "op-b1", arm: "Brief", flowMin: 34, workMin: 24, toolMin: 8, revMin: 10, tokens: 100_000, costMicro: 1_500_000, costKind: workmodel.UsageCostKindPiReportedEstimated, closedDay: 6},
		{id: "op-b2", arm: "Brief", flowMin: 40, workMin: 27, toolMin: 10, revMin: 11, tokens: 100_400, costMicro: 1_800_000, costKind: workmodel.UsageCostKindPiReportedEstimated, closedDay: 7},
		{id: "op-b3", arm: "Brief", flowMin: 46, workMin: 30, toolMin: 12, revMin: 12, tokens: 100_800, costMicro: 2_100_000, costKind: workmodel.UsageCostKindPiReportedEstimated, closedDay: 8},

		{id: "op-i1", arm: "Indexed", flowMin: 50, workMin: 22, toolMin: 8, revMin: 8, tokens: 100_000, costMicro: 2_400_000, costKind: workmodel.UsageCostKindEstimatedAPIEquivalent, repaired: true, closedDay: 9},
		{id: "op-i2", arm: "Indexed", flowMin: 58, workMin: 26, toolMin: 10, revMin: 8, tokens: 120_000, costMicro: 2_600_000, costKind: workmodel.UsageCostKindEstimatedAPIEquivalent, repaired: true, closedDay: 10},

		// Unrecorded task (no selection for context_pack)
		{id: "op-u1", arm: "", flowMin: 30, workMin: 15, toolMin: 5, revMin: 6, tokens: 50_000, costMicro: 1_000_000, closedDay: 10},
	}

	tasks := make([]taskmodel.Task, 0, len(specs)+1)
	for _, spec := range specs {
		task, snap := makeExpTask(spec)
		tasks = append(tasks, task)
		saveReaderHistory(t, fixture, snap)
	}

	// Mixed task across workflow reset (workflow 0 = Standard, workflow 1 = Brief).
	mixedClosed := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	mixedCreated := mixedClosed.Add(-5 * time.Hour)
	mixedSnap := buildResetWork(t, repo, "op-m1", mixedClosed, false)
	mixedSnap.Workflows[0].Experiments = map[string]string{"context_pack": "Standard"}
	mixedSnap.Workflows[1].Experiments = map[string]string{"context_pack": "Brief"}
	tasks = append(tasks, taskmodel.Task{
		ID:        "op-m1",
		Title:     "Mixed reset task",
		Status:    taskmodel.StatusClosed,
		IssueType: taskmodel.IssueTypeTask,
		CreatedAt: &mixedCreated,
		ClosedAt:  &mixedClosed,
	})
	saveReaderHistory(t, fixture, mixedSnap)

	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: tasks}})
	windowArgs := []string{"--from", "2026-07-06", "--to", "2026-07-12"}

	// 1. Historical experiment with explicit --control Standard + --detail.
	out, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "context_pack", "--control", "Standard", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, out, 80)

	is.Contains(out, "Experiment context_pack · completed tasks · UTC · pooled")
	is.Contains(out, "control: Standard (explicit)")
	is.Contains(out, "10 completed · Standard 3 · Brief 3 · Indexed 2 · 1 unrecorded · 1 mixed")
	is.Contains(out, "Means per task · estimated USD · spread is not significance")
	is.Contains(strings.Join(strings.Fields(out), " "), "cost bases: mixed (harness-reported + API-equivalent)")

	// Shared symmetric plot scale across both variant scorecards (driven by Indexed +50% and Brief -32% -> +/-75%).
	is.Equal(2, strings.Count(out, "-75%    0    +75%"), "both variant scorecards must share one symmetric plot scale")

	// Brief vs Standard scorecard rows (including plot direction, straddling band, near-zero ~, and unrounded Executions -25%).
	is.Regexp(`(?m)^Flow\s+50m\s+40m\s+-20%\s+-+o-+\|\s+out$`, out)
	is.Regexp(`(?m)^Working\s+30m\s+27m\s+-10%\s+-+o\|\s+in$`, out)
	is.Regexp(`(?m)^Review\s+10m\s+11m\s+\+10%\s+\|o-+\s+in$`, out)
	is.Regexp(`(?m)^Executions\s+1\.3\s+1\.0\s+-25%\s+o\s+\|\s+out$`, out)
	is.Regexp(`(?m)^Tokens\s+100k\s+100k\s+\+0\.4%\s+~\s+in$`, out)
	is.Regexp(`(?m)^Cost\s+\$2\.00\s+\$1\.80\s+-10%\s+-+o\|-+\s+in$`, out)
	is.Contains(out, "Review measured: Standard 2/3 (2 reviewed) · Brief 3/3")
	is.Contains(out, "Repaired: 1/3 vs 0/3 · -33.3 pp")

	// Indexed vs Standard scorecard rows (including positive right-of-zero marks and unrounded Executions +50%).
	is.Regexp(`(?m)^Flow\s+50m\s+54m\s+\+8%\s+\|o-+\s+in$`, out)
	is.Regexp(`(?m)^Working\s+30m\s+24m\s+-20%\s+-+o-+\|\s+out$`, out)
	is.Regexp(`(?m)^Review\s+10m\s+8m\s+-20%\s+o\s+\|\s+out$`, out)
	is.Regexp(`(?m)^Executions\s+1\.3\s+2\.0\s+\+50%\s+\|\s+o\s+out$`, out)
	is.Regexp(`(?m)^Tokens\s+100k\s+110k\s+\+10%\s+\|o-+\s+in$`, out)
	is.Regexp(`(?m)^Cost\s+\$2\.00\s+\$2\.50\s+\+25%\s+\|\s+-+o\s+out$`, out)
	is.Contains(out, "Repaired: 1/3 vs 2/2 · +66.7 pp")

	// Legend includes near-zero marker since +0.4% rounded onto zero column.
	is.Contains(out, "| control (0%)")
	is.Contains(out, "~ near-zero")

	// Detail checks: worked Flow & Cost bands, point-width SD, rates, and supporting metrics.
	is.Contains(out, "--detail  Brief vs Standard · Flow")
	is.Contains(out, "Difference -10m (-20%) · variant band 34m to 46m (-32% to -8%)")
	is.Contains(out, "Control outside variant spread")
	is.Contains(out, "--detail  Brief vs Standard · Cost")
	is.Contains(out, "Difference -$0.20 (-10%) · variant band $1.50 to $2.10 (-25% to +5%)")
	is.Contains(out, "Control inside variant spread")
	is.Contains(out, "--detail  Brief vs Standard · Working")
	is.Contains(out, "variant band 24m to 30m (-20% to 0%)")
	is.Contains(out, "--detail  Brief vs Standard · Executions")
	is.Contains(out, "Difference -0.3 (-25%) · variant band 1.0 to 1.0 (-25% to -25%) (point-width)")
	is.Contains(out, "--detail  Indexed vs Standard · Review")
	is.Contains(out, "variant band 8m to 8m (-20% to -20%) (point-width)")
	is.Contains(out, "--detail  Brief vs Standard · Rates")
	is.Contains(out, "First pass: Standard 1/2 (50.0%) vs Brief 3/3 (100.0%) · +50.0 pp")
	is.Contains(out, "--detail  Standard · supporting metrics")
	is.Contains(out, "Full mean 6h")
	is.Contains(out, "repeat reviews 1")

	// 2. Changing --control updates baseline and labels.
	flipped, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "context_pack", "--control", "Brief"}, windowArgs...)...)
	is.Empty(stderr)
	is.Contains(flipped, "control: Brief (explicit)")
	is.Contains(flipped, "10 completed · Brief 3 · Standard 3 · Indexed 2 · 1 unrecorded · 1 mixed")
	is.Regexp(`(?m)^Flow\s+40m\s+50m\s+\+25%`, flipped)

	// 3. Omitting --control on historical/unregistered experiment shows raw summaries and explains --control.
	noCtrl, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "context_pack", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	is.Contains(noCtrl, "control: none")
	is.Contains(strings.Join(strings.Fields(noCtrl), " "), `No control arm configured for "context_pack". Pass --control <arm> to compare variants.`)
	is.NotContains(noCtrl, "Lift", "raw arm summaries must not render a Lift comparison column")
	is.Regexp(`(?m)^Brief\s+3\s+40m\s+27m\s+11m\s+1\.0\s+100k\s+\$1\.80\s+0/3$`, noCtrl)
	is.Regexp(`(?m)^Standard\s+3\s+50m\s+30m\s+10m\s+1\.3\s+100k\s+\$2\.00\s+1/3$`, noCtrl)
	is.Regexp(`(?m)^Indexed\s+2\s+54m\s+24m\s+8m\s+2\.0\s+110k\s+\$2\.50\s+2/2$`, noCtrl)
	is.Contains(noCtrl, "--detail  Brief · distributions and supporting metrics")

	// 4. Narrow terminal degrades cleanly without exceeding width.
	fixture.options.Dependencies.Terminal.OutputWidth = func(io.Writer) (int, bool) { return 48, true }
	narrow, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "context_pack", "--control", "Standard"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, narrow, 48)
	is.Contains(narrow, "Brief vs Standard")
	is.Contains(narrow, "Flow: 50m -> 40m (-20%)")
}

func TestIntegrationWorkflowTaskStatsExperimentCatalogAssignmentResetsAndPeriodGrouping(t *testing.T) {
	t.Parallel()
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	fixture.options.Dependencies.Now = func() time.Time { return workflowTime("2026-07-22T12:00:00Z") } // Wed of W30

	repos := saveTaskWorkflowRepos(t, fixture,
		taskWorkflowRepoSpec("alpha", "Alpha", "op"),
		taskWorkflowRepoSpec("beta", "Beta", "bt"),
	)

	makeSimple := func(id string, closedAt time.Time, flowMin int, tokens int64, costMicro int64, arm string) (taskmodel.Task, workmodel.State) {
		created := closedAt.Add(-2 * time.Hour)
		start := closedAt.Add(-time.Duration(flowMin) * time.Minute)
		snap := newStatsWork(t, "alpha", id, repos["alpha"], []statsRunSpec{{
			harness: "codex", model: "gpt-5", start: start, doneAt: start.Add(10 * time.Minute),
			tokens: tokens, costMicroUSD: costMicro, workMin: 10, toolMin: 4,
		}}, []statsReviewSpec{{
			kind: "agent", harness: "pi", model: "gpt-5.5", start: start.Add(11 * time.Minute), end: start.Add(16 * time.Minute),
			tokens: 10_000, costMicroUSD: 200_000, workMin: 5, toolMin: 2, passed: true,
		}}, nil, &closedAt)
		if arm != "" {
			snap.Workflows[0].Experiments = map[string]string{"review_scope": arm}
		}
		return taskmodel.Task{ID: id, Title: id, Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask, CreatedAt: &created, ClosedAt: &closedAt}, snap
	}

	// Week 28 (2026-07-06..12):
	// - op-w28-f1: full (single workflow)
	// - op-w28-f2: reset with both contributing workflows = full, PLUS an empty trailing reset placeholder = incremental!
	//              Must count ONCE under full (placeholder ignored).
	// - op-w28-i1, op-w28-i2: incremental
	// - op-w28-mixed: workflow 0 nil, workflow 1 full, workflow 2 incremental -> mixed!
	// - op-w28-partial-unrec: workflow 0 nil, workflow 1 incremental -> unrecorded!
	// - op-w28-norun: closed directly with no Orpheus work -> unrecorded!
	t1, s1 := makeSimple("op-w28-f1", workflowTime("2026-07-06T12:00:00Z"), 40, 80_000, 1_600_000, "full")
	t2Closed := workflowTime("2026-07-07T12:00:00Z")
	t2Created := t2Closed.Add(-2 * time.Hour)
	s2 := buildResetWork(t, repos["alpha"], "op-w28-f2", t2Closed, false)
	s2.Workflows[0].Experiments = map[string]string{"review_scope": "full"}
	s2.Workflows[1].Experiments = map[string]string{"review_scope": "full"}
	resetAt := workflowTime("2026-07-07T11:55:00Z")
	s2.Workflows = append(s2.Workflows, workmodel.Workflow{
		ResetRequestedAt: &resetAt,
		Experiments:      map[string]string{"review_scope": "incremental"}, // empty placeholder must be ignored!
	})
	t2 := taskmodel.Task{ID: "op-w28-f2", Title: "Reset consistent full", Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask, CreatedAt: &t2Created, ClosedAt: &t2Closed}

	t3, s3 := makeSimple("op-w28-i1", workflowTime("2026-07-08T12:00:00Z"), 30, 60_000, 1_200_000, "incremental")
	t4, s4 := makeSimple("op-w28-i2", workflowTime("2026-07-09T12:00:00Z"), 34, 70_000, 1_400_000, "incremental")

	// Mixed with missing (nil + full + incremental -> mixed).
	t5Closed := workflowTime("2026-07-10T12:00:00Z")
	t5Created := t5Closed.Add(-4 * time.Hour)
	s5 := buildResetWork(t, repos["alpha"], "op-w28-mixed", t5Closed, false)
	s5.Workflows[0].Experiments = nil
	s5.Workflows[1].Experiments = map[string]string{"review_scope": "full"}
	w2 := newStatsWork(t, "alpha", "op-w28-mixed", repos["alpha"], []statsRunSpec{{
		harness: "codex", model: "gpt-5", start: t5Closed.Add(-20 * time.Minute), doneAt: t5Closed.Add(-10 * time.Minute), tokens: 10_000, costMicroUSD: 200_000,
	}}, nil, nil, nil).Workflows[0]
	w2.Experiments = map[string]string{"review_scope": "incremental"}
	s5.Workflows = append(s5.Workflows, w2)
	t5 := taskmodel.Task{ID: "op-w28-mixed", Title: "Missing plus mixed", Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask, CreatedAt: &t5Created, ClosedAt: &t5Closed}

	// Missing plus single recorded (nil + incremental -> unrecorded).
	t6Closed := workflowTime("2026-07-11T12:00:00Z")
	t6Created := t6Closed.Add(-4 * time.Hour)
	s6 := buildResetWork(t, repos["alpha"], "op-w28-unrec", t6Closed, false)
	s6.Workflows[0].Experiments = nil
	s6.Workflows[1].Experiments = map[string]string{"review_scope": "incremental"}
	t6 := taskmodel.Task{ID: "op-w28-unrec", Title: "Missing plus single", Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask, CreatedAt: &t6Created, ClosedAt: &t6Closed}

	// Closed directly without Orpheus runs -> unrecorded.
	t7Closed := workflowTime("2026-07-12T12:00:00Z")
	t7 := taskmodel.Task{ID: "op-w28-norun", Title: "Direct closed", Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask, ClosedAt: &t7Closed}

	// Week 29 (2026-07-13..19): ONLY incremental (no full control in W29 -> must NOT borrow W28's control!).
	t8, s8 := makeSimple("op-w29-i1", workflowTime("2026-07-14T12:00:00Z"), 28, 50_000, 1_000_000, "incremental")

	// Week 30 (2026-07-20..22): 0 completed tasks (partial current week).

	// Beta repo fails if accessed; --repo alpha must skip beta cleanly!
	withWorkflowSources(t, fixture, map[string]taskSourceResult{
		repos["alpha"]: {tasks: []taskmodel.Task{t1, t2, t3, t4, t5, t6, t7, t8}},
		repos["beta"]:  {err: assert.AnError},
	})
	for _, snap := range []workmodel.State{s1, s2, s3, s4, s5, s6, s8} {
		saveReaderHistory(t, fixture, snap)
	}

	// Adversarial current environment must NOT override recorded workflow selections
	// (or enroll unrecorded/no-run tasks into incremental).
	fixture.options.Environment["ORPHEUS_EXPERIMENT_REVIEW_SCOPE"] = "incremental"

	// Run --experiment review_scope (no --control: catalog provides "full") with --group week and --repo alpha.
	out, stderr := fixture.mustExecute("task", "stats", "--experiment", "review_scope", "--group", "week", "--repo", "alpha", "--from", "2026-07-06", "--to", "2026-07-22")
	is.Empty(stderr, "excluded failing repo beta must not surface failures")
	assertMaxDisplayWidth(t, out, 80)

	is.Contains(out, "Experiment review_scope · completed tasks · UTC · by completion week")
	is.Contains(out, "repo: alpha · control: full (catalog)")
	// W28: 7 completed = full 2 + incremental 2 + 2 unrecorded + 1 mixed!
	// full = op-w28-f1 (Flow 40m, Tokens 90k, Cost $1.80, Execs 2) + op-w28-f2 (Flow 3h, Tokens 40k, Cost $0.80, Execs 2)
	//   -> means: Flow 1h50m, Tokens 65k, Cost $1.30, Executions 2.0
	// incremental = op-w28-i1 (Flow 30m, Tokens 70k, Cost $1.40, Execs 2) + op-w28-i2 (Flow 34m, Tokens 80k, Cost $1.60, Execs 2)
	//   -> means: Flow 32m (-70.9%), Tokens 75k (+15.4%), Cost $1.50 (+15.4%), Executions 2.0 (0%)
	is.Contains(out, "2026-W28")
	is.Contains(out, "7 completed · full 2 · incremental 2 · 2 unrecorded · 1 mixed")
	is.Regexp(`(?m)^Flow\s+1h50m\s+32m\s+-70\.9%\s+o-+\s+\|\s+out$`, out)
	is.Regexp(`(?m)^Executions\s+2\.0\s+2\.0\s+0%\s+=\s+in$`, out)
	is.Regexp(`(?m)^Tokens\s+65k\s+75k\s+\+15\.4%\s+\|-o-\s+out$`, out)
	is.Regexp(`(?m)^Cost\s+\$1\.30\s+\$1\.50\s+\+15\.4%\s+\|-o-\s+out$`, out)
	// W29: 1 completed = incremental 1; control full absent in W29 -> raw arm summary row!
	is.Contains(out, "2026-W29")
	is.Contains(out, "1 completed · incremental 1")
	is.Contains(out, `Control arm "full" has no observations; showing raw arm summaries only.`)
	is.Regexp(`(?m)^incremental\s+1\s+28m\s+15m\s+5m\s+2\.0\s+60k\s+\$1\.20\s+0/1$`, out)
	// W30: partial empty week.
	is.Contains(out, "2026-W30 (partial) · 0 completed tasks")

	// Verify population matches --view throughput on the exact same filters.
	throughput, stderr := fixture.mustExecute("task", "stats", "--view", "throughput", "--group", "week", "--repo", "alpha", "--from", "2026-07-06", "--to", "2026-07-22")
	is.Empty(stderr)
	is.Regexp(`(?m)^2026-W28\s+7\b`, throughput)
	is.Regexp(`(?m)^2026-W29\s+1\b`, throughput)
	is.Regexp(`(?m)^2026-W30\s+0\b`, throughput)
}

func TestIntegrationWorkflowTaskStatsExperimentSparseZeroControlAndValidation(t *testing.T) {
	t.Parallel()
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	fixture.options.Dependencies.Now = func() time.Time { return workflowTime("2026-07-15T12:00:00Z") }

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	// 1. Flag validation errors (fail before reading repos).
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"task id with experiment", []string{"task", "stats", "op-1", "--experiment", "review_scope"}, "aggregate stats flags cannot be combined with a task id"},
		{"view with experiment", []string{"task", "stats", "--view", "throughput", "--experiment", "review_scope"}, "--view cannot be combined with --experiment"},
		{"control without experiment", []string{"task", "stats", "--control", "full"}, "--control requires --experiment"},
		{"empty experiment name", []string{"task", "stats", "--experiment", "  "}, "--experiment requires an experiment name"},
		{"empty control name", []string{"task", "stats", "--experiment", "review_scope", "--control", "  "}, "--control requires an arm name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := fixture.execute(tc.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}

	// 2. Zero-valued control, n=1 samples, missing metric, control-only, control-absent, and no-recorded-selections.
	closed1 := workflowTime("2026-07-08T12:00:00Z")
	closed2 := workflowTime("2026-07-09T12:00:00Z")
	closed3 := workflowTime("2026-07-10T12:00:00Z")

	// Control arm "zero": measured 0 tokens, $0.00 cost, 0s working time, reviewed (10m).
	sCtrl1 := newStatsWork(t, "alpha", "op-z1", repo, []statsRunSpec{{
		harness: "codex", model: "gpt-5", start: closed1.Add(-20 * time.Minute), doneAt: closed1.Add(-15 * time.Minute),
		measuredZeroTokens: true, costMicroUSD: 0, costKind: workmodel.UsageCostKindPiReportedEstimated, zeroTiming: true,
	}}, []statsReviewSpec{
		{kind: "manual", start: closed1.Add(-14 * time.Minute), end: closed1.Add(-4 * time.Minute), passed: true},
	}, nil, &closed1)
	sCtrl1.Workflows[0].Experiments = map[string]string{"exp_sparse": "zero", "exp_ctrl_only": "base"}

	sCtrl2 := newStatsWork(t, "alpha", "op-z2", repo, []statsRunSpec{{
		harness: "codex", model: "gpt-5", start: closed2.Add(-20 * time.Minute), doneAt: closed2.Add(-15 * time.Minute),
		measuredZeroTokens: true, costMicroUSD: 0, costKind: workmodel.UsageCostKindPiReportedEstimated, zeroTiming: true,
	}}, []statsReviewSpec{
		{kind: "manual", start: closed2.Add(-14 * time.Minute), end: closed2.Add(-4 * time.Minute), passed: true},
	}, nil, &closed2)
	sCtrl2.Workflows[0].Experiments = map[string]string{"exp_sparse": "zero"}

	// Variant arm "single" (n=1): unreviewed (no Review duration), non-zero tokens/cost/working!
	sVar1 := newStatsWork(t, "alpha", "op-v1", repo, []statsRunSpec{{
		harness: "codex", model: "gpt-5", start: closed3.Add(-30 * time.Minute), doneAt: closed3.Add(-10 * time.Minute),
		tokens: 50_000, costMicroUSD: 1_000_000, workMin: 15, toolMin: 5,
	}}, nil, nil, nil)
	sVar1.Workflows[0].Experiments = map[string]string{"exp_sparse": "single", "exp_n1_ctrl": "variant"}

	tasks := []taskmodel.Task{
		{ID: "op-z1", Title: "Z1", Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask, ClosedAt: &closed1},
		{ID: "op-z2", Title: "Z2", Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask, ClosedAt: &closed2},
		{ID: "op-v1", Title: "V1", Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask, ClosedAt: &closed3},
	}
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: tasks}})
	saveReaderHistory(t, fixture, sCtrl1)
	saveReaderHistory(t, fixture, sCtrl2)
	saveReaderHistory(t, fixture, sVar1)
	windowArgs := []string{"--from", "2026-07-06", "--to", "2026-07-12"}

	// Zero-valued control + n=1 variant + missing metric in variant arm.
	sparseOut, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "exp_sparse", "--control", "zero", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, sparseOut, 80)
	// Cost, Tokens, Working have zero-valued control -> absolute change only, NO percentage/Inf, NO plot bar, Control = "-".
	is.Regexp(`(?m)^Working\s+0s\s+15m\s+\+15m\s+-\s+-$`, sparseOut)
	is.Regexp(`(?m)^Tokens\s+0\s+50k\s+\+50k\s+-\s+-$`, sparseOut)
	is.Regexp(`(?m)^Cost\s+\$0\.00\s+\$1\.00\s+\+\$1\.00\s+-\s+-$`, sparseOut)
	is.NotContains(sparseOut, "Inf")
	is.NotContains(sparseOut, "NaN")
	// Missing Review in variant shows control mean and "-" for variant & comparison.
	is.Regexp(`(?m)^Review\s+10m\s+-\s+-\s+-\s+-$`, sparseOut)
	is.Contains(sparseOut, "Difference +$1.00 (control mean is zero) · variant band unavailable (n<2)")
	is.Contains(sparseOut, "Control spread check omitted (fewer than 2 observations in an arm)")
	is.Contains(sparseOut, "Comparison unavailable (missing measurements in an arm)")

	// Control-only experiment -> raw summary + no variant message.
	ctrlOnly, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "exp_ctrl_only", "--control", "base"}, windowArgs...)...)
	is.Empty(stderr)
	is.Contains(ctrlOnly, `Only control arm "base" has observations; no variant to compare yet.`)
	is.Contains(ctrlOnly, "3 completed · base 1 · 2 unrecorded")
	is.NotContains(ctrlOnly, "Lift")
	is.Regexp(`(?m)^base\s+1\s+20m\s+0s\s+10m\s+1\.0\s+0\s+\$0\.00\s+0/1$`, ctrlOnly)

	// Named control absent -> raw summaries only.
	ctrlAbsent, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "exp_sparse", "--control", "nonexistent"}, windowArgs...)...)
	is.Empty(stderr)
	is.Contains(ctrlAbsent, `Control arm "nonexistent" has no observations; showing raw arm summaries only.`)
	is.NotContains(ctrlAbsent, "Lift")
	is.Regexp(`(?m)^zero\s+2\s+20m\s+0s\s+10m\s+1\.0\s+0\s+\$0\.00\s+0/2$`, ctrlAbsent)
	is.Regexp(`(?m)^single\s+1\s+30m\s+15m\s+-\s+1\.0\s+50k\s+\$1\.00\s+0/1$`, ctrlAbsent)

	// Experiment with no recorded selections at all -> explicit no-data message, no fabricated baseline.
	noData, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "never_recorded"}, windowArgs...)...)
	is.Empty(stderr)
	is.Contains(noData, "3 completed · 3 unrecorded")
	is.Contains(noData, `No recorded selections for experiment "never_recorded".`)
	is.NotContains(noData, "Lift")

	// Verify n=1 control with n=2 variant omits inside/outside while keeping variant band!
	sVar2 := newStatsWork(t, "alpha", "op-v2", repo, []statsRunSpec{{
		harness: "codex", model: "gpt-5", start: closed3.Add(-20 * time.Minute), doneAt: closed3.Add(-10 * time.Minute),
		tokens: 70_000, costMicroUSD: 1_400_000, workMin: 15, toolMin: 5,
	}}, nil, nil, &closed3)
	sVar2.Workflows[0].Experiments = map[string]string{"exp_n1_ctrl": "variant"}
	sCtrlSolo := newStatsWork(t, "alpha", "op-c1", repo, []statsRunSpec{{
		harness: "codex", model: "gpt-5", start: closed1.Add(-25 * time.Minute), doneAt: closed1.Add(-10 * time.Minute),
		tokens: 60_000, costMicroUSD: 1_200_000, workMin: 15, toolMin: 5,
	}}, nil, nil, &closed1)
	sCtrlSolo.Workflows[0].Experiments = map[string]string{"exp_n1_ctrl": "control"}
	saveReaderHistory(t, fixture, sVar2)
	saveReaderHistory(t, fixture, sCtrlSolo)
	tasks = append(tasks,
		taskmodel.Task{ID: "op-v2", Title: "V2", Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask, ClosedAt: &closed3},
		taskmodel.Task{ID: "op-c1", Title: "C1", Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask, ClosedAt: &closed1},
	)
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: tasks}})

	n1CtrlOut, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "exp_n1_ctrl", "--control", "control", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	// Flow: control=25m (n=1), variant=[30m, 20m] -> mean=25m, SD=~7.07m (n=2), exact equal (=), Control column MUST be "-" (omitted because control n<2)!
	is.Regexp(`(?m)^Flow\s+25m\s+25m\s+0%\s+-+=-+\s+-$`, n1CtrlOut)
	is.Contains(n1CtrlOut, "Control spread check omitted (fewer than 2 observations in an arm)")
	// Variant band IS computed and shown with concrete limits for n=2 variant metrics
	// (while Review has only 1 reviewed variant task so it stays unavailable).
	is.Contains(n1CtrlOut, "variant band 18m to 32m (-28.3% to +28.3%)")
	is.Contains(n1CtrlOut, "variant band 45.9k to 74.1k (-23.6% to +23.6%)")
	is.Contains(n1CtrlOut, "variant band $0.917157 to $1.482843 (-23.6% to +23.6%)")
	is.NotContains(n1CtrlOut, "~ near-zero", "near-zero legend must be omitted when all lifts are exact")
}
