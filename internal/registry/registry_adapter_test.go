//go:build adapter

package registry_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskbranch"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractStoreSaveLoadRoundTrip(t *testing.T) {
	paths := newTestPaths(t)
	store := registry.NewStore(paths)
	want := registry.Registry{Repos: []registry.Repo{{
		ID:                     "orpheus",
		Name:                   "orpheus",
		Path:                   filepath.Join(testutil.CanonicalTempDir(t), "repos", "orpheus"),
		Remote:                 "git@example.com:org/orpheus.git",
		DefaultBranch:          "main",
		BeadsMode:              registry.BeadsModeLocal,
		BeadsPrefix:            "op",
		SummaryGuidance:        "Use sentence-case summaries without a type prefix.",
		SummaryGuidanceStyle:   registry.SummaryGuidanceStyleCapitalized,
		TitleTemplate:          "[{{external_ref}}] {{summary}}",
		WorkDirectory:          taskbranch.WorkDirectoryRepoRoot,
		PRDraft:                boolPtr(false),
		IncludePRReviewProcess: boolPtr(false),
		ReviewPipeline:         "go-standard",
		ReviewPipelineAliases: map[string]string{
			"quick": "go-standard",
		},
	}}}
	want.Repos[0].Path = filepath.Clean(want.Repos[0].Path)

	if err := store.Save(want); err != nil {
		t.Fatalf("save registry: %v", err)
	}

	registryPath, err := paths.DataPath("registry.yaml")
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}
	onDisk, err := os.ReadFile(registryPath)
	if err != nil {
		t.Fatalf("read registry file: %v", err)
	}
	if !strings.Contains(string(onDisk), "repos:") || !strings.Contains(string(onDisk), "review_pipeline_aliases:") {
		t.Fatalf("registry file is not human-editable YAML: %s", onDisk)
	}

	got, err := store.Load()
	if err != nil {
		t.Fatalf("load registry: %v", err)
	}
	assertRepos(t, got.Repos, want.Repos)
}

