//go:build adapter

package workstate_test

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractStoreRoundTripRetainsOwnedHistoryAndIndependentSnapshots(t *testing.T) {
	disk, _ := newStore(t)
	store, err := disk.Acquire(t.Context(), "repo", "task", "update workflow")
	require.NoError(t, err)
	defer func() { require.NoError(t, store.Close()) }()
	original := retainedHistory(t)
	original.Workflows[0].Experiments = map[string]string{"agent_context": "progressive"}
	original.Workflows[1].Experiments = map[string]string{"agent_context": "control"}
	original.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Args = append(original.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Args, " - You are an agent dispatched by Orpheus.\n\nRun `orpheus agent context` now.\n")
	reviewer := &original.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[1].(*work.AgentReviewStep).Execution
	reviewer.Timing = &work.ExecutionTiming{WorkingMillis: 1400, ToolMillis: 250}
	reviewer.Usage = &work.Usage{}
	reviewer.Cost = &work.UsageCost{Kind: "pi_reported_estimated", Currency: "USD", Source: "Pi usage.cost.total"}
	encoded, err := workstate.Encode(original)
	require.NoError(t, err)
	decoded, err := workstate.Decode(encoded)
	require.NoError(t, err)
	require.Equal(t, original, decoded, "the standalone codec must use the same validated wire format as storage")
	version, err := store.Save(original, 0)
	require.NoError(t, err)
	require.Equal(t, work.StateVersion(1), version)
	require.Zero(t, original.Version, "save must not mutate its input")
	loaded, err := store.Load("repo", "task")
	require.NoError(t, err)
	original.Version = 1
	require.Equal(t, original, loaded)
	original.Workflows[0].Experiments["agent_context"] = "changed after save"
	original.Workflows[0].Publication.CommitSubject = "changed after save"
	w := &loaded.Workflows[0]
	assert.Equal(t, "feat: original intent", w.FeatureCompletion().CommitSubject)
	assert.Equal(t, "fix: unchanged assessment", w.Phases[7].(*work.ImplementationPhase).Completion.CommitSubject)
	output, ok := w.LatestOutput()
	require.True(t, ok)
	assert.Equal(t, work.OutputRef{Phase: 7}, output)
	code, err := w.Output(output)
	require.NoError(t, err)
	assert.Equal(t, "R2", code.Commit)
	public, ok := w.PublicCode(w.Phases[5].(*work.PublicationPhase))
	require.True(t, ok)
	assert.Equal(t, "P2", public.Commit)
	assert.Equal(t, "S1", w.Phases[6].(*work.ExternalReviewPhase).BranchSyncs[0].LocalCommit.Head)
	assert.Nil(t, loaded.ActiveWorkflow().FeatureCompletion(), "an empty current workflow must not inherit earlier intent")

	loaded.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Usage.TotalTokens++
	_, err = store.Save(loaded, loaded.Version)
	require.ErrorContains(t, err, "cannot be rewritten")

	// Recalculation must not grant write access to another execution or
	// allow the owning session to be replaced along with its measurements.
	ref := work.AttemptRef{RepositoryID: "repo", TaskID: "task", Workflow: 0, Phase: 1}
	other := &loaded.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[1].(*work.AgentReviewStep).Execution
	other.Cost.AmountMicroUSD++
	require.ErrorContains(t, store.SaveRecalculatedUsage(loaded, ref), "captured cost")
	other.Cost.AmountMicroUSD--
	other.Timing.ToolMillis++
	require.ErrorContains(t, store.SaveRecalculatedUsage(loaded, ref), "captured timing")
	other.Timing.ToolMillis--
	loaded.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Session.ID = "different-session"
	require.Error(t, store.SaveRecalculatedUsage(loaded, ref))

	loaded.Workflows[0].Experiments["agent_context"] = "control"
	loaded.Workflows[0].Publication.CommitBody = "Mutated independently loaded content"
	loaded.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Usage.TotalTokens = 99999
	loaded.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Cost.PricingContributors[0].Model = "mutated-model"
	loaded.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[1].(*work.AgentReviewStep).Report.Findings[0].Dispositions[0].(*work.RepairRequired).At = when(99)
	again, err := store.Load("repo", "task")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"agent_context": "progressive"}, again.Workflows[0].Experiments)
	assert.Equal(t, map[string]string{"agent_context": "control"}, again.Workflows[1].Experiments)
	assert.Nil(t, again.Workflows[2].Experiments)
	persisted, err := disk.Load("repo", "task")
	require.NoError(t, err)
	assert.Equal(t, persisted, again, "a rejected successor must not change the committed snapshot or version")
	assert.Equal(t, "Fixture commit body", again.Workflows[0].Publication.CommitBody)
	assert.Equal(t, int64(150), again.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Usage.TotalTokens)
	require.Len(t, again.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Cost.PricingContributors, 2)
	assert.Equal(t, "example-a", again.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Cost.PricingContributors[0].Model)
	assert.Zero(t, again.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[1].(*work.AgentReviewStep).Report.Findings[0].Dispositions[0].(*work.RepairRequired).At)
}

