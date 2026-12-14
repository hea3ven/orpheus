package cli

import (
	"context"
	"errors"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/spf13/cobra"
)

// Resolve only registry identity before locking. Backend reads, eligibility,
// operator input and effects all belong to the same task session.
func withTaskMutation(cmd *cobra.Command, opts *rootOptions, id string, mutate func(*invocationDependencies, resolvedTaskRunContext) error) error {
	deps, err := opts.invocation(cmd)
	if err != nil {
		return err
	}
	target, err := resolveTaskRunContextFromInvocation(deps, id)
	if err != nil {
		return err
	}
	return deps.withOwnership(cmd.Context(), target.Resolved.Source.Repository.ID, target.Resolved.TaskID, false, func(owned *invocationDependencies) error {
		return mutate(owned, target)
	})
}

func (d *invocationDependencies) withAgentMutation(ctx context.Context, mutate func(*invocationDependencies) error) error {
	resolver := agent.ActiveContextResolver{Env: d.environment}
	repoID, taskID, err := resolver.TaskIdentity()
	if err != nil {
		return err
	}
	return d.withOwnership(ctx, repoID, taskID, true, mutate)
}

// Only the scoped copy can use the session, including for progress views.
// Batch discovery and other invocations continue to read committed files.
func (d *invocationDependencies) withOwnership(ctx context.Context, repoID, taskID string, retry bool, mutate func(*invocationDependencies) error) error {
	return d.taskStateStore.WithOwnership(ctx, repoID, taskID, retry, func(store taskstate.Store) error {
		owned := *d
		owned.taskStateStore = store
		owned.agentLauncher = taskLauncher{launcher: d.agentLauncher, session: store.Workflows}
		return mutate(&owned)
	})
}

// All attached purposes use this boundary. OnStart already synchronously
// commits the PID; failure leaves ownership intact while the launcher reaps.
type taskLauncher struct {
	launcher agentexec.Launcher
	session  workstate.Store
}

func (l taskLauncher) Run(ctx context.Context, command agentexec.Command, opts agentexec.LaunchOptions) error {
	record := opts.OnStart
	yielded := false
	opts.OnStart = func(pid int) error {
		if err := record(pid); err != nil {
			return err
		}
		yielded = true
		return l.session.Close()
	}
	err := l.launcher.Run(ctx, command, opts)
	if !yielded {
		return err
	}
	return errors.Join(err, l.session.Resume())
}
