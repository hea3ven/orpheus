//go:build integration

package cli_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowProgressPublicationContextDisclosesMaterialDifferencesAndStopsOnWriteFailure(t *testing.T) {
	for _, tc := range []struct {
		name           string
		amendSameTree  bool
		wantDisclosure string
	}{
		{
			name:           "added operator commits with changed tree",
			amendSameTree:  false,
			wantDisclosure: "additional commits after review; changes not reviewed",
		},
		{
			name:           "amended operator commit with unchanged tree",
			amendSameTree:  true,
			wantDisclosure: "amended or rewritten history; tree unchanged, not separately reviewed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout, pr := f.withCapturedPRInput("--pr-draft=true")
			script := f.withReviewCommands()
			failingCheck := script.check("lint", checkResult{code: 1})
			f.configureReviewPipeline("standard", []review.Step{
				{Kind: review.KindCheck, Name: "lint", Command: failingCheck},
			})

			// Interrupt right before packaging so review passes with a waiver and the operator can modify input/destination.
			interrupted := errors.New("stop before packaging")
			f.rejectWorkWrite(id, interrupted, func(w *work.Workflow) bool {
				p, ok := w.LastPhase().(*work.PublicationPhase)
				return ok && p.Operation != nil
			})
			_, _, err := f.runError("w\nAccepted pre-existing lint failure\n", "task", "run", id)
			require.ErrorIs(t, err, interrupted)
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

			reviewed := checkout.head
			initialDest := checkout.initial
			if tc.amendSameTree {
				parent := checkout.commits[reviewed].parent
				require.NoError(t, checkout.resetTo(checkout.branch, parent))
				checkout.write("filters.conf", "alpha\n")
			} else {
				checkout.write("operator.txt", "unreviewed change\n")
			}
			actual := f.commitOperatorChanges(checkout, "Operator update")
			advanced := pr.repo.advanceOriginMain("Destination moved")

			// A failed mandatory disclosure write must stop before consent, packaging, push, or PR creation.
			writeErr := errors.New("stderr closed before disclosure")
			err = f.runWithWriters("", io.Discard, failingOutputWriter{trigger: "Operator input ", err: writeErr}, "task", "run", id)
			require.ErrorIs(t, err, writeErr)
			blocked, _ := f.loadFinalTask(id)
			blockedPhase := blocked.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
			assert.Equal(t, actual, blockedPhase.Input.Code.Commit)
			assert.Nil(t, blockedPhase.Consent, "failed mandatory disclosure must stop before consent is recorded")
			assert.Nil(t, blockedPhase.Operation, "failed mandatory disclosure must stop before packaging")
			assert.NotContains(t, pr.repo.originHeads, checkout.branch)
			assert.Nil(t, pr.request)

			// Retry with working stderr discloses flow, readiness, destination, reviewed vs unreviewed input, waivers, destination change, and squashes once.
			_, stderr := f.run("", "task", "run", id)
			final, _ := f.loadFinalTask(id)
			delivered := assertPRDelivered(t, final)
			public := delivered.Operation.Public.Commit

			expectedContext := strings.Join([]string{
				"◆ PUBLICATION · resumed",
				"  Flow: Pull request (draft)",
				"  Destination: origin/main",
				"  Reviewed: R1 (" + reviewed[:7] + ")",
				"  Input: " + actual[:7],
				"  ! Review passed with waivers",
				"  ! Operator input " + actual[:7] + " differs from reviewed " + reviewed[:7] + " (" + tc.wantDisclosure + ")",
				"  ! Destination changed since review: " + initialDest[:7] + " → " + advanced[:7],
			}, "\n")
			assert.Contains(t, stderr, expectedContext+"\n")
			assert.NotContains(t, stderr, "  Input: R1", "unreviewed operator input must never be labelled as R1")
			assert.Equal(t, 1, strings.Count(stderr, "  ✓ Squashed changes into public commit "+public[:7]+"\n"))
			assert.NotContains(t, stderr, "Packaging changed tree", "different commit ID with unchanged packaging tree must not claim a packaging tree change")
			require.NotNil(t, pr.request)
			assert.True(t, pr.request.Draft)
			assert.Contains(t, pr.request.Body, "## Publication review gap")
			assert.Contains(t, pr.request.Body, "not reviewed")
		})
	}
}

