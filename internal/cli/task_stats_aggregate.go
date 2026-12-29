package cli

import (
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstats"
	"github.com/mattn/go-runewidth"
)

const defaultStatsTerminalWidth = 80

func renderTaskStatsAggregate(
	output io.Writer,
	terminal TerminalCapabilities,
	report taskstats.Report,
	detail bool,
) error {
	width := statsOutputWidth(output, terminal)
	if err := renderStatsHeader(output, width, report); err != nil {
		return err
	}
	if report.SelectedTasks == 0 {
		_, err := io.WriteString(output, "\nNo completed tasks in the selected window.\n")
		return err
	}
	if _, err := io.WriteString(output, "\n"); err != nil {
		return err
	}

	switch report.View {
	case taskstats.ViewThroughput:
		return renderStatsThroughputView(output, width, report, detail)
	case taskstats.ViewConsumption:
		return renderStatsConsumptionView(output, width, report, detail)
	case taskstats.ViewImplementation:
		return renderStatsImplementationView(output, width, report, detail)
	case taskstats.ViewReview:
		return renderStatsReviewView(output, width, report, detail)
	case taskstats.ViewImplementationModel, taskstats.ViewReviewerModel, taskstats.ViewModelPair:
		return renderStatsModelView(output, width, report, detail)
	case taskstats.ViewExperiment:
		return renderStatsExperimentView(output, width, report, detail)
	default:
		return renderStatsRecapView(output, width, report, detail)
	}
}

func statsOutputWidth(output io.Writer, terminal TerminalCapabilities) int {
	width, ok := terminal.withDefaults().OutputWidth(output)
	if !ok || width <= 0 {
		return defaultStatsTerminalWidth
	}
	return width
}

func renderStatsHeader(output io.Writer, width int, report taskstats.Report) error {
	title := statsViewTitle(report.View)
	if report.View == taskstats.ViewExperiment && report.Experiment != nil {
		title = "Experiment " + report.Experiment.Name
	}
	header := fmt.Sprintf("%s · completed tasks · UTC · %s", title, statsGroupPhrase(report.Group))
	if err := writeWrappedLine(output, width, header); err != nil {
		return err
	}
	scope := "Window: " + formatStatsWindow(report.Window)
	if len(report.Repos) > 0 {
		scope += " · repo: " + strings.Join(report.Repos, ", ")
	}
	if report.View == taskstats.ViewExperiment && report.Experiment != nil {
		scope += " · " + formatExperimentControlScope(report.Experiment)
	}
	if err := writeWrappedLine(output, width, scope); err != nil {
		return err
	}
	if report.TasksWithoutCompletionDate > 0 {
		noun := "tasks"
		if report.TasksWithoutCompletionDate == 1 {
			noun = "task"
		}
		note := fmt.Sprintf("Excluded: %d closed %s without completion date.", report.TasksWithoutCompletionDate, noun)
		if err := writeWrappedLine(output, width, note); err != nil {
			return err
		}
	}
	return nil
}

func statsViewTitle(view taskstats.View) string {
	switch view {
	case taskstats.ViewThroughput:
		return "Throughput"
	case taskstats.ViewConsumption:
		return "Consumption"
	case taskstats.ViewImplementation:
		return "Implementation"
	case taskstats.ViewReview:
		return "Review"
	case taskstats.ViewImplementationModel:
		return "Implementation model"
	case taskstats.ViewReviewerModel:
		return "Reviewer model"
	case taskstats.ViewModelPair:
		return "Model pair"
	default:
		return "Recap"
	}
}

func statsGroupPhrase(group taskstats.Group) string {
	switch group {
	case taskstats.GroupDay:
		return "by completion day"
	case taskstats.GroupMonth:
		return "by completion month"
	case taskstats.GroupAll:
		return "pooled"
	default:
		return "by completion week"
	}
}

func statsPeriodColumnHeader(group taskstats.Group) string {
	switch group {
	case taskstats.GroupDay:
		return "Day"
	case taskstats.GroupMonth:
		return "Month"
	case taskstats.GroupAll:
		return "Scope"
	default:
		return "Week"
	}
}

func formatStatsWindow(window taskstats.DateWindow) string {
	from := window.From
	to := window.ToInclusive()
	switch {
	case from != nil && to != nil:
		label := from.Format("2006-01-02") + " to " + to.Format("2006-01-02")
		if window.Defaulted {
			return label + " (default 4 weeks)"
		}
		return label
	case from != nil:
		return "from " + from.Format("2006-01-02")
	case to != nil:
		return "through " + to.Format("2006-01-02")
	default:
		return "all dates"
	}
}

