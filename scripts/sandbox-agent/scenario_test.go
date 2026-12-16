package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestCurrentInvocationResolvesRepairAndReviewSelectors(t *testing.T) {
	lookup := func(task string) ([]byte, error) {
		require.Equal(t, "demo-42", task)
		return []byte(`{"phase":"implementation","phase_number":4,"phase_attempt":2}`), nil
	}
	t.Setenv("ORPHEUS_AGENT_PURPOSE", "implementation")
	t.Setenv("ORPHEUS_PHASE", "3")
	repair, err := currentInvocation("demo-42", lookup)
	require.NoError(t, err)
	require.Equal(t, selector{purpose: "implementation", attempt: "2"}, repair)

	t.Setenv("ORPHEUS_AGENT_PURPOSE", "review")
	t.Setenv("ORPHEUS_PHASE", "6")
	t.Setenv("ORPHEUS_REVIEW_ATTEMPT", "3")
	t.Setenv("ORPHEUS_REVIEW_STEP", "API-Review")
	t.Setenv("ORPHEUS_STEP_INDEX", "1")
	review, err := currentInvocation("demo-42", lookup)
	require.NoError(t, err)
	require.Equal(t, selector{purpose: "review", attempt: "3", step: "API-Review"}, review)
}

func TestScenarioSelectsOneListByAttemptThenReviewStep(t *testing.T) {
	s, err := parseScenario(strings.NewReader(`
implementation:
  default: [done]
  2: [{exit: 7}]
review:
  default:
    default: [approve]
    steps:
      style: [send-back]
  1:
    default: [{exit: 0}]
    steps:
      correctness:
        - open-thread: "Fix the example."
        - send-back
`))
	require.NoError(t, err)
	for _, tc := range []struct {
		invocation selector
		want       []action
	}{
		{selector{"implementation", "2", ""}, []action{{"exit", "7"}}},
		{selector{"implementation", "1", ""}, []action{{"done", ""}}},
		{selector{"review", "1", "correctness"}, []action{{"open-thread", "Fix the example."}, {"send-back", ""}}},
		{selector{"review", "1", "style"}, []action{{"exit", "0"}}},
		{selector{"review", "2", "style"}, []action{{"send-back", ""}}},
		{selector{"review", "2", "correctness"}, []action{{"approve", ""}}},
	} {
		_, actions, err := s.selectActions(tc.invocation)
		require.NoError(t, err)
		require.Equal(t, tc.want, actions, tc.invocation.String())
	}
}

func TestScenarioReportsUnmatchedReviewStep(t *testing.T) {
	s, err := parseScenario(strings.NewReader(`review: {1: {steps: {style: [approve]}}}`))
	require.NoError(t, err)
	_, _, err = s.selectActions(selector{"review", "1", "correctness"})
	require.ErrorContains(t, err, "no instructions match review.1.steps.correctness")
}

func TestScenarioRejectsInvalidInstructionsBeforeExecution(t *testing.T) {
	for _, tc := range []struct{ input, problem string }{
		{`implementation: {default: [done], 2: [finish]}`, `unknown action "finish"`},
		{`implementation: {0: [done]}`, "positive attempt"},
		{`review:
  default: [approve]
  null: [send-back]`, "line 3: null mapping key"},
		{`review: {1: {step: [approve]}}`, `unknown field "step"`},
		{`review: {default: [approve], default: [send-back]}`, "already defined"},
		{`review: {1: []}`, "nonempty action list"},
		{`review: {default: [{open-thread: " "}]}`, "nonblank text"},
		{`implementation: {1: [{exit: 256}]}`, "0 to 255"},
		{`implementation: {1: [{sleep: -1s}]}`, "duration"},
		{`implementation: {1: [{edit-file: ../notes.md}]}`, "relative checkout file"},
		{`implementation: {1: [{delete-file: /notes.md}]}`, "relative checkout file"},
		{`implementation: {1: [{delete-file: .Git}]}`, "relative checkout file"},
		{`implementation: {1: [{edit-file: nested/.git/config}]}`, "relative checkout file"},
	} {
		_, err := parseScenario(strings.NewReader(tc.input))
		require.ErrorContains(t, err, tc.problem, tc.input)
	}
}

func TestFileActionsCreateAppendAndDeleteOnlyInsideCheckout(t *testing.T) {
	dir := testutil.CanonicalTempDir(t)
	checkout := filepath.Join(dir, "checkout")
	require.NoError(t, os.Mkdir(checkout, 0o700))
	require.NoError(t, os.Symlink("..", filepath.Join(checkout, "outside")))
	original := filepath.Join(dir, "notes.md")
	require.NoError(t, os.WriteFile(original, []byte("original"), 0o600))
	root, err := os.OpenRoot(checkout)
	require.NoError(t, err)
	defer func() { require.NoError(t, root.Close()) }()

	notes := filepath.Join(checkout, "notes.md")
	add := action{"add-file", "notes.md"}
	require.NoError(t, add.changeFile(root, "demo-1"))
	data, err := os.ReadFile(notes)
	require.NoError(t, err)
	require.Equal(t, "- Simulated implementation for demo-1\n", string(data))

	require.ErrorIs(t, add.changeFile(root, "demo-2"), os.ErrExist)
	edit := action{"edit-file", "notes.md"}
	require.NoError(t, edit.changeFile(root, "demo-2"))
	data, err = os.ReadFile(notes)
	require.NoError(t, err)
	require.Equal(t, "- Simulated implementation for demo-1\n- Simulated implementation for demo-2\n", string(data))

	remove := action{"delete-file", "notes.md"}
	require.NoError(t, remove.changeFile(root, "demo-2"))
	require.NoFileExists(t, notes)

	for _, a := range []action{{"add-file", "outside/new"}, {"edit-file", "outside/notes.md"}, {"delete-file", "outside/notes.md"}} {
		require.Error(t, a.changeFile(root, "demo-1"), a.name)
	}
	require.NoFileExists(t, filepath.Join(dir, "new"))
	data, err = os.ReadFile(original)
	require.NoError(t, err)
	require.Equal(t, "original", string(data))
}
