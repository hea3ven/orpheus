package preparation_test

import (
	"context"
	"io/fs"
	"testing"

	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type probeFacts struct {
	mode                     fs.FileMode
	pathErr                  error
	common, branch, baseline string
}

func (g probeFacts) VerifyRef(_ context.Context, _, ref string) error {
	if ref != g.baseline {
		return fs.ErrNotExist
	}
	return nil
}

func (g probeFacts) PathMode(string) (fs.FileMode, error)                     { return g.mode, g.pathErr }
func (probeFacts) CanonicalPath(path string) (string, error)                  { return path, nil }
func (probeFacts) WorktreeRoot(_ context.Context, dir string) (string, error) { return dir, nil }
func (g probeFacts) CommonDir(_ context.Context, dir string) (string, error) {
	if dir == "/fixture/repo" {
		return "repo.git", nil
	}
	return g.common, nil
}

func (g probeFacts) CurrentBranch(_ context.Context, dir string) (string, error) {
	if dir == "/fixture/repo" {
		return "main", nil
	}
	if g.branch == "" {
		return "", fs.ErrNotExist
	}
	return g.branch, nil
}

func TestPreparedCheckoutRequiresAnOwnedBranchOrRetainedBaseline(t *testing.T) {
	const baseline = "refs/orpheus/baselines/task/0"
	linked := probeFacts{mode: fs.ModeDir, common: "repo.git", branch: "task"}
	for _, tc := range []struct {
		name, branch string
		facts        probeFacts
		want         bool
	}{
		{"linked", "task", linked, true},
		{"other branch", "other", linked, false},
		{"foreign checkout", "task", probeFacts{mode: fs.ModeDir, common: "foreign.git", branch: "task"}, false},
		{"detached", "task", probeFacts{mode: fs.ModeDir, common: "repo.git"}, false},
		{"ordinary file", "task", probeFacts{common: "repo.git", branch: "task"}, false},
		{"missing", "task", probeFacts{pathErr: fs.ErrNotExist}, false},
		{"repo root", "main", probeFacts{pathErr: fs.ErrNotExist}, true},
		{"baseline only", "task", probeFacts{pathErr: fs.ErrNotExist, baseline: baseline}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prepared, err := preparation.HasPreparedTaskCheckout(t.Context(), tc.facts, preparation.PreparedCheckoutProbe{RepoPath: "/fixture/repo", WorktreePath: "/fixture/linked", Branch: tc.branch, BaselineRef: baseline})
			require.NoError(t, err)
			assert.Equal(t, tc.want, prepared)
		})
	}
}