func TestIntegrationWorkflowProgressPublicationDirectMergeContextAndSynchronizedDisclosure(t *testing.T) {
	t.Run("omits unchanged destination commit and shows existing public commit as context on resume", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		reviewed := checkout.head
		direct.pushError = errors.New("destination push unavailable")

		_, stderr1, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, direct.pushError)
		pending, _ := f.loadFinalTask(id)
		pub := pending.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		require.NotNil(t, pub.Operation.Public)
		public := pub.Operation.Public.Commit

		expectedFresh := strings.Join([]string{
			"◆ PUBLICATION",
			"  Flow: Direct merge",
			"  Destination: origin/main",
			"  Input: R1 (" + reviewed[:7] + ")",
		}, "\n")
		assert.Contains(t, stderr1, expectedFresh+"\n")
		assert.Equal(t, 1, strings.Count(stderr1, "  ✓ Squashed changes into public commit "+public[:7]+"\n"))
		assert.NotContains(t, stderr1, "Destination changed since review")
		assert.NotContains(t, stderr1, "  Public commit: ")
		assert.NotContains(t, stderr1, "Packaging changed tree")

		// Resume completes delivery using existing public commit as context without re-squashing.
		direct.pushError = nil
		_, stderr2 := f.run("", "task", "run", id)
		expectedResumed := strings.Join([]string{
			"◆ PUBLICATION · resumed",
			"  Flow: Direct merge",
			"  Destination: origin/main",
			"  Input: R1 (" + reviewed[:7] + ")",
			"  Public commit: " + public[:7],
		}, "\n")
		assert.Contains(t, stderr2, expectedResumed+"\n")
		assert.NotContains(t, stderr2, "Squashed changes into public commit", "resume must not replay an earlier squash")
		assert.Equal(t, public, direct.memoryWorktreeRepo.originHeads["main"])
		final, item := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusClosed, item.Status)
		deliveredPlan := lastDeliveredDirectPublication(t, final.Work)
		require.NotNil(t, deliveredPlan.Integration)
		require.NotNil(t, deliveredPlan.Integration.Result)
		assert.Equal(t, public, deliveredPlan.Integration.Result.Commit)
	})

	t.Run("failed mandatory disclosure on synchronized input stops before local integration and push", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		root := direct.memoryWorktreeRepo.worktrees[direct.memoryWorktreeRepo.root]
		baseline := checkout.initial
		direct.syncEdit = func(w *memoryWorktree) { w.write("synced.txt", "destination changes\n") }

		writeErr := errors.New("stderr closed before synchronized disclosure")
		err := f.runWithWriters("a\n", io.Discard, failingOutputWriter{trigger: "Synchronized input ", err: writeErr}, "task", "run", id)
		require.ErrorIs(t, err, writeErr)

		synced := checkout.head
		saved, item := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		plan := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		assert.Equal(t, work.InputSynchronized, plan.Input.Provenance)
		assert.Equal(t, synced, plan.Input.Code.Commit)
		assert.Nil(t, plan.Consent, "failed synchronized-input disclosure must stop before consent")
		assert.Nil(t, plan.Integration, "failed synchronized-input disclosure must stop before local integration")
		assert.Nil(t, plan.Delivery, "failed synchronized-input disclosure must stop before destination delivery")
		assert.Equal(t, baseline, root.head, "local destination must stay at baseline")
		assert.Equal(t, baseline, direct.memoryWorktreeRepo.originHeads["main"], "remote destination must stay at baseline")
	})
}

