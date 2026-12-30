package workstate

import (
	"reflect"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestRequiredAddressesCannotDecodeAbsentNullOrNonIntegerAsZero(t *testing.T) {
	for _, tc := range []struct {
		value  any
		fields []string
	}{
		{work.OutputRef{}, []string{"phase"}},
		{work.ReviewRef{}, []string{"phase"}},
		{work.PublicationRef{}, []string{"phase"}},
		{work.ExecutionRef{}, []string{"phase"}},
		{work.FindingRef{}, []string{"phase", "step", "finding"}},
		{work.AttemptRef{}, []string{"workflow", "phase"}},
		{work.ReviewPhase{}, []string{"contract"}},
		{work.AgentReviewHandoff{}, []string{"reviewer_step", "manual_step"}},
		{work.CheckStep{}, []string{"slot"}},
		{work.AgentReviewStep{}, []string{"slot"}},
		{work.ManualReviewStep{}, []string{"slot"}},
		{work.DirectIntegration{}, []string{"sync"}},
	} {
		dec := stateDecoder{version: formatVersion}
		t.Run(reflect.TypeOf(tc.value).Name(), func(t *testing.T) {
			for _, required := range tc.fields {
				for _, invalid := range []string{"omitted", "null", "0.0", `"0"`} {
					t.Run(required+"/"+invalid, func(t *testing.T) {
						node := invalidAddressNode(t, tc.fields, required, invalid)
						into := reflect.New(reflect.TypeOf(tc.value)).Elem()
						require.ErrorContains(t, dec.decodeValue(&node, into), "requires an explicit integer")
					})
				}
			}
			zero, err := encodeValue(reflect.ValueOf(tc.value))
			require.NoError(t, err)
			into := reflect.New(reflect.TypeOf(tc.value)).Elem()
			require.NoError(t, dec.decodeValue(zero, into), "explicit zero is a real address")
			assert.Equal(t, tc.value, into.Interface())
		})
	}
}

func TestRequiredWholeReferencesCannotDecodeOmissionAsZeroAddress(t *testing.T) {
	dec := stateDecoder{version: formatVersion}
	for _, tc := range []struct {
		value any
		field string
	}{
		{work.ExternalReviewPhase{}, "publication"},
		{work.ReusedOutput{}, "input"},
		{work.ResumedExecution{}, "from"},
		{work.ReviewScope{}, "output"},
	} {
		t.Run(reflect.TypeOf(tc.value).Name(), func(t *testing.T) {
			for _, text := range []string{"{}", "{" + tc.field + ": null}"} {
				var node yaml.Node
				require.NoError(t, yaml.Unmarshal([]byte(text), &node))
				into := reflect.New(reflect.TypeOf(tc.value)).Elem()
				require.Error(t, dec.decodeValue(node.Content[0], into))
			}
		})
	}
}

func invalidAddressNode(t *testing.T, fields []string, required, invalid string) yaml.Node {
	t.Helper()
	values := make(map[string]any)
	for _, name := range fields {
		values[name] = 0
	}
	var node yaml.Node
	require.NoError(t, node.Encode(values))
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value != required {
			continue
		}
		if invalid == "omitted" {
			node.Content = append(node.Content[:i], node.Content[i+2:]...)
			return node
		}
		var replacement yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(invalid), &replacement))
		node.Content[i+1] = replacement.Content[0]
		return node
	}
	t.Fatalf("address fixture has no field %q", required)
	return node
}

