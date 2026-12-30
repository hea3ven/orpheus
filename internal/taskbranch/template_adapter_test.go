//go:build adapter

package taskbranch_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskbranch"
	"github.com/hea3ven/orpheus/internal/testutil"
)

func TestIntegrationAdapterContractRejectedRenderedBranchesFailGitCheckRefFormat(t *testing.T) {
	for _, branch := range []string{"HEAD", "feature/.op-1"} {
		t.Run(branch, func(t *testing.T) {
			if _, err := taskbranch.Render(branch, taskbranch.Values{TaskID: "op-1"}); err == nil {
				t.Fatalf("Render(%q) error = nil, want Git ref syntax error", branch)
			}
			if output, err := exec.CommandContext(context.Background(), "git", "check-ref-format", "--branch", branch).CombinedOutput(); err == nil {
				t.Fatalf("git check-ref-format --branch %q succeeded, output %q", branch, output)
			}
		})
	}
}

func TestIntegrationAdapterContractRenderedBranchesPassGitCheckRefFormat(t *testing.T) {
	tests := []struct {
		name     string
		template string
		values   taskbranch.Values
	}{
		{
			name:     "compatibility default",
			template: taskbranch.DefaultTemplate,
			values:   taskbranch.Values{TaskID: "op-1"},
		},
		{
			name:     "task ID",
			template: "feature/{{task_id}}",
			values:   taskbranch.Values{TaskID: "op.1"},
		},
		{
			name:     "all placeholders",
			template: "feature/{{external_ref}}/{{task_title}}-{{task_id}}",
			values: taskbranch.Values{
				TaskID:      "op-1",
				ExternalRef: "OPS: 1",
				TaskTitle:   "Add branch names!",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			branch, err := taskbranch.Render(tt.template, tt.values)
			if err != nil {
				t.Fatalf("Render() error = %v", err)
			}
			if output, err := exec.CommandContext(context.Background(), "git", "check-ref-format", "--branch", branch).CombinedOutput(); err != nil {
				t.Fatalf("git check-ref-format --branch %q: %v\n%s", branch, err, output)
			}
		})
	}
}

func TestIntegrationAdapterContractLoadConfigReadsAndValidatesGlobalTemplate(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(
		filepath.Join(root, "config", state.AppName),
		filepath.Join(root, "data", state.AppName),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := testutil.WriteConfigYAML(paths, "config.yaml", map[string]any{
		"tasks":  map[string]any{"branch_template": "global/{{task_title}}", "work_directory": "repo-root"},
		"agents": map[string]any{"defaults": map[string]any{"implementer": "ignored"}},
	}); err != nil {
		t.Fatal(err)
	}
	config, err := taskbranch.LoadConfig(paths)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if config.Template != "global/{{task_title}}" {
		t.Fatalf("template = %q", config.Template)
	}
	if config.WorkDirectory != taskbranch.WorkDirectoryRepoRoot {
		t.Fatalf("work directory = %q", config.WorkDirectory)
	}

	if err := testutil.WriteConfigYAML(paths, "config.yaml", map[string]any{
		"tasks": map[string]any{"branch_template": "global/{{unknown}}"},
	}); err != nil {
		t.Fatal(err)
	}
	_, err = taskbranch.LoadConfig(paths)
	if err == nil || !strings.Contains(err.Error(), "unsupported placeholder") {
		t.Fatalf("LoadConfig() error = %v, want validation error", err)
	}

	if err := testutil.WriteConfigYAML(paths, "config.yaml", map[string]any{
		"tasks": map[string]any{"work_directory": "repo_root"},
	}); err != nil {
		t.Fatal(err)
	}
	_, err = taskbranch.LoadConfig(paths)
	if err == nil || !strings.Contains(err.Error(), "work_directory") {
		t.Fatalf("LoadConfig() error = %v, want work_directory validation error", err)
	}
}
