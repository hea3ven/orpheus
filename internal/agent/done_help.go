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
	appendAgentDoneAttemptRules(&builder)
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

func appendAgentDoneFields(builder *strings.Builder) {
	builder.WriteString("- Use `--commit-body` or `--commit-body-file` for the mandatory local commit body describing this effort.\n")
	builder.WriteString("- Maintain one cumulative PR description, not a separate description for each repair. Supply it initially; omit publication fields on repairs unless updating them. Prefer `--pr-description-file` for Markdown; `--pr-description` is only for a safely quoted inline value.\n")
	builder.WriteString("- The first handoff seeds workflow publication subject/body from the local message unless overridden. Use `--publication-commit-subject`, `--publication-commit-body` or `--publication-commit-body-file`, and `--pr-description` or `--pr-description-file` to replace only supplied publication fields before operator proceed. Both local and publication commit bodies are mandatory.\n")
	builder.WriteString("- Publication fields become read-only at the first explicit operator proceed, not review approval; retries do not unlock them. Later local handoffs may still describe local work without publication updates.\n")
	builder.WriteString("- The public squash message uses only publication subject/body. The PR title derives from the publication subject via title policy; the PR uses the cumulative description and optional generated review-process section. Technical explanations are reviewer-facing, not public commit content.\n")
	builder.WriteString("- Use exactly one technical explanation source. Prefer `--technical-explanation-file` for Markdown; `--technical-explanation` is only for a safely quoted inline value. Explain implementation rationale and notable code changes without replacing the PR description.\n")
}

func appendAgentDoneAttemptRules(builder *strings.Builder) {
	builder.WriteString("- `orpheus agent done` is a one-time completion handoff for this Orpheus run attempt")
	builder.WriteString(", not once per reusable harness session: call it exactly once after ")
	builder.WriteString("finishing the current attempt's work, whether this harness session is fresh or resumed.\n")
	builder.WriteString("- A successful `orpheus agent done` visible in resumed session history belongs to an earlier ")
	builder.WriteString("Orpheus run attempt and does not satisfy the current attempt.\n")
	builder.WriteString("- After this attempt successfully records completion, do not run `orpheus agent done` again ")
	builder.WriteString("even if this interactive session continues; repeated same-attempt calls are no-ops and the ")
	builder.WriteString("first handoff remains authoritative.\n")
}

func appendCompletionTextTransportGuidance(builder *strings.Builder) {
	builder.WriteString("\nSafe reporting text:\n")
	builder.WriteString("- Keep reporting files in a private temporary directory outside the task checkout so they are not captured as task changes.\n")
	builder.WriteString("- Never place generated prose inside a double-quoted shell argument. JSON string escaping is not Bash quoting; apply shell quoting when running a shell command.\n")
	builder.WriteString("- In Bash, double quotes still expand backticks and `$()` command substitutions (and `$variable` expansions), so generated Markdown can execute commands or be changed before Orpheus receives it.\n")
	builder.WriteString("- Prefer the existing file flags for multiline or Markdown content. Do not place arbitrary raw text in a fixed-delimiter heredoc: a line equal to its delimiter ends it. Instead, base64-encode generated file contents and decode each payload from a single-quoted shell literal; standard base64 data contains no apostrophes.\n")
	builder.WriteString("- For unavoidable inline plain-text fields, use a single-quoted shell literal. To embed an apostrophe, close the quote, write `\\'`, and reopen it: `'O'\\''Brien'`.\n")
	builder.WriteString("\nExample:\n```bash\n")
	builder.WriteString("report_dir=$(mktemp -d /tmp/orpheus-completion.XXXXXX)\n")
	appendBase64ReportFile(builder, "$report_dir/pr-description.md", "IyMgUHJlc2VydmUgbGl0ZXJhbCBNYXJrZG93bgoKS2VlcCBgYmFja3RpY2tzYCwgJChjb21tYW5kcyksIGEgc3RhbmRhbG9uZSBkZWxpbWl0ZXI6CkVPRgphbmQgTydCcmllbiBhcyB3cml0dGVuLgo=")
	appendBase64ReportFile(builder, "$report_dir/technical-explanation.md", "VGhlIGZpbGUgdHJhbnNwb3J0IHByZXNlcnZlcyBnZW5lcmF0ZWQgTWFya2Rvd24gdmVyYmF0aW0uCg==")
	builder.WriteString("orpheus agent done \\\n")
	builder.WriteString("  --commit-subject 'fix: preserve O'\\''Brien reporting' \\\n")
	builder.WriteString("  --commit-body 'Preserve O'\\''Brien reporting text.' \\\n")
	builder.WriteString("  --pr-description-file \"$report_dir/pr-description.md\" \\\n")
	builder.WriteString("  --technical-explanation-file \"$report_dir/technical-explanation.md\"\n")
	builder.WriteString("```\n")
	builder.WriteString("- Verify every reporting command succeeded before exiting or retrying it. If its result is ambiguous, inspect recorded state; do not blindly retry a command that may already have recorded completion.\n")
}

func appendBase64ReportFile(builder *strings.Builder, path string, payload string) {
	builder.WriteString("printf '%s' '")
	builder.WriteString(payload)
	builder.WriteString("' | base64 --decode >\"")
	builder.WriteString(path)
	builder.WriteString("\"\n")
}
