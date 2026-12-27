//go:build adapter

package testlane_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/testguard"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractTestLaneScriptRunsThreeLanesAndMergesWorkflowAndAdapterCoverage(t *testing.T) {
	script := filepath.Join(repositoryRoot(t), "scripts", "test-lane.sh")
	root := testutil.CanonicalTempDir(t)
	moduleDir := filepath.Join(root, "fixture")
	outDir := filepath.Join(root, "out")
	execLog := filepath.Join(root, "executions.log")
	covArgsLog := filepath.Join(root, "go-test-coverage.args")

	writeLaneFixtureFiles(t, moduleDir)

	goOnlyPath := buildMinimalGoOnlyPath(t, filepath.Join(root, "go-only-bin"))
	baseEnv := replacePathEnv(append(os.Environ(), "GOWORK=off", "EXECUTION_LOG="+execLog), goOnlyPath)

	// Unit lane compiles without executing tests and collects no coverage profile.
	runLaneCommand(t, script, moduleDir, baseEnv, "build", "unit", outDir)
	_, statErr := os.Stat(execLog)
	require.ErrorIs(t, statErr, os.ErrNotExist, "build unit must compile without executing tests")
	require.FileExists(t, filepath.Join(outDir, "unit", "bins", "consumer", "pkg.test"))
	_, statErr = os.Stat(filepath.Join(outDir, "unit", "base.cover"))
	require.ErrorIs(t, statErr, os.ErrNotExist, "unit lane must not emit coverage instrumentation")

	runLaneCommand(t, script, moduleDir, baseEnv, "run", "unit", outDir)
	require.Equal(t, []string{"unit"}, readExecutionLog(t, execLog), "unit lane must execute only unit tests once")
	_, statErr = os.Stat(filepath.Join(outDir, "unit.cover"))
	require.ErrorIs(t, statErr, os.ErrNotExist, "unit lane must not write unit.cover")

	// Workflow lane builds and runs with Go alone (no bd or dolt on PATH).
	require.NoError(t, os.Remove(execLog))
	runLaneCommand(t, script, moduleDir, baseEnv, "build", "workflow", outDir)
	_, statErr = os.Stat(execLog)
	require.ErrorIs(t, statErr, os.ErrNotExist, "build workflow must compile without executing tests")
	require.FileExists(t, filepath.Join(outDir, "workflow", "bins", "consumer", "pkg.test"))

	runLaneCommand(t, script, moduleDir, baseEnv, "run", "workflow", outDir)
	require.Equal(t, []string{"workflow"}, readExecutionLog(t, execLog), "workflow lane must execute only workflow tests once without bd or dolt")
	require.FileExists(t, filepath.Join(outDir, "workflow.cover"))

	// Adapter lane compiles without executing tests, requires host tools to run,
	// and executes only AdapterContract and BinaryE2E tests once.
	require.NoError(t, os.Remove(execLog))
	runLaneCommand(t, script, moduleDir, baseEnv, "build", "adapter", outDir)
	_, statErr = os.Stat(execLog)
	require.ErrorIs(t, statErr, os.ErrNotExist, "build adapter must compile without executing tests")
	require.FileExists(t, filepath.Join(outDir, "adapter", "bins", "consumer", "pkg.test"))

	adapterProfilePath := filepath.Join(outDir, "adapter.cover")

	missingGitRun := exec.Command(script, "run", "adapter", outDir)
	missingGitRun.Dir = moduleDir
	missingGitRun.Env = baseEnv
	missingGitOutput, err := missingGitRun.CombinedOutput()
	require.Error(t, err, "run adapter must fail when git is missing")
	require.Contains(t, string(missingGitOutput), "Adapter tests require git")
	_, statErr = os.Stat(execLog)
	require.ErrorIs(t, statErr, os.ErrNotExist, "missing-git refusal must not execute adapter tests")
	_, statErr = os.Stat(adapterProfilePath)
	require.ErrorIs(t, statErr, os.ErrNotExist, "missing-git refusal must not create adapter.cover")

	gitOnlyBinDir := filepath.Join(root, "git-only-bin")
	require.NoError(t, os.MkdirAll(gitOnlyBinDir, 0o755))
	require.NoError(t, testguard.WriteExecutable(filepath.Join(gitOnlyBinDir, "git"), []byte("#!/bin/sh\nexit 0\n")))
	gitOnlyEnv := replacePathEnv(baseEnv, gitOnlyBinDir+string(os.PathListSeparator)+goOnlyPath)

	missingBDRun := exec.Command(script, "run", "adapter", outDir)
	missingBDRun.Dir = moduleDir
	missingBDRun.Env = gitOnlyEnv
	missingBDOutput, err := missingBDRun.CombinedOutput()
	require.Error(t, err, "run adapter must fail when bd is missing")
	require.Contains(t, string(missingBDOutput), "Beads adapter tests require bd")
	_, statErr = os.Stat(execLog)
	require.ErrorIs(t, statErr, os.ErrNotExist, "missing-bd refusal must not execute adapter tests")
	_, statErr = os.Stat(adapterProfilePath)
	require.ErrorIs(t, statErr, os.ErrNotExist, "missing-bd refusal must not create adapter.cover")

	hostBinDir := filepath.Join(root, "host-bin")
	require.NoError(t, os.MkdirAll(hostBinDir, 0o755))
	require.NoError(t, testguard.WriteExecutable(filepath.Join(hostBinDir, "git"), []byte("#!/bin/sh\nexit 0\n")))
	require.NoError(t, testguard.WriteExecutable(filepath.Join(hostBinDir, "bd"), []byte("#!/bin/sh\nexit 0\n")))
	require.NoError(t, testguard.WriteExecutable(filepath.Join(hostBinDir, "go-test-coverage"), []byte(fakeGoTestCoverageScript(covArgsLog))))
	adapterEnv := replacePathEnv(baseEnv, hostBinDir+string(os.PathListSeparator)+goOnlyPath)

	runLaneCommand(t, script, moduleDir, adapterEnv, "run", "adapter", outDir)
	require.Equal(t, []string{"adapter", "binary-e2e"}, readExecutionLog(t, execLog), "adapter lane must execute only adapter and binary E2E tests once")
	require.FileExists(t, adapterProfilePath)

	// Coverage rejects the unit lane without creating outputs or invoking go-test-coverage,
	// then merges workflow + adapter into combined.cover.
	combinedProfilePath := filepath.Join(outDir, "combined.cover")
	unitCov := exec.Command(script, "coverage", outDir, "75", "unit")
	unitCov.Dir = moduleDir
	unitCov.Env = adapterEnv
	unitCovOut, err := unitCov.CombinedOutput()
	require.Error(t, err, "coverage must reject unit lane")
	require.Contains(t, string(unitCovOut), "Unsupported coverage lane: unit")
	_, statErr = os.Stat(combinedProfilePath)
	require.ErrorIs(t, statErr, os.ErrNotExist, "rejected coverage lane must not write combined.cover")
	_, statErr = os.Stat(covArgsLog)
	require.ErrorIs(t, statErr, os.ErrNotExist, "rejected coverage lane must not invoke go-test-coverage")

	runLaneCommand(t, script, moduleDir, adapterEnv, "coverage", outDir, "75", "workflow", "adapter")

	recordedArgs, err := os.ReadFile(covArgsLog)
	require.NoError(t, err)
	require.Equal(t, []string{
		"--config=.testcoverage.yml",
		"--profile=" + combinedProfilePath,
		"--threshold-total=75",
	}, strings.Fields(string(recordedArgs)))

	profileBytes, err := os.ReadFile(combinedProfilePath)
	require.NoError(t, err)
	stats := parseCoverageProfileCounts(t, string(profileBytes))

	// Workflow covered x > 0 and adapter covered x <= 0, so combined covers all of Work.
	workStats := stats["example.test/lanecontract/collaborator/work.go"]
	require.Positive(t, workStats.total, "collaborator work statements must appear in combined profile")
	require.Equal(t, workStats.total, workStats.covered, "combined workflow + adapter profile must union both Work branches")

	// Unit-only code must stay uncovered in the combined workflow + adapter profile.
	unitOnlyStats := stats["example.test/lanecontract/collaborator/unit_only.go"]
	require.Positive(t, unitOnlyStats.total, "unit-only collaborator statements must appear in combined profile")
	require.Zero(t, unitOnlyStats.covered, "unit-lane execution must not credit combined workflow + adapter coverage")

	// Packages with no tests must remain accounted for as uncovered statements.
	uncovered := stats["example.test/lanecontract/uncovered/main.go"]
	require.Positive(t, uncovered.total, "uncovered no-test package statements must appear in combined profile")
	require.Zero(t, uncovered.covered, "uncovered no-test package must remain uncovered")
}

