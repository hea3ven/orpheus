package cli

import (
	"context"
	"errors"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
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
	taskCtx, err := loadTaskContextFromInvocation(deps)
	if err != nil {
		return err
	}
	return withOwnedTaskMutation(cmd, deps, taskCtx, id, mutate)
}

func withOwnedTaskMutation(cmd *cobra.Command, deps *invocationDependencies, taskCtx taskContext, id string, mutate func(*invocationDependencies, resolvedTaskRunContext) error) error {
	target, err := taskCtx.resolveTarget(id)
	if err != nil {
		return err
	}
	return deps.withOwnership(cmd, target.Resolved.Source.Repository.ID, target.Resolved.TaskID, func(owned *invocationDependencies) error {
		return mutate(owned, target)
	})
}

func (d *invocationDependencies) withAgentMutation(cmd *cobra.Command, mutate func(*invocationDependencies) error) error {
	resolver := agent.ActiveContextResolver{Env: d.environment}
	repoID, taskID, err := resolver.TaskIdentity()
	if err != nil {
		return err
	}
	return d.withOwnership(cmd, repoID, taskID, mutate)
}

// Only the scoped copy can use the session, including for progress views.
// Batch discovery and other invocations continue to read committed files.
func (d *invocationDependencies) withOwnership(cmd *cobra.Command, repoID, taskID string, mutate func(*invocationDependencies) error) error {
	return d.taskStateStore.WithOwnership(cmd.Context(), repoID, taskID, cmd.CommandPath(), func(store taskstate.Store) error {
		owned := *d
		owned.taskStateStore = store
		owned.adapters.AgentLauncher = taskLauncher{launcher: d.adapters.AgentLauncher, session: store.Workflows}
		return mutate(&owned)
	})
}

// Create has no existing write target. Edit already owns the consumer.
// Coordinate graph validation and edge changes with other lifecycle writers.
func (d *invocationDependencies) writeTask(cmd *cobra.Command, relationships bool, write func() (task.Task, error)) (task.Task, error) {
	if !relationships {
		return write()
	}
	var item task.Task
	err := state.WithGlobalMutationLockLogger(cmd.Context(), d.paths, cmd.CommandPath(), d.logger, func() error {
		var err error
		item, err = write()
		return err
	})
	return item, err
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
