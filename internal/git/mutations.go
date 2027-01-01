package git

import (
	"context"
	"log/slog"
	"strings"
)

// Never pass command arguments, output or errors to logMutation.
func logMutation(ctx context.Context, dir, operation, message string, details ...slog.Attr) {
	logger := loggerFromContext(ctx)
	if logger == nil {
		return
	}
	attrs := []slog.Attr{slog.String("component", "git"), slog.String("operation", operation), slog.String("cwd", dir)}
	logger.LogAttrs(ctx, slog.LevelInfo, message, append(attrs, details...)...)
}

// commitAttr omits missing readbacks and anything other than a full object ID.
func commitAttr(commit string) slog.Attr {
	if !ValidObjectID(commit) {
		return slog.Attr{}
	}
	return slog.String("commit", commit)
}

func logCommit(ctx context.Context, dir, kind, branch, commit string) {
	logMutation(ctx, dir, "commit", "commit created", slog.String("kind", kind), slog.String("branch", branch), commitAttr(commit))
}

func logPush(ctx context.Context, dir, branch, commit string) {
	logMutation(ctx, dir, "push", "branch pushed", slog.String("remote", "origin"), slog.String("branch", branch), commitAttr(commit))
}

func logCheckout(ctx context.Context, dir, branch string, created bool) {
	logMutation(ctx, dir, "checkout", "branch checked out", slog.String("branch", branch), slog.Bool("created", created))
}

func logReset(ctx context.Context, dir, mode, commit string) {
	logMutation(ctx, dir, "reset", "checkout reset", slog.String("mode", mode), commitAttr(commit))
}

// Use stable messages when the exit code alone cannot distinguish a
// mutation from a no-op or a failure before the change.
func (c Commands) runWithStableMessages(ctx context.Context, dir, operation string, args ...string) (commandResult, error) {
	return c.runCommandResult(ctx, loggerFromContext(ctx), operation, gitCommand{
		directory: dir, args: args, environment: map[string]string{"LANGUAGE": "C"},
	})
}

func (c Commands) runClean(ctx context.Context, dir, operation string, options ...string) (string, error) {
	args := append([]string{"clean", "-fd"}, options...)
	result, err := c.runWithStableMessages(ctx, dir, operation, args...)
	output := combineCommandOutput(result)
	// An empty clean or a skipped nested repository removes nothing. Never
	// include the names of removed files in diagnostics.
	for line := range strings.Lines(output) {
		if strings.HasPrefix(line, "Removing ") {
			logMutation(ctx, dir, "clean_untracked", "untracked paths removed")
			break
		}
	}
	return output, err
}
