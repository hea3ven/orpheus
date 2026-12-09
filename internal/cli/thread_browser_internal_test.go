package cli

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestThreadBrowserSelectedCommentQuoteAndDraftControls(t *testing.T) {
	const opening = "First comment wraps across lines.\n\nLast source line."
	m := newThreadBrowser(review.ManualStepPrompt{Threads: []taskstate.ThreadView{{
		ThreadSummary: taskstate.ThreadSummary{ID: "T-01", Status: "open"},
		OpenedBy:      taskstate.ThreadAuthor{Role: "reviewer", Step: "correctness", Pass: 1}, Revision: "reviewed-commit",
		Comments: []taskstate.ThreadComment{
			{Author: taskstate.ThreadAuthor{Role: "reviewer", Step: "correctness", Pass: 1}, Body: opening},
			{Author: taskstate.ThreadAuthor{Role: "implementer", Pass: 1, ImplementationAttempt: 2}, Body: "Most recent reply"},
		},
	}}}, false)
	m.Update(tea.WindowSizeMsg{Width: 24, Height: 16})
	browserKeys(m, tea.KeyEnter)
	lines, _ := m.transcript()
	assert.Contains(t, strings.Join(lines, "\n"), "\n│   \n")
	assert.Contains(t, strings.Join(lines, "\n"), "╰   Last source line.")
	browserKeys(m, tea.KeyDown, tea.KeyPgUp, 'q')
	assert.Equal(t, "implementer wrote:\n> Most recent reply\n\n", m.editor.Value())
	browserKeys(m, tea.KeyEscape, tea.KeyUp, 'q')
	assert.Equal(t, "agent / correctness wrote:\n> First comment wraps across lines.\n> \n> Last source line.\n\n", m.editor.Value())
	m.Update(tea.PasteMsg{Content: "My reply.\n\n```go\nf()\n```"})
	browserControl(m, 's')
	browserKeys(m, 's', 's', 's')
	browserKeys(m, 'e')
	m.editor.SetValue("   \n")
	browserControl(m, 's')
	assert.Contains(t, m.View().Content, "cannot be blank")
	browserKeys(m, tea.KeyEscape, tea.KeyEscape, 'f', 'a')
	assert.Equal(t, review.ManualApprove, m.decision)
	edits := m.edits()
	require.Len(t, edits.Updates, 1)
	assert.Equal(t, "T-01", edits.Updates[0].ID)
	assert.Equal(t, new(true), edits.Updates[0].Resolved)
	assert.Equal(t, []string{"agent / correctness wrote:\n> First comment wraps across lines.\n> \n> Last source line.\n\nMy reply.\n\n```go\nf()\n```"}, edits.Updates[0].Replies)
}

func TestThreadBrowserEditsAndRemovesHunkDraftsIndependently(t *testing.T) {
	m := newThreadBrowser(review.ManualStepPrompt{HunkNotes: []review.HunkNote{
		{Body: "Keep this", FilePath: "app.go", OldRange: []int{3, 5}, NewRange: []int{4}},
		{Body: "Remove me", FilePath: "README.md"},
	}}, false)
	assert.Equal(t, [][]string{{"Keep this\n\napp.go (old lines 3-5; new line 4)"}, {"Remove me\n\nREADME.md"}}, m.edits().Openings)
	browserKeys(m, tea.KeyEnter, 'e')
	m.editor.SetValue("Edited note\n\napp.go")
	browserControl(m, 's')
	browserKeys(m, tea.KeyEscape, tea.KeyDown, tea.KeyEnter, 'x', tea.KeyEscape)
	require.Len(t, m.edits().Openings, 2, "canceling a removal keeps both drafts")
	browserKeys(m, 'x', 'x', 'p', tea.KeyEscape, 'f', 'a')
	assert.Equal(t, review.ManualApprove, m.decision)
	assert.Equal(t, [][]string{{"Edited note\n\napp.go"}}, m.edits().Openings)
}

func TestThreadBrowserFinishRequiresExplicitContinueForAgentHandoff(t *testing.T) {
	for _, tc := range []struct {
		name          string
		steps         []taskstate.ReviewStep
		checkFollowUp bool
		accept        rune
		reject        []rune
		shown         string
		hidden        []string
		want          review.ManualDecision
	}{
		{
			name: "handoff", steps: []taskstate.ReviewStep{{Name: "correctness"}, {Name: "inspect"}},
			accept: 'c', reject: []rune{'a'}, shown: "c Continue", hidden: []string{"a Approve"}, want: review.ManualContinue,
		},
		{
			name: "later sign-off", steps: []taskstate.ReviewStep{
				{Name: "correctness", Outcome: work.StepOverridden}, {Name: "inspect", Outcome: work.StepPassed},
				{Name: "suffix-check", Outcome: work.StepPassed}, {Name: "sign-off", Outcome: work.StepPending},
			},
			accept: 'a', reject: []rune{'c'}, shown: "a Approve", hidden: []string{"c Continue"}, want: review.ManualApprove,
		},
		{
			name: "kept failed check", checkFollowUp: true,
			steps:  []taskstate.ReviewStep{{Name: "checks", Outcome: work.StepFailed}, {Name: "repair-assessment", Outcome: work.StepPending}},
			accept: 'b', reject: []rune{'a', 'c'}, shown: "b Send back", hidden: []string{"a Approve", "c Continue"}, want: review.ManualRequestChanges,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompt := review.ManualStepPrompt{Review: taskstate.ReviewAttempt{Steps: tc.steps}, CheckFollowUp: tc.checkFollowUp}
			if !tc.checkFollowUp {
				prompt.Review.AgentHandoff = &taskstate.ReviewHandoff{AgentReviewHandoff: work.AgentReviewHandoff{ReviewerStep: 0, ManualStep: 1}}
			}
			m := newThreadBrowser(prompt, false)
			browserKeys(m, 'f')
			for _, key := range tc.reject {
				_, cmd := m.Update(tea.KeyPressMsg{Code: key, Text: string(key)})
				assert.Nil(t, cmd, "%c leaves Finish open", key)
				assert.Empty(t, m.decision, "%c does not accept the assessment", key)
			}
			assert.Contains(t, m.View().Content, tc.shown)
			for _, choice := range tc.hidden {
				assert.NotContains(t, m.View().Content, choice)
			}
			if tc.want == review.ManualContinue {
				assert.Contains(t, m.View().Content, "accepts any displayed skips")
			}

			_, cmd := m.Update(tea.KeyPressMsg{Code: tc.accept, Text: string(tc.accept)})
			require.NotNil(t, cmd, "the offered key must finish the browser assessment")
			assert.IsType(t, tea.QuitMsg{}, cmd())
			assert.Equal(t, tc.want, m.decision)
		})
	}
}

func browserKeys(m *threadBrowser, keys ...rune) {
	for _, key := range keys {
		data := tea.Key{Code: key}
		if key >= 'a' && key <= 'z' {
			data.Text = string(key)
		}
		m.Update(tea.KeyPressMsg(data))
	}
}

func browserControl(m *threadBrowser, key rune) {
	m.Update(tea.KeyPressMsg(tea.Key{Code: key, Mod: tea.ModCtrl}))
}
