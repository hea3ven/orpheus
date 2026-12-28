package publication_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/publication"
)

func TestResolveIntegrationFlowPrecedence(t *testing.T) {
	if got := publication.ResolveIntegrationFlow("", "", ""); got != publication.IntegrationFlowPullRequest {
		t.Fatalf("default = %q", got)
	}
	if got := publication.ResolveIntegrationFlow("", publication.IntegrationFlowDirectMerge, publication.IntegrationFlowPullRequest); got != publication.IntegrationFlowDirectMerge {
		t.Fatalf("repository flow = %q", got)
	}
	if got := publication.ResolveIntegrationFlow(publication.IntegrationFlowPullRequest, publication.IntegrationFlowDirectMerge, publication.IntegrationFlowDirectMerge); got != publication.IntegrationFlowPullRequest {
		t.Fatalf("manual flow = %q", got)
	}
}

func TestResolvePolicyPrecedence(t *testing.T) {
	tests := []struct {
		name       string
		repository publication.Policy
		global     publication.Policy
		want       publication.Policy
	}{
		{
			name: "compatibility defaults",
			want: publication.Policy{SummaryGuidanceStyle: publication.SummaryGuidanceStyleTyped},
		},
		{
			name:   "global only",
			global: publication.Policy{SummaryGuidance: "Write a release note.", SummaryGuidanceStyle: publication.SummaryGuidanceStyleCapitalized, TitleTemplate: "[GLOBAL] {{summary}}"},
			want:   publication.Policy{SummaryGuidance: "Write a release note.", SummaryGuidanceStyle: publication.SummaryGuidanceStyleCapitalized, TitleTemplate: "[GLOBAL] {{summary}}"},
		},
		{
			name:       "repository values override global independently",
			repository: publication.Policy{SummaryGuidance: "Write a repo summary.", SummaryGuidanceStyle: publication.SummaryGuidanceStyleTyped, TitleTemplate: "[REPO] {{summary}}"},
			global:     publication.Policy{SummaryGuidance: "Write a global summary.", SummaryGuidanceStyle: publication.SummaryGuidanceStyleCapitalized, TitleTemplate: "[GLOBAL] {{summary}}"},
			want:       publication.Policy{SummaryGuidance: "Write a repo summary.", SummaryGuidanceStyle: publication.SummaryGuidanceStyleTyped, TitleTemplate: "[REPO] {{summary}}"},
		},
		{
			name:       "cleared repository values inherit global",
			repository: publication.Policy{SummaryGuidance: "   ", SummaryGuidanceStyle: " ", TitleTemplate: "  "},
			global:     publication.Policy{SummaryGuidance: "Write a global summary.", SummaryGuidanceStyle: publication.SummaryGuidanceStyleCapitalized, TitleTemplate: "[GLOBAL] {{summary}}"},
			want:       publication.Policy{SummaryGuidance: "Write a global summary.", SummaryGuidanceStyle: publication.SummaryGuidanceStyleCapitalized, TitleTemplate: "[GLOBAL] {{summary}}"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := publication.ResolvePolicy(tt.repository, tt.global); got != tt.want {
				t.Fatalf("policy = %#v, want %#v", got, tt.want)
			}
		})
	}
}