func renderStatsRecapView(output io.Writer, width int, report taskstats.Report, detail bool) error {
	cols := []statsColumn{
		{Header: statsPeriodColumnHeader(report.Group)},
		{Header: "Done", RightAlign: true},
		{Header: "Flow", RightAlign: true},
		{Header: "Repaired", RightAlign: true},
		{Header: "Mean tok", RightAlign: true},
		{Header: "Mean $", RightAlign: true},
	}
	rows := make([][]string, 0, len(report.Periods))
	var partials, flowCov, tokCov, costCov []string
	var allBases taskstats.CostBases
	for _, p := range report.Periods {
		s := p.Summary
		rows = append(rows, []string{
			p.Period.Key,
			strconv.Itoa(s.Selected),
			formatStatsCompactDuration(s.Flow.Median, s.Flow.Known > 0),
			formatStatsFraction(s.Review.RepairedTasks, s.Selected),
			formatStatsCompactFloatTokens(s.Tokens.Mean, s.Tokens.Complete > 0),
			formatStatsCompactCost(s.Cost.MeanMicroUSD, s.Cost.Complete > 0),
		})
		if p.Period.Partial {
			partials = append(partials, p.Period.Key)
		}
		allBases.Merge(s.Cost.Bases)
		if s.Selected > 0 {
			flowCov = appendCoverageNote(flowCov, p.Period.Key, s.Flow.Known, s.Flow.Applicable, s.Flow.Selected, "built")
			tokCov = appendCoverageNote(tokCov, p.Period.Key, s.Tokens.Complete, s.Tokens.Applicable, s.Tokens.Selected, "with execs")
			costCov = appendCoverageNote(costCov, p.Period.Key, s.Cost.Complete, s.Cost.Applicable, s.Cost.Selected, "with execs")
		}
	}
	if err := renderStatsTable(output, width, cols, rows); err != nil {
		return err
	}
	caption := []string{"Flow is median launch to closure. Estimated USD, not invoices."}
	if allBases.IsMixed() {
		caption = append(caption, "Cost bases: "+allBases.Label()+".")
	}
	if len(partials) > 0 {
		caption = append(caption, strings.Join(partials, ", ")+" partial.")
	}
	var coverage []string
	coverage = appendGroupedCoverageNotes(coverage, "Flow", flowCov)
	coverage = appendGroupedCoverageNotes(coverage, "Tokens", tokCov)
	coverage = appendGroupedCoverageNotes(coverage, "Cost", costCov)
	if err := writeStatsNotes(output, width, caption, coverage); err != nil {
		return err
	}
	if detail {
		return renderStatsRecapDetail(output, width, report)
	}
	return nil
}

func renderStatsThroughputView(output io.Writer, width int, report taskstats.Report, detail bool) error {
	cols := []statsColumn{
		{Header: statsPeriodColumnHeader(report.Group)},
		{Header: "Done", RightAlign: true},
		{Header: "Full", RightAlign: true},
		{Header: "Flow", RightAlign: true},
		{Header: "Agent", RightAlign: true},
		{Header: "Flow p75", RightAlign: true},
	}
	rows := make([][]string, 0, len(report.Periods))
	var partials, fullCov, flowCov, agentCov []string
	for _, p := range report.Periods {
		s := p.Summary
		rows = append(rows, []string{
			p.Period.Key,
			strconv.Itoa(s.Selected),
			formatStatsCompactDuration(s.Full.Median, s.Full.Known > 0),
			formatStatsCompactDuration(s.Flow.Median, s.Flow.Known > 0),
			formatStatsCompactDuration(s.Agent.Median, s.Agent.Known > 0),
			formatStatsCompactDuration(s.Flow.P75, s.Flow.Known > 0),
		})
		if p.Period.Partial {
			partials = append(partials, p.Period.Key)
		}
		if s.Selected > 0 {
			fullCov = appendCoverageNote(fullCov, p.Period.Key, s.Full.Known, s.Full.Applicable, s.Full.Selected, "")
			flowCov = appendCoverageNote(flowCov, p.Period.Key, s.Flow.Known, s.Flow.Applicable, s.Flow.Selected, "built")
			agentCov = appendCoverageNote(agentCov, p.Period.Key, s.Agent.Known, s.Agent.Applicable, s.Agent.Selected, "with execs")
		}
	}
	if err := renderStatsTable(output, width, cols, rows); err != nil {
		return err
	}
	caption := []string{"Medians except p75."}
	if len(partials) > 0 {
		caption = append(caption, strings.Join(partials, ", ")+" partial.")
	}
	var coverage []string
	coverage = appendGroupedCoverageNotes(coverage, "Full", fullCov)
	coverage = appendGroupedCoverageNotes(coverage, "Flow", flowCov)
	coverage = appendGroupedCoverageNotes(coverage, "Agent", agentCov)
	if err := writeStatsNotes(output, width, caption, coverage); err != nil {
		return err
	}
	if detail {
		return renderStatsThroughputDetail(output, width, report)
	}
	return nil
}

