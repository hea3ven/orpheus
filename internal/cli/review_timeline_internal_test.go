package cli

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
)

func TestTimelineFollowsRecordedActivityAcrossTheHistoryCutoff(t *testing.T) {
	author := func(n int) taskstate.ThreadAuthor {
		return taskstate.ThreadAuthor{Role: "reviewer", Pass: n, Step: "checks"}
	}
	thread := func(id string, origin, resolution int) taskstate.ThreadView {
		v := taskstate.ThreadView{ThreadSummary: taskstate.ThreadSummary{ID: id}, OpenedBy: author(origin), Comments: []taskstate.ThreadComment{{Author: author(origin), Body: "Opening " + id[2:]}}}
		if resolution > 0 {
			v.Transitions = []taskstate.ThreadTransition{{Author: author(resolution), Status: "resolved"}}
		}
		return v
	}
	p := review.ManualStepPrompt{Baseline: "base", Revisions: []review.Revision{
		{Number: 1, Subject: "Oldest"}, {Number: 2, Subject: "Older outstanding"}, {Number: 3, Subject: "Older activity"},
		{Number: 4, Subject: "Quiet"}, {Number: 5, Subject: "Manual", Commit: "five"}, {Number: 6, Subject: "Changes", Commit: "six"},
		{Number: 7, Subject: "Repair", Commit: "seven", PreviousManual: 5, Completion: &work.Completion{CommitBody: "Repair details", TechnicalExplanation: "Why this works"}},
	}, Threads: []taskstate.ThreadView{thread("T-01", 1, 2), thread("T-02", 2, 0), thread("T-03", 3, 6), thread("T-07", 5, 0), thread("T-08", 6, 7), thread("T-09", 6, 0)}}
	p.Threads[1].Comments = append(p.Threads[1].Comments, taskstate.ThreadComment{Author: taskstate.ThreadAuthor{Role: "implementer", Pass: 5}, Body: "Fixed in prose only"})
	m := newThreadBrowser(p, false)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 32})
	screen := m.View().Content
	assert.NotContains(t, screen, "T-01")
	assert.NotContains(t, screen, "Quiet")
	assert.Contains(t, screen, "Show 2 earlier revisions")
	assert.Contains(t, screen, "T-02  Open")
	assert.Contains(t, screen, "T-03  Resolved R6")
	assert.Contains(t, screen, "R5 · Last manual")
	assert.Equal(t, 1, strings.Count(screen, "T-08"))
	assert.Regexp(t, "(?s)R7 · Current.*T-09.*T-08  Resolved R7.*● R6.*T-07  Open", screen)
	browserKeys(m, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyDown, 'o', 'h')
	screen = m.View().Content
	assert.Regexp(t, "(?s)Oldest.*T-01.*● R6.*› ├── T-08.*T-09.*R7 · Current", screen)
	browserKeys(m, 'h', 'o', tea.KeyRight, tea.KeyDown)
	event := m.View().Content
	assert.Contains(t, event, "› Resolved R7")
	browserKeys(m, tea.KeyRight)
	assert.Regexp(t, "(?s)Addressed in R7.*T-08", m.View().Content)
	browserKeys(m, 'c')
	assert.Contains(t, m.View().Content, "Repair details")
	assert.Contains(t, m.View().Content, "Why this works")
	browserKeys(m, tea.KeyLeft, '[')
	detail := m.View().Content
	assert.Regexp(t, "(?s)Addressed in R6.*T-03.*Opened on R6.*T-08.*T-09.*Replies on R6.*T-02  Open", detail)
	assert.NotContains(t, detail, "Fixed in prose")
	browserKeys(m, tea.KeyLeft)
	assert.Equal(t, event, m.View().Content)
	browserKeys(m, tea.KeyLeft)
	assert.Contains(t, m.View().Content, "› ├── T-08")
}

