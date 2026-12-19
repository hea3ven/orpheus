package cli

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// A selectable row spans physical lines. Page state stores the logical ID,
// not an offset into a particular width, sort order or expansion state.
type screenRow struct {
	id, key    string
	start, end int
	target     page
}
type reviewScreen struct {
	width, height, index int
	lines, footer        []string
	rows                 []screenRow
	color                bool
}

func screenText(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return ' '
		}
		return r
	}, ansi.Strip(s))
}
func (s *reviewScreen) paint(code int, text string) string {
	if !s.color || code == 0 {
		return text
	}
	return fmt.Sprintf("\x1b[%dm%s\x1b[0m", code, text)
}
func (s *reviewScreen) text(code int, value string) {
	for _, line := range strings.Split(ansi.Wrap(screenText(value), s.width, ""), "\n") {
		s.lines = append(s.lines, s.paint(code, line))
	}
}
func (s *reviewScreen) row(id, key, label string, target page) {
	s.branch(id, key, label, target, "", 0)
}
func (s *reviewScreen) branch(id, key, label string, target page, rail string, code int) {
	start := len(s.lines)
	prefix := rail
	if key != "" {
		label = key + "  " + label
	}
	width := max(1, s.width-2-ansi.StringWidth(rail))
	for _, line := range strings.Split(ansi.Wrap(screenText(label), width, ""), "\n") {
		s.lines = append(s.lines, s.paint(2, prefix)+s.paint(code, line))
		if rail != "" {
			prefix = "│" + strings.Repeat(" ", ansi.StringWidth(rail)-1)
		}
	}
	s.rows = append(s.rows, screenRow{id: id, key: key, start: start, end: len(s.lines), target: target})
}
func (s *reviewScreen) active() *screenRow {
	if s.index < 0 {
		return nil
	}
	return &s.rows[s.index]
}
func (s *reviewScreen) focus(p *page) {
	s.index = slices.IndexFunc(s.rows, func(r screenRow) bool { return r.id == p.selected })
	if s.index < 0 && len(s.rows) > 0 {
		s.index = 0
		p.scrolling = false
	}
	if row := s.active(); row != nil && !p.scrolling {
		p.selected = row.id
		if row.end-row.start <= s.height {
			p.top = max(row.end-s.height, min(p.top, row.start))
		} else if p.top >= row.end || p.top+s.height <= row.start {
			p.top = row.start
		}
	}
	p.top = max(0, min(p.top, len(s.lines)-s.height))
}
func (s *reviewScreen) move(p *page, key string) {
	row := s.active()
	last := max(0, len(s.lines)-s.height)
	// Free scrolling reaches the title and trailing evidence even when they
	// are taller than the viewport. Only changing rows should snap to a row.
	p.scrolling = true
	switch key {
	case "down":
		if row == nil || row.end > p.top+s.height || s.index == len(s.rows)-1 {
			p.top = min(last, p.top+1)
			return
		}
		next := s.rows[s.index+1]
		p.scrolling = false
		p.selected = next.id
		if next.end-next.start > s.height {
			p.top = next.start
		}
	case "up":
		if row == nil || row.start < p.top || s.index == 0 {
			p.top = max(0, p.top-1)
			return
		}
		prev := s.rows[s.index-1]
		p.scrolling = false
		p.selected = prev.id
		if prev.end-prev.start > s.height {
			p.top = prev.end - s.height
		}
	default:
		switch key {
		case "home":
			p.top = 0
		case "end":
			p.top = last
		case "pgup":
			p.top = max(0, p.top-max(1, s.height-1))
		case "pgdown":
			p.top = min(last, p.top+max(1, s.height-1))
		}
		if len(s.rows) == 0 {
			return
		}
		index := 0
		if key == "end" {
			index = len(s.rows) - 1
		} else if key != "home" {
			for index < len(s.rows)-1 && s.rows[index].end <= p.top {
				index++
			}
		}
		p.selected = s.rows[index].id
	}
}

