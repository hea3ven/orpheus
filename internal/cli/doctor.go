package cli

import (
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/doctor"
	"github.com/spf13/cobra"
)

func newDoctorCommand(opts *rootOptions) *cobra.Command {
	var fix, recalculateUsage bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Run local Orpheus diagnostics across registered repositories",
		Long: "Run local Orpheus diagnostics across registered repositories.\n\n" +
			"By default doctor reports diagnostics and proposed repairs without " +
			"mutating local state. Use --fix to persist repairs that Orpheus can " +
			"make safely. Use --recalculate-usage to check only agent usage and " +
			"costs, including previously captured measurements.",
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, args []string) error {
			return runDoctor(command, opts, fix, recalculateUsage)
		},
	}
	cmd.Flags().BoolVar(&fix, "fix", false, "persist safe high-confidence repairs")
	cmd.Flags().BoolVar(&recalculateUsage, "recalculate-usage", false, "recalculate agent usage and costs from session logs (use --fix to persist)")
	return cmd
}

func runDoctor(command *cobra.Command, opts *rootOptions, fix, recalculateUsage bool) error {
	logger := opts.log().With(
		slog.String("component", "cli"),
		slog.String("operation", "doctor"),
	)
	logger.DebugContext(command.Context(), "loading registered repos for doctor")

	deps, err := opts.invocation(command)
	if err != nil {
		return err
	}
	reg, err := deps.registryStore.Load()
	if err != nil {
		return err
	}
	sources, err := deps.registryStore.TaskRepositorySources(reg)
	if err != nil {
		return err
	}

	result, err := doctor.Run(command.Context(), doctor.Options{
		Logger:           deps.logger,
		Effects:          deps.adapters.DoctorEffects,
		CleanupGit:       deps.adapters.CleanupGit,
		Probe:            deps.adapters.ProcessProbe,
		Paths:            deps.paths,
		Registry:         reg,
		Sources:          sources,
		BackendFactory:   deps.adapters.TaskBackendFactory,
		Fix:              fix,
		RecalculateUsage: recalculateUsage,
		Env:              deps.usageCaptureEnvironment(),
	})
	if err != nil {
		return err
	}
	return renderDoctorResult(command.OutOrStdout(), result, recalculateUsage)
}

func renderDoctorResult(output io.Writer, result doctor.Result, usageOnly bool) error {
	var sections []func(io.Writer, doctor.Result) error
	if !usageOnly {
		sections = append(sections,
			renderImplementationRunRecovery,
			renderReviewerRecovery,
			renderSyncConflictRecovery,
			renderClosedTaskWorktreeCleanup,
		)
	}
	sections = append(sections, renderAgentUsageTelemetry, renderDoctorSummary)
	for _, renderSection := range sections {
		if err := renderSection(output, result); err != nil {
			return err
		}
	}
	return nil
}

func renderImplementationRunRecovery(output io.Writer, result doctor.Result) error {
	return renderDoctorRowsSection(
		output,
		"Implementation run recovery",
		"No running implementation runs found.",
		[]string{"REPO", "TASK", "ATTEMPT", "OUTCOME", "REASON"},
		implementationRunRows(result.ImplementationRows),
	)
}

func renderReviewerRecovery(output io.Writer, result doctor.Result) error {
	return renderDoctorRowsSection(
		output,
		"\nReviewer recovery",
		"No running reviewer executions found.",
		[]string{"REPO", "TASK", "ATTEMPT", "STEP", "OUTCOME", "REASON"},
		reviewRows(result.ReviewRows),
	)
}

func renderSyncConflictRecovery(output io.Writer, result doctor.Result) error {
	return renderDoctorRowsSection(
		output,
		"\nSync conflict recovery",
		"No active sync conflict operations found.",
		[]string{"REPO", "TASK", "OUTCOME", "REASON"},
		syncConflictRows(result.SyncConflictRows),
	)
}

func renderClosedTaskWorktreeCleanup(output io.Writer, result doctor.Result) error {
	return renderDoctorRowsSection(
		output,
		"\nClosed-task worktree cleanup",
		"No lingering closed-task worktrees found.",
		[]string{"REPO", "TASK", "OUTCOME", "WORKTREE", "ACTION"},
		worktreeCleanupRows(result.WorktreeRows),
	)
}

func renderAgentUsageTelemetry(output io.Writer, result doctor.Result) error {
	return renderDoctorRowsSection(
		output,
		"\nAgent usage telemetry",
		"No supported agent usage telemetry issues found.",
		[]string{
			"REPO",
			"TASK",
			"TYPE",
			"ATTEMPT",
			"STEP",
			"GAP",
			"OUTCOME",
			"REASON",
			"CANDIDATES",
			"CANDIDATE_DETAILS",
			"WORKING", "AGENT", "TOOL",
			"SESSION",
			"MODEL",
			"TOTAL_TOKENS",
			"ESTIMATED_COST",
			"LOG",
		},
		doctorRows(result.Rows),
	)
}

