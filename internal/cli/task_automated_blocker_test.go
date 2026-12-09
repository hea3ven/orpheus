//nolint:testpackage // Exercises unexported automated-blocker presentation helpers.
package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
)

func TestPromptAutomatedBlockerUsesAuthoritativeNumber(t *testing.T) {
	var output bytes.Buffer
	command := &cobra.Command{}
	command.SetErr(&output)

	decisions, err := promptAutomatedBlockerDecisions(command, newPromptInput(strings.NewReader("p\n"), TerminalCapabilities{}), review.AutomatedBlockerReview{
		Step: review.Step{Name: "unit"},
		Blockers: []review.AutomatedBlocker{{
			Index:   4,
			Number:  1,
			Finding: taskstate.ReviewFinding{Title: "failed check", Description: "the check failed"},
		}},
	})
	if err != nil {
		t.Fatalf("promptAutomatedBlockerDecisions() error = %v", err)
	}
	if len(decisions) != 1 || decisions[0].FindingIndex != 4 || decisions[0].Action != review.AutomatedBlockerActionPause {
		t.Fatalf("decisions = %#v, want pause for persisted finding 4", decisions)
	}
	for _, want := range []string{"Finding 1:", "Decision for finding 1"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("prompt output = %q, want %q", output.String(), want)
		}
	}
	if strings.Contains(output.String(), "finding 5") {
		t.Errorf("prompt output = %q, must not use persisted finding index", output.String())
	}
}
