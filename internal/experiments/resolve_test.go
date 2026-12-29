package experiments_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/experiments"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveCapturesNamedDefaultsAndExplicitSelectionsAtomically(t *testing.T) {
	definitions := []experiments.Definition{
		{Name: "presentation", Env: "TEST_PRESENTATION", Variants: []string{"compact", "full"}, Default: "full", Control: "compact"},
		{Name: "layout", Env: "TEST_LAYOUT", Variants: []string{"rows", "columns"}, Default: "columns"},
	}
	for _, tc := range []struct {
		name string
		env  map[string]string
		want map[string]string
	}{
		{"unset", nil, map[string]string{"presentation": "full", "layout": "columns"}},
		{"empty and explicit", map[string]string{"TEST_PRESENTATION": "", "TEST_LAYOUT": "rows", "UNRELATED": "not recorded"}, map[string]string{"presentation": "full", "layout": "rows"}},
		{"explicit defaults and alternatives", map[string]string{"TEST_PRESENTATION": "compact", "TEST_LAYOUT": "columns"}, map[string]string{"presentation": "compact", "layout": "columns"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selection, err := experiments.Resolve(func(key string) string { return tc.env[key] }, definitions...)
			require.NoError(t, err)
			assert.Equal(t, tc.want, selection)
		})
	}

	selection, err := experiments.Resolve(func(key string) string {
		if key == "TEST_LAYOUT" {
			return " row "
		}
		return "compact"
	}, definitions...)
	require.ErrorContains(t, err, `invalid TEST_LAYOUT=" row " for experiment layout; expected one of: rows, columns`)
	assert.Nil(t, selection, "an invalid later choice must not return a partial assignment")

	t.Run("invalid control rejected atomically", func(t *testing.T) {
		bad := []experiments.Definition{
			{Name: "presentation", Env: "TEST_PRESENTATION", Variants: []string{"compact", "full"}, Default: "full", Control: "compact"},
			{Name: "layout", Env: "TEST_LAYOUT", Variants: []string{"rows", "columns"}, Default: "columns", Control: "missing"},
		}
		selection, err := experiments.Resolve(func(string) string { return "" }, bad...)
		require.ErrorContains(t, err, `invalid control "missing" for experiment layout`)
		assert.Nil(t, selection, "an invalid later control must not return a partial assignment")
	})

	t.Run("empty catalog", func(t *testing.T) {
		selection, err := experiments.Resolve(func(key string) string {
			t.Fatalf("empty catalog must not read %s", key)
			return ""
		})
		require.NoError(t, err)
		assert.Nil(t, selection)
	})
}
