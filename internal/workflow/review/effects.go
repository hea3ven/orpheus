package review

import (
	"context"
	"io"
	"log/slog"

	"github.com/hea3ven/orpheus/internal/agent"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/reviewviewer"
	"github.com/hea3ven/orpheus/internal/taskstate"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// Effects supplies the external candidate and command operations of a pipeline.
// Nil fields retain the local Git and child-process adapters. Pipeline decisions,
// findings, prompts, and persistence always remain in the review phase.
type Effects struct {
	CaptureCandidate func(context.Context, string, CommittedCandidate, *slog.Logger, ...slog.Attr) (CandidateCheck, error)
	RestoreCandidate func(context.Context, string, CommittedCandidate) error
	RunCommand       func(CommandOptions) (*int, error)
	ViewDiff         func(reviewviewer.Request) ([]reviewviewer.Note, error)
	CaptureUsage     func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions
}

// CommittedCandidate is the exact retained output and attached branch evaluated
// by this review; a clean checkout alone is not admission evidence.
type CommittedCandidate struct {
	Identity gitmeta.CheckoutIdentity
	Revision revisions.Record
}

// CandidateCheck detects Git-visible violations without restoring anything.
type CandidateCheck func() error

// CommandOptions describes a review check.
// RunCommand returns a nil exit code for start failures. Exit errors implement
// ExitCode() int, as os/exec.ExitError does.
type CommandOptions struct {
	Context     context.Context
	Step        Step
	Workdir     string
	Environment []string
	Stdout      io.Writer
	Stderr      io.Writer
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
		opts.CandidateGit = gitmeta.Commands{}
	}

	if opts.Effects.CaptureCandidate == nil {
		opts.Effects.CaptureCandidate = captureLocalCandidate
	}
	return opts
}

func captureLocalCandidate(ctx context.Context, workdir string, candidate CommittedCandidate, _ *slog.Logger, _ ...slog.Attr) (CandidateCheck, error) {
	return CaptureCommittedCandidate(ctx, gitmeta.Commands{}, workdir, candidate)
}

func restoreLocalCandidate(ctx context.Context, dir string, candidate CommittedCandidate) error {
	return RestoreCommittedCandidate(ctx, gitmeta.Commands{}, dir, candidate)
}

func openLocalViewer(opts pipelineRunOptions, step Step, request reviewviewer.Request) ([]reviewviewer.Note, error) {
	return reviewviewer.Open(reviewviewer.Options{
		Workdir:     opts.Workdir,
		Environment: environmentEntries(opts.Environment),
		Stderr:      opts.Presentation.Stderr,
		Logger:      opts.Logger,
		LogAttrs:    reviewCommandAttrs(opts, step),
	}, request)
}
