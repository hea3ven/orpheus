package doctor

import (
	"strings"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
)

// UsageDiagnosis separates what the operator sees from the facts safe to
// persist on --fix. Recalculation replaces both measurements as a pair.
type UsageDiagnosis struct {
	Row        Row
	Supplement *taskstate.RecordRunUsageOptions
}

// Recalculation requires fresh token evidence. Never estimate from stored
// tokens or attach partial facts from an unsuccessful capture.
func assessRecalculation(
	execution taskstate.AgentExecution,
	observation taskstate.RecordRunUsageOptions,
	sessionAgrees bool,
) *UsageDiagnosis {
	if observation.UsageCapture.Status != taskstate.UsageCaptureCaptured || observation.Usage == nil {
		return unresolvedUsage(execution, observation.UsageCapture, observation.Candidates)
	}
	if !sessionAgrees {
		return unknownUsage(execution, "session_recovery_conflicts_with_recorded_session")
	}

	// Keep recorded session identity, observed model and capture provenance,
	// but supply neither measurement to the ordinary missing-fact merge.
	execution.Usage, execution.UsageCost = nil, nil
	merged, supplement, _ := mergeMissingFacts(execution, observation)
	merged.UsageCapture = observation.UsageCapture
	diagnosis := recoverableUsage(execution, merged, supplement)
	if supplement.UsageCost == nil {
		diagnosis.Row.Reason = capturedCostUnknownReason(execution, observation)
	}
	return diagnosis
}

// AssessObservedUsage interprets a shared UsageCollector observation against a
// persisted execution without overwriting already-recorded facts.
func AssessObservedUsage(
	execution taskstate.AgentExecution,
	observation taskstate.RecordRunUsageOptions,
	sessionAgrees bool,
) *UsageDiagnosis {
	if observation.UsageCapture.Status == taskstate.UsageCaptureAmbiguous {
		return unresolvedUsage(execution, observation.UsageCapture, observation.Candidates)
	}

	if execution.Session != nil && observation.Session != nil && !sessionAgrees &&
		(observation.UsageCapture.Status == taskstate.UsageCaptureCaptured || observation.UsageCost != nil) {
		if execution.Usage != nil && execution.UsageCost == nil {
			if cost, reason := agent.EstimateExecutionUsageCost(execution); cost != nil {
				return costOnlyRecovery(execution, cost)
			} else if reason != "" && reason != agent.UsageCostUnknownPiReportedCostMissing {
				return unknownUsage(execution, reason)
			}
		}
		return unknownUsage(execution, "session_recovery_conflicts_with_recorded_session")
	}

	merged, supplement, hasNew := mergeMissingFacts(execution, observation)
	if !hasNew {
		return diagnoseUnmergedObservation(execution, observation)
	}

	return recoverableUsage(execution, merged, supplement)
}

func diagnoseUnmergedObservation(
	execution taskstate.AgentExecution,
	observation taskstate.RecordRunUsageOptions,
) *UsageDiagnosis {
	if execution.Usage == nil || execution.UsageCost != nil {
		return unresolvedUsage(execution, observation.UsageCapture, observation.Candidates)
	}
	if observation.UsageCapture.Status == taskstate.UsageCaptureCaptured {
		return unknownUsage(execution, capturedCostUnknownReason(execution, observation))
	}
	// If the session log or per-turn data was unavailable for a Codex or
	// Antigravity cost-only gap, fall back to estimating from stored usage.
	if cost, _ := agent.EstimateExecutionUsageCost(execution); cost != nil {
		return costOnlyRecovery(execution, cost)
	}
	return unresolvedUsage(execution, observation.UsageCapture, observation.Candidates)
}

func capturedCostUnknownReason(
	execution taskstate.AgentExecution,
	observation taskstate.RecordRunUsageOptions,
) string {
	if reason := strings.TrimSpace(observation.UsageCostUnknownReason); reason != "" {
		return reason
	}
	if strings.EqualFold(strings.TrimSpace(execution.Harness), "pi") {
		return agent.UsageCostUnknownPiReportedCostMissing
	}
	return "matching_session_has_no_cost"
}