func TestIntegrationWorkflowProgressPublicationPackagingTreeChangesAndComparisonRetry(t *testing.T) {
	t.Run("discloses unreviewed packaging tree changes before comparison fails and retries without re-squashing", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		git.hook = func(w *memoryWorktree) error {
			w.write("generated.txt", "hook-generated output\n")
			w.stageWorkingFiles()
			return nil
		}
		diffErr := errors.New("comparison diff unavailable")
		git.diffError = diffErr

		_, stderr1, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, diffErr)
		saved, _ := f.loadFinalTask(id)
		pub := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		require.NotNil(t, pub.Operation)
		require.NotNil(t, pub.Operation.Public)
		assert.Empty(t, pub.Operation.InputChanges, "comparison failed before saving diff")
		assert.NotContains(t, pr.repo.originHeads, checkout.branch, "push must not occur before comparison completes")

		publicCommit := pub.Operation.Public.Commit
		disclosure := "  ! Packaging changed tree " + pub.Input.Code.Tree[:7] + " → " + pub.Operation.Public.Tree[:7] + " (commit " + publicCommit[:7] + "); changes not reviewed\n"
		assert.Equal(t, 1, strings.Count(stderr1, "  ✓ Squashed changes into public commit "+publicCommit[:7]+"\n"))
		assert.Contains(t, stderr1, disclosure, "unreviewed packaging changes must be disclosed as soon as known, even if comparison fails")
		assert.Less(t, strings.Index(stderr1, "Squashed changes into public commit"), strings.Index(stderr1, disclosure))

		// Retry comparison: existing public commit is context, comparison retry is not another squash.
		git.diffError = nil
		_, stderr2 := f.run("", "task", "run", id)
		assert.Contains(t, stderr2, "  Public commit: "+publicCommit[:7]+"\n"+disclosure)
		assert.NotContains(t, stderr2, "Squashed changes into public commit", "retrying comparison must not report another squash")
		final, _ := f.loadFinalTask(id)
		delivered := assertPRDelivered(t, final)
		assert.Contains(t, delivered.Operation.InputChanges, "generated.txt")
		require.NotNil(t, pr.request)
		assert.Contains(t, pr.request.Body, "## Packaging changes")
		assert.Contains(t, pr.request.Body, "not reviewed")
	})

	t.Run("failed mandatory packaging disclosure write stops before comparison and push", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		git.hook = func(w *memoryWorktree) error {
			w.write("generated.txt", "hook-generated output\n")
			w.stageWorkingFiles()
			return nil
		}

		writeErr := errors.New("stderr closed before packaging disclosure")
		err := f.runWithWriters("a\n", io.Discard, failingOutputWriter{trigger: "Packaging changed tree", err: writeErr}, "task", "run", id)
		require.ErrorIs(t, err, writeErr)
		saved, _ := f.loadFinalTask(id)
		pub := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		require.NotNil(t, pub.Operation)
		require.NotNil(t, pub.Operation.Public, "saved public commit must remain intact after disclosure write failure")
		assert.Zero(t, git.diffCalls, "failed packaging disclosure must stop before comparison")
		assert.NotContains(t, pr.repo.originHeads, checkout.branch, "failed packaging disclosure must stop before push")
		assert.Nil(t, pr.request)
	})
}

