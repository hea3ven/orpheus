//go:build workflow

package cli_test

import (
	"io"
	"regexp"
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
	//   Full: 6h; Impl lifecycle: [40m, 50m, 60m] -> mean 50m, SD 10m
	//   Agent (whole & impl): [14m, 18m, 22m] -> mean 18m; Tool (impl): [10m, 12m, 14m] -> mean 12m
	//   Elapsed (impl): [20m, 15m, 15m] -> mean 16m40s (17m)
	//   Tokens: [90k, 100k, 110k] -> mean 100k; Cost: [$1.80, $2.00, $2.20] -> mean $2.00 (harness-reported)
	//   Review Attempts: [2, 1] (2/3 reviewed, 0/3 AI-reviewed) -> mean 1.5; repaired=1/3
	// Brief (n=3):
	//   Impl lifecycle: [34m, 40m, 46m] -> mean 40m, SD 6m -> band [34m, 46m] (-32% to -8%), lift -20%, Control 50m is OUT
	//   Agent: [16m, 17m, 18m] -> mean 17m, SD 1m -> band [16m, 18m] (-11.1% to 0%), lift -5.6%, Control 18m is IN (exact endpoint!)
	//   Tool: [8m, 10m, 12m] -> mean 10m, SD 2m -> band [8m, 12m] (-33.3% to 0%), lift -16.7%, Control 12m is IN (exact endpoint!)
	//   Elapsed (impl): [15m, 15m, 15m] -> mean 15m, SD 0s (point-width), lift -10%, Control 17m is OUT
	//   Tokens: [100k, 100.4k, 100.8k] -> mean 100.4k -> near-zero lift (+0.4%), triggers ~ on plot!
	//   Cost: [$1.50, $1.80, $2.10] -> mean $1.80, SD $0.30 -> band [$1.50, $2.10] (-25% to +5%), lift -10%, Control $2.00 is IN
	//   Review Attempts: [1, 1, 1] -> mean 1.0 (-33.3%), SD 0.0 (point-width), Control 1.5 is OUT; repaired=0/3 (-33.3 pp)
	// Indexed (n=2):
	//   Impl lifecycle: [50m, 58m] -> mean 54m (+8%)
	//   Agent: [14m, 16m] -> mean 15m (-16.7%); Tool: [8m, 10m] -> mean 9m (-25%); Elapsed: [20m, 20m] -> mean 20m (+20%)
	//   Tokens: [100k, 120k] -> mean 110k (+10%)
	//   Cost: [$2.40, $2.60] -> mean $2.50 (+25%), SD ~$0.14 -> Control $2.00 is OUT (API-equivalent -> mixed pricing bases!)
	//   Review Attempts: [2, 2] -> mean 2.0 (+33.3%), SD 0.0 (point-width), Control 1.5 is OUT; repaired=2/2 (+66.7 pp)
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

	// Shared symmetric plot scale across both variant scorecards (driven by Indexed Tool band -36.8% -> +/-50%).
	briefHeaderRe := regexp.MustCompile(`(?m)^Metric\s+Standard\s+Brief\s+Lift\s+-50%\s+0\s+\+50%\s+Control$`)
	indexedHeaderRe := regexp.MustCompile(`(?m)^Metric\s+Standard\s+Indexed\s+Lift\s+-50%\s+0\s+\+50%\s+Control$`)
	briefLoc := briefHeaderRe.FindStringIndex(out)
	indexedLoc := indexedHeaderRe.FindStringIndex(out)
	require.NotNil(t, briefLoc, "Brief scorecard must share the symmetric -50%..+50% plot scale header")
	require.NotNil(t, indexedLoc, "Indexed scorecard must share the symmetric -50%..+50% plot scale header")
	require.Greater(t, indexedLoc[0], briefLoc[0])

	// Brief vs Standard scorecard rows (including exact section order, straddling band, near-zero ~, and exact endpoints).
	briefCard := out[briefLoc[0]:indexedLoc[0]]
	assertExperimentSectionOrder(t, briefCard)

	briefThrough := sectionSlice(t, briefCard, "Task throughput\n", "Task consumption\n")
	is.Regexp(`(?m)^  Full task time\s+6h\s+6h\s+0%\s+=\s+in$`, briefThrough)
	is.Regexp(`(?m)^  Implementation lifecycle\s+50m\s+40m\s+-20%\s+-+o-+\|\s+out$`, briefThrough)
	is.Regexp(`(?m)^  Agent time\s+18m\s+17m\s+-5\.6%\s+-+o\|\s+in$`, briefThrough)

	briefCons := sectionSlice(t, briefCard, "Task consumption\n", "Implementation (")
	is.Regexp(`(?m)^  Tokens\s+100k\s+100k\s+\+0\.4%\s+~\s+in$`, briefCons)
	is.Regexp(`(?m)^  Cost\s+\$2\.00\s+\$1\.80\s+-10%\s+-+o-+\|-+\s+in$`, briefCons)

	briefImpl := sectionSlice(t, briefCard, "Implementation (Standard 3/3 · Brief 3/3)", "Review (")
	is.Regexp(`(?m)^  Elapsed time\s+17m\s+15m\s+-10%\s+o\s+\|\s+out$`, briefImpl)
	is.Regexp(`(?m)^  Agent time\s+18m\s+17m\s+-5\.6%\s+-+o\|\s+in$`, briefImpl)
	is.Regexp(`(?m)^  Tool time\s+12m\s+10m\s+-16\.7%\s+-+o-+\|\s+in$`, briefImpl)
	is.Regexp(`(?m)^  Tokens\s+100k\s+100k\s+\+0\.4%\s+~\s+in$`, briefImpl)
	is.Regexp(`(?m)^  Cost\s+\$2\.00\s+\$1\.80\s+-10%\s+-+o-+\|-+\s+in$`, briefImpl)

	briefRev := sectionSlice(t, briefCard, "Review (reviewed: Standard 2/3, Brief 3/3 · AI: Standard 0/3, Brief 0/3)", "Sync conflict resolver (")
	is.Regexp(`(?m)^  Attempts\s+1\.5\s+1\.0\s+-33\.3%\s+o\s+\|\s+out$`, briefRev)
	is.Contains(briefCard, "Sync conflict resolver (Standard 0/3 · Brief 0/3)")
	is.Contains(briefCard, "Repaired: 1/3 vs 0/3 · -33.3 pp")

	// Indexed vs Standard scorecard rows (including positive right-of-zero marks and point-width SD).
	detailStart := strings.Index(out, "--detail  Brief vs Standard")
	require.Greater(t, detailStart, indexedLoc[0])
	indexedCard := out[indexedLoc[0]:detailStart]
	assertExperimentSectionOrder(t, indexedCard)

	indexedThrough := sectionSlice(t, indexedCard, "Task throughput\n", "Task consumption\n")
	is.Regexp(`(?m)^  Implementation lifecycle\s+50m\s+54m\s+\+8%\s+\|-*o-+\s+in$`, indexedThrough)
	is.Regexp(`(?m)^  Agent time\s+18m\s+15m\s+-16\.7%\s+-+o-+\|\s+out$`, indexedThrough)

	indexedCons := sectionSlice(t, indexedCard, "Task consumption\n", "Implementation (")
	is.Regexp(`(?m)^  Tokens\s+100k\s+110k\s+\+10%\s+-+\|o-+\s+in$`, indexedCons)
	is.Regexp(`(?m)^  Cost\s+\$2\.00\s+\$2\.50\s+\+25%\s+\|\s+-+o\s+out$`, indexedCons)

	indexedImpl := sectionSlice(t, indexedCard, "Implementation (Standard 3/3 · Indexed 2/2)", "Review (")
	is.Regexp(`(?m)^  Elapsed time\s+17m\s+20m\s+\+20%\s+\|\s+o\s+out$`, indexedImpl)
	is.Regexp(`(?m)^  Agent time\s+18m\s+15m\s+-16\.7%\s+-+o-+\|\s+out$`, indexedImpl)
	is.Regexp(`(?m)^  Tool time\s+12m\s+9m\s+-25%\s+-+o-+\s+\|\s+out$`, indexedImpl)
	is.Regexp(`(?m)^  Tokens\s+100k\s+110k\s+\+10%\s+-+\|o-+\s+in$`, indexedImpl)
	is.Regexp(`(?m)^  Cost\s+\$2\.00\s+\$2\.50\s+\+25%\s+\|\s+-+o\s+out$`, indexedImpl)

	indexedRev := sectionSlice(t, indexedCard, "Review (reviewed: Standard 2/3, Indexed 2/2 · AI: Standard 0/3, Indexed 0/2)", "Sync conflict resolver (")
	is.Regexp(`(?m)^  Attempts\s+1\.5\s+2\.0\s+\+33\.3%\s+\|\s+o\s+out$`, indexedRev)
	is.Contains(indexedCard, "Repaired: 1/3 vs 2/2 · +66.7 pp")

	// Legend includes near-zero marker since +0.4% rounded onto zero column.
	is.Contains(out, "| control (0%)")
	is.Contains(out, "~ near-zero")

	// Detail checks: section-grouped comparison blocks, worked bands, point-width SD, rates, and supporting metrics.
	is.Contains(out, "--detail  Brief vs Standard · Task throughput")
	is.Contains(out, "Difference -10m (-20%) · variant band 34m to 46m (-32% to -8%)")
	is.Contains(out, "Control outside variant spread")
	is.Contains(out, "--detail  Brief vs Standard · Task consumption")
	is.Contains(out, "Difference -$0.20 (-10%) · variant band $1.50 to $2.10 (-25% to +5%)")
	is.Contains(out, "Control inside variant spread")
	is.Contains(out, "--detail  Brief vs Standard · Implementation")
	is.Contains(strings.Join(strings.Fields(out), " "), "variant band 15m to 15m (-10% to -10%) (point-width)")
	is.Contains(out, "variant band 8m to 12m (-33.3% to 0%)")
	is.Contains(out, "--detail  Brief vs Standard · Review")
	is.Contains(strings.Join(strings.Fields(out), " "), "Difference -0.5 (-33.3%) · variant band 1.0 to 1.0 (-33.3% to -33.3%) (point-width)")
	is.Contains(out, "--detail  Brief vs Standard · Sync conflict resolver")
	is.Contains(out, "--detail  Brief vs Standard · Rates")
	is.Contains(out, "First pass: Standard 1/2 (50.0%) vs Brief 3/3 (100.0%) · +50.0 pp")
	is.Contains(out, "--detail  Standard · supporting metrics")
	is.Contains(out, "Working mean 30m")
	is.Contains(out, "Review intervals mean 10m")
	is.Contains(out, "repeat reviews 1")

	// 2. Changing --control updates baseline and labels.
	flipped, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "context_pack", "--control", "Brief"}, windowArgs...)...)
	is.Empty(stderr)
	is.Contains(flipped, "control: Brief (explicit)")
	is.Contains(flipped, "10 completed · Brief 3 · Standard 3 · Indexed 2 · 1 unrecorded · 1 mixed")
	is.Regexp(`(?m)^  Implementation lifecycle\s+40m\s+50m\s+\+25%`, flipped)

	// 3. Omitting --control on historical/unregistered experiment shows 5-section raw summaries and explains --control.
	noCtrl, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "context_pack", "--detail"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, noCtrl, 80)
	is.Contains(noCtrl, "control: none")
	is.Contains(strings.Join(strings.Fields(noCtrl), " "), `No control arm configured for "context_pack". Pass --control <arm> to compare variants.`)
	is.NotContains(noCtrl, "Lift", "raw arm summaries must not render a Lift comparison column")
	rawDetailStart := strings.Index(noCtrl, "--detail  Brief · distributions and supporting metrics")
	require.Greater(t, rawDetailStart, 0)
	rawCompact := noCtrl[:rawDetailStart]
	assertExperimentSectionOrder(t, rawCompact)
	is.Regexp(`(?m)^Metric\s+Brief\s+Standard\s+Indexed$`, rawCompact)

	rawThrough := sectionSlice(t, rawCompact, "Task throughput\n", "Task consumption\n")
	is.Regexp(`(?m)^  Full task time\s+6h\s+6h\s+6h$`, rawThrough)
	is.Regexp(`(?m)^  Implementation lifecycle\s+40m\s+50m\s+54m$`, rawThrough)
	is.Regexp(`(?m)^  Agent time\s+17m\s+18m\s+15m$`, rawThrough)

	rawCons := sectionSlice(t, rawCompact, "Task consumption\n", "Implementation (")
	is.Regexp(`(?m)^  Tokens\s+100k\s+100k\s+110k$`, rawCons)
	is.Regexp(`(?m)^  Cost\s+\$1\.80\s+\$2\.00\s+\$2\.50$`, rawCons)

	rawImpl := sectionSlice(t, rawCompact, "Implementation (Brief 3/3 · Standard 3/3 · Indexed 2/2)", "Review (")
	is.Regexp(`(?m)^  Elapsed time\s+15m\s+17m\s+20m$`, rawImpl)
	is.Regexp(`(?m)^  Agent time\s+17m\s+18m\s+15m$`, rawImpl)
	is.Regexp(`(?m)^  Tool time\s+10m\s+12m\s+9m$`, rawImpl)
	is.Regexp(`(?m)^  Tokens\s+100k\s+100k\s+110k$`, rawImpl)
	is.Regexp(`(?m)^  Cost\s+\$1\.80\s+\$2\.00\s+\$2\.50$`, rawImpl)

	rawRev := sectionSlice(t, rawCompact, "Review (", "Sync conflict resolver (")
	is.Contains(strings.Join(strings.Fields(rawRev), " "), "Review (reviewed: Brief 3/3, Standard 2/3, Indexed 2/2 · AI: Brief 0/3, Standard 0/3, Indexed 0/2)")
	is.Regexp(`(?m)^  Attempts\s+1\.0\s+1\.5\s+2\.0$`, rawRev)
	is.Regexp(`(?m)^  Tokens\s+-\s+-\s+-$`, rawRev)

	rawSync := sectionSlice(t, rawCompact, "Sync conflict resolver (Brief 0/3 · Standard 0/3 · Indexed 0/2)", "\nRepaired:")
	is.Regexp(`(?m)^  Cost\s+-\s+-\s+-$`, rawSync)
	is.Contains(rawCompact, "Repaired: Brief 0/3 · Standard 1/3 · Indexed 2/2")

	// Control-free --detail renders all five primary distribution sections (with reviewed-task denominator on Attempts) and Supporting.
	rawDetail := noCtrl[rawDetailStart:]
	stdRawDetail := sectionSlice(t, rawDetail, "--detail  Standard · distributions and supporting metrics", "--detail  Indexed · distributions and supporting metrics")
	assertExperimentRawDetailSectionOrder(t, stdRawDetail)

	stdRawImpl := sectionSlice(t, stdRawDetail, "  Implementation\n", "  Review\n")
	is.Contains(stdRawImpl, "Elapsed time mean 17m · median 15m · p75 20m")
	is.Contains(stdRawImpl, "Agent time mean 18m · median 18m · p75 22m · SD 4m · 3/3")
	is.Contains(stdRawImpl, "Tool time mean 12m · median 12m · p75 14m · SD 2m · 3/3")
	is.Contains(strings.Join(strings.Fields(stdRawImpl), " "), "Cost $6.00 known · mean $2.00 · median $2.00 · p75 $2.20 · 3/3 · basis harness-reported · SD $0.20")

	stdRawRev := sectionSlice(t, stdRawDetail, "  Review\n", "  Sync conflict resolver\n")
	is.Contains(strings.Join(strings.Fields(stdRawRev), " "), "Attempts total 3 · mean 1.5 · median 1.5 · p75 2.0 · SD 0.7 · 2/2 reviewed; 3 done")
	is.Contains(strings.Join(strings.Fields(stdRawRev), " "), "Elapsed time mean - · median - · p75 - · SD - · 0/0 AI-reviewed; 3 done")

	stdRawSupport := stdRawDetail[strings.Index(stdRawDetail, "  Supporting\n"):]
	is.Contains(stdRawSupport, "Working mean 30m · median 30m · p75 36m · SD 6m · 3/3")
	is.Contains(strings.Join(strings.Fields(stdRawSupport), " "), "Review intervals mean 10m · median 10m · p75 12m · SD 2m50s · 2/2 reviewed; 3 done")
	is.Contains(stdRawSupport, "Executions total 4 · mean 1.3 · median 1.0 · p75 2.0 · SD 0.6 · 3/3")

	// 4. Narrow terminal degrades cleanly without exceeding width (both comparison and raw summary).
	fixture.options.Dependencies.Terminal.OutputWidth = func(io.Writer) (int, bool) { return 48, true }
	narrow, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "context_pack", "--control", "Standard"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, narrow, 48)
	is.Contains(narrow, "Brief vs Standard")
	is.Contains(narrow, "Implementation lifecycle: 50m -> 40m (-20%)")

	narrowRaw, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "context_pack"}, windowArgs...)...)
	is.Empty(stderr)
	assertMaxDisplayWidth(t, narrowRaw, 48)
	is.Contains(narrowRaw, "Implementation lifecycle: Brief 40m")
	is.Contains(strings.Join(strings.Fields(narrowRaw), " "), "Attempts: Brief 1.0 · Standard 1.5 · Indexed 2.0")
}

