package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

func (m *threadBrowser) counts() string {
	open := 0
	for _, t := range m.threads {
		if !t.effectiveStatus() {
			open++
		}
	}
	return fmt.Sprintf("%d open · %d resolved · %d draft edits", open, len(m.threads)-open, m.drafts())
}
func (m *threadBrowser) timeline(s *reviewScreen) string {
	n := m.current()
	title := "Manual review"
	if m.readOnly() {
		title = "Read only"
	}
	s.text(36, title+" · "+m.prompt.Step.Name+" · "+m.prompt.Identity())
	subject, _, _ := strings.Cut(strings.TrimPrefix(m.prompt.Requirements, "Title: "), "\n")
	s.text(0, ansi.Truncate(screenText(subject), s.width, "…"))
	if h := m.prompt.Review.AgentHandoff; h != nil && h.ManualStep == len(m.prompt.Review.Steps)-1 {
		s.text(33, "Overridden: "+m.prompt.Review.Steps[h.ReviewerStep].Name)
		for _, slot := range h.Skipped {
			s.text(33, "Skipped: "+slot.Name+" ("+string(slot.Kind)+")")
		}
	}
	full, _, since := m.prompt.Comparisons(n)
	m.rangeRow(s, "1", full)
	if since.From != "" {
		m.rangeRow(s, "2", since)
	}
	order := "Newest first ↓"
	if m.ascending {
		order = "Oldest first ↑"
	}
	s.text(36, "\nRevisions   "+m.counts()+"   o "+order)
	m.history(s, n)
	help := "↑↓ select  → open  i task  h history  o order"
	if m.readOnly() {
		return help + "  ← back"
	}
	return help + "  n new thread  f finish  p pause"
}

// Keep the origins of outstanding and recently active conversations, even
// when the rest of their revision range is collapsed.
func (m *threadBrowser) visibleHistory(n, cut int) ([]int, map[int][]*browserThread) {
	if cut == 0 {
		cut = max(1, n-1)
	}
	children := map[int][]*browserThread{}
	for _, t := range m.threads {
		if m.expanded || t.origin >= cut || t.resolvedAt == 0 || t.draftCount() > 0 || slices.ContainsFunc(t.comments, func(c browserComment) bool { return c.rev >= cut }) {
			children[t.origin] = append(children[t.origin], t)
		}
	}
	var visible []int
	for i := 1; i <= n; i++ {
		if m.expanded || i >= cut || len(children[i]) != 0 {
			visible = append(visible, i)
		}
	}
	return visible, children
}

func (m *threadBrowser) history(s *reviewScreen, n int) {
	last := m.prompt.Revisions[n-1].PreviousManual
	visible, children := m.visibleHistory(n, last)
	history := func() {
		label := fmt.Sprintf("Show %d earlier revisions", n-len(visible))
		if m.expanded {
			label = "Collapse history"
		} else if len(visible) == n {
			label = "Show full history"
		}
		s.row("history", "h", label, page{kind: "history"})
	}
	if m.ascending {
		history()
	} else {
		slices.Reverse(visible)
	}
	for index, i := range visible {
		if index > 0 && s.width >= 42 && m.height >= 16 {
			s.text(2, "  │")
		}
		r := m.prompt.Revisions[i-1]
		threads := func() {
			for _, t := range children[i] {
				m.threadRow(s, t, true)
			}
		}
		if !m.ascending {
			slices.Reverse(children[i])
			threads()
		}
		label := fmt.Sprintf("R%d", i)
		if i == n {
			label += " · Current"
		}
		if i == last {
			label += " · Last manual"
		}
		_, increment, _ := m.prompt.Comparisons(i)
		totals := ""
		if s.width >= 58 {
			totals = m.totals(increment)
		}
		label = withExcerpt(label, r.Subject, totals, s.width-4)
		s.branch(fmt.Sprintf("R%d", i), "", label, page{kind: "revision", rev: i}, "● ", 0)
		if m.ascending {
			threads()
		}
	}
	if !m.ascending {
		history()
	}
}

func withExcerpt(label, body, tail string, width int) string {
	if tail != "" {
		tail = "  " + tail
	}
	space := width - ansi.StringWidth(label+tail) - 2
	if space < 4 {
		return label + tail
	}
	preview := ansi.Truncate(taskstate.ThreadPreview(screenText(body)), space, "…")
	if tail != "" {
		preview += strings.Repeat(" ", max(0, space-ansi.StringWidth(preview)))
	}
	return label + "  " + preview + tail
}

