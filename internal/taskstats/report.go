package taskstats

import (
	"fmt"
	"sort"
	"strings"
	"time"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
)

// PeriodReport pairs a chronological (or pooled) period with its shared summary.
type PeriodReport struct {
	Period  Period
	Summary GroupSummary
}

// ModelGroupReport pairs a typed model identity or pair with its compact labels
// and shared whole-task and role summaries.
type ModelGroupReport struct {
	Implementer      ModelIdentity
	ImplementerLabel string
	Reviewer         ModelIdentity
	ReviewerLabel    string
	Summary          GroupSummary
}

// ModelPeriodBlock holds the model-grouped rows for one period (or pooled window).
type ModelPeriodBlock struct {
	Period        Period
	SelectedTasks int
	Groups        []ModelGroupReport
}

// Report is the non-rendering aggregate task statistics report for one view.
type Report struct {
	View                       View
	Group                      Group
	Window                     DateWindow
	Repos                      []string
	SelectedTasks              int
	TasksWithoutCompletionDate int

	Periods      []PeriodReport
	ModelPeriods []ModelPeriodBlock
	EffortLegend []LegendEntry
	Experiment   *ExperimentReport
}

// BuildReport selects completed tasks once and projects the requested aggregate view.
func BuildReport(
	snapshot taskmodel.SnapshotResult,
	stateLoader StateLoader,
	opts ReportOptions,
) (Report, []taskmodel.RepoFailure) {
	experimentName := strings.TrimSpace(opts.Experiment)
	view := opts.View
	if experimentName != "" {
		view = ViewExperiment
	} else if view == "" {
		view = ViewRecap
	}
	group := opts.Group
	if group == "" {
		group = DefaultGroup(view)
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	selection, failures := SelectCompletedTasks(snapshot, stateLoader, SelectionOptions{
		From:         opts.From,
		To:           opts.To,
		Repositories: opts.Repositories,
		Now:          now,
	})
	if experimentName != "" {
		return ExperimentReportFromSelection(selection, experimentName, opts.Control, group, opts.Repositories, now), failures
	}
	report := ReportFromSelection(selection, view, group, opts.Repositories, now)
	return report, failures
}

// ReportFromSelection builds an aggregate view directly from an existing
// completed-task selection without re-reading snapshots or task history.
func ReportFromSelection(
	selection Selection,
	view View,
	group Group,
	repos []string,
	now time.Time,
) Report {
	if view == "" {
		view = ViewRecap
	}
	if group == "" {
		group = DefaultGroup(view)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	report := Report{
		View:                       view,
		Group:                      group,
		Window:                     selection.Window,
		Repos:                      append([]string(nil), repos...),
		SelectedTasks:              len(selection.Observations),
		TasksWithoutCompletionDate: selection.TasksWithoutCompletionDate,
	}
	if len(selection.Observations) == 0 {
		return report
	}

	periods, byPeriod := partitionByPeriod(group, selection.Window, selection.Observations, now)
	if !IsModelView(view) {
		report.Periods = make([]PeriodReport, len(periods))
		for i, period := range periods {
			report.Periods[i] = PeriodReport{
				Period:  period,
				Summary: Summarize(byPeriod[period.Key]),
			}
		}
		return report
	}

	report.ModelPeriods, report.EffortLegend = buildModelBlocks(view, periods, byPeriod, selection.Observations)
	return report
}

func buildModelBlocks(
	view View,
	periods []Period,
	byPeriod map[string][]TaskObservation,
	allObservations []TaskObservation,
) ([]ModelPeriodBlock, []LegendEntry) {
	implIDs := make([]ModelIdentity, 0, len(allObservations))
	revIDs := make([]ModelIdentity, 0, len(allObservations))
	for _, obs := range allObservations {
		implIDs = append(implIDs, obs.Implementer)
		revIDs = append(revIDs, obs.Reviewer)
	}
	implLabeler := NewIdentityLabeler(implIDs)
	revLabeler := NewIdentityLabeler(revIDs)

	blocks := make([]ModelPeriodBlock, len(periods))
	for i, period := range periods {
		periodObs := byPeriod[period.Key]
		blocks[i] = ModelPeriodBlock{
			Period:        period,
			SelectedTasks: len(periodObs),
			Groups:        partitionModels(view, periodObs, implLabeler, revLabeler),
		}
	}

	var legend []LegendEntry
	switch view {
	case ViewImplementationModel:
		legend = implLabeler.Legend()
	case ViewReviewerModel:
		legend = revLabeler.Legend()
	case ViewModelPair:
		legend = mergeLegendEntries(implLabeler.Legend(), revLabeler.Legend())
	}
	return blocks, legend
}

func partitionModels(
	view View,
	observations []TaskObservation,
	implLabeler *IdentityLabeler,
	revLabeler *IdentityLabeler,
) []ModelGroupReport {
	if len(observations) == 0 {
		return nil
	}
	buckets := map[ModelPair][]TaskObservation{}
	for _, obs := range observations {
		var key ModelPair
		switch view {
		case ViewImplementationModel:
			key = ModelPair{Implementer: obs.Implementer}
		case ViewReviewerModel:
			key = ModelPair{Reviewer: obs.Reviewer}
		case ViewModelPair:
			key = ModelPair{Implementer: obs.Implementer, Reviewer: obs.Reviewer}
		}
		buckets[key] = append(buckets[key], obs)
	}

	groups := make([]ModelGroupReport, 0, len(buckets))
	for key, groupObs := range buckets {
		group := ModelGroupReport{
			Implementer: key.Implementer,
			Reviewer:    key.Reviewer,
			Summary:     Summarize(groupObs),
		}
		if view == ViewImplementationModel || view == ViewModelPair {
			group.ImplementerLabel = implLabeler.Label(key.Implementer)
		}
		if view == ViewReviewerModel || view == ViewModelPair {
			group.ReviewerLabel = revLabeler.Label(key.Reviewer)
		}
		groups = append(groups, group)
	}

	sortModelGroups(view, groups)
	return groups
}

func sortModelGroups(view View, groups []ModelGroupReport) {
	sort.Slice(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		aRank, bRank := modelGroupSpecialRank(view, a), modelGroupSpecialRank(view, b)
		if aRank != bRank {
			return aRank < bRank
		}
		if a.Summary.Selected != b.Summary.Selected {
			return a.Summary.Selected > b.Summary.Selected
		}
		if a.ImplementerLabel != b.ImplementerLabel {
			return a.ImplementerLabel < b.ImplementerLabel
		}
		if a.ReviewerLabel != b.ReviewerLabel {
			return a.ReviewerLabel < b.ReviewerLabel
		}
		if a.Implementer.ExactDescription() != b.Implementer.ExactDescription() {
			return a.Implementer.ExactDescription() < b.Implementer.ExactDescription()
		}
		return a.Reviewer.ExactDescription() < b.Reviewer.ExactDescription()
	})
}

func modelGroupSpecialRank(view View, group ModelGroupReport) int {
	switch view {
	case ViewImplementationModel:
		return group.Implementer.specialRank()
	case ViewReviewerModel:
		return group.Reviewer.specialRank()
	default:
		if group.Implementer.Kind != ModelIdentityConcrete {
			return 10 + group.Implementer.specialRank()
		}
		return group.Reviewer.specialRank()
	}
}

func partitionByPeriod(
	group Group,
	window DateWindow,
	observations []TaskObservation,
	now time.Time,
) ([]Period, map[string][]TaskObservation) {
	if group == GroupAll {
		period := Period{Key: "All", Pooled: true}
		if window.From != nil {
			period.Start = *window.From
		}
		if window.ToExclusive != nil {
			period.End = *window.ToExclusive
		}
		return []Period{period}, map[string][]TaskObservation{period.Key: observations}
	}

	byPeriod := map[string][]TaskObservation{}
	minAt := observations[0].CompletedAt
	maxAt := observations[0].CompletedAt
	for _, obs := range observations {
		key := periodKey(obs.CompletedAt, group)
		byPeriod[key] = append(byPeriod[key], obs)
		if obs.CompletedAt.Before(minAt) {
			minAt = obs.CompletedAt
		}
		if obs.CompletedAt.After(maxAt) {
			maxAt = obs.CompletedAt
		}
	}

	startDate := utcMidnight(minAt)
	if window.From != nil {
		startDate = utcMidnight(*window.From)
	}
	endInclusive := utcMidnight(maxAt)
	if window.ToExclusive != nil {
		endInclusive = utcMidnight(window.ToExclusive.AddDate(0, 0, -1))
	}
	if endInclusive.Before(startDate) {
		endInclusive = startDate
	}

	periods := make([]Period, 0)
	curStart := periodStart(startDate, group)
	lastStart := periodStart(endInclusive, group)
	for !curStart.After(lastStart) {
		curEnd := nextPeriodStart(curStart, group)
		periods = append(periods, Period{
			Key:     periodKey(curStart, group),
			Start:   curStart,
			End:     curEnd,
			Partial: isPeriodPartial(curStart, curEnd, window, now),
		})
		curStart = curEnd
	}
	return periods, byPeriod
}

func periodKey(at time.Time, group Group) string {
	at = at.UTC()
	switch group {
	case GroupMonth:
		return at.Format("2006-01")
	case GroupWeek:
		year, week := at.ISOWeek()
		return fmt.Sprintf("%04d-W%02d", year, week)
	default:
		return at.Format("2006-01-02")
	}
}

func periodStart(date time.Time, group Group) time.Time {
	d := utcMidnight(date)
	switch group {
	case GroupMonth:
		return time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC)
	case GroupWeek:
		daysSinceMonday := (int(d.Weekday()) + 6) % 7
		return d.AddDate(0, 0, -daysSinceMonday)
	default:
		return d
	}
}

func nextPeriodStart(start time.Time, group Group) time.Time {
	switch group {
	case GroupMonth:
		return start.AddDate(0, 1, 0)
	case GroupWeek:
		return start.AddDate(0, 0, 7)
	default:
		return start.AddDate(0, 0, 1)
	}
}

func isPeriodPartial(start time.Time, end time.Time, window DateWindow, now time.Time) bool {
	now = now.UTC()
	if !now.Before(start) && now.Before(end) {
		return true
	}
	if window.From != nil && window.From.UTC().After(start) {
		return true
	}
	if window.ToExclusive != nil && window.ToExclusive.UTC().Before(end) {
		return true
	}
	return false
}
