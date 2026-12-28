package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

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
