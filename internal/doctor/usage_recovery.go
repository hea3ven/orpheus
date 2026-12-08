package doctor

import (
	"strings"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
)

// UsageDiagnosis separates what the operator can see from facts safe to write.
// For example, a cost-only match can identify a session without establishing
// new token counts, and an ambiguous row can carry a durable ambiguity marker.
type UsageDiagnosis struct {
	Row        Row
	Supplement *taskstate.RecordRunUsageOptions
}

// AssessObservedUsage interprets session evidence for an execution with a telemetry gap.
// The caller selects the launch window and checks whether the observed session
// agrees with the recorded identity. No execution or observation is modified.
func AssessObservedUsage(execution taskstate.AgentExecution, observation taskstate.RecordRunUsageOptions, sessionAgrees bool) *UsageDiagnosis {
	switch strings.TrimSpace(execution.Harness) {
	case "pi":
		return diagnosePiRecovery(execution, observation, sessionAgrees)
	case "codex":
		if observation.Session != nil && !sessionAgrees {
			return unknownUsage(execution, "codex_session_recovery_conflicts_with_recorded_session")
		}
	}
	return diagnoseMatchedUsage(execution, observation)
}

func diagnosePiRecovery(execution taskstate.AgentExecution, observation taskstate.RecordRunUsageOptions, sessionAgrees bool) *UsageDiagnosis {
	if ambiguous := diagnosePiSessionAmbiguity(execution, observation); ambiguous != nil {
		return ambiguous
	}
	unverifiedZero := agent.UnverifiedZeroUsageReason(execution)
	missingCostOnly := missingPiCostOnly(execution)
	costOnly := missingCostOnly || unverifiedZero != "" || observation.UsageCapture.Status != taskstate.UsageCaptureCaptured
	canRecoverCost := canRecoverPiCostOnly(execution, observation)
	if costOnly && !canRecoverCost && unverifiedZero != "" {
		return unknownUsage(execution, unverifiedZero)
	}
	// A resumed reader can return the proposed source even when it could not
	// validate the log or its baseline. A session alone is not a match.
	matchedWithoutCost := missingCostOnly && observation.Session != nil && observation.UsageCapture.Status == taskstate.UsageCaptureCaptured
	if (!costOnly || canRecoverCost || matchedWithoutCost) && !sessionAgrees {
		return unknownUsage(execution, "pi_session_recovery_conflicts_with_recorded_session")
	}
	switch {
	case !costOnly:
		return diagnoseMatchedUsage(execution, observation)
	case canRecoverCost:
		return recoverPiCostOnly(execution, observation)
	case matchedWithoutCost && observation.UsageCost == nil:
		observation.UsageCapture.Reason = "matching_pi_session_has_no_reported_cost"
	}
	return unresolvedUsage(execution, observation.UsageCapture, observation.Candidates)
}

func diagnoseMatchedUsage(execution taskstate.AgentExecution, usageOpts taskstate.RecordRunUsageOptions) *UsageDiagnosis {
	codex := strings.TrimSpace(execution.Harness) == "codex"
	if codex && codexRecoveryModelConflicts(execution, usageOpts.Model) {
		return unknownUsage(execution, "codex_session_recovery_conflicts_with_recorded_model")
	}
	usageOpts = preserveStoredExecutionFacts(execution, usageOpts)
	if usageOpts.UsageCapture.Status != taskstate.UsageCaptureCaptured ||
		usageOpts.Session == nil ||
		usageOpts.Usage == nil {
		return unresolvedUsage(execution, usageOpts.UsageCapture, usageOpts.Candidates)
	}
	if needsPiCost(execution) && usageOpts.UsageCost == nil && !hasRecoverableUsageDetails(execution) {
		return unresolvedUsage(execution, taskstate.AgentUsageCapture{
			Status:         taskstate.UsageCaptureUnknown,
			Reason:         "matching_pi_session_has_no_reported_cost",
			CandidateCount: usageOpts.UsageCapture.CandidateCount,
		}, usageOpts.Candidates)
	}

	if codex && execution.UsageCost == nil {
		// Price the same facts that recovery will persist.
		priced := execution
		priced.Usage, priced.UsageCapture = usageOpts.Usage, usageOpts.UsageCapture
		if usageOpts.Model != "" {
			priced.Model = usageOpts.Model
		}
		usageOpts.UsageCost, _ = agent.EstimateMissingExecutionUsageCost(priced)
	}
	return recoverableUsage(execution, usageOpts, usageOpts)
}