func TestIntegrationAdapterContractStoreSuccessorComparisonUsesPersistedClockObservations(t *testing.T) {
	store, _ := newStore(t)
	observed := time.Now()
	prepared := preparation()
	prepared.EstablishedAt = &observed
	proposed := work.State{RepositoryID: "repo", TaskID: "task", Workflows: []work.Workflow{{Phases: []work.Phase{prepared}}}}
	version, err := store.Save(proposed, 0)
	require.NoError(t, err)
	proposed.Version = version
	proposed.Workflows[0].Phases = append(proposed.Workflows[0].Phases, &work.PreparationPhase{})
	_, err = store.Save(proposed, version)
	require.NoError(t, err, "an unchanged in-memory time with monotonic data must match its persisted observation")
	reloaded, err := store.Load("repo", "task")
	require.NoError(t, err)
	assert.True(t, observed.Equal(*reloaded.Workflows[0].Phases[0].(*work.PreparationPhase).EstablishedAt))
	assert.Equal(t, work.StateVersion(2), reloaded.Version)
	require.Len(t, reloaded.Workflows[0].Phases, 2)
}

func TestIntegrationAdapterContractStorePathRejectsInvalidTaskIdentities(t *testing.T) {
	store, _ := newStore(t)
	for _, id := range []string{"", "..", "a/b", `a\b`, " spaced ", "a\x00b"} {
		_, err := store.Path("repo", id)
		require.Error(t, err)
	}
}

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
			assert.Contains(t, string(saved), "format_version: 4")
			reloaded, err := store.Load("repo", "task")
			require.NoError(t, err)
			loaded.Version = 2
			assert.Equal(t, loaded, reloaded, "retained facts survive the save")
		})
	}
}

