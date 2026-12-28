package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/hea3ven/orpheus/internal/taskstats"
)

func renderStatsRecapDetail(output io.Writer, width int, report taskstats.Report) error {
	for _, p := range report.Periods {
		if p.Summary.Selected == 0 {
			continue
		}
		s := p.Summary
		rev := s.Review
		if _, err := fmt.Fprintf(output, "\n--detail  %s\n", p.Period.Key); err != nil {
			return err
		}
		lines := []string{
			formatDurationDistributionLine("Flow", s.Flow, "built"),
			formatDurationDistributionLine("Full", s.Full, ""),
			formatDurationDistributionLine("Agent", s.Agent, "with executions"),
			formatTokenDistributionLine("Tokens", s.Tokens, "with executions"),
			formatCostDistributionLine("Cost", s.Cost, "with executions"),
			fmt.Sprintf(
				"Reviewed %d/%d · first pass %s · repaired %s · repair cycles %d total (mean %s · median %s · p75 %s)",
				rev.ReviewedTasks,
				s.Selected,
				formatStatsFraction(rev.FirstPassTasks, rev.ReviewedTasks),
				formatStatsFraction(rev.RepairedTasks, s.Selected),
				rev.RepairCycles.Total,
				formatStatsFloat(rev.RepairCycles.Mean),
				formatStatsFloat(rev.RepairCycles.Median),
				formatStatsFloat(rev.RepairCycles.P75),
			),
		}
		for _, line := range lines {
			if err := writeWrappedIndentedLine(output, width, "  ", line); err != nil {
				return err
			}
		}
	}
	return nil
}

func renderStatsThroughputDetail(output io.Writer, width int, report taskstats.Report) error {
	for _, p := range report.Periods {
		if p.Summary.Selected == 0 {
			continue
		}
		if _, err := fmt.Fprintf(output, "\n--detail  %s\n", p.Period.Key); err != nil {
			return err
		}
		if err := renderStatsTimingDetailTable(output, width, p.Summary); err != nil {
			return err
		}
	}
	return nil
}

func renderStatsTimingDetailTable(output io.Writer, width int, s taskstats.GroupSummary) error {
	cols := []statsColumn{
		{Header: "Metric"},
		{Header: "Mean", RightAlign: true},
		{Header: "Median", RightAlign: true},
		{Header: "p75", RightAlign: true},
		{Header: "Known", RightAlign: true},
	}
	rows := [][]string{
		timingDetailRow("Full task", s.Full, ""),
		timingDetailRow("Workflow", s.Flow, "built"),
		timingDetailRow("Working", s.Working, "w/ execs"),
		timingDetailRow("  Agent", s.Agent, "w/ execs"),
		timingDetailRow("  Tools", s.Tools, "w/ execs"),
		timingDetailRow("Review intervals", s.ReviewIntervals, "reviewed"),
	}
	return renderStatsTable(output, width, cols, rows)
}

func timingDetailRow(label string, s taskstats.DurationSummary, applicableLabel string) []string {
	return []string{
		label,
		formatStatsCompactDuration(s.Mean, s.Known > 0),
		formatStatsCompactDuration(s.Median, s.Known > 0),
		formatStatsCompactDuration(s.P75, s.Known > 0),
		formatStatsDetailCoverage(s.Known, s.Applicable, s.Selected, applicableLabel),
	}
}

func renderStatsConsumptionDetail(output io.Writer, width int, report taskstats.Report) error {
	for _, p := range report.Periods {
		if p.Summary.Selected == 0 {
			continue
		}
		s := p.Summary
		if _, err := fmt.Fprintf(output, "\n--detail  %s\n", p.Period.Key); err != nil {
			return err
		}
		if err := renderStatsRoleConsumptionTable(output, width, s); err != nil {
			return err
		}
		if err := writeWrappedIndentedLine(output, width, "  ", formatTokenDistributionLine("Whole-task tokens", s.Tokens, "with executions")); err != nil {
			return err
		}
		if err := writeWrappedIndentedLine(output, width, "  ", formatCostDistributionLine("Whole-task cost", s.Cost, "with executions")); err != nil {
			return err
		}
	}
	return nil
}

