package cli

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
)

func newAgentVerdictCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{Use: "verdict approve|send-back", Short: "Record the active reviewer's final decision", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		verdict := work.Verdict(args[0])
		if !verdict.Valid() {
			return fmt.Errorf("verdict must be approve or send-back")
		}
		deps, owner, _, err := resolveThreadWriter(cmd, opts, true)
		if err != nil {
			return err
		}
		if err := commitAgentReviewChange(cmd, deps, owner, review.VerdictChange(owner, verdict)); err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Recorded review verdict: %s.\n", verdict)
		return err
	}}
}

func newAgentThreadCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "thread", Short: "Write to shared review threads from an active agent", Args: cobra.NoArgs}
	for _, action := range []review.ThreadAction{review.ThreadOpen, review.ThreadReply, review.ThreadResolve, review.ThreadReopen} {
		cmd.AddCommand(newAgentThreadAction(opts, action))
	}
	return cmd
}

func newAgentThreadAction(opts *rootOptions, action review.ThreadAction) *cobra.Command {
	use, count := string(action)+" <thread-id>", 1
	if action == review.ThreadOpen {
		use, count = string(action), 0
	}
	writesBody := action == review.ThreadOpen || action == review.ThreadReply
	var bodyFile string
	cmd := &cobra.Command{Use: use, Short: fmt.Sprintf("%s a review thread", action), Args: cobra.ExactArgs(count), RunE: func(cmd *cobra.Command, args []string) error {
		id := ""
		if len(args) != 0 {
			id = args[0]
		}
		deps, owner, checkout, err := resolveThreadWriter(cmd, opts, action != review.ThreadReply)
		if err != nil {
			return err
		}
		body := ""
		if writesBody {
			body, err = readThreadBody(deps, checkout, bodyFile)
			if err != nil {
				return err
			}
		}
		var recorded string
		if err := commitAgentReviewChange(cmd, deps, owner, review.AgentThreadChange(owner, action, id, body, &recorded)); err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Recorded thread %s: %s.\n", action, recorded)
		return err
	}}
	if writesBody {
		cmd.Flags().StringVar(&bodyFile, "body-file", "", "path to a nonblank comment body outside the checkout")
		_ = cmd.MarkFlagRequired("body-file")
	}
	return cmd
}

func resolveThreadWriter(cmd *cobra.Command, opts *rootOptions, reviewerOnly bool) (*invocationDependencies, work.AttemptRef, string, error) {
	deps, err := opts.invocation(cmd)
	if err != nil {
		return nil, work.AttemptRef{}, "", err
	}
	taskCtx, err := loadTaskContextFromInvocation(deps)
	if err != nil {
		return nil, work.AttemptRef{}, "", err
	}
	resolver := activeAgentContextResolver(deps, taskCtx, deps.taskStateStore)
	if reviewerOnly || strings.TrimSpace(deps.environmentValue("ORPHEUS_AGENT_PURPOSE")) == "review" {
		active, err := resolver.ResolveReview(cmd.Context())
		return deps, active.Review.Address, deps.environmentValue("ORPHEUS_WORKTREE"), err
	}
	active, err := resolver.Resolve(cmd.Context())
	return deps, active.Run.Address, active.Target.Path, err
}

func readThreadBody(deps *invocationDependencies, checkout, file string) (string, error) {
	if file == "" {
		return "", fmt.Errorf("--body-file is required")
	}
	absolute, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	path, err := deps.paths.CanonicalPath(absolute)
	if err != nil {
		return "", err
	}
	root, err := deps.paths.CanonicalPath(checkout)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", err
	}
	if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("--body-file must be outside the active checkout")
	}
	return readNonblankTextFile("body", path, deps.readAgentInputFile)
}

func commitAgentReviewChange(cmd *cobra.Command, deps *invocationDependencies, owner work.AttemptRef, change phaseexec.Change) error {
	return state.WithGlobalMutationLockRetry(cmd.Context(), deps.paths, "agent review response", deps.logger, func() error {
		runner := phaseexec.Runner{Paths: deps.paths, Store: deps.workStore, RepositoryID: owner.RepositoryID, TaskID: owner.TaskID, Logger: deps.logger}
		_, err := runner.CommitHeld(cmd.Context(), change)
		return err
	})
}
