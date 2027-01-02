package cli

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstats"
)

func formatExperimentControlScope(exp *taskstats.ExperimentReport) string {
	switch exp.ControlSource {
	case taskstats.ExperimentControlExplicit:
		return fmt.Sprintf("control: %s (explicit)", exp.Control)
	case taskstats.ExperimentControlCatalog:
		return fmt.Sprintf("control: %s (catalog)", exp.Control)
	default:
		return "control: none"
	}
}

func renderStatsExperimentView(output io.Writer, width int, report taskstats.Report, detail bool) error {
	exp := report.Experiment
	if exp == nil {
		return nil
	}
	plotLimit, hasAnyPlot := experimentPlotScale(exp)
	usedNearZero := false
	for i, block := range exp.Periods {
		if i > 0 {
			if _, err := io.WriteString(output, "\n"); err != nil {
				return err
			}
		}
		nearZero, err := renderExperimentPeriodBlock(output, width, exp, block, plotLimit)
		if err != nil {
			return err
		}
		usedNearZero = usedNearZero || nearZero
	}
	if hasAnyPlot {
		legend := "| control (0%)  o variant mean  = equal  - variant +/- 1 SD"
		if usedNearZero {
			legend += "  ~ near-zero"
		}
		if _, err := io.WriteString(output, "\n"); err != nil {
			return err
		}
		if err := writeWrappedLine(output, width, legend); err != nil {
			return err
		}
	}
	if detail {
		return renderStatsExperimentDetail(output, width, exp)
	}
	return nil
}

func renderExperimentPeriodBlock(
	output io.Writer,
	width int,
	exp *taskstats.ExperimentReport,
	block taskstats.ExperimentPeriodBlock,
	plotLimit float64,
) (bool, error) {
	if !block.Period.Pooled {
		heading := block.Period.Key
		if block.Period.Partial {
			heading += " (partial)"
		}
		if block.SelectedTasks == 0 {
			return false, writeWrappedLine(output, width, heading+" · 0 completed tasks")
		}
		if err := writeWrappedLine(output, width, heading); err != nil {
			return false, err
		}
	}

	if err := writeWrappedLine(output, width, formatExperimentPopulationLine(block)); err != nil {
		return false, err
	}
	if len(block.Arms) == 0 {
		return false, renderExperimentNoArmsNote(output, width, exp.Name, block.MixedTasks)
	}
	if !block.ControlObserved || len(block.Comparisons) == 0 {
		return false, renderExperimentRawSummaryBlock(output, width, exp, block)
	}
	return renderExperimentComparisonsBlock(output, width, block, plotLimit)
}

func formatExperimentPopulationLine(block taskstats.ExperimentPeriodBlock) string {
	parts := make([]string, 0, len(block.Arms)+3)
	parts = append(parts, fmt.Sprintf("%d completed", block.SelectedTasks))
	for _, arm := range block.Arms {
		parts = append(parts, fmt.Sprintf("%s %d", arm.Name, arm.Summary.Selected))
	}
	if block.UnrecordedTasks > 0 {
		parts = append(parts, fmt.Sprintf("%d unrecorded", block.UnrecordedTasks))
	}
	if block.MixedTasks > 0 {
		parts = append(parts, fmt.Sprintf("%d mixed", block.MixedTasks))
	}
	return strings.Join(parts, " · ")
}

func renderExperimentNoArmsNote(output io.Writer, width int, experimentName string, mixed int) error {
	if mixed == 0 {
		return writeWrappedLine(output, width, fmt.Sprintf("No recorded selections for experiment %q.", experimentName))
	}
	return writeWrappedLine(output, width, fmt.Sprintf("No single-arm observations for experiment %q (all recorded tasks are mixed or unrecorded).", experimentName))
}