func TestClosedAlternativesKeepTheirKindsAndRejectUnknownOrWrongFamilies(t *testing.T) {
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		kind   string
		value  any
		family reflect.Type
	}{
		{"preparation", &work.PreparationPhase{}, reflect.TypeFor[work.Phase]()},
		{"implementation", &work.ImplementationPhase{Execution: work.AgentExecution{Process: &work.RunningProcess{}}}, reflect.TypeFor[work.Phase]()},
		{"review", &work.ReviewPhase{}, reflect.TypeFor[work.Phase]()},
		{"publication", &work.PublicationPhase{Target: &work.PullRequestTarget{}}, reflect.TypeFor[work.Phase]()},
		{"external_review", &work.ExternalReviewPhase{Publication: work.PublicationRef{Phase: 3}, Outcome: &work.PROutcome{State: work.PRClosedUnmerged, ObservedAt: at}}, reflect.TypeFor[work.Phase]()},
		{"finalization", &work.FinalizationPhase{ClosureIntentAt: &at}, reflect.TypeFor[work.Phase]()},
		{"check", &work.CheckStep{Slot: 2, Result: &work.CheckResult{FinishedAt: at}}, reflect.TypeFor[work.ReviewStep]()},
		{"agent_review", &work.AgentReviewStep{Slot: 1, Execution: work.AgentExecution{Process: &work.InterruptedProcess{At: at, Reason: "Supervisor lost", Trigger: "recovery"}}}, reflect.TypeFor[work.ReviewStep]()},
		{"manual_review", &work.ManualReviewStep{Slot: 0, Findings: []work.Finding{{Title: "Problem", Classification: work.FindingBlocking, Description: "Details", Dispositions: []work.FindingDisposition{&work.RepairRequired{}}}}, Decision: &work.AbortedReview{At: at, Reason: "Operator stopped"}}, reflect.TypeFor[work.ReviewStep]()},
		{"approved", &work.ApprovedReview{At: at}, reflect.TypeFor[work.ManualAssessment]()},
		{"requested_changes", &work.RequestedChanges{At: at}, reflect.TypeFor[work.ManualAssessment]()},
		{"aborted", &work.AbortedReview{At: at, Reason: "Stopped"}, reflect.TypeFor[work.ManualAssessment]()},
		{"running", &work.RunningProcess{}, reflect.TypeFor[work.ProcessResult]()},
		{"exited", &work.ExitedProcess{At: at}, reflect.TypeFor[work.ProcessResult]()},
		{"interrupted", &work.InterruptedProcess{At: at, Reason: "Unknown outcome", Trigger: "inspect"}, reflect.TypeFor[work.ProcessResult]()},
		{"start_failed", &work.StartFailedProcess{At: at, Reason: "No executable"}, reflect.TypeFor[work.ProcessResult]()},
		{"fresh", &work.FreshExecution{FallbackReason: "No matching session"}, reflect.TypeFor[work.ExecutionLaunch]()},
		{"resumed", &work.ResumedExecution{From: work.ExecutionRef{Phase: 1}}, reflect.TypeFor[work.ExecutionLaunch]()},
		{"code", &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: "R1", Tree: "T1"}, RetainedRef: "refs/orpheus/R1"}, reflect.TypeFor[work.Output]()},
		{"reused", &work.ReusedOutput{Input: work.OutputRef{Phase: 1}}, reflect.TypeFor[work.Output]()},
		{"repair_required", &work.RepairRequired{}, reflect.TypeFor[work.FindingDisposition]()},
		{"promoted", &work.PromotedFinding{At: at}, reflect.TypeFor[work.FindingDisposition]()},
		{"waived", &work.WaivedFinding{Waiver: work.Waiver{At: at, Reason: "Accept risk"}}, reflect.TypeFor[work.FindingDisposition]()},
		{"dismissed", &work.DismissedFinding{Waiver: work.Waiver{At: at, Reason: "Not applicable"}}, reflect.TypeFor[work.FindingDisposition]()},
		{"downgraded", &work.DowngradedFinding{Waiver: work.Waiver{At: at, Reason: "Advisory"}}, reflect.TypeFor[work.FindingDisposition]()},
		{"addressed", &work.AddressedFinding{Waiver: work.Waiver{At: at, Reason: "Fixed manually"}}, reflect.TypeFor[work.FindingDisposition]()},
		{"pull_request_target", &work.PullRequestTarget{}, reflect.TypeFor[work.PublicationTarget]()},
		{"direct_merge_target", &work.DirectMergeTarget{}, reflect.TypeFor[work.PublicationTarget]()},
		{"pull_request_delivery", &work.PullRequestDelivery{ObservedAt: at}, reflect.TypeFor[work.Delivery]()},
		{"direct_delivery", &work.DirectDelivery{ObservedAt: at}, reflect.TypeFor[work.Delivery]()},
		{"worktree_removed", &work.WorktreeRemoved{At: at, Evidence: "Removed"}, reflect.TypeFor[work.CleanupObservation]()},
		{"worktree_retained", &work.WorktreeRetained{At: at, Reason: "Dirty", Evidence: "Refused"}, reflect.TypeFor[work.CleanupObservation]()},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			dec := stateDecoder{version: formatVersion}
			encoded, err := encodeAlternative(reflect.ValueOf(tc.value))
			require.NoError(t, err)
			require.Equal(t, "kind", encoded.Content[0].Value)
			assert.Equal(t, tc.kind, encoded.Content[1].Value)
			into := reflect.New(tc.family).Elem()
			require.NoError(t, dec.decodeValue(encoded, into))
			assert.Equal(t, tc.value, into.Interface())
			encoded.Content[1].Value = "unknown_kind"
			require.ErrorContains(t, dec.decodeValue(encoded, into), "unsupported")
			encoded.Content[1].Value = "worktree_removed"
			if tc.family != reflect.TypeFor[work.CleanupObservation]() {
				require.ErrorContains(t, dec.decodeValue(encoded, into), "unsupported")
			}
		})
	}
}

