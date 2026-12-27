// Package testlane defines structural test-lane conventions shared by test tooling.
package testlane

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// WorkflowBuildTag selects workflow test sources.
	WorkflowBuildTag = "workflow"
	// WorkflowTestPattern selects workflow test scenarios by name.
	WorkflowTestPattern = "^TestIntegrationWorkflow"
	// AdapterBuildTag selects adapter-contract and binary E2E test sources.
	AdapterBuildTag = "adapter"
	// AdapterTestPattern selects adapter-contract and binary E2E tests by name.
	AdapterTestPattern = "^TestIntegration(AdapterContract|BinaryE2E)"

	legacyIntegrationBuildTag   = "integration"
	directTempDirSuppression    = "nolint:forbidigo"
	absoluteTmpPathSuppression  = "orpheus:allow-absolute-tmp-path"
	canonicalTempDirReplacement = "testutil.CanonicalTempDir(t)"
)

type testLane string

const (
	laneUnit     testLane = "unit"
	laneWorkflow testLane = "workflow"
	laneAdapter  testLane = "adapter"
)

// ValidateLaneSourcesFS reports test bodies in fsys that would be omitted from,
// or selected by more than one of, the unit, workflow, and adapter lanes.
// Untagged test bodies belong to the unit lane; workflow-tagged bodies belong
// only to the workflow lane; adapter-tagged bodies belong only to the adapter
// lane. Name conventions keep each lane's Go test filter aligned with its
// structural build-tag membership.
func ValidateLaneSourcesFS(fsys fs.FS) ([]string, error) {
	return validateTestSourcesFS(fsys, "", true, false)
}

// ValidateTestSources reports all repository test-source convention violations
// in one pass. It combines test-lane and temporary-path validation so routine
// validation only parses each test source once.
func ValidateTestSources(root string) ([]string, error) {
	return validateTestSourcesFS(os.DirFS(root), root, true, true)
}

// ValidateTemporaryPathSources reports test-source paths that can retain a
// platform-specific temporary-directory alias. Tests must use
// testutil.CanonicalTempDir instead of testing.TB.TempDir. Absolute /tmp paths
// are fixture values only when a same-line documented suppression explains why
// their identity is intentionally irrelevant.
func ValidateTemporaryPathSources(root string) ([]string, error) {
	return validateTestSourcesFS(os.DirFS(root), root, false, true)
}

func validateTestSourcesFS(fsys fs.FS, rootPrefix string, validateLanes bool, validateTemporaryPaths bool) ([]string, error) {
	var violations []string
	fileSet := token.NewFileSet()
	err := fs.WalkDir(fsys, ".", func(rel string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}

		contents, err := fs.ReadFile(fsys, rel)
		if err != nil {
			return err
		}
		displayPath := rel
		if rootPrefix != "" {
			displayPath = filepath.Join(rootPrefix, filepath.FromSlash(rel))
		}
		sourceViolations, err := validateTestSourceContents(displayPath, contents, fileSet, validateLanes, validateTemporaryPaths)
		if err != nil {
			return err
		}
		violations = append(violations, sourceViolations...)
		return nil
	})
	return violations, err
}

func validateTestSourceContents(path string, contents []byte, fileSet *token.FileSet, validateLanes bool, validateTemporaryPaths bool) ([]string, error) {
	file, err := parser.ParseFile(fileSet, path, contents, parser.ParseComments)
	if err != nil {
		return nil, err
	}

	var violations []string
	if validateLanes {
		lane, laneViolations, err := classifySourceLane(path, contents)
		if err != nil {
			return nil, err
		}
		violations = append(violations, laneViolations...)
		if len(laneViolations) == 0 {
			violations = append(violations, validateLaneTestNames(path, lane, topLevelTestNames(file))...)
		}
	}
	if validateTemporaryPaths {
		violations = append(violations, temporaryPathViolations(file, fileSet)...)
	}
	return violations, nil
}

func validateLaneTestNames(path string, lane testLane, names []string) []string {
	var violations []string
	for _, name := range names {
		isWorkflowName := strings.HasPrefix(name, "TestIntegrationWorkflow")
		isAdapterName := strings.HasPrefix(name, "TestIntegrationAdapterContract") || strings.HasPrefix(name, "TestIntegrationBinaryE2E")
		isIntegrationPrefixed := strings.HasPrefix(name, "TestIntegration")

		switch lane {
		case laneWorkflow:
			if !isWorkflowName {
				violations = append(violations, fmt.Sprintf("%s: workflow-tagged top-level test %s must begin TestIntegrationWorkflow", path, name))
			}
		case laneAdapter:
			if !isAdapterName {
				violations = append(violations, fmt.Sprintf("%s: adapter-tagged top-level test %s must begin TestIntegrationAdapterContract or TestIntegrationBinaryE2E", path, name))
			}
		case laneUnit:
			switch {
			case isWorkflowName:
				violations = append(violations, fmt.Sprintf("%s: %s must be declared in a //go:build %s test source", path, name, WorkflowBuildTag))
			case isAdapterName:
				violations = append(violations, fmt.Sprintf("%s: %s must be declared in a //go:build %s test source", path, name, AdapterBuildTag))
			case isIntegrationPrefixed:
				violations = append(violations, fmt.Sprintf("%s: unit top-level test %s must not begin TestIntegration", path, name))
			}
		}
	}
	return violations
}