func (t *browserThread) badge() string {
	if t.id == "" {
		return "Draft"
	}
	status := "Open"
	if t.resolvedAt > 0 {
		status = fmt.Sprintf("Resolved R%d", t.resolvedAt)
	}
	if t.status != nil {
		if *t.status {
			return status + " → resolve (draft)"
		}
		return status + " → reopen (draft)"
	}
	if t.draftCount() > 0 {
		status += " + draft"
	}
	return status
}
func (m *threadBrowser) threadRow(s *reviewScreen, t *browserThread, tree bool) {
	rail := ""
	if tree {
		rail = "├── "
	}
	code := 33
	if t.resolvedAt > 0 {
		code = 2
	}
	if t.draftCount() > 0 {
		code = 36
	}
	label := strings.TrimSpace(t.id + "  " + t.badge())
	label = withExcerpt(label, t.comments[0].body, "", s.width-2-ansi.StringWidth(rail))
	s.branch(fmt.Sprintf("thread:%p", t), "", label, page{kind: "thread", thread: t}, rail, code)
}

func (m *threadBrowser) revision(s *reviewScreen, n int) string {
	r := m.prompt.Revisions[n-1]
	s.text(36, fmt.Sprintf("R%d · %s · %s", n, r.Commit, r.Status))
	s.text(0, r.Subject)
	if r.Handoff != "" && r.Handoff != r.Commit {
		s.text(33, "Operator-selected commit. Agent completion describes "+r.Handoff)
	}
	full, inc, since := m.prompt.Comparisons(n)
	label := "Open diff · " + inc.Name
	if s.width >= 56 {
		label += "  " + m.totals(inc)
	}
	s.row("increment", "", label, page{kind: "range", comparison: inc})
	if since.From != "" && since.From != inc.From && since.From != full.From {
		m.rangeRow(s, "2", since)
	}
	if full.From != inc.From {
		m.rangeRow(s, "1", full)
	}
	if r.Completion != nil {
		s.row("c", "c", "Agent completion", page{kind: "completion", rev: n})
	}
	m.activity(s, n)
	for i, step := range r.Steps {
		if h := r.HandoffRoute; h != nil && i == h.ManualStep {
			for _, slot := range h.Skipped {
				s.text(2, slot.Name+": skipped (not run)")
			}
		}
		line := step.Name + ": " + string(step.Outcome)
		if step.Verdict != nil {
			line += " · verdict: " + string(step.Verdict.Decision)
		}
		s.text(2, line)
	}
	return "↑↓ select   → open   d diff   ← back   [ older   ] newer"
}