func TestWorkflowCodecRejectsAmbiguousMappingsAndPreservesOptionalIndexes(t *testing.T) {
	dec := stateDecoder{version: formatVersion}
	for _, text := range []string{
		"{phase: 0, phase: 1}",
		"{phase: 0, unknown: first, unknown: second}",
		"{phase: 0, step: -1, branch_sync: invalid}",
		"{phase: &alias 0, step: *alias}",
	} {
		var doc yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(text), &doc))
		var into work.ExecutionRef
		require.Error(t, dec.decodeValue(doc.Content[0], reflect.ValueOf(&into).Elem()))
	}
	for _, text := range []string{"{kind: running}", "{kind: running, value: null}", "{kind: running, value: {}, ignored: true, ignored: false}"} {
		var doc yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(text), &doc))
		var into work.ProcessResult
		require.Error(t, dec.decodeValue(doc.Content[0], reflect.ValueOf(&into).Elem()))
	}
	for _, tc := range []struct {
		text    string
		present bool
	}{{"{phase: 0}", false}, {"{phase: 0, step: null}", false}, {"{phase: 0, step: 0}", true}} {
		var doc yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(tc.text), &doc))
		var into work.ExecutionRef
		require.NoError(t, dec.decodeValue(doc.Content[0], reflect.ValueOf(&into).Elem()))
		if tc.present {
			require.NotNil(t, into.Step)
			assert.Zero(t, *into.Step)
		} else {
			assert.Nil(t, into.Step)
		}
		assert.Nil(t, into.BranchSync)
	}
}

func TestWorkflowCodecDecodesWithoutConfigAndRoundTripsConfig(t *testing.T) {
	const legacyYAML = `format_version: 4
state:
  version: 2
  repository_id: alpha
  task_id: op-1
  workflows:
    - reset_requested_at: null
      experiments: null
      publication: null
      review_contracts: null
      threads: null
      phases:
        - kind: preparation
          value:
            reset_target: null
            context:
              directory: /fixture/worktree
              task_branch: orpheus/op-1
              checkpoint_ref: refs/orpheus/baselines/alpha/op-1/0
              baseline:
                commit: abc123
                tree: tree123
            established_at: 2026-01-01T12:00:00Z
`
	decoded, err := Decode([]byte(legacyYAML))
	require.NoError(t, err)
	require.Len(t, decoded.Workflows, 1)
	assert.Equal(t, work.WorkflowConfig{}, decoded.Workflows[0].Config)
	assert.Equal(t, work.WorkDirectoryWorktree, decoded.Workflows[0].Config.EffectiveWorkDirectory())
	assert.False(t, decoded.Workflows[0].Config.IsRepoRoot())

	decoded.Workflows[0].Config = work.WorkflowConfig{
		WorkDirectory:  work.WorkDirectoryRepoRoot,
		Implementer:    "custom",
		ReviewPipeline: "strict",
	}
	encoded, err := Encode(decoded)
	require.NoError(t, err)
	reloaded, err := Decode(encoded)
	require.NoError(t, err)
	assert.Equal(t, decoded.Workflows[0].Config, reloaded.Workflows[0].Config)
}