func renderStatsConsumptionView(output io.Writer, width int, report taskstats.Report, detail bool) error {
	cols := []statsColumn{
		{Header: statsPeriodColumnHeader(report.Group)},
		{Header: "Done", RightAlign: true},
		{Header: "Known tok", RightAlign: true},
		{Header: "Mean tok", RightAlign: true},
		{Header: "Known $", RightAlign: true},
		{Header: "Mean $", RightAlign: true},
	}
	rows := make([][]string, 0, len(report.Periods))
	var partials, tokCov, costCov []string
	anyPartialTotal := false
	var allBases taskstats.CostBases
	for _, p := range report.Periods {
		s := p.Summary
		rows = append(rows, []string{
			p.Period.Key,
			strconv.Itoa(s.Selected),
			formatStatsKnownTokens(s.Tokens),
			formatStatsCompactFloatTokens(s.Tokens.Mean, s.Tokens.Complete > 0),
			formatStatsKnownCostCompact(s.Cost),
			formatStatsCompactCost(s.Cost.MeanMicroUSD, s.Cost.Complete > 0),
		})
		if p.Period.Partial {
			partials = append(partials, p.Period.Key)
		}
		if s.Tokens.TotalPartial || s.Cost.TotalPartial {
			anyPartialTotal = true
		}
		allBases.Merge(s.Cost.Bases)
		if s.Selected > 0 {
			tokCov = appendCoverageNote(tokCov, p.Period.Key, s.Tokens.Complete, s.Tokens.Applicable, s.Tokens.Selected, "with execs")
			costCov = appendCoverageNote(costCov, p.Period.Key, s.Cost.Complete, s.Cost.Applicable, s.Cost.Selected, "with execs")
		}
	}
	if err := renderStatsTable(output, width, cols, rows); err != nil {
		return err
	}
	caption := []string{"Whole tasks. Estimated USD, not invoices."}
	if anyPartialTotal {
		caption = append(caption, "* partial subtotal.")
	}
	if allBases.IsMixed() {
		caption = append(caption, "Cost bases: "+allBases.Label()+".")
	}
	if len(partials) > 0 {
		caption = append(caption, strings.Join(partials, ", ")+" partial.")
	}
	var coverage []string
	coverage = appendGroupedCoverageNotes(coverage, "Tokens", tokCov)
	coverage = appendGroupedCoverageNotes(coverage, "Cost", costCov)
	if err := writeStatsNotes(output, width, caption, coverage); err != nil {
		return err
	}
	if detail {
		return renderStatsConsumptionDetail(output, width, report)
	}
	return nil
}