func renderStatsRoleConsumptionTable(output io.Writer, width int, s taskstats.GroupSummary) error {
	cols := []statsColumn{
		{Header: "Role"},
		{Header: "Tasks", RightAlign: true},
		{Header: "Execs", RightAlign: true},
		{Header: "Tokens", RightAlign: true},
		{Header: "Cost", RightAlign: true},
	}
	allRole := taskstats.RoleSummary{
		Tasks:      s.TasksWithExecutions,
		Executions: s.Executions,
		Tokens:     s.Tokens,
		Cost:       s.Cost,
	}
	rows := [][]string{
		roleConsumptionRow("Implementation", s.Implementation.Role),
		roleConsumptionRow("AI review", s.Review.AIRole),
		roleConsumptionRow("Sync conflict", s.SyncConflict),
		roleConsumptionRow("All roles", allRole),
	}
	return renderStatsTable(output, width, cols, rows)
}

func roleConsumptionRow(label string, role taskstats.RoleSummary) []string {
	costText := "-"
	if role.Cost.HasTotal {
		costText = formatStatsDetailCost(float64(role.Cost.KnownTotalMicroUSD), true)
		if role.Cost.TotalPartial {
			costText += "*"
		}
	}
	return []string{
		label,
		strconv.Itoa(role.Tasks),
		strconv.Itoa(role.Executions),
		formatStatsKnownTokens(role.Tokens),
		costText,
	}
}

func renderStatsImplementationDetail(output io.Writer, width int, report taskstats.Report) error {
	for _, p := range report.Periods {
		if p.Summary.Selected == 0 {
			continue
		}
		s := p.Summary
		impl := s.Implementation
		if _, err := fmt.Fprintf(output, "\n--detail  %s\n", p.Period.Key); err != nil {
			return err
		}
		lines := []string{
			fmt.Sprintf("Implementation attempts %d · failed %d · interrupted %d · built %d/%d",
				impl.Attempts, impl.Failures, impl.Interrupted, impl.BuiltTasks, s.Selected),
			formatDurationDistributionLine("Handoff", impl.Handoff, "built"),
			formatDurationDistributionLine("Build working", impl.Role.Working, "built"),
			formatDurationDistributionLine("Build agent", impl.Role.Agent, "built"),
			formatDurationDistributionLine("Build tools", impl.Role.Tools, "built"),
			formatTokenDistributionLine("Build tokens", impl.Role.Tokens, "built"),
			formatCostDistributionLine("Build cost", impl.Role.Cost, "built"),
		}
		for _, line := range lines {
			if err := writeWrappedIndentedLine(output, width, "  ", line); err != nil {
				return err
			}
		}
	}
	return nil
}

func renderStatsReviewDetail(output io.Writer, width int, report taskstats.Report) error {
	for _, p := range report.Periods {
		if p.Summary.Selected == 0 {
			continue
		}
		s := p.Summary
		rev := s.Review
		if _, err := fmt.Fprintf(output, "\n--detail  %s\n", p.Period.Key); err != nil {
			return err
		}
		participation := fmt.Sprintf("AI-reviewed tasks %d · manual-only %d", rev.AIReviewedTasks, rev.ManualOnlyTasks)
		if rev.ChecksOnlyTasks > 0 {
			participation += fmt.Sprintf(" · checks-only %d", rev.ChecksOnlyTasks)
		}
		participation += fmt.Sprintf(" · repeat reviews %d", rev.RepeatReviews)
		lines := []string{
			fmt.Sprintf("Attempts %d · blocked %d · operational failures %d · aborted %d · paused %d",
				rev.Attempts, rev.BlockedAttempts, rev.OperationalFailures, rev.AbortedAttempts, rev.PausedAttempts),
			participation,
			fmt.Sprintf("First pass %s · repaired %s · repair cycles %d total (mean %s · median %s · p75 %s · %d/%d)",
				formatStatsFraction(rev.FirstPassTasks, rev.ReviewedTasks),
				formatStatsFraction(rev.RepairedTasks, s.Selected),
				rev.RepairCycles.Total,
				formatStatsFloat(rev.RepairCycles.Mean),
				formatStatsFloat(rev.RepairCycles.Median),
				formatStatsFloat(rev.RepairCycles.P75),
				rev.RepairCycles.Known,
				rev.RepairCycles.Selected),
			formatDurationDistributionLine("Review intervals", rev.ReviewDuration, "reviewed"),
			formatDurationDistributionLine("AI review working", rev.AIRole.Working, "AI-reviewed"),
			formatDurationDistributionLine("AI review agent", rev.AIRole.Agent, "AI-reviewed"),
			formatDurationDistributionLine("AI review tools", rev.AIRole.Tools, "AI-reviewed"),
			formatTokenDistributionLine("AI review tokens", rev.AIRole.Tokens, "AI-reviewed"),
			formatCostDistributionLine("AI review cost", rev.AIRole.Cost, "AI-reviewed") + " (estimated USD)",
		}
		for _, line := range lines {
			if err := writeWrappedIndentedLine(output, width, "  ", line); err != nil {
				return err
			}
		}
	}
	return nil
}

