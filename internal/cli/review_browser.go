package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/reviewviewer"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

type browserComment struct {
	author, body, action string
	rev                  int
	at                   time.Time
	draft                bool
}

type browserThread struct {
	id                 string
	origin, resolvedAt int
	status             *bool
	comments           []browserComment
	latest             bool
}

type page struct {
	kind         string
	rev          int
	commentIndex int
	thread       *browserThread
	comparison   review.Comparison
	path         string
	option       review.RouteOption
	selected     string
	top          int
	scrolling    bool
}

type diffEvidence struct {
	files []gitmeta.DiffFile
	err   error
}

type threadBrowser struct {
	prompt                     review.ManualStepPrompt
	threads                    []*browserThread
	stack                      []*page
	viewer                     *page
	evidence                   map[review.Comparison]diffEvidence
	ascending, expanded, color bool
	paused                     bool
	width, height              int
	editor                     textarea.Model
	editing                    *browserComment
	warning                    string
	decision                   review.ManualDecision
	route                      work.LimitRoute
}

func newThreadBrowser(p review.ManualStepPrompt, color bool) *threadBrowser {
	m := &threadBrowser{prompt: p, width: 80, height: 24, color: color, evidence: map[review.Comparison]diffEvidence{}}
	for _, t := range p.Threads {
		m.threads = append(m.threads, m.conversation(t))
	}
	root := "timeline"
	if m.readOnly() {
		root = "limit"
	}
	m.stack = []*page{{kind: root}}
	return m
}

// The projection records the preceding pass for an implementer, and the
// reviewed pass for other actors. A reply is never a resolution.
func (m *threadBrowser) conversation(t taskstate.ThreadView) *browserThread {
	thread := &browserThread{id: t.ID, origin: t.OpenedBy.Pass}
	isLatest := func(a taskstate.ThreadAuthor) bool {
		return a.Role == "reviewer" && a.Pass == m.current() && a.StepOccurrence == len(m.prompt.Review.Steps)
	}
	for i, c := range t.Comments {
		rev := c.Author.Pass
		action := "Reply"
		if i == 0 {
			action = "Opened"
		}
		if c.Author.Role == "implementer" {
			rev++
			action = "Reply while preparing"
		}
		thread.latest = thread.latest || isLatest(c.Author)
		thread.comments = append(thread.comments, browserComment{author: c.Author.Label(), rev: rev, action: action, body: c.Body, at: c.At})
	}
	for _, s := range t.Transitions {
		thread.latest = thread.latest || isLatest(s.Author)
		action := "Reopened"
		thread.resolvedAt = 0
		if s.Status == "resolved" {
			action = "Resolved"
			thread.resolvedAt = s.Author.Pass
		}
		thread.comments = append(thread.comments, browserComment{author: s.Author.Label(), action: action, rev: s.Author.Pass, at: s.At})
	}
	slices.SortStableFunc(thread.comments, func(a, b browserComment) int { return a.at.Compare(b.at) })
	return thread
}