func renderStatsImplementationView(output io.Writer, width int, report taskstats.Report, detail bool) error {
	cols := []statsColumn{
		{Header: statsPeriodColumnHeader(report.Group)},
		{Header: "Done", RightAlign: true},
		{Header: "Built", RightAlign: true},
		{Header: "Handoff", RightAlign: true},
		{Header: "Working", RightAlign: true},
		{Header: "Fails", RightAlign: true},
		{Header: "Mean build $", RightAlign: true},
	}
	rows := make([][]string, 0, len(report.Periods))
	var partials, handoffCov, workCov, costCov []string
	var allBases taskstats.CostBases
	for _, p := range report.Periods {
		s := p.Summary
		impl := s.Implementation
		rows = append(rows, []string{
			p.Period.Key,
			strconv.Itoa(s.Selected),
			strconv.Itoa(impl.BuiltTasks),
			formatStatsCompactDuration(impl.Handoff.Median, impl.Handoff.Known > 0),
			formatStatsCompactDuration(impl.Role.Working.Median, impl.Role.Working.Known > 0),
			strconv.Itoa(impl.Failures),
			formatStatsCompactCost(impl.Role.Cost.MeanMicroUSD, impl.Role.Cost.Complete > 0),
		})
		if p.Period.Partial {
			partials = append(partials, p.Period.Key)
		}
		allBases.Merge(impl.Role.Cost.Bases)
		if s.Selected > 0 {
			handoffCov = appendCoverageNote(handoffCov, p.Period.Key, impl.Handoff.Known, impl.Handoff.Applicable, impl.Handoff.Selected, "built")
			workCov = appendCoverageNote(workCov, p.Period.Key, impl.Role.Working.Known, impl.Role.Working.Applicable, impl.Role.Working.Selected, "built")
			costCov = appendCoverageNote(costCov, p.Period.Key, impl.Role.Cost.Complete, impl.Role.Cost.Applicable, impl.Role.Cost.Selected, "built")
		}
	}
	if err := renderStatsTable(output, width, cols, rows); err != nil {
		return err
	}
	caption := []string{"Implementation-scoped medians and mean estimated USD."}
	if allBases.IsMixed() {
		caption = append(caption, "Cost bases: "+allBases.Label()+".")
	}
	if len(partials) > 0 {
		caption = append(caption, strings.Join(partials, ", ")+" partial.")
	}
	var coverage []string
	coverage = appendGroupedCoverageNotes(coverage, "Handoff", handoffCov)
	coverage = appendGroupedCoverageNotes(coverage, "Build working", workCov)
	coverage = appendGroupedCoverageNotes(coverage, "Build cost", costCov)
	if err := writeStatsNotes(output, width, caption, coverage); err != nil {
		return err
	}
	if detail {
		return renderStatsImplementationDetail(output, width, report)
	}
	return nil
}

func renderStatsReviewView(output io.Writer, width int, report taskstats.Report, detail bool) error {
	cols := []statsColumn{
		{Header: statsPeriodColumnHeader(report.Group)},
		{Header: "Done", RightAlign: true},
		{Header: "Reviewed", RightAlign: true},
		{Header: "Review", RightAlign: true},
		{Header: "First pass", RightAlign: true},
		{Header: "Repaired", RightAlign: true},
		{Header: "Op fail", RightAlign: true},
	}
	rows := make([][]string, 0, len(report.Periods))
	var partials, revCov []string
	for _, p := range report.Periods {
		s := p.Summary
		rev := s.Review
		rows = append(rows, []string{
			p.Period.Key,
			strconv.Itoa(s.Selected),
			strconv.Itoa(rev.ReviewedTasks),
			formatStatsCompactDuration(rev.ReviewDuration.Median, rev.ReviewDuration.Known > 0),
			formatStatsFraction(rev.FirstPassTasks, rev.ReviewedTasks),
			formatStatsFraction(rev.RepairedTasks, s.Selected),
			strconv.Itoa(rev.OperationalFailures),
		})
		if p.Period.Partial {
			partials = append(partials, p.Period.Key)
		}
		if s.Selected > 0 {
			revCov = appendCoverageNote(revCov, p.Period.Key, rev.ReviewDuration.Known, rev.ReviewDuration.Applicable, rev.ReviewDuration.Selected, "reviewed")
		}
	}
	if err := renderStatsTable(output, width, cols, rows); err != nil {
		return err
	}
	caption := []string{"Review is median interval. First pass of reviewed; repaired of done."}
	if len(partials) > 0 {
		caption = append(caption, strings.Join(partials, ", ")+" partial.")
	}
	var coverage []string
	coverage = appendGroupedCoverageNotes(coverage, "Review", revCov)
	if err := writeStatsNotes(output, width, caption, coverage); err != nil {
		return err
	}
	if detail {
		return renderStatsReviewDetail(output, width, report)
	}
	return nil
}

func renderStatsModelView(output io.Writer, width int, report taskstats.Report, detail bool) error {
	for i, block := range report.ModelPeriods {
		if i > 0 {
			if _, err := io.WriteString(output, "\n"); err != nil {
				return err
			}
		}
		if err := renderStatsModelBlock(output, width, report.View, block); err != nil {
			return err
		}
	}
	caption := []string{"Estimated USD. Observed mix, not controlled benchmarks."}
	if legendText := formatStatsLegend(report.EffortLegend); legendText != "" {
		caption = append(caption, legendText)
	}
	if err := writeWrappedLine(output, width, strings.Join(caption, " ")); err != nil {
		return err
	}
	if detail {
		return renderStatsModelDetail(output, width, report)
	}
	return nil
}

