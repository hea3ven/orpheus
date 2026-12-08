package agent_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/stretchr/testify/assert"
)

func TestRenderActiveContextKeepsLockedPublicationReadOnly(t *testing.T) {
	ctx := agent.ActiveContext{
		Repository:             agent.ContextRepository{Name: "O'Brien $(do-not-expand)"},
		Task:                   agent.ContextTask{ID: "op-1"},
		PublicationInitialized: true,
		PublicationLocked:      true,
	}

	output := agent.RenderActiveContext(ctx)

	assert.Contains(t, output, "initialized and locked (read-only)")
	assert.Contains(t, output, "Do not supply publication fields; they are locked.")
	assert.Contains(t, output, "orpheus task show workflow op-1 --json")
	assert.Contains(t, output, `orpheus repo config get 'O'\''Brien $(do-not-expand)' summary-guidance --json`)
	assert.Contains(t, output, "do not ask the human operator")
	assert.NotContains(t, output, "The first handoff also requires")
}