func renderExperimentRawSummaryBlock(
	output io.Writer,
	width int,
	exp *taskstats.ExperimentReport,
	block taskstats.ExperimentPeriodBlock,
) error {
	var notice string
	switch {
	case exp.Control == "":
		notice = fmt.Sprintf("No control arm configured for %q. Pass --control <arm> to compare variants.", exp.Name)
	case !block.ControlObserved:
		notice = fmt.Sprintf("Control arm %q has no observations; showing raw arm summaries only.", exp.Control)
	default:
		notice = fmt.Sprintf("Only control arm %q has observations; no variant to compare yet.", exp.Control)
	}
	if err := writeWrappedLine(output, width, notice); err != nil {
		return err
	}
	if err := writeWrappedLine(output, width, formatExperimentSubtitle(block.Arms, false)); err != nil {
		return err
	}
	if _, err := io.WriteString(output, "\n"); err != nil {
		return err
	}
	return renderExperimentRawArmsTable(output, width, block.Arms)
}

type experimentRawRow struct {
	section string
	metric  string
	values  []string
}

func renderExperimentRawArmsTable(output io.Writer, width int, arms []taskstats.ExperimentArmReport) error {
	armMetrics := make([][]taskstats.ExperimentArmMetric, len(arms))
	for i, arm := range arms {
		armMetrics[i] = taskstats.ExperimentMetrics(arm.Summary)
	}
	template := armMetrics[0]
	rows := make([]experimentRawRow, len(template))
	for i, m := range template {
		vals := make([]string, len(arms))
		for a := range arms {
			st := armMetrics[a][i].Stats
			vals[a] = formatExperimentCompactValue(m.Unit, st.Mean, st.Known > 0)
		}
		rows[i] = experimentRawRow{section: m.Section, metric: m.Label, values: vals}
	}

	participants := make([]experimentNamedParticipation, len(arms))
	for i, arm := range arms {
		participants[i] = experimentNamedParticipation{name: arm.Name, participation: arm.Summary.Participation()}
	}
	sectionHeadings := experimentSectionHeadings(participants)
	var err error
	if fitsExperimentRawInline(width, arms, rows) {
		err = writeInlineExperimentRawTable(output, width, arms, sectionHeadings, rows)
	} else {
		err = writeNarrowExperimentRawTable(output, width, arms, sectionHeadings, rows)
	}
	if err != nil {
		return err
	}
	return writeExperimentRawFooter(output, width, arms, armMetrics)
}

func fitsExperimentRawInline(width int, arms []taskstats.ExperimentArmReport, rows []experimentRawRow) bool {
	const gap = 2
	colWidths := experimentRawColumnWidths(arms, rows)
	total := gap * (len(colWidths) - 1)
	for _, w := range colWidths {
		total += w
	}
	return total <= width
}

func experimentRawColumnWidths(arms []taskstats.ExperimentArmReport, rows []experimentRawRow) []int {
	widths := make([]int, len(arms)+1)
	widths[0] = displayWidth("Metric")
	for i, arm := range arms {
		widths[i+1] = displayWidth(arm.Name)
	}
	for _, row := range rows {
		widths[0] = max(widths[0], displayWidth("  "+row.metric))
		for i, val := range row.values {
			widths[i+1] = max(widths[i+1], displayWidth(val))
		}
	}
	return widths
}

func writeInlineExperimentRawTable(
	output io.Writer,
	width int,
	arms []taskstats.ExperimentArmReport,
	sectionHeadings map[string]string,
	rows []experimentRawRow,
) error {
	const gap = 2
	cols := make([]statsColumn, len(arms)+1)
	headers := make([]string, len(arms)+1)
	cols[0] = statsColumn{Header: "Metric"}
	headers[0] = "Metric"
	for i, arm := range arms {
		cols[i+1] = statsColumn{Header: arm.Name, RightAlign: true}
		headers[i+1] = arm.Name
	}
	widths := experimentRawColumnWidths(arms, rows)
	if err := renderAlignedStatsRow(output, cols, headers, widths, gap); err != nil {
		return err
	}
	lastSection := ""
	for _, row := range rows {
		if row.section != lastSection {
			if lastSection != "" {
				if _, err := io.WriteString(output, "\n"); err != nil {
					return err
				}
			}
			lastSection = row.section
			if err := writeWrappedLine(output, width, sectionHeadings[row.section]); err != nil {
				return err
			}
		}
		cells := append([]string{"  " + row.metric}, row.values...)
		if err := renderAlignedStatsRow(output, cols, cells, widths, gap); err != nil {
			return err
		}
	}
	return nil
}

