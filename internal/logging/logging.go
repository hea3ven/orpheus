package logging

import (
	"context"
	"io"
	"log/slog"
)

// Config is the MVP logging configuration passed in by the CLI layer.
type Config struct {
	// TerminalLevel sets the minimum terminal severity. Nil disables terminal diagnostics.
	TerminalLevel *slog.Level
	// FilePath enables append-only file diagnostics when non-empty.
	FilePath string
	// FileLevel is independent of TerminalLevel. Callers default it to LevelDebug.
	FileLevel slog.Level
}

// New constructs an application diagnostic logger for the supplied writer.
//
// The CLI should pass stderr as the writer so command output remains separate
// from diagnostics. A nil writer is treated as io.Discard to keep tests and
// non-terminal callers safe by default.
func New(w io.Writer, cfg Config) *slog.Logger {
	if w == nil {
		w = io.Discard
	}

	var terminal slog.Handler = discardHandler{}
	if cfg.TerminalLevel != nil {
		terminal = slog.NewTextHandler(w, &slog.HandlerOptions{Level: *cfg.TerminalLevel})
	}
	if cfg.FilePath == "" {
		return slog.New(terminal)
	}
	file := &fileHandler{
		writer: &appendWriter{path: cfg.FilePath, stderr: w},
		level:  cfg.FileLevel,
	}
	return slog.New(fanoutHandler{terminal, file})
}

// ForTask adds repository and task identity without enabling a disabled logger.
func ForTask(logger *slog.Logger, repoID, taskID string) *slog.Logger {
	if logger == nil {
		return nil
	}
	return logger.With(slog.String("repo_id", repoID), slog.String("task_id", taskID))
}

// Discard returns a no-op logger suitable for tests.
func Discard() *slog.Logger {
	return slog.New(discardHandler{})
}

type discardHandler struct{}

func (discardHandler) Enabled(context.Context, slog.Level) bool { return false }

func (discardHandler) Handle(context.Context, slog.Record) error { return nil }

func (discardHandler) WithAttrs([]slog.Attr) slog.Handler { return discardHandler{} }

func (discardHandler) WithGroup(string) slog.Handler { return discardHandler{} }
