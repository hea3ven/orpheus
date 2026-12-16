package gig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/NeerajG03/gig"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/tasksource"
)

func (b Backend) mutations() tasksource.Mutations {
	return tasksource.Mutations{Logger: b.logger, Component: "gig", RepoID: b.repoID}
}

func (b Backend) Create(ctx context.Context, opts task.CreateOptions) (task.Task, error) {
	opts, err := task.NormalizeCreateOptions(opts)
	if err != nil {
		return task.Task{}, err
	}
	parentID := opts.ParentID
	if opts.CrossRepositoryParent {
		parentID = ""
	}
	var created task.Task
	err = b.withStore(ctx, func(store *sdk.Store) error {
		if err := validateParent(ctx, store, "", parentID); err != nil {
			return err
		}
		for _, id := range task.LocalBlockingIDs(opts.BlockingIDs, opts.CrossRepositoryBlockingIDs) {
			if _, err := readTask(ctx, store, id); err != nil {
				return err
			}
		}
		metadata, err := creationMetadata(opts)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		native, err := store.Create(sdk.CreateParams{Title: opts.Title, Description: opts.Description,
			Type: sdk.TaskType(opts.IssueType), Priority: sdk.Priority(*opts.Priority), ParentID: parentID,
			Metadata: metadata, CreatedBy: "orpheus"})
		if err != nil {
			return err
		}
		created = task.Task{ID: native.ID}
		item := task.Task{ID: native.ID, IssueType: opts.IssueType, Status: task.Status(native.Status)}
		b.mutations().Created(ctx, item, opts.ParentID, opts.CrossRepositoryBlockingIDs)
		for _, id := range task.LocalBlockingIDs(opts.BlockingIDs, opts.CrossRepositoryBlockingIDs) {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := store.AddDependency(native.ID, id, sdk.Blocks); err != nil {
				return err
			}
			b.mutations().Dependency(ctx, item, id, true)
		}
		return nil
	})
	if err == nil {
		var detail task.Task
		detail, err = b.Get(ctx, created.ID)
		if err == nil {
			return detail, nil
		}
	}
	if created.ID != "" {
		return created, fmt.Errorf("gig task %s was created but setup or readback failed; inspect it and repair dependencies with task edit, do not repeat task create: %w", created.ID, err)
	}
	return task.Task{}, err
}

func creationMetadata(opts task.CreateOptions) (string, error) {
	item := task.Task{Title: opts.Title, Description: opts.Description,
		Design: opts.Design, AcceptanceCriteria: opts.AcceptanceCriteria, ExternalRef: opts.ExternalRef}
	var err error
	item.Metadata, err = task.EditCrossRepositoryBlocks(nil, opts.CrossRepositoryBlockingIDs, nil)
	if err != nil {
		return "", err
	}
	if opts.CrossRepositoryParent {
		item.Metadata[task.MetadataCrossRepositoryParent] = opts.ParentID
	}
	return encodeMetadata(storedTask{item: item, metadata: make(map[string]json.RawMessage)})
}