func writeNarrowExperimentRawTable(
	output io.Writer,
	width int,
	arms []taskstats.ExperimentArmReport,
	sectionHeadings map[string]string,
	rows []experimentRawRow,
) error {
	lastSection := ""
	for _, row := range rows {
		if row.section != lastSection {
			if lastSection != "" {
				if _, err := io.WriteString(output, "\n"); err != nil {
					return err
				}
			}
			lastSection = row.section
			if err := writeWrappedLine(output, width, sectionHeadings[row.section]); err != nil {
				return err
			}
		}
		parts := make([]string, len(arms))
		for i, arm := range arms {
			parts[i] = fmt.Sprintf("%s %s", arm.Name, row.values[i])
		}
		line := fmt.Sprintf("%s: %s", row.metric, strings.Join(parts, " · "))
		if err := writeWrappedIndentedLine(output, width, "  ", line); err != nil {
			return err
		}
	}
	return nil
}

func writeExperimentRawFooter(
	output io.Writer,
	width int,
	arms []taskstats.ExperimentArmReport,
	armMetrics [][]taskstats.ExperimentArmMetric,
) error {
	if _, err := io.WriteString(output, "\n"); err != nil {
		return err
	}
	template := armMetrics[0]
	entries := make([]experimentCoverageEntry, 0)
	for i, m := range template {
		armStats := make([]experimentNamedArmStats, len(arms))
		for a, arm := range arms {
			armStats[a] = experimentNamedArmStats{name: arm.Name, stats: armMetrics[a][i].Stats}
		}
		if entry, ok := buildExperimentCoverageEntry(m.Section, m.Label, m.ApplicableLabel, m.RoleScoped, armStats); ok {
			entries = append(entries, entry)
		}
	}
	for _, line := range collapseExperimentCoverageNotes(entries) {
		if err := writeWrappedLine(output, width, line); err != nil {
			return err
		}
	}
	repParts := make([]string, len(arms))
	for i, arm := range arms {
		repParts[i] = fmt.Sprintf("%s %s", arm.Name, formatStatsFraction(arm.Summary.Review.RepairedTasks, arm.Summary.Selected))
	}
	return writeWrappedLine(output, width, "Repaired: "+strings.Join(repParts, " · "))
}

func renderExperimentComparisonsBlock(
	output io.Writer,
	width int,
	block taskstats.ExperimentPeriodBlock,
	plotLimit float64,
) (bool, error) {
	if err := writeWrappedLine(output, width, formatExperimentSubtitle(block.Arms, true)); err != nil {
		return false, err
	}
	usedNearZero := false
	for _, comp := range block.Comparisons {
		if _, err := io.WriteString(output, "\n"); err != nil {
			return false, err
		}
		nearZero, err := renderExperimentScorecard(output, width, comp, plotLimit)
		if err != nil {
			return false, err
		}
		usedNearZero = usedNearZero || nearZero
	}
	return usedNearZero, nil
}

func formatExperimentSubtitle(arms []taskstats.ExperimentArmReport, includeSpread bool) string {
	parts := []string{"Means per task", "estimated USD"}
	if includeSpread {
		parts = append(parts, "spread is not significance")
	}
	var bases taskstats.CostBases
	for _, arm := range arms {
		bases.Merge(arm.Summary.Cost.Bases)
	}
	if bases.IsMixed() {
		parts = append(parts, "cost bases: "+bases.Label())
	}
	return strings.Join(parts, " · ")
}

