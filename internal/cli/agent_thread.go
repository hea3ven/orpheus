package cli

import (
	"fmt"
	"path/filepath"
	"strings"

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
		err := withThreadWriter(cmd, opts, true, func(_ *invocationDependencies, owner work.AttemptRef, _ string) (phaseexec.Change, error) {
			return review.VerdictChange(owner, verdict), nil
		})
		if err != nil {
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
		var recorded string
		err := withThreadWriter(cmd, opts, action != review.ThreadReply, func(deps *invocationDependencies, owner work.AttemptRef, checkout string) (phaseexec.Change, error) {
			var body string
			if writesBody {
				text, err := readThreadBody(deps, checkout, bodyFile)
				if err != nil {
					return nil, err
				}
				body = text
			}
			return review.AgentThreadChange(owner, action, id, body, &recorded), nil
		})
		if err != nil {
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

func withThreadWriter(cmd *cobra.Command, opts *rootOptions, reviewerOnly bool, prepare func(*invocationDependencies, work.AttemptRef, string) (phaseexec.Change, error)) error {
	deps, err := opts.invocation(cmd)
	if err != nil {
		return err
	}
	taskCtx, err := loadTaskContextFromInvocation(deps)
	if err != nil {
		return err
	}
	return deps.withAgentMutation(cmd.Context(), func(deps *invocationDependencies) error {
		resolver := activeAgentContextResolver(deps, taskCtx, deps.taskStateStore)
		var owner work.AttemptRef
		checkout := deps.environmentValue("ORPHEUS_WORKTREE")
		if reviewerOnly || strings.TrimSpace(deps.environmentValue("ORPHEUS_AGENT_PURPOSE")) == "review" {
			active, err := resolver.ResolveReview(cmd.Context())
			if err != nil {
				return err
			}
			owner = active.Review.Address
		} else {
			active, err := resolver.Resolve(cmd.Context())
			if err != nil {
				return err
			}
			owner, checkout = active.Run.Address, active.Target.Path
		}
		change, err := prepare(deps, owner, checkout)
		if err != nil {
			return err
		}
		runner := phaseexec.Runner{Paths: deps.paths, Store: deps.taskStateStore.Workflows, RepositoryID: owner.RepositoryID, TaskID: owner.TaskID, Logger: deps.logger}
		_, err = runner.CommitHeld(cmd.Context(), change)
		return err
	})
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
