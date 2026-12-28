package registry_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegistryRejectsUnsupportedSourceModeCombinations(t *testing.T) {
	for name, repo := range map[string]registry.Repo{
		"unknown":               {TaskSource: "unknown"},
		"local gig":             {TaskSource: "gig", TaskMode: "local", TaskPrefix: "gg"},
		"missing gig mode":      {TaskSource: "gig", TaskPrefix: "gg"},
		"missing gig prefix":    {TaskSource: "gig", TaskMode: "managed"},
		"invalid gig prefix":    {TaskSource: "gig", TaskMode: "managed", TaskPrefix: "two words"},
		"gig with beads mode":   {TaskSource: "gig", TaskMode: "managed", TaskPrefix: "gg", BeadsMode: "local"},
		"beads with gig fields": {TaskSource: "beads", TaskMode: "managed", TaskPrefix: "gg"},
	} {
		t.Run(name, func(t *testing.T) {
			repo.ID, repo.Name, repo.Path = "repo", "repo", "/fixture/repo"
			var reg registry.Registry
			require.Error(t, reg.Add(repo))
			assert.Empty(t, reg.Repos)
		})
	}
}