func TestIntegrationWorkflowTaskStatsExperimentRoleBreakdownConcurrencyAndCoverage(t *testing.T) {
	t.Parallel()
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	fixture.options.Dependencies.Now = func() time.Time { return workflowTime("2026-07-15T12:00:00Z") }

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	exitZero := 0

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

	// Control arm "full" (n=3):
	// op-f1: Full 2h, Flow 50m, Impl 2 runs (elapsed 12m+8m=20m, agent 6m+3m=9m, tool 4m+2m=6m, 200k, $4.00),
	//   Review 2 rounds:
	//     Round 1: TWO CONCURRENT AI reviewers overlapping [t+13..t+18] (5m) and [t+13..t+17] (4m) -> sum elapsed 9m (not 5m wall-clock!),
	//              agent 3m+2m=5m, tool 1m+1m=2m, tokens 60k+40k=100k, cost $1.20+$0.80=$2.00, blocked.
	//     Round 2: 1 AI reviewer (elapsed 3m, agent 1m, tool 2m, 20k, $0.40), passed.
	//     -> Attempts=2 (NOT 3 executions!), AI Elapsed=12m, AI Agent=6m, AI Tool=4m, AI Tokens=120k, AI Cost=$2.40.
	//   Sync conflict resolver: 1 execution (elapsed 6m, agent 3m, tool 2m, 30k, $0.60).
	//   Whole task: Agent 18m, Tokens 350k, Cost $7.00.
	cF1 := workflowTime("2026-07-06T12:00:00Z")
	sF1 := cF1.Add(-50 * time.Minute)
	snapF1 := newStatsWork(t, "alpha", "op-f1", repo, []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: sF1, doneAt: sF1.Add(12 * time.Minute), tokens: 120_000, costMicroUSD: 2_400_000, workMin: 10, toolMin: 4},
		{harness: "codex", model: "gpt-5", start: sF1.Add(20 * time.Minute), doneAt: sF1.Add(28 * time.Minute), tokens: 80_000, costMicroUSD: 1_600_000, workMin: 5, toolMin: 2, followUpReviewIdx: 1},
	}, []statsReviewSpec{
		{kind: "agent", harness: "pi", model: "gpt-5.5", start: sF1.Add(13 * time.Minute), end: sF1.Add(18 * time.Minute), tokens: 60_000, costMicroUSD: 1_200_000, workMin: 4, toolMin: 1, blocked: true},
		{kind: "agent", harness: "pi", model: "gpt-5.5", start: sF1.Add(29 * time.Minute), end: sF1.Add(32 * time.Minute), tokens: 20_000, costMicroUSD: 400_000, workMin: 3, toolMin: 2, passed: true},
	}, &statsSyncSpec{
		harness: "codex", model: "gpt-5", start: sF1.Add(34 * time.Minute), end: sF1.Add(40 * time.Minute), tokens: 30_000, costMicroUSD: 600_000, workMin: 5, toolMin: 2,
	}, &cF1)
	// Add a second concurrent AI reviewer to Review Round 1 (same start time t+13m, ends t+17m -> 4m).
	snapF1.Workflows[0].ReviewContracts[0].Slots = append(snapF1.Workflows[0].ReviewContracts[0].Slots, workmodel.ReviewSlot{Kind: workmodel.ReviewAgent, ConfigKey: "ai-second"})
	r1Phase := snapF1.Workflows[0].Phases[2].(*workmodel.ReviewPhase)
	r1Phase.Steps = append(r1Phase.Steps, &workmodel.AgentReviewStep{
		Slot: 1,
		Execution: workmodel.AgentExecution{
			Harness:   "pi",
			Model:     "gpt-5.5",
			StartedAt: sF1.Add(13 * time.Minute),
			Process:   &workmodel.ExitedProcess{At: sF1.Add(17 * time.Minute), Code: &exitZero},
			Timing:    &workmodel.ExecutionTiming{WorkingMillis: 3 * 60_000, ToolMillis: 1 * 60_000},
			Usage:     &workmodel.Usage{TotalTokens: 40_000},
			Cost:      &workmodel.UsageCost{Kind: workmodel.UsageCostKindEstimatedAPIEquivalent, Currency: "USD", AmountMicroUSD: 800_000},
		},
		Report: &workmodel.ReviewReport{},
	})
	snapF1.Workflows[0].Experiments = map[string]string{"review_scope": "full"}

	// op-f2: Full 4h, Flow 40m, Impl 1 run (elapsed 16m, agent 8m, tool 4m, 160k, $3.20),
	//   Review 1 checks-only round (counted in Attempts, excluded from AI review role!), no sync.
	cF2 := workflowTime("2026-07-07T12:00:00Z")
	sF2 := cF2.Add(-40 * time.Minute)
	snapF2 := newStatsWork(t, "alpha", "op-f2", repo, []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: sF2, doneAt: sF2.Add(16 * time.Minute), tokens: 160_000, costMicroUSD: 3_200_000, workMin: 12, toolMin: 4},
	}, []statsReviewSpec{
		{kind: "check", start: sF2.Add(17 * time.Minute), end: sF2.Add(22 * time.Minute), passed: true},
	}, nil, &cF2)
	snapF2.Workflows[0].Experiments = map[string]string{"review_scope": "full"}

	// op-f3: Full 3h, Flow 30m, Impl 2 runs:
	//   Run 1: interrupted (no exit -> Impl Elapsed incomplete!) + nil timing (Impl Agent/Tool & Whole Agent incomplete!), 40k, $0.80.
	//   Run 2: succeeded (elapsed 10m, agent 5m, tool 3m, 140k, $2.80).
	//   -> Impl Tokens=180k & Cost=$3.60 stay complete; Elapsed/Agent/Tool excluded from Impl mean; Whole Agent excluded from Task mean.
	//   Review 1 AI round (elapsed 6m, agent 2m, tool 2m, 60k, $1.20), passed. No sync.
	cF3 := workflowTime("2026-07-08T12:00:00Z")
	sF3 := cF3.Add(-30 * time.Minute)
	snapF3 := newStatsWork(t, "alpha", "op-f3", repo, []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: sF3, doneAt: sF3.Add(5 * time.Minute), interrupted: true, tokens: 40_000, costMicroUSD: 800_000},
		{harness: "codex", model: "gpt-5", start: sF3.Add(6 * time.Minute), doneAt: sF3.Add(16 * time.Minute), tokens: 140_000, costMicroUSD: 2_800_000, workMin: 8, toolMin: 3},
	}, []statsReviewSpec{
		{kind: "agent", harness: "pi", model: "gpt-5.5", start: sF3.Add(17 * time.Minute), end: sF3.Add(23 * time.Minute), tokens: 60_000, costMicroUSD: 1_200_000, workMin: 4, toolMin: 2, passed: true},
	}, nil, &cF3)
	snapF3.Workflows[0].Experiments = map[string]string{"review_scope": "full"}

	// Variant arm "incremental" (n=3):
	// op-i1: Full 2h, Flow 36m, Impl (elapsed 18m, agent 9m, tool 5m, 180k, $3.60),
	//   Review 1 AI round (elapsed 4m, agent 2m, tool 1m, 40k, $0.80),
	//   Sync 1 exec (elapsed 4m, agent 2m, tool 1m, 20k, $0.40).
	cI1 := workflowTime("2026-07-09T12:00:00Z")
	sI1 := cI1.Add(-36 * time.Minute)
	snapI1 := newStatsWork(t, "alpha", "op-i1", repo, []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: sI1, doneAt: sI1.Add(18 * time.Minute), tokens: 180_000, costMicroUSD: 3_600_000, workMin: 14, toolMin: 5},
	}, []statsReviewSpec{
		{kind: "agent", harness: "pi", model: "gpt-5.5", start: sI1.Add(19 * time.Minute), end: sI1.Add(23 * time.Minute), tokens: 40_000, costMicroUSD: 800_000, workMin: 3, toolMin: 1, passed: true},
	}, &statsSyncSpec{
		harness: "codex", model: "gpt-5", start: sI1.Add(25 * time.Minute), end: sI1.Add(29 * time.Minute), tokens: 20_000, costMicroUSD: 400_000, workMin: 3, toolMin: 1,
	}, &cI1)
	snapI1.Workflows[0].Experiments = map[string]string{"review_scope": "incremental"}

	// op-i2: Full 2h, Flow 24m, Impl (elapsed 18m, agent 8m, tool 4m, 180k, $3.60),
	//   Review 1 AI round (elapsed 4m, agent 2m, tool 1m, 40k, $0.80),
	//   Sync 1 exec (elapsed 2m, agent 1m, measured-zero tool 0s, 10k, MISSING cost -> excluded from Sync & Whole Cost!).
	cI2 := workflowTime("2026-07-10T12:00:00Z")
	sI2 := cI2.Add(-24 * time.Minute)
	snapI2 := newStatsWork(t, "alpha", "op-i2", repo, []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: sI2, doneAt: sI2.Add(18 * time.Minute), tokens: 180_000, costMicroUSD: 3_600_000, workMin: 12, toolMin: 4},
	}, []statsReviewSpec{
		{kind: "agent", harness: "pi", model: "gpt-5.5", start: sI2.Add(19 * time.Minute), end: sI2.Add(23 * time.Minute), tokens: 40_000, costMicroUSD: 800_000, workMin: 3, toolMin: 1, passed: true},
	}, &statsSyncSpec{
		harness: "codex", model: "gpt-5", start: sI2.Add(20 * time.Minute), end: sI2.Add(22 * time.Minute), tokens: 10_000, costMicroUSD: 0, workMin: 1, toolMin: 0,
	}, &cI2)
	// Clear sync cost on op-i2 to simulate missing cost measurement on sync only.
	for _, phase := range snapI2.Workflows[0].Phases {
		if ext, ok := phase.(*workmodel.ExternalReviewPhase); ok {
			ext.BranchSyncs[0].ConflictResolution.Execution.Cost = nil
		}
	}
	snapI2.Workflows[0].Experiments = map[string]string{"review_scope": "incremental"}

	// op-i3: Full 2h, Flow 30m, Impl (elapsed 18m, agent 10m, tool 6m, 180k, $3.60),
	//   Review 1 manual-only round (counted in Attempts, excluded from AI review role!), no sync.
	cI3 := workflowTime("2026-07-11T12:00:00Z")
	sI3 := cI3.Add(-30 * time.Minute)
	snapI3 := newStatsWork(t, "alpha", "op-i3", repo, []statsRunSpec{
		{harness: "codex", model: "gpt-5", start: sI3, doneAt: sI3.Add(18 * time.Minute), tokens: 180_000, costMicroUSD: 3_600_000, workMin: 16, toolMin: 6},
	}, []statsReviewSpec{
		{kind: "manual", start: sI3.Add(19 * time.Minute), end: sI3.Add(24 * time.Minute), passed: true},
	}, nil, &cI3)
	snapI3.Workflows[0].Experiments = map[string]string{"review_scope": "incremental"}

	tasks := []taskmodel.Task{
		makeTask("op-f1", 2, cF1),
		makeTask("op-f2", 4, cF2),
		makeTask("op-f3", 3, cF3),
		makeTask("op-i1", 2, cI1),
		makeTask("op-i2", 2, cI2),
		makeTask("op-i3", 2, cI3),
	}
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: tasks}})
	for _, snap := range []workmodel.State{snapF1, snapF2, snapF3, snapI1, snapI2, snapI3} {
		saveReaderHistory(t, fixture, snap)
	}

	out, stderr := fixture.mustExecute("task", "stats", "--experiment", "review_scope", "--from", "2026-07-06", "--to", "2026-07-12", "--detail")
	is.Empty(stderr)
	assertMaxDisplayWidth(t, out, 80)

	detailIdx := strings.Index(out, "--detail  incremental vs full")
	require.Greater(t, detailIdx, 0)
	compact := out[:detailIdx]
	assertExperimentSectionOrder(t, compact)

	// Task throughput & Task consumption (whole-task scope).
	taskThrough := sectionSlice(t, compact, "Task throughput", "Task consumption")
	is.Regexp(`(?m)^  Full task time\s+3h\s+2h\s+-33\.3%`, taskThrough)
	is.Regexp(`(?m)^  Implementation lifecycle\s+40m\s+30m\s+-25%`, taskThrough)
	is.Regexp(`(?m)^  Agent time\s+13m\s+11m\s+-12\.8%`, taskThrough)

	taskCons := sectionSlice(t, compact, "Task consumption", "Implementation (")
	is.Regexp(`(?m)^  Tokens\s+250k\s+217k\s+-13\.3%`, taskCons)
	is.Regexp(`(?m)^  Cost\s+\$5\.00\s+\$4\.20\s+-16%`, taskCons)

	// Implementation role: unchanged tokens/cost (0%), interrupted/missing timing excluded from means.
	implSec := sectionSlice(t, compact, "Implementation (full 3/3 · incremental 3/3)", "Review (")
	is.Regexp(`(?m)^  Elapsed time\s+18m\s+18m\s+0%\s+=\s+in$`, implSec)
	is.Regexp(`(?m)^  Agent time\s+8m30s\s+9m\s+\+5\.9%`, implSec)
	is.Regexp(`(?m)^  Tool time\s+5m\s+5m\s+0%`, implSec)
	is.Regexp(`(?m)^  Tokens\s+180k\s+180k\s+0%\s+=\s+in$`, implSec)
	is.Regexp(`(?m)^  Cost\s+\$3\.60\s+\$3\.60\s+0%\s+=\s+in$`, implSec)

	// Review role: Attempts averaged over 3/3 reviewed (counting concurrent dual-reviewer round as 1,
	// including checks-only and manual-only); timing/tokens/cost over 2/3 AI-reviewed with summed concurrent elapsed!
	revSec := sectionSlice(t, compact, "Review (reviewed: full 3/3, incremental 3/3 · AI: full 2/3, incremental 2/3)", "Sync conflict resolver (")
	is.Regexp(`(?m)^  Attempts\s+1\.3\s+1\.0\s+-25%`, revSec)
	is.Regexp(`(?m)^  Elapsed time\s+9m\s+4m\s+-55\.6%`, revSec)
	is.Regexp(`(?m)^  Agent time\s+4m\s+2m\s+-50%`, revSec)
	is.Regexp(`(?m)^  Tool time\s+3m\s+1m\s+-66\.7%`, revSec)
	is.Regexp(`(?m)^  Tokens\s+90k\s+40k\s+-55\.6%`, revSec)
	is.Regexp(`(?m)^  Cost\s+\$1\.80\s+\$0\.80\s+-55\.6%`, revSec)

	// Sync conflict resolver: averaged over participating tasks only (1/3 full, 2/3 incremental);
	// measured 0s tool time on op-i2 averages with 1m on op-i1 to 30s; missing cost on op-i2 leaves $0.40 over 1/2!
	syncSec := sectionSlice(t, compact, "Sync conflict resolver (full 1/3 · incremental 2/3)", "\nTask throughput · ")
	is.Regexp(`(?m)^  Elapsed time\s+6m\s+3m\s+-50%`, syncSec)
	is.Regexp(`(?m)^  Agent time\s+3m\s+1m30s\s+-50%`, syncSec)
	is.Regexp(`(?m)^  Tool time\s+2m\s+30s\s+-75%`, syncSec)
	is.Regexp(`(?m)^  Tokens\s+30k\s+15k\s+-50%`, syncSec)
	is.Regexp(`(?m)^  Cost\s+\$0\.60\s+\$0\.40\s+-33\.3%`, syncSec)

	// Section-attributed coverage notes in compact footer cleanly separate each incomplete measurement.
	is.Contains(compact, "Task throughput · Agent time measured: full 2/3 · incremental 3/3")
	is.Contains(compact, "Task consumption · Cost measured: full 3/3 · incremental 2/3")
	is.Contains(strings.Join(strings.Fields(compact), " "), "Implementation · Elapsed time, Agent time, Tool time measured: full 2/3 · incremental 3/3")
	is.Contains(compact, "Sync conflict resolver · Cost measured: full 1/1 · incremental 1/2")
	is.NotContains(compact, "Review · ", "all participating review tasks have complete measurements")

	// Detail verifies participation and incomplete measurement attribution per section.
	detail := out[detailIdx:]
	is.Contains(detail, "--detail  incremental vs full · Sync conflict resolver")
	is.Contains(detail, "full  1/1 measured (1 with sync; 3 done)  mean $0.60")
	is.Contains(detail, "incremental  1/2 measured (2 with sync; 3 done)  mean $0.40")
	is.Contains(detail, "--detail  incremental vs full · Review")
	is.Contains(detail, "full  2/2 measured (2 AI-reviewed; 3 done)  mean 9m")
	is.Contains(detail, "Implementation known cost $10.80 known")
	is.Contains(detail, "AI review known cost $3.60 known")
	is.Contains(detail, "Sync conflict resolver known cost $0.40 partial known")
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
	// full = op-w28-f1 (Flow 40m, Whole Tokens 90k, Cost $1.80; Impl 80k/$1.60; Review 1 round, AI 10k/$0.20)
	//      + op-w28-f2 (Flow 3h, Whole Tokens 40k, Cost $0.80; Impl 40k/$0.80; Review 2 manual rounds)
	//   -> means: Impl lifecycle 1h50m, Whole Tokens 65k, Cost $1.30; Impl Tokens 60k, Cost $1.20; Review Attempts 1.5, AI Tokens 10k
	// incremental = op-w28-i1 (Flow 30m, Whole 70k/$1.40) + op-w28-i2 (Flow 34m, Whole 80k/$1.60)
	//   -> means: Impl lifecycle 32m (-70.9%), Whole Tokens 75k (+15.4%), Cost $1.50 (+15.4%); Impl Tokens 65k (+8.3%); Review Attempts 1.0 (-33.3%), AI Tokens 10k (0%)
	w28Start := strings.Index(out, "2026-W28")
	w29Start := strings.Index(out, "2026-W29")
	require.Greater(t, w28Start, 0)
	require.Greater(t, w29Start, w28Start)
	w28 := out[w28Start:w29Start]
	is.Contains(w28, "7 completed · full 2 · incremental 2 · 2 unrecorded · 1 mixed")
	w28Through := sectionSlice(t, w28, "Task throughput\n", "Task consumption\n")
	is.Regexp(`(?m)^  Implementation lifecycle\s+1h50m\s+32m\s+-70\.9%\s+o-+\s+\|\s+out$`, w28Through)
	w28Cons := sectionSlice(t, w28, "Task consumption\n", "Implementation (")
	is.Regexp(`(?m)^  Tokens\s+65k\s+75k\s+\+15\.4%\s+\|-*o-+\s+out$`, w28Cons)
	is.Regexp(`(?m)^  Cost\s+\$1\.30\s+\$1\.50\s+\+15\.4%\s+\|-*o-+\s+out$`, w28Cons)
	w28Impl := sectionSlice(t, w28, "Implementation (full 2/2 · incremental 2/2)", "Review (")
	is.Regexp(`(?m)^  Tokens\s+60k\s+65k\s+\+8\.3%`, w28Impl)
	is.Regexp(`(?m)^  Cost\s+\$1\.20\s+\$1\.30\s+\+8\.3%`, w28Impl)
	w28Rev := sectionSlice(t, w28, "Review (reviewed: full 2/2, incremental 2/2 · AI: full 1/2, incremental 2/2)", "Sync conflict resolver (")
	is.Regexp(`(?m)^  Attempts\s+1\.5\s+1\.0\s+-33\.3%\s+o\s+\|\s+out$`, w28Rev)
	is.Regexp(`(?m)^  Tokens\s+10k\s+10k\s+0%\s+=\s+-$`, w28Rev)

	// W29: 1 completed = incremental 1; control full absent in W29 -> 5-section raw arm summary with condensed Review heading!
	w30Start := strings.Index(out, "2026-W30")
	require.Greater(t, w30Start, w29Start)
	w29 := out[w29Start:w30Start]
	is.Contains(w29, "1 completed · incremental 1")
	is.Contains(w29, `Control arm "full" has no observations; showing raw arm summaries only.`)
	assertExperimentSectionOrder(t, w29)
	is.Regexp(`(?m)^Metric\s+incremental$`, w29)

	w29Through := sectionSlice(t, w29, "Task throughput\n", "Task consumption\n")
	is.Regexp(`(?m)^  Implementation lifecycle\s+28m$`, w29Through)
	is.Regexp(`(?m)^  Agent time\s+9m$`, w29Through)
	w29Cons := sectionSlice(t, w29, "Task consumption\n", "Implementation (")
	is.Regexp(`(?m)^  Tokens\s+60k$`, w29Cons)
	is.Regexp(`(?m)^  Cost\s+\$1\.20$`, w29Cons)
	w29Impl := sectionSlice(t, w29, "Implementation (incremental 1/1)", "Review (")
	is.Regexp(`(?m)^  Elapsed time\s+10m$`, w29Impl)
	is.Regexp(`(?m)^  Agent time\s+6m$`, w29Impl)
	is.Regexp(`(?m)^  Tool time\s+4m$`, w29Impl)
	is.Regexp(`(?m)^  Tokens\s+50k$`, w29Impl)
	is.Regexp(`(?m)^  Cost\s+\$1\.00$`, w29Impl)
	w29Rev := sectionSlice(t, w29, "Review (incremental 1/1)", "Sync conflict resolver (")
	is.Regexp(`(?m)^  Attempts\s+1\.0$`, w29Rev)
	is.Regexp(`(?m)^  Elapsed time\s+5m$`, w29Rev)
	is.Regexp(`(?m)^  Agent time\s+3m$`, w29Rev)
	is.Regexp(`(?m)^  Tool time\s+2m$`, w29Rev)
	is.Regexp(`(?m)^  Tokens\s+10k$`, w29Rev)
	is.Regexp(`(?m)^  Cost\s+\$0\.20$`, w29Rev)
	is.Contains(w29, "Sync conflict resolver (incremental 0/1)")
	is.Contains(w29, "Repaired: incremental 0/1")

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

	// 2. Zero-valued control (including measured 0s elapsed, 0s agent/tool, 0 tokens, $0.00 cost),
	//    n=1 samples, missing metric, control-only, control-absent, and no-recorded-selections.
	closed1 := workflowTime("2026-07-08T12:00:00Z")
	closed2 := workflowTime("2026-07-09T12:00:00Z")
	closed3 := workflowTime("2026-07-10T12:00:00Z")

	// Control arm "zero": measured 0s elapsed (doneAt == start), 0s agent/tool, 0 tokens, $0.00 cost, reviewed (manual).
	sCtrl1 := newStatsWork(t, "alpha", "op-z1", repo, []statsRunSpec{{
		harness: "codex", model: "gpt-5", start: closed1.Add(-20 * time.Minute), doneAt: closed1.Add(-20 * time.Minute),
		measuredZeroTokens: true, costMicroUSD: 0, costKind: workmodel.UsageCostKindPiReportedEstimated, zeroTiming: true,
	}}, []statsReviewSpec{
		{kind: "manual", start: closed1.Add(-14 * time.Minute), end: closed1.Add(-4 * time.Minute), passed: true},
	}, nil, &closed1)
	sCtrl1.Workflows[0].Experiments = map[string]string{"exp_sparse": "zero", "exp_ctrl_only": "base"}

	sCtrl2 := newStatsWork(t, "alpha", "op-z2", repo, []statsRunSpec{{
		harness: "codex", model: "gpt-5", start: closed2.Add(-20 * time.Minute), doneAt: closed2.Add(-20 * time.Minute),
		measuredZeroTokens: true, costMicroUSD: 0, costKind: workmodel.UsageCostKindPiReportedEstimated, zeroTiming: true,
	}}, []statsReviewSpec{
		{kind: "manual", start: closed2.Add(-14 * time.Minute), end: closed2.Add(-4 * time.Minute), passed: true},
	}, nil, &closed2)
	sCtrl2.Workflows[0].Experiments = map[string]string{"exp_sparse": "zero"}

	// Variant arm "single" (n=1): unreviewed (no Review attempts), non-zero elapsed/agent/tool/tokens/cost!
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
	sparseDetailIdx := strings.Index(sparseOut, "--detail  single vs zero")
	require.Greater(t, sparseDetailIdx, 0)
	sparseCompact := sparseOut[:sparseDetailIdx]
	// Measured-zero control metrics -> absolute change only, NO percentage/Inf, NO plot bar, Control = "-".
	sparseThrough := sectionSlice(t, sparseCompact, "Task throughput\n", "Task consumption\n")
	is.Regexp(`(?m)^  Full task time\s+-\s+-\s+-\s+-\s+-$`, sparseThrough)
	is.Regexp(`(?m)^  Agent time\s+0s\s+10m\s+\+10m\s+-\s+-$`, sparseThrough)

	sparseCons := sectionSlice(t, sparseCompact, "Task consumption\n", "Implementation (")
	is.Regexp(`(?m)^  Tokens\s+0\s+50k\s+\+50k\s+-\s+-$`, sparseCons)
	is.Regexp(`(?m)^  Cost\s+\$0\.00\s+\$1\.00\s+\+\$1\.00\s+-\s+-$`, sparseCons)

	sparseImpl := sectionSlice(t, sparseCompact, "Implementation (zero 2/2 · single 1/1)", "Review (")
	is.Regexp(`(?m)^  Elapsed time\s+0s\s+20m\s+\+20m\s+-\s+-$`, sparseImpl)
	is.Regexp(`(?m)^  Agent time\s+0s\s+10m\s+\+10m\s+-\s+-$`, sparseImpl)
	is.Regexp(`(?m)^  Tool time\s+0s\s+5m\s+\+5m\s+-\s+-$`, sparseImpl)
	is.Regexp(`(?m)^  Tokens\s+0\s+50k\s+\+50k\s+-\s+-$`, sparseImpl)
	is.Regexp(`(?m)^  Cost\s+\$0\.00\s+\$1\.00\s+\+\$1\.00\s+-\s+-$`, sparseImpl)
	is.NotContains(sparseOut, "Inf")
	is.NotContains(sparseOut, "NaN")
	// Missing Review Attempts in variant shows control mean and "-" for variant & comparison.
	sparseRev := sectionSlice(t, sparseCompact, "Review (reviewed: zero 2/2, single 0/1 · AI: zero 0/2, single 0/1)", "Sync conflict resolver (")
	is.Regexp(`(?m)^  Attempts\s+1\.0\s+-\s+-\s+-\s+-$`, sparseRev)
	is.Contains(sparseOut, "Difference +$1.00 (control mean is zero) · variant band unavailable (n<2)")
	is.Contains(sparseOut, "Control spread check omitted (fewer than 2 observations in an arm)")
	is.Contains(sparseOut, "Comparison unavailable (missing measurements in an arm)")

	// Control-only experiment -> 5-section raw summary + no variant message + raw footer coverage note.
	ctrlOnly, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "exp_ctrl_only", "--control", "base"}, windowArgs...)...)
	is.Empty(stderr)
	is.Contains(ctrlOnly, `Only control arm "base" has observations; no variant to compare yet.`)
	is.Contains(ctrlOnly, "3 completed · base 1 · 2 unrecorded")
	is.NotContains(ctrlOnly, "Lift")
	assertExperimentSectionOrder(t, ctrlOnly)
	ctrlOnlyThrough := sectionSlice(t, ctrlOnly, "Task throughput\n", "Task consumption\n")
	is.Regexp(`(?m)^  Implementation lifecycle\s+20m$`, ctrlOnlyThrough)
	ctrlOnlyCons := sectionSlice(t, ctrlOnly, "Task consumption\n", "Implementation (")
	is.Regexp(`(?m)^  Tokens\s+0$`, ctrlOnlyCons)
	is.Regexp(`(?m)^  Cost\s+\$0\.00$`, ctrlOnlyCons)
	ctrlOnlyImpl := sectionSlice(t, ctrlOnly, "Implementation (base 1/1)", "Review (")
	is.Regexp(`(?m)^  Elapsed time\s+0s$`, ctrlOnlyImpl)
	is.Regexp(`(?m)^  Tokens\s+0$`, ctrlOnlyImpl)
	is.Regexp(`(?m)^  Cost\s+\$0\.00$`, ctrlOnlyImpl)
	ctrlOnlyRev := sectionSlice(t, ctrlOnly, "Review (reviewed: base 1/1 · AI: base 0/1)", "Sync conflict resolver (")
	is.Regexp(`(?m)^  Attempts\s+1\.0$`, ctrlOnlyRev)
	is.Contains(ctrlOnly, "Sync conflict resolver (base 0/1)")
	is.Contains(ctrlOnly, "Task throughput · Full task time measured: base 0/1")
	is.Contains(ctrlOnly, "Repaired: base 0/1")

	// Named control absent -> 5-section raw summaries only + raw footer coverage note.
	ctrlAbsent, stderr := fixture.mustExecute(append([]string{"task", "stats", "--experiment", "exp_sparse", "--control", "nonexistent"}, windowArgs...)...)
	is.Empty(stderr)
	is.Contains(ctrlAbsent, `Control arm "nonexistent" has no observations; showing raw arm summaries only.`)
	is.NotContains(ctrlAbsent, "Lift")
	assertExperimentSectionOrder(t, ctrlAbsent)
	ctrlAbsentThrough := sectionSlice(t, ctrlAbsent, "Task throughput\n", "Task consumption\n")
	is.Regexp(`(?m)^  Implementation lifecycle\s+20m\s+30m$`, ctrlAbsentThrough)
	ctrlAbsentCons := sectionSlice(t, ctrlAbsent, "Task consumption\n", "Implementation (")
	is.Regexp(`(?m)^  Tokens\s+0\s+50k$`, ctrlAbsentCons)
	is.Regexp(`(?m)^  Cost\s+\$0\.00\s+\$1\.00$`, ctrlAbsentCons)
	ctrlAbsentImpl := sectionSlice(t, ctrlAbsent, "Implementation (zero 2/2 · single 1/1)", "Review (")
	is.Regexp(`(?m)^  Elapsed time\s+0s\s+20m$`, ctrlAbsentImpl)
	is.Regexp(`(?m)^  Tokens\s+0\s+50k$`, ctrlAbsentImpl)
	is.Regexp(`(?m)^  Cost\s+\$0\.00\s+\$1\.00$`, ctrlAbsentImpl)
	ctrlAbsentRev := sectionSlice(t, ctrlAbsent, "Review (reviewed: zero 2/2, single 0/1 · AI: zero 0/2, single 0/1)", "Sync conflict resolver (")
	is.Regexp(`(?m)^  Attempts\s+1\.0\s+-$`, ctrlAbsentRev)
	is.Contains(ctrlAbsent, "Sync conflict resolver (zero 0/2 · single 0/1)")
	is.Contains(ctrlAbsent, "Task throughput · Full task time measured: zero 0/2 · single 0/1")
	is.Contains(ctrlAbsent, "Repaired: zero 0/2 · single 0/1")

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
	// Implementation lifecycle: control=25m (n=1), variant=[30m, 20m] -> mean=25m, SD=~7.07m (n=2), exact equal (=), Control column MUST be "-" (omitted because control n<2)!
	is.Regexp(`(?m)^  Implementation lifecycle\s+25m\s+25m\s+0%\s+-+=-+\s+-$`, n1CtrlOut)
	is.Contains(n1CtrlOut, "Control spread check omitted (fewer than 2 observations in an arm)")
	// Variant band IS computed and shown with concrete limits for n=2 variant metrics.
	is.Contains(n1CtrlOut, "variant band 18m to 32m (-28.3% to +28.3%)")
	is.Contains(n1CtrlOut, "variant band 45.9k to 74.1k (-23.6% to +23.6%)")
	is.Contains(strings.Join(strings.Fields(n1CtrlOut), " "), "variant band $0.917157 to $1.482843 (-23.6% to +23.6%)")
	is.NotContains(n1CtrlOut, "~ near-zero", "near-zero legend must be omitted when all lifts are exact")
}