func TestIntegrationAdapterContractStoreLoadsRegistryAndRejectsInvalidConfiguration(t *testing.T) {
	for _, tt := range []struct {
		name, contents string
		missing        bool
		wantErrors     []string
	}{
		{name: "missing", missing: true},
		{name: "empty"},
		{name: "valid empty", contents: "repos: []\n"},
		{name: "invalid alias", contents: "repos:\n  - id: alpha\n    name: alpha\n    path: /fixture/alpha\n    review_pipeline_aliases:\n      \" \": standard\n", wantErrors: []string{"review_pipeline_aliases name is required"}},
		{name: "invalid summary style", contents: "repos:\n  - id: alpha\n    name: alpha\n    path: /fixture/alpha\n    summary_guidance_style: informal\n", wantErrors: []string{`summary_guidance_style "informal" is invalid`, `expected "typed" or "capitalized"`}},
		{name: "invalid work directory", contents: "repos:\n  - id: alpha\n    name: alpha\n    path: /fixture/alpha\n    work_directory: repo_root\n", wantErrors: []string{`repo work_directory is invalid`, `expected "worktree" or "repo-root"`}},
		{name: "malformed YAML", contents: "repos: [unterminated\n", wantErrors: []string{"load repo registry", "registry.yaml"}},
		{name: "unknown field", contents: "repos: []\nunknown: true\n", wantErrors: []string{"field unknown not found"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			paths := newTestPaths(t)
			if !tt.missing {
				writeDataFile(t, paths, "registry.yaml", tt.contents)
			}
			got, err := registry.NewStore(paths).Load()
			if len(tt.wantErrors) != 0 {
				if err == nil {
					t.Fatal("invalid registry loaded successfully")
				}
				for _, want := range tt.wantErrors {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("load error = %v, want %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("load registry: %v", err)
			}
			if len(got.Repos) != 0 {
				t.Fatalf("repos = %#v, want empty", got.Repos)
			}
		})
	}
}

func TestIntegrationAdapterContractStoreSaveRejectsInvalidRegistry(t *testing.T) {
	store := registry.NewStore(newTestPaths(t))

	err := store.Save(registry.Registry{Repos: []registry.Repo{{ID: "missing-path", Name: "missing-path"}}})
	if err == nil {
		t.Fatal("save invalid registry succeeded, want error")
	}
	if !strings.Contains(err.Error(), "save repo registry") || !strings.Contains(err.Error(), "repo path is required") {
		t.Fatalf("error is not actionable: %v", err)
	}
}

func TestIntegrationAdapterContractManagedBeadsDirRejectsUnsafeRepoIDs(t *testing.T) {
	paths := newTestPaths(t)
	for _, repoID := range []string{"", ".", "..", "nested/alpha", `nested\\alpha`} {
		t.Run(repoID, func(t *testing.T) {
			_, err := registry.ManagedBeadsDir(paths, repoID)
			if err == nil {
				t.Fatal("managed beads dir succeeded, want error")
			}
		})
	}
}

func TestIntegrationAdapterContractStoreBeadsDirUsesRepoMode(t *testing.T) {
	paths, dataRoot := newTestPathsWithDataRoot(t)
	store := registry.NewStore(paths)
	localPath := filepath.Join(testutil.CanonicalTempDir(t), "local")

	tests := []struct {
		name      string
		repo      registry.Repo
		want      string
		wantError bool
	}{
		{name: "missing mode", repo: registry.Repo{ID: "alpha", Name: "alpha", Path: "/fixture/alpha"}, wantError: true},
		{
			name: "local mode uses repo path",
			repo: registry.Repo{ID: "local", Name: "Local", Path: localPath, BeadsMode: registry.BeadsModeLocal, BeadsPrefix: "lp"},
			want: localPath,
		},
		{
			name: "managed mode uses data root",
			repo: registry.Repo{ID: " managed ", Name: "Managed", Path: filepath.Join(testutil.CanonicalTempDir(t), "managed"), BeadsMode: registry.BeadsModeManaged, BeadsPrefix: "mp"},
			want: filepath.Join(dataRoot, "repos", "managed", "beads"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := store.BeadsDir(tt.repo)
			if tt.wantError {
				if err == nil || !strings.Contains(err.Error(), "has no beads_mode") || !strings.Contains(err.Error(), "registry.yaml") {
					t.Fatalf("beads dir error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("beads dir: %v", err)
			}
			if got != tt.want {
				t.Fatalf("beads dir = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIntegrationAdapterContractRegistryProjectsMixedSourcesWithoutChangingLegacyBeads(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	store := registry.NewStore(paths)
	legacy := registry.Repo{ID: "legacy", Name: "legacy", Path: filepath.Join(root, "legacy"), BeadsMode: "local", BeadsPrefix: "bd"}
	managed := registry.Repo{ID: "managed", Name: "managed", Path: filepath.Join(root, "managed"), BeadsMode: "managed", BeadsPrefix: "bm"}
	modern := registry.Repo{ID: "modern", Name: "modern", Path: filepath.Join(root, "modern"), TaskSource: "gig", TaskMode: "managed", TaskPrefix: "gg"}
	require.NoError(t, store.Save(registry.Registry{Repos: []registry.Repo{legacy, managed, modern}}))
	reg, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, []registry.Repo{legacy, managed, modern}, reg.Repos)
	sources, err := store.TaskRepositorySources(reg)
	require.NoError(t, err)
	assert.Equal(t, "beads", sources[0].Kind)
	assert.Equal(t, legacy.Path, sources[0].BackendDir)
	assert.False(t, sources[0].MaintenanceOwned)
	assert.Equal(t, "beads", sources[1].Kind)
	assert.True(t, sources[1].MaintenanceOwned)
	assert.Equal(t, "gig", sources[2].Kind)
	assert.Equal(t, "gg", sources[2].Repository.TaskIDPrefix)
	assert.True(t, sources[2].MaintenanceOwned)
	assert.Equal(t, filepath.Join(root, "data", "repos", "modern", "gig"), sources[2].BackendDir)
	resolved, err := reg.Resolve("gg")
	require.NoError(t, err)
	assert.Equal(t, modern, resolved)
	_, err = store.BeadsDir(modern)
	assert.ErrorContains(t, err, "applies only to Beads")
	_, err = store.ManagedGigDir("../outside")
	require.Error(t, err)
	collision := registry.Repo{ID: "collision", Name: "collision", Path: filepath.Join(root, "collision"), TaskSource: "gig", TaskMode: "managed", TaskPrefix: "bd"}
	assert.ErrorContains(t, reg.Add(collision), "duplicate task prefix")
}

func TestIntegrationAdapterContractTaskRepositorySourcesProjectsNormalizedRegistryValues(t *testing.T) {
	dataRoot := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(testutil.CanonicalTempDir(t), dataRoot)
	if err != nil {
		t.Fatalf("new paths: %v", err)
	}
	store := registry.NewStore(paths)
	includeReview := true
	registered := registry.Registry{Repos: []registry.Repo{{
		ID: " alpha ", Name: " Alpha ", Path: filepath.Join(testutil.CanonicalTempDir(t), "repo"),
		BeadsMode: registry.BeadsModeManaged, BeadsPrefix: " op ", DefaultBranch: " main ",
		WorkDirectory: taskbranch.WorkDirectory(" repo-root "),
		PRDraft:       &includeReview, IncludePRReviewProcess: &includeReview, ReviewPipelineAliases: map[string]string{" local ": " default "},
	}}}
	sources, err := store.TaskRepositorySources(registered)
	if err != nil {
		t.Fatalf("TaskRepositorySources() error = %v", err)
	}
	if len(sources) != 1 {
		t.Fatalf("sources = %#v", sources)
	}
	source := sources[0]
	if source.Repository.ID != "alpha" || source.Repository.Name != "Alpha" || source.Repository.TaskIDPrefix != "op" || source.Repository.DefaultBranch != "main" || source.Repository.BranchTemplate != "orpheus/{{task_id}}" || source.Repository.WorkDirectory != "repo-root" {
		t.Fatalf("repository = %#v", source.Repository)
	}
	if source.BackendDir != filepath.Join(dataRoot, "repos", "alpha", "beads") {
		t.Fatalf("backend dir = %q", source.BackendDir)
	}
	if !source.MaintenanceOwned {
		t.Fatal("managed source did not retain maintenance ownership")
	}
	if source.Repository.PRDraft == nil || !*source.Repository.PRDraft {
		t.Fatal("task source lost PR draft override")
	}
	*source.Repository.PRDraft = false
	source.Repository.ReviewPipelineAliases["local"] = "changed"
	if source.Repository.IncludePRReviewProcess != nil {
		*source.Repository.IncludePRReviewProcess = false
	}
	if registered.Repos[0].ReviewPipelineAliases[" local "] != " default " || !*registered.Repos[0].IncludePRReviewProcess || !*registered.Repos[0].PRDraft {
		t.Fatalf("task source aliases or bool pointer were not independently cloned")
	}
}

func TestIntegrationAdapterContractTaskRepositorySourcesResolveRepositoryThenGlobalTemplates(t *testing.T) {
	tests := []struct {
		name            string
		globalConfig    map[string]any
		setRepository   func(*registry.Repo)
		resolvedSource  func(task.Repository) string
		globalValue     string
		repositoryValue string
	}{
		{
			name:         "publication title",
			globalConfig: map[string]any{"publication": map[string]any{"title_template": "[{{external_ref}}] {{summary}}"}},
			setRepository: func(repo *registry.Repo) {
				repo.TitleTemplate = "[REPO] {{summary}}"
			},
			resolvedSource:  func(repo task.Repository) string { return repo.TitleTemplate },
			globalValue:     "[{{external_ref}}] {{summary}}",
			repositoryValue: "[REPO] {{summary}}",
		},
		{
			name:         "task branch",
			globalConfig: map[string]any{"tasks": map[string]any{"branch_template": "global/{{task_id}}"}},
			setRepository: func(repo *registry.Repo) {
				repo.BranchTemplate = "repo/{{task_title}}"
			},
			resolvedSource:  func(repo task.Repository) string { return repo.BranchTemplate },
			globalValue:     "global/{{task_id}}",
			repositoryValue: "repo/{{task_title}}",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := testutil.CanonicalTempDir(t)
			paths, err := state.NewPaths(
				filepath.Join(root, "config", state.AppName),
				filepath.Join(root, "data", state.AppName),
			)
			if err != nil {
				t.Fatal(err)
			}
			if err := testutil.WriteConfigYAML(paths, "config.yaml", tt.globalConfig); err != nil {
				t.Fatal(err)
			}
			store := registry.NewStore(paths)
			repo := registry.Repo{ID: "alpha", Name: "Alpha", Path: testutil.CanonicalTempDir(t), BeadsMode: registry.BeadsModeManaged, BeadsPrefix: "op"}

			source, err := store.TaskRepositorySource(repo)
			if err != nil {
				t.Fatal(err)
			}
			if got := tt.resolvedSource(source.Repository); got != tt.globalValue {
				t.Fatalf("global value = %q, want %q", got, tt.globalValue)
			}

			tt.setRepository(&repo)
			source, err = store.TaskRepositorySource(repo)
			if err != nil {
				t.Fatal(err)
			}
			if got := tt.resolvedSource(source.Repository); got != tt.repositoryValue {
				t.Fatalf("repository value = %q, want %q", got, tt.repositoryValue)
			}
		})
	}
}

func boolPtr(value bool) *bool {
	return &value
}

func newTestPaths(t *testing.T) state.Paths {
	t.Helper()
	paths, _ := newTestPathsWithDataRoot(t)
	return paths
}

func newTestPathsWithDataRoot(t *testing.T) (state.Paths, string) {
	t.Helper()

	root := testutil.CanonicalTempDir(t)
	dataRoot := filepath.Join(root, "data")
	paths, err := state.NewPaths(filepath.Join(root, "config"), dataRoot)
	if err != nil {
		t.Fatalf("new paths: %v", err)
	}
	return paths, dataRoot
}

func writeDataFile(t *testing.T, paths state.Paths, rel string, content string) {
	t.Helper()

	path, err := paths.DataPath(rel)
	if err != nil {
		t.Fatalf("data path: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir data file parent: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write data file: %v", err)
	}
}