func (m *threadBrowser) activity(s *reviewScreen, n int) {
	groups := make([][]*browserThread, 5)
	for _, t := range m.threads {
		group := len(groups)
		for _, c := range t.comments {
			if c.rev != n {
				continue
			}
			switch c.action {
			case "Resolved":
				group = 0
			case "Opened":
				group = min(group, 1)
			case "Reopened":
				group = min(group, 2)
			default:
				if !c.draft {
					group = min(group, 3)
				}
			}
		}
		if t.draftCount() > 0 && n == m.current() {
			group = min(group, 4)
		}
		if group < len(groups) {
			groups[group] = append(groups[group], t)
		}
	}
	for i, label := range []string{"Addressed in", "Opened on", "Reopened on", "Replies on", "Unsubmitted"} {
		if len(groups[i]) == 0 {
			continue
		}
		if i != 4 {
			label += fmt.Sprintf(" R%d", n)
		}
		s.text(36, "\n"+label)
		for _, t := range groups[i] {
			m.threadRow(s, t, false)
		}
	}
}
func (m *threadBrowser) completion(s *reviewScreen, n int) {
	r := m.prompt.Revisions[n-1]
	c := r.Completion
	s.text(36, fmt.Sprintf("R%d · Agent completion · %s", n, r.Handoff))
	if r.Handoff != r.Commit {
		s.text(33, "Not the operator-selected commit "+r.Commit)
	}
	s.text(0, c.CommitSubject+"\n\n"+c.CommitBody)
	s.text(36, "\nTechnical explanation")
	s.text(0, c.TechnicalExplanation)
}
func (m *threadBrowser) transcript(s *reviewScreen, p *page) string {
	t := p.thread
	var trail []string
	for _, c := range t.comments {
		if !c.draft {
			trail = append(trail, fmt.Sprintf("%s R%d", c.action, c.rev))
		}
	}
	s.text(36, t.id+"  "+t.badge())
	s.text(2, strings.Join(trail, " → "))
	for i, c := range t.comments {
		label := fmt.Sprintf("%s R%d · %s", c.action, c.rev, c.author)
		if c.body != "" {
			label += "\n" + c.body
		}
		s.row(fmt.Sprint(i), "", label, page{kind: "revision", rev: c.rev})
	}
	if t.status != nil {
		s.row("status", "", fmt.Sprintf("Draft %s R%d · operator", taskstate.ThreadStatus(*t.status), m.current()), page{kind: "revision", rev: m.current()})
	}
	help := "↑↓ event  → revision  ← back"
	if m.readOnly() {
		return help + "  Read only"
	}
	help += "  r reply  q quote"
	if t.id != "" {
		help += "  s " + t.statusAction()
	}
	if t.draftCount() > 0 {
		help += "  e edit  x remove"
	}
	return help + "  f finish  p pause"
}
func (m *threadBrowser) limit(s *reviewScreen) string {
	s.text(33, "Repair loop limit · "+m.prompt.Identity())
	s.text(0, fmt.Sprintf("%s sent R%d back after %s. No new skips or approval.", m.prompt.Step.Name, m.current(), countLabel(m.prompt.Repairs, "repair")))
	s.text(36, "\nLatest threads · "+m.prompt.Step.Name)
	latest := false
	for i := len(m.threads) - 1; i >= 0; i-- {
		if t := m.threads[i]; t.latest {
			latest = true
			m.threadRow(s, t, false)
		}
	}
	if !latest {
		s.text(2, "No thread activity from this step.")
	}
	s.row("threads", "t", "All threads", page{kind: "threads"})
	s.row("timeline", "v", "Review timeline", page{kind: "timeline"})
	s.text(36, "\nWhat should run next?")
	for i, opt := range m.prompt.Routes {
		key := fmt.Sprint(i + 1)
		summary := fmt.Sprintf("%s · %s · %d skipped", opt.Label, opt.Next, len(opt.Skipped))
		if opt.Unavailable != "" {
			summary = fmt.Sprintf("%s · Unavailable: %s", opt.Label, opt.Unavailable)
		}
		s.row(key, key, summary, page{kind: "confirm", option: opt})
	}
	return "↑↓ select   → open   i task   d full diff   p pause"
}

func (m *threadBrowser) totals(c review.Comparison) string {
	e := m.diff(c)
	if e.err != nil {
		return "Unavailable"
	}
	var a, d int
	for _, f := range e.files {
		a += f.Added
		d += f.Deleted
	}
	return fmt.Sprintf("%s  +%d −%d", countLabel(len(e.files), "file"), a, d)
}
func (m *threadBrowser) rangeRow(s *reviewScreen, key string, c review.Comparison) {
	label := c.Name
	if s.width >= 56 {
		label += "  " + m.totals(c)
	}
	s.row(key, key, label, page{kind: "range", comparison: c})
}
func (m *threadBrowser) comparison(s *reviewScreen, c review.Comparison) string {
	s.text(36, c.Name)
	s.text(0, c.From+" → "+c.To)
	e := m.diff(c)
	if e.err != nil {
		s.text(33, "Comparison unavailable: "+e.err.Error())
		return "↑↓ scroll   ← back"
	}
	if len(e.files) == 0 {
		s.text(2, "No changes between these commits.")
		return "← back"
	}
	s.text(0, m.totals(c))
	s.row("patch", "d", "Open full diff · "+m.prompt.Viewer, page{kind: "patch", comparison: c})
	for _, f := range e.files {
		stat := fmt.Sprintf("+%d −%d", f.Added, f.Deleted)
		if f.Binary {
			stat = "binary"
		}
		s.row("file:"+f.Path, "", stat+"  "+f.Path, page{kind: "patch", comparison: c, path: f.Path})
	}
	return "↑↓ file   → view   d full diff   ← back"
}
