package agent

import "strings"

// AgentDoneHelp describes the reporting protocol without requiring an active execution.
func AgentDoneHelp() string {
	var builder strings.Builder
	builder.WriteString(`Record this effort's local commit subject/body and reviewer-facing technical explanation.
This records neither an exit nor approval. Orpheus captures local work only after the
agent exits successfully. Leave changes uncommitted; the operator advances the workflow.

Reporting fields:
- Supply a local commit subject and body and a technical explanation. Follow the
  effective subject instructions from orpheus repo config get <repo> summary-guidance --json.
- The first handoff requires a cumulative PR description; it seeds the publication
  subject and body from the local message unless explicitly overridden.
- For each body or description, use either its inline flag or its file flag, not both.
`)
	appendAgentDoneFields(&builder)
	builder.WriteString("\nHandoff for the current attempt:\n")
	appendAgentDoneAttemptRules(&builder, "")
	appendCompletionTextTransportGuidance(&builder)
	builder.WriteString(`
Later handoff without publication updates:
Create a private temporary directory outside the checkout:

  report_dir=$(mktemp -d /tmp/orpheus-completion.XXXXXX)

If that succeeds, write this effort's body and explanation to the paths below, then run:

  orpheus agent done --commit-subject 'fix: preserve review decisions' \
    --commit-body-file "$report_dir/commit-body.md" \
    --technical-explanation-file "$report_dir/technical-explanation.md"
`)
	return strings.TrimSpace(builder.String())
}
