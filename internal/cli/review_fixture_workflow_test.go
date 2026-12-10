//go:build integration

package cli_test

import "github.com/hea3ven/orpheus/internal/agent"

func (f *taskWorkflowFixture) reviewers(outcomes ...semanticAgentOutcome) {
	f.t.Helper()
	f.configureAgentProfiles(agent.AgentDefaults{Implementer: "implementer", Reviewer: "reviewer"}, map[string]agent.Profile{
		"implementer": {Command: "unused-implementer"},
		"recorder":    {Command: "unused-implementer"},
		"reviewer":    {Command: "review-agent", Args: []string{"{{session_name}} - {{prompt}}"}},
	})
	for i := range outcomes {
		outcomes[i].review = true
	}
	f.agent.outcomes = append(f.agent.outcomes, outcomes...)
}
func (f *taskWorkflowFixture) repairExitsWithoutCompletion() {
	f.t.Helper()
	f.configureAgentProfiles(agent.AgentDefaults{Implementer: "followup", Reviewer: "reviewer"}, map[string]agent.Profile{"followup": {Command: "followup-agent"}, "reviewer": {Command: "review-agent"}})
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{exitWithoutCompletion: true, captureContext: true})
}

func (f *taskWorkflowFixture) queueAgentReviewApproval() {
	f.t.Helper()
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{review: true, captureContext: true})
}

func fixtureExitCode(code int) *int { return &code }