func (b Backend) Update(ctx context.Context, opts task.UpdateOptions) (task.Task, error) {
	opts, err := task.NormalizeUpdateOptions(opts)
	if err != nil {
		return task.Task{}, err
	}
	err = b.mutate(ctx, opts.ID, func(store *sdk.Store, stored *storedTask) error {
		if stored.item.Status.Terminal() {
			return conflict(opts.ID, "task is closed")
		}
		if opts.ParentID != nil && !opts.CrossRepositoryParent {
			if err := validateParent(ctx, store, opts.ID, *opts.ParentID); err != nil {
				return err
			}
		}
		before, requested := stored.item, opts
		opts, err = prepareCrossRepositoryUpdate(stored, opts)
		if err != nil {
			return err
		}
		if err := preflightDependencies(ctx, store, opts); err != nil {
			return err
		}
		for _, field := range []struct {
			value  *string
			target *string
		}{{opts.Design, &stored.item.Design}, {opts.AcceptanceCriteria, &stored.item.AcceptanceCriteria}, {opts.ExternalRef, &stored.item.ExternalRef}} {
			if field.value != nil {
				*field.target = *field.value
			}
		}
		parentID := prepareParentUpdate(stored, opts)
		metadata, err := encodeMetadata(*stored)
		if err != nil {
			return err
		}

		params := sdk.UpdateParams{
			Title: opts.Title, Description: opts.Description, Priority: (*sdk.Priority)(opts.Priority),
			Metadata: &metadata, ParentID: parentID,
		}
		if parentID != nil && *parentID == "" {
			params.ParentID, params.Orphan = nil, true
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := store.Update(opts.ID, params, "orpheus"); err != nil {
			return err
		}
		b.mutations().Content(ctx, before, requested)
		b.mutations().Parent(ctx, before, requested.ParentID)
		b.mutations().CrossRepositoryDependencies(ctx, before, requested)
		if err := updateDependencies(ctx, store, opts); err != nil {
			return fmt.Errorf("gig task %s: %w", opts.ID, task.PartialUpdateError{Cause: err})
		}
		return nil
	})
	if err != nil {
		return task.Task{}, err
	}
	return b.Get(ctx, opts.ID)
}

func prepareParentUpdate(stored *storedTask, opts task.UpdateOptions) *string {
	if opts.ParentID == nil {
		return nil
	}
	stored.item.Metadata[task.MetadataCrossRepositoryParent] = ""
	if !opts.CrossRepositoryParent {
		return opts.ParentID
	}
	stored.item.Metadata[task.MetadataCrossRepositoryParent] = *opts.ParentID
	empty := ""
	return &empty
}

// prepareCrossRepositoryUpdate edits source metadata and leaves only native
// relationships in the options passed to the SDK.
func prepareCrossRepositoryUpdate(stored *storedTask, opts task.UpdateOptions) (task.UpdateOptions, error) {
	ids, err := task.CrossRepositoryBlocks(stored.item.Metadata)
	if err != nil {
		return task.UpdateOptions{}, err
	}
	stored.item.Metadata, err = task.EditCrossRepositoryBlocks(stored.item.Metadata, opts.CrossRepositoryBlockingIDs, opts.RemoveBlockingIDs)
	if err != nil {
		return task.UpdateOptions{}, err
	}
	opts.AddBlockingIDs = task.LocalBlockingIDs(opts.AddBlockingIDs, opts.CrossRepositoryBlockingIDs)
	opts.RemoveBlockingIDs = task.LocalBlockingIDs(opts.RemoveBlockingIDs, ids)
	return opts, nil
}

func (b Backend) mutate(ctx context.Context, id string, change func(*sdk.Store, *storedTask) error) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("gig task id is required")
	}
	return b.withStore(ctx, func(store *sdk.Store) error {
		stored, err := readTask(ctx, store, id)
		if err != nil {
			return err
		}
		// Gig emits synchronous post-commit events, including automatic parent
		// activation and unblocking, even if a later step of the call fails.
		item := stored.item
		mutations := b.mutations()
		statusChanged := func(event sdk.Event) {
			before := task.Task{ID: event.TaskID, Status: task.Status(event.OldValue)}
			if before.ID == item.ID {
				before.IssueType = item.IssueType
			}
			mutations.Status(ctx, before, task.Status(event.NewValue))
		}
		store.On(sdk.EventStatusChanged, statusChanged)
		store.On(sdk.EventClosed, statusChanged)
		store.On(sdk.EventDependencyAdded, func(event sdk.Event) {
			mutations.Dependency(ctx, item, event.NewValue, true)
		})
		store.On(sdk.EventDependencyRemoved, func(event sdk.Event) {
			mutations.Dependency(ctx, item, event.OldValue, false)
		})
		return change(store, &stored)
	})
}

func saveMetadata(ctx context.Context, store *sdk.Store, stored storedTask) error {
	metadata, err := encodeMetadata(stored)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = store.Update(stored.item.ID, sdk.UpdateParams{Metadata: &metadata}, "orpheus")
	return err
}

func conflict(id, reason string) error { return task.MutationConflictError{TaskID: id, Reason: reason} }

// Shared creation/edit services own full graph validation. These checks protect
// direct adapter calls without reproducing their traversal policy.
func validateParent(ctx context.Context, store *sdk.Store, id, parent string) error {
	if parent == "" {
		return nil
	}
	if parent == id {
		return conflict(id, "item cannot parent itself")
	}
	stored, err := readTask(ctx, store, parent)
	if err != nil {
		return err
	}
	if stored.item.IssueType != task.IssueTypeEpic || stored.item.Status.Terminal() {
		return conflict(id, "parent must be an unclosed epic")
	}
	return nil
}

func preflightDependencies(ctx context.Context, store *sdk.Store, opts task.UpdateOptions) error {
	for _, id := range opts.AddBlockingIDs {
		if _, err := readTask(ctx, store, id); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	edges, err := store.ListDependencies(opts.ID)
	if err != nil {
		return err
	}
	for _, ids := range [][]string{opts.AddBlockingIDs, opts.RemoveBlockingIDs} {
		for _, id := range ids {
			for _, edge := range edges {
				if edge.ToID == id && edge.Type != sdk.Blocks {
					return conflict(opts.ID, fmt.Sprintf("relationship to %s is not blocking", id))
				}
			}
		}
	}
	return nil
}

func updateDependencies(ctx context.Context, store *sdk.Store, opts task.UpdateOptions) error {
	for _, id := range opts.AddBlockingIDs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := store.AddDependency(opts.ID, id, sdk.Blocks); err != nil {
			return err
		}
	}
	for _, id := range opts.RemoveBlockingIDs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := store.RemoveDependency(opts.ID, id); err != nil {
			return err
		}
	}
	return nil
}