func codexRecoveryModelConflicts(execution taskstate.AgentExecution, observed string) bool {
	recorded := execution.Model
	if execution.Launch != nil && execution.Launch.Mode == taskstate.AgentLaunchResumed {
		// A resumed log describes the source model, not the repair selection.
		// Keep verified deltas but let pricing check the model independently.
		recorded = execution.ObservedModel
	}
	recorded, observed = strings.TrimSpace(recorded), strings.TrimSpace(observed)
	return recorded != "" && observed != "" && recorded != observed
}

func canRecoverPiCostOnly(execution taskstate.AgentExecution, observation taskstate.RecordRunUsageOptions) bool {
	if execution.UsageCost != nil || observation.Session == nil || observation.UsageCost == nil {
		return false
	}
	if observation.UsageCapture.Status != taskstate.UsageCaptureCaptured &&
		(observation.UsageCapture.Status != taskstate.UsageCaptureUnknown || observation.Usage != nil) {
		return false
	}
	cost, ok := agent.UsageCostFromStored(*observation.UsageCost)
	return ok && cost.Kind == agent.UsageCostKindPiReportedEstimated
}

func recoverPiCostOnly(execution taskstate.AgentExecution, observation taskstate.RecordRunUsageOptions) *UsageDiagnosis {
	// Use the match to attribute the estimate, not to add token or session facts.
	observation.Usage = agent.ReportableUsage(execution)
	if reason := agent.UnverifiedZeroUsageReason(execution); reason != "" {
		observation.UsageCapture.Reason = reason
	}
	return recoverableUsage(execution, observation, taskstate.RecordRunUsageOptions{UsageCost: observation.UsageCost})
}

// Log retention cannot make the remaining candidate authoritative.
func diagnosePiSessionAmbiguity(execution taskstate.AgentExecution, observation taskstate.RecordRunUsageOptions) *UsageDiagnosis {
	prior := execution.UsageCapture
	if capture := observation.UsageCapture; capture.Status == taskstate.UsageCaptureAmbiguous {
		diagnosis := unresolvedUsage(execution, capture, observation.Candidates)
		if execution.HasAmbiguousFreshSession() || (execution.Launch != nil && execution.Launch.Mode == taskstate.AgentLaunchResumed) {
			return diagnosis
		}
		if prior.Status == taskstate.UsageCaptureCaptured {
			diagnosis.Supplement = &taskstate.RecordRunUsageOptions{SessionAmbiguityCount: capture.CandidateCount}
		} else {
			diagnosis.Supplement = &taskstate.RecordRunUsageOptions{UsageCapture: capture}
		}
		return diagnosis
	}
	if execution.HasAmbiguousFreshSession() {
		prior.Status = taskstate.UsageCaptureAmbiguous
		prior.Reason = "prior_pi_session_ambiguity_unresolved"
		prior.CandidateCount = max(prior.CandidateCount, execution.SessionAmbiguityCount)
		return unresolvedUsage(execution, prior, nil)
	}
	return nil
}

// A recorded Codex measurement is priced without re-correlating historical logs.
func diagnoseStoredCodexCostEstimate(execution taskstate.AgentExecution) *UsageDiagnosis {
	cost, reason := agent.EstimateMissingExecutionUsageCost(execution)
	if cost == nil {
		return unknownUsage(execution, reason)
	}
	facts := taskstate.RecordRunUsageOptions{
		Session: execution.Session, Usage: execution.Usage, UsageCost: cost,
		UsageCapture: execution.UsageCapture, Model: execution.Model,
	}
	return recoverableUsage(execution, facts, taskstate.RecordRunUsageOptions{UsageCost: cost})
}

