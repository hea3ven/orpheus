package testlane_test

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hea3ven/orpheus/internal/testlane"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestRepositoryTestSourcesConformToConventions(t *testing.T) {
	violations, err := testlane.ValidateTestSources(repositoryRoot(t))
	if err != nil {
		t.Fatalf("validate repository test sources: %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("test-source convention violations:\n%s", strings.Join(violations, "\n"))
	}
}

func TestValidateTemporaryPathSourcesRejectsDirectTempDir(t *testing.T) {
	violations := validateTemporaryPathFixture(t, `package fixture

import "testing"

func TestFixture(t *testing.T) { _ = t.TempDir() }
`)

	if len(violations) != 1 || !strings.Contains(violations[0], "use testutil.CanonicalTempDir(t)") {
		t.Fatalf("violations = %v, want direct TempDir rejection", violations)
	}
}

func TestValidateTemporaryPathSourcesRejectsAbsoluteTmpPathTokens(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{name: "path", value: temporaryFixturePath()},
		{name: "JSON", value: `{"worktree":"` + temporaryFixturePath() + `"}`},
		{name: "YAML", value: "worktree: " + temporaryFixturePath()},
		{name: "shell", value: "report_dir=$(mktemp -d " + temporaryFixturePath() + ")"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			violations := validateTemporaryPathFixture(t, fixtureStringSource(test.value))
			if len(violations) != 1 || !strings.Contains(violations[0], "absolute /tmp fixture path") {
				t.Fatalf("violations = %v, want absolute /tmp token rejection", violations)
			}
		})
	}
}

func TestValidateTemporaryPathSourcesAllowsCanonicalAndDocumentedPaths(t *testing.T) {
	violations := validateTemporaryPathFixture(t, documentedTemporaryPathFixtureSource())

	if len(violations) != 0 {
		t.Fatalf("violations = %v, want canonical and documented paths allowed", violations)
	}
}

