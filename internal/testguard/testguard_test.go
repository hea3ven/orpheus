package testguard_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/testguard"
)

func TestIsTestProcess(t *testing.T) {
	if !testguard.IsTestProcess() {
		t.Fatal("IsTestProcess() = false, want true in Go test binary")
	}
}

func TestGuardedAgentBinariesIncludeAgy(t *testing.T) {
	binaries := testguard.GuardedAgentBinaries()
	if len(binaries) == 0 {
		t.Fatal("GuardedAgentBinaries() is empty")
	}
	for _, cmd := range []string{"codex", "pi", "agy", "/usr/local/bin/agy"} {
		if !testguard.IsGuardedAgentCommand(cmd) {
			t.Fatalf("IsGuardedAgentCommand(%q) = false, want true", cmd)
		}
	}
	for _, cmd := range []string{"", "agent", "/tmp/fake-agent"} { // orpheus:allow-absolute-tmp-path -- Path identity is intentionally irrelevant to this isolated fixture.
		if testguard.IsGuardedAgentCommand(cmd) {
			t.Fatalf("IsGuardedAgentCommand(%q) = true, want false", cmd)
		}
	}
}
