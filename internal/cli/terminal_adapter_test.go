//go:build adapter

//nolint:testpackage // Exercises private terminal detection against host character devices.
package cli

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractTerminalDetectionRejectsNonTTYCharacterDevice(t *testing.T) {
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, devNull.Close())
	})

	require.False(t, readerIsTerminal(devNull))
	require.False(t, writerIsTerminal(devNull))
}