func TestValidateLaneSourcesSkipsGitDirectory(t *testing.T) {
	fsys := fstest.MapFS{
		".git/ignored_test.go": &fstest.MapFile{
			Data: []byte("package ignored\n\nfunc TestIntegrationWorkflowIgnored(t *testing.T) {}\n"),
		},
	}

	violations, err := testlane.ValidateLaneSourcesFS(fsys)
	if err != nil {
		t.Fatalf("validate fixture with .git directory: %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("violations = %v, want .git contents ignored", violations)
	}
}

func TestValidateLaneSourcesEnforcesThreeLaneMembership(t *testing.T) {
	t.Run("accepts valid unit workflow and adapter sources", func(t *testing.T) {
		fsys := fstest.MapFS{
			"unit_test.go":            &fstest.MapFile{Data: []byte("package fixture\n\nfunc TestUnitBehavior(t *testing.T) {}\n")},
			"unit_linux_test.go":      &fstest.MapFile{Data: []byte("//go:build linux\n\npackage fixture\n\nfunc TestUnitLinuxBehavior(t *testing.T) {}\n")},
			"sample_workflow_test.go": &fstest.MapFile{Data: []byte("//go:build workflow\n\npackage fixture\n\nfunc TestIntegrationWorkflowSample(t *testing.T) {}\n")},
			"sample_adapter_test.go":  &fstest.MapFile{Data: []byte("//go:build adapter\n\npackage fixture\n\nfunc TestIntegrationAdapterContractSample(t *testing.T) {}\nfunc TestIntegrationBinaryE2ESample(t *testing.T) {}\n")},
		}
		violations, err := testlane.ValidateLaneSourcesFS(fsys)
		require.NoError(t, err)
		require.Empty(t, violations)
	})

	for _, tt := range []struct {
		name     string
		contents string
		want     string
	}{
		{
			name:     "workflow tag with unit name",
			contents: "//go:build workflow\n\npackage fixture\n\nfunc TestWorkflowSample(t *testing.T) {}\n",
			want:     "TestWorkflowSample",
		},
		{
			name:     "workflow tag with adapter name",
			contents: "//go:build workflow\n\npackage fixture\n\nfunc TestIntegrationAdapterContractSample(t *testing.T) {}\n",
			want:     "TestIntegrationAdapterContractSample",
		},
		{
			name:     "adapter tag with unit name",
			contents: "//go:build adapter\n\npackage fixture\n\nfunc TestAdapterSample(t *testing.T) {}\n",
			want:     "TestAdapterSample",
		},
		{
			name:     "adapter tag with workflow name",
			contents: "//go:build adapter\n\npackage fixture\n\nfunc TestIntegrationWorkflowSample(t *testing.T) {}\n",
			want:     "TestIntegrationWorkflowSample",
		},
		{
			name:     "untagged workflow test",
			contents: "package fixture\n\nfunc TestIntegrationWorkflowSample(t *testing.T) {}\n",
			want:     "//go:build workflow",
		},
		{
			name:     "untagged adapter contract test",
			contents: "package fixture\n\nfunc TestIntegrationAdapterContractSample(t *testing.T) {}\n",
			want:     "//go:build adapter",
		},
		{
			name:     "untagged binary e2e test",
			contents: "package fixture\n\nfunc TestIntegrationBinaryE2ESample(t *testing.T) {}\n",
			want:     "//go:build adapter",
		},
		{
			name:     "untagged generic TestIntegration prefix",
			contents: "package fixture\n\nfunc TestIntegrationOther(t *testing.T) {}\n",
			want:     "TestIntegrationOther",
		},
		{
			name:     "legacy integration tag",
			contents: "//go:build integration\n\npackage fixture\n\nfunc TestIntegrationWorkflowSample(t *testing.T) {}\n",
			want:     "legacy //go:build integration",
		},
		{
			name:     "compound workflow or adapter tag",
			contents: "//go:build workflow || adapter\n\npackage fixture\n\nfunc TestIntegrationWorkflowSample(t *testing.T) {}\n",
			want:     "must be exactly //go:build workflow or //go:build adapter",
		},
		{
			name:     "negated workflow tag",
			contents: "//go:build !workflow\n\npackage fixture\n\nfunc TestUnitSample(t *testing.T) {}\n",
			want:     "must be exactly //go:build workflow or //go:build adapter",
		},
		{
			name:     "compound adapter and os tag",
			contents: "//go:build adapter && linux\n\npackage fixture\n\nfunc TestIntegrationAdapterContractSample(t *testing.T) {}\n",
			want:     "must be exactly //go:build workflow or //go:build adapter",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fsys := fstest.MapFS{
				"lane_test.go": &fstest.MapFile{Data: []byte(tt.contents)},
			}
			violations, err := testlane.ValidateLaneSourcesFS(fsys)
			require.NoError(t, err)
			require.Len(t, violations, 1, "violations = %v", violations)
			require.Contains(t, violations[0], tt.want)
		})
	}
}

func validateTemporaryPathFixture(t *testing.T, contents string) []string {
	t.Helper()

	root := testutil.CanonicalTempDir(t)
	path := filepath.Join(root, "fixture_test.go")
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("write temporary-path fixture: %v", err)
	}
	violations, err := testlane.ValidateTemporaryPathSources(root)
	if err != nil {
		t.Fatalf("validate temporary-path fixture: %v", err)
	}
	return violations
}

func fixtureStringSource(value string) string {
	return "package fixture\n\nconst fixtureValue = " + strconv.Quote(value) + "\n"
}

func documentedTemporaryPathFixtureSource() string {
	const reason = "Path identity is intentionally irrelevant to this isolated fixture."

	return strings.Join([]string{
		"package fixture",
		"",
		`import "testing"`,
		"",
		"func TestFixture(t *testing.T) {",
		"\t_ = testutil.CanonicalTempDir(t)",
		"\t_ = t.TempDir() //nolint:forbidigo // " + reason,
		"}",
		"",
		"const fixturePath = " + strconv.Quote(temporaryFixturePath()) + " // orpheus:allow-absolute-tmp-path -- " + reason,
		"const shell = " + strconv.Quote("report_dir=$(mktemp -d "+temporaryFixturePath()+")") + " // orpheus:allow-absolute-tmp-path -- " + reason,
		"",
	}, "\n")
}

func temporaryFixturePath() string {
	return "/tm" + "p/fixture"
}

