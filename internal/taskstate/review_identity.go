package taskstate

// ReviewFindingIdentity identifies a finding in review inspection. Audit-only
// evidence has no public finding number; it can be read under its owning step.
type ReviewFindingIdentity struct {
	Number      int
	AuditReason string
}

// ReviewFindingIdentities assigns public finding numbers in projection order,
// excluding audit-only evidence. Results align with the full Findings slice.
func ReviewFindingIdentities(review ReviewAttempt) []ReviewFindingIdentity {
	identities := make([]ReviewFindingIdentity, len(review.Findings))
	number := 0
	for i, finding := range review.Findings {
		reason := ReviewFindingAuditReason(review, finding)
		if reason == "" {
			number++
			identities[i].Number = number
		}
		identities[i].AuditReason = reason
	}
	return identities
}
