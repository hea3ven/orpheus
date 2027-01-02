package taskstats

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/experimentcatalog"
)

// ExperimentControlSource indicates how the control arm was resolved.
type ExperimentControlSource string

const (
	ExperimentControlNone     ExperimentControlSource = "none"
	ExperimentControlCatalog  ExperimentControlSource = "catalog"
	ExperimentControlExplicit ExperimentControlSource = "explicit"
)

// ExperimentMetricUnit identifies how a numeric metric comparison is formatted.
type ExperimentMetricUnit string

const (
	ExperimentMetricDuration ExperimentMetricUnit = "duration"
	ExperimentMetricCount    ExperimentMetricUnit = "count"
	ExperimentMetricTokens   ExperimentMetricUnit = "tokens"
	ExperimentMetricMicroUSD ExperimentMetricUnit = "micro_usd"
)

// ControlBandPosition classifies where the control mean falls relative to the
// variant +/- 1 SD band.
type ControlBandPosition string

const (
	ControlBandUnavailable ControlBandPosition = ""
	ControlBandInside      ControlBandPosition = "in"
	ControlBandOutside     ControlBandPosition = "out"
)

// Experiment section names in report display order.
const (
	ExperimentSectionTaskThroughput       = "Task throughput"
	ExperimentSectionTaskConsumption      = "Task consumption"
	ExperimentSectionImplementation       = "Implementation"
	ExperimentSectionReview               = "Review"
	ExperimentSectionSyncConflictResolver = "Sync conflict resolver"
)

// ExperimentArmParticipation records per-arm completed and role-participating task counts.
type ExperimentArmParticipation struct {
	Selected            int
	ImplementationTasks int
	ReviewedTasks       int
	AIReviewedTasks     int
	SyncConflictTasks   int
}

// Participation returns the completed and role-participating task counts for one arm summary.
func (s GroupSummary) Participation() ExperimentArmParticipation {
	return ExperimentArmParticipation{
		Selected:            s.Selected,
		ImplementationTasks: s.Implementation.Role.Tasks,
		ReviewedTasks:       s.Review.ReviewedTasks,
		AIReviewedTasks:     s.Review.AIReviewedTasks,
		SyncConflictTasks:   s.SyncConflict.Tasks,
	}
}

// ExperimentArmMetric captures one arm's stats for a single experiment report metric.
type ExperimentArmMetric struct {
	Section         string
	Label           string
	ApplicableLabel string
	RoleScoped      bool
	Unit            ExperimentMetricUnit
	Stats           ExperimentMetricArmStats
}

// ExperimentMetricArmStats captures one arm's distribution for one numeric metric.
type ExperimentMetricArmStats struct {
	Selected     int
	Applicable   int
	Known        int
	HasTotal     bool
	TotalPartial bool
	Total        int64
	Mean         float64
	Median       float64
	P75          float64
	HasSD        bool
	SD           float64
	CostBases    CostBases
}

// ExperimentNumericComparison compares one numeric metric for a variant against a control.
type ExperimentNumericComparison struct {
	Section         string
	Label           string
	ApplicableLabel string
	RoleScoped      bool
	Unit            ExperimentMetricUnit
	Control         ExperimentMetricArmStats
	Variant         ExperimentMetricArmStats

	HasComparison    bool
	ExactEqual       bool
	AbsoluteChange   float64
	HasRelativeLift  bool
	RelativeLiftPct  float64
	HasBand          bool
	BandLow          float64
	BandHigh         float64
	HasRelativeBand  bool
	RelativeBandLow  float64
	RelativeBandHigh float64
	ControlPosition  ControlBandPosition
}

// ExperimentRateComparison compares one rate metric between control and variant.
type ExperimentRateComparison struct {
	Label                string
	ControlNum           int
	ControlDen           int
	VariantNum           int
	VariantDen           int
	HasComparison        bool
	ExactEqual           bool
	DiffPercentagePoints float64
}

