package workstate_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func rejectedWorkflowFiles() map[string]string {
	return map[string]string{
		"old records":            "version: 4\nrepo_id: repo\ntask_id: task\nruns: []\n",
		"empty file":             "",
		"null document":          "null\n",
		"previous format":        "format_version: 3\nstate: {}\n",
		"wrong format":           "format_version: 99\nstate: {}\n",
		"missing state version":  "format_version: 4\nstate: {repository_id: repo, task_id: task}\n",
		"null state version":     "format_version: 4\nstate: {version: null, repository_id: repo, task_id: task}\n",
		"stored zero version":    "format_version: 4\nstate: {version: 0, repository_id: repo, task_id: task}\n",
		"foreign task":           "format_version: 4\nstate: {version: 1, repository_id: repo, task_id: other}\n",
		"malformed YAML":         "format_version: 4\nstate: {version: 1, repository_id: repo, task_id: task}\nignored: [\n",
		"duplicate envelope key": "format_version: 4\nstate: {version: 1, repository_id: repo, task_id: task}\nignored: a\nignored: b\n",
		"trailing document":      "format_version: 4\nstate: {version: 1, repository_id: repo, task_id: task}\n---\nstate: {}\n",
	}
}

func TestDecodeDistinguishesMalformedDocumentsFromStorageConstraints(t *testing.T) {
	for name, data := range rejectedWorkflowFiles() {
		t.Run(name, func(t *testing.T) {
			got, err := workstate.Decode([]byte(data))
			switch name {
			case "stored zero version":
				require.NoError(t, err)
				assert.Zero(t, got.Version)
			case "foreign task":
				require.NoError(t, err)
				assert.Equal(t, "other", got.TaskID)
			default:
				require.Error(t, err)
			}
		})
	}
}
