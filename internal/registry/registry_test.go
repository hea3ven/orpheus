package registry_test

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/registry"
)

func TestRepoEffectivePublicationPolicyAppliesCompatibilityDefaults(t *testing.T) {
	tests := []struct {
		name string
		repo registry.Repo
		want registry.PublicationPolicy
	}{
		{
			name: "legacy repo",
			repo: registry.Repo{},
			want: registry.PublicationPolicy{SummaryGuidanceStyle: registry.SummaryGuidanceStyleTyped},
		},
		{
			name: "custom guidance overrides configured style",
			repo: registry.Repo{
				SummaryGuidance:      "  Write a concise release note.  ",
				SummaryGuidanceStyle: registry.SummaryGuidanceStyleCapitalized,
				TitleTemplate:        "  [OPS] {{summary}}  ",
			},
			want: registry.PublicationPolicy{
				SummaryGuidance:      "Write a concise release note.",
				SummaryGuidanceStyle: registry.SummaryGuidanceStyleCapitalized,
				TitleTemplate:        "[OPS] {{summary}}",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.repo.EffectivePublicationPolicy(); got != test.want {
				t.Fatalf("effective policy = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestRegistryAddRejectsDuplicateIDNameAndPath(t *testing.T) {
	const basePath = "/fixture/repos/alpha"
	existing := registry.Registry{Repos: []registry.Repo{{
		ID:          "alpha",
		Name:        "Alpha",
		Path:        basePath,
		BeadsMode:   registry.BeadsModeLocal,
		BeadsPrefix: "op",
	}}}

	tests := []struct {
		name string
		repo registry.Repo
		want string
	}{
		{name: "duplicate prefix", repo: registry.Repo{ID: "beta", Name: "Beta", Path: "/fixture/beta", BeadsMode: registry.BeadsModeLocal, BeadsPrefix: "op"}, want: "duplicate task prefix \"op\""},
		{name: "name collides with prefix", repo: registry.Repo{ID: "beta", Name: "op", Path: "/fixture/beta"}, want: "repo name \"op\" collides with repo[0] task prefix"},
		{name: "prefix collides with id", repo: registry.Repo{ID: "beta", Name: "Beta", Path: "/fixture/beta", BeadsMode: registry.BeadsModeLocal, BeadsPrefix: "alpha"}, want: "repo task prefix \"alpha\" collides with repo[0] id"},
		{
			name: "id",
			repo: registry.Repo{ID: "alpha", Name: "Other", Path: "/fixture/repos/other"},
			want: "duplicate repo id \"alpha\"",
		},
		{
			name: "name",
			repo: registry.Repo{ID: "other", Name: "Alpha", Path: "/fixture/repos/other"},
			want: "duplicate repo name \"Alpha\"",
		},
		{
			name: "path",
			repo: registry.Repo{ID: "other", Name: "Other", Path: filepath.Join(basePath, "..", "alpha")},
			want: "duplicate repo path",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := existing
			err := reg.Add(tt.repo)
			if err == nil {
				t.Fatal("add duplicate repo succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
			assertRepos(t, reg.Repos, existing.Repos)
		})
	}
}

func TestRegistryAddValidatesBeadsModeAndPrefixTogether(t *testing.T) {
	tests := []struct {
		name string
		repo registry.Repo
		want string
	}{
		{
			name: "local mode requires prefix",
			repo: registry.Repo{ID: "alpha", Name: "alpha", Path: "/fixture/repos/alpha", BeadsMode: registry.BeadsModeLocal},
			want: "repo beads_prefix is required",
		},
		{
			name: "prefix requires mode",
			repo: registry.Repo{ID: "alpha", Name: "alpha", Path: "/fixture/repos/alpha", BeadsPrefix: "op"},
			want: "repo beads_mode is required",
		},
		{
			name: "invalid mode",
			repo: registry.Repo{ID: "alpha", Name: "alpha", Path: "/fixture/repos/alpha", BeadsMode: "nearby", BeadsPrefix: "op"},
			want: "repo beads_mode \"nearby\" is invalid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := registry.Registry{}
			err := reg.Add(tt.repo)
			if err == nil {
				t.Fatal("add invalid repo succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestNewRepoFromRootDerivesIdentity(t *testing.T) {
	const root = "/fixture/repos/my-repo"
	got, err := registry.NewRepoFromRoot(root)
	if err != nil {
		t.Fatalf("new repo from root: %v", err)
	}
	if got.ID != "my-repo" || got.Name != "my-repo" || got.Path != root {
		t.Fatalf("repo = %#v, want id/name my-repo path %q", got, root)
	}
}

func TestNewRepoFromRootRejectsInvalidRoot(t *testing.T) {
	for _, input := range []string{"", "   ", "relative/repo", "/"} {
		t.Run(input, func(t *testing.T) {
			if _, err := registry.NewRepoFromRoot(input); err == nil {
				t.Fatal("new repo from invalid root succeeded, want error")
			}
		})
	}
}

func TestRegistryResolveByIDNameAndBeadsPrefix(t *testing.T) {
	alpha := registry.Repo{
		ID:          "alpha-id",
		Name:        "Alpha Repo",
		Path:        "/fixture/repos/alpha",
		BeadsMode:   registry.BeadsModeLocal,
		BeadsPrefix: "alpha-prefix",
	}
	beta := registry.Repo{
		ID:          "beta-id",
		Name:        "Beta Repo",
		Path:        "/fixture/repos/beta",
		BeadsMode:   registry.BeadsModeManaged,
		BeadsPrefix: "beta-prefix",
	}
	reg := registry.Registry{Repos: []registry.Repo{alpha, beta}}

	tests := []struct {
		name      string
		token     string
		want      registry.Repo
		wantError bool
	}{
		{name: "unknown", token: "missing", wantError: true},
		{name: "id", token: " alpha-id ", want: alpha},
		{name: "display name", token: "Beta Repo", want: beta},
		{name: "beads prefix", token: "alpha-prefix", want: alpha},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := reg.Resolve(tt.token)
			if tt.wantError {
				if err == nil || !strings.Contains(err.Error(), "repo \"missing\" is not registered") || !strings.Contains(err.Error(), "orpheus repo list") {
					t.Fatalf("resolve error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve %q: %v", tt.token, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("resolve %q = %#v, want %#v", tt.token, got, tt.want)
			}
		})
	}
}

func assertRepos(t *testing.T, got []registry.Repo, want []registry.Repo) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("repo count = %d, want %d: %#v", len(got), len(want), got)
	}
	for i := range got {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("repo[%d] = %#v, want %#v", i, got[i], want[i])
		}
	}
}
