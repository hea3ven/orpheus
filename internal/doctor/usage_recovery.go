package doctor

import (
	"strings"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
)

// UsageDiagnosis separates what the operator sees from the missing facts safe
// to persist on --fix.
type UsageDiagnosis struct {
	Row        Row
	Supplement *taskstate.RecordRunUsageOptions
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

	sessionOnly := agent.IsSessionOnlyCapture(execution.Harness, observation)
	if execution.Session != nil && observation.Session != nil && !sessionAgrees &&
		(observation.UsageCapture.Status == taskstate.UsageCaptureCaptured || observation.UsageCost != nil || sessionOnly) {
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
	// If the session log was unavailable for a Codex cost-only gap, fall back
	// to estimating from stored usage.
	if execution.Usage != nil && execution.UsageCost == nil {
		if cost, reason := agent.EstimateExecutionUsageCost(execution); cost != nil {
			return costOnlyRecovery(execution, cost)
		} else if observation.UsageCapture.Status == taskstate.UsageCaptureCaptured && reason != "" {
			return unknownUsage(execution, reason)
		}
	}
	capture := observation.UsageCapture
	if execution.Usage != nil && execution.UsageCost == nil && observation.UsageCost == nil &&
		capture.Status == taskstate.UsageCaptureCaptured {
		capture.Status = taskstate.UsageCaptureUnknown
		capture.Reason = "matching_session_has_no_cost"
	}
	return unresolvedUsage(execution, capture, observation.Candidates)
}

func mergeMissingFacts(
	execution taskstate.AgentExecution,
	observation taskstate.RecordRunUsageOptions,
) (merged taskstate.RecordRunUsageOptions, supplement taskstate.RecordRunUsageOptions, hasNew bool) {
	merged = observation
	sessionOnly := agent.IsSessionOnlyCapture(execution.Harness, observation)

	merged.Session, supplement.Session, hasNew = mergeMissingSession(execution.Session, observation, sessionOnly)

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

	if execution.ObservedModel != "" || strings.TrimSpace(execution.Model) != "" {
		merged.Model = execution.Model
		if execution.ObservedModel != "" {
			merged.Model = execution.ObservedModel
		}
	} else if observation.Model != "" && observation.UsageCapture.Status == taskstate.UsageCaptureCaptured {
		supplement.Model = observation.Model
		hasNew = true
	}

	switch {
	case execution.UsageCapture.Status == taskstate.UsageCaptureCaptured:
		merged.UsageCapture = execution.UsageCapture
	case observation.UsageCapture.Status == taskstate.UsageCaptureCaptured && (merged.Usage != nil || supplement.Usage != nil):
		supplement.UsageCapture = observation.UsageCapture
		hasNew = true
	case sessionOnly && supplement.Session != nil:
		supplement.UsageCapture = observation.UsageCapture
	}

	return merged, supplement, hasNew
}

func mergeMissingSession(
	recorded *taskstate.AgentSession,
	observation taskstate.RecordRunUsageOptions,
	sessionOnly bool,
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
	if observation.Session != nil && (observation.UsageCapture.Status == taskstate.UsageCaptureCaptured || sessionOnly) {
		return observation.Session, observation.Session, true
	}
	return observation.Session, nil, false
}

func costOnlyRecovery(execution taskstate.AgentExecution, cost *taskstate.AgentUsageCost) *UsageDiagnosis {
	facts := taskstate.RecordRunUsageOptions{
		Session:      execution.Session,
		Usage:        execution.Usage,
		UsageCost:    cost,
		UsageCapture: execution.UsageCapture,
		Model:        execution.Model,
	}
	return recoverableUsage(execution, facts, taskstate.RecordRunUsageOptions{UsageCost: cost})
}

func usageDiagnosticGap(execution taskstate.AgentExecution) string {
	switch {
	case strings.EqualFold(strings.TrimSpace(execution.Harness), "antigravity") &&
		(execution.Session == nil ||
			strings.TrimSpace(execution.Session.ID) == "" ||
			strings.TrimSpace(execution.Session.LogPath) == ""):
		return "session_missing"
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
