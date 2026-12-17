package doctor

import (
	"os"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
)

// Effects supplies observations and external operations used by diagnostics.
// Nil fields retain the local filesystem, session and Git adapters.
type Effects struct {
	CaptureUsage   func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions
	SameSession    func(*taskstate.AgentSession, *taskstate.AgentSession) (bool, error)
	WorktreeExists func(string) bool
	SyncGit        branchsync.RecoveryGit
}

func (opts Options) withDefaults() Options {
	if opts.Probe == nil {
		opts.Probe = agentexec.ProbePID
	}
	if opts.CleanupGit == nil {
		opts.CleanupGit = localCheckout{}
	}
	e := &opts.Effects
	if e.CaptureUsage == nil {
		e.CaptureUsage = agent.NewUsageCollector().Capture
	}
	if e.SameSession == nil {
		e.SameSession = agent.SameCanonicalSession
	}
	if e.WorktreeExists == nil {
		e.WorktreeExists = func(path string) bool {
			_, err := os.Lstat(path)
			return !os.IsNotExist(err)
		}
	}
	if e.SyncGit == nil {
		e.SyncGit = localCheckout{}
	}
	return opts
}

type usageReader struct {
	recalculate bool
	environment map[string]string
	capture     func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions
	sameSession func(*taskstate.AgentSession, *taskstate.AgentSession) (bool, error)
}

type localCheckout struct {
	gitmeta.Commands
	tasktarget.Disk
}