func (m *threadBrowser) View() tea.View {
	p := m.page()
	var content string
	if p.kind == "edit" {
		help := "Ctrl+S save draft   Ctrl+G cancel"
		if m.width < 34 {
			help = "^S save  ^G cancel"
		}
		content = ansi.Truncate("Comment draft", m.width, "…") + "\n" + m.editor.View() + "\n" + ansi.Truncate(m.warning, m.width, "…") + "\n" + ansi.Truncate(help, m.width, "…")
	} else {
		content = m.layout().render(p.top)
	}
	v := tea.NewView(content)
	v.AltScreen = true
	if p.kind == "edit" {
		v.Cursor = m.editor.Cursor()
		v.Cursor.Y++
	}
	return v
}

func (s *reviewScreen) render(top int) string {
	row := s.active()
	lines := make([]string, s.height)
	for i := range lines {
		n := top + i
		if n >= len(s.lines) {
			break
		}
		line := s.lines[n]
		if row != nil && n >= row.start && n < row.end {
			mark := "│ "
			if n == row.start {
				mark = "› "
			}
			line = s.paint(36, mark) + line
		} else if slices.ContainsFunc(s.rows, func(r screenRow) bool { return n >= r.start && n < r.end }) {
			line = "  " + line
		}
		lines[i] = line
	}
	return strings.Join(append(lines, s.footer...), "\n")
}

func (m *threadBrowser) layout() *reviewScreen {
	s := &reviewScreen{width: m.width, color: m.color}
	p := m.page()
	help := "↑↓ scroll   ← back"
	switch p.kind {
	case "timeline":
		help = m.timeline(s)
	case "revision":
		help = m.revision(s, p.rev)
	case "range":
		help = m.comparison(s, p.comparison)
	case "thread":
		help = m.transcript(s, p)
	case "task":
		s.text(36, m.prompt.TaskID())
		s.text(0, m.prompt.Requirements)
	case "completion":
		m.completion(s, p.rev)
	case "limit":
		help = m.limit(s)
	case "threads":
		s.text(36, "All threads · read only")
		for _, t := range m.threads {
			m.threadRow(s, t, false)
		}
		help = "↑↓ select   → open   ← back"
	default:
		help = m.question(s, p)
	}
	if m.warning != "" {
		s.footer = append(s.footer, s.paint(33, ansi.Truncate(strings.Join(strings.Fields(screenText(m.warning)), " "), m.width, "…")))
	}
	for _, line := range strings.Split(ansi.Wrap(help, m.width, ""), "\n") {
		if len(s.footer) >= m.height-2 {
			break
		}
		s.footer = append(s.footer, s.paint(36, line))
	}
	s.height = max(1, m.height-len(s.footer))
	s.focus(p)
	return s
}

func (m *threadBrowser) question(s *reviewScreen, p *page) string {
	var help string
	switch p.kind {
	case "confirm":
		if p.option.Unavailable != "" {
			s.text(33, p.option.Label+" (unavailable)")
			s.text(0, m.prompt.Identity())
			s.text(33, p.option.Unavailable)
			s.text(0, "Restore the follow-up review pipeline to repair, or choose another route.")
			help = "← back   p pause"
			break
		}
		s.text(33, p.option.Label+"?")
		s.text(0, m.prompt.Identity())
		s.text(0, "Next: "+p.option.Next)
		skipped := "none"
		if len(p.option.Skipped) > 0 {
			skipped = strings.Join(p.option.Skipped, ", ")
		}
		s.text(0, "Skipped: "+skipped)
		s.text(0, m.prompt.Step.Name+"’s Send back stays in history. This does not approve the revision.")
		help = "y confirm route   ← cancel   p pause"
	case "finish":
		s.text(36, "Finish · full revision · "+m.prompt.Identity())
		s.text(0, m.counts())
		help = "a Approve   b Send back   ← cancel"
		if m.prompt.CheckFollowUp {
			s.text(33, "Kept check failure requires follow-up.")
			help = "b Send back   ← cancel"
		} else {
			s.text(0, "Approve → "+m.prompt.Next)
		}
		s.text(0, "Send back → repair, then restart review at step one")
	case "pause":
		s.text(33, fmt.Sprintf("Pause %s? Discard %d draft edits and leave this decision unanswered.", m.prompt.Identity(), m.drafts()))
		help = "p confirm pause   ← cancel"
	case "remove":
		what := "draft comment"
		if p.commentIndex == 0 {
			what = "entire draft thread"
		}
		s.text(33, "Remove this "+what+"?")
		help = "x remove   ← cancel"
	}
	return help
}