func TestWorkflowCodecDecodesLegacyReviewPolicyAndRejectsMalformedRecords(t *testing.T) {
	const legacyHandoffYAML = `format_version: 4
state:
  version: 5
  repository_id: alpha
  task_id: op-1
  workflows:
    - reset_requested_at: null
      experiments: null
      publication: null
      threads: null
      review_contracts:
        - pipeline_key: standard
          slots:
            - kind: check
              config_key: check
              repair_assessment: false
            - kind: agent_review
              config_key: ai-review
              repair_assessment: false
            - kind: manual
              config_key: manual
              repair_assessment: false
      phases:
        - kind: preparation
          value:
            reset_target: null
            context:
              directory: /fixture/worktree
              task_branch: orpheus/op-1
              checkpoint_ref: refs/orpheus/baselines/alpha/op-1/0
              baseline:
                commit: base111
                tree: basetree
            established_at: 2026-01-01T12:00:00Z
        - kind: implementation
          value:
            requirements: Implement task
            execution:
              agent: coder
              harness: codex
              model: fixture-model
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
                retained_ref: refs/orpheus/revisions/alpha/op-1/0/1/output
            completion:
              commit_subject: "feat: implement"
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
            repair_budget_stops:
              - at: 2026-01-01T12:06:00Z
                used: 4
                maximum: 4
            agent_handoff:
              at: 2026-01-01T12:06:00Z
              reviewer_step: 1
              manual_step: 2
              builtin_manual: false
            steps:
              - kind: check
                value:
                  slot: 0
                  command: "make check"
                  result:
                    exit_code: 0
                    finished_at: 2026-01-01T12:04:00Z
              - kind: agent_review
                value:
                  slot: 1
                  requires_verdict: true
                  checkout_verified_at: 2026-01-01T12:05:30Z
                  verdict:
                    decision: send-back
                    at: 2026-01-01T12:05:00Z
                  execution:
                    agent: reviewer
                    harness: codex
                    model: fixture-model
                    started_at: 2026-01-01T12:04:30Z
                    launch:
                      kind: fresh
                      value:
                        fallback_reason: ""
                    process:
                      kind: exited
                      value:
                        at: 2026-01-01T12:05:30Z
                        code: 0
              - kind: manual_review
                value:
                  slot: 2
                  decision:
                    kind: approved
                    value:
                      at: 2026-01-01T12:07:00Z
`
	t.Run("legacy handoff without reviewer_step or limit_decision", func(t *testing.T) {
		decoded, err := Decode([]byte(legacyHandoffYAML))
		require.NoError(t, err)
		phase := decoded.Workflows[0].Phases[2].(*work.ReviewPhase)
		require.Len(t, phase.RepairBudgetStops, 1)
		assert.Equal(t, 1, phase.RepairBudgetStops[0].ReviewerStep)
		agent := phase.Steps[1].(*work.AgentReviewStep)
		require.NotNil(t, agent.LimitDecision)
		assert.Equal(t, work.LimitManual, agent.LimitDecision.Route)
		assert.Equal(t, phase.AgentHandoff.At, agent.LimitDecision.At)

		encoded, err := Encode(decoded)
		require.NoError(t, err)
		reloaded, err := Decode(encoded)
		require.NoError(t, err)
		assert.Equal(t, decoded, reloaded)
	})

	t.Run("legacy cap stop without reviewer_step or agent_handoff skips later incompatible reviewers", func(t *testing.T) {
		doc := mustParseYAMLMap(t, legacyHandoffYAML)
		review := mustLegacyReviewMap(t, doc)
		delete(review, "agent_handoff")
		steps := review["steps"].([]any)
		// Append adversarial AgentReviewStep candidates after step 1 (verified send-back at 12:05:30, stop.At = 12:06:00):
		// - step 2: approved before stop.At (wrong verdict)
		// - step 3: send-back before stop.At with execution_failure (not a verified send-back)
		// - step 4: verified send-back after stop.At (post-dates stop.At)
		steps = append(steps[:2],
			legacyAgentReviewStepMap("approve", "2026-01-01T12:05:35Z", "2026-01-01T12:05:45Z", "2026-01-01T12:05:45Z", ""),
			legacyAgentReviewStepMap("send-back", "2026-01-01T12:05:46Z", "2026-01-01T12:05:50Z", "2026-01-01T12:05:55Z", "output stream failed"),
			legacyAgentReviewStepMap("send-back", "2026-01-01T12:06:30Z", "2026-01-01T12:07:00Z", "2026-01-01T12:07:00Z", ""),
		)
		review["steps"] = steps
		raw, err := yaml.Marshal(doc)
		require.NoError(t, err)

		decoded, err := Decode(raw)
		require.NoError(t, err)
		phase := decoded.Workflows[0].Phases[2].(*work.ReviewPhase)
		require.Len(t, phase.RepairBudgetStops, 1)
		assert.Equal(t, 1, phase.RepairBudgetStops[0].ReviewerStep)
		assert.Nil(t, phase.AgentHandoff)
		assert.Nil(t, phase.Steps[1].(*work.AgentReviewStep).LimitDecision)
	})

	t.Run("explicit null limit_decision with agent_handoff is rejected", func(t *testing.T) {
		doc := mustParseYAMLMap(t, legacyHandoffYAML)
		review := mustLegacyReviewMap(t, doc)
		steps := review["steps"].([]any)
		agentValue := steps[1].(map[string]any)["value"].(map[string]any)
		agentValue["limit_decision"] = nil
		raw, err := yaml.Marshal(doc)
		require.NoError(t, err)

		_, err = Decode(raw)
		require.ErrorContains(t, err, "agent review handoff requires a direct manual limit decision")
	})

	t.Run("reviewer_step requires an explicit integer and preserves explicit zero", func(t *testing.T) {
		dec := stateDecoder{version: formatVersion}
		for _, invalid := range []string{"null", "0.0", `"0"`} {
			t.Run(invalid, func(t *testing.T) {
				node := invalidAddressNode(t, []string{"reviewer_step"}, "reviewer_step", invalid)
				var stop work.RepairBudgetStop
				require.ErrorContains(t, dec.decodeValue(&node, reflect.ValueOf(&stop).Elem()), "requires an explicit integer")
			})
		}
		zero, err := encodeValue(reflect.ValueOf(work.RepairBudgetStop{}))
		require.NoError(t, err)
		var decoded work.RepairBudgetStop
		require.NoError(t, dec.decodeValue(zero, reflect.ValueOf(&decoded).Elem()), "explicit zero is a real address")
		assert.Equal(t, work.RepairBudgetStop{ReviewerStep: 0}, decoded)
	})

	t.Run("explicit reviewer_step is not overwritten by legacy backfill", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			step int
			want string
		}{
			{name: "negative", step: -1, want: "repair budget stop requires a valid reviewer attempt"},
			{name: "explicit zero targeting check step", step: 0, want: "repair budget stop requires a verified reviewer send-back"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				doc := mustParseYAMLMap(t, legacyHandoffYAML)
				review := mustLegacyReviewMap(t, doc)
				stops := review["repair_budget_stops"].([]any)
				stops[0].(map[string]any)["reviewer_step"] = tc.step
				raw, err := yaml.Marshal(doc)
				require.NoError(t, err)

				_, err = Decode(raw)
				require.ErrorContains(t, err, tc.want)
			})
		}
	})

	t.Run("omitted reviewer_step without a verified send-back never attaches to step zero", func(t *testing.T) {
		doc := mustParseYAMLMap(t, legacyHandoffYAML)
		review := mustLegacyReviewMap(t, doc)
		delete(review, "agent_handoff")
		steps := review["steps"].([]any)
		// Step 0 is CheckStep and step 1 is an approved AgentReviewStep; neither is a verified send-back.
		review["steps"] = []any{
			steps[0],
			legacyAgentReviewStepMap("approve", "2026-01-01T12:04:30Z", "2026-01-01T12:05:00Z", "2026-01-01T12:05:30Z", ""),
		}
		raw, err := yaml.Marshal(doc)
		require.NoError(t, err)

		_, err = Decode(raw)
		require.ErrorContains(t, err, "repair budget stop requires a valid reviewer attempt")
		history := document{inspectHistory: true}
		require.ErrorContains(t, yaml.Unmarshal(raw, &history), "repair budget stop requires a valid reviewer attempt", "inspection must not relax format-4 validation")
	})
}