func preserveStoredExecutionFacts(execution taskstate.AgentExecution, usageOpts taskstate.RecordRunUsageOptions) taskstate.RecordRunUsageOptions {
	if execution.Usage != nil {
		usageOpts.Usage = execution.Usage
	}
	if execution.UsageCost != nil {
		usageOpts.UsageCost = execution.UsageCost
	}
	if execution.ObservedModel != "" {
		usageOpts.Model = execution.ObservedModel
	}
	modelConflict := usageOpts.UsageCapture.ModelConflict || execution.UsageCapture.ModelConflict
	if execution.UsageCapture.Status == taskstate.UsageCaptureCaptured {
		usageOpts.UsageCapture = execution.UsageCapture
	}
	usageOpts.UsageCapture.ModelConflict = modelConflict
	if execution.Session != nil {
		session := taskstate.AgentSession{}
		if usageOpts.Session != nil {
			session = *usageOpts.Session
		}
		if execution.Session.ID != "" {
			session.ID = execution.Session.ID
		}
		if execution.Session.LogPath != "" {
			session.LogPath = execution.Session.LogPath
		}
		usageOpts.Session = &session
	}
	return usageOpts
}

func missingPiCostOnly(execution taskstate.AgentExecution) bool {
	return needsPiCost(execution) && agent.ReportableUsage(execution) != nil && !hasRecoverableUsageDetails(execution) &&
		strings.TrimSpace(execution.Session.ID) != "" && strings.TrimSpace(execution.Session.LogPath) != ""
}

func needsPiCost(execution taskstate.AgentExecution) bool {
	return strings.TrimSpace(execution.Harness) == "pi" && execution.UsageCost == nil
}

func usageDiagnosticGap(execution taskstate.AgentExecution) string {
	switch {
	case agent.ReportableUsage(execution) == nil:
		return "usage_missing"
	case missingPiCostOnly(execution) || missingCodexCostEstimate(execution):
		return "cost_only"
	default:
		return "usage_details_missing"
	}
}

func hasRecoverableUsageDetails(execution taskstate.AgentExecution) bool {
	if execution.Usage == nil || execution.Session == nil {
		return true
	}
	return (strings.TrimSpace(execution.Session.ID) == "" && strings.TrimSpace(execution.Session.LogPath) == "") ||
		strings.TrimSpace(execution.Model) == "" || execution.UsageCapture.Status != taskstate.UsageCaptureCaptured
}

func unresolvedUsage(
	execution taskstate.AgentExecution,
	capture taskstate.AgentUsageCapture,
	candidates []taskstate.UsageCaptureCandidate,
) *UsageDiagnosis {
	outcome := OutcomeUnknown
	if capture.Status == taskstate.UsageCaptureAmbiguous {
		outcome = OutcomeAmbiguous
	}
	reason := strings.TrimSpace(capture.Reason)
	if reason == "" {
		reason = "usage_not_recorded"
	}
	row := Row{
		Gap:            usageDiagnosticGap(execution),
		Outcome:        outcome,
		Reason:         reason,
		CandidateCount: capture.CandidateCount,
		Candidates:     candidates,
	}
	row.setMeasurements(agent.ReportableUsage(execution), execution.UsageCost)
	return &UsageDiagnosis{Row: row}
}

func unknownUsage(execution taskstate.AgentExecution, reason string) *UsageDiagnosis {
	return unresolvedUsage(execution, taskstate.AgentUsageCapture{
		Status: taskstate.UsageCaptureUnknown,
		Reason: reason,
	}, nil)
}

func recoverableUsage(execution taskstate.AgentExecution, usageOpts, supplement taskstate.RecordRunUsageOptions) *UsageDiagnosis {
	row := Row{
		Gap:            usageDiagnosticGap(execution),
		Outcome:        OutcomeWouldRecover,
		Reason:         usageOpts.UsageCapture.Reason,
		CandidateCount: usageOpts.UsageCapture.CandidateCount,
		Model:          usageOpts.Model,
	}
	if usageOpts.Session != nil {
		row.SessionID = usageOpts.Session.ID
		row.LogPath = usageOpts.Session.LogPath
	}
	row.setMeasurements(usageOpts.Usage, usageOpts.UsageCost)
	return &UsageDiagnosis{Row: row, Supplement: &supplement}
}

func (row *Row) setMeasurements(usage *taskstate.AgentUsage, cost *taskstate.AgentUsageCost) {
	if usage != nil {
		total := usage.TotalTokens
		row.TotalTokens = &total
	}
	if cost == nil {
		return
	}
	if known, ok := agent.UsageCostFromStored(*cost); ok {
		row.CostMicroUSD = &known.AmountMicroUSD
	}
}