func TestIntegrationWorkflowProgressPublicationRecoveryDistinguishesRestoreManualRepairAndDirectIntegration(t *testing.T) {
	t.Run("failed mandatory disclosure after selecting repaired input stops before consent and packaging", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		git.hook = func(*memoryWorktree) error { return errors.New("packaging interrupted") }
		_, _, err := f.runError("a\n", "task", "run", id)
		require.ErrorContains(t, err, "packaging interrupted")
		git.hook = nil

		checkout.write("repair.txt", "manual fix\n")
		repaired := f.commitOperatorChanges(checkout, "Operator repair")

		writeErr := errors.New("stderr closed before repaired input disclosure")
		err = f.runWithWriters("c\n", io.Discard, failingOutputWriter{trigger: "Operator input " + repaired[:7], err: writeErr}, "task", "run", id)
		require.ErrorIs(t, err, writeErr)

		saved, _ := f.loadFinalTask(id)
		plan := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		assert.Equal(t, repaired, plan.Input.Code.Commit)
		assert.Nil(t, plan.Consent, "failed disclosure on repaired selection must stop before consent")
		assert.Nil(t, plan.Operation, "failed disclosure on repaired selection must stop before packaging")
		assert.NotContains(t, pr.repo.originHeads, checkout.branch)
		assert.Nil(t, pr.request)
	})

	t.Run("direct integration recovery distinguishes destination restoration from selecting repaired checkout without replaying squash", func(t *testing.T) {
		for _, restoreChoice := range []bool{true, false} {
			name := "manual_repair_c"
			if restoreChoice {
				name = "restore_r"
			}
			t.Run(name, func(t *testing.T) {
				f := newCommandWorkflow(t).withTaskRunner()
				id, checkout, direct := f.withCapturedDirectInput()
				reviewed := checkout.head
				root := direct.memoryWorktreeRepo.worktrees[direct.memoryWorktreeRepo.root]
				baseline := checkout.initial
				direct.pushError = errors.New("destination push unavailable")
				_, _, err := f.runError("a\n", "task", "run", id)
				require.ErrorIs(t, err, direct.pushError)
				direct.pushError = nil

				// Invalidate local integration by moving the task checkout to a new commit.
				require.NoError(t, delivery.ResumeDirectTaskCheckout(t.Context(), direct, checkout.dir, checkout.branch))
				checkout.write("filters.conf", "operator amended direct output\n")
				repaired := f.commitOperatorChanges(checkout, "Operator amended direct")

				var stderr string
				if restoreChoice {
					// r restores destination main to baseline, then continues with the task checkout without re-squashing.
					_, stderr = f.run("r\n", "task", "run", id)
					assert.Contains(t, stderr, "  ✓ Restored destination main to "+baseline[:7]+"\n")
					assert.NotContains(t, stderr, "Selected repaired input")
				} else {
					// Operator restores main manually, then chooses c to select the repaired checkout.
					require.NoError(t, root.resetTo("main", baseline))
					_, stderr = f.run("c\n", "task", "run", id)
					assert.Contains(t, stderr, "  Selected repaired input "+repaired[:7]+"\n")
					assert.NotContains(t, stderr, "Restored destination")
					assert.NotContains(t, stderr, "Restored publication input")
				}
				assert.NotContains(t, stderr, "Squashed changes into public commit", "direct recovery must not replay initial squash")
				assert.Contains(t, stderr, "  Reviewed: R1 ("+reviewed[:7]+")\n  Input: "+repaired[:7]+"\n")
				assert.NotContains(t, stderr, "  Input: R1 ("+repaired[:7]+")", "unreviewed repaired input must not receive the R1 label")
				assert.Contains(t, stderr, "  ! Operator input "+repaired[:7]+" differs from reviewed "+reviewed[:7]+" (")

				// Verify delivery actually completed to both local and remote destination and persisted DirectDelivery.
				assert.Equal(t, repaired, root.head)
				assert.Equal(t, repaired, direct.memoryWorktreeRepo.originHeads["main"])
				final, item := f.loadFinalTask(id)
				assert.Equal(t, taskmodel.StatusClosed, item.Status)
				deliveredPlan := lastDeliveredDirectPublication(t, final.Work)
				assert.Equal(t, work.InputOperator, deliveredPlan.Input.Provenance)
				assert.Equal(t, repaired, deliveredPlan.Input.Code.Commit)
				require.NotNil(t, deliveredPlan.Integration)
				require.NotNil(t, deliveredPlan.Integration.Result)
				assert.Equal(t, repaired, deliveredPlan.Integration.Result.Commit)
			})
		}
	})
}

func lastDeliveredDirectPublication(t *testing.T, state *work.State) *work.PublicationPhase {
	t.Helper()
	require.NotNil(t, state)
	require.NotEmpty(t, state.Workflows)
	w := &state.Workflows[len(state.Workflows)-1]
	for i := len(w.Phases) - 1; i >= 0; i-- {
		if p, ok := w.Phases[i].(*work.PublicationPhase); ok {
			if _, delivered := p.Delivery.(*work.DirectDelivery); delivered {
				return p
			}
		}
	}
	t.Fatal("expected a delivered direct PublicationPhase")
	return nil
}