func TestWorkflowCodecDecodesLegacyPublicationFieldEdgeCases(t *testing.T) {
	t.Run("maps PR operation pr_creation_started_at and input.code on format 2 and 3", func(t *testing.T) {
		const raw = `target:
  kind: pull_request_target
  value: {draft: true}
input:
  code:
    code_identity: {commit: in111, tree: intree}
    retained_ref: refs/orpheus/in111
  provenance: reviewed_output
operation:
  started_at: 2026-01-01T12:05:00Z
  ref: refs/orpheus/public/pr
  public: {commit: pub111, tree: intree}
  pr_creation_started_at: 2026-01-01T12:05:10Z
`
		for _, ver := range []int{2, 3} {
			var doc yaml.Node
			require.NoError(t, yaml.Unmarshal([]byte(raw), &doc))
			var got work.PublicationPhase
			require.NoError(t, stateDecoder{version: ver}.decodeValue(doc.Content[0], reflect.ValueOf(&got).Elem()))
			assert.Equal(t, work.CodeIdentity{Commit: "in111", Tree: "intree"}, got.Input.CodeIdentity)
			assert.Equal(t, "refs/orpheus/in111", got.Input.RetainedRef)
			require.NotNil(t, got.Packaging)
			assert.Equal(t, "refs/orpheus/public/pr", got.Packaging.Ref)
			require.NotNil(t, got.Packaging.Public)
			assert.Equal(t, "pub111", got.Packaging.Public.Commit)
			require.NotNil(t, got.PRCreationStartedAt)
			assert.Equal(t, time.Date(2026, 1, 1, 12, 5, 10, 0, time.UTC), *got.PRCreationStartedAt)
		}
	})

	t.Run("maps same-phase direct_sync plus invalidated integration to Sync 0 and cross-phase integration to Sync -1", func(t *testing.T) {
		const samePhase = `target:
  kind: direct_merge_target
  value: {}
direct_sync:
  started_at: 2026-01-01T12:05:10Z
  source: {commit: pub111, tree: intree}
  destination: {remote: origin, branch: main, commit: dest111}
  result: {commit: sync111, tree: synctree}
integration:
  started_at: 2026-01-01T12:05:20Z
  result: {commit: sync111, tree: synctree}
  invalidated_at: 2026-01-01T12:05:30Z
`
		var doc yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(samePhase), &doc))
		var got work.PublicationPhase
		require.NoError(t, stateDecoder{version: 3}.decodeValue(doc.Content[0], reflect.ValueOf(&got).Elem()))
		require.Len(t, got.DirectSyncs, 1)
		require.Len(t, got.Integrations, 1)
		assert.Equal(t, 0, got.Integrations[0].Sync)
		require.NotNil(t, got.Integrations[0].InvalidatedAt)
		assert.Equal(t, time.Date(2026, 1, 1, 12, 5, 30, 0, time.UTC), *got.Integrations[0].InvalidatedAt)

		const crossPhase = `target:
  kind: direct_merge_target
  value: {}
integration:
  started_at: 2026-01-01T12:05:20Z
  result: {commit: sync111, tree: synctree}
`
		var doc2 yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(crossPhase), &doc2))
		var got2 work.PublicationPhase
		require.NoError(t, stateDecoder{version: 3}.decodeValue(doc2.Content[0], reflect.ValueOf(&got2).Elem()))
		assert.Empty(t, got2.DirectSyncs)
		require.Len(t, got2.Integrations, 1)
		assert.Equal(t, -1, got2.Integrations[0].Sync)
	})

	t.Run("rejects malformed legacy publication nodes", func(t *testing.T) {
		for name, raw := range map[string]string{
			"non-mapping input":                 "input: scalar\n",
			"non-mapping operation":             "operation: scalar\n",
			"non-mapping integration":           "integration: scalar\n",
			"invalid operation timestamp":       "operation: {started_at: not-a-time}\n",
			"invalid pr_creation_started_at":    "operation: {pr_creation_started_at: not-a-time}\n",
			"invalid integration invalidatedAt": "integration: {invalidated_at: not-a-time}\n",
		} {
			t.Run(name, func(t *testing.T) {
				var doc yaml.Node
				require.NoError(t, yaml.Unmarshal([]byte(raw), &doc))
				var got work.PublicationPhase
				require.Error(t, stateDecoder{version: 3}.decodeValue(doc.Content[0], reflect.ValueOf(&got).Elem()))
			})
		}
	})
}