func renderStatsModelDetail(output io.Writer, width int, report taskstats.Report) error {
	for _, block := range report.ModelPeriods {
		if block.SelectedTasks == 0 {
			continue
		}
		for _, group := range block.Groups {
			if err := renderStatsModelGroupDetail(output, width, report.View, block.Period, group); err != nil {
				return err
			}
		}
	}
	return nil
}

func renderStatsModelGroupDetail(
	output io.Writer,
	width int,
	view taskstats.View,
	period taskstats.Period,
	group taskstats.ModelGroupReport,
) error {
	header := "--detail  " + modelGroupDisplayName(view, group)
	if !period.Pooled {
		header += " (" + period.Key + ")"
	}
	if _, err := io.WriteString(output, "\n"); err != nil {
		return err
	}
	if err := writeWrappedLine(output, width, header); err != nil {
		return err
	}

	lines := modelGroupDetailLines(view, group)
	for _, line := range lines {
		if err := writeWrappedIndentedLine(output, width, "  ", line); err != nil {
			return err
		}
	}
	return nil
}

func modelGroupDetailLines(view taskstats.View, group taskstats.ModelGroupReport) []string {
	s := group.Summary
	lines := make([]string, 0, 14)
	switch view {
	case taskstats.ViewImplementationModel:
		lines = append(lines, "Model "+group.Implementer.ExactDescription())
	case taskstats.ViewReviewerModel:
		line := "Model " + group.Reviewer.ExactDescription()
		if group.Reviewer.Kind != taskstats.ModelIdentityManual && s.Review.ManualParticipatedTasks > 0 {
			line += fmt.Sprintf(" · manual participation %d/%d", s.Review.ManualParticipatedTasks, s.Selected)
		}
		lines = append(lines, line)
	case taskstats.ViewModelPair:
		lines = append(lines, "Implementer "+group.Implementer.ExactDescription())
		revLine := "Reviewer " + group.Reviewer.ExactDescription()
		if group.Reviewer.Kind != taskstats.ModelIdentityManual && s.Review.ManualParticipatedTasks > 0 {
			revLine += fmt.Sprintf(" · manual participation %d/%d", s.Review.ManualParticipatedTasks, s.Selected)
		}
		lines = append(lines, revLine)
	}

	lines = append(lines,
		formatDurationDistributionLine("Full", s.Full, ""),
		formatDurationDistributionLine("Flow", s.Flow, "built"),
		formatDurationDistributionLine("Working", s.Working, "with executions"),
		formatDurationDistributionLine("Agent", s.Agent, "with executions"),
		formatDurationDistributionLine("Tools", s.Tools, "with executions"),
		formatDurationDistributionLine("Review intervals", s.ReviewIntervals, "reviewed"),
		fmt.Sprintf("Whole-task executions %d", s.Executions),
		formatTokenDistributionLine("Whole-task tokens", s.Tokens, "with executions"),
		formatCostDistributionLine("Whole-task cost", s.Cost, "with executions"),
	)

	if view == taskstats.ViewImplementationModel || view == taskstats.ViewModelPair {
		lines = append(lines,
			formatRoleBriefLine("Build-only", s.Implementation.Role, s.Selected, "built"),
			fmt.Sprintf("Build attempts %d · failed %d · interrupted %d · %s",
				s.Implementation.Attempts,
				s.Implementation.Failures,
				s.Implementation.Interrupted,
				formatDurationDistributionLine("handoff", s.Implementation.Handoff, "built")),
		)
	}
	if view == taskstats.ViewReviewerModel || view == taskstats.ViewModelPair {
		lines = append(lines, formatRoleBriefLine("AI review", s.Review.AIRole, s.Selected, "AI-reviewed"))
	}
	if s.SyncConflict.Tasks > 0 {
		lines = append(lines, formatRoleBriefLine("Sync conflict", s.SyncConflict, s.Selected, "with sync"))
	}

	lines = append(lines, fmt.Sprintf(
		"First pass %s · repaired %s · %d cycles · blocked %d · operational failures %d",
		formatStatsFraction(s.Review.FirstPassTasks, s.Review.ReviewedTasks),
		formatStatsFraction(s.Review.RepairedTasks, s.Selected),
		s.Review.RepairCycles.Total,
		s.Review.BlockedAttempts,
		s.Review.OperationalFailures,
	))
	return lines
}

