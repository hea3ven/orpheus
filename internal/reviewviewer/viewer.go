// Package reviewviewer launches interactive external diff viewers (git, hunk)
// with foreground TTY handoff, job-control suspension recovery, process-group
// cancellation, and session-bound Hunk note capture.
package reviewviewer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Options configures the local execution environment for a diff viewer.
type Options struct {
	Workdir     string
	Environment []string
	Stderr      io.Writer
	Logger      *slog.Logger
	LogAttrs    []slog.Attr
}

// Request describes one diff-viewer launch over two retained commits.
type Request struct {
	Context        context.Context
	Viewer         string
	From, To, Path string
	ReadOnly       bool
	Stdin          io.Reader
}

// Note is a cached user-authored Hunk review note.
type Note struct {
	NoteID    string `json:"noteId"`
	Source    string `json:"source"`
	FilePath  string `json:"filePath"`
	HunkIndex *int   `json:"hunkIndex,omitempty"`
	OldRange  []int  `json:"oldRange,omitempty"`
	NewRange  []int  `json:"newRange,omitempty"`
	Body      string `json:"body"`
	Title     string `json:"title,omitempty"`
	Author    string `json:"author,omitempty"`
	CreatedAt string `json:"createdAt,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

var (
	hunkNotePollInterval  = 250 * time.Millisecond
	viewerCancelWaitDelay = 2 * time.Second
)

// ErrHunkSessionUnidentified reports that the launched Hunk viewer's session
// could not be identified, so note import was skipped rather than reading
// another live Hunk window.
var ErrHunkSessionUnidentified = errors.New("could not identify the launched Hunk session; skipped note import")

// ErrViewerSuspended reports that the external diff viewer was stopped by job
// control (for example Ctrl+Z), so Orpheus cleaned up its process group and
// returned control to the review browser.
var ErrViewerSuspended = errors.New("viewer suspended; returned to review")

// Open launches the configured diff viewer for an explicit endpoint pair.
func Open(opts Options, request Request) ([]Note, error) {
	if request.From == "" || request.To == "" {
		return nil, errors.New("viewer requires both retained commits")
	}
	ctx := request.Context
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	args := []string{"diff"}
	switch request.Viewer {
	case "git":
		args = []string{"--paginate", "diff", "--no-renames", "--no-ext-diff", "--no-textconv"}
		// Git's default LESS=FRX would exit before the operator could read a
		// short patch, immediately covering it with the restored timeline.
		opts.Environment = mergeEnvironment(opts.Environment, []string{"LESS=R"})
	case "hunk":
	default:
		return nil, fmt.Errorf("unknown review viewer %q", request.Viewer)
	}
	args = append(args, request.From, request.To)
	if request.Path != "" {
		args = append(args, "--", request.Path)
	}
	_, notes, err := runViewer(ctx, opts, request.Viewer, args, request.Stdin, request.Viewer == "hunk" && !request.ReadOnly)
	return notes, err
}

func runViewer(ctx context.Context, opts Options, command string, args []string, input io.Reader, importNotes bool) (*int, []Note, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	process := exec.Command(executable(opts.Environment, command), args...)
	process.Dir = opts.Workdir
	process.Env = mergeEnvironment(opts.Environment, []string{"GIT_LITERAL_PATHSPECS=1"})
	process.Stdin = input
	process.Stdout = opts.Stderr
	process.Stderr = opts.Stderr
	ttyFD, parentPgrp, hasForeground := viewerForegroundTTY(input, opts.Stderr)
	process.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:    true,
		Foreground: hasForeground,
		Ctty:       ttyFD,
	}
	if hasForeground {
		defer reclaimForegroundTTY(ttyFD, parentPgrp)
	}
	if !importNotes {
		err := superviseViewer(ctx, process, nil)
		return viewerExitCode(process), nil, err
	}
	return runHunkViewer(ctx, opts, process)
}

func superviseViewer(ctx context.Context, process *exec.Cmd, onTick func(pid int)) error {
	if err := process.Start(); err != nil {
		return err
	}
	pgid := process.Process.Pid
	stopped, stopWatch := watchViewerStop(pgid)
	defer stopWatch()

	var tick <-chan time.Time
	if onTick != nil {
		onTick(pgid)
		ticker := time.NewTicker(hunkNotePollInterval)
		defer ticker.Stop()
		tick = ticker.C
	}

	done := make(chan error, 1)
	go func() {
		done <- process.Wait()
	}()
	for {
		select {
		case err := <-done:
			if ctx.Err() != nil {
				stopLingeringProcessGroup(pgid)
				if err == nil {
					err = ctx.Err()
				}
			}
			return err
		case <-stopped:
			_ = terminateViewerProcessGroup(pgid, done, ErrViewerSuspended)
			return ErrViewerSuspended
		case <-tick:
			onTick(pgid)
		case <-ctx.Done():
			return terminateViewerProcessGroup(pgid, done, ctx.Err())
		}
	}
}

func watchViewerStop(pid int) (<-chan struct{}, func()) {
	stopped := make(chan struct{})
	done := make(chan struct{})
	finished := make(chan struct{})
	chld := make(chan os.Signal, 2)
	signal.Notify(chld, syscall.SIGCHLD)
	var once sync.Once
	stop := func() {
		once.Do(func() {
			signal.Stop(chld)
			close(done)
			<-finished
		})
	}
	go func() {
		defer close(finished)
		if viewerStopped(pid) {
			close(stopped)
			return
		}
		for {
			select {
			case <-done:
				return
			case <-chld:
				if viewerStopped(pid) {
					close(stopped)
					return
				}
			}
		}
	}()
	return stopped, stop
}

func viewerForegroundTTY(input io.Reader, stderr io.Writer) (int, int, bool) {
	parentPgrp := unix.Getpgrp()
	for _, candidate := range []any{input, stderr} {
		file, ok := candidate.(interface{ Fd() uintptr })
		if !ok {
			continue
		}
		fd := int(file.Fd())
		fgPgrp, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
		if err == nil && fgPgrp == parentPgrp {
			return fd, parentPgrp, true
		}
	}
	return 0, 0, false
}

func reclaimForegroundTTY(fd, pgrp int) {
	// A background process group receives SIGTTOU when calling TIOCSPGRP
	// unless SIGTTOU is ignored. Reset immediately after reclaiming control.
	signal.Ignore(syscall.SIGTTOU)
	defer signal.Reset(syscall.SIGTTOU)
	_ = unix.IoctlSetPointerInt(fd, unix.TIOCSPGRP, pgrp)
}

func terminateViewerProcessGroup(pgid int, done <-chan error, ctxErr error) error {
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	// Wake any stopped group members (e.g. after Ctrl+Z) so SIGTERM is delivered.
	_ = syscall.Kill(-pgid, syscall.SIGCONT)

	deadline := time.NewTimer(viewerCancelWaitDelay)
	defer deadline.Stop()

	var waitErr error
	reaped := false
	select {
	case waitErr = <-done:
		reaped = true
	case <-deadline.C:
	}

	if reaped {
		waitForProcessGroupExit(pgid, deadline.C)
	}
	if !reaped || processGroupAlive(pgid) {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		if !reaped {
			waitErr = <-done
		}
		killDeadline := time.NewTimer(time.Second)
		defer killDeadline.Stop()
		waitForProcessGroupExit(pgid, killDeadline.C)
	}
	if waitErr == nil {
		return ctxErr
	}
	return waitErr
}

func stopLingeringProcessGroup(pgid int) {
	if !processGroupAlive(pgid) {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	_ = syscall.Kill(-pgid, syscall.SIGCONT)
	deadline := time.NewTimer(viewerCancelWaitDelay)
	defer deadline.Stop()
	waitForProcessGroupExit(pgid, deadline.C)
	if processGroupAlive(pgid) {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		killDeadline := time.NewTimer(time.Second)
		defer killDeadline.Stop()
		waitForProcessGroupExit(pgid, killDeadline.C)
	}
}

func processGroupAlive(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func waitForProcessGroupExit(pgid int, deadline <-chan time.Time) {
	if !processGroupAlive(pgid) {
		return
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-deadline:
			return
		case <-ticker.C:
			if !processGroupAlive(pgid) {
				return
			}
		}
	}
}

func viewerExitCode(process *exec.Cmd) *int {
	if process == nil || process.ProcessState == nil {
		return nil
	}
	return new(process.ProcessState.ExitCode())
}

func executable(environment []string, name string) string {
	if filepath.IsAbs(name) || strings.ContainsRune(name, os.PathSeparator) {
		return name
	}
	if environment == nil {
		environment = os.Environ()
	}
	for _, entry := range environment {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key != "PATH" {
			continue
		}
		for _, directory := range filepath.SplitList(value) {
			candidate := filepath.Join(directory, name)
			info, err := os.Stat(candidate)
			if err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
				absolute, absErr := filepath.Abs(candidate)
				if absErr == nil {
					return absolute
				}
			}
		}
	}
	return filepath.Join(os.TempDir(), "orpheus-missing-executable", filepath.Base(name))
}

func mergeEnvironment(base []string, overrides []string) []string {
	if base == nil {
		base = os.Environ()
	}
	merged := append([]string{}, base...)
	indexes := make(map[string]int, len(merged))
	for index, entry := range merged {
		if key, _, ok := strings.Cut(entry, "="); ok {
			indexes[key] = index
		}
	}
	for _, entry := range overrides {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			merged = append(merged, entry)
			continue
		}
		if index, ok := indexes[key]; ok {
			merged[index] = entry
			continue
		}
		indexes[key] = len(merged)
		merged = append(merged, entry)
	}
	return merged
}
