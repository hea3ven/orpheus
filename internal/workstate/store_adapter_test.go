//go:build integration

package workstate_test

import (
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractStoreIgnoresUnknownFieldsInCurrentFormat(t *testing.T) {
	for _, tc := range []struct {
		name, duration, waiver, narrative, verifications string
	}{
		{"empty", "0s", "null", `""`, "null"},
		{"populated", "999h", `{reason: "Legacy check exception", at: 2026-01-01T00:12:00Z}`,
			`"Legacy reviewer narrative"`, `[{finding: {phase: 2, step: 1, finding: 0}, resolution: unresolved, evidence: "Legacy assessment"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := newStore(t)
			want := retainedHistory(t)
			want.Version = 1
			firstReview := want.Workflows[0].Phases[2].(*work.ReviewPhase)
			firstReview.Steps[0].(*work.CheckStep).Result.ExitCode = number(3)
			encoded, err := workstate.Encode(want)
			require.NoError(t, err)
			// Inject the old wire keys without using a second domain model.
			old := string(encoded)
			for _, field := range []struct{ after, insert string }{
				{`( +)child_pid: 456`, `duration: ` + tc.duration},
				{`( +)slot: 0`, `waiver: ` + tc.waiver},
				{`( +)report:`, `    evidence: ` + tc.narrative + "\n${1}    verifications: " + tc.verifications},
				{`( +)kind: approved\n +value:`, `    verifications: ` + tc.verifications},
				{`( +)kind: exited`, `retired_envelope_field: {kind: retired_kind, value: {invalid: 1, invalid: 2}}`},
			} {
				line := regexp.MustCompile(`(?m)^` + field.after + `$`)
				require.Regexp(t, line, old, "fixture must contain each injection point")
				old = line.ReplaceAllString(old, "${0}\n${1}"+field.insert)
			}
			old += "retired_document_field: [a, b]\n"
			path, err := store.Path("repo", "task")
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte(old), 0o644))

			loaded, err := store.Load("repo", "task")
			require.NoError(t, err)
			require.Equal(t, want, loaded)
			outcome, err := loaded.Workflows[0].ReviewOutcome(work.ReviewRef{Phase: 2})
			require.NoError(t, err)
			assert.Equal(t, work.ReviewFailed, outcome, "a failed check cannot borrow the removed waiver")
			unchanged, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, old, string(unchanged), "reading must not rewrite the record")

			last := loaded.ActiveWorkflow()
			last.Phases = append(last.Phases, &work.PreparationPhase{})
			version, err := store.Save(loaded, loaded.Version)
			require.NoError(t, err)
			assert.Equal(t, work.StateVersion(2), version)
			saved, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.NotRegexp(t, `(?m)^\s*(duration|waiver|verifications|retired_envelope_field|retired_document_field):`, string(saved))
			assert.NotContains(t, string(saved), "Legacy reviewer narrative")
			assert.NotRegexp(t, `(?m)^\s*report:\n\s+evidence:`, string(saved))
			assert.Contains(t, string(saved), "format_version: 3")
			reloaded, err := store.Load("repo", "task")
			require.NoError(t, err)
			loaded.Version = 2
			assert.Equal(t, loaded, reloaded, "retained facts, including consent and its digest, survive the save")
		})
	}
}

func TestIntegrationAdapterContractStoreInspectsClosedPreThreadStateWithoutAllowingWrites(t *testing.T) {
	store, _ := newStore(t)
	snapshot := retainedHistory(t)
	snapshot.Version = 1
	snapshot.Workflows = snapshot.Workflows[:2] // Retain the completed direct delivery as the last workflow.
	encoded, err := workstate.Encode(snapshot)
	require.NoError(t, err)
	require.Contains(t, string(encoded), "format_version: 3\n", "the old decoder accepts only version 2")
	legacy := []byte(strings.Replace(string(encoded), "format_version: 3\n", "format_version: 2\n", 1))
	path, err := store.Path("repo", "task")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, legacy, 0o600))

	loaded, historical, err := store.LoadHistory("repo", "task", false)
	require.NoError(t, err)
	require.True(t, historical)
	require.Nil(t, loaded.ActiveWorkflow())
	require.Empty(t, loaded.Workflows[1].Threads, "finding evidence is never converted into threads")
	delivered := loaded.Workflows[1].Phases[3].(*work.PublicationPhase)
	assert.IsType(t, &work.DirectDelivery{}, delivered.Delivery)
	assert.NotNil(t, delivered.Consent)
	_, err = store.Load("repo", "task")
	require.ErrorContains(t, err, "unsupported workflow serialization format 2")
	_, err = store.Save(loaded, loaded.Version)
	require.ErrorContains(t, err, "unsupported workflow serialization format 2")
	unchanged, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, legacy, unchanged)
}

func TestIntegrationAdapterContractStoreLoadsBaselinePublicationConsentWithoutRewriting(t *testing.T) {
	store, _ := newStore(t)
	baseline, err := os.ReadFile("testdata/baseline-publication-consent.yaml")
	require.NoError(t, err)
	path, err := store.Path("repo", "task")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	baseline = []byte(strings.Replace(string(baseline), "format_version: 2", "format_version: 3", 1))
	require.NoError(t, os.WriteFile(path, baseline, 0o644))

	loaded, err := store.Load("repo", "task")

	require.NoError(t, err)
	publication, ok := loaded.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
	require.True(t, ok)
	require.NotNil(t, publication.Consent)
	assert.Equal(t, "299339c5688db82a91105c644bf631c06305cb73da5a17958686c611c34558de", hex.EncodeToString(publication.Consent.IntentDigest[:]))
	unchanged, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, baseline, unchanged, "loading must not replace the operator's grant")
}

func TestIntegrationAdapterContractStoreDropsRetiredPublicationAndFinalizationPayloads(t *testing.T) {
	store, _ := newStore(t)
	want := retainedHistory(t)
	want.Version = 1
	w := &want.Workflows[0]
	pub := w.Phases[5].(*work.PublicationPhase)
	pub.Operation = nil // Older delivery: selected input R2 was pushed as-is.
	external := w.Phases[6].(*work.ExternalReviewPhase)
	external.BranchSyncs[0].Checkpoint.LocalHead = "R2"
	external.BranchSyncs[0].Checkpoint.RemoteHead = "R2"
	external.BranchSyncs = append(external.BranchSyncs, work.BranchSync{
		StartedAt: when(45), Checkpoint: work.BranchSyncCheckpoint{LocalHead: "S1", RemoteHead: "S1", MergeSource: "D3"},
		Rollback: &work.BranchSyncRollback{ObservedAt: when(46), Reason: "Native sync failed"},
	})
	external.Outcome = &work.PROutcome{State: work.PRMerged, ObservedAt: when(47)}
	w.Phases = append(w.Phases[:7], &work.FinalizationPhase{ClosureIntentAt: timePointer(when(48)), Closure: &work.TaskClosure{At: when(49), Reason: "pr_merged"}})
	encoded, err := workstate.Encode(want)
	require.NoError(t, err)

	// Write obsolete payloads at their original nesting levels. They are opaque,
	// so even inconsistent identities and retired alternatives cannot win.
	old := string(encoded)
	for _, field := range []struct{ after, insert string }{
		{`( +)kind: pull_request_delivery\n +value:`, `    public_commit: R2\n${1}    head: R2\n${1}    tree: tree-R2\n${1}    evidence: Legacy manual recovery note`},
		{`( +)state: merged`, `evidence: Legacy merge prose`},
		{` +push:\n( +)observed_at: [^\n]+`, `head: S1\n${1}evidence: Legacy push prose`},
		{` +rollback:\n( +)observed_at: [^\n]+`, `local_head: S1\n${1}remote_head: S1\n${1}evidence: Legacy rollback prose`},
		{`( +)closure_intent_at: 2026-01-01T00:48:00Z`, `acceptance: {kind: pr_acceptance, value: {external_review: 0, observed_at: stale}}`},
		{`( +)closure_intent_at: 2026-01-01T01:02:00Z`, `acceptance: {kind: direct_acceptance, value: {publication: {phase: 0}}}`},
		{`( +)reason: (?:delivered|pr_merged)`, `evidence: Legacy closure prose`},
		{`( +)kind: direct_delivery\n +value:`, `    public_commit: P3\n${1}    destination: {commit: M3, tree: tree-R3}\n${1}    evidence: Legacy delivery prose`},
		{`( +)integration:\n +invalidated_at:`, `    source: {commit: P3, tree: tree-R3}\n${1}    destination: {remote: origin, branch: main, commit: D}`},
		{`( +)ref: refs/orpheus/fixture-public/input`, `parent: B`},
		{`( +)- kind: worktree_(?:removed|retained)\n +value:`, `    path: /obsolete/checkout`},
	} {
		line := regexp.MustCompile(`(?m)^` + field.after + `$`)
		require.True(t, line.MatchString(old), "missing fixture anchor %s", field.after)
		insertion := strings.ReplaceAll(field.insert, `\n`, "\n")
		old = line.ReplaceAllString(old, "${0}\n${1}"+insertion)
	}
	path, err := store.Path("repo", "task")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(old), 0o644))

	loaded, err := store.Load("repo", "task")
	require.NoError(t, err)
	require.Equal(t, want, loaded, "retain canonical observations and unchanged authorization without fabricating packaging")
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, old, string(before))

	loaded.ActiveWorkflow().Phases = append(loaded.ActiveWorkflow().Phases, &work.PreparationPhase{})
	version, err := store.Save(loaded, loaded.Version)
	require.NoError(t, err)
	assert.Equal(t, work.StateVersion(2), version)
	saved, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotRegexp(t, `(?m)^\s*(acceptance|public_commit|parent|path):`, string(saved))
	assert.NotContains(t, string(saved), "Legacy ")
	loaded.Version = version
	reloaded, err := store.Load("repo", "task")
	require.NoError(t, err)
	assert.Equal(t, loaded, reloaded)
}

func TestIntegrationAdapterContractStoreRejectedSavesPreserveIndependentlyReloadedHistory(t *testing.T) {
	store, _ := newStore(t)
	initial := retainedHistory(t)
	_, err := store.Save(initial, 0)
	require.NoError(t, err)
	path, err := store.Path("repo", "task")
	require.NoError(t, err)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	cases := []struct {
		name     string
		change   func(*work.State)
		expected work.StateVersion
		conflict bool
	}{
		{"stale version", func(s *work.State) { s.Version = 0 }, 0, true},
		{"mismatched proposed version", func(s *work.State) { s.Version = 2 }, 1, true},
		{"invalid snapshot", func(s *work.State) { s.Workflows[0].Phases[1].(*work.ImplementationPhase).Output = &work.CodeOutput{} }, 1, false},
		{"rewritten completion", func(s *work.State) {
			s.Workflows[0].Phases[1].(*work.ImplementationPhase).Completion.CommitBody = "Rewritten history"
		}, 1, false},
		{"rewritten usage", func(s *work.State) {
			s.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Usage.TotalTokens++
		}, 1, false},
		{"retroactively enrolled workflow", func(s *work.State) { s.Workflows[2].Experiments = map[string]string{"agent_context": "control"} }, 1, false},
		{"compacted history", func(s *work.State) { s.Workflows = s.Workflows[:1] }, 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proposed, err := store.Load("repo", "task")
			require.NoError(t, err)
			tc.change(&proposed)
			_, err = store.Save(proposed, tc.expected)
			require.Error(t, err)
			if tc.conflict {
				require.ErrorIs(t, err, workstate.ErrConflict)
			}
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			reloaded, err := store.Load("repo", "task")
			require.NoError(t, err)
			initial.Version = 1
			assert.Equal(t, initial, reloaded)
		})
	}
	proposed, err := store.Load("repo", "task")
	require.NoError(t, err)
	proposed.Workflows[2].Phases = append(proposed.Workflows[2].Phases, &work.PreparationPhase{})
	version, err := store.Save(proposed, 1)
	require.NoError(t, err)
	assert.Equal(t, work.StateVersion(2), version)
	_, err = store.Save(proposed, 1)
	require.ErrorIs(t, err, workstate.ErrConflict)
}

func TestIntegrationAdapterContractStoreConcurrentWritersCannotOverwriteTheSameVersion(t *testing.T) {
	store, _ := newStore(t)
	_, err := store.Save(work.State{RepositoryID: "repo", TaskID: "task"}, 0)
	require.NoError(t, err)
	var proposals [2]work.State
	for i := range proposals {
		proposals[i], err = store.Load("repo", "task")
		require.NoError(t, err)
		proposals[i].Workflows = []work.Workflow{{Phases: []work.Phase{&work.PreparationPhase{}}}}
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var group sync.WaitGroup
	for _, proposed := range proposals {
		group.Go(func() { <-start; _, saveErr := store.Save(proposed, 1); results <- saveErr })
	}
	close(start)
	group.Wait()
	close(results)
	successes := 0
	for saveErr := range results {
		if saveErr == nil {
			successes++
		} else {
			assert.True(t, errors.Is(saveErr, workstate.ErrConflict) || errors.Is(saveErr, os.ErrExist), "unexpected error: %v", saveErr)
		}
	}
	assert.Equal(t, 1, successes)
	loaded, err := store.Load("repo", "task")
	require.NoError(t, err)
	assert.Equal(t, work.StateVersion(2), loaded.Version)
	require.Len(t, loaded.Workflows, 1)
	require.IsType(t, &work.PreparationPhase{}, loaded.Workflows[0].Phases[0])
}

func TestIntegrationAdapterContractStoreRefusesUnsupportedOrAmbiguousDocumentsWithoutReplacingThem(t *testing.T) {
	store, paths := newStore(t)
	for name, data := range rejectedWorkflowFiles() {
		t.Run(name, func(t *testing.T) {
			path, err := paths.DataPath("repos/repo/tasks/task.yaml")
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte(data), 0o644))
			_, err = store.Load("repo", "task")
			require.Error(t, err)
			if name == "old records" {
				require.ErrorContains(t, err, "archive old task-state files outside the task-state directory")
			}
			_, err = store.Save(work.State{RepositoryID: "repo", TaskID: "task"}, 0)
			require.Error(t, err, "save must not treat a rejected file as missing")
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, data, string(after))
		})
	}
}
