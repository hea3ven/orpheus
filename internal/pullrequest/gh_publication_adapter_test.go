//go:build adapter

package pullrequest_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/testguard"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractGHProviderPublicationTranslatesIdentityAndBody(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	binary, argsLog, bodyLog := filepath.Join(root, "gh"), filepath.Join(root, "args"), filepath.Join(root, "body")
	// Each argument has its own line; the multiline body must travel on stdin.
	script := "#!/bin/sh\n[ \"$GH_SCOPE\" = isolated ] || exit 17\npwd > " + shellQuote(argsLog) + "\nprintf '%s\\n' \"$@\" >> " + shellQuote(argsLog) + "\ncase \"$2\" in\nlist) printf '[{\"url\":\"https://github.test/org/repo/pull/7\"}]';;\ncreate|edit) cat > " + shellQuote(bodyLog) + "; printf 'Created\\nhttps://github.test/org/repo/pull/8\\n';;\n*) exit 66;;\nesac\n"
	require.NoError(t, testguard.WriteExecutable(binary, []byte(script)))
	provider := pullrequest.GHProvider{Binary: binary, Environment: map[string]string{"GH_SCOPE": "isolated"}}

	found, ok, err := provider.FindByBranch(context.Background(), pullrequest.FindByBranchRequest{RepositoryPath: root, HeadBranch: "feature/task", BaseBranch: "release"})

	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "https://github.test/org/repo/pull/7", found.URL)
	logged, err := os.ReadFile(argsLog)
	require.NoError(t, err)
	assert.Equal(t, root+"\npr\nlist\n--state\nall\n--head\nfeature/task\n--json\nurl\n--limit\n2\n", string(logged))
	body := "## Details\n\nLiteral `code` and $HOME.\n"
	var created pullrequest.PullRequest
	for _, draft := range []bool{false, true} {
		created, err = provider.Create(context.Background(), pullrequest.CreateRequest{Draft: draft, RepositoryPath: root, HeadBranch: "feature/task", BaseBranch: "release", Title: "Keep title intact", Body: body})
		require.NoError(t, err)
		assert.Equal(t, "https://github.test/org/repo/pull/8", created.URL)
		logged, err = os.ReadFile(argsLog)
		require.NoError(t, err)
		want := root + "\npr\ncreate\n--base\nrelease\n--head\nfeature/task\n--title\nKeep title intact\n--body-file\n-\n"
		if draft {
			want += "--draft\n"
		}
		assert.Equal(t, want, string(logged))
		stdin, err := os.ReadFile(bodyLog)
		require.NoError(t, err)
		assert.Equal(t, body, string(stdin))
	}
	require.NoError(t, provider.Update(context.Background(), pullrequest.UpdateRequest{RepositoryPath: root, URL: created.URL, Title: "Updated title", Body: body}))
	logged, err = os.ReadFile(argsLog)
	require.NoError(t, err)
	assert.Equal(t, root+"\npr\nedit\nhttps://github.test/org/repo/pull/8\n--title\nUpdated title\n--body-file\n-\n", string(logged))
	stdin, err := os.ReadFile(bodyLog)
	require.NoError(t, err)
	assert.Equal(t, body, string(stdin))

}

func TestIntegrationAdapterContractGHProviderPublicationOutputAndFailures(t *testing.T) {
	for _, tc := range []struct {
		name, output, wantError string
		exit                    int
		create                  bool
	}{
		{name: "no existing PR", output: "[]"},
		{name: "ambiguous matching PRs", output: `[{"url":"https://github.test/pull/1"},{"url":"https://github.test/pull/2"}]`, wantError: "multiple PRs"},
		{name: "malformed list", output: "{", wantError: "not JSON"},
		{name: "missing listed URL", output: "[{}]", wantError: "valid PR URL"},
		{name: "malformed listed URL", output: `[{"url":"not-a-url"}]`, wantError: "valid PR URL"},
		{name: "lookup authentication", output: "gh auth login required", exit: 1, wantError: "gh authentication failed or is missing"},
		{name: "lookup repository unavailable", output: "Could not resolve to a Repository with the name 'org/alpha'", exit: 1, wantError: "could not be resolved by gh"},
		{name: "create authentication", create: true, output: "gh auth login required", exit: 1, wantError: "gh authentication failed or is missing"},
		{name: "create missing URL", create: true, output: "created", wantError: "valid PR URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installFakeGH(t, tc.output, tc.exit)
			root := testutil.CanonicalTempDir(t)
			var err error
			if tc.create {
				_, err = (pullrequest.GHProvider{}).Create(context.Background(), pullrequest.CreateRequest{RepositoryPath: root, HeadBranch: "feature", BaseBranch: "main", Title: "Title", Body: "Body"})
			} else {
				_, found, findErr := (pullrequest.GHProvider{}).FindByBranch(context.Background(), pullrequest.FindByBranchRequest{RepositoryPath: root, HeadBranch: "feature", BaseBranch: "main"})
				err = findErr
				assert.False(t, found)
			}
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantError)
			}
		})
	}
}

