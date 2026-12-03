//nolint:testpackage // Owns workflow-dependent flag validation.
package workflow

import (
	"strings"
	"testing"
)

func TestControllerValidatesFlagApplicability(t *testing.T) {
	tests := []struct {
		name                string
		allowReviewControls bool
		opts                AdvanceOptions
		want                string
	}{
		{name: "fresh review accepts review controls", allowReviewControls: true, opts: AdvanceOptions{AgentName: "implementer", PipelineName: "quality"}},
		{name: "resumed work rejects pipeline", opts: AdvanceOptions{PipelineName: "quality"}, want: "--pipeline cannot affect"},
		{name: "resumed work rejects agent", opts: AdvanceOptions{AgentName: "implementer"}, want: "--agent cannot affect"},
		{name: "fresh review rejects target mode", allowReviewControls: true, opts: AdvanceOptions{RepoRootMode: true}, want: "--repo-root only applies"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateFixedWorkOptions("op-1", tt.opts, tt.allowReviewControls)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("validateFixedWorkOptions() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("validateFixedWorkOptions() error = %v, want %q", err, tt.want)
			}
		})
	}
}