func mergeMissingFacts(
	execution taskstate.AgentExecution,
	observation taskstate.RecordRunUsageOptions,
) (merged taskstate.RecordRunUsageOptions, supplement taskstate.RecordRunUsageOptions, hasNew bool) {
	merged = observation

	merged.Session, supplement.Session, hasNew = mergeMissingSession(execution.Session, observation)

	if execution.Usage != nil {
		merged.Usage = execution.Usage
	} else if observation.Usage != nil && observation.UsageCapture.Status == taskstate.UsageCaptureCaptured {
		supplement.Usage = observation.Usage
		hasNew = true
	}

	if execution.UsageCost != nil {
		merged.UsageCost = execution.UsageCost
	} else if observation.UsageCost != nil {
		if _, ok := agent.UsageCostFromStored(*observation.UsageCost); ok {
			supplement.UsageCost = observation.UsageCost
			hasNew = true
		}
	}

	switch {
	case execution.ObservedModel != "":
		merged.Model = execution.ObservedModel
	case observation.Model != "" && observation.UsageCapture.Status == taskstate.UsageCaptureCaptured &&
		(execution.Usage == nil || strings.TrimSpace(execution.Model) == ""):
		supplement.Model = observation.Model
		hasNew = true
	case strings.TrimSpace(execution.Model) != "":
		merged.Model = execution.Model
	}

	switch {
	case execution.UsageCapture.Status == taskstate.UsageCaptureCaptured:
		merged.UsageCapture = execution.UsageCapture
	case observation.UsageCapture.Status == taskstate.UsageCaptureCaptured && (merged.Usage != nil || supplement.Usage != nil):
		supplement.UsageCapture = observation.UsageCapture
		hasNew = true
	}

	return merged, supplement, hasNew
}

func mergeMissingSession(
	recorded *taskstate.AgentSession,
	observation taskstate.RecordRunUsageOptions,
) (merged, supplement *taskstate.AgentSession, hasNew bool) {
	if recorded != nil {
		session := *recorded
		if session.ID == "" && observation.Session != nil && observation.Session.ID != "" {
			session.ID = observation.Session.ID
			hasNew = true
		}
		if session.LogPath == "" && observation.Session != nil && observation.Session.LogPath != "" {
			session.LogPath = observation.Session.LogPath
			hasNew = true
		}
		if hasNew {
			return &session, &session, true
		}
		return &session, nil, false
	}
	if observation.Session != nil && observation.UsageCapture.Status == taskstate.UsageCaptureCaptured {
		return observation.Session, observation.Session, true
	}
	return observation.Session, nil, false
}

func costOnlyRecovery(execution taskstate.AgentExecution, cost *taskstate.AgentUsageCost) *UsageDiagnosis {
	model := execution.Model
	if execution.ObservedModel != "" {
		model = execution.ObservedModel
	}
	facts := taskstate.RecordRunUsageOptions{
		Session:      execution.Session,
		Usage:        execution.Usage,
		UsageCost:    cost,
		UsageCapture: execution.UsageCapture,
		Model:        model,
	}
	return recoverableUsage(execution, facts, taskstate.RecordRunUsageOptions{UsageCost: cost})
}

func usageDiagnosticGap(execution taskstate.AgentExecution) string {
	switch {
	case execution.Usage == nil:
		return "usage_missing"
	case execution.UsageCost == nil && execution.Session != nil &&
		strings.TrimSpace(execution.Session.ID) != "" &&
		strings.TrimSpace(execution.Session.LogPath) != "" &&
		execution.UsageCapture.Status == taskstate.UsageCaptureCaptured:
		return "cost_only"
	default:
		return "usage_details_missing"
	}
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
	row.setMeasurements(execution.Usage, execution.UsageCost)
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
