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
	} {
		t.Run(reflect.TypeOf(tc.value).Name(), func(t *testing.T) {
			for _, required := range tc.fields {
				for _, invalid := range []string{"omitted", "null", "0.0", `"0"`} {
					t.Run(required+"/"+invalid, func(t *testing.T) {
						node := invalidAddressNode(t, tc.fields, required, invalid)
						into := reflect.New(reflect.TypeOf(tc.value)).Elem()
						require.ErrorContains(t, decodeValue(&node, into), "requires an explicit integer")
					})
				}
			}
			zero, err := encodeValue(reflect.ValueOf(tc.value))
			require.NoError(t, err)
			into := reflect.New(reflect.TypeOf(tc.value)).Elem()
			require.NoError(t, decodeValue(zero, into), "explicit zero is a real address")
			assert.Equal(t, tc.value, into.Interface())
		})
	}
}

func TestRequiredWholeReferencesCannotDecodeOmissionAsZeroAddress(t *testing.T) {
	for _, tc := range []struct {
		value any
		field string
	}{
		{work.ExternalReviewPhase{}, "publication"},
		{work.ReusedOutput{}, "input"},
		{work.ResumedExecution{}, "from"},
		{work.PublicationPhase{}, "review"},
		{work.ReviewScope{}, "output"},
	} {
		t.Run(reflect.TypeOf(tc.value).Name(), func(t *testing.T) {
			for _, text := range []string{"{}", "{" + tc.field + ": null}"} {
				var node yaml.Node
				require.NoError(t, yaml.Unmarshal([]byte(text), &node))
				into := reflect.New(reflect.TypeOf(tc.value)).Elem()
				require.Error(t, decodeValue(node.Content[0], into))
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
		{"publication", &work.PublicationPhase{Review: work.ReviewRef{Phase: 2}, Target: &work.PullRequestTarget{}}, reflect.TypeFor[work.Phase]()},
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
			encoded, err := encodeAlternative(reflect.ValueOf(tc.value))
			require.NoError(t, err)
			require.Equal(t, "kind", encoded.Content[0].Value)
			assert.Equal(t, tc.kind, encoded.Content[1].Value)
			into := reflect.New(tc.family).Elem()
			require.NoError(t, decodeValue(encoded, into))
			assert.Equal(t, tc.value, into.Interface())
			encoded.Content[1].Value = "unknown_kind"
			require.ErrorContains(t, decodeValue(encoded, into), "unsupported")
			encoded.Content[1].Value = "worktree_removed"
			if tc.family != reflect.TypeFor[work.CleanupObservation]() {
				require.ErrorContains(t, decodeValue(encoded, into), "unsupported")
			}
		})
	}
}

func TestWorkflowCodecRejectsAmbiguousMappingsAndPreservesOptionalIndexes(t *testing.T) {
	for _, text := range []string{
		"{phase: 0, phase: 1}",
		"{phase: 0, unknown: first, unknown: second}",
		"{phase: 0, step: -1, branch_sync: invalid}",
		"{phase: &alias 0, step: *alias}",
	} {
		var doc yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(text), &doc))
		var into work.ExecutionRef
		require.Error(t, decodeValue(doc.Content[0], reflect.ValueOf(&into).Elem()))
	}
	for _, text := range []string{"{kind: running}", "{kind: running, value: null}", "{kind: running, value: {}, ignored: true, ignored: false}"} {
		var doc yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(text), &doc))
		var into work.ProcessResult
		require.Error(t, decodeValue(doc.Content[0], reflect.ValueOf(&into).Elem()))
	}
	for _, tc := range []struct {
		text    string
		present bool
	}{{"{phase: 0}", false}, {"{phase: 0, step: null}", false}, {"{phase: 0, step: 0}", true}} {
		var doc yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(tc.text), &doc))
		var into work.ExecutionRef
		require.NoError(t, decodeValue(doc.Content[0], reflect.ValueOf(&into).Elem()))
		if tc.present {
			require.NotNil(t, into.Step)
			assert.Zero(t, *into.Step)
		} else {
			assert.Nil(t, into.Step)
		}
		assert.Nil(t, into.BranchSync)
	}
}

func TestWorkflowCodecDecodesLegacyFormat3WithoutConfigAndRoundTripsConfig(t *testing.T) {
	const legacyYAML = `format_version: 3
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
