package review

import (
	"context"
	"io"

	"github.com/hea3ven/orpheus/internal/agent"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/reviewviewer"
	"github.com/hea3ven/orpheus/internal/taskstate"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// Effects supplies external command, diff viewer, and usage capture operations
// of a pipeline. Nil fields retain the local child-process and telemetry
// adapters. Candidate verification, checkout restoration, pipeline decisions,
// findings, prompts, and persistence always remain in review.
type Effects struct {
	RunCommand   func(CommandOptions) (*int, error)
	ViewDiff     func(reviewviewer.Request) ([]reviewviewer.Note, error)
	CaptureUsage func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions
}

// CommittedCandidate is the exact retained output and attached branch evaluated
// by this review; a clean checkout alone is not admission evidence.
type CommittedCandidate struct {
	Identity gitmeta.CheckoutIdentity
	Revision revisions.Record
}

// CommandOptions describes a review check.
// RunCommand returns a nil exit code for start failures. Exit errors implement
// ExitCode() int, as os/exec.ExitError does.
type CommandOptions struct {
	Context     context.Context
	Step        Step
	Workdir     string
	Environment map[string]string
	Stdout      io.Writer
	Stderr      io.Writer
}

func normalizePhaseOptions(opts PhaseOptions) PhaseOptions {
	if opts.CandidateGit == nil {
		opts.CandidateGit = gitmeta.Commands{Environment: opts.Environment}
	}
	return opts
}

// normalizePipelineRunOptions resolves the local defaults before step execution.
func normalizePipelineRunOptions(opts pipelineRunOptions) pipelineRunOptions {
	if opts.Presentation.Stdout == nil {
		opts.Presentation.Stdout = io.Discard
	}
	if opts.Presentation.Stderr == nil {
		opts.Presentation.Stderr = io.Discard
	}
	if opts.CandidateGit == nil {
		opts.CandidateGit = gitmeta.Commands{Environment: opts.Environment}
	}
	return opts
}

func openLocalViewer(opts pipelineRunOptions, step Step, request reviewviewer.Request) ([]reviewviewer.Note, error) {
	return reviewviewer.Open(reviewviewer.Options{
		Workdir:     opts.Workdir,
		Environment: opts.Environment,
		Stderr:      opts.Presentation.Stderr,
		Logger:      opts.Logger,
		LogAttrs:    reviewCommandAttrs(opts, step),
	}, request)
}