func TestIntegrationAdapterContractStoreInspectsHistoricalStateWithoutAllowingWrites(t *testing.T) {
	// Independent format-2/3 wire fixture using pre-format-4 publication keys
	// (input.code, operation, direct_sync, integration, prepared_from, sync_from, consent, comparison).
	const historicalDirectTemplate = `format_version: VERSION
state:
  version: 6
  repository_id: repo
  task_id: task
  workflows:
    - reset_requested_at: null
      experiments: null
      publication:
        commit_subject: "feat: ship"
        commit_body: "body"
        pr_description: "desc"
      threads: null
      review_contracts:
        - pipeline_key: standard
          slots:
            - kind: manual
              config_key: manual
              repair_assessment: false
      phases:
        - kind: preparation
          value:
            reset_target: null
            context:
              directory: /fixture/work
              task_branch: task-branch
              checkpoint_ref: refs/orpheus/checkpoint/task
              baseline:
                commit: base111
                tree: basetree
            established_at: 2026-01-01T12:00:00Z
        - kind: implementation
          value:
            requirements: Implement task
            execution:
              profile: coder
              harness: codex
              model: fixture-model
              command: codex
              started_at: 2026-01-01T12:01:00Z
              launch:
                kind: fresh
                value:
                  fallback_reason: ""
              process:
                kind: exited
                value:
                  at: 2026-01-01T12:02:00Z
                  code: 0
            output:
              kind: code
              value:
                code_identity:
                  commit: out111
                  tree: outtree
                retained_ref: refs/orpheus/revisions/out111
            completion:
              commit_subject: "feat: ship"
              commit_body: "body"
              technical_explanation: "details"
              completed_at: 2026-01-01T12:02:00Z
        - kind: review
          value:
            contract: 0
            started_at: 2026-01-01T12:03:00Z
            scope:
              output:
                phase: 1
              requirements: Implement task
              destination:
                remote: origin
                branch: main
                commit: base111
            steps:
              - kind: manual_review
                value:
                  slot: 0
                  decision:
                    kind: approved
                    value:
                      at: 2026-01-01T12:04:00Z
        - kind: publication
          value:
            review:
              phase: 2
            target:
              kind: direct_merge_target
              value: {}
            destination:
              remote: origin
              branch: main
              commit: base111
            input:
              code:
                code_identity:
                  commit: out111
                  tree: outtree
                retained_ref: refs/orpheus/revisions/out111
              provenance: reviewed_output
            comparison:
              relationship: reviewed
              changes: ""
            consent:
              granted_at: 2026-01-01T12:05:00Z
              evidence: interactive
              intent_digest: [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32]
            operation:
              started_at: 2026-01-01T12:05:00Z
              ref: refs/orpheus/public/repo/task/0/3
              public:
                commit: pub111
                tree: outtree
            direct_sync:
              started_at: 2026-01-01T12:05:10Z
              source:
                commit: pub111
                tree: outtree
              destination:
                remote: origin
                branch: main
                commit: dest222
              result:
                commit: synced111
                tree: syncedtree
        - kind: publication
          value:
            review:
              phase: 2
            target:
              kind: direct_merge_target
              value: {}
            destination:
              remote: origin
              branch: main
              commit: dest222
            input:
              code:
                code_identity:
                  commit: synced111
                  tree: syncedtree
                retained_ref: refs/orpheus/revisions/out111
              provenance: direct_sync_not_reviewed
            prepared_from:
              phase: 3
            sync_from:
              phase: 3
            integration:
              started_at: 2026-01-01T12:05:25Z
              result:
                commit: synced111
                tree: syncedtree
            delivery:
              kind: direct_delivery
              value:
                observed_at: 2026-01-01T12:05:30Z
        - kind: finalization
          value:
            closure_intent_at: 2026-01-01T12:05:35Z
            closure:
              at: 2026-01-01T12:06:00Z
              reason: destination_published
`
	for _, version := range []string{"2", "3"} {
		t.Run("format_"+version, func(t *testing.T) {
			store, _ := newStore(t)
			legacy := []byte(strings.Replace(historicalDirectTemplate, "VERSION", version, 1))
			path, err := store.Path("repo", "task")
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, legacy, 0o600))

			loaded, historical, err := store.LoadHistory("repo", "task", false)
			require.NoError(t, err)
			require.True(t, historical)
			require.Nil(t, loaded.ActiveWorkflow())
			require.Len(t, loaded.Workflows, 1)
			wf := &loaded.Workflows[0]
			require.Empty(t, wf.Threads, "finding evidence is never converted into threads")
			require.Len(t, wf.Phases, 6)

			first := wf.Phases[3].(*work.PublicationPhase)
			assert.Equal(t, work.CodeIdentity{Commit: "out111", Tree: "outtree"}, first.Input.CodeIdentity)
			require.NotNil(t, first.Packaging)
			assert.Equal(t, "refs/orpheus/public/repo/task/0/3", first.Packaging.Ref)
			require.NotNil(t, first.Packaging.Public)
			assert.Equal(t, work.CodeIdentity{Commit: "pub111", Tree: "outtree"}, *first.Packaging.Public)
			require.Len(t, first.DirectSyncs, 1)
			assert.Equal(t, "dest222", first.DirectSyncs[0].Destination.Commit)
			require.NotNil(t, first.DirectSyncs[0].Result)
			assert.Equal(t, work.CodeIdentity{Commit: "synced111", Tree: "syncedtree"}, *first.DirectSyncs[0].Result)

			second := wf.Phases[4].(*work.PublicationPhase)
			assert.Equal(t, work.CodeIdentity{Commit: "synced111", Tree: "syncedtree"}, second.Input.CodeIdentity)
			require.Len(t, second.Integrations, 1)
			assert.Equal(t, -1, second.Integrations[0].Sync)
			require.NotNil(t, second.Integrations[0].Result)
			assert.Equal(t, work.CodeIdentity{Commit: "synced111", Tree: "syncedtree"}, *second.Integrations[0].Result)
			assert.IsType(t, &work.DirectDelivery{}, second.Delivery)
			reviewRef, _, err := wf.PublicationReview(4)
			require.NoError(t, err)
			assert.Equal(t, 2, reviewRef.Phase)

			_, err = store.Load("repo", "task")
			require.ErrorContains(t, err, "unsupported workflow serialization format "+version)
			_, err = store.Save(loaded, loaded.Version)
			require.ErrorContains(t, err, "unsupported workflow serialization format "+version)
			unchanged, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, legacy, unchanged)
		})
	}
}