func renderStatsModelBlock(
	output io.Writer,
	width int,
	view taskstats.View,
	block taskstats.ModelPeriodBlock,
) error {
	subtitle := modelBlockSubtitle(view, block)
	if err := writeWrappedLine(output, width, subtitle); err != nil {
		return err
	}
	if block.SelectedTasks == 0 {
		return nil
	}

	cols, rows, coverageNotes := buildModelBlockTable(view, block)
	if err := renderStatsTable(output, width, cols, rows); err != nil {
		return err
	}
	return writeStatsNotes(output, width, coverageNotes, nil)
}

func modelBlockSubtitle(view taskstats.View, block taskstats.ModelPeriodBlock) string {
	unitNote := "whole-task medians and mean usage"
	if view == taskstats.ViewModelPair {
		unitNote = "whole-task medians and mean estimated USD"
	}
	if block.Period.Pooled {
		return "Pooled · " + unitNote
	}
	prefix := block.Period.Key
	if block.Period.Partial {
		prefix += " (partial)"
	}
	if block.SelectedTasks == 0 {
		return prefix + " · 0 completed tasks"
	}
	return prefix + " · " + unitNote
}

func buildModelBlockTable(
	view taskstats.View,
	block taskstats.ModelPeriodBlock,
) ([]statsColumn, [][]string, []string) {
	isPair := view == taskstats.ViewModelPair
	cols := modelTableColumns(view)
	rows := make([][]string, 0, len(block.Groups))
	var flowCov, agentCov, tokCov, costCov []string
	var bases taskstats.CostBases
	for _, g := range block.Groups {
		s := g.Summary
		bases.Merge(s.Cost.Bases)
		key := modelGroupDisplayName(view, g)
		if isPair {
			rows = append(rows, []string{
				g.ImplementerLabel,
				g.ReviewerLabel,
				strconv.Itoa(s.Selected),
				formatStatsCompactDuration(s.Flow.Median, s.Flow.Known > 0),
				formatStatsCompactDuration(s.Agent.Median, s.Agent.Known > 0),
				formatStatsCompactCost(s.Cost.MeanMicroUSD, s.Cost.Complete > 0),
			})
		} else {
			rows = append(rows, []string{
				key,
				strconv.Itoa(s.Selected),
				formatStatsCompactDuration(s.Flow.Median, s.Flow.Known > 0),
				formatStatsCompactDuration(s.Agent.Median, s.Agent.Known > 0),
				formatStatsCompactFloatTokens(s.Tokens.Mean, s.Tokens.Complete > 0),
				formatStatsCompactCost(s.Cost.MeanMicroUSD, s.Cost.Complete > 0),
			})
		}
		flowCov = appendCoverageNote(flowCov, key, s.Flow.Known, s.Flow.Applicable, s.Flow.Selected, "built")
		agentCov = appendCoverageNote(agentCov, key, s.Agent.Known, s.Agent.Applicable, s.Agent.Selected, "with execs")
		if !isPair {
			tokCov = appendCoverageNote(tokCov, key, s.Tokens.Complete, s.Tokens.Applicable, s.Tokens.Selected, "with execs")
		}
		costCov = appendCoverageNote(costCov, key, s.Cost.Complete, s.Cost.Applicable, s.Cost.Selected, "with execs")
	}
	notes := make([]string, 0, 5)
	if bases.IsMixed() {
		notes = append(notes, "Cost bases: "+bases.Label()+".")
	}
	notes = appendGroupedCoverageNotes(notes, "Flow", flowCov)
	notes = appendGroupedCoverageNotes(notes, "Agent", agentCov)
	notes = appendGroupedCoverageNotes(notes, "Tokens", tokCov)
	notes = appendGroupedCoverageNotes(notes, "Cost", costCov)
	return cols, rows, notes
}

func modelTableColumns(view taskstats.View) []statsColumn {
	if view == taskstats.ViewModelPair {
		return []statsColumn{
			{Header: "Implementer", Wrappable: true},
			{Header: "Reviewer", Wrappable: true},
			{Header: "Done", RightAlign: true},
			{Header: "Flow", RightAlign: true},
			{Header: "Agent", RightAlign: true},
			{Header: "Mean $", RightAlign: true},
		}
	}
	labelHeader := "Implementer"
	if view == taskstats.ViewReviewerModel {
		labelHeader = "Reviewer"
	}
	return []statsColumn{
		{Header: labelHeader, Wrappable: true},
		{Header: "Done", RightAlign: true},
		{Header: "Flow", RightAlign: true},
		{Header: "Agent", RightAlign: true},
		{Header: "Mean tok", RightAlign: true},
		{Header: "Mean $", RightAlign: true},
	}
}

