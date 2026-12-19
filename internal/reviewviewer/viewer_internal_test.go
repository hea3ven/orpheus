package reviewviewer

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/hea3ven/orpheus/internal/testutil"
)

func TestRunHunkBackedManualCommandCanceledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	exitCode, notes, err := runViewer(ctx, Options{
		Workdir: testutil.CanonicalTempDir(t),
		Stderr:  io.Discard,
	}, "sh", []string{"-c", "true"}, nil, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("runViewer error = %v, want context canceled", err)
	}
	if exitCode != nil {
		t.Fatalf("exit code = %v, want nil", *exitCode)
	}
	if notes != nil {
		t.Fatalf("notes = %#v, want nil", notes)
	}
}
