//go:build workflow

package cli_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// These independent DTOs describe the JSON protocol asserted by command workflows.
type taskViewJSONDetail struct {
	Kind    string   `json:"kind"`
	URL     string   `json:"url,omitempty"`
	ID      string   `json:"id,omitempty"`
	IDs     []string `json:"ids,omitempty"`
	Attempt int      `json:"attempt,omitempty"`
	State   string   `json:"state,omitempty"`
	Step    string   `json:"step,omitempty"`
	Count   int      `json:"count,omitempty"`
}

type taskViewJSONEpicProgress struct {
	Completed  int  `json:"completed"`
	Incomplete bool `json:"incomplete"`
	Cancelled  int  `json:"cancelled"`
	Total      int  `json:"total"`
}

type taskViewJSONTaskEntry struct {
	RepositoryName string                    `json:"repository_name"`
	ID             string                    `json:"id"`
	Title          string                    `json:"title"`
	IssueType      string                    `json:"issue_type"`
	Priority       int                       `json:"priority"`
	Status         string                    `json:"status"`
	Detail         taskViewJSONDetail        `json:"detail"`
	EpicProgress   *taskViewJSONEpicProgress `json:"epic_progress,omitempty"`
	CreatedAt      *time.Time                `json:"created_at"`
	UpdatedAt      *time.Time                `json:"updated_at"`
	Relationships  struct {
		Parent *string `json:"parent"`
	} `json:"relationships"`
}

func decodeTaskViewJSONByID(t *testing.T, raw string) map[string]taskViewJSONTaskEntry {
	t.Helper()
	var entries []taskViewJSONTaskEntry
	require.NoError(t, json.Unmarshal([]byte(raw), &entries))
	byID := make(map[string]taskViewJSONTaskEntry, len(entries))
	for _, entry := range entries {
		_, duplicate := byID[entry.ID]
		require.False(t, duplicate, "duplicate JSON entry for %s", entry.ID)
		byID[entry.ID] = entry
	}
	return byID
}