func modelGroupDisplayName(view taskstats.View, g taskstats.ModelGroupReport) string {
	switch view {
	case taskstats.ViewImplementationModel:
		return g.ImplementerLabel
	case taskstats.ViewReviewerModel:
		return g.ReviewerLabel
	default:
		return g.ImplementerLabel + " + " + g.ReviewerLabel
	}
}

type statsColumn struct {
	Header     string
	RightAlign bool
	Wrappable  bool
}

func renderStatsTable(output io.Writer, maxWidth int, cols []statsColumn, rows [][]string) error {
	if len(cols) == 0 {
		return nil
	}
	const gap = 2
	widths := make([]int, len(cols))
	for i, col := range cols {
		widths[i] = displayWidth(sanitizeTableCell(col.Header))
	}
	for _, row := range rows {
		for i := range cols {
			if i < len(row) {
				widths[i] = max(widths[i], displayWidth(sanitizeTableCell(row[i])))
			}
		}
	}

	if statsTableTotalWidth(widths, gap) > maxWidth {
		adjusted, ok := fitStatsColumnWidths(cols, widths, maxWidth, gap)
		if !ok {
			return renderStackedStatsRows(output, maxWidth, cols, rows)
		}
		widths = adjusted
	}

	headers := make([]string, len(cols))
	for i, col := range cols {
		headers[i] = col.Header
	}
	if err := renderAlignedStatsRow(output, cols, headers, widths, gap); err != nil {
		return err
	}
	for _, row := range rows {
		if err := renderAlignedStatsRow(output, cols, row, widths, gap); err != nil {
			return err
		}
	}
	return nil
}

func statsTableTotalWidth(widths []int, gap int) int {
	total := gap * max(0, len(widths)-1)
	for _, w := range widths {
		total += w
	}
	return total
}

func fitStatsColumnWidths(cols []statsColumn, natural []int, maxWidth int, gap int) ([]int, bool) {
	const minWrapColWidth = 10
	widths := slices.Clone(natural)
	wrappable := make([]int, 0, 2)
	for i, col := range cols {
		if col.Wrappable {
			wrappable = append(wrappable, i)
		}
	}
	if len(wrappable) == 0 {
		return nil, false
	}
	for statsTableTotalWidth(widths, gap) > maxWidth {
		best := -1
		for _, idx := range wrappable {
			if widths[idx] > minWrapColWidth && (best < 0 || widths[idx] > widths[best]) {
				best = idx
			}
		}
		if best < 0 {
			return nil, false
		}
		widths[best]--
	}
	return widths, true
}

func renderAlignedStatsRow(output io.Writer, cols []statsColumn, row []string, widths []int, gap int) error {
	wrapped, height := wrapStatsRowCells(cols, row, widths)
	for lineIdx := range height {
		line := formatAlignedStatsLine(cols, wrapped, widths, gap, lineIdx)
		if _, err := io.WriteString(output, line); err != nil {
			return err
		}
	}
	return nil
}

func wrapStatsRowCells(cols []statsColumn, row []string, widths []int) ([][]string, int) {
	wrapped := make([][]string, len(cols))
	height := 1
	for i, col := range cols {
		cell := ""
		if i < len(row) {
			cell = sanitizeTableCell(row[i])
		}
		if col.Wrappable && displayWidth(cell) > widths[i] {
			wrapped[i] = wrapStatsCell(cell, widths[i])
		} else {
			wrapped[i] = []string{cell}
		}
		height = max(height, len(wrapped[i]))
	}
	return wrapped, height
}

func formatAlignedStatsLine(cols []statsColumn, wrapped [][]string, widths []int, gap int, lineIdx int) string {
	lastNonEmpty := lastNonEmptyWrappedColumn(wrapped, lineIdx)
	var line strings.Builder
	for i := 0; i <= lastNonEmpty; i++ {
		cell := wrappedCellAt(wrapped, i, lineIdx)
		pad := max(0, widths[i]-displayWidth(cell))
		if cols[i].RightAlign {
			line.WriteString(strings.Repeat(" ", pad))
			line.WriteString(cell)
		} else {
			line.WriteString(cell)
			if i < lastNonEmpty {
				line.WriteString(strings.Repeat(" ", pad))
			}
		}
		if i < lastNonEmpty {
			line.WriteString(strings.Repeat(" ", gap))
		}
	}
	line.WriteByte('\n')
	return line.String()
}

