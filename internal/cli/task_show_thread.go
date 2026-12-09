package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/spf13/cobra"
)

func newTaskShowThreadCommand(opts *rootOptions) *cobra.Command {
	var jsonOutput bool
	var workflowNumber int
	cmd := &cobra.Command{Use: "thread <task-id> [thread-id]", Short: "List or read local review threads", Args: cobra.RangeArgs(1, 2), RunE: func(cmd *cobra.Command, args []string) error {
		deps, err := opts.invocation(cmd)
		if err != nil {
			return err
		}
		const operation = "task show thread"
		resolved, err := resolveTaskContextWithScope(cmd, deps, operation, args[0], false)
		if err != nil {
			return err
		}
		snapshot, err := loadTaskShowState(cmd.Context(), deps, operation, resolved.Resolved.Source.Repository.ID, resolved.Task)
		if err != nil {
			return err
		}
		idx := len(snapshot.Work.Workflows) - 1
		if cmd.Flags().Changed("workflow") {
			if workflowNumber < 1 || workflowNumber > len(snapshot.Work.Workflows) {
				return fmt.Errorf("unknown workflow %d", workflowNumber)
			}
			idx = workflowNumber - 1
		}
		var workflow work.Workflow
		if idx >= 0 {
			workflow = snapshot.Work.Workflows[idx]
		}
		if len(args) == 1 {
			return renderThreadList(cmd.OutOrStdout(), &workflow, jsonOutput)
		}
		index, err := workflow.ThreadIndex(args[1])
		if err != nil {
			return err
		}
		return renderThreadDetail(cmd.OutOrStdout(), taskstate.ReadThread(&workflow, index), jsonOutput)
	}}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	cmd.Flags().IntVar(&workflowNumber, "workflow", 0, "select a workflow by its one-based number (default: current)")
	return cmd
}

func renderThreadList(out io.Writer, workflow *work.Workflow, jsonOutput bool) error {
	list := make([]taskstate.ThreadSummary, len(workflow.Threads))
	for i := range list {
		list[i] = taskstate.SummarizeThread(workflow, i)
	}
	if jsonOutput {
		return json.NewEncoder(out).Encode(list)
	}
	if len(list) == 0 {
		_, err := fmt.Fprintln(out, "No review threads.")
		return err
	}
	for _, t := range list {
		if _, err := fmt.Fprintf(out, "%s [%s] %s\n", t.ID, t.Status, threadDisplayText(t.Preview)); err != nil {
			return err
		}
	}
	return nil
}

func renderThreadDetail(out io.Writer, t taskstate.ThreadView, jsonOutput bool) error {
	if jsonOutput {
		return json.NewEncoder(out).Encode(t)
	}
	if _, err := fmt.Fprintf(out, "%s [%s] — opened by %s at %s\n", t.ID, t.Status, threadDetailAuthor(t.OpenedBy), t.Revision); err != nil {
		return err
	}
	for _, c := range t.Comments {
		if _, err := fmt.Fprintf(out, "\n%s\n%s\n", threadDetailAuthor(c.Author), threadDisplayText(c.Body)); err != nil {
			return err
		}
	}
	return nil
}

func threadDisplayText(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, ansi.Strip(text))
}

func threadDetailAuthor(author taskstate.ThreadAuthor) string {
	label := fmt.Sprintf("%s · pass %d", author.Role, author.Pass)
	if author.StepOccurrence != 0 {
		return fmt.Sprintf("%s · %s/%s (step %d)", label, author.Pipeline, author.Step, author.StepOccurrence)
	}
	return fmt.Sprintf("%s · implementation attempt %d", label, author.ImplementationAttempt)
}
