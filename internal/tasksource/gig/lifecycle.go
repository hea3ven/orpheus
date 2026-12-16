package gig

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	sdk "github.com/NeerajG03/gig"
	"github.com/hea3ven/orpheus/internal/task"
)

func (b Backend) MarkInProgress(ctx context.Context, id, branch, worktree string) error {
	branch, worktree = strings.TrimSpace(branch), strings.TrimSpace(worktree)
	if branch == "" || worktree == "" {
		return errors.New("branch and worktree are required")
	}
	return b.mutate(ctx, id, func(store *sdk.Store, stored *storedTask) error {
		item := &stored.item
		metadata := item.OrpheusMetadata()
		switch item.Status {
		case task.StatusInProgress:
			if !metadata.HasBranch || !metadata.HasWorktree || strings.TrimSpace(metadata.Branch) != branch || strings.TrimSpace(metadata.Worktree) == "" {
				return conflict(id, "in-progress task metadata does not match deterministic branch/worktree")
			}
			if strings.TrimSpace(metadata.Worktree) == worktree {
				return nil
			}
			item.Metadata[task.MetadataWorktree] = worktree
			if err := saveMetadata(ctx, store, *stored); err != nil {
				return err
			}
			b.mutations().Dispatch(ctx, *item, metadata, branch, worktree)
			return nil
		case task.StatusOpen:
			if strings.TrimSpace(metadata.PRURL) != "" {
				return conflict(id, "PR URL is already set")
			}
			item.Metadata[task.MetadataBranch], item.Metadata[task.MetadataWorktree] = branch, worktree
			return b.start(ctx, store, stored, metadata)
		default:
			return conflict(id, "status is not eligible for dispatch")
		}
	})
}

func (b Backend) StartEpic(ctx context.Context, id string) error {
	return b.mutate(ctx, id, func(store *sdk.Store, stored *storedTask) error {
		item := &stored.item
		if item.IssueType != task.IssueTypeEpic {
			return conflict(id, "item is not an epic")
		}
		switch item.Status {
		case task.StatusInProgress:
			return nil
		case task.StatusOpen:
			return b.start(ctx, store, stored, item.OrpheusMetadata())
		default:
			return conflict(id, "status is not eligible to start")
		}
	})
}

// Persist execution pointers before the status transition. A failed transition
// leaves an open task that a matching dispatch can safely retry.
func (b Backend) start(ctx context.Context, store *sdk.Store, stored *storedTask, previous task.OrpheusMetadata) error {
	if stored.item.StartedAt == nil {
		now := time.Now().UTC()
		stored.item.StartedAt = &now
	}
	if err := saveMetadata(ctx, store, *stored); err != nil {
		return err
	}
	metadata := stored.item.OrpheusMetadata()
	b.mutations().Dispatch(ctx, stored.item, previous, metadata.Branch, metadata.Worktree)
	if err := ctx.Err(); err != nil {
		return err
	}
	return store.UpdateStatus(stored.item.ID, sdk.StatusInProgress, "orpheus")
}

func (b Backend) SetPRURL(ctx context.Context, id, prURL string) error {
	prURL = strings.TrimSpace(prURL)
	if prURL == "" {
		return errors.New("PR URL is required")
	}
	return b.mutate(ctx, id, func(store *sdk.Store, stored *storedTask) error {
		previous := stored.item.Metadata[task.MetadataPRURL]
		stored.item.Metadata[task.MetadataPRURL] = prURL
		if err := saveMetadata(ctx, store, *stored); err != nil {
			return err
		}
		if previous != prURL {
			b.mutations().PullRequest(ctx, stored.item)
		}
		return nil
	})
}

func (b Backend) Close(ctx context.Context, id string) error {
	return b.mutate(ctx, id, func(store *sdk.Store, stored *storedTask) error {
		item := &stored.item
		if item.Status == task.StatusClosed {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if item.Status == task.StatusCancelled {
			return conflict(id, "task is cancelled")
		}
		if err := store.CloseTask(item.ID, "", "orpheus"); err != nil {
			return fmt.Errorf("close gig task %s failed; closure may already be committed, inspect task and dependents before retrying: %w", item.ID, err)
		}
		return nil
	})
}

// Cancel retires an ordinary task without cascading to other items.
func (b Backend) Cancel(ctx context.Context, id, reason string) error {
	return b.mutate(ctx, id, func(store *sdk.Store, stored *storedTask) error {
		item := stored.item
		if item.Status == task.StatusCancelled {
			return nil
		}
		if item.IssueType != task.IssueTypeTask || item.Status == task.StatusClosed {
			return conflict(id, "item is not an active task")
		}
		children, err := store.Children(id)
		if err != nil {
			return err
		}
		if len(children) != 0 {
			return conflict(id, "cancellation would cascade to child items")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := store.CancelTask(item.ID, reason, "orpheus"); err != nil {
			return fmt.Errorf("cancel gig task %s failed; inspect task before retrying: %w", item.ID, err)
		}
		return nil
	})
}

var (
	_ task.ReadBackend      = Backend{}
	_ task.FilteredLister   = Backend{}
	_ task.CreateMutator    = Backend{}
	_ task.UpdateMutator    = Backend{}
	_ task.DispatchBackend  = Backend{}
	_ task.EpicStartMutator = Backend{}
	_ task.SyncBackend      = Backend{}
)
