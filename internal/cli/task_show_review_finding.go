package cli

import (
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

type reviewReadFinding struct {
	reviewReadIdentity
	reviewReadAttemptRef
	reviewReadFindingRef
	reviewReadFindingContent
	Step             int                     `json:"step,omitempty"`
	StatusReason     string                  `json:"status_reason"`
	StatusRecordedAt *time.Time              `json:"status_recorded_at"`
	TypeChange       *reviewReadTypeChange   `json:"type_change,omitempty"`
	CreatedTask      *reviewReadCreatedTask  `json:"created_task,omitempty"`
	FollowUpRuns     []reviewReadFollowUpRun `json:"follow_up_runs"`
}

type reviewReadFindingContent struct {
	Description     string                  `json:"description"`
	SuggestedAction string                  `json:"suggested_action,omitempty"`
	TaskProposal    *reviewReadTaskProposal `json:"task_proposal,omitempty"`
}

type reviewReadTaskProposal struct {
	Title              string `json:"title"`
	Description        string `json:"description"`
	AcceptanceCriteria string `json:"acceptance_criteria"`
}

type reviewReadTypeChange struct {
	From       taskstate.FindingType `json:"from"`
	To         taskstate.FindingType `json:"to"`
	Reason     string                `json:"reason,omitempty"`
	RecordedAt time.Time             `json:"recorded_at"`
}

type reviewReadAuditFinding struct {
	Title       string                 `json:"title"`
	Type        taskstate.FindingType  `json:"type"`
	AuditReason string                 `json:"audit_reason"`
	CreatedTask *reviewReadCreatedTask `json:"created_task,omitempty"`
	reviewReadFindingContent
}

type reviewReadFindingEntry struct {
	id          int // Zero for audit-only evidence, which has no public finding ID.
	step        int
	auditReason string
	finding     taskstate.ReviewFinding
}

func reviewReadFindingEntries(attempt taskstate.ReviewAttempt) []reviewReadFindingEntry {
	entries := make([]reviewReadFindingEntry, 0, len(attempt.Findings))
	number := 0
	for _, finding := range attempt.Findings {
		entry := reviewReadFindingEntry{finding: finding, auditReason: taskstate.ReviewFindingAuditReason(attempt, finding)}
		if finding.Address != nil {
			entry.step = finding.Address.Step + 1
		}
		if entry.auditReason == "" {
			number++
			entry.id = number
		}
		entries = append(entries, entry)
	}
	return entries
}

func (e reviewReadFindingEntry) ref() reviewReadFindingRef {
	status, _, _ := reviewReadFindingStatus(e.finding)
	return reviewReadFindingRef{ID: e.id, Title: compactReviewText(e.finding.Title), Type: e.finding.Type, Status: status}
}

func (e reviewReadFindingEntry) createdTask() *reviewReadCreatedTask {
	id := strings.TrimSpace(e.finding.CreatedTaskID)
	if id == "" {
		return nil
	}
	receipt := &reviewReadCreatedTask{Finding: e.id, TaskID: id, RecordedAt: reviewReadTime(e.finding.CreatedTaskAt)}
	if e.id == 0 {
		receipt.Step = e.step
	}
	return receipt
}

func (e reviewReadFindingEntry) content() reviewReadFindingContent {
	f := e.finding
	content := reviewReadFindingContent{Description: f.Description, SuggestedAction: f.SuggestedAction}
	if p := f.TaskProposal; !p.IsZero() {
		content.TaskProposal = &reviewReadTaskProposal{Title: p.Title, Description: p.Description, AcceptanceCriteria: p.AcceptanceCriteria}
	}
	return content
}

func (s reviewReadSource) findingDetail(identity reviewReadIdentity, state taskstate.TaskState, entry reviewReadFindingEntry) reviewReadFinding {
	ref := entry.ref()
	ref.Title = entry.finding.Title
	_, reason, at := reviewReadFindingStatus(entry.finding)
	view := reviewReadFinding{
		reviewReadIdentity: identity, reviewReadAttemptRef: s.ref(), reviewReadFindingRef: ref,
		reviewReadFindingContent: entry.content(), Step: entry.step, StatusReason: reason, StatusRecordedAt: at,
		FollowUpRuns: s.followUpRuns(state, entry.id), CreatedTask: entry.createdTask(),
	}
	if s.workflow != nil && entry.finding.Address != nil {
		// The projection carries this exact, validated finding address.
		finding, _ := s.workflow.Finding(*entry.finding.Address)
		view.TypeChange = reviewReadLatestTypeChange(finding)
	}
	return view
}

func reviewReadFindingStatus(f taskstate.ReviewFinding) (status, reason string, at *time.Time) {
	switch decision := f.Decision.(type) {
	case *work.WaivedFinding:
		return "waived", decision.Reason, reviewReadTime(&decision.At)
	case *work.DismissedFinding:
		return "waived", decision.Reason, reviewReadTime(&decision.At)
	case *work.AddressedFinding:
		return "fixed", decision.Reason, reviewReadTime(&decision.At)
	case *work.RepairRequired:
		return "open", "", reviewReadTime(&decision.At)
	}
	return "open", "", nil
}

func reviewReadLatestTypeChange(f *work.Finding) *reviewReadTypeChange {
	current := taskstate.FindingType(f.Classification)
	var latest *reviewReadTypeChange
	for _, decision := range f.Dispositions {
		switch d := decision.(type) {
		case *work.DowngradedFinding:
			latest = &reviewReadTypeChange{From: current, To: taskstate.FindingTypeAdvisory, Reason: d.Reason, RecordedAt: d.At.UTC()}
		case *work.PromotedFinding:
			latest = &reviewReadTypeChange{From: current, To: taskstate.FindingTypeBlocking, RecordedAt: d.At.UTC()}
		default:
			continue
		}
		current = latest.To
	}
	return latest
}