func temporaryPathViolations(file *ast.File, fileSet *token.FileSet) []string {
	var violations []string
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			if isDirectTestingTempDirCall(node) && !hasSameLineSuppression(file.Comments, fileSet, node.Pos(), directTempDirSuppression, "//") {
				violations = append(violations, temporaryPathViolation(fileSet, node.Pos(), "direct TempDir call; use "+canonicalTempDirReplacement))
			}
		case *ast.BasicLit:
			if hasAbsoluteTmpPathToken(node) && !hasSameLineSuppression(file.Comments, fileSet, node.Pos(), absoluteTmpPathSuppression, "--") {
				violations = append(violations, temporaryPathViolation(fileSet, node.Pos(), "absolute /tmp fixture path requires "+absoluteTmpPathSuppression+" -- reason"))
			}
		}
		return true
	})
	return violations
}

func isDirectTestingTempDirCall(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "TempDir" || len(call.Args) != 0 {
		return false
	}
	receiver, ok := selector.X.(*ast.Ident)
	return ok && receiver.Name != "os"
}

func hasAbsoluteTmpPathToken(literal *ast.BasicLit) bool {
	if literal.Kind != token.STRING {
		return false
	}
	value, err := strconv.Unquote(literal.Value)
	return err == nil && containsAbsoluteTmpPathToken(value)
}

func containsAbsoluteTmpPathToken(value string) bool {
	const tmpPathPrefix = "/tmp/"

	for offset := 0; ; {
		index := strings.Index(value[offset:], tmpPathPrefix)
		if index == -1 {
			return false
		}
		index += offset
		if index == 0 || isAbsoluteTmpPathBoundary(lastRune(value[:index])) {
			return true
		}
		offset = index + len(tmpPathPrefix)
	}
}

func isAbsoluteTmpPathBoundary(previous rune) bool {
	return !unicode.IsLetter(previous) && !unicode.IsNumber(previous) && previous != '_' && previous != '.'
}

func lastRune(value string) rune {
	previous, _ := utf8.DecodeLastRuneInString(value)
	return previous
}

func hasSameLineSuppression(comments []*ast.CommentGroup, fileSet *token.FileSet, position token.Pos, directive string, separator string) bool {
	line := fileSet.Position(position).Line
	for _, group := range comments {
		for _, comment := range group.List {
			if fileSet.Position(comment.Pos()).Line != line {
				continue
			}
			text := strings.TrimSpace(strings.TrimPrefix(comment.Text, "//"))
			if !strings.HasPrefix(text, directive) {
				continue
			}
			explanation := strings.TrimSpace(strings.TrimPrefix(text, directive))
			if strings.HasPrefix(explanation, separator) && strings.TrimSpace(strings.TrimPrefix(explanation, separator)) != "" {
				return true
			}
		}
	}
	return false
}

func temporaryPathViolation(fileSet *token.FileSet, position token.Pos, message string) string {
	location := fileSet.Position(position)
	return fmt.Sprintf("%s:%d: %s", location.Filename, location.Line, message)
}

func classifySourceLane(path string, contents []byte) (testLane, []string, error) {
	var buildLines []string
	for _, raw := range strings.Split(string(contents), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "package ") {
			break
		}
		if strings.HasPrefix(line, "//go:build ") {
			buildLines = append(buildLines, line)
		}
	}
	if len(buildLines) == 0 {
		return laneUnit, nil, nil
	}
	if len(buildLines) > 1 {
		return "", []string{fmt.Sprintf("%s: multiple //go:build directives are not allowed", path)}, nil
	}

	expr, err := constraint.Parse(buildLines[0])
	if err != nil {
		return "", nil, fmt.Errorf("parse build constraint in %s: %w", path, err)
	}
	tags := collectConstraintTags(expr)
	if tags[legacyIntegrationBuildTag] {
		return "", []string{fmt.Sprintf("%s: legacy //go:build %s is unsupported; use //go:build %s or //go:build %s", path, legacyIntegrationBuildTag, WorkflowBuildTag, AdapterBuildTag)}, nil
	}
	if !tags[WorkflowBuildTag] && !tags[AdapterBuildTag] {
		return laneUnit, nil, nil
	}
	switch expr.String() {
	case WorkflowBuildTag:
		return laneWorkflow, nil, nil
	case AdapterBuildTag:
		return laneAdapter, nil, nil
	default:
		return "", []string{fmt.Sprintf("%s: lane build constraint %q must be exactly //go:build %s or //go:build %s", path, expr.String(), WorkflowBuildTag, AdapterBuildTag)}, nil
	}
}

func collectConstraintTags(expr constraint.Expr) map[string]bool {
	tags := make(map[string]bool)
	var walk func(constraint.Expr)
	walk = func(node constraint.Expr) {
		switch node := node.(type) {
		case *constraint.TagExpr:
			tags[node.Tag] = true
		case *constraint.NotExpr:
			walk(node.X)
		case *constraint.AndExpr:
			walk(node.X)
			walk(node.Y)
		case *constraint.OrExpr:
			walk(node.X)
			walk(node.Y)
		}
	}
	walk(expr)
	return tags
}

func topLevelTestNames(file *ast.File) []string {
	var names []string
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Recv != nil || function.Name.Name == "TestMain" || !isGoTestName(function.Name.Name) {
			continue
		}
		names = append(names, function.Name.Name)
	}
	return names
}

func isGoTestName(name string) bool {
	if !strings.HasPrefix(name, "Test") {
		return false
	}
	if len(name) == len("Test") {
		return true
	}
	runeAfterPrefix, _ := utf8.DecodeRuneInString(name[len("Test"):])
	return !unicode.IsLower(runeAfterPrefix)
}
