//go:build adapter

package beads_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/tasksource/beads"
	"github.com/hea3ven/orpheus/internal/testutil"
)

func TestIntegrationAdapterContractInspectLocalWithRunnerDetectsPrefix(t *testing.T) {
	root := newRootWithBeadsDir(t)
	runner := &fakeRunner{calls: []fakeCall{
		{
			wantArgs: []string{"--json", "--readonly", "context"},
			result:   beads.Result{Stdout: `{"beads_dir":"` + filepath.ToSlash(filepath.Join(root, ".beads")) + `"}`},
		},
		{
			wantArgs: []string{"--json", "--readonly", "config", "get", "issue_prefix"},
			result:   beads.Result{Stdout: `{"key":"issue_prefix","value":"op"}`},
		},
	}}

	got, err := beads.InspectLocalWithRunner(root, runner)
	if err != nil {
		t.Fatalf("inspect local: %v", err)
	}
	if got.Root != root || got.BeadsDir != filepath.Join(root, ".beads") || got.Prefix != "op" {
		t.Fatalf("inspection = %#v, want root %q beads dir .beads prefix op", got, root)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("runner has %d unused calls", len(runner.calls))
	}
}

func TestIntegrationAdapterContractInspectLocalDistinguishesAbsenceFromActionableFailures(t *testing.T) {
	for _, tc := range []struct {
		name        string
		noDirectory bool
		result      beads.Result
		cause       error
		noLocal     bool
		wants       []string
	}{
		{name: "no directory", noDirectory: true, noLocal: true},
		{name: "no workspace JSON", result: beads.Result{Stdout: `{"error":"no_beads_directory","message":"No active beads workspace found."}`}, cause: errors.New("exit status 1"), noLocal: true},
		{name: "missing executable", cause: exec.ErrNotFound, wants: []string{"bd executable not found"}},
		{name: "invalid JSON", result: beads.Result{Stdout: "not-json"}, wants: []string{"parse bd context JSON", "not-json"}},
		{name: "command failure", result: beads.Result{Stderr: "database locked"}, cause: errors.New("exit status 1"), wants: []string{"run bd --json --readonly context", "database locked"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testutil.CanonicalTempDir(t)
			runner := &fakeRunner{}
			if !tc.noDirectory {
				root = newRootWithBeadsDir(t)
				runner.calls = []fakeCall{{wantArgs: []string{"--json", "--readonly", "context"}, result: tc.result, err: tc.cause}}
			}

			_, err := beads.InspectLocalWithRunner(root, runner)

			if err == nil {
				t.Fatal("inspection succeeded, want diagnostic")
			}
			if errors.Is(err, beads.ErrNoLocal) != tc.noLocal {
				t.Fatalf("inspection error = %v, no-local = %t", err, tc.noLocal)
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error = %v, want %q", err, want)
				}
			}
			if len(runner.calls) != 0 {
				t.Fatalf("unused calls = %d", len(runner.calls))
			}
		})
	}
}

func TestIntegrationAdapterContractInspectLocalWithRunnerRequiresPrefix(t *testing.T) {
	root := newRootWithBeadsDir(t)
	runner := &fakeRunner{calls: []fakeCall{
		{
			wantArgs: []string{"--json", "--readonly", "context"},
			result:   beads.Result{Stdout: `{"beads_dir":"` + filepath.ToSlash(filepath.Join(root, ".beads")) + `"}`},
		},
		{
			wantArgs: []string{"--json", "--readonly", "config", "get", "issue_prefix"},
			result:   beads.Result{Stdout: `{"key":"issue_prefix","value":"   "}`},
		},
	}}

	_, err := beads.InspectLocalWithRunner(root, runner)
	if err == nil {
		t.Fatal("inspect local succeeded, want error")
	}
	if !strings.Contains(err.Error(), "issue_prefix is empty") {
		t.Fatalf("error = %v, want prefix guidance", err)
	}
}

func TestIntegrationAdapterContractInitializeManagedWithRunnerRejectsExistingStateBeforeRunningBD(t *testing.T) {
	dir := testutil.CanonicalTempDir(t)
	if err := os.WriteFile(filepath.Join(dir, "leftover"), []byte("state"), 0o644); err != nil {
		t.Fatalf("write leftover: %v", err)
	}
	runner := &fakeRunner{}

	err := beads.InitializeManagedWithRunner(dir, "alpha", runner)
	if err == nil {
		t.Fatal("initialize managed succeeded, want existing state error")
	}
	if !strings.Contains(err.Error(), "directory already exists and is not empty") {
		t.Fatalf("error = %v, want existing state guidance", err)
	}
}

func TestIntegrationAdapterContractInitializeManagedDirectoryCreationAndCommandResults(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "command failure"
		}
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(testutil.CanonicalTempDir(t), "beads")
			runner := &fakeRunner{calls: []fakeCall{{
				wantDir: dir,
				wantArgs: []string{
					"init",
					"--non-interactive",
					"--prefix",
					"alpha",
					"--skip-agents",
					"--skip-hooks",
					"--quiet",
				},
			}}}

			if fail {
				runner.calls[0].result.Stderr = "cannot initialize"
				runner.calls[0].err = errors.New("exit status 1")
			}
			err := beads.InitializeManagedWithRunner(dir, "alpha", runner)
			if !fail {
				if err != nil {
					t.Fatal(err)
				}
				info, statErr := os.Stat(dir)
				if statErr != nil || !info.IsDir() {
					t.Fatalf("managed directory missing: %v", statErr)
				}
				if len(runner.calls) != 0 {
					t.Fatalf("unused calls = %d", len(runner.calls))
				}
				return
			}
			if err == nil {
				t.Fatal("initialize managed succeeded, want command failure")
			}
			if !strings.Contains(err.Error(), "run bd init") || !strings.Contains(err.Error(), "cannot initialize") {
				t.Fatalf("error = %v, want actionable command failure", err)
			}
		})
	}
}

func newRootWithBeadsDir(t *testing.T) string {
	t.Helper()

	root := testutil.CanonicalTempDir(t)
	if err := os.Mkdir(filepath.Join(root, ".beads"), 0o755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}
	return root
}