func TestIntegrationAdapterContractStoreInspectsBaselineFormat2And3PublicationReadOnly(t *testing.T) {
	for _, version := range []string{"2", "3"} {
		t.Run("format_"+version, func(t *testing.T) {
			store, _ := newStore(t)
			baseline, err := os.ReadFile("testdata/baseline-publication-consent.yaml")
			require.NoError(t, err)
			path, err := store.Path("repo", "task")
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			raw := []byte(strings.Replace(string(baseline), "format_version: 2", "format_version: "+version, 1))
			require.NoError(t, os.WriteFile(path, raw, 0o644))

			_, err = store.Load("repo", "task")
			require.ErrorContains(t, err, "unsupported workflow serialization format "+version)
			_, _, err = store.LoadHistory("repo", "task", false)
			require.ErrorIs(t, err, workstate.ErrHistoricalActive, "unclosed historical record must require terminal source confirmation")

			loaded, historical, err := store.LoadHistory("repo", "task", true)
			require.NoError(t, err)
			assert.True(t, historical)
			publication, ok := loaded.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
			require.True(t, ok)
			assert.Equal(t, "fixture-output", publication.Input.Commit)
			unchanged, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, raw, unchanged, "inspection must not rewrite historical records")
		})
	}
}

func TestIntegrationAdapterContractStoreDropsRetiredPublicationAndFinalizationPayloads(t *testing.T) {
	store, _ := newStore(t)
	want := retainedHistory(t)
	want.Version = 1
	w := &want.Workflows[0]
	pub := w.Phases[5].(*work.PublicationPhase)
	pub.Packaging = nil // Older delivery: selected input R2 was pushed as-is.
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

func newStore(t *testing.T) (workstate.Store, state.Paths) {
	t.Helper()
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	return workstate.NewStore(paths), paths
}

func when(minute int) time.Time { return time.Date(2026, 1, 1, 0, minute, 0, 0, time.UTC) }
func number(n int) *int         { return &n }

func effort(summary, revision string, start int) *work.ImplementationPhase {
	return &work.ImplementationPhase{
		Execution:  work.AgentExecution{Profile: "implementer", Harness: "pi", Model: "example", Thinking: "high", Interactive: true, Command: "pi", Args: []string{"--task"}, StartedAt: when(start), Process: &work.ExitedProcess{At: when(start + 2), Code: number(0)}, Session: &work.Session{ID: "native-session", LogPath: "/fixture/session.jsonl"}, Launch: &work.FreshExecution{}, SupervisorPID: 123, ChildPID: 456, Usage: &work.Usage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}, Cost: &work.UsageCost{Kind: "estimated", Currency: "USD", AmountMicroUSD: 42, Source: "rates", Pricing: &work.UsagePricing{Model: "aggregate", InputUSDPerMillionTokens: ""}, PricingContributors: []work.UsagePricing{{Provider: "google", Model: "example-a", InputUSDPerMillionTokens: "0.1"}, {Provider: "anthropic", Model: "example-b", InputUSDPerMillionTokens: "0.2"}}}, UsageCapture: work.UsageCapture{Status: work.UsageCaptured, CapturedAt: timePointer(when(start + 3))}},
		Completion: &work.Completion{CommitSubject: summary, CommitBody: "Effort rationale", TechnicalExplanation: "Implementation rationale", CompletedAt: when(start + 1)},
		Output:     &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: revision, Tree: "tree-" + revision}, RetainedRef: "refs/orpheus/revisions/" + revision},
	}
}

func timePointer(at time.Time) *time.Time { return &at }

func preparation() *work.PreparationPhase {
	return &work.PreparationPhase{EstablishedAt: timePointer(when(0)), Context: &work.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/checkpoint/task", Baseline: work.CodeIdentity{Commit: "B", Tree: "tree-B"}}}
}

func review(output, start int) *work.ReviewPhase {
	return &work.ReviewPhase{StartedAt: when(start), Scope: work.ReviewScope{Requirements: "Feature requirements", Output: work.OutputRef{Phase: output}, Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: "D"}}, Steps: []work.ReviewStep{&work.CheckStep{Slot: 0, Result: &work.CheckResult{ExitCode: number(0), FinishedAt: when(start + 1)}}, &work.AgentReviewStep{Slot: 1, Execution: effort("review", "unused", start+2).Execution, Report: &work.ReviewReport{}}, &work.ManualReviewStep{Slot: 2, Decision: &work.ApprovedReview{At: when(start + 5)}}}}
}