func TestLaneCommandsUseSharedConvention(t *testing.T) {
	contents, err := os.ReadFile(filepath.Join(repositoryRoot(t), "Makefile"))
	require.NoError(t, err)
	conventions := parseMakefileConventions(string(contents))
	for _, tt := range []struct {
		target string
		want   []string
	}{
		{target: "test-unit", want: []string{"go", "test", "./..."}},
		{target: "test-workflow", want: []string{"go", "test", "-tags=" + testlane.WorkflowBuildTag, "-run", "'" + testlane.WorkflowTestPattern + "'", "./..."}},
		{target: "test-adapter", want: []string{"go", "test", "-tags=" + testlane.AdapterBuildTag, "-run", "'" + testlane.AdapterTestPattern + "'", "./..."}},
	} {
		t.Run(tt.target, func(t *testing.T) {
			commands := conventions.goCommands(tt.target)
			require.Len(t, commands, 1, "effective Go commands for %s", tt.target)
			require.GreaterOrEqual(t, len(commands[0]), 2)
			require.Equal(t, tt.want[:2], commands[0][:2])
			arguments, expected := slices.Clone(commands[0][2:]), slices.Clone(tt.want[2:])
			slices.Sort(arguments)
			slices.Sort(expected)
			if !slices.Equal(arguments, expected) {
				t.Fatalf("effective Go commands for %s = %v, want %v", tt.target, commands, tt.want)
			}
		})
	}
	for _, recipe := range conventions.expandedRecipes("test-workflow") {
		require.NotContains(t, recipe, "bd", "test-workflow must not require bd")
		require.NotContains(t, recipe, "dolt", "test-workflow must not require dolt")
	}

	require.Equal(t, testlane.WorkflowBuildTag, conventions.variables["WORKFLOW_BUILD_TAG"])
	require.Equal(t, testlane.WorkflowTestPattern, conventions.variables["WORKFLOW_TEST_PATTERN"])
	require.Equal(t, testlane.AdapterBuildTag, conventions.variables["ADAPTER_BUILD_TAG"])
	require.Equal(t, testlane.AdapterTestPattern, conventions.variables["ADAPTER_TEST_PATTERN"])
	require.NotEmpty(t, conventions.variables["COVERAGE_MIN"])
	require.NotContains(t, conventions.variables, "UNIT_COVERAGE_MIN")
	require.NotContains(t, conventions.variables, "INTEGRATION_BUILD_TAG")
	require.NotContains(t, conventions.variables, "INTEGRATION_TEST_PATTERN")
	require.NotContains(t, conventions.recipes, "check-unit-coverage")
	require.NotContains(t, conventions.recipes, "test-integration")

	checkCoverageJoined := strings.Join(conventions.expandedRecipes("check-coverage"), " ")
	require.Contains(t, checkCoverageJoined, "./scripts/test-lane.sh coverage")
	require.Contains(t, checkCoverageJoined, "workflow adapter")

	require.Equal(t, []string{"golangci-lint run ./..."}, conventions.expandedRecipes("lint"))
	require.Equal(t, []string{
		"build-unit-tests",
		"run-unit-tests",
		"build-workflow-tests",
		"run-workflow-tests",
		"build-adapter-tests",
		"run-adapter-tests",
		"check-coverage",
	}, conventions.makeInvocations("quality"))
	require.Equal(t, []string{"test-unit"}, conventions.dependencies["test"])
	require.Equal(t, []string{"quality"}, conventions.dependencies["coverage"])
	require.Equal(t, []string{"fmt", "quality", "lint", "build"}, conventions.dependencies["check"])
}