func renderDoctorRowsSection(output io.Writer, heading, emptyMessage string, headers []string, rows [][]string) error {
	if _, err := fmt.Fprintln(output, heading); err != nil {
		return err
	}
	if len(rows) == 0 {
		_, err := fmt.Fprintln(output, emptyMessage)
		return err
	}
	return renderTable(output, headers, rows)
}

func renderDoctorSummary(output io.Writer, result doctor.Result) error {
	if _, err := fmt.Fprintln(output, "\nSummary"); err != nil {
		return err
	}
	return renderTable(
		output,
		[]string{"CHECKED", "RECOVERABLE", "RECOVERED", "UNRESOLVED_UNKNOWNS", "AMBIGUOUS"},
		[][]string{{
			strconv.Itoa(result.Summary.Checked),
			strconv.Itoa(result.Summary.Recoverable),
			strconv.Itoa(result.Summary.Recovered),
			strconv.Itoa(result.Summary.UnresolvedUnknowns),
			strconv.Itoa(result.Summary.Ambiguous),
		}},
	)
}

func implementationRunRows(rows []doctor.ImplementationRunRow) [][]string {
	rendered := make([][]string, 0, len(rows))
	for _, row := range rows {
		rendered = append(rendered, []string{
			formatTaskStatsField(row.RepoID),
			formatTaskStatsField(row.TaskID),
			formatDoctorAttempt(row.Attempt),
			formatTaskStatsField(row.Outcome),
			formatTaskStatsField(row.Reason),
		})
	}
	return rendered
}

func syncConflictRows(rows []doctor.SyncConflictRow) [][]string {
	rendered := make([][]string, 0, len(rows))
	for _, row := range rows {
		rendered = append(rendered, []string{formatTaskStatsField(row.RepoID), formatTaskStatsField(row.TaskID), formatTaskStatsField(row.Outcome), formatTaskStatsField(row.Reason)})
	}
	return rendered
}

func worktreeCleanupRows(rows []doctor.WorktreeRow) [][]string {
	rendered := make([][]string, 0, len(rows))
	for _, row := range rows {
		rendered = append(rendered, []string{
			formatTaskStatsField(row.RepoID),
			formatTaskStatsField(row.TaskID),
			formatTaskStatsField(string(row.Outcome)),
			formatTaskStatsField(row.Worktree),
			formatTaskStatsField(row.Reason),
		})
	}
	return rendered
}

func reviewRows(rows []doctor.ReviewRow) [][]string {
	rendered := make([][]string, 0, len(rows))
	for _, row := range rows {
		rendered = append(rendered, []string{
			formatTaskStatsField(row.RepoID),
			formatTaskStatsField(row.TaskID),
			formatDoctorAttempt(row.Attempt),
			formatTaskStatsField(row.Step),
			formatTaskStatsField(row.Outcome),
			formatTaskStatsField(row.Reason),
		})
	}
	return rendered
}

func doctorRows(rows []doctor.Row) [][]string {
	rendered := make([][]string, 0, len(rows))
	for _, row := range rows {
		working, agentTime, tool := taskStatsTiming(row.Timing)
		rendered = append(rendered, []string{
			formatTaskStatsField(row.RepoID),
			formatTaskStatsField(row.TaskID),
			formatTaskStatsField(row.Activity),
			formatDoctorAttempt(row.Attempt),
			formatTaskStatsField(row.Step),
			formatTaskStatsField(row.Gap),
			formatTaskStatsField(row.Outcome),
			formatTaskStatsField(row.Reason),
			strconv.Itoa(row.CandidateCount),
			formatDoctorCandidateDetails(row),
			working, agentTime, tool,
			formatTaskStatsField(row.SessionID),
			formatTaskStatsField(row.Model),
			formatDoctorInt(row.TotalTokens),
			formatDoctorCost(row.CostMicroUSD),
			formatTaskStatsField(row.LogPath),
		})
	}
	return rendered
}

func formatDoctorCandidateDetails(row doctor.Row) string {
	if len(row.Candidates) == 0 {
		return "-"
	}
	summaries := make([]string, 0, len(row.Candidates))
	for _, candidate := range row.Candidates {
		summaries = append(summaries, formatUsageCaptureCandidate(candidate))
	}
	return strings.Join(summaries, "; ")
}

func formatDoctorAttempt(value int) string {
	if value <= 0 {
		return "-"
	}
	return strconv.Itoa(value)
}

func formatDoctorInt(value *int) string {
	if value == nil {
		return "-"
	}
	return strconv.Itoa(*value)
}

func formatDoctorCost(value *int64) string {
	if value == nil {
		return "-"
	}
	return agent.FormatUsageCostUSD(*value)
}