func lastNonEmptyWrappedColumn(wrapped [][]string, lineIdx int) int {
	last := len(wrapped) - 1
	for last > 0 && wrappedCellAt(wrapped, last, lineIdx) == "" {
		last--
	}
	return last
}

func wrappedCellAt(wrapped [][]string, col int, lineIdx int) string {
	if lineIdx < len(wrapped[col]) {
		return wrapped[col][lineIdx]
	}
	return ""
}

func renderStackedStatsRows(output io.Writer, maxWidth int, cols []statsColumn, rows [][]string) error {
	keyCols := 1
	if len(cols) >= 2 && cols[0].Wrappable && cols[1].Wrappable {
		keyCols = 2
	}
	for rowIdx, row := range rows {
		if rowIdx > 0 {
			if _, err := io.WriteString(output, "\n"); err != nil {
				return err
			}
		}
		title := sanitizeTableCell(row[0])
		if keyCols == 2 && len(row) > 1 {
			title = sanitizeTableCell(row[0]) + " + " + sanitizeTableCell(row[1])
		}
		if err := writeWrappedLine(output, maxWidth, title); err != nil {
			return err
		}
		for i := keyCols; i < len(cols) && i < len(row); i++ {
			if err := writeWrappedLine(output, maxWidth, fmt.Sprintf("  %s: %s", cols[i].Header, sanitizeTableCell(row[i]))); err != nil {
				return err
			}
		}
	}
	return nil
}

func wrapStatsCell(value string, width int) []string {
	if width <= 0 || displayWidth(value) <= width {
		return []string{value}
	}
	var lines []string
	remaining := value
	for remaining != "" {
		if displayWidth(remaining) <= width {
			lines = append(lines, remaining)
			break
		}
		prefix := runewidth.Truncate(remaining, width, "")
		if prefix == "" {
			// Single wide rune wider than width; emit one rune to guarantee progress.
			runes := []rune(remaining)
			lines = append(lines, string(runes[0]))
			remaining = string(runes[1:])
			continue
		}
		lines = append(lines, prefix)
		remaining = remaining[len(prefix):]
	}
	return lines
}

func writeStatsNotes(output io.Writer, width int, firstLine []string, secondLine []string) error {
	if len(firstLine) > 0 {
		if err := writeWrappedLine(output, width, strings.Join(firstLine, " ")); err != nil {
			return err
		}
	}
	if len(secondLine) > 0 {
		if err := writeWrappedLine(output, width, strings.Join(secondLine, " ")); err != nil {
			return err
		}
	}
	return nil
}

func writeWrappedLine(output io.Writer, width int, text string) error {
	lines := wrapRepoConfigText(text, max(width, 20))
	_, err := io.WriteString(output, strings.Join(lines, "\n")+"\n")
	return err
}

func writeWrappedIndentedLine(output io.Writer, width int, indent string, text string) error {
	avail := max(width-displayWidth(indent), 18)
	lines := wrapRepoConfigText(text, avail)
	for i, line := range lines {
		lines[i] = indent + line
	}
	_, err := io.WriteString(output, strings.Join(lines, "\n")+"\n")
	return err
}

func formatStatsCompactDuration(d time.Duration, ok bool) string {
	if !ok {
		return "-"
	}
	if d <= 0 {
		return "0s"
	}
	if d < time.Second {
		return "<1s"
	}
	if d < time.Minute {
		secs := int(math.Round(d.Seconds()))
		if secs >= 60 {
			return "1m"
		}
		return fmt.Sprintf("%ds", secs)
	}
	if d < 10*time.Minute {
		rounded := d.Round(time.Second)
		mins := int(rounded / time.Minute)
		secs := int((rounded % time.Minute) / time.Second)
		if secs == 0 {
			return fmt.Sprintf("%dm", mins)
		}
		return fmt.Sprintf("%dm%ds", mins, secs)
	}
	if d < time.Hour {
		mins := int(math.Round(d.Minutes()))
		if mins >= 60 {
			return "1h"
		}
		return fmt.Sprintf("%dm", mins)
	}
	if d < 48*time.Hour {
		totalMins := int(math.Round(d.Minutes()))
		hours := totalMins / 60
		mins := totalMins % 60
		if mins == 0 {
			return fmt.Sprintf("%dh", hours)
		}
		return fmt.Sprintf("%dh%dm", hours, mins)
	}
	totalHours := int(math.Round(d.Hours()))
	days := totalHours / 24
	hours := totalHours % 24
	if hours == 0 {
		return fmt.Sprintf("%dd", days)
	}
	return fmt.Sprintf("%dd%dh", days, hours)
}