func TestPullRequestCIUsesSharedLaneConvention(t *testing.T) {
	contents, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github", "workflows", "quality-gate.yml"))
	require.NoError(t, err)

	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				ID   string `yaml:"id"`
				Name string `yaml:"name"`
				If   string `yaml:"if"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(contents, &workflow))
	job, ok := workflow.Jobs["quality"]
	require.True(t, ok, "quality job must exist in quality-gate.yml")

	type makeStep struct {
		id  string
		run string
		iff string
	}
	var got []makeStep
	for _, step := range job.Steps {
		trimmed := strings.TrimSpace(step.Run)
		if strings.HasPrefix(trimmed, "make ") {
			got = append(got, makeStep{id: step.ID, run: trimmed, iff: step.If})
		}
	}

	want := []struct {
		id         string
		run        string
		ifContains []string
	}{
		{id: "build-unit", run: `make build-unit-tests COVERAGE_DIR="$COVERAGE_DIR"`, ifContains: []string{"steps.setup.outcome == 'success'"}},
		{id: "run-unit", run: `make run-unit-tests COVERAGE_DIR="$COVERAGE_DIR"`, ifContains: []string{"steps.build-unit.outcome == 'success'"}},
		{id: "build-workflow", run: `make build-workflow-tests COVERAGE_DIR="$COVERAGE_DIR"`, ifContains: []string{"steps.setup.outcome == 'success'"}},
		{id: "run-workflow", run: `make run-workflow-tests COVERAGE_DIR="$COVERAGE_DIR"`, ifContains: []string{"steps.build-workflow.outcome == 'success'"}},
		{id: "build-adapter", run: `make build-adapter-tests COVERAGE_DIR="$COVERAGE_DIR"`, ifContains: []string{"steps.setup.outcome == 'success'"}},
		{id: "run-adapter", run: `make run-adapter-tests COVERAGE_DIR="$COVERAGE_DIR"`, ifContains: []string{"steps.build-adapter.outcome == 'success'"}},
		{id: "coverage", run: `make check-coverage COVERAGE_DIR="$COVERAGE_DIR"`, ifContains: []string{"steps.run-workflow.outcome == 'success'", "steps.run-adapter.outcome == 'success'"}},
		{id: "lint", run: "make lint", ifContains: []string{"steps.setup.outcome == 'success'"}},
		{id: "build", run: "make build", ifContains: []string{"steps.setup.outcome == 'success'"}},
	}

	require.Len(t, got, len(want), "CI make steps = %+v", got)
	for i, expected := range want {
		require.Equal(t, expected.id, got[i].id)
		require.Equal(t, expected.run, got[i].run)
		for _, clause := range expected.ifContains {
			require.Contains(t, got[i].iff, clause, "step %s condition", expected.id)
		}
	}
}

type makefileConventions struct {
	variables    map[string]string
	dependencies map[string][]string
	recipes      map[string][]string
}

func parseMakefileConventions(contents string) makefileConventions {
	conventions := makefileConventions{variables: map[string]string{}, dependencies: map[string][]string{}, recipes: map[string][]string{}}
	var targets []string
	for _, raw := range strings.Split(contents, "\n") {
		if strings.HasPrefix(raw, "\t") {
			command := strings.TrimSpace(strings.TrimLeft(raw, "\t@"))
			for _, target := range targets {
				conventions.recipes[target] = append(conventions.recipes[target], command)
			}
			continue
		}
		line := strings.TrimSpace(strings.SplitN(raw, "#", 2)[0])
		if line == "" {
			continue
		}
		targets = nil
		if name, value, ok := strings.Cut(line, ":="); ok {
			conventions.variables[strings.TrimSpace(name)] = strings.TrimSpace(value)
		} else if names, deps, ok := strings.Cut(line, ":"); ok {
			targets = strings.Fields(names)
			for _, target := range targets {
				conventions.dependencies[target] = strings.Fields(deps)
			}
		}
	}
	return conventions
}

func (m makefileConventions) expandedRecipes(target string) []string {
	var expanded []string
	for _, recipe := range m.recipes[target] {
		for range len(m.variables) {
			for name, value := range m.variables {
				recipe = strings.ReplaceAll(recipe, "$("+name+")", value)
			}
		}
		expanded = append(expanded, recipe)
	}
	return expanded
}

func (m makefileConventions) goCommands(target string) [][]string {
	var commands [][]string
	for _, recipe := range m.expandedRecipes(target) {
		fields := strings.Fields(recipe)
		if len(fields) >= 2 && fields[0] == "go" {
			commands = append(commands, fields)
		}
	}
	return commands
}

func (m makefileConventions) makeInvocations(target string) []string {
	var invoked []string
	for _, recipe := range m.expandedRecipes(target) {
		fields := strings.Fields(recipe)
		for index := 0; index < len(fields); index++ {
			if fields[index] != "$(MAKE)" && fields[index] != "${MAKE}" {
				continue
			}
			for index++; index < len(fields); index++ {
				raw := fields[index]
				if raw == "&&" || raw == "||" || raw == "|" || raw == ";" || raw == ")" || raw == `\` {
					break
				}
				token := strings.TrimRight(raw, ";)")
				if token != "" && !strings.HasPrefix(token, "-") && !strings.Contains(token, "=") {
					invoked = append(invoked, token)
				}
				if strings.HasSuffix(raw, ";") || strings.HasSuffix(raw, ")") {
					break
				}
			}
		}
	}
	return invoked
}

func repositoryRoot(t *testing.T) string {
	t.Helper()

	_, path, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test source path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(path), "..", ".."))
}