func runLaneCommand(t *testing.T, script, dir string, env []string, args ...string) {
	t.Helper()

	cmd := exec.Command(script, args...)
	cmd.Dir = dir
	cmd.Env = env
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("test-lane.sh %v: %v\n%s", args, err, output)
	}
}

func readExecutionLog(t *testing.T, path string) []string {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return strings.Fields(string(data))
}

func buildMinimalGoOnlyPath(t *testing.T, binDir string) string {
	t.Helper()

	require.NoError(t, os.MkdirAll(binDir, 0o755))
	tools := []string{
		"bash", "sh", "go", "env",
		"basename", "cat", "chmod", "cp", "dirname", "find",
		"grep", "head", "mkdir", "nproc", "paste", "rm",
		"sort", "tail", "tr", "wc", "xargs",
	}
	for _, tool := range tools {
		resolved, err := exec.LookPath(tool)
		if err != nil {
			if tool == "nproc" {
				continue
			}
			t.Fatalf("locate %s for Go-only PATH: %v", tool, err)
		}
		require.NoError(t, os.Symlink(resolved, filepath.Join(binDir, tool)))
	}
	return binDir
}

func replacePathEnv(env []string, newPath string) []string {
	result := make([]string, 0, len(env)+1)
	replaced := false
	for _, entry := range env {
		if strings.HasPrefix(entry, "PATH=") {
			result = append(result, "PATH="+newPath)
			replaced = true
			continue
		}
		result = append(result, entry)
	}
	if !replaced {
		result = append(result, "PATH="+newPath)
	}
	return result
}