func TestThreadBrowserScrollAndReturnOnNarrowTerminal(t *testing.T) {
	a := taskstate.ThreadAuthor{Role: "operator", Pass: 1}
	m := newThreadBrowser(review.ManualStepPrompt{Revisions: []review.Revision{{Number: 1, Subject: strings.Repeat("long subject ", 35)}}, Threads: []taskstate.ThreadView{{ThreadSummary: taskstate.ThreadSummary{ID: "T-01"}, OpenedBy: a, Comments: []taskstate.ThreadComment{
		{Author: a, Body: strings.Repeat("wide 界 text\n", 24) + "Last paragraph"}, {Author: a, Body: "Next event"},
	}}}}, false)
	m.Update(tea.WindowSizeMsg{Width: 24, Height: 10})
	browserKeys(m, tea.KeyDown, tea.KeyRight, tea.KeyPgDown, tea.KeyDown)
	before := m.View().Content
	assert.NotContains(t, before, "Next event")
	assert.Contains(t, before, "wide 界 text")
	assert.NotContains(t, before, "\x1b")
	for _, line := range strings.Split(before, "\n") {
		assert.LessOrEqual(t, ansi.StringWidth(line), 24)
	}
	browserKeys(m, tea.KeyRight, tea.KeyHome)
	assert.Contains(t, m.View().Content, "R1 ·")
	browserKeys(m, tea.KeyLeft)
	assert.Equal(t, before, m.View().Content)
	for range 30 {
		if strings.Contains(m.View().Content, "Last paragraph") {
			break
		}
		browserKeys(m, tea.KeyDown)
	}
	assert.Contains(t, m.View().Content, "Last paragraph")
	browserKeys(m, tea.KeyDown)
	assert.Contains(t, m.View().Content, "› Reply R1")
	m.Update(tea.WindowSizeMsg{Width: 32, Height: 12})
	assert.Contains(t, m.View().Content, "› Reply R1")
}

func TestThreadBrowserColorRenderingAndNoColorPresence(t *testing.T) {
	assert.False(t, (&invocationDependencies{environment: map[string]string{}}).noColor())
	assert.True(t, (&invocationDependencies{environment: map[string]string{"NO_COLOR": ""}}).noColor(), "empty NO_COLOR must disable color by presence")
	assert.True(t, (&invocationDependencies{environment: map[string]string{"NO_COLOR": "1"}}).noColor())

	author := taskstate.ThreadAuthor{Role: "reviewer", Pass: 1, Step: "checks"}
	p := review.ManualStepPrompt{
		Step:      review.Step{Name: "inspect"},
		Baseline:  "base",
		Revisions: []review.Revision{{Number: 1, Commit: "abcdef1", Subject: strings.Repeat("long subject ", 10)}},
		Threads: []taskstate.ThreadView{
			{ThreadSummary: taskstate.ThreadSummary{ID: "T-01"}, OpenedBy: author, Comments: []taskstate.ThreadComment{{Author: author, Body: "Open concern"}}},
			{ThreadSummary: taskstate.ThreadSummary{ID: "T-02"}, OpenedBy: author, Comments: []taskstate.ThreadComment{{Author: author, Body: "Resolved concern"}}, Transitions: []taskstate.ThreadTransition{{Author: author, Status: "resolved"}}},
		},
	}
	plain := newThreadBrowser(p, false)
	colored := newThreadBrowser(p, true)
	for _, b := range []*threadBrowser{plain, colored} {
		b.warning = "viewer suspended; returned to review"
		b.Update(tea.WindowSizeMsg{Width: 28, Height: 12})
	}
	plainOut := plain.View().Content
	coloredOut := colored.View().Content
	assert.NotContains(t, plainOut, "\x1b")
	assert.Contains(t, coloredOut, "\x1b[36m")
	assert.Contains(t, coloredOut, "\x1b[33m")
	assert.Contains(t, coloredOut, "\x1b[2m")
	assert.Contains(t, coloredOut, "\x1b[0m")
	assert.Equal(t, plainOut, ansi.Strip(coloredOut), "color painting must not alter visible text or layout")
	for _, line := range strings.Split(coloredOut, "\n") {
		assert.LessOrEqual(t, ansi.StringWidth(line), 28)
	}
}
