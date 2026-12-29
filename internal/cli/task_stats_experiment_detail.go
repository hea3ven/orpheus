package cli

import (
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/hea3ven/orpheus/internal/taskstats"
)

func renderStatsExperimentDetail(output io.Writer, width int, exp *taskstats.ExperimentReport) error {
	for _, block := range exp.Periods {
		if block.SelectedTasks == 0 || len(block.Arms) == 0 {
			continue
		}
		periodSuffix := ""
		if !block.Period.Pooled {
			periodSuffix = " (" + block.Period.Key + ")"
		}
		for _, comp := range block.Comparisons {
			if err := renderExperimentComparisonDetail(output, width, comp, periodSuffix); err != nil {
				return err
			}
		}
		includePrimary := len(block.Comparisons) == 0
		for _, arm := range block.Arms {
			if err := renderExperimentArmSupportingDetail(output, width, arm, periodSuffix, includePrimary); err != nil {
				return err
			}
		}
	}
	return nil
}

func renderExperimentComparisonDetail(
	output io.Writer,
	width int,
	comp taskstats.ExperimentVariantComparison,
	periodSuffix string,
) error {
	for _, m := range comp.Metrics {
		heading := fmt.Sprintf("--detail  %s vs %s · %s%s", comp.VariantName, comp.ControlName, m.Label, periodSuffix)
		if _, err := io.WriteString(output, "\n"); err != nil {
			return err
		}
		if err := writeWrappedLine(output, width, heading); err != nil {
			return err
		}
		for _, line := range experimentMetricDetailLines(comp.ControlName, comp.VariantName, m) {
			if err := writeWrappedIndentedLine(output, width, "  ", line); err != nil {
				return err
			}
		}
	}

	ratesHeading := fmt.Sprintf("--detail  %s vs %s · Rates%s", comp.VariantName, comp.ControlName, periodSuffix)
	if _, err := io.WriteString(output, "\n"); err != nil {
		return err
	}
	if err := writeWrappedLine(output, width, ratesHeading); err != nil {
		return err
	}
	for _, rate := range []taskstats.ExperimentRateComparison{comp.Repaired, comp.FirstPass} {
		line := formatExperimentRateDetailLine(comp.ControlName, comp.VariantName, rate)
		if err := writeWrappedIndentedLine(output, width, "  ", line); err != nil {
			return err
		}
	}
	return nil
}

func experimentMetricDetailLines(controlName string, variantName string, m taskstats.ExperimentNumericComparison) []string {
	lines := []string{
		formatExperimentArmMetricLine(controlName, m.Unit, m.Control, m.ApplicableLabel),
		formatExperimentArmMetricLine(variantName, m.Unit, m.Variant, m.ApplicableLabel),
	}
	if !m.HasComparison {
		return append(lines, "Comparison unavailable (missing measurements in an arm)")
	}
	diffParts := []string{formatExperimentDifferenceClause(m)}
	if m.HasBand {
		diffParts = append(diffParts, formatExperimentBandClause(m))
	} else {
		diffParts = append(diffParts, "variant band unavailable (n<2)")
	}
	lines = append(lines, strings.Join(diffParts, " · "))

	switch m.ControlPosition {
	case taskstats.ControlBandInside:
		lines = append(lines, "Control inside variant spread")
	case taskstats.ControlBandOutside:
		lines = append(lines, "Control outside variant spread")
	default:
		lines = append(lines, "Control spread check omitted (fewer than 2 observations in an arm)")
	}
	return lines
}

func formatExperimentArmMetricLine(
	armName string,
	unit taskstats.ExperimentMetricUnit,
	stats taskstats.ExperimentMetricArmStats,
	applicableLabel string,
) string {
	coverage := fmt.Sprintf("%d/%d measured", stats.Known, stats.Selected)
	if stats.Applicable < stats.Selected && applicableLabel != "" {
		coverage = fmt.Sprintf("%d/%d measured (%d %s; %d done)", stats.Known, stats.Applicable, stats.Applicable, applicableLabel, stats.Selected)
	}
	return fmt.Sprintf(
		"%s  %s  mean %s  median %s  SD %s",
		armName,
		coverage,
		formatExperimentDetailValue(unit, stats.Mean, stats.Known > 0),
		formatExperimentDetailValue(unit, stats.Median, stats.Known > 0),
		formatExperimentDetailValue(unit, stats.SD, stats.HasSD),
	)
}

func formatExperimentDifferenceClause(m taskstats.ExperimentNumericComparison) string {
	absText := formatExperimentSignedValue(m.Unit, m.AbsoluteChange, m.ExactEqual, true)
	if m.HasRelativeLift {
		return fmt.Sprintf("Difference %s (%s)", absText, formatSignedPercent(m.RelativeLiftPct, m.ExactEqual))
	}
	return fmt.Sprintf("Difference %s (control mean is zero)", absText)
}

func formatExperimentBandClause(m taskstats.ExperimentNumericComparison) string {
	lowText := formatExperimentDetailValue(m.Unit, m.BandLow, true)
	highText := formatExperimentDetailValue(m.Unit, m.BandHigh, true)
	clause := fmt.Sprintf("variant band %s to %s", lowText, highText)
	if m.HasRelativeBand {
		relLow := formatSignedPercent(m.RelativeBandLow, math.Abs(m.RelativeBandLow) <= 1e-12)
		relHigh := formatSignedPercent(m.RelativeBandHigh, math.Abs(m.RelativeBandHigh) <= 1e-12)
		clause += fmt.Sprintf(" (%s to %s)", relLow, relHigh)
	}
	if m.Variant.SD == 0 {
		clause += " (point-width)"
	}
	return clause
}

