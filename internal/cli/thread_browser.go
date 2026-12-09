package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
)

type browserMode uint8

const (
	browserIndex browserMode = iota
	browserConversation
	browserCompose
	browserRemove
	browserFinish
	browserPause
)

type browserComment struct {
	author string
	body   string
	draft  bool
}

type browserThread struct {
	id       string
	pass     int
	revision string
	resolved bool
	status   *bool
	comments []browserComment
}

type threadBrowser struct {
	threads                []browserThread
	mode                   browserMode
	selected, comment, top int
	width, height          int
	editor                 textarea.Model
	editIndex              int // -1 appends a reply or creates an opening
	newThread              bool
	warning                string
	decision               review.ManualDecision
	color                  bool
	checkFollowUp          bool
	agentHandoff           bool
}

func newThreadBrowser(prompt review.ManualStepPrompt, color bool) *threadBrowser {
	m := &threadBrowser{width: 80, height: 24, color: color, checkFollowUp: prompt.CheckFollowUp, agentHandoff: prompt.Review.AgentHandoff != nil && prompt.Review.AgentHandoff.ManualStep == len(prompt.Review.Steps)-1}
	for _, t := range prompt.Threads {
		thread := browserThread{id: t.ID, pass: t.OpenedBy.Pass, revision: t.Revision, resolved: t.Status == "resolved"}
		for _, c := range t.Comments {
			label := fmt.Sprintf("%s · pass %d", c.Author.Label(), c.Author.Pass)
			if c.Author.ImplementationAttempt != 0 {
				label += fmt.Sprintf(" · attempt %d", c.Author.ImplementationAttempt)
			}
			thread.comments = append(thread.comments, browserComment{author: label, body: c.Body})
		}
		m.threads = append(m.threads, thread)
	}
	for _, note := range prompt.HunkNotes {
		if body := hunkDraftBody(note); body != "" {
			m.addOpening(body)
		}
	}
	return m
}

func hunkDraftBody(note review.HunkNote) string {
	body := strings.TrimSpace(note.Body)
	if body == "" {
		return ""
	}
	file, location := strings.TrimSpace(note.FilePath), formatHunkNoteLocation(note)
	switch {
	case file != "" && location != "":
		return body + "\n\n" + file + " (" + location + ")"
	case file != "":
		return body + "\n\n" + file
	case location != "":
		return body + "\n\n" + location
	default:
		return body
	}
}

