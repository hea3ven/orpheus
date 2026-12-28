package review

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func parseReviewConfig(t *testing.T, input string) (Config, error) {
	t.Helper()
	var cfg Config
	if err := yaml.Unmarshal([]byte(input), &cfg); err != nil {
		return Config{}, err
	}
	return cfg.normalized()
}

func TestConfigUnmarshalValidatesAndResolvesPipelines(t *testing.T) {
	config, err := parseReviewConfig(t, `
reviews:
  default_pipeline: standard
  diff_viewer: hunk
  pipelines:
    standard:
      steps:
        - kind: check
          name: unit
          command: go
          args: ["test", "./..."]
`)
	if err != nil {
		t.Fatalf("parse review config: %v", err)
	}
	pipeline, err := ResolvePipeline(config, "", "")
	if err != nil {
		t.Fatalf("resolve pipeline: %v", err)
	}
	if config.DiffViewer != "hunk" {
		t.Fatalf("viewer = %q", config.DiffViewer)
	}
	if pipeline.Name != "standard" || len(pipeline.Steps) != 1 {
		t.Fatalf("pipeline = %#v, want standard with one step", pipeline)
	}
	if config.MaxAutonomousReviewAttempts != DefaultMaxAutonomousReviewAttempts {
		t.Fatalf("max autonomous review attempts = %d, want %d", config.MaxAutonomousReviewAttempts, DefaultMaxAutonomousReviewAttempts)
	}
	step := pipeline.Steps[0]
	if step.Command != "go" || strings.Join(step.Args, " ") != "test ./..." {
		t.Fatalf("step = %#v, want direct command and args", step)
	}
}

func TestConfigAutonomousReviewBudgetAndIncludePRReviewProcess(t *testing.T) {
	for _, tc := range []struct {
		name        string
		input       string
		wantBudget  int
		wantInclude bool
		wantError   string
	}{
		{"empty defaults", "", DefaultMaxAutonomousReviewAttempts, true, ""},
		{"configured budget", "reviews:\n  max_autonomous_review_attempts: 2\n", 2, true, ""},
		{"zero budget rejected", "reviews:\n  max_autonomous_review_attempts: 0\n", 0, false, "reviews.max_autonomous_review_attempts must be positive, got 0"},
		{"include PR process false", "reviews:\n  include_pr_review_process: false\n", DefaultMaxAutonomousReviewAttempts, false, ""},
		{"include PR process true", "reviews:\n  include_pr_review_process: true\n", DefaultMaxAutonomousReviewAttempts, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, err := parseReviewConfig(t, tc.input)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("parse error = %v, want %q", err, tc.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("parse config: %v", err)
			}
			if config.MaxAutonomousReviewAttempts != tc.wantBudget {
				t.Fatalf("budget = %d, want %d", config.MaxAutonomousReviewAttempts, tc.wantBudget)
			}
			if config.IncludePRReviewProcess != tc.wantInclude {
				t.Fatalf("include PR review process = %t, want %t", config.IncludePRReviewProcess, tc.wantInclude)
			}
		})
	}
}

func TestConfigRejectsInvalidReviewPipelinesAndDuplicateSteps(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "obsolete manual settings even if disabled",
			input: "reviews:\n  pipelines:\n    p:\n      steps:\n        - {kind: manual, name: assessment, hunk_notes: false}\n",
			want:  "reviews.diff_viewer",
		},
		{
			name:  "unknown viewer",
			input: "reviews:\n  diff_viewer: custom\n",
			want:  "git or hunk",
		},
		{
			name:  "empty pipeline",
			input: "reviews:\n  pipelines:\n    empty:\n      steps: []\n",
			want:  "steps must contain at least one step",
		},
		{
			name:  "invalid kind",
			input: "reviews:\n  pipelines:\n    bad:\n      steps:\n        - {kind: script, name: bad}\n",
			want:  `kind "script" is invalid`,
		},
		{
			name:  "missing check command",
			input: "reviews:\n  pipelines:\n    bad:\n      steps:\n        - {kind: check, name: unit}\n",
			want:  "command is required for check steps",
		},
		{
			name:  "duplicate step after trimming within pipeline",
			input: "reviews:\n  pipelines:\n    standard:\n      steps:\n        - {kind: manual, name: ' local-review '}\n        - {kind: check, name: local-review, command: make}\n",
			want:  `reviews.pipelines.standard.steps contains duplicate step name "local-review" after trimming whitespace`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseReviewConfig(t, tc.input)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}

	config, err := parseReviewConfig(t, `
reviews:
  pipelines:
    standard:
      steps:
        - {kind: manual, name: " local-review "}
    strict:
      steps:
        - {kind: check, name: local-review, command: make}
`)
	if err != nil {
		t.Fatalf("reusing step names across pipelines failed: %v", err)
	}
	for _, name := range []string{"standard", "strict"} {
		if got := config.Pipelines[name].Steps[0].Name; got != "local-review" {
			t.Fatalf("%s step name = %q", name, got)
		}
	}
}