// ExperimentArmReport holds the shared summary for one observed arm in a period.
type ExperimentArmReport struct {
	Name      string
	IsControl bool
	Summary   GroupSummary
}

// ExperimentVariantComparison compares one observed non-control arm against a period's control.
type ExperimentVariantComparison struct {
	ControlName          string
	VariantName          string
	ControlParticipation ExperimentArmParticipation
	VariantParticipation ExperimentArmParticipation
	Metrics              []ExperimentNumericComparison
	Repaired             ExperimentRateComparison
	FirstPass            ExperimentRateComparison
}

// ExperimentPeriodBlock holds the arm summaries, exclusions, and comparisons for one period.
type ExperimentPeriodBlock struct {
	Period          Period
	SelectedTasks   int
	UnrecordedTasks int
	MixedTasks      int
	ControlObserved bool
	Arms            []ExperimentArmReport
	Comparisons     []ExperimentVariantComparison
}

// ExperimentReport holds experiment comparison data attached to Report when View == ViewExperiment.
type ExperimentReport struct {
	Name          string
	Control       string
	ControlSource ExperimentControlSource
	Periods       []ExperimentPeriodBlock
}

// ExperimentReportFromSelection builds a generic experiment comparison report
// directly from an existing completed-task selection.
func ExperimentReportFromSelection(
	selection Selection,
	experiment string,
	explicitControl string,
	group Group,
	repos []string,
	now time.Time,
) Report {
	experiment = strings.TrimSpace(experiment)
	if group == "" {
		group = GroupAll
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	control, controlSource := resolveExperimentControl(experiment, explicitControl)

	expReport := &ExperimentReport{
		Name:          experiment,
		Control:       control,
		ControlSource: controlSource,
	}
	report := Report{
		View:                       ViewExperiment,
		Group:                      group,
		Window:                     selection.Window,
		Repos:                      append([]string(nil), repos...),
		SelectedTasks:              len(selection.Observations),
		TasksWithoutCompletionDate: selection.TasksWithoutCompletionDate,
		Experiment:                 expReport,
	}
	if len(selection.Observations) == 0 {
		return report
	}

	periods, byPeriod := partitionByPeriod(group, selection.Window, selection.Observations, now)
	expReport.Periods = make([]ExperimentPeriodBlock, len(periods))
	for i, period := range periods {
		expReport.Periods[i] = buildExperimentPeriodBlock(period, byPeriod[period.Key], experiment, control)
	}
	return report
}

func resolveExperimentControl(experiment string, explicitControl string) (string, ExperimentControlSource) {
	explicitControl = strings.TrimSpace(explicitControl)
	if explicitControl != "" {
		return explicitControl, ExperimentControlExplicit
	}
	if catalogControl, ok := experimentcatalog.Control(experiment); ok {
		return catalogControl, ExperimentControlCatalog
	}
	return "", ExperimentControlNone
}

func buildExperimentPeriodBlock(
	period Period,
	observations []TaskObservation,
	experiment string,
	control string,
) ExperimentPeriodBlock {
	block := ExperimentPeriodBlock{
		Period:        period,
		SelectedTasks: len(observations),
	}
	if len(observations) == 0 {
		return block
	}

	byArm := map[string][]TaskObservation{}
	for _, obs := range observations {
		kind, arm := obs.ExperimentAssignment(experiment)
		switch kind {
		case ExperimentAssignmentArm:
			byArm[arm] = append(byArm[arm], obs)
		case ExperimentAssignmentMixed:
			block.MixedTasks++
		default:
			block.UnrecordedTasks++
		}
	}

	arms := make([]ExperimentArmReport, 0, len(byArm))
	for name, armObs := range byArm {
		arms = append(arms, ExperimentArmReport{
			Name:      name,
			IsControl: control != "" && name == control,
			Summary:   Summarize(armObs),
		})
	}
	sortExperimentArms(arms)
	block.Arms = arms

	if len(arms) == 0 || !arms[0].IsControl {
		return block
	}
	block.ControlObserved = true
	controlArm := arms[0]
	for _, variantArm := range arms[1:] {
		block.Comparisons = append(block.Comparisons, compareExperimentArms(controlArm, variantArm))
	}
	return block
}

func sortExperimentArms(arms []ExperimentArmReport) {
	sort.Slice(arms, func(i, j int) bool {
		a, b := arms[i], arms[j]
		if a.IsControl != b.IsControl {
			return a.IsControl
		}
		if a.Summary.Selected != b.Summary.Selected {
			return a.Summary.Selected > b.Summary.Selected
		}
		return a.Name < b.Name
	})
}

// ExperimentMetrics returns the ordered primary experiment report metrics for one arm summary.
func ExperimentMetrics(s GroupSummary) []ExperimentArmMetric {
	return []ExperimentArmMetric{
		{Section: ExperimentSectionTaskThroughput, Label: "Full task time", Unit: ExperimentMetricDuration, Stats: durationArmStats(s.Full)},
		{Section: ExperimentSectionTaskThroughput, Label: "Implementation lifecycle", ApplicableLabel: "built", Unit: ExperimentMetricDuration, Stats: durationArmStats(s.Flow)},
		{Section: ExperimentSectionTaskThroughput, Label: "Agent time", ApplicableLabel: "with execs", Unit: ExperimentMetricDuration, Stats: durationArmStats(s.Agent)},

		{Section: ExperimentSectionTaskConsumption, Label: "Tokens", ApplicableLabel: "with execs", Unit: ExperimentMetricTokens, Stats: tokenArmStats(s.Tokens)},
		{Section: ExperimentSectionTaskConsumption, Label: "Cost", ApplicableLabel: "with execs", Unit: ExperimentMetricMicroUSD, Stats: costArmStats(s.Cost)},

		{Section: ExperimentSectionImplementation, Label: "Elapsed time", ApplicableLabel: "built", RoleScoped: true, Unit: ExperimentMetricDuration, Stats: durationArmStats(s.Implementation.Role.Elapsed)},
		{Section: ExperimentSectionImplementation, Label: "Agent time", ApplicableLabel: "built", RoleScoped: true, Unit: ExperimentMetricDuration, Stats: durationArmStats(s.Implementation.Role.Agent)},
		{Section: ExperimentSectionImplementation, Label: "Tool time", ApplicableLabel: "built", RoleScoped: true, Unit: ExperimentMetricDuration, Stats: durationArmStats(s.Implementation.Role.Tools)},
		{Section: ExperimentSectionImplementation, Label: "Tokens", ApplicableLabel: "built", RoleScoped: true, Unit: ExperimentMetricTokens, Stats: tokenArmStats(s.Implementation.Role.Tokens)},
		{Section: ExperimentSectionImplementation, Label: "Cost", ApplicableLabel: "built", RoleScoped: true, Unit: ExperimentMetricMicroUSD, Stats: costArmStats(s.Implementation.Role.Cost)},

		{Section: ExperimentSectionReview, Label: "Attempts", ApplicableLabel: "reviewed", RoleScoped: true, Unit: ExperimentMetricCount, Stats: intArmStats(s.Review.AttemptCounts)},
		{Section: ExperimentSectionReview, Label: "Elapsed time", ApplicableLabel: "AI-reviewed", RoleScoped: true, Unit: ExperimentMetricDuration, Stats: durationArmStats(s.Review.AIRole.Elapsed)},
		{Section: ExperimentSectionReview, Label: "Agent time", ApplicableLabel: "AI-reviewed", RoleScoped: true, Unit: ExperimentMetricDuration, Stats: durationArmStats(s.Review.AIRole.Agent)},
		{Section: ExperimentSectionReview, Label: "Tool time", ApplicableLabel: "AI-reviewed", RoleScoped: true, Unit: ExperimentMetricDuration, Stats: durationArmStats(s.Review.AIRole.Tools)},
		{Section: ExperimentSectionReview, Label: "Tokens", ApplicableLabel: "AI-reviewed", RoleScoped: true, Unit: ExperimentMetricTokens, Stats: tokenArmStats(s.Review.AIRole.Tokens)},
		{Section: ExperimentSectionReview, Label: "Cost", ApplicableLabel: "AI-reviewed", RoleScoped: true, Unit: ExperimentMetricMicroUSD, Stats: costArmStats(s.Review.AIRole.Cost)},

		{Section: ExperimentSectionSyncConflictResolver, Label: "Elapsed time", ApplicableLabel: "with sync", RoleScoped: true, Unit: ExperimentMetricDuration, Stats: durationArmStats(s.SyncConflict.Elapsed)},
		{Section: ExperimentSectionSyncConflictResolver, Label: "Agent time", ApplicableLabel: "with sync", RoleScoped: true, Unit: ExperimentMetricDuration, Stats: durationArmStats(s.SyncConflict.Agent)},
		{Section: ExperimentSectionSyncConflictResolver, Label: "Tool time", ApplicableLabel: "with sync", RoleScoped: true, Unit: ExperimentMetricDuration, Stats: durationArmStats(s.SyncConflict.Tools)},
		{Section: ExperimentSectionSyncConflictResolver, Label: "Tokens", ApplicableLabel: "with sync", RoleScoped: true, Unit: ExperimentMetricTokens, Stats: tokenArmStats(s.SyncConflict.Tokens)},
		{Section: ExperimentSectionSyncConflictResolver, Label: "Cost", ApplicableLabel: "with sync", RoleScoped: true, Unit: ExperimentMetricMicroUSD, Stats: costArmStats(s.SyncConflict.Cost)},
	}
}

func compareExperimentArms(control ExperimentArmReport, variant ExperimentArmReport) ExperimentVariantComparison {
	cs, vs := control.Summary, variant.Summary
	ctrlMetrics := ExperimentMetrics(cs)
	varMetrics := ExperimentMetrics(vs)
	metrics := make([]ExperimentNumericComparison, len(ctrlMetrics))
	for i := range ctrlMetrics {
		cm := ctrlMetrics[i]
		metrics[i] = compareNumericMetric(cm, varMetrics[i].Stats)
	}
	return ExperimentVariantComparison{
		ControlName:          control.Name,
		VariantName:          variant.Name,
		ControlParticipation: cs.Participation(),
		VariantParticipation: vs.Participation(),
		Metrics:              metrics,
		Repaired:             compareRateMetric("Repaired", cs.Review.RepairedTasks, cs.Selected, vs.Review.RepairedTasks, vs.Selected),
		FirstPass:            compareRateMetric("First pass", cs.Review.FirstPassTasks, cs.Review.ReviewedTasks, vs.Review.FirstPassTasks, vs.Review.ReviewedTasks),
	}
}

func durationArmStats(s DurationSummary) ExperimentMetricArmStats {
	return ExperimentMetricArmStats{
		Selected:   s.Selected,
		Applicable: s.Applicable,
		Known:      s.Known,
		Mean:       s.MeanNanos,
		Median:     float64(s.Median),
		P75:        float64(s.P75),
		HasSD:      s.HasSD,
		SD:         s.SDNanos,
	}
}

func intArmStats(s IntSummary) ExperimentMetricArmStats {
	return ExperimentMetricArmStats{
		Selected:   s.Selected,
		Applicable: s.Applicable,
		Known:      s.Known,
		HasTotal:   true,
		Total:      int64(s.Total),
		Mean:       s.Mean,
		Median:     s.Median,
		P75:        s.P75,
		HasSD:      s.HasSD,
		SD:         s.SD,
	}
}

func tokenArmStats(s TokenSummary) ExperimentMetricArmStats {
	return ExperimentMetricArmStats{
		Selected:     s.Selected,
		Applicable:   s.Applicable,
		Known:        s.Complete,
		HasTotal:     s.HasTotal,
		TotalPartial: s.TotalPartial,
		Total:        s.KnownTotal,
		Mean:         s.Mean,
		Median:       s.Median,
		P75:          s.P75,
		HasSD:        s.HasSD,
		SD:           s.SD,
	}
}

func costArmStats(s CostSummary) ExperimentMetricArmStats {
	return ExperimentMetricArmStats{
		Selected:     s.Selected,
		Applicable:   s.Applicable,
		Known:        s.Complete,
		HasTotal:     s.HasTotal,
		TotalPartial: s.TotalPartial,
		Total:        s.KnownTotalMicroUSD,
		Mean:         s.MeanMicroUSD,
		Median:       s.MedianMicroUSD,
		P75:          s.P75MicroUSD,
		HasSD:        s.HasSD,
		SD:           s.SDMicroUSD,
		CostBases:    s.Bases,
	}
}

func compareNumericMetric(
	controlMetric ExperimentArmMetric,
	variant ExperimentMetricArmStats,
) ExperimentNumericComparison {
	control := controlMetric.Stats
	comp := ExperimentNumericComparison{
		Section:         controlMetric.Section,
		Label:           controlMetric.Label,
		ApplicableLabel: controlMetric.ApplicableLabel,
		RoleScoped:      controlMetric.RoleScoped,
		Unit:            controlMetric.Unit,
		Control:         control,
		Variant:         variant,
	}
	if variant.HasSD {
		comp.HasBand = true
		comp.BandLow = variant.Mean - variant.SD
		comp.BandHigh = variant.Mean + variant.SD
	}
	if control.Known == 0 || variant.Known == 0 {
		return comp
	}

	comp.HasComparison = true
	comp.AbsoluteChange = variant.Mean - control.Mean
	comp.ExactEqual = almostEqualFloat(variant.Mean, control.Mean)
	if comp.ExactEqual {
		comp.AbsoluteChange = 0
	}

	if control.Mean > 0 {
		comp.HasRelativeLift = true
		if !comp.ExactEqual {
			comp.RelativeLiftPct = 100 * comp.AbsoluteChange / control.Mean
		}
		if comp.HasBand {
			halfSpreadPct := 100 * variant.SD / control.Mean
			comp.HasRelativeBand = true
			comp.RelativeBandLow = comp.RelativeLiftPct - halfSpreadPct
			comp.RelativeBandHigh = comp.RelativeLiftPct + halfSpreadPct
		}
	}

	if control.Known >= 2 && variant.Known >= 2 && variant.HasSD {
		diff := math.Abs(control.Mean - variant.Mean)
		tol := 1e-12 * max(1.0, math.Abs(control.Mean), math.Abs(variant.Mean), variant.SD)
		if diff <= variant.SD+tol {
			comp.ControlPosition = ControlBandInside
		} else {
			comp.ControlPosition = ControlBandOutside
		}
	}
	return comp
}

func compareRateMetric(
	label string,
	controlNum int,
	controlDen int,
	variantNum int,
	variantDen int,
) ExperimentRateComparison {
	comp := ExperimentRateComparison{
		Label:      label,
		ControlNum: controlNum,
		ControlDen: controlDen,
		VariantNum: variantNum,
		VariantDen: variantDen,
	}
	if controlDen <= 0 || variantDen <= 0 {
		return comp
	}
	comp.HasComparison = true
	if controlNum*variantDen == variantNum*controlDen {
		comp.ExactEqual = true
		return comp
	}
	controlRate := float64(controlNum) / float64(controlDen)
	variantRate := float64(variantNum) / float64(variantDen)
	comp.DiffPercentagePoints = 100 * (variantRate - controlRate)
	return comp
}

func almostEqualFloat(a float64, b float64) bool {
	diff := math.Abs(a - b)
	scale := max(1.0, math.Abs(a), math.Abs(b))
	return diff <= 1e-12*scale
}
