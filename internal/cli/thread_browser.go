package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/term"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
)

// Yield the entire terminal (including the input reader) to the viewer. The
// model, not the Bubble Tea program, owns the navigation stack and drafts.
func runThreadBrowser(cmd *cobra.Command, input *promptInput, prompt review.ManualStepPrompt, terminal TerminalCapabilities, noColor bool) (review.ManualResult, error) {
	stderr := cmd.ErrOrStderr()
	if !terminal.OutputIsTerminal(stderr) {
		return review.ManualResult{}, fmt.Errorf("%w: review display requires terminal stderr; resume with orpheus task run %s", review.ErrInteractionRequired, prompt.TaskID())
	}
	if stderr == os.Stderr || stderr == os.Stdout {
		// Go otherwise exits on a broken standard-stream pipe before Run can
		// restore the terminal. The writer handles the returned EPIPE.
		brokenPipe := make(chan os.Signal, 1)
		signal.Notify(brokenPipe, syscall.SIGPIPE)
		defer signal.Stop(brokenPipe)
	}
	m := newThreadBrowser(prompt, !noColor)
	ctx, cancel := context.WithCancelCause(cmd.Context())
	defer cancel(nil)
	var viewerActive atomic.Bool
	defer watchBrowserSignals(cancel, &viewerActive)()
	for {
		if err := input.showPrompt(stderr, "%s", ""); err != nil {
			return review.ManualResult{}, err
		}
		in, closeInput := browserInput(input)
		opts := []tea.ProgramOption{tea.WithContext(ctx), tea.WithoutSignalHandler(), tea.WithInput(in), tea.WithOutput(browserWriter(stderr, cancel)), tea.WithWindowSize(m.width, m.height)}
		if noColor {
			opts = append(opts, tea.WithColorProfile(colorprofile.Ascii))
		}
		err := runBrowserProgram(ctx, tea.NewProgram(m, opts...), in)
		closeInput()
		if err != nil {
			if !errors.Is(err, review.ErrManualInputUnavailable) {
				return review.ManualResult{}, err
			}
			m.decision = ""
			m.route = ""
			break
		}
		if m.viewer == nil {
			break
		}
		if err := m.runViewerHandoff(ctx, input, stderr, &viewerActive); err != nil {
			return review.ManualResult{}, err
		}
	}
	if m.route != "" {
		return review.ManualResult{Route: m.route}, nil
	}
	if m.decision == "" {
		_, err := fmt.Fprintf(stderr, "%s · Paused · %d draft edits discarded · no decision submitted.\n", prompt.Identity(), m.drafts())
		return review.ManualResult{}, err
	}
	return review.ManualResult{Submission: &review.ManualSubmission{Decision: m.decision, Threads: m.edits()}}, nil
}

func watchBrowserSignals(cancel context.CancelCauseFunc, viewerActive *atomic.Bool) func() {
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case sig := <-signals:
				if sig == syscall.SIGINT && viewerActive.Load() {
					continue
				}
				cancel(context.Canceled)
				return
			}
		}
	}()
	return func() {
		signal.Stop(signals)
		close(stop)
		<-done
	}
}

func (m *threadBrowser) runViewerHandoff(ctx context.Context, input *promptInput, stderr io.Writer, viewerActive *atomic.Bool) error {
	if err := input.showPrompt(stderr, "%s", ""); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	viewerActive.Store(true)
	err := m.runViewer(ctx, input.source)
	viewerActive.Store(false)
	if err != nil {
		return errors.Join(context.Cause(ctx), err)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return nil
}

func (m *threadBrowser) runViewer(ctx context.Context, input io.Reader) (err error) {
	restore, err := saveBrowserInputTerminal(input)
	if err != nil {
		return err
	}
	if restore != nil {
		defer func() { err = restore() }()
	}
	m.showViewer(ctx, input)
	return nil
}

func runBrowserProgram(ctx context.Context, program *tea.Program, input io.Reader) (err error) {
	// Run can return during startup after enabling raw mode but before its
	// shutdown path is reached (e.g. if input setup fails).
	restore, err := saveBrowserInputTerminal(input)
	if err != nil {
		return err
	}
	if restore != nil {
		defer func() { err = errors.Join(err, restore()) }()
	}
	_, err = program.Run()
	// A final flush can fail during shutdown even after Bubble Tea accepted a key.
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}

func saveBrowserInputTerminal(input io.Reader) (func() error, error) {
	file, ok := input.(terminalReadFile)
	if !ok {
		return nil, nil
	}
	fd := file.Fd()
	if !term.IsTerminal(fd) {
		return nil, nil
	}
	before, err := term.GetState(fd)
	if err != nil {
		return nil, fmt.Errorf("save manual review terminal settings: %w", err)
	}
	return func() error {
		if err := term.Restore(fd, before); err != nil {
			return fmt.Errorf("restore manual review terminal settings: %w", err)
		}
		return nil
	}, nil
}

type terminalReadFile interface {
	io.ReadCloser
	Fd() uintptr
}

type terminalFile interface {
	terminalReadFile
	io.Writer
	Name() string
}

// Bubble Tea ignores renderer flush errors. Cancel the session on the first
// write failure and retain its cause until Run has restored the terminal.
type browserOutput struct {
	io.Writer
	cancel context.CancelCauseFunc
}

func (w browserOutput) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		w.cancel(fmt.Errorf("render manual review: %w", err))
	}
	return n, err
}

type browserTerminalOutput struct {
	terminalReadFile
	browserOutput
}

func browserWriter(out io.Writer, cancel context.CancelCauseFunc) io.Writer {
	w := browserOutput{Writer: out, cancel: cancel}
	if file, ok := out.(terminalReadFile); ok {
		// Keep the descriptor visible for Bubble Tea's TTY detection and resize.
		return browserTerminalOutput{terminalReadFile: file, browserOutput: w}
	}
	return w
}

// Bubble Tea treats EOF as a normally stopped reader but leaves its program
// running. Report EOF as unavailable input so the assessment can pause. Keep
// the descriptor and file methods intact for raw mode and cancelable reads.
// Guard reads with closed so a late readLoop goroutine from a prior Bubble Tea
// program cannot steal bytes from the external viewer or a subsequent program
// if its closed epoll descriptor number is reused.
type browserTerminal struct {
	terminalFile
	closed *atomic.Bool
}

func (f browserTerminal) Read(p []byte) (int, error) {
	if f.closed.Load() {
		return 0, io.EOF
	}
	return readBrowserInput(f.terminalFile, p)
}

type browserStream struct {
	io.Reader
	closed *atomic.Bool
}

func (r browserStream) Read(p []byte) (int, error) {
	if r.closed.Load() {
		return 0, io.EOF
	}
	return readBrowserInput(r.Reader, p)
}

func browserInput(input *promptInput) (io.Reader, func()) {
	closed := new(atomic.Bool)
	closeInput := func() { closed.Store(true) }
	if file, ok := input.source.(terminalFile); ok {
		return browserTerminal{terminalFile: file, closed: closed}, closeInput
	}
	return browserStream{Reader: input.buffered, closed: closed}, closeInput
}

func readBrowserInput(input io.Reader, p []byte) (int, error) {
	n, err := input.Read(p)
	if n > 0 {
		return n, nil
	}
	if err == io.EOF {
		return 0, review.ErrManualInputUnavailable
	}
	return n, err
}