func fakeGoTestCoverageScript(argsLog string) string {
	return strings.Join([]string{
		"#!/bin/sh",
		"if [ \"$1\" = \"--version\" ]; then",
		"  printf 'go-test-coverage v2.23.1\\n'",
		"  exit 0",
		"fi",
		"printf '%s\\n' \"$@\" > " + strconv.Quote(argsLog),
		"exit 0",
		"",
	}, "\n")
}

func writeLaneFixtureFiles(t *testing.T, moduleDir string) {
	t.Helper()

	files := map[string]string{
		"go.mod":            "module example.test/lanecontract\n\ngo 1.26.1\n",
		".testcoverage.yml": "exclude:\n  paths: []\n",
		"collaborator/work.go": strings.Join([]string{
			"package collaborator",
			"",
			"func Work(x int) int {",
			"\tif x > 0 {",
			"\t\treturn x + 1",
			"\t}",
			"\treturn 0",
			"}",
			"",
		}, "\n"),
		"collaborator/unit_only.go": strings.Join([]string{
			"package collaborator",
			"",
			"func UnitOnly() int {",
			"\treturn 42",
			"}",
			"",
		}, "\n"),
		"uncovered/main.go": strings.Join([]string{
			"package main",
			"",
			"func main() {",
			"\tx := 1",
			"\t_ = x",
			"}",
			"",
		}, "\n"),
		"consumer/consumer_test.go": strings.Join([]string{
			"package consumer_test",
			"",
			"import (",
			"\t\"os\"",
			"\t\"testing\"",
			"",
			"\t\"example.test/lanecontract/collaborator\"",
			")",
			"",
			"func TestConsumerUnitOnly(t *testing.T) {",
			"\tf, err := os.OpenFile(os.Getenv(\"EXECUTION_LOG\"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)",
			"\tif err != nil {",
			"\t\tt.Fatal(err)",
			"\t}",
			"\tdefer func() { _ = f.Close() }()",
			"\tif _, err := f.WriteString(\"unit\\n\"); err != nil {",
			"\t\tt.Fatal(err)",
			"\t}",
			"\tif got := collaborator.UnitOnly(); got != 42 {",
			"\t\tt.Fatalf(\"UnitOnly() = %d, want 42\", got)",
			"\t}",
			"}",
			"",
		}, "\n"),
		"consumer/consumer_workflow_test.go": strings.Join([]string{
			"//go:build workflow",
			"",
			"package consumer_test",
			"",
			"import (",
			"\t\"os\"",
			"\t\"testing\"",
			"",
			"\t\"example.test/lanecontract/collaborator\"",
			")",
			"",
			"func TestIntegrationWorkflowConsumer(t *testing.T) {",
			"\tf, err := os.OpenFile(os.Getenv(\"EXECUTION_LOG\"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)",
			"\tif err != nil {",
			"\t\tt.Fatal(err)",
			"\t}",
			"\tdefer func() { _ = f.Close() }()",
			"\tif _, err := f.WriteString(\"workflow\\n\"); err != nil {",
			"\t\tt.Fatal(err)",
			"\t}",
			"\tif got := collaborator.Work(2); got != 3 {",
			"\t\tt.Fatalf(\"Work(2) = %d, want 3\", got)",
			"\t}",
			"}",
			"",
		}, "\n"),
		"consumer/consumer_adapter_test.go": strings.Join([]string{
			"//go:build adapter",
			"",
			"package consumer_test",
			"",
			"import (",
			"\t\"os\"",
			"\t\"testing\"",
			"",
			"\t\"example.test/lanecontract/collaborator\"",
			")",
			"",
			"func TestIntegrationAdapterContractConsumer(t *testing.T) {",
			"\tf, err := os.OpenFile(os.Getenv(\"EXECUTION_LOG\"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)",
			"\tif err != nil {",
			"\t\tt.Fatal(err)",
			"\t}",
			"\tdefer func() { _ = f.Close() }()",
			"\tif _, err := f.WriteString(\"adapter\\n\"); err != nil {",
			"\t\tt.Fatal(err)",
			"\t}",
			"\tif got := collaborator.Work(0); got != 0 {",
			"\t\tt.Fatalf(\"Work(0) = %d, want 0\", got)",
			"\t}",
			"}",
			"",
			"func TestIntegrationBinaryE2EConsumer(t *testing.T) {",
			"\tf, err := os.OpenFile(os.Getenv(\"EXECUTION_LOG\"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)",
			"\tif err != nil {",
			"\t\tt.Fatal(err)",
			"\t}",
			"\tdefer func() { _ = f.Close() }()",
			"\tif _, err := f.WriteString(\"binary-e2e\\n\"); err != nil {",
			"\t\tt.Fatal(err)",
			"\t}",
			"}",
			"",
		}, "\n"),
	}

	for rel, content := range files {
		path := filepath.Join(moduleDir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
}

type fileStatementCounts struct {
	total   int
	covered int
}

func parseCoverageProfileCounts(t *testing.T, profile string) map[string]fileStatementCounts {
	t.Helper()

	lines := strings.Split(strings.TrimSpace(profile), "\n")
	require.NotEmpty(t, lines)
	require.Equal(t, "mode: set", lines[0])

	type blockKey struct {
		file  string
		span  string
		stmts int
	}
	blocks := make(map[blockKey]bool)
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		require.Len(t, fields, 3, "invalid profile line %q", line)
		file, span, ok := strings.Cut(fields[0], ":")
		require.True(t, ok, "invalid profile location %q", fields[0])
		stmts, err := strconv.Atoi(fields[1])
		require.NoError(t, err)
		count, err := strconv.Atoi(fields[2])
		require.NoError(t, err)
		key := blockKey{file: file, span: span, stmts: stmts}
		blocks[key] = blocks[key] || count > 0
	}

	result := make(map[string]fileStatementCounts)
	for key, covered := range blocks {
		entry := result[key.file]
		entry.total += key.stmts
		if covered {
			entry.covered += key.stmts
		}
		result[key.file] = entry
	}
	return result
}