func hunkDraftBody(note reviewviewer.Note) string {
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
func quoteThreadComment(c browserComment) string {
	return c.author + " wrote:\n> " + strings.ReplaceAll(c.body, "\n", "\n> ") + "\n\n"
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
func (t browserThread) statusAction() string {
	if t.status != nil {
		return "undo status change"
	}
	if t.resolvedAt > 0 {
		return "reopen"
	}
	return "resolve"
}

func (t browserThread) effectiveStatus() bool {
	if t.status != nil {
		return *t.status
	}
	return t.resolvedAt > 0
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
func (m *threadBrowser) current() int   { return len(m.prompt.Revisions) }
func (m *threadBrowser) readOnly() bool { return len(m.prompt.Routes) > 0 }
func (m *threadBrowser) page() *page    { return m.stack[len(m.stack)-1] }
func (m *threadBrowser) back() {
	if len(m.stack) > 1 {
		m.stack = m.stack[:len(m.stack)-1]
	}
}
func (m *threadBrowser) push(p page) { m.stack = append(m.stack, &p) }
func (m *threadBrowser) drafts() int {
	n := 0
	for _, t := range m.threads {
		n += t.draftCount()
	}
	return n
}
func (m *threadBrowser) Init() tea.Cmd { return nil }

func (m *threadBrowser) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.paused || m.viewer != nil || m.route != "" || m.decision != "" {
		return m, nil
	}
	if size, ok := msg.(tea.WindowSizeMsg); ok {
		if m.width != size.Width || m.height != size.Height {
			for _, frame := range m.stack {
				frame.scrolling = false
			}
			m.width, m.height = max(8, size.Width), max(4, size.Height)
		}
		if m.page().kind == "edit" {
			m.resizeEditor()
		}
		return m, nil
	}
	key := ""
	if k, ok := msg.(tea.KeyPressMsg); ok {
		key = k.String()
	}
	if key == "ctrl+c" || key == "ctrl+d" {
		m.paused = true
		return m, tea.Quit
	}
	if m.page().kind == "edit" {
		return m, m.edit(key, msg)
	}
	if key != "" {
		return m, m.navigate(key)
	}
	return m, nil
}

func (m *threadBrowser) navigate(key string) tea.Cmd {
	p := m.page()
	m.warning = ""
	if key == "left" {
		m.back()
		return nil
	}
	screen := m.layout()
	switch key {
	case "up", "down", "pgup", "pgdown", "home", "end":
		screen.move(p, key)
		return nil
	case "right":
		if row := screen.active(); row != nil {
			return m.open(row.target)
		}
		return nil
	}
	switch p.kind {
	case "pause", "finish", "confirm", "remove":
		return m.confirm(p, key)
	}
	if key == "p" {
		m.push(page{kind: "pause"})
		return nil
	}
	if key == "f" && !m.readOnly() {
		m.push(page{kind: "finish"})
		return nil
	}
	return m.shortcut(p, key, screen)
}

func (m *threadBrowser) shortcut(p *page, key string, screen *reviewScreen) tea.Cmd {
	switch p.kind {
	case "thread":
		if !m.readOnly() {
			return m.threadKey(p, key, screen.index)
		}
	case "timeline":
		switch key {
		case "o":
			p.scrolling = false
			m.ascending = !m.ascending
		case "n":
			if !m.readOnly() {
				return m.compose(nil, nil, "")
			}
		}
	case "revision":
		full, inc, since := m.prompt.Comparisons(p.rev)
		switch key {
		case "d":
			return m.open(page{kind: "patch", comparison: inc})
		case "1":
			return m.open(page{kind: "range", comparison: full})
		case "2":
			if since.From != "" {
				return m.open(page{kind: "range", comparison: since})
			}
		}
		if key == "[" && p.rev > 1 {
			*p = page{kind: "revision", rev: p.rev - 1}
			return nil
		}
		if key == "]" && p.rev < m.current() {
			*p = page{kind: "revision", rev: p.rev + 1}
			return nil
		}
	case "limit":
		if key == "d" {
			full, _, _ := m.prompt.Comparisons(m.current())
			return m.open(page{kind: "patch", comparison: full})
		}
	}
	if key == "i" && (p.kind == "timeline" || p.kind == "limit") {
		m.push(page{kind: "task"})
		return nil
	}
	for _, r := range screen.rows {
		if r.key == key {
			return m.open(r.target)
		}
	}
	return nil
}

func (m *threadBrowser) confirm(p *page, key string) tea.Cmd {
	switch p.kind {
	case "pause":
		if key == "p" {
			m.paused = true
			return tea.Quit
		}

	case "finish":
		if key == "a" && !m.prompt.CheckFollowUp {
			m.decision = review.ManualApprove
			return tea.Quit
		}
		if key == "b" {
			m.decision = review.ManualRequestChanges
			return tea.Quit
		}

	case "confirm":
		if key == "p" {
			m.push(page{kind: "pause"})
		}
		if key == "y" && p.option.Unavailable == "" {
			m.route = p.option.Route
			return tea.Quit
		}

	case "remove":
		if key == "x" {
			m.removeComment()
		}

	}
	return nil
}

func (m *threadBrowser) open(target page) tea.Cmd {
	switch target.kind {
	case "history":
		m.page().scrolling = false
		m.expanded = !m.expanded
	case "patch":
		e := m.diff(target.comparison)
		if e.err != nil || len(e.files) == 0 {
			if m.page().kind != "range" {
				target.kind = "range"
				m.push(target)
			}
			return nil
		}
		m.viewer = &target
		return tea.Quit
	default:
		m.push(target)
	}
	return nil
}

func (m *threadBrowser) diff(c review.Comparison) diffEvidence {
	if e, ok := m.evidence[c]; ok {
		return e
	}
	e := diffEvidence{}
	if m.prompt.Files != nil {
		e.files, e.err = m.prompt.Files(c)
	}
	m.evidence[c] = e
	return e
}

func (m *threadBrowser) showViewer(ctx context.Context, input io.Reader) {
	v := m.viewer
	m.viewer = nil
	notes, err := m.prompt.ViewDiff(ctx, v.comparison, v.path, input)
	if err != nil {
		if errors.Is(err, reviewviewer.ErrHunkSessionUnidentified) || errors.Is(err, reviewviewer.ErrViewerSuspended) {
			m.warning = err.Error()
		} else {
			m.warning = fmt.Sprintf("%s viewer failed: %v", m.prompt.Viewer, err)
		}
		return
	}
	if m.readOnly() {
		return
	}
	before := len(m.threads)
	for _, note := range notes {
		if note.FilePath == "" {
			note.FilePath = v.path
		}
		if body := hunkDraftBody(note); body != "" {
			m.addOpening(fmt.Sprintf("%s\n%s (%s → %s)", body, v.comparison.Name, v.comparison.From, v.comparison.To))
		}
	}
	if len(m.threads) > before {
		m.warning = fmt.Sprintf("Imported %d editable drafts on R%d", len(m.threads)-before, m.current())
	}
}

func (m *threadBrowser) threadKey(p *page, key string, index int) tea.Cmd {
	t := p.thread
	if key == "s" && t.id != "" {
		if t.status != nil {
			t.status = nil
		} else {
			t.status = new(t.resolvedAt == 0)
		}
		return nil
	}
	if key == "r" {
		return m.compose(t, nil, "")
	}
	if index < 0 || index >= len(t.comments) {
		return nil
	}
	c := &t.comments[index]
	if key == "q" && c.body != "" {
		return m.compose(t, nil, quoteThreadComment(*c))
	}
	if c.draft {
		switch key {
		case "e":
			return m.compose(t, c, c.body)
		case "x":
			m.push(page{kind: "remove", thread: t, commentIndex: index})
		}
	}
	return nil
}

func (m *threadBrowser) compose(t *browserThread, c *browserComment, body string) tea.Cmd {
	m.push(page{kind: "edit", thread: t})
	m.editing = c
	m.editor = textarea.New()
	m.editor.SetStyles(textarea.Styles{})
	m.editor.SetVirtualCursor(false)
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
func (m *threadBrowser) edit(key string, msg tea.Msg) tea.Cmd {
	switch key {
	case "ctrl+g":
		m.back()
		m.warning = ""
	case "ctrl+s":
		body := m.editor.Value()
		if strings.TrimSpace(body) == "" {
			m.warning = "A comment cannot be blank."
			return nil
		}
		t := m.page().thread
		m.back()
		m.warning = ""
		switch {
		case m.editing != nil:
			m.editing.body = body
		case t == nil:
			t = m.addOpening(body)
			m.push(page{kind: "thread", thread: t})
		default:
			t.comments = append(t.comments, browserComment{author: "operator", action: "Draft reply", rev: m.current(), draft: true, body: body})
			m.page().scrolling = false
			m.page().selected = fmt.Sprint(len(t.comments) - 1)
		}
	default:
		var cmd tea.Cmd
		m.editor, cmd = m.editor.Update(msg)
		return cmd
	}
	return nil
}
func (m *threadBrowser) addOpening(body string) *browserThread {
	t := &browserThread{origin: m.current(), comments: []browserComment{{author: "operator", action: "Draft opening", rev: m.current(), draft: true, body: body}}}
	m.threads = append(m.threads, t)
	return t
}
func (m *threadBrowser) removeComment() {
	p := m.page()
	m.back()
	t := p.thread
	if p.commentIndex == 0 {
		i := slices.Index(m.threads, t)
		m.threads = slices.Delete(m.threads, i, i+1)
		// The same draft can be on the stack multiple times via revision links.
		for i, frame := range m.stack {
			if frame.thread == t {
				m.stack = m.stack[:i]
				break
			}
		}
		return
	}
	t.comments = slices.Delete(t.comments, p.commentIndex, p.commentIndex+1)
	m.page().scrolling = false
	m.page().selected = fmt.Sprint(min(p.commentIndex, len(t.comments)-1))
}