func formatRoleBriefLine(label string, role taskstats.RoleSummary, selected int, applicableLabel string) string {
	if role.Tasks == 0 {
		return fmt.Sprintf("%s: not applicable (0/%d tasks)", label, selected)
	}
	parts := []string{
		fmt.Sprintf("%s (%d/%d tasks, %d execs)", label, role.Tasks, selected, role.Executions),
		formatTokenDistributionLine("tokens", role.Tokens, applicableLabel),
		formatCostDistributionLine("cost", role.Cost, applicableLabel),
	}
	return strings.Join(parts, " · ")
}

func formatDurationDistributionLine(label string, s taskstats.DurationSummary, applicableLabel string) string {
	return fmt.Sprintf("%s mean %s · median %s · p75 %s · %s",
		label,
		formatStatsCompactDuration(s.Mean, s.Known > 0),
		formatStatsCompactDuration(s.Median, s.Known > 0),
		formatStatsCompactDuration(s.P75, s.Known > 0),
		formatStatsDetailCoverage(s.Known, s.Applicable, s.Selected, applicableLabel),
	)
}

func formatTokenDistributionLine(label string, s taskstats.TokenSummary, applicableLabel string) string {
	total := "-"
	if s.HasTotal {
		total = formatStatsCompactIntTokens(s.KnownTotal, true)
		if s.KnownTotal >= 1_000 {
			total += fmt.Sprintf(" (%d)", s.KnownTotal)
		}
		if s.TotalPartial {
			total += " partial"
		}
	}
	return fmt.Sprintf("%s %s known · mean %s · median %s · p75 %s · %s",
		label,
		total,
		formatStatsCompactFloatTokens(s.Mean, s.Complete > 0),
		formatStatsCompactFloatTokens(s.Median, s.Complete > 0),
		formatStatsCompactFloatTokens(s.P75, s.Complete > 0),
		formatStatsDetailCoverage(s.Complete, s.Applicable, s.Selected, applicableLabel),
	)
}

func formatCostDistributionLine(label string, s taskstats.CostSummary, applicableLabel string) string {
	total := "-"
	if s.HasTotal {
		total = formatStatsDetailCost(float64(s.KnownTotalMicroUSD), true)
		if s.TotalPartial {
			total += " partial"
		}
	}
	line := fmt.Sprintf("%s %s known · mean %s · median %s · p75 %s · %s",
		label,
		total,
		formatStatsDetailCost(s.MeanMicroUSD, s.Complete > 0),
		formatStatsDetailCost(s.MedianMicroUSD, s.Complete > 0),
		formatStatsDetailCost(s.P75MicroUSD, s.Complete > 0),
		formatStatsDetailCoverage(s.Complete, s.Applicable, s.Selected, applicableLabel),
	)
	if basis := s.Bases.Label(); basis != "" {
		line += " · basis " + basis
	}
	return line
}

func formatStatsDetailCoverage(known int, applicable int, selected int, applicableLabel string) string {
	if applicable == selected || applicableLabel == "" {
		return fmt.Sprintf("%d/%d", known, selected)
	}
	return fmt.Sprintf("%d/%d %s; %d done", known, applicable, applicableLabel, selected)
}