func legacyAgentReviewStepMap(decision, startedAt, verdictAt, finishedAt, failureReason string) map[string]any {
	value := map[string]any{
		"slot":                 1,
		"requires_verdict":     true,
		"checkout_verified_at": finishedAt,
		"verdict": map[string]any{
			"decision": decision,
			"at":       verdictAt,
		},
		"execution": map[string]any{
			"agent":      "reviewer",
			"harness":    "codex",
			"model":      "fixture-model",
			"started_at": startedAt,
			"launch": map[string]any{
				"kind":  "fresh",
				"value": map[string]any{"fallback_reason": ""},
			},
			"process": map[string]any{
				"kind": "exited",
				"value": map[string]any{
					"at":   finishedAt,
					"code": 0,
				},
			},
		},
	}
	if failureReason != "" {
		value["execution_failure"] = map[string]any{
			"at":     finishedAt,
			"reason": failureReason,
		}
	}
	return map[string]any{
		"kind":  "agent_review",
		"value": value,
	}
}

func mustParseYAMLMap(t *testing.T, text string) map[string]any {
	t.Helper()
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(text), &doc))
	return doc
}

func mustLegacyReviewMap(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	state := doc["state"].(map[string]any)
	workflows := state["workflows"].([]any)
	phases := workflows[0].(map[string]any)["phases"].([]any)
	return phases[2].(map[string]any)["value"].(map[string]any)
}