func formatExperimentRateDetailLine(controlName string, variantName string, rate taskstats.ExperimentRateComparison) string {
	ctrlFrac := formatStatsFraction(rate.ControlNum, rate.ControlDen)
	varFrac := formatStatsFraction(rate.VariantNum, rate.VariantDen)
	if rate.ControlDen > 0 {
		ctrlFrac += fmt.Sprintf(" (%.1f%%)", 100*float64(rate.ControlNum)/float64(rate.ControlDen))
	}
	if rate.VariantDen > 0 {
		varFrac += fmt.Sprintf(" (%.1f%%)", 100*float64(rate.VariantNum)/float64(rate.VariantDen))
	}
	return fmt.Sprintf("%s: %s %s vs %s %s · %s", rate.Label, controlName, ctrlFrac, variantName, varFrac, formatPercentagePoints(rate))
}

func renderExperimentArmSupportingDetail(
	output io.Writer,
	width int,
	arm taskstats.ExperimentArmReport,
	periodSuffix string,
	includePrimary bool,
) error {
	title := "supporting metrics"
	if includePrimary {
		title = "distributions and supporting metrics"
	}
	heading := fmt.Sprintf("--detail  %s · %s%s", arm.Name, title, periodSuffix)
	if _, err := io.WriteString(output, "\n"); err != nil {
		return err
	}
	if err := writeWrappedLine(output, width, heading); err != nil {
		return err
	}
	for _, line := range experimentArmSupportingLines(arm.Summary, includePrimary) {
		if err := writeWrappedIndentedLine(output, width, "  ", line); err != nil {
			return err
		}
	}
	return nil
}

func experimentArmSupportingLines(s taskstats.GroupSummary, includePrimary bool) []string {
	lines := make([]string, 0, 12)
	if includePrimary {
		lines = append(lines,
			formatDurationWithSDLine("Flow", s.Flow, "built"),
			formatDurationWithSDLine("Working", s.Working, "with executions"),
			formatDurationWithSDLine("Review intervals", s.ReviewIntervals, "reviewed"),
			formatIntWithSDLine("Executions", s.ExecutionCounts),
			formatTokenDistributionWithSDLine("Tokens", s.Tokens, "with executions"),
			formatCostDistributionWithSDLine("Cost", s.Cost, "with executions"),
		)
	}
	lines = append(lines,
		formatDurationWithSDLine("Full", s.Full, ""),
		formatDurationWithSDLine("Agent", s.Agent, "with executions"),
		formatDurationWithSDLine("Tools", s.Tools, "with executions"),
	)
	rev := s.Review
	participation := fmt.Sprintf(
		"Reviewed %d/%d · AI-reviewed %d · manual-only %d",
		rev.ReviewedTasks, s.Selected, rev.AIReviewedTasks, rev.ManualOnlyTasks,
	)
	if rev.ChecksOnlyTasks > 0 {
		participation += fmt.Sprintf(" · checks-only %d", rev.ChecksOnlyTasks)
	}
	lines = append(lines,
		participation,
		fmt.Sprintf(
			"Review attempts %d · repeat reviews %d · blocked %d · operational failures %d · aborted %d · paused %d",
			rev.Attempts, rev.RepeatReviews, rev.BlockedAttempts, rev.OperationalFailures, rev.AbortedAttempts, rev.PausedAttempts,
		),
		fmt.Sprintf(
			"First pass %s · repaired %s · repair cycles %d total (mean %s · median %s · p75 %s)",
			formatStatsFraction(rev.FirstPassTasks, rev.ReviewedTasks),
			formatStatsFraction(rev.RepairedTasks, s.Selected),
			rev.RepairCycles.Total,
			formatStatsFloat(rev.RepairCycles.Mean),
			formatStatsFloat(rev.RepairCycles.Median),
			formatStatsFloat(rev.RepairCycles.P75),
		),
	)
	if !includePrimary {
		lines = append(lines,
			formatTokenDistributionLine("Known tokens", s.Tokens, "with executions"),
			formatCostDistributionLine("Known cost", s.Cost, "with executions"),
		)
	}
	return lines
}

func formatDurationWithSDLine(label string, s taskstats.DurationSummary, applicableLabel string) string {
	return fmt.Sprintf(
		"%s mean %s · median %s · p75 %s · SD %s · %s",
		label,
		formatStatsCompactDuration(s.Mean, s.Known > 0),
		formatStatsCompactDuration(s.Median, s.Known > 0),
		formatStatsCompactDuration(s.P75, s.Known > 0),
		formatStatsCompactDuration(s.SD, s.HasSD),
		formatStatsDetailCoverage(s.Known, s.Applicable, s.Selected, applicableLabel),
	)
}

func formatIntWithSDLine(label string, s taskstats.IntSummary) string {
	return fmt.Sprintf(
		"%s total %d · mean %s · median %s · p75 %s · SD %s · %d/%d",
		label,
		s.Total,
		formatExperimentCount(s.Mean, s.Known > 0),
		formatExperimentCount(s.Median, s.Known > 0),
		formatExperimentCount(s.P75, s.Known > 0),
		formatExperimentCount(s.SD, s.HasSD),
		s.Known,
		s.Selected,
	)
}

func formatTokenDistributionWithSDLine(label string, s taskstats.TokenSummary, applicableLabel string) string {
	return fmt.Sprintf(
		"%s · SD %s",
		formatTokenDistributionLine(label, s, applicableLabel),
		formatStatsCompactFloatTokens(s.SD, s.HasSD),
	)
}

func formatCostDistributionWithSDLine(label string, s taskstats.CostSummary, applicableLabel string) string {
	return fmt.Sprintf(
		"%s · SD %s",
		formatCostDistributionLine(label, s, applicableLabel),
		formatStatsDetailCost(s.SDMicroUSD, s.HasSD),
	)
}