func formatStatsCompactFloatTokens(value float64, ok bool) string {
	if !ok {
		return "-"
	}
	if value <= 0 {
		return "0"
	}
	if value < 1 {
		return "<1"
	}
	return formatStatsDecimalTokens(value)
}

func formatStatsCompactIntTokens(value int64, ok bool) string {
	if !ok {
		return "-"
	}
	if value <= 0 {
		return "0"
	}
	return formatStatsDecimalTokens(float64(value))
}

func formatStatsDecimalTokens(value float64) string {
	units := []struct {
		scale float64
		unit  string
	}{
		{1e9, "B"},
		{1e6, "M"},
		{1e3, "k"},
	}
	for _, u := range units {
		if value >= u.scale {
			scaled := value / u.scale
			if scaled >= 100 {
				return fmt.Sprintf("%.0f%s", math.Round(scaled), u.unit)
			}
			rounded := math.Round(scaled*10) / 10
			if rounded == math.Trunc(rounded) {
				return fmt.Sprintf("%.0f%s", rounded, u.unit)
			}
			return fmt.Sprintf("%.1f%s", rounded, u.unit)
		}
	}
	return strconv.FormatInt(int64(math.Round(value)), 10)
}

func formatStatsKnownTokens(summary taskstats.TokenSummary) string {
	if !summary.HasTotal {
		return "-"
	}
	text := formatStatsCompactIntTokens(summary.KnownTotal, true)
	if summary.TotalPartial {
		return text + "*"
	}
	return text
}

func formatStatsCompactCost(microUSD float64, ok bool) string {
	if !ok {
		return "-"
	}
	if microUSD <= 0 {
		return "$0.00"
	}
	if microUSD < 10_000 {
		return "<$0.01"
	}
	cents := math.Round(microUSD / 10_000)
	return fmt.Sprintf("$%.2f", cents/100)
}

func formatStatsDetailCost(microUSD float64, ok bool) string {
	if !ok {
		return "-"
	}
	if microUSD <= 0 {
		return "$0.00"
	}
	roundedMicro := int64(math.Round(microUSD))
	if roundedMicro == 0 {
		return "<$0.000001"
	}
	if roundedMicro%10_000 == 0 {
		return fmt.Sprintf("$%.2f", float64(roundedMicro)/1_000_000)
	}
	return agent.FormatUsageCostUSD(roundedMicro)
}

func formatStatsKnownCostCompact(summary taskstats.CostSummary) string {
	if !summary.HasTotal {
		return "-"
	}
	text := formatStatsCompactCost(float64(summary.KnownTotalMicroUSD), true)
	if summary.TotalPartial {
		return text + "*"
	}
	return text
}

func formatStatsFraction(numerator int, denominator int) string {
	if denominator <= 0 {
		return "-"
	}
	return fmt.Sprintf("%d/%d", numerator, denominator)
}

func formatStatsFloat(value float64) string {
	rounded := math.Round(value*10) / 10
	if rounded == math.Trunc(rounded) {
		return fmt.Sprintf("%.0f", rounded)
	}
	return fmt.Sprintf("%.1f", rounded)
}

func appendCoverageNote(items []string, key string, known int, applicable int, selected int, applicableLabel string) []string {
	if selected == 0 || known == selected {
		return items
	}
	entry := fmt.Sprintf("%s %d/%d", key, known, selected)
	if applicable < selected && applicableLabel != "" {
		entry += fmt.Sprintf(" (%d %s)", applicable, applicableLabel)
	}
	return append(items, entry)
}

func appendGroupedCoverageNotes(notes []string, metric string, items []string) []string {
	if len(items) == 0 {
		return notes
	}
	return append(notes, metric+": "+strings.Join(items, ", ")+".")
}

func formatStatsLegend(entries []taskstats.LegendEntry) string {
	if len(entries) == 0 {
		return ""
	}
	parts := make([]string, 0, len(entries))
	for _, entry := range entries {
		parts = append(parts, entry.Suffix+" "+entry.Description)
	}
	return strings.Join(parts, ", ") + "."
}