func TestIntegrationAdapterContractGHProviderStatusClassifiesRepositoryAndAuthenticationFailures(t *testing.T) {
	for _, tc := range []struct{ output, want string }{
		{"gh auth login required", "gh authentication failed or is missing"},
		{"Could not resolve to a Repository with the name 'org/alpha'", "could not be resolved by gh"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			log := installFakeGH(t, tc.output, 1)
			_, err := (pullrequest.GHProvider{}).StatusByURL(context.Background(), pullrequest.StatusByURLRequest{URL: "https://github.test/org/alpha/pull/42"})
			require.ErrorContains(t, err, "poll GitHub PR https://github.test/org/alpha/pull/42")
			require.ErrorContains(t, err, tc.want)
			logged, err := os.ReadFile(log)
			require.NoError(t, err)
			assert.Equal(t, "pr view https://github.test/org/alpha/pull/42 --json url,state,mergedAt,headRefName,baseRefName,headRefOid,title,body,isCrossRepository", strings.TrimSpace(string(logged)))
		})
	}
}

func TestIntegrationAdapterContractGHProviderResolvesBinaryFromScopedEnvironmentPath(t *testing.T) {
	installFakeGH(t, `[{"url":"https://github.test/org/process-path/pull/1"}]`, 0)
	t.Setenv("ORPHEUS_HOST_LEAK", "leaked")

	binDir := testutil.CanonicalTempDir(t)
	scopedBinary := filepath.Join(binDir, "gh")
	script := "#!/bin/sh\n[ \"$GH_SCOPE\" = scoped ] || exit 19\n[ -z \"${ORPHEUS_HOST_LEAK+x}\" ] || exit 20\nprintf '[{\"url\":\"https://github.test/org/scoped/pull/9\"}]'\n"
	require.NoError(t, testguard.WriteExecutable(scopedBinary, []byte(script)))

	repoRoot := testutil.CanonicalTempDir(t)
	found, ok, err := (pullrequest.GHProvider{
		Environment: map[string]string{"PATH": binDir, "GH_SCOPE": "scoped"},
	}).FindByBranch(context.Background(), pullrequest.FindByBranchRequest{
		RepositoryPath: repoRoot, HeadBranch: "feature/task", BaseBranch: "main",
	})
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "https://github.test/org/scoped/pull/9", found.URL)

	customBinary := filepath.Join(binDir, "custom-gh")
	require.NoError(t, testguard.WriteExecutable(customBinary, []byte(script)))
	found, ok, err = (pullrequest.GHProvider{
		Binary:      "custom-gh",
		Environment: map[string]string{"PATH": binDir, "GH_SCOPE": "scoped"},
	}).FindByBranch(context.Background(), pullrequest.FindByBranchRequest{
		RepositoryPath: repoRoot, HeadBranch: "feature/task", BaseBranch: "main",
	})
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "https://github.test/org/scoped/pull/9", found.URL)

	emptyDir := testutil.CanonicalTempDir(t)
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{name: "scoped PATH miss", env: map[string]string{"PATH": emptyDir}},
		{name: "absent PATH", env: map[string]string{}},
		{name: "empty PATH", env: map[string]string{"PATH": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok, err = (pullrequest.GHProvider{
				Environment: tc.env,
			}).FindByBranch(context.Background(), pullrequest.FindByBranchRequest{
				RepositoryPath: repoRoot, HeadBranch: "feature/task", BaseBranch: "main",
			})
			assert.False(t, ok)
			require.ErrorIs(t, err, exec.ErrNotFound)
			assert.ErrorContains(t, err, "gh CLI executable not found")
		})
	}
}