func assertExperimentSectionOrder(t *testing.T, output string) {
	t.Helper()
	markers := []string{
		"Task throughput\n",
		"  Full task time",
		"  Implementation lifecycle",
		"  Agent time",
		"Task consumption\n",
		"  Tokens",
		"  Cost",
		"Implementation (",
		"  Elapsed time",
		"  Agent time",
		"  Tool time",
		"  Tokens",
		"  Cost",
		"Review (",
		"  Attempts",
		"  Elapsed time",
		"  Agent time",
		"  Tool time",
		"  Tokens",
		"  Cost",
		"Sync conflict resolver (",
		"  Elapsed time",
		"  Agent time",
		"  Tool time",
		"  Tokens",
		"  Cost",
	}
	pos := 0
	for _, marker := range markers {
		idx := strings.Index(output[pos:], marker)
		require.NotEqual(t, -1, idx, "expected %q after offset %d in output:\n%s", marker, pos, output)
		pos += idx + len(marker)
	}
}

func assertExperimentRawDetailSectionOrder(t *testing.T, output string) {
	t.Helper()
	markers := []string{
		"  Task throughput\n",
		"    Full task time ",
		"    Implementation lifecycle ",
		"    Agent time ",
		"  Task consumption\n",
		"    Tokens ",
		"    Cost ",
		"  Implementation\n",
		"    Elapsed time ",
		"    Agent time ",
		"    Tool time ",
		"    Tokens ",
		"    Cost ",
		"  Review\n",
		"    Attempts ",
		"    Elapsed time ",
		"    Agent time ",
		"    Tool time ",
		"    Tokens ",
		"    Cost ",
		"  Sync conflict resolver\n",
		"    Elapsed time ",
		"    Agent time ",
		"    Tool time ",
		"    Tokens ",
		"    Cost ",
		"  Supporting\n",
	}
	pos := 0
	for _, marker := range markers {
		idx := strings.Index(output[pos:], marker)
		require.NotEqual(t, -1, idx, "expected %q after offset %d in raw detail output:\n%s", marker, pos, output)
		pos += idx + len(marker)
	}
}

func sectionSlice(t *testing.T, output string, startMarker string, endMarker string) string {
	t.Helper()
	start := strings.Index(output, startMarker)
	require.NotEqual(t, -1, start, "missing start marker %q in output:\n%s", startMarker, output)
	rest := output[start:]
	end := strings.Index(rest, endMarker)
	require.NotEqual(t, -1, end, "missing end marker %q after %q in output:\n%s", endMarker, startMarker, output)
	return rest[:end]
}
