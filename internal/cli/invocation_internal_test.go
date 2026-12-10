package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/testutil"
)

func TestInvocationDependenciesKeepEnvironmentScopedToInvocation(t *testing.T) {
	t.Parallel()

	root := testutil.CanonicalTempDir(t)
	configRoot := filepath.Join(root, "config", state.AppName)
	dataRoot := filepath.Join(root, "data", state.AppName)
	paths, err := state.NewPaths(configRoot, dataRoot)
	if err != nil {
		t.Fatalf("create paths: %v", err)
	}
	deps := newInvocationDependenciesWithPaths(paths, logging.Discard(), map[string]string{
		"ANTIGRAVITY_CLI_DIR": "/isolated/antigravity",
		"CODEX_HOME":          "/isolated/codex",
		"HOME":                "/isolated/home",
	}, Dependencies{})

	usage := deps.usageCaptureEnvironment()
	if usage["ANTIGRAVITY_CLI_DIR"] != "/isolated/antigravity" || usage["CODEX_HOME"] != "/isolated/codex" || usage["HOME"] != "/isolated/home" {
		t.Fatalf("usage environment = %#v, want invocation values", usage)
	}
	if deps.environmentValue("ORPHEUS_REPO_ID") != "" {
		t.Fatalf("unexpected process environment leaked into invocation")
	}

	environment := stateEnvironmentEntries(deps.paths)
	wantConfig := "XDG_CONFIG_HOME=" + filepath.Dir(configRoot)
	wantData := "XDG_DATA_HOME=" + filepath.Dir(dataRoot)
	if !containsEnvironment(environment, wantConfig) || !containsEnvironment(environment, wantData) {
		t.Fatalf("agent environment = %#v, want %q and %q", environment, wantConfig, wantData)
	}

}

func containsEnvironment(environment []string, want string) bool {
	for _, entry := range environment {
		if entry == want {
			return true
		}
	}
	return false
}

func TestInvocationSnapshotPreservesExplicitUsageRoots(t *testing.T) {
	want := map[string]string{"ANTIGRAVITY_CLI_DIR": "/isolated/antigravity", "CODEX_HOME": "/isolated/codex", "HOME": "/isolated/home", "PI_CODING_AGENT_DIR": "/isolated/pi", "PI_CODING_AGENT_SESSION_DIR": "/isolated/pi/sessions", "ORPHEUS_REPO_ID": "process-repo"}
	for key, value := range want {
		t.Setenv(key, value)
	}

	snapshot := invocationEnvironmentSnapshot()

	for key, value := range want {
		if snapshot[key] != value {
			t.Fatalf("snapshot[%q] = %q, want %q", key, snapshot[key], value)
		}
	}
}

func TestInvocationRejectsUnsupportedTaskSource(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	deps := newInvocationDependenciesWithPaths(paths, logging.Discard(), map[string]string{"PATH": "/nonexistent"}, Dependencies{})

	_, err = deps.taskBackendFactory(taskmodel.RepositorySource{Kind: "unsupported"})

	if err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("unsupported source error = %v", err)
	}
}
