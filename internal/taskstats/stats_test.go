package taskstats_test

import (
	"math"
	"testing"
	"time"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/taskstats"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildReportHandlesISOWeekYearBoundariesInUTC(t *testing.T) {
	// 2021-01-01 00:30+01:00 is 2020-12-31 23:30 UTC; both timestamps belong to ISO week 2020-W53.
	first := time.Date(2021, 1, 1, 0, 30, 0, 0, time.FixedZone("UTC+1", 3600))
	second := time.Date(2021, 1, 1, 0, 30, 0, 0, time.UTC)
	from := time.Date(2020, 12, 31, 0, 0, 0, 0, time.UTC)
	toExcl := time.Date(2021, 1, 2, 0, 0, 0, 0, time.UTC)
	snapshot := taskmodel.SnapshotResult{
		Repositories: []taskmodel.RepositorySnapshot{{
			Repository: taskmodel.Repository{ID: "alpha"},
			Tasks: []taskmodel.Task{
				{ID: "a", Status: taskmodel.StatusClosed, ClosedAt: &first},
				{ID: "b", Status: taskmodel.StatusClosed, ClosedAt: &second},
			},
		}},
	}

	for _, tc := range []struct {
		group    taskstats.Group
		wantKeys []string
		wantDone []int
	}{
		{taskstats.GroupDay, []string{"2020-12-31", "2021-01-01"}, []int{1, 1}},
		{taskstats.GroupWeek, []string{"2020-W53"}, []int{2}},
		{taskstats.GroupMonth, []string{"2020-12", "2021-01"}, []int{1, 1}},
	} {
		t.Run(string(tc.group), func(t *testing.T) {
			report, failures := taskstats.BuildReport(snapshot, emptyStateLoader{}, taskstats.ReportOptions{
				View:  taskstats.ViewThroughput,
				Group: tc.group,
				From:  &from,
				To:    &toExcl,
				Now:   time.Date(2021, 2, 1, 0, 0, 0, 0, time.UTC),
			})
			require.Empty(t, failures)
			require.Len(t, report.Periods, len(tc.wantKeys))
			for i, p := range report.Periods {
				assert.Equal(t, tc.wantKeys[i], p.Period.Key)
				assert.Equal(t, tc.wantDone[i], p.Summary.Selected)
			}
		})
	}
}

func TestIdentityLabelerPreservesDistinctIDsUnderCollisionsAndReservedNames(t *testing.T) {
	labeler := taskstats.NewIdentityLabeler([]taskstats.ModelIdentity{
		{Kind: taskstats.ModelIdentityConcrete, Model: "vendor/mixed", Harness: "pi", Thinking: "default"},
		{Kind: taskstats.ModelIdentityConcrete, Model: "alpha/gpt-5", Harness: "codex", Thinking: "high"},
		{Kind: taskstats.ModelIdentityConcrete, Model: "beta/gpt-5", Harness: "codex", Thinking: "high"},
		{Kind: taskstats.ModelIdentityConcrete, Model: "solo/gpt-5-mini", Harness: "", Thinking: "h"},
		{Kind: taskstats.ModelIdentityConcrete, Model: "solo/gpt-5-mini", Harness: "codex", Thinking: "high"},
		{Kind: taskstats.ModelIdentityConcrete, Model: "solo/custom", Harness: "pi", Thinking: "minimal"},
		{Kind: taskstats.ModelIdentityConcrete, Model: "solo/custom", Harness: "pi", Thinking: "low"},
	})

	assert.Equal(t, "vendor/mixed", labeler.Label(taskstats.ModelIdentity{Kind: taskstats.ModelIdentityConcrete, Model: "vendor/mixed", Harness: "pi", Thinking: "default"}), "must not shorten to reserved label 'mixed'")
	assert.Equal(t, "alpha/gpt-5", labeler.Label(taskstats.ModelIdentity{Kind: taskstats.ModelIdentityConcrete, Model: "alpha/gpt-5", Harness: "codex", Thinking: "high"}))
	assert.Equal(t, "beta/gpt-5", labeler.Label(taskstats.ModelIdentity{Kind: taskstats.ModelIdentityConcrete, Model: "beta/gpt-5", Harness: "codex", Thinking: "high"}))
	// "h" and "high" would both map to ":h", so raw thinking values are preserved without merging!
	assert.Equal(t, "gpt-5-mini@?:h", labeler.Label(taskstats.ModelIdentity{Kind: taskstats.ModelIdentityConcrete, Model: "solo/gpt-5-mini", Harness: "", Thinking: "h"}))
	assert.Equal(t, "gpt-5-mini@codex:high", labeler.Label(taskstats.ModelIdentity{Kind: taskstats.ModelIdentityConcrete, Model: "solo/gpt-5-mini", Harness: "codex", Thinking: "high"}))
	// Non-standard thinking level stays distinguishable alongside standard low -> l.
	assert.Equal(t, "custom:minimal", labeler.Label(taskstats.ModelIdentity{Kind: taskstats.ModelIdentityConcrete, Model: "solo/custom", Harness: "pi", Thinking: "minimal"}))
	assert.Equal(t, "custom:l", labeler.Label(taskstats.ModelIdentity{Kind: taskstats.ModelIdentityConcrete, Model: "solo/custom", Harness: "pi", Thinking: "low"}))
	assert.Equal(t, []taskstats.LegendEntry{{Suffix: "l", Description: "low"}}, labeler.Legend())
}

func TestSummarizeComputesExactNearestRankP75AndMidpointMedian(t *testing.T) {
	obs := make([]taskstats.TaskObservation, 0, 4)
	for _, mins := range []int{10, 20, 30, 100} {
		obs = append(obs, taskstats.TaskObservation{
			Full: taskstats.DurationValue{Applicable: true, Known: true, Value: time.Duration(mins) * time.Minute},
		})
	}
	got := taskstats.Summarize(obs)
	assert.Equal(t, 4, got.Full.Known)
	assert.Equal(t, 40*time.Minute, got.Full.Mean)
	assert.Equal(t, 25*time.Minute, got.Full.Median)
	assert.Equal(t, 30*time.Minute, got.Full.P75, "nearest-rank ceil(0.75*4)=3 -> 3rd sorted value (30m)")
	assert.True(t, got.Full.HasSD)
	assert.InDelta(t, math.Sqrt(5000.0/3.0)*float64(time.Minute), got.Full.SDNanos, 1e6, "sample SD of [10m,20m,30m,100m] = sqrt(5000/3)m")
}

type emptyStateLoader struct{}

func (emptyStateLoader) LoadForInspection(_, _ string, _ bool) (taskstate.TaskState, error) {
	return taskstate.TaskState{}, nil
}