func retainedHistory(t *testing.T) work.State {
	t.Helper()
	contract := work.ReviewContract{PipelineKey: "default", Slots: []work.ReviewSlot{{Kind: work.ReviewCheck, ConfigKey: "tests"}, {Kind: work.ReviewAgent, ConfigKey: "security"}, {Kind: work.ReviewManual, ConfigKey: "operator"}}}
	first := review(1, 10)
	first.Steps = first.Steps[:2]
	first.Steps[1].(*work.AgentReviewStep).Report.Findings = []work.Finding{{Title: "Unsafe input", Description: "Validate the input", Classification: work.FindingBlocking, Dispositions: []work.FindingDisposition{&work.RepairRequired{}}}}
	repair := effort("fix: repair input validation", "R2", 20)
	repair.Input = &work.OutputRef{Phase: 1}
	repair.TargetFindings = []work.FindingRef{{Phase: 2, Step: 1, Finding: 0}}
	repair.Execution.Launch = &work.ResumedExecution{From: work.ExecutionRef{Phase: 1}}
	repair.Execution.Usage = nil
	repair.Execution.UsageCapture = work.UsageCapture{Status: work.UsageUnknown, Reason: "Incremental counters unavailable"}
	second := review(3, 30)
	second.Scope.DeltaFrom = &work.OutputRef{Phase: 1}
	pub := &work.PublicationPhase{Target: &work.PullRequestTarget{}}
	original := work.Workflow{ReviewContracts: []work.ReviewContract{contract}, Phases: []work.Phase{preparation(), effort("feat: original intent", "R1", 1), first, repair, second, pub}}
	s := work.State{RepositoryID: "repo", TaskID: "task", Workflows: []work.Workflow{original}}
	testutil.SeedPublicationInputs(&s)
	pub.Packaging = &work.PublicationPackaging{StartedAt: when(40), Ref: "refs/orpheus/public", Public: &work.CodeIdentity{Commit: "P2", Tree: pub.Input.Tree}}
	pub.Delivery = &work.PullRequestDelivery{PullRequest: work.PullRequestRef{URL: "https://example.test/pull/1"}, ObservedAt: when(41)}
	maintenance := &work.ExternalReviewPhase{Publication: work.PublicationRef{Phase: 5}, BranchSyncs: []work.BranchSync{{StartedAt: when(42), Checkpoint: work.BranchSyncCheckpoint{LocalHead: "P2", RemoteHead: "P2", MergeSource: "D2"}, LocalCommit: &work.BranchSyncCommit{Head: "S1", ObservedAt: when(43)}, Push: &work.BranchSyncPush{ObservedAt: when(44)}}}}
	unchanged := effort("fix: unchanged assessment", "unused", 45)
	unchanged.Input = &work.OutputRef{Phase: 3}
	unchanged.Output = &work.ReusedOutput{Input: work.OutputRef{Phase: 3}}
	s.Workflows[0].Phases = append(s.Workflows[0].Phases, maintenance, unchanged)
	direct := &work.PublicationPhase{Target: &work.DirectMergeTarget{}}
	s.Workflows = append(s.Workflows, work.Workflow{ReviewContracts: []work.ReviewContract{contract}, Phases: []work.Phase{preparation(), effort("feat: second workflow", "R3", 50), review(1, 53), direct}})
	testutil.SeedPublicationInputs(&s)
	direct.Delivery = &work.DirectDelivery{ObservedAt: when(61)}
	testutil.SeedDirectCheckpoints(direct, work.Destination{Remote: "origin", Branch: "main", Commit: "D"}, when(60), "P3", "M3")
	intent := when(62)
	s.Workflows[1].Phases = append(s.Workflows[1].Phases, &work.FinalizationPhase{ClosureIntentAt: &intent, Closure: &work.TaskClosure{At: when(62), Reason: "delivered"}, Cleanup: []work.CleanupObservation{&work.WorktreeRetained{At: when(63), Reason: "Dirty files", Evidence: "Cleanup refused"}, &work.WorktreeRemoved{At: when(64), Evidence: "Removed"}}})
	s.Workflows = append(s.Workflows, work.Workflow{})
	require.NoError(t, s.Validate())
	return s
}
