//go:build integration

package testlane_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractTestLaneScriptPreservesCrossPackageAndUncoveredCoverage(t *testing.T) {
	script := filepath.Join(repositoryRoot(t), "scripts", "test-lane.sh")
	root := testutil.CanonicalTempDir(t)
	moduleDir := filepath.Join(root, "fixture")
	outDir := filepath.Join(root, "out")
	execLog := filepath.Join(root, "executions.log")

	writeLaneFixtureFiles(t, moduleDir)

	env := append(os.Environ(), "GOWORK=off", "EXECUTION_LOG="+execLog)

	build := exec.Command(script, "build", "unit", outDir)
	build.Dir = moduleDir
	build.Env = env
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build unit lane: %v\n%s", err, output)
	}
	_, statErr := os.Stat(execLog)
	require.ErrorIs(t, statErr, os.ErrNotExist, "build step must compile without executing tests")
	require.FileExists(t, filepath.Join(outDir, "unit", "bins", "consumer", "pkg.test"))

	run := exec.Command(script, "run", "unit", outDir)
	run.Dir = moduleDir
	run.Env = env
	if output, err := run.CombinedOutput(); err != nil {
		t.Fatalf("run unit lane: %v\n%s", err, output)
	}

	logBytes, err := os.ReadFile(execLog)
	require.NoError(t, err)
	require.Equal(t, []string{"unit"}, strings.Fields(string(logBytes)), "unit lane must execute only unit tests once")

	profileBytes, err := os.ReadFile(filepath.Join(outDir, "unit.cover"))
	require.NoError(t, err)
	stats := parseCoverageProfileCounts(t, string(profileBytes))

	collab := stats["example.test/lanecontract/collaborator/work.go"]
	require.Positive(t, collab.total, "collaborator package statements must appear in profile")
	require.Positive(t, collab.covered, "consumer test must credit collaborator package statements through -coverpkg")
	require.Less(t, collab.covered, collab.total, "unexecuted collaborator branch must remain uncovered")

	uncovered := stats["example.test/lanecontract/uncovered/main.go"]
	require.Positive(t, uncovered.total, "uncovered no-test package statements must appear in profile")
	require.Zero(t, uncovered.covered, "uncovered no-test package must remain uncovered")
}

func writeLaneFixtureFiles(t *testing.T, moduleDir string) {
	t.Helper()

	files := map[string]string{
		"go.mod": "module example.test/lanecontract\n\ngo 1.26.1\n",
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
			"func TestConsumerCreditsCollaborator(t *testing.T) {",
			"\tf, err := os.OpenFile(os.Getenv(\"EXECUTION_LOG\"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)",
			"\tif err != nil {",
			"\t\tt.Fatal(err)",
			"\t}",
			"\tdefer func() { _ = f.Close() }()",
			"\tif _, err := f.WriteString(\"unit\\n\"); err != nil {",
			"\t\tt.Fatal(err)",
			"\t}",
			"\tif got := collaborator.Work(2); got != 3 {",
			"\t\tt.Fatalf(\"Work(2) = %d, want 3\", got)",
			"\t}",
			"}",
			"",
		}, "\n"),
		"consumer/consumer_integration_test.go": strings.Join([]string{
			"//go:build integration",
			"",
			"package consumer_test",
			"",
			"import (",
			"\t\"os\"",
			"\t\"testing\"",
			")",
			"",
			"func TestIntegrationConsumerOnly(t *testing.T) {",
			"\tf, err := os.OpenFile(os.Getenv(\"EXECUTION_LOG\"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)",
			"\tif err != nil {",
			"\t\tt.Fatal(err)",
			"\t}",
			"\tdefer func() { _ = f.Close() }()",
			"\t_, _ = f.WriteString(\"integration\\n\")",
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