type experimentScorecardRow struct {
	section      string
	metric       string
	controlValue string
	variantValue string
	liftText     string
	plotText     string
	controlPos   string
	nearZero     bool
}

func renderExperimentScorecard(
	output io.Writer,
	width int,
	comp taskstats.ExperimentVariantComparison,
	plotLimit float64,
) (bool, error) {
	halfWidth, inlinePlot := fitExperimentPlotWidth(width, comp, plotLimit)
	plotHeader := formatExperimentPlotHeader(plotLimit, halfWidth)

	rows := make([]experimentScorecardRow, 0, len(comp.Metrics))
	usedNearZero := false
	for _, m := range comp.Metrics {
		plotText, nearZero := renderExperimentPlotBar(m, plotLimit, halfWidth)
		usedNearZero = usedNearZero || nearZero
		rows = append(rows, experimentScorecardRow{
			section:      m.Section,
			metric:       m.Label,
			controlValue: formatExperimentCompactValue(m.Unit, m.Control.Mean, m.Control.Known > 0),
			variantValue: formatExperimentCompactValue(m.Unit, m.Variant.Mean, m.Variant.Known > 0),
			liftText:     formatExperimentLiftCell(m),
			plotText:     plotText,
			controlPos:   formatControlBandPosition(m.ControlPosition),
			nearZero:     nearZero,
		})
	}

	sectionHeadings := experimentSectionHeadings([]experimentNamedParticipation{
		{name: comp.ControlName, participation: comp.ControlParticipation},
		{name: comp.VariantName, participation: comp.VariantParticipation},
	})
	var err error
	if inlinePlot {
		err = writeInlineExperimentScorecard(output, width, comp.ControlName, comp.VariantName, plotHeader, sectionHeadings, rows)
	} else {
		err = writeNarrowExperimentScorecard(output, width, comp.ControlName, comp.VariantName, plotHeader, sectionHeadings, rows)
	}
	if err != nil {
		return false, err
	}
	return usedNearZero, writeExperimentScorecardFooter(output, width, comp)
}

func writeInlineExperimentScorecard(
	output io.Writer,
	width int,
	controlName string,
	variantName string,
	plotHeader string,
	sectionHeadings map[string]string,
	rows []experimentScorecardRow,
) error {
	const gap = 2
	cols := []statsColumn{
		{Header: "Metric"},
		{Header: controlName, RightAlign: true},
		{Header: variantName, RightAlign: true},
		{Header: "Lift", RightAlign: true},
		{Header: plotHeader},
		{Header: "Control", RightAlign: true},
	}
	widths := make([]int, len(cols))
	for i, col := range cols {
		widths[i] = displayWidth(col.Header)
	}
	for _, row := range rows {
		cells := []string{"  " + row.metric, row.controlValue, row.variantValue, row.liftText, row.plotText, row.controlPos}
		for i, cell := range cells {
			widths[i] = max(widths[i], displayWidth(cell))
		}
	}

	headers := []string{"Metric", controlName, variantName, "Lift", plotHeader, "Control"}
	if err := renderAlignedStatsRow(output, cols, headers, widths, gap); err != nil {
		return err
	}
	lastSection := ""
	for _, row := range rows {
		if row.section != lastSection {
			if lastSection != "" {
				if _, err := io.WriteString(output, "\n"); err != nil {
					return err
				}
			}
			lastSection = row.section
			if err := writeWrappedLine(output, width, sectionHeadings[row.section]); err != nil {
				return err
			}
		}
		cells := []string{"  " + row.metric, row.controlValue, row.variantValue, row.liftText, row.plotText, row.controlPos}
		if err := renderAlignedStatsRow(output, cols, cells, widths, gap); err != nil {
			return err
		}
	}
	return nil
}