func runThreadBrowser(cmd *cobra.Command, input *promptInput, prompt review.ManualStepPrompt, terminal TerminalCapabilities, noColor bool) (review.ManualResult, error) {
	// Flush and release line-reader ownership before entering raw mode.
	if err := input.showPrompt(cmd.ErrOrStderr(), "%s", ""); err != nil {
		return review.ManualResult{}, err
	}
	stderr := cmd.ErrOrStderr()
	if stderr == os.Stderr || stderr == os.Stdout {
		// Go otherwise exits on a broken standard-stream pipe before Run can
		// restore the terminal. The writer handles the returned EPIPE.
		brokenPipe := make(chan os.Signal, 1)
		signal.Notify(brokenPipe, syscall.SIGPIPE)
		defer signal.Stop(brokenPipe)
	}
	color := !noColor && terminal.OutputIsTerminal(stderr)
	m := newThreadBrowser(prompt, color)
	ctx, cancel := context.WithCancelCause(cmd.Context())
	defer cancel(nil)
	// Bubble Tea uses this size when stderr has no TTY and overrides it with
	// the actual terminal size when available.
	in := browserInput(input)
	opts := []tea.ProgramOption{
		tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(browserWriter(stderr, cancel)),
		tea.WithWindowSize(m.width, m.height),
	}
	if !color {
		opts = append(opts, tea.WithColorProfile(colorprofile.Ascii))
	}
	if err := runBrowserProgram(ctx, tea.NewProgram(m, opts...), in); err != nil {
		return review.ManualResult{}, err
	}
	if m.decision == "" {
		return review.ManualResult{}, nil
	}
	return review.ManualResult{Submission: &review.ManualSubmission{Decision: m.decision, Threads: m.edits()}}, nil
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
type browserTerminal struct{ terminalFile }

func (f browserTerminal) Read(p []byte) (int, error) { return readBrowserInput(f.terminalFile, p) }

type browserStream struct{ io.Reader }

func (r browserStream) Read(p []byte) (int, error) { return readBrowserInput(r.Reader, p) }

func browserInput(input *promptInput) io.Reader {
	if file, ok := input.source.(terminalFile); ok {
		return browserTerminal{file}
	}
	return browserStream{input.buffered}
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

func (m *threadBrowser) Init() tea.Cmd { return nil }

func (m *threadBrowser) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(8, msg.Width), max(5, msg.Height)
		if m.mode == browserCompose {
			m.resizeEditor()
		}
		return m, nil
	case tea.KeyPressMsg:
		key := msg.String()
		if key == "ctrl+c" || key == "ctrl+d" {
			return m, tea.Quit
		}
		if m.mode == browserCompose {
			return m, m.composeKey(key, msg)
		}
		return m, m.navigate(key)
	}
	if m.mode == browserCompose {
		var cmd tea.Cmd
		m.editor, cmd = m.editor.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *threadBrowser) navigate(key string) tea.Cmd {
	switch m.mode {
	case browserIndex:
		return m.indexKey(key)
	case browserConversation:
		return m.conversationKey(key)
	case browserRemove:
		switch key {
		case "x":
			m.removeComment()
		case "esc":
			m.mode = browserConversation
		}
	case browserFinish:
		switch key {
		case "a", "c":
			if m.checkFollowUp || (key == "c") != m.agentHandoff {
				return nil
			}
			m.decision = review.ManualApprove
			if key == "c" {
				m.decision = review.ManualContinue
			}
			return tea.Quit
		case "b":
			m.decision = review.ManualRequestChanges
			return tea.Quit
		case "esc":
			m.mode = browserIndex
		}
	case browserPause:
		if key == "p" {
			return tea.Quit
		}
		if key == "esc" {
			m.mode = browserIndex
		}
	}
	return nil
}

func (m *threadBrowser) indexKey(key string) tea.Cmd {
	switch key {
	case "up":
		m.selected = max(0, m.selected-1)
	case "down":
		m.selected = max(0, min(m.selected+1, len(m.threads)-1))
	case "enter":
		if len(m.threads) > 0 {
			m.mode, m.comment, m.top = browserConversation, 0, 0
		}
	case "n":
		return m.compose(true, -1, "")
	case "f":
		m.mode = browserFinish
	case "p", "q", "esc":
		m.mode = browserPause
	}
	return nil
}

func (m *threadBrowser) conversationKey(key string) tea.Cmd {
	t := &m.threads[m.selected]
	c := t.comments[m.comment]
	switch key {
	case "up", "down":
		m.moveComment(key)
	case "pgup":
		m.top = max(0, m.top-m.transcriptHeight())
	case "pgdown":
		m.top = min(m.top+m.transcriptHeight(), m.maxTop())
	case "r":
		return m.compose(false, -1, "")
	case "q":
		return m.compose(false, -1, quoteThreadComment(c))
	case "s":
		if t.id != "" {
			if t.status != nil {
				t.status = nil
			} else {
				t.status = new(!t.resolved)
			}
		}
	case "e":
		if c.draft {
			return m.compose(false, m.comment, c.body)
		}
	case "x":
		if c.draft {
			m.mode = browserRemove
		}
	case "esc":
		m.mode = browserIndex
	}
	return nil
}

func quoteThreadComment(c browserComment) string {
	label, _, _ := strings.Cut(c.author, " · pass ")
	return label + " wrote:\n> " + strings.ReplaceAll(c.body, "\n", "\n> ") + "\n\n"
}

func (m *threadBrowser) compose(open bool, index int, body string) tea.Cmd {
	m.mode, m.newThread, m.editIndex, m.warning = browserCompose, open, index, ""
	m.editor = textarea.New()
	m.editor.SetStyles(textarea.Styles{})
	m.editor.ShowLineNumbers = false
	m.editor.Prompt = ""
	m.editor.MaxHeight, m.editor.MaxWidth = 0, 0
	m.resizeEditor()
	m.editor.SetValue(body)
	return m.editor.Focus()
}

func (m *threadBrowser) resizeEditor() {
	m.editor.SetWidth(m.width)
	m.editor.SetHeight(max(1, m.height-4))
}

func (m *threadBrowser) composeKey(key string, msg tea.KeyPressMsg) tea.Cmd {
	switch key {
	case "esc":
		m.mode = browserConversation
		if m.newThread {
			m.mode = browserIndex
		}
	case "ctrl+s":
		if strings.TrimSpace(m.editor.Value()) == "" {
			m.warning = "A comment cannot be blank."
			return nil
		}
		m.saveComment(m.editor.Value())
	default:
		var cmd tea.Cmd
		m.editor, cmd = m.editor.Update(msg)
		return cmd
	}
	return nil
}

func (m *threadBrowser) addOpening(body string) {
	m.threads = append(m.threads, browserThread{comments: []browserComment{{author: "operator", body: body, draft: true}}})
}

func (m *threadBrowser) saveComment(body string) {
	if m.newThread {
		m.addOpening(body)
		m.selected, m.comment, m.top = len(m.threads)-1, 0, 0
	} else {
		t := &m.threads[m.selected]
		if m.editIndex < 0 {
			t.comments = append(t.comments, browserComment{author: "operator", body: body, draft: true})
			m.comment = len(t.comments) - 1
		} else {
			t.comments[m.editIndex].body = body
		}
	}
	m.mode = browserConversation
	m.focusComment()
}

func (m *threadBrowser) removeComment() {
	if m.comment == 0 {
		m.threads = append(m.threads[:m.selected], m.threads[m.selected+1:]...)
		m.selected = max(0, min(m.selected, len(m.threads)-1))
		m.mode = browserIndex
		return
	}
	t := &m.threads[m.selected]
	t.comments = append(t.comments[:m.comment], t.comments[m.comment+1:]...)
	m.comment = min(m.comment, len(t.comments)-1)
	m.mode = browserConversation
	m.focusComment()
}

func (m *threadBrowser) edits() review.ThreadEdits {
	var edits review.ThreadEdits
	for _, thread := range m.threads {
		var bodies []string
		for _, c := range thread.comments {
			if c.draft {
				bodies = append(bodies, c.body)
			}
		}
		if thread.id == "" {
			edits.Openings = append(edits.Openings, bodies)
		} else if len(bodies) > 0 || thread.status != nil {
			edits.Updates = append(edits.Updates, review.ThreadUpdate{ID: thread.id, Replies: bodies, Resolved: thread.status})
		}
	}
	return edits
}

func (m *threadBrowser) threadID(index int) string {
	if id := m.threads[index].id; id != "" {
		return id
	}
	// Draft IDs are previews. Durable IDs are assigned only on successful Finish.
	return work.ThreadID(index)
}

func (m *threadBrowser) View() tea.View {
	var content string
	switch m.mode {
	case browserCompose:
		content = m.paint(36, "Comment draft") + "\n" + m.editor.View() + "\n" + m.paint(36, "Ctrl+S save to draft   Esc cancel")
		if m.warning != "" {
			content += "\n" + m.paint(33, m.warning)
		}
	case browserConversation, browserRemove:
		content = m.conversationView()
	case browserFinish:
		choices := "a Approve   b Send back   Esc keep reviewing"
		switch {
		case m.checkFollowUp:
			choices = "Kept check failure requires follow-up.\nb Send back   Esc keep reviewing"
		case m.agentHandoff:
			choices = "Continue overrides the reviewer’s send-back and accepts any displayed skips.\nc Continue   b Send back   Esc keep reviewing"
		}
		content = m.paint(34, "Finish review") + " · " + m.counts() + "\n" + m.paint(36, choices)
	case browserPause:
		content = m.paint(33, "Pause review and discard unsubmitted edits?") + "\n" + m.paint(36, "p confirm pause   Esc keep reviewing")
	default:
		content = m.indexView()
	}
	return tea.NewView(content)
}

func (m *threadBrowser) paint(code int, text string) string {
	if !m.color {
		return text
	}
	return fmt.Sprintf("\x1b[%dm%s\x1b[0m", code, text)
}

func (m *threadBrowser) counts() string {
	var open, resolved, drafts int
	for _, t := range m.threads {
		if t.id != "" {
			if t.effectiveStatus() {
				resolved++
			} else {
				open++
			}
		}
		drafts += t.draftCount()
	}
	return fmt.Sprintf("%d open / %d resolved · %d draft edits", open, resolved, drafts)
}

func (m *threadBrowser) indexView() string {
	var lines []string
	lines = append(lines, m.paint(34, "Review threads")+"   /   "+m.counts(), "")
	if len(m.threads) == 0 {
		lines = append(lines, "No threads. Start one or finish review.")
	}
	size := max(1, m.height-4)
	start := min(max(0, m.selected-size/2), max(0, len(m.threads)-size))
	for i := start; i < min(start+size, len(m.threads)); i++ {
		t := m.threads[i]
		prefix := "  "
		if i == m.selected {
			prefix = "› "
		}
		preview := taskstate.ThreadPreview(ansi.Strip(t.comments[0].body))
		line := ansi.Truncate(prefix+m.threadID(i)+"  "+t.badge()+"  "+preview, m.width, "…")
		if i == m.selected {
			line = m.paint(34, line)
		}
		lines = append(lines, line)
	}
	return strings.Join(append(lines, "", m.paint(36, "↑↓ select   Enter open   n new thread   f finish   p pause")), "\n")
}

func (t browserThread) statusAction() string {
	if t.status != nil {
		return "undo status change"
	}
	if t.resolved {
		return "reopen"
	}
	return "resolve"
}

func (t browserThread) effectiveStatus() bool {
	if t.status != nil {
		return *t.status
	}
	return t.resolved
}

func (t browserThread) draftCount() int {
	count := 0
	if t.status != nil {
		count++
	}
	for _, c := range t.comments {
		if c.draft {
			count++
		}
	}
	return count
}

func (t browserThread) badge() string {
	if t.id == "" {
		return "[draft]"
	}
	status := taskstate.ThreadStatus(t.effectiveStatus())
	if t.status != nil {
		status += " (draft)"
	} else if n := t.draftCount(); n != 0 {
		status += fmt.Sprintf(" +%d draft", n)
	}
	return "[" + status + "]"
}

func (m *threadBrowser) conversationView() string {
	t := m.threads[m.selected]
	header := m.paint(34, m.threadID(m.selected)) + " " + m.paint(m.statusColor(t), t.badge())
	if t.id != "" {
		header += fmt.Sprintf("   /   opened pass %d at %.12s", t.pass, t.revision)
	}
	lines, _ := m.transcript()
	top := min(m.top, max(0, len(lines)-m.transcriptHeight()))
	end := min(top+m.transcriptHeight(), len(lines))
	footer := "↑↓ comment   PgUp/PgDn scroll   r reply   q quote & reply   Esc back"
	if t.id != "" {
		footer += "\ns " + t.statusAction()
	}

	if t.comments[m.comment].draft {
		footer += "   e edit   x remove"
	}
	if m.mode == browserRemove {
		footer = "x confirm removal   Esc keep draft"
		if m.comment == 0 {
			footer += " (removes the entire draft thread)"
		}
	}
	if len(lines) > m.transcriptHeight() {
		footer += fmt.Sprintf("   · lines %d–%d of %d", top+1, end, len(lines))
	}
	return header + "\n\n" + strings.Join(lines[top:end], "\n") + "\n\n" + m.paint(36, footer)
}

func (m *threadBrowser) statusColor(t browserThread) int {
	if t.id == "" || t.status != nil {
		return 36
	}
	if t.resolved {
		return 32
	}
	return 34
}

func (m *threadBrowser) transcriptHeight() int { return max(1, m.height-7) }
func (m *threadBrowser) maxTop() int {
	lines, _ := m.transcript()
	return max(0, len(lines)-m.transcriptHeight())
}

func (m *threadBrowser) moveComment(key string) {
	if key == "up" {
		m.comment = max(0, m.comment-1)
	} else {
		m.comment = min(m.comment+1, len(m.threads[m.selected].comments)-1)
	}
	m.focusComment()
}

func (m *threadBrowser) focusComment() {
	lines, starts := m.transcript()
	start := starts[m.comment]
	end := len(lines)
	if m.comment+1 < len(starts) {
		end = starts[m.comment+1] - 1
	}
	height := m.transcriptHeight()
	if start < m.top || end-start >= height {
		m.top = start
	} else if end > m.top+height {
		m.top = end - height
	}
	m.top = min(m.top, max(0, len(lines)-height))
}

func (m *threadBrowser) transcript() ([]string, []int) {
	var lines []string
	var starts []int
	for i, c := range m.threads[m.selected].comments {
		if i > 0 {
			lines = append(lines, "")
		}
		starts = append(starts, len(lines))
		author := c.author
		if c.draft {
			author += " (draft)"
		}
		comment := wrappedComment(author, c.body, m.width-4)
		for j, line := range comment {
			gutter := "  "
			if i == m.comment {
				gutter = m.paint(34, commentGutter(j, len(comment))) + " "
			}
			lines = append(lines, gutter+line)
		}
	}
	return lines, starts
}

func wrappedComment(author, body string, width int) []string {
	lines := strings.Split(ansi.Wrap(ansi.Strip(author), width, ""), "\n")
	for line := range strings.SplitSeq(ansi.Strip(body), "\n") {
		for wrapped := range strings.SplitSeq(ansi.Wrap(line, width, ""), "\n") {
			lines = append(lines, "  "+wrapped)
		}
	}
	return lines
}

func commentGutter(line, length int) string {
	switch line {
	case 0:
		return "╭"
	case length - 1:
		return "╰"
	default:
		return "│"
	}
}
