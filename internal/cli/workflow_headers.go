package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/mattn/go-runewidth"
	"github.com/spf13/cobra"
)

// workflowHeaders renders a workflow inspection snapshot for `task show workflow`.
type workflowHeaders struct {
	output   io.Writer
	terminal TerminalCapabilities
	style    manualReviewStyle
}

type workflowHeaderField struct{ label, value string }

func newWorkflowHeaders(command *cobra.Command, terminal TerminalCapabilities, noColor bool) *workflowHeaders {
	return &workflowHeaders{
		output:   command.OutOrStdout(),
		terminal: terminal.withDefaults(),
		style:    newManualReviewStyle(command, terminal, noColor),
	}
}

func (h *workflowHeaders) Render(v workflow.View) error {
	fields := workflowHeaderFields(v)
	phase := strings.ToUpper(strings.ReplaceAll(string(v.Phase), "_", " "))
	if v.PhaseAttempt > 1 {
		phase += fmt.Sprintf(" | attempt %d", v.PhaseAttempt)
	}
	if err := h.phase(phase, fields); err != nil {
		return err
	}
	if v.Step == nil {
		return nil
	}
	heading := fmt.Sprintf("STEP: %s (%s)", v.Step.Name, v.Step.Kind)
	if v.Step.Attempt > 1 {
		heading += fmt.Sprintf(" | attempt %d", v.Step.Attempt)
	}
	if h.style.enabled {
		heading = "◇ " + strings.Replace(heading, "STEP:", "STEP ·", 1)
	} else {
		heading = "-- " + heading + " --"
	}
	for _, line := range wrapWorkflowValue(heading, h.width()) {
		if _, err := fmt.Fprintln(h.output, h.style.blue(line)); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintln(h.output)
	return err
}

func (h *workflowHeaders) phase(phase string, fields []workflowHeaderField) error {
	heading := "== " + phase + " =="
	if h.style.enabled {
		heading = "◆ " + phase
	}
	if _, err := fmt.Fprintln(h.output); err != nil {
		return err
	}
	for _, line := range wrapWorkflowValue(heading, h.width()) {
		if _, err := fmt.Fprintln(h.output, h.style.blue(h.style.bold(line))); err != nil {
			return err
		}
	}
	for _, field := range fields {
		if err := h.field(field); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintln(h.output)
	return err
}

func workflowHeaderFields(v workflow.View) []workflowHeaderField {
	fields := []workflowHeaderField{{"TASK", v.TaskID + " - " + v.Title}}
	add := func(label, value string) {
		if value != "" {
			fields = append(fields, workflowHeaderField{label, value})
		}
	}
	if v.WorkflowCount > 1 {
		add("WORKFLOW", fmt.Sprint(v.Workflow))
	}
	switch v.Phase {
	case workflow.PhasePreparation:
		if v.Context != nil {
			add("WORKDIR", v.Context.Directory)
			add("BRANCH", v.Context.TaskBranch)
			add("BASELINE", v.Context.Baseline.Commit)
		}
	case workflow.PhaseImplementation:
		if v.Execution != nil {
			add("AGENT", v.Execution.Profile+" (implementer)")
		}
		if v.Start != nil {
			add("START", workflowRevisionLabel(v.Start))
		} else if v.Context != nil {
			add("START", v.Context.Baseline.Commit)
		}
		if len(v.Findings) > 0 {
			labels := make([]string, 0, len(v.Findings))
			for _, ref := range v.Findings {
				labels = append(labels, fmt.Sprintf("phase %d / step %d / finding %d", ref.Phase+1, ref.Step+1, ref.Finding+1))
			}
			add("FINDINGS", strings.Join(labels, ", "))
		}
		add("REVISION", workflowRevisionLabel(v.Revision))
	case workflow.PhaseReview:
		add("REVISION", workflowRevisionLabel(v.Revision))
		if v.Scope != nil {
			add("SCOPE", "Full task | "+v.Scope.Baseline+" -> "+v.Scope.Head)
		}
		if v.Execution != nil {
			add("AGENT", v.Execution.Profile+" (reviewer)")
		}
		if v.Published != nil {
			add("REVIEWED", workflowRevisionLabel(v.Published.Revision))
			add("PUBLISHED", v.Published.Input.Commit+" | public commit "+v.Published.PublicCommit)
			add("PR", v.Published.PRURL)
		}
	case workflow.PhasePublication, workflow.PhaseExternalReview, workflow.PhaseFinalization:
		fields = append(fields, publicationHeaderFields(v)...)
	}
	return fields
}

func publicationHeaderFields(v workflow.View) []workflowHeaderField {
	p := v.Publication
	if p == nil {
		return nil
	}
	destination := p.Destination.Branch
	if p.Destination.Remote != "" {
		destination = p.Destination.Remote + "/" + destination
	}
	if p.Destination.Commit != "" {
		destination += " at " + p.Destination.Commit
	}
	switch v.Phase {
	case workflow.PhasePublication:
		fields := []workflowHeaderField{{"REVIEWED", workflowRevisionLabel(v.Revision)}, {"REVIEW", fmt.Sprintf("Attempt %d %s | phase %d", p.ReviewAttempt, p.ReviewOutcome, p.Review.Phase)}, {"INPUT", fmt.Sprintf("%s | tree %s | %s", p.Input.Code.Commit, p.Input.Code.Tree, p.Input.Provenance)}, {"RELATIONSHIP", p.Comparison.Relationship}, {"REVIEW DEST", fmt.Sprintf("%s/%s at %s", p.ReviewedDestination.Remote, p.ReviewedDestination.Branch, p.ReviewedDestination.Commit)}, {"PUBLICATION", fmt.Sprintf("phase %d | %s", p.Phase.Phase, p.Operation)}, {"FLOW", p.Flow}, {"DESTINATION", destination}, {"PR", p.PRURL}, {"PUBLIC COMMIT", p.PublicCommit}, {"EFFECTS", strings.Join(p.Effects, "; ")}}
		if p.Flow == "pull-request" {
			mode := "ready for review"
			if p.PRDraft {
				mode = "draft"
			}
			fields = append(fields, workflowHeaderField{"PR MODE", mode})
		}
		return fields
	case workflow.PhaseExternalReview:
		return []workflowHeaderField{{"PR", p.PRURL + " | " + p.PRState}, {"REVIEWED", workflowRevisionLabel(v.Revision)}, {"INPUT", p.Input.Code.Commit + " | tree " + p.Input.Code.Tree}, {"PUBLISHED", p.PublicCommit + " | tree " + p.PublicTree}, {"DESTINATION", destination}}
	case workflow.PhaseFinalization:
		observed := "Verified destination delivery"
		if p.PROutcome != nil {
			observed = p.PRURL + " | " + p.PRState
		}
		fields := []workflowHeaderField{{"REVIEWED", workflowRevisionLabel(v.Revision)}, {"INPUT", p.Input.Code.Commit + " | tree " + p.Input.Code.Tree}, {"DELIVERY", observed}}
		if p.Delivered != nil {
			fields = append(fields, workflowHeaderField{"DELIVERED", p.Delivered.Commit + " | tree " + p.Delivered.Tree})
		}
		if v.Closure != nil {
			fields = append(fields, workflowHeaderField{"CLOSURE", v.Closure.Reason})
		}
		return fields
	}
	return nil
}

func workflowRevisionLabel(v *workflow.RevisionView) string {
	if v == nil {
		return ""
	}
	return fmt.Sprintf("R%d | %s", v.Number, v.Code.Commit)
}

func (h *workflowHeaders) width() int { width, _ := h.terminal.OutputWidth(h.output); return width }

func (h *workflowHeaders) field(field workflowHeaderField) error {
	const indent = 13
	width := h.width()
	prefix := fmt.Sprintf("%-*s", indent, field.label)
	padding := strings.Repeat(" ", indent)
	valueWidth := width - indent
	if width > 0 && valueWidth < 8 {
		if _, err := fmt.Fprintln(h.output, h.style.blue(field.label)); err != nil {
			return err
		}
		prefix = "  "
		padding = prefix
		valueWidth = width - 2
	}
	if width <= 0 {
		valueWidth = 0
	}
	for i, line := range wrapWorkflowValue(field.value, valueWidth) {
		label := padding
		if i == 0 {
			label = h.style.blue(prefix)
		}
		if field.label == "TASK" {
			line = h.style.bold(line)
		}
		if field.label == "CONSENT" && strings.HasPrefix(field.value, "Awaiting") {
			line = h.style.amber(line)
		}
		if _, err := fmt.Fprintln(h.output, label+line); err != nil {
			return err
		}
	}
	return nil
}

// wrapWorkflowValue preserves complete identifiers, including long paths and
// wide/combining characters, without truncating at a byte or terminal cell.
func wrapWorkflowValue(value string, width int) []string {
	var lines []string
	for _, paragraph := range strings.Split(value, "\n") {
		paragraph = expandTailTabs(sanitizeTailText(paragraph))
		if width <= 0 {
			lines = append(lines, paragraph)
			continue
		}
		var line strings.Builder
		cells := 0
		for _, r := range paragraph {
			size := runewidth.RuneWidth(r)
			if cells+size > width && line.Len() > 0 {
				lines = append(lines, line.String())
				line.Reset()
				cells = 0
			}
			line.WriteRune(r)
			cells += size
		}
		lines = append(lines, line.String())
	}
	return lines
}