func writeNarrowExperimentScorecard(
	output io.Writer,
	width int,
	controlName string,
	variantName string,
	plotHeader string,
	sectionHeadings map[string]string,
	rows []experimentScorecardRow,
) error {
	if err := writeWrappedLine(output, width, fmt.Sprintf("%s vs %s (plot range: %s)", variantName, controlName, strings.TrimSpace(plotHeader))); err != nil {
		return err
	}
	lastSection := ""
	for _, row := range rows {
		if row.section != lastSection {
			if lastSection != "" {
				if _, err := io.WriteString(output, "\n"); err != nil {
					return err
				}
			}
			lastSection = row.section
			if err := writeWrappedLine(output, width, sectionHeadings[row.section]); err != nil {
				return err
			}
		}
		line := fmt.Sprintf("%s: %s -> %s (%s)", row.metric, row.controlValue, row.variantValue, row.liftText)
		if row.controlPos != "-" {
			line += " · control " + row.controlPos
		}
		if err := writeWrappedIndentedLine(output, width, "  ", line); err != nil {
			return err
		}
		if row.plotText != "-" {
			if err := writeWrappedLine(output, width, "    ["+row.plotText+"]"); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeExperimentScorecardFooter(output io.Writer, width int, comp taskstats.ExperimentVariantComparison) error {
	if _, err := io.WriteString(output, "\n"); err != nil {
		return err
	}
	entries := make([]experimentCoverageEntry, 0)
	for _, m := range comp.Metrics {
		armStats := []experimentNamedArmStats{
			{name: comp.ControlName, stats: m.Control},
			{name: comp.VariantName, stats: m.Variant},
		}
		if entry, ok := buildExperimentCoverageEntry(m.Section, m.Label, m.ApplicableLabel, m.RoleScoped, armStats); ok {
			entries = append(entries, entry)
		}
	}
	for _, line := range collapseExperimentCoverageNotes(entries) {
		if err := writeWrappedLine(output, width, line); err != nil {
			return err
		}
	}
	repLine := fmt.Sprintf(
		"Repaired: %s vs %s · %s",
		formatStatsFraction(comp.Repaired.ControlNum, comp.Repaired.ControlDen),
		formatStatsFraction(comp.Repaired.VariantNum, comp.Repaired.VariantDen),
		formatPercentagePoints(comp.Repaired),
	)
	return writeWrappedLine(output, width, repLine)
}

type experimentNamedParticipation struct {
	name          string
	participation taskstats.ExperimentArmParticipation
}

type experimentSectionArm struct {
	name       string
	selected   int
	primary    int
	aiReviewed int
}

func experimentSectionHeadings(arms []experimentNamedParticipation) map[string]string {
	implArms := make([]experimentSectionArm, len(arms))
	revArms := make([]experimentSectionArm, len(arms))
	syncArms := make([]experimentSectionArm, len(arms))
	for i, arm := range arms {
		p := arm.participation
		implArms[i] = experimentSectionArm{name: arm.name, selected: p.Selected, primary: p.ImplementationTasks}
		revArms[i] = experimentSectionArm{name: arm.name, selected: p.Selected, primary: p.ReviewedTasks, aiReviewed: p.AIReviewedTasks}
		syncArms[i] = experimentSectionArm{name: arm.name, selected: p.Selected, primary: p.SyncConflictTasks}
	}
	return map[string]string{
		taskstats.ExperimentSectionTaskThroughput:       taskstats.ExperimentSectionTaskThroughput,
		taskstats.ExperimentSectionTaskConsumption:      taskstats.ExperimentSectionTaskConsumption,
		taskstats.ExperimentSectionImplementation:       formatExperimentSectionHeading(taskstats.ExperimentSectionImplementation, implArms),
		taskstats.ExperimentSectionReview:               formatExperimentSectionHeading(taskstats.ExperimentSectionReview, revArms),
		taskstats.ExperimentSectionSyncConflictResolver: formatExperimentSectionHeading(taskstats.ExperimentSectionSyncConflictResolver, syncArms),
	}
}

func formatExperimentSectionHeading(section string, arms []experimentSectionArm) string {
	if section == taskstats.ExperimentSectionReview {
		differs := false
		for _, arm := range arms {
			if arm.primary != arm.aiReviewed {
				differs = true
				break
			}
		}
		if differs {
			revParts := make([]string, len(arms))
			aiParts := make([]string, len(arms))
			for i, arm := range arms {
				revParts[i] = fmt.Sprintf("%s %d/%d", arm.name, arm.primary, arm.selected)
				aiParts[i] = fmt.Sprintf("%s %d/%d", arm.name, arm.aiReviewed, arm.selected)
			}
			return fmt.Sprintf("%s (reviewed: %s · AI: %s)", section, strings.Join(revParts, ", "), strings.Join(aiParts, ", "))
		}
	}
	parts := make([]string, len(arms))
	for i, arm := range arms {
		parts[i] = fmt.Sprintf("%s %d/%d", arm.name, arm.primary, arm.selected)
	}
	return fmt.Sprintf("%s (%s)", section, strings.Join(parts, " · "))
}

type experimentNamedArmStats struct {
	name  string
	stats taskstats.ExperimentMetricArmStats
}

type experimentCoverageEntry struct {
	section string
	metric  string
	text    string
}

func buildExperimentCoverageEntry(
	section string,
	metric string,
	applicableLabel string,
	roleScoped bool,
	arms []experimentNamedArmStats,
) (experimentCoverageEntry, bool) {
	needsNote := false
	for _, arm := range arms {
		if roleScoped {
			if arm.stats.Known < arm.stats.Applicable {
				needsNote = true
				break
			}
		} else if arm.stats.Known < arm.stats.Selected {
			needsNote = true
			break
		}
	}
	if !needsNote {
		return experimentCoverageEntry{}, false
	}
	parts := make([]string, len(arms))
	for i, arm := range arms {
		if roleScoped {
			parts[i] = fmt.Sprintf("%s %d/%d", arm.name, arm.stats.Known, arm.stats.Applicable)
		} else {
			parts[i] = formatExperimentTaskCoverage(arm.name, arm.stats, applicableLabel)
		}
	}
	return experimentCoverageEntry{
		section: section,
		metric:  metric,
		text:    strings.Join(parts, " · "),
	}, true
}

func formatExperimentTaskCoverage(armName string, stats taskstats.ExperimentMetricArmStats, applicableLabel string) string {
	if stats.Applicable < stats.Selected && applicableLabel != "" {
		return fmt.Sprintf("%s %d/%d (%d/%d %s)", armName, stats.Known, stats.Applicable, stats.Applicable, stats.Selected, applicableLabel)
	}
	return fmt.Sprintf("%s %d/%d", armName, stats.Known, stats.Selected)
}

func collapseExperimentCoverageNotes(entries []experimentCoverageEntry) []string {
	type groupKey struct {
		section string
		text    string
	}
	type groupedNote struct {
		section string
		metrics []string
		text    string
	}
	index := map[groupKey]int{}
	groups := make([]groupedNote, 0, len(entries))
	for _, entry := range entries {
		key := groupKey{section: entry.section, text: entry.text}
		if idx, ok := index[key]; ok {
			groups[idx].metrics = append(groups[idx].metrics, entry.metric)
			continue
		}
		index[key] = len(groups)
		groups = append(groups, groupedNote{
			section: entry.section,
			metrics: []string{entry.metric},
			text:    entry.text,
		})
	}
	lines := make([]string, len(groups))
	for i, g := range groups {
		lines[i] = fmt.Sprintf("%s · %s measured: %s", g.section, strings.Join(g.metrics, ", "), g.text)
	}
	return lines
}

func experimentPlotScale(exp *taskstats.ExperimentReport) (float64, bool) {
	maxAbs := 0.0
	hasPlot := false
	for _, block := range exp.Periods {
		for _, comp := range block.Comparisons {
			for _, m := range comp.Metrics {
				if !m.HasRelativeLift {
					continue
				}
				hasPlot = true
				maxAbs = max(maxAbs, math.Abs(m.RelativeLiftPct))
				if m.HasRelativeBand {
					maxAbs = max(maxAbs, math.Abs(m.RelativeBandLow), math.Abs(m.RelativeBandHigh))
				}
			}
		}
	}
	if !hasPlot {
		return 50, false
	}
	return nicePlotLimit(maxAbs), true
}

func nicePlotLimit(maxAbs float64) float64 {
	if maxAbs <= 0 {
		return 50
	}
	for _, candidate := range []float64{10, 20, 25, 50, 75, 100, 150, 200, 250, 500, 750, 1000} {
		if maxAbs <= candidate {
			return candidate
		}
	}
	step := math.Pow(10, math.Floor(math.Log10(maxAbs))) / 2
	return math.Ceil(maxAbs/step) * step
}

func fitExperimentPlotWidth(maxWidth int, comp taskstats.ExperimentVariantComparison, plotLimit float64) (int, bool) {
	const (
		gap          = 2
		defaultHalf  = 8
		absoluteMinH = 5
	)
	minHalf := max(absoluteMinH, minPlotHalfWidth(plotLimit))
	baseWidth := experimentScorecardNonPlotWidth(comp, gap)
	for half := max(defaultHalf, minHalf); half >= minHalf; half-- {
		plotWidth := 2*half + 1
		if baseWidth+plotWidth <= maxWidth {
			return half, true
		}
	}
	return minHalf, false
}

func minPlotHalfWidth(plotLimit float64) int {
	label := "+" + formatPlotLimitNumber(plotLimit) + "%"
	return displayWidth(label) + 1
}

func experimentScorecardNonPlotWidth(comp taskstats.ExperimentVariantComparison, gap int) int {
	wMetric := displayWidth("Metric")
	wControl := displayWidth(comp.ControlName)
	wVariant := displayWidth(comp.VariantName)
	wLift := displayWidth("Lift")
	wPos := displayWidth("Control")
	for _, m := range comp.Metrics {
		wMetric = max(wMetric, displayWidth("  "+m.Label))
		wControl = max(wControl, displayWidth(formatExperimentCompactValue(m.Unit, m.Control.Mean, m.Control.Known > 0)))
		wVariant = max(wVariant, displayWidth(formatExperimentCompactValue(m.Unit, m.Variant.Mean, m.Variant.Known > 0)))
		wLift = max(wLift, displayWidth(formatExperimentLiftCell(m)))
		wPos = max(wPos, displayWidth(formatControlBandPosition(m.ControlPosition)))
	}
	return wMetric + wControl + wVariant + wLift + wPos + 5*gap
}

func formatExperimentPlotHeader(plotLimit float64, halfWidth int) string {
	width := 2*halfWidth + 1
	left := "-" + formatPlotLimitNumber(plotLimit) + "%"
	right := "+" + formatPlotLimitNumber(plotLimit) + "%"
	buf := []byte(strings.Repeat(" ", width))
	copy(buf[0:], left)
	buf[halfWidth] = '0'
	copy(buf[width-len(right):], right)
	return string(buf)
}

func formatPlotLimitNumber(limit float64) string {
	return strconv.FormatInt(int64(math.Round(limit)), 10)
}

func renderExperimentPlotBar(m taskstats.ExperimentNumericComparison, plotLimit float64, halfWidth int) (string, bool) {
	if !m.HasRelativeLift || plotLimit <= 0 {
		return "-", false
	}
	width := 2*halfWidth + 1
	cells := make([]byte, width)
	for i := range cells {
		cells[i] = ' '
	}
	cells[halfWidth] = '|'

	colFor := func(pct float64) int {
		offset := int(math.Round((pct / plotLimit) * float64(halfWidth)))
		offset = max(-halfWidth, min(halfWidth, offset))
		return halfWidth + offset
	}

	if m.HasRelativeBand {
		lowCol := colFor(m.RelativeBandLow)
		highCol := colFor(m.RelativeBandHigh)
		for c := lowCol; c <= highCol; c++ {
			if c != halfWidth {
				cells[c] = '-'
			}
		}
	}

	ptCol := colFor(m.RelativeLiftPct)
	nearZero := false
	switch {
	case m.ExactEqual:
		cells[halfWidth] = '='
	case ptCol == halfWidth:
		cells[halfWidth] = '~'
		nearZero = true
	default:
		cells[ptCol] = 'o'
	}
	return string(cells), nearZero
}

func formatControlBandPosition(pos taskstats.ControlBandPosition) string {
	if pos == "" {
		return "-"
	}
	return string(pos)
}

func formatExperimentLiftCell(m taskstats.ExperimentNumericComparison) string {
	if !m.HasComparison {
		return "-"
	}
	if m.HasRelativeLift {
		return formatSignedPercent(m.RelativeLiftPct, m.ExactEqual)
	}
	return formatExperimentSignedValue(m.Unit, m.AbsoluteChange, m.ExactEqual, false)
}

func formatSignedPercent(pct float64, exactZero bool) string {
	if exactZero {
		return "0%"
	}
	sign := "+"
	if pct < 0 {
		sign = "-"
	}
	abs := math.Abs(pct)
	if abs < 0.05 {
		return sign + "<0.1%"
	}
	rounded := math.Round(abs*10) / 10
	if rounded >= 100 || rounded == math.Trunc(rounded) {
		return fmt.Sprintf("%s%.0f%%", sign, math.Round(rounded))
	}
	return fmt.Sprintf("%s%.1f%%", sign, rounded)
}

func formatPercentagePoints(comp taskstats.ExperimentRateComparison) string {
	if !comp.HasComparison {
		return "-"
	}
	if comp.ExactEqual {
		return "0.0 pp"
	}
	sign := "+"
	if comp.DiffPercentagePoints < 0 {
		sign = "-"
	}
	abs := math.Abs(comp.DiffPercentagePoints)
	if abs < 0.05 {
		return sign + "<0.1 pp"
	}
	return fmt.Sprintf("%s%.1f pp", sign, abs)
}

func formatExperimentCompactValue(unit taskstats.ExperimentMetricUnit, value float64, ok bool) string {
	if !ok {
		return "-"
	}
	if value < 0 {
		return "-" + formatExperimentMagnitude(unit, -value, false)
	}
	return formatExperimentMagnitude(unit, value, false)
}

func formatExperimentDetailValue(unit taskstats.ExperimentMetricUnit, value float64, ok bool) string {
	if !ok {
		return "-"
	}
	if value < 0 {
		return "-" + formatExperimentMagnitude(unit, -value, true)
	}
	return formatExperimentMagnitude(unit, value, true)
}

func formatExperimentSignedValue(unit taskstats.ExperimentMetricUnit, value float64, exactZero bool, detail bool) string {
	if exactZero {
		return formatExperimentMagnitude(unit, 0, detail)
	}
	sign := "+"
	abs := value
	if value < 0 {
		sign = "-"
		abs = -value
	}
	return sign + formatExperimentMagnitude(unit, abs, detail)
}

func formatExperimentMagnitude(unit taskstats.ExperimentMetricUnit, value float64, detail bool) string {
	switch unit {
	case taskstats.ExperimentMetricDuration:
		return formatStatsCompactDuration(time.Duration(math.Round(value)), true)
	case taskstats.ExperimentMetricCount:
		return formatExperimentCount(value, true)
	case taskstats.ExperimentMetricTokens:
		return formatStatsCompactFloatTokens(value, true)
	case taskstats.ExperimentMetricMicroUSD:
		if detail {
			return formatStatsDetailCost(value, true)
		}
		return formatStatsCompactCost(value, true)
	default:
		return formatStatsFloat(value)
	}
}

func formatExperimentCount(value float64, ok bool) string {
	if !ok {
		return "-"
	}
	if value > 0 && value < 0.05 {
		return "<0.1"
	}
	return fmt.Sprintf("%.1f", value)
}
