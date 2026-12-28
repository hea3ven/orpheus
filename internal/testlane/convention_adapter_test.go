//go:build adapter

package testlane_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/testlane"
	"github.com/hea3ven/orpheus/internal/testutil"
)

func TestIntegrationAdapterContractValidateTemporaryPathSourcesRejectsDirectTempDir(t *testing.T) {
	violations := validateTemporaryPathFixture(t, `package fixture

import "testing"

func TestFixture(t *testing.T) { _ = t.TempDir() }
`)

	if len(violations) != 1 || !strings.Contains(violations[0], "use testutil.CanonicalTempDir(t)") {
		t.Fatalf("violations = %v, want direct TempDir rejection", violations)
	}
}

func TestIntegrationAdapterContractValidateTemporaryPathSourcesRejectsAbsoluteTmpPathTokens(t *testing.T) {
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

func TestIntegrationAdapterContractValidateTemporaryPathSourcesAllowsCanonicalAndDocumentedPaths(t *testing.T) {
	violations := validateTemporaryPathFixture(t, documentedTemporaryPathFixtureSource())

	if len(violations) != 0 {
		t.Fatalf("violations = %v, want canonical and documented paths allowed", violations)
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
