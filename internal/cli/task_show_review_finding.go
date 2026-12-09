package cli

import "github.com/hea3ven/orpheus/internal/taskstate"

type reviewReadFindingEntry struct {
	id      int // Zero for audit-only evidence, which has no public finding ID.
	step    int
	finding taskstate.ReviewFinding
}

func reviewReadFindingEntries(attempt taskstate.ReviewAttempt) []reviewReadFindingEntry {
	entries := make([]reviewReadFindingEntry, 0, len(attempt.Findings))
	for i, identity := range taskstate.ReviewFindingIdentities(attempt) {
		finding := attempt.Findings[i]
		entry := reviewReadFindingEntry{finding: finding, id: identity.Number}
		if finding.Address != nil {
			entry.step = finding.Address.Step + 1
		}
		entries = append(entries, entry)
	}
	return entries
}
