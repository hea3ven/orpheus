//go:build adapter

//nolint:testpackage // Exercises private OS process-environment snapshot helper directly.
package cli

import "testing"

func TestIntegrationAdapterContractInvocationSnapshotPreservesExplicitUsageRoots(t *testing.T) {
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
