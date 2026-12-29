package experiments_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/experiments"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveSelectsRandomAndExplicitVariantsAtomically(t *testing.T) {
	definitions := []experiments.Definition{
		{Name: "presentation", Env: "TEST_PRESENTATION", Variants: []string{"compact", "full"}, Control: "compact"},
		{Name: "layout", Env: "TEST_LAYOUT", Variants: []string{"rows", "columns", "grid"}},
	}

	scriptedRand := func(t *testing.T, picks ...int) (func(int) int, *[]int) {
		t.Helper()
		var seen []int
		return func(n int) int {
			seen = append(seen, n)
			idx := len(seen) - 1
			require.Less(t, idx, len(picks), "unexpected extra random draw")
			return picks[idx]
		}, &seen
	}

	for _, tc := range []struct {
		name      string
		env       map[string]string
		picks     []int
		want      map[string]string
		wantSizes []int
	}{
		{
			name:      "unset selects independently",
			picks:     []int{1, 2},
			want:      map[string]string{"presentation": "full", "layout": "grid"},
			wantSizes: []int{2, 3},
		},
		{
			name:      "unset selects first variants",
			picks:     []int{0, 0},
			want:      map[string]string{"presentation": "compact", "layout": "rows"},
			wantSizes: []int{2, 3},
		},
		{
			name:      "empty randomizes while explicit bypasses randomness",
			env:       map[string]string{"TEST_PRESENTATION": "", "TEST_LAYOUT": "rows", "UNRELATED": "not recorded"},
			picks:     []int{1},
			want:      map[string]string{"presentation": "full", "layout": "rows"},
			wantSizes: []int{2},
		},
		{
			name: "all explicit selections bypass randomness",
			env:  map[string]string{"TEST_PRESENTATION": "compact", "TEST_LAYOUT": "columns"},
			want: map[string]string{"presentation": "compact", "layout": "columns"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			intn, seen := scriptedRand(t, tc.picks...)
			selection, err := experiments.Resolve(func(key string) string { return tc.env[key] }, intn, definitions...)
			require.NoError(t, err)
			assert.Equal(t, tc.want, selection)
			assert.Equal(t, tc.wantSizes, *seen)
		})
	}

	t.Run("nil randomizer falls back to uniform selection", func(t *testing.T) {
		selection, err := experiments.Resolve(func(string) string { return "" }, nil, definitions...)
		require.NoError(t, err)
		assert.Contains(t, definitions[0].Variants, selection["presentation"])
		assert.Contains(t, definitions[1].Variants, selection["layout"])
	})

	t.Run("invalid explicit selection rejected atomically", func(t *testing.T) {
		intn, _ := scriptedRand(t, 0)
		selection, err := experiments.Resolve(func(key string) string {
			if key == "TEST_LAYOUT" {
				return " row "
			}
			return ""
		}, intn, definitions...)
		require.ErrorContains(t, err, `invalid TEST_LAYOUT=" row " for experiment layout; expected one of: rows, columns, grid`)
		assert.Nil(t, selection, "an invalid later choice must not return a partial assignment")
	})

	for _, tc := range []struct {
		name string
		defs []experiments.Definition
		want string
	}{
		{
			name: "empty variants rejected atomically",
			defs: []experiments.Definition{
				{Name: "presentation", Env: "TEST_PRESENTATION", Variants: []string{"compact", "full"}},
				{Name: "layout", Env: "TEST_LAYOUT"},
			},
			want: `invalid variants for experiment layout`,
		},
		{
			name: "empty variant entry rejected atomically",
			defs: []experiments.Definition{
				{Name: "layout", Env: "TEST_LAYOUT", Variants: []string{"rows", ""}},
			},
			want: `invalid variants for experiment layout`,
		},
		{
			name: "invalid control rejected atomically",
			defs: []experiments.Definition{
				{Name: "presentation", Env: "TEST_PRESENTATION", Variants: []string{"compact", "full"}, Control: "compact"},
				{Name: "layout", Env: "TEST_LAYOUT", Variants: []string{"rows", "columns"}, Control: "missing"},
			},
			want: `invalid control "missing" for experiment layout`,
		},
		{
			name: "duplicate name rejected atomically",
			defs: []experiments.Definition{
				{Name: "layout", Env: "TEST_LAYOUT", Variants: []string{"rows", "columns"}},
				{Name: "layout", Env: "TEST_LAYOUT_2", Variants: []string{"rows", "columns"}},
			},
			want: `duplicate experiment definition "layout"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selection, err := experiments.Resolve(func(string) string { return "" }, func(int) int { return 0 }, tc.defs...)
			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, selection, "an invalid definition must not return a partial assignment")
		})
	}

	t.Run("empty catalog", func(t *testing.T) {
		selection, err := experiments.Resolve(
			func(key string) string {
				t.Fatalf("empty catalog must not read %s", key)
				return ""
			},
			func(int) int {
				t.Fatal("empty catalog must not invoke randomizer")
				return 0
			},
		)
		require.NoError(t, err)
		assert.Nil(t, selection)
	})
}
