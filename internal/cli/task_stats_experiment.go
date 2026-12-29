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
	return renderExperimentRawArmsTable(output, width, block.Arms)
}

func renderExperimentRawArmsTable(output io.Writer, width int, arms []taskstats.ExperimentArmReport) error {
	cols := []statsColumn{
		{Header: "Arm", Wrappable: true},
		{Header: "Done", RightAlign: true},
		{Header: "Flow", RightAlign: true},
		{Header: "Working", RightAlign: true},
		{Header: "Review", RightAlign: true},
		{Header: "Execs", RightAlign: true},
		{Header: "Tokens", RightAlign: true},
		{Header: "Cost", RightAlign: true},
		{Header: "Repaired", RightAlign: true},
	}
	rows := make([][]string, 0, len(arms))
	var flowCov, workCov, revCov, tokCov, costCov []string
	for _, arm := range arms {
		s := arm.Summary
		rows = append(rows, []string{
			arm.Name,
			strconv.Itoa(s.Selected),
			formatStatsCompactDuration(s.Flow.Mean, s.Flow.Known > 0),
			formatStatsCompactDuration(s.Working.Mean, s.Working.Known > 0),
			formatStatsCompactDuration(s.ReviewIntervals.Mean, s.ReviewIntervals.Known > 0),
			formatExperimentCount(s.ExecutionCounts.Mean, s.ExecutionCounts.Known > 0),
			formatStatsCompactFloatTokens(s.Tokens.Mean, s.Tokens.Complete > 0),
			formatStatsCompactCost(s.Cost.MeanMicroUSD, s.Cost.Complete > 0),
			formatStatsFraction(s.Review.RepairedTasks, s.Selected),
		})
		flowCov = appendCoverageNote(flowCov, arm.Name, s.Flow.Known, s.Flow.Applicable, s.Flow.Selected, "built")
		workCov = appendCoverageNote(workCov, arm.Name, s.Working.Known, s.Working.Applicable, s.Working.Selected, "with execs")
		revCov = appendCoverageNote(revCov, arm.Name, s.ReviewIntervals.Known, s.ReviewIntervals.Applicable, s.ReviewIntervals.Selected, "reviewed")
		tokCov = appendCoverageNote(tokCov, arm.Name, s.Tokens.Complete, s.Tokens.Applicable, s.Tokens.Selected, "with execs")
		costCov = appendCoverageNote(costCov, arm.Name, s.Cost.Complete, s.Cost.Applicable, s.Cost.Selected, "with execs")
	}
	if err := renderStatsTable(output, width, cols, rows); err != nil {
		return err
	}
	var coverage []string
	coverage = appendGroupedCoverageNotes(coverage, "Flow", flowCov)
	coverage = appendGroupedCoverageNotes(coverage, "Working", workCov)
	coverage = appendGroupedCoverageNotes(coverage, "Review", revCov)
	coverage = appendGroupedCoverageNotes(coverage, "Tokens", tokCov)
	coverage = appendGroupedCoverageNotes(coverage, "Cost", costCov)
	return writeStatsNotes(output, width, coverage, nil)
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

	var err error
	if inlinePlot {
		err = writeInlineExperimentScorecard(output, comp.ControlName, comp.VariantName, plotHeader, rows)
	} else {
		err = writeNarrowExperimentScorecard(output, width, comp.ControlName, comp.VariantName, plotHeader, rows)
	}
	if err != nil {
		return false, err
	}
	return usedNearZero, writeExperimentScorecardFooter(output, width, comp)
}

func writeInlineExperimentScorecard(
	output io.Writer,
	controlName string,
	variantName string,
	plotHeader string,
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
		cells := []string{row.metric, row.controlValue, row.variantValue, row.liftText, row.plotText, row.controlPos}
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
			lastSection = row.section
			if _, err := io.WriteString(output, row.section+"\n"); err != nil {
				return err
			}
		}
		cells := []string{row.metric, row.controlValue, row.variantValue, row.liftText, row.plotText, row.controlPos}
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
	rows []experimentScorecardRow,
) error {
	if err := writeWrappedLine(output, width, fmt.Sprintf("%s vs %s (plot range: %s)", variantName, controlName, strings.TrimSpace(plotHeader))); err != nil {
		return err
	}
	lastSection := ""
	for _, row := range rows {
		if row.section != lastSection {
			lastSection = row.section
			if err := writeWrappedLine(output, width, row.section); err != nil {
				return err
			}
		}
		line := fmt.Sprintf("  %s: %s -> %s (%s)", row.metric, row.controlValue, row.variantValue, row.liftText)
		if row.controlPos != "-" {
			line += " · control " + row.controlPos
		}
		if err := writeWrappedLine(output, width, line); err != nil {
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
	for _, m := range comp.Metrics {
		if m.Control.Known == m.Control.Selected && m.Variant.Known == m.Variant.Selected {
			continue
		}
		ctrlCov := formatExperimentCompactCoverage(comp.ControlName, m.Control, m.ApplicableLabel)
		varCov := formatExperimentCompactCoverage(comp.VariantName, m.Variant, m.ApplicableLabel)
		line := fmt.Sprintf("%s measured: %s · %s", m.Label, ctrlCov, varCov)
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

func formatExperimentCompactCoverage(armName string, stats taskstats.ExperimentMetricArmStats, applicableLabel string) string {
	base := fmt.Sprintf("%s %d/%d", armName, stats.Known, stats.Selected)
	if stats.Applicable < stats.Selected && applicableLabel != "" {
		return fmt.Sprintf("%s (%d %s)", base, stats.Applicable, applicableLabel)
	}
	return base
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
		wMetric = max(wMetric, displayWidth(m.Label))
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
