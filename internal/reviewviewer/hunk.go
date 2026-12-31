package reviewviewer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"

	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/procenv"
)

func runHunkViewer(ctx context.Context, opts Options, process *exec.Cmd) (*int, []Note, error) {
	span := logging.Start(ctx, opts.Logger, "review viewer", opts.LogAttrs...)
	var capture hunkSessionCapture
	err := superviseViewer(ctx, process, func(pid int) {
		capture.poll(ctx, opts.Workdir, opts.Environment, pid)
	})
	if process.Process == nil {
		span.Finish(ctx, commandStatus(ctx, process, err), commandExitAttrs(process, err)...)
		return nil, nil, err
	}
	if errors.Is(err, ErrViewerSuspended) {
		span.Finish(ctx, "suspended", append(commandExitAttrs(process, err), slog.Int("note_count", 0))...)
		return viewerExitCode(process), nil, ErrViewerSuspended
	}
	return finishHunkViewer(ctx, opts, process, span, &capture, err)
}

func finishHunkViewer(ctx context.Context, opts Options, process *exec.Cmd, span logging.Span, capture *hunkSessionCapture, err error) (*int, []Note, error) {
	exitCode := viewerExitCode(process)
	if ctx.Err() != nil {
		span.Finish(ctx, "canceled", append(commandExitAttrs(process, err), slog.Int("note_count", 0))...)
		return exitCode, nil, err
	}
	capture.poll(ctx, opts.Workdir, opts.Environment, process.Process.Pid)
	span.Finish(ctx, commandStatus(ctx, process, err),
		append(commandExitAttrs(process, err), slog.Int("note_count", len(capture.notes)))...)
	if err != nil {
		return exitCode, capture.notes, err
	}
	if capture.sessionID == "" || !capture.captured {
		return exitCode, nil, ErrHunkSessionUnidentified
	}
	return exitCode, capture.notes, nil
}

type hunkSessionCapture struct {
	sessionID string
	notes     []Note
	captured  bool
}

func (c *hunkSessionCapture) poll(ctx context.Context, workdir string, environment map[string]string, pid int) {
	if c.sessionID == "" {
		id, err := findHunkSession(ctx, workdir, environment, pid)
		if err != nil || id == "" {
			return
		}
		c.sessionID = id
	}
	if notes, err := captureHunkUserNotes(ctx, workdir, environment, c.sessionID); err == nil {
		c.notes = notes
		c.captured = true
	}
}

type hunkSession struct {
	SessionID string `json:"sessionId"`
	PID       int    `json:"pid"`
}

// findHunkSession identifies the live Hunk session registered by the viewer
// child PID so note capture never falls back to another open Hunk window.
func findHunkSession(ctx context.Context, workdir string, environment map[string]string, pid int) (string, error) {
	if pid <= 0 {
		return "", nil
	}
	resolved, err := procenv.LookPath(environment, "hunk")
	if err != nil {
		return "", err
	}
	command := exec.CommandContext(ctx, resolved, "session", "list", "--json")
	command.Dir = workdir
	command.Env = procenv.Entries(environment)
	output, err := command.Output()
	if err != nil {
		return "", err
	}

	var response struct {
		Sessions []hunkSession `json:"sessions"`
	}
	if err := json.Unmarshal(output, &response); err != nil {
		return "", fmt.Errorf("decode Hunk sessions: %w", err)
	}

	var matched string
	for _, session := range response.Sessions {
		if session.PID != pid {
			continue
		}
		id := strings.TrimSpace(session.SessionID)
		if id == "" || strings.HasPrefix(id, "-") {
			return "", nil
		}
		if matched != "" && matched != id {
			return "", nil
		}
		matched = id
	}
	return matched, nil
}

// captureHunkUserNotes stays quiet because Hunk shares the diagnostic terminal.
func captureHunkUserNotes(ctx context.Context, workdir string, environment map[string]string, sessionID string) ([]Note, error) {
	if sessionID == "" || strings.HasPrefix(sessionID, "-") {
		return nil, ErrHunkSessionUnidentified
	}
	resolved, err := procenv.LookPath(environment, "hunk")
	if err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, resolved, "session", "comment", "list", sessionID, "--type", "user", "--json")
	command.Dir = workdir
	command.Env = procenv.Entries(environment)
	output, err := command.Output()
	if err != nil {
		return nil, err
	}

	var response struct {
		Comments []Note `json:"comments"`
	}
	if err := json.Unmarshal(output, &response); err != nil {
		return nil, fmt.Errorf("decode Hunk user notes: %w", err)
	}
	return response.Comments, nil
}

func commandStatus(ctx context.Context, process *exec.Cmd, err error) string {
	if err == nil {
		return logging.StatusSuccess
	}
	if ctx != nil && ctx.Err() != nil {
		return "canceled"
	}
	if process == nil || process.ProcessState == nil {
		return "start_failure"
	}
	if _, ok := logging.ExitCode(err); ok {
		return "nonzero_exit"
	}
	return logging.StatusFailure
}

func commandExitAttrs(process *exec.Cmd, err error) []slog.Attr {
	if process != nil && process.ProcessState != nil {
		return []slog.Attr{slog.Int("exit_code", process.ProcessState.ExitCode())}
	}
	if exitCode, ok := logging.ExitCode(err); ok {
		return []slog.Attr{slog.Int("exit_code", exitCode)}
	}
	return nil
}
