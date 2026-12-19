// Package status projects local task snapshots into operator-facing status groups.
package status

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hea3ven/orpheus/internal/readiness"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/workflow"
)

// GroupID identifies an M4 local status projection group.
type GroupID string

const (
	// GroupNeedsAttention contains tasks that need human correction or retry.
	GroupNeedsAttention GroupID = "needs_attention"

	// GroupWorking contains in-progress items with a currently running attached run.
	GroupWorking GroupID = "working"

	// GroupIdle contains in-progress items with no active attached run.
	GroupIdle GroupID = "idle"

	// GroupInReview contains non-closed items ready for human review.
	GroupInReview GroupID = "in_review"

	// GroupReadyToRun contains items Orpheus' local readiness policy considers ready.
	GroupReadyToRun GroupID = "ready_to_run"

	// GroupBlocked contains items blocked by task-source status or readiness gates.
	GroupBlocked GroupID = "blocked"

	// GroupDoneClosed contains closed backend items.
	GroupDoneClosed GroupID = "done_closed"
	// GroupCancelled contains terminal items retired without completion.
	GroupCancelled GroupID = "cancelled"
)

// Entry is one task in a status group.
type Entry struct {
	Repository     task.Repository
	Task           task.Task
	Detail         string
	SemanticDetail Detail
	EpicProgress   Detail
}

// DetailKind identifies the machine-readable reason behind an entry detail.
type DetailKind string

const (
	DetailNone DetailKind = ""

	DetailClosed                         DetailKind = "closed"
	DetailPullRequest                    DetailKind = "pull_request"
	DetailUnexpectedPRURL                DetailKind = "unexpected_pr_url"
	DetailPRClosedUnmerged               DetailKind = "pr_closed_unmerged"
	DetailSyncConflictRecovery           DetailKind = "sync_conflict_recovery"
	DetailLocalReview                    DetailKind = "local_review"
	DetailImplementationOutputPending    DetailKind = "implementation_output_pending"
	DetailReviewRunning                  DetailKind = "review_running"
	DetailReviewContinuation             DetailKind = "review_continuation"
	DetailReviewCheckoutRecovery         DetailKind = "review_checkout_recovery"
	DetailReviewManualStep               DetailKind = "review_manual_step"
	DetailReviewDecisionLost             DetailKind = "review_decision_lost"
	DetailReviewDecisionRequired         DetailKind = "review_decision_required"
	DetailReviewDecisionPaused           DetailKind = "review_decision_paused"
	DetailReviewFollowUpReady            DetailKind = "review_follow_up_ready"
	DetailReviewBudgetSpent              DetailKind = "review_budget_spent"
	DetailReviewFindings                 DetailKind = "review_findings"
	DetailReviewAborted                  DetailKind = "review_aborted"
	DetailReviewFailed                   DetailKind = "review_failed"
	DetailReviewInterrupted              DetailKind = "review_interrupted"
	DetailReviewPassed                   DetailKind = "review_passed"
	DetailPublicationRecovery            DetailKind = "publication_recovery"
	DetailPublicationAuthorized          DetailKind = "publication_authorized"
	DetailFinalizationPending            DetailKind = "finalization_pending"
	DetailReviewUnknownState             DetailKind = "review_unknown_state"
	DetailNoRun                          DetailKind = "no_run"
	DetailRunRunning                     DetailKind = "run_running"
	DetailRunFailed                      DetailKind = "run_failed"
	DetailRunInterrupted                 DetailKind = "run_interrupted"
	DetailRunIncomplete                  DetailKind = "run_incomplete"
	DetailRunUnknownState                DetailKind = "run_unknown_state"
	DetailLifecycleRunConflict           DetailKind = "lifecycle_run_conflict"
	DetailParentMissing                  DetailKind = "parent_missing"
	DetailParentNotEpic                  DetailKind = "parent_not_epic"
	DetailParentNotReady                 DetailKind = "parent_not_ready"
	DetailMissingExternalRef             DetailKind = "missing_external_ref"
	DetailWrongPRTarget                  DetailKind = "wrong_pr_target"
	DetailWrongLocalTarget               DetailKind = "wrong_local_target"
	DetailFinalizedButOpen               DetailKind = "finalized_but_open"
	DetailMissingDependency              DetailKind = "missing_dependency"
	DetailMissingDependencies            DetailKind = "missing_dependencies"
	DetailDependencyDetailsMissing       DetailKind = "dependency_details_missing"
	DetailRelationshipContextUnavailable DetailKind = "relationship_context_unavailable"
	DetailBlockedDependency              DetailKind = "blocked_dependency"
	DetailBlockedDependencies            DetailKind = "blocked_dependencies"
	DetailUnknownTaskStatus              DetailKind = "unknown_task_status"
	DetailEpicProgress                   DetailKind = "epic_progress"
)

// Detail carries compact-rendering inputs without requiring CLI prose parsing.
type Detail struct {
	Kind       DetailKind
	URL        string
	ID         string
	IDs        []string
	Attempt    int
	State      string
	Step       string
	Count      int
	Completed  int
	Cancelled  int
	Incomplete bool
	Total      int
}

// Group is an ordered collection of status entries.
type Group struct {
	ID      GroupID
	Title   string
	Entries []Entry
}

// Projection is the M4 local action-queue view.
type Projection struct {
	Groups []Group
}

// RunStateIndex contains the latest Orpheus run attempt by repository/task key.
type RunStateIndex map[string]taskstate.RunAttempt

// LocalTaskState contains local Orpheus facts used by status projection.
type LocalTaskState struct {
	Workflow           *workflow.View
	LatestRun          *taskstate.RunAttempt
	Runs               []taskstate.RunAttempt
	GitFacts           *taskstate.GitFacts
	LatestReview       *taskstate.ReviewAttempt
	Finalization       taskstate.Finalization
	ExpectedTargets    *tasktarget.ExpectedTargets
	ActiveSyncConflict *taskstate.SyncConflictOperation
}

// LocalTaskStateIndex contains local Orpheus facts by repository/task key.
type LocalTaskStateIndex map[string]LocalTaskState

type readinessState string

const (
	readinessReady     readinessState = "ready"
	readinessAttention readinessState = "needs_attention"
	readinessWorking   readinessState = "working"
	readinessIdle      readinessState = "idle"
	readinessBlocked   readinessState = "blocked"
	readinessReview    readinessState = "in_review"
	readinessDone      readinessState = "done"
	readinessCancelled readinessState = "cancelled"
)

type policyResult struct {
	state          readinessState
	detail         string
	semanticDetail Detail
}

type epicChildProgress struct {
	Completed     int
	Cancelled     int
	ObservedTotal int
	DeclaredTotal int
}

// Project builds the local-only status projection from task aggregation snapshots.
func Project(snapshot task.SnapshotResult) Projection {
	return ProjectWithRunStates(snapshot, nil)
}

// ProjectWithRunStates builds the status projection using latest run attempts.
func ProjectWithRunStates(snapshot task.SnapshotResult, runStates RunStateIndex) Projection {
	return ProjectWithLocalTaskStates(state.Paths{}, snapshot, localTaskStatesFromRunStates(runStates))
}

// ProjectWithLocalTaskStates builds the status projection using local Orpheus task-state facts.
func ProjectWithLocalTaskStates(paths state.Paths, snapshot task.SnapshotResult, localStates LocalTaskStateIndex) Projection {
	projection := Projection{Groups: []Group{
		{ID: GroupNeedsAttention, Title: "Needs attention"},
		{ID: GroupInReview, Title: "Reviewing"},
		{ID: GroupWorking, Title: "Working"},
		{ID: GroupIdle, Title: "Idle"},
		{ID: GroupReadyToRun, Title: "Ready to run"},
		{ID: GroupBlocked, Title: "Blocked"},
		{ID: GroupDoneClosed, Title: "Done / closed"},
		{ID: GroupCancelled, Title: "Cancelled"},
	}}

	for _, repoSnapshot := range snapshot.Repositories {
		projectRepository(paths, &projection, repoSnapshot, localStates)
	}
	return projection
}

// RunStateKey returns the stable lookup key for RunStateIndex.
func RunStateKey(repoID, taskID string) string {
	return repoID + "\x00" + taskID
}

// LocalTaskStateCandidates returns task IDs whose persisted local state can
// affect their status projection. Callers should use this after inventorying
// local state so tasks without persisted state never require an individual read.
func LocalTaskStateCandidates(snapshot task.RepositorySnapshot) map[string]bool {
	repository, tasks := snapshot.Repository, snapshot.Tasks
	index := newRepositoryIndex(append(append([]task.Task(nil), snapshot.RelationshipTasks...), tasks...))
	candidates := make(map[string]bool)
	for _, taskItem := range tasks {
		if localTaskStateCanAffectProjection(repository, taskItem, index) {
			candidates[taskItem.ID] = true
		}
	}
	return candidates
}

func localTaskStateCanAffectProjection(
	repository task.Repository,
	taskItem task.Task,
	index map[string]task.Task,
) bool {
	metadata := taskItem.OrpheusMetadata()
	if taskItem.Status.Terminal() {
		return false
	}
	if metadata.HasPRURL && strings.TrimSpace(metadata.PRURL) != "" {
		return true
	}

	if metadata.HasBranch && strings.TrimSpace(metadata.Branch) != "" &&
		metadata.HasWorktree && strings.TrimSpace(metadata.Worktree) != "" {
		return true
	}

	switch taskItem.Status {
	case task.StatusInProgress:
		return true
	case task.StatusOpen:
		return readiness.EvaluateInitialReadiness(repository, taskItem, index, nil).Ready()
	default:
		return false
	}
}

func projectRepository(paths state.Paths, projection *Projection, repoSnapshot task.RepositorySnapshot, localStates LocalTaskStateIndex) {
	index := newRepositoryIndex(append(append([]task.Task(nil), repoSnapshot.RelationshipTasks...), repoSnapshot.Tasks...))
	context := make([]task.Task, 0, len(index))
	for _, item := range index {
		context = append(context, item)
	}
	progressByEpic := epicChildProgressByParent(context)
	relationshipFailures := relationshipContextFailureIndex(repoSnapshot.RelationshipContextFailures)
	for _, taskItem := range repoSnapshot.Tasks {
		result := classify(
			paths,
			repoSnapshot.Repository,
			taskItem,
			index,
			localTaskStateFor(localStates, repoSnapshot.Repository.ID, taskItem.ID),
			relationshipFailures[strings.TrimSpace(taskItem.ID)],
		)
		epicProgress := Detail{}
		if taskItem.IssueType == task.IssueTypeEpic {
			epicProgress = epicProgressDetail(progressByEpic[strings.TrimSpace(taskItem.ID)])
			epicProgress.Incomplete = slices.Contains(repoSnapshot.IncompleteEpicIDs, taskItem.ID)
		}
		projection.add(groupForState(result.state), taskEntry(repoSnapshot.Repository, taskItem, result, epicProgress))
	}
}

func classify(
	paths state.Paths,
	repository task.Repository,
	taskItem task.Task,
	index map[string]task.Task,
	localState *LocalTaskState,
	relationshipFailures []task.RelationshipContextFailure,
) policyResult {
	metadata := taskItem.OrpheusMetadata()
	latestRun := latestRunFrom(localState)
	if taskItem.Status == task.StatusClosed {
		return newPolicyResult(readinessDone, "closed", Detail{Kind: DetailClosed})
	}
	if taskItem.Status == task.StatusCancelled {
		return newPolicyResult(readinessCancelled, "cancelled", Detail{})
	}
	if localState != nil && localState.ActiveSyncConflict != nil && localState.ActiveSyncConflict.Phase == taskstate.SyncConflictPhaseUnresolved {
		return classifySyncConflictRecovery(localState.ActiveSyncConflict)
	}
	if taskItem.Status == task.StatusOpen && latestRun != nil && (localState == nil || localState.Workflow == nil) {
		return newPolicyResult(readinessAttention, lifecycleRunConflictText(*latestRun), lifecycleRunConflictDetail(*latestRun))
	}
	if result, ok := classifyRetainedWorkflow(taskItem.Status, localState); ok {
		return result
	}
	if result, ok := classifyUnexpectedPRURL(metadata); ok {
		return result
	}
	expectedTargets := expectedTargetsFrom(localState)
	taskTarget := taskTargetFrom(localState)
	if result, ok := classifyExpectedReviewReady(expectedTargets, taskItem, taskTarget, latestRun, localState); ok {
		return result
	}
	if taskItem.Status == task.StatusInProgress && latestRun != nil && latestRun.Status == taskstate.RunStatusRunning {
		return classifyInProgress(latestRun)
	}
	if pre, blocked := readiness.EvaluatePreconditions(repository, taskItem, index, relationshipFailures); blocked {
		return policyResultFromInitialReadiness(taskItem.ID, pre)
	}
	if result, ok := classifyUnexpectedCompletionTarget(paths, repository, taskItem, taskTarget, latestRun); ok {
		return result
	}

	if taskItem.Status == task.StatusInProgress {
		return classifyInProgress(latestRun)
	}
	return classifyOpenOrUnknownTask(repository, taskItem, index, latestRun, relationshipFailures)
}

func classifyUnexpectedPRURL(metadata task.OrpheusMetadata) (policyResult, bool) {
	url := strings.TrimSpace(metadata.PRURL)
	if !metadata.HasPRURL || url == "" {
		return policyResult{}, false
	}
	return newPolicyResult(
		readinessAttention,
		fmt.Sprintf("unexpected %s=%s without local workflow history; inspect or clear the metadata before continuing", task.MetadataPRURL, url),
		Detail{Kind: DetailUnexpectedPRURL, URL: url},
	), true
}

func classifySyncConflictRecovery(operation *taskstate.SyncConflictOperation) policyResult {
	detail := "unresolved sync conflict recovery; inspect the checkout before retrying task run or task sync"
	if reason := strings.TrimSpace(operation.Reason); reason != "" {
		detail = "unresolved sync conflict recovery: " + reason
	}
	return newPolicyResult(readinessAttention, detail, Detail{Kind: DetailSyncConflictRecovery})
}

func relationshipContextFailureIndex(
	failures []task.RelationshipContextFailure,
) map[string][]task.RelationshipContextFailure {
	index := make(map[string][]task.RelationshipContextFailure, len(failures))
	for _, failure := range failures {
		failure.TaskID = strings.TrimSpace(failure.TaskID)
		if failure.TaskID == "" {
			continue
		}
		failure.ReferenceID = strings.TrimSpace(failure.ReferenceID)
		index[failure.TaskID] = append(index[failure.TaskID], failure)
	}
	return index
}

func classifyOpenOrUnknownTask(
	repository task.Repository,
	taskItem task.Task,
	index map[string]task.Task,
	latestRun *taskstate.RunAttempt,
	relationshipFailures []task.RelationshipContextFailure,
) policyResult {
	if taskItem.Status == task.StatusOpen && latestRun != nil {
		return newPolicyResult(
			readinessAttention,
			lifecycleRunConflictText(*latestRun),
			lifecycleRunConflictDetail(*latestRun),
		)
	}
	return policyResultFromInitialReadiness(
		taskItem.ID,
		readiness.EvaluateInitialReadiness(repository, taskItem, index, relationshipFailures),
	)
}

func policyResultFromInitialReadiness(taskID string, result readiness.InitialReadiness) policyResult {
	switch result.Reason {
	case readiness.InitialReadinessRelationshipContextUnavailable:
		refID := ""
		if result.RelationshipFailure != nil {
			refID = result.RelationshipFailure.ReferenceID
		}
		return newPolicyResult(
			readinessAttention,
			result.Detail(taskID),
			Detail{Kind: DetailRelationshipContextUnavailable, ID: refID},
		)
	case readiness.InitialReadinessParentEpicGate:
		state := readinessAttention
		if result.ParentGate.State == readiness.ParentEpicGateBlocked {
			state = readinessBlocked
		}
		return newPolicyResult(state, result.Detail(taskID), parentEpicDetail(result.ParentGate))
	case readiness.InitialReadinessMissingExternalRef:
		return newPolicyResult(
			readinessAttention,
			result.Detail(taskID),
			Detail{Kind: DetailMissingExternalRef, ID: taskID},
		)
	case readiness.InitialReadinessMissingDependencies:
		detail := Detail{Kind: DetailMissingDependencies, IDs: cloneStrings(result.MissingDependencyIDs), Count: len(result.MissingDependencyIDs)}
		if len(result.MissingDependencyIDs) == 1 {
			detail.Kind = DetailMissingDependency
			detail.ID = result.MissingDependencyIDs[0]
		}
		return newPolicyResult(readinessAttention, result.Detail(taskID), detail)
	case readiness.InitialReadinessMissingDependencyDetails:
		return newPolicyResult(
			readinessAttention,
			result.Detail(taskID),
			Detail{Kind: DetailDependencyDetailsMissing, Count: result.MissingBlockerCount},
		)
	case readiness.InitialReadinessBlockedByDependencies:
		return newPolicyResult(
			readinessBlocked,
			result.Detail(taskID),
			blockedDependencyDetail(result.BlockingDependencyIDs),
		)
	case readiness.InitialReadinessTaskBlocked:
		return newPolicyResult(readinessBlocked, "", Detail{})
	case readiness.InitialReadinessReady:
		return newPolicyResult(readinessReady, "-", Detail{})
	default:
		return newPolicyResult(
			readinessAttention,
			result.Detail(taskID),
			Detail{Kind: DetailUnknownTaskStatus, State: formatStatus(result.Status)},
		)
	}
}

func classifyUnexpectedCompletionTarget(
	paths state.Paths,
	repository task.Repository,
	taskItem task.Task,
	taskTarget *taskstate.GitFacts,
	latestRun *taskstate.RunAttempt,
) (policyResult, bool) {
	if taskTarget == nil {
		return policyResult{}, false
	}
	if _, ok := workflow.ClassifyPRReviewReady(paths, repository, taskItem, *taskTarget, latestRun); ok {
		return newPolicyResult(
			readinessAttention,
			"completion target is not the deterministic Orpheus worktree/team target",
			Detail{Kind: DetailWrongPRTarget},
		), true
	}
	if _, ok := workflow.ClassifyLocalReviewReady(paths, repository, taskItem, *taskTarget, latestRun); ok {
		return newPolicyResult(
			readinessAttention,
			"completion target is not the deterministic Orpheus main/solo target",
			Detail{Kind: DetailWrongLocalTarget},
		), true
	}
	return policyResult{}, false
}

func classifyExpectedReviewReady(
	expectedTargets *tasktarget.ExpectedTargets,
	taskItem task.Task,
	taskTarget *taskstate.GitFacts,
	latestRun *taskstate.RunAttempt,
	localState *LocalTaskState,
) (policyResult, bool) {
	if expectedTargets == nil || taskTarget == nil {
		return policyResult{}, false
	}
	if _, ok := workflow.ClassifyExpectedPRReviewReady(*expectedTargets, taskItem, *taskTarget, latestRun); ok {
		if localState != nil {
			if result, ok := classifyLatestReview(localState.Runs, localState.LatestReview); ok {
				return result, true
			}
		}
		return localReviewPolicyResult(), true
	}
	if _, ok := workflow.ClassifyExpectedLocalReviewReady(*expectedTargets, taskItem, *taskTarget, latestRun); !ok {
		return policyResult{}, false
	}
	if localState != nil {
		if result, ok := classifyLatestReview(localState.Runs, localState.LatestReview); ok {
			return result, true
		}
	}
	if localState == nil || localState.Finalization.ClosedAt == nil {
		return localReviewPolicyResult(), true
	}
	return newPolicyResult(
		readinessAttention,
		"finalization recorded but backend task is not closed",
		Detail{Kind: DetailFinalizedButOpen},
	), true
}

func classifyLatestReview(
	runs []taskstate.RunAttempt,
	latestReview *taskstate.ReviewAttempt,
) (policyResult, bool) {
	if latestReview == nil {
		return policyResult{}, false
	}

	switch latestReview.Status {
	case taskstate.ReviewStatusRunning:
		return classifyRunningReview(runs, *latestReview), true
	case taskstate.ReviewStatusWaitingForManual:
		return classifyManualReview(*latestReview), true
	case taskstate.ReviewStatusWaitingForAutomatedDecision:
		return classifyPausedAutomatedDecisionReview(*latestReview), true
	case taskstate.ReviewStatusBlocked:
		return classifyBlockedReview(taskstate.TaskState{Runs: runs}, *latestReview), true
	case taskstate.ReviewStatusAborted:
		return classifyAbortedReview(), true
	case taskstate.ReviewStatusFailed:
		return classifyFailedReview(*latestReview), true
	case taskstate.ReviewStatusPassed:
		return classifyPassedReview(), true
	default:
		return classifyUnknownReview(*latestReview), true
	}
}

func classifyRunningReview(runs []taskstate.RunAttempt, review taskstate.ReviewAttempt) policyResult {
	if taskstate.HasUnkeptAutomatedBlockingFindingsInState(taskstate.TaskState{Runs: runs}, review) {
		return newPolicyResult(
			readinessReview,
			"review blocker decision required; run task run",
			Detail{Kind: DetailReviewDecisionRequired},
		)
	}
	return newPolicyResult(
		readinessReview,
		"review running",
		Detail{Kind: DetailReviewRunning},
	)
}

func classifyManualReview(review taskstate.ReviewAttempt) policyResult {
	step := valueOrUnknown(review.Step)
	return newPolicyResult(
		readinessReview,
		fmt.Sprintf("local review; run task run (waiting for manual step %s)", step),
		Detail{Kind: DetailReviewManualStep, Step: step},
	)
}

func classifyPausedAutomatedDecisionReview(review taskstate.ReviewAttempt) policyResult {
	step := valueOrUnknown(review.Step)
	return newPolicyResult(
		readinessReview,
		fmt.Sprintf("review blocker decision paused at %s; run task run", step),
		Detail{Kind: DetailReviewDecisionPaused, Step: step},
	)
}

func classifyAbortedReview() policyResult {
	return newPolicyResult(
		readinessReview,
		"review aborted; run task run",
		Detail{Kind: DetailReviewAborted},
	)
}

func classifyFailedReview(review taskstate.ReviewAttempt) policyResult {
	if taskstate.ReviewExecutionInterrupted(review) {
		return newPolicyResult(
			readinessAttention,
			"reviewer interrupted; candidate may contain reviewer mutations; inspect it before running task run",
			Detail{Kind: DetailReviewInterrupted},
		)
	}
	return newPolicyResult(
		readinessAttention,
		"review failed operationally; run task run",
		Detail{Kind: DetailReviewFailed},
	)
}

func classifyPassedReview() policyResult {
	return newPolicyResult(
		readinessReview,
		"review passed; run task run",
		Detail{Kind: DetailReviewPassed},
	)
}

func classifyUnknownReview(review taskstate.ReviewAttempt) policyResult {
	state := valueOrUnknown(string(review.Status))
	return newPolicyResult(
		readinessAttention,
		fmt.Sprintf("review attempt %d has status %s", review.Attempt, state),
		Detail{Kind: DetailReviewUnknownState, Attempt: review.Attempt, State: state},
	)
}

func classifyBlockedReview(state taskstate.TaskState, review taskstate.ReviewAttempt) policyResult {
	count := untargetedBlockingFindingCount(state, review)
	if review.AutomatedBlockerDecisionInterrupted {
		return newPolicyResult(
			readinessReview,
			"review blocker decision interrupted; run task run",
			Detail{Kind: DetailReviewDecisionLost},
		)
	}
	if taskstate.HasUnkeptAutomatedBlockingFindingsInState(state, review) {
		return newPolicyResult(
			readinessReview,
			"review blocker decision required; run task run",
			Detail{Kind: DetailReviewDecisionRequired},
		)
	}
	if len(review.Steps) > 0 {
		last := review.Steps[len(review.Steps)-1]
		if last.BudgetStop != nil && last.LimitDecision == nil {
			return newPolicyResult(readinessReview, "repair limit reached; run task run to choose how to proceed", Detail{Kind: DetailReviewBudgetSpent})
		}
	}
	if review.AutonomousBudgetExhausted && review.AgentHandoff == nil && len(review.Steps) == 0 {
		return newPolicyResult(
			readinessIdle,
			fmt.Sprintf(
				"review blocked by %d finding(s); a prior invocation reached its repair limit",
				count,
			),
			Detail{Kind: DetailReviewBudgetSpent, Count: count},
		)
	}
	if taskstate.HasFailedReviewFollowUpTargets(state, review) {
		return newPolicyResult(
			readinessIdle,
			"review follow-up failed; retry task run",
			Detail{Kind: DetailReviewFindings, Count: count},
		)
	}
	if count == 0 {
		return newPolicyResult(
			readinessReview,
			"review blockers targeted; run task run",
			Detail{Kind: DetailReviewFollowUpReady},
		)
	}
	return newPolicyResult(
		readinessIdle,
		fmt.Sprintf("review blocked by %d finding(s); run task run", count),
		Detail{Kind: DetailReviewFindings, Count: count},
	)
}

func untargetedBlockingFindingCount(state taskstate.TaskState, review taskstate.ReviewAttempt) int {
	return len(taskstate.UntargetedBlockingFindingIndexesInState(state, review))
}

func classifyInProgress(latestRun *taskstate.RunAttempt) policyResult {
	if latestRun == nil {
		return newPolicyResult(readinessIdle, "no attached run recorded", Detail{Kind: DetailNoRun})
	}

	switch latestRun.Status {
	case taskstate.RunStatusRunning:
		return newPolicyResult(readinessWorking, runAttemptDetail(*latestRun), runDetail(*latestRun))
	case taskstate.RunStatusFailed:
		return newPolicyResult(readinessAttention, runAttemptDetail(*latestRun), runDetail(*latestRun))
	case taskstate.RunStatusInterrupted:
		return newPolicyResult(readinessIdle, "implementation interrupted; retry task run", runDetail(*latestRun))
	case taskstate.RunStatusSucceeded:
		return newPolicyResult(
			readinessIdle,
			fmt.Sprintf("%s; agent exited without completion", runAttemptDetail(*latestRun)),
			Detail{Kind: DetailRunIncomplete, Attempt: latestRun.Attempt},
		)
	default:
		return newPolicyResult(readinessAttention, runAttemptDetail(*latestRun), runDetail(*latestRun))
	}
}

func lifecycleRunConflictText(latestRun taskstate.RunAttempt) string {
	return fmt.Sprintf("task lifecycle conflicts with local work: %s", runAttemptDetail(latestRun))
}

func newPolicyResult(state readinessState, detail string, semanticDetail Detail) policyResult {
	return policyResult{
		state:          state,
		detail:         detail,
		semanticDetail: semanticDetail,
	}
}

func localReviewPolicyResult() policyResult {
	return newPolicyResult(
		readinessReview,
		"local review; run task run",
		Detail{Kind: DetailLocalReview},
	)
}

func lifecycleRunConflictDetail(run taskstate.RunAttempt) Detail {
	detail := runDetail(run)
	detail.Kind = DetailLifecycleRunConflict
	return detail
}

func runDetail(run taskstate.RunAttempt) Detail {
	switch run.Status {
	case taskstate.RunStatusRunning:
		return Detail{Kind: DetailRunRunning, Attempt: run.Attempt}
	case taskstate.RunStatusFailed:
		return Detail{Kind: DetailRunFailed, Attempt: run.Attempt}
	case taskstate.RunStatusInterrupted:
		return Detail{Kind: DetailRunInterrupted, Attempt: run.Attempt}
	case taskstate.RunStatusSucceeded:
		return Detail{Kind: DetailRunIncomplete, Attempt: run.Attempt}
	default:
		return Detail{
			Kind:    DetailRunUnknownState,
			Attempt: run.Attempt,
			State:   valueOrUnknown(string(run.Status)),
		}
	}
}

func runAttemptDetail(run taskstate.RunAttempt) string {
	switch run.Status {
	case taskstate.RunStatusRunning:
		return fmt.Sprintf("run attempt %d is running", run.Attempt)
	case taskstate.RunStatusFailed:
		return fmt.Sprintf("run attempt %d failed", run.Attempt)
	case taskstate.RunStatusInterrupted:
		return fmt.Sprintf("run attempt %d was interrupted", run.Attempt)
	case taskstate.RunStatusSucceeded:
		return fmt.Sprintf("run attempt %d succeeded", run.Attempt)
	default:
		statusText := strings.TrimSpace(string(run.Status))
		if statusText == "" {
			statusText = "unknown"
		}
		return fmt.Sprintf("run attempt %d has status %s", run.Attempt, statusText)
	}
}

func parentEpicDetail(parentGate readiness.ParentEpicGate) Detail {
	if parentGate.Parent == nil {
		return Detail{Kind: DetailParentMissing, ID: parentGate.ParentID}
	}
	if parentGate.Parent.IssueType != task.IssueTypeEpic {
		return Detail{
			Kind:  DetailParentNotEpic,
			ID:    parentGate.ParentID,
			State: valueOrUnknown(string(parentGate.Parent.IssueType)),
		}
	}
	return Detail{
		Kind:  DetailParentNotReady,
		ID:    parentGate.ParentID,
		State: formatStatus(parentGate.Parent.Status),
	}
}

func blockedDependencyDetail(ids []string) Detail {
	detail := Detail{Kind: DetailBlockedDependencies, IDs: cloneStrings(ids), Count: len(ids)}
	if len(ids) == 1 {
		detail.Kind = DetailBlockedDependency
		detail.ID = ids[0]
	}
	return detail
}

func cloneStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	clone := make([]string, len(values))
	copy(clone, values)
	return clone
}

func localTaskStatesFromRunStates(runStates RunStateIndex) LocalTaskStateIndex {
	if len(runStates) == 0 {
		return nil
	}
	localStates := make(LocalTaskStateIndex, len(runStates))
	for key, run := range runStates {
		run := run
		localStates[key] = LocalTaskState{LatestRun: &run}
	}
	return localStates
}

func localTaskStateFor(localStates LocalTaskStateIndex, repoID string, taskID string) *LocalTaskState {
	if len(localStates) == 0 {
		return nil
	}
	localState, ok := localStates[RunStateKey(repoID, taskID)]
	if !ok {
		return nil
	}
	return &localState
}

func latestRunFrom(localState *LocalTaskState) *taskstate.RunAttempt {
	if localState == nil {
		return nil
	}
	return localState.LatestRun
}

func taskTargetFrom(localState *LocalTaskState) *taskstate.GitFacts {
	if localState == nil {
		return nil
	}
	return localState.GitFacts
}

func expectedTargetsFrom(localState *LocalTaskState) *tasktarget.ExpectedTargets {
	if localState == nil {
		return nil
	}
	return localState.ExpectedTargets
}

func newRepositoryIndex(tasks []task.Task) map[string]task.Task {
	index := make(map[string]task.Task, len(tasks))
	for _, taskItem := range tasks {
		id := strings.TrimSpace(taskItem.ID)
		if id == "" {
			continue
		}
		index[id] = taskItem
	}
	return index
}

func epicChildProgressByParent(tasks []task.Task) map[string]epicChildProgress {
	progressByEpic := make(map[string]epicChildProgress)
	for _, taskItem := range tasks {
		if taskItem.IssueType == task.IssueTypeEpic {
			id := strings.TrimSpace(taskItem.ID)
			if id != "" {
				progress := progressByEpic[id]
				if taskItem.Relations.ChildCount > progress.DeclaredTotal {
					progress.DeclaredTotal = taskItem.Relations.ChildCount
				}
				progressByEpic[id] = progress
			}
		}

		parentID := strings.TrimSpace(taskItem.Relations.ParentID)
		if parentID == "" {
			continue
		}
		progress := progressByEpic[parentID]
		progress.ObservedTotal++
		switch taskItem.Status {
		case task.StatusClosed:
			progress.Completed++
		case task.StatusCancelled:
			progress.Cancelled++
		}
		progressByEpic[parentID] = progress
	}
	return progressByEpic
}

func epicProgressDetail(progress epicChildProgress) Detail {
	total := epicProgressTotal(progress)
	return Detail{
		Kind:      DetailEpicProgress,
		Completed: progress.Completed,
		Cancelled: progress.Cancelled,
		Total:     total,
	}
}

func epicProgressTotal(progress epicChildProgress) int {
	return max(progress.ObservedTotal, progress.DeclaredTotal)
}

func groupForState(state readinessState) GroupID {
	switch state {
	case readinessReady:
		return GroupReadyToRun
	case readinessAttention:
		return GroupNeedsAttention
	case readinessWorking:
		return GroupWorking
	case readinessIdle:
		return GroupIdle
	case readinessBlocked:
		return GroupBlocked
	case readinessReview:
		return GroupInReview
	case readinessDone:
		return GroupDoneClosed
	case readinessCancelled:
		return GroupCancelled
	default:
		return GroupNeedsAttention
	}
}

func taskEntry(repository task.Repository, taskItem task.Task, result policyResult, epicProgress Detail) Entry {
	return Entry{
		Repository:     repository,
		Task:           taskItem.Clone(),
		Detail:         strings.TrimSpace(result.detail),
		SemanticDetail: result.semanticDetail,
		EpicProgress:   epicProgress,
	}
}

func valueOrUnknown(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "unknown"
	}
	return value
}

func formatStatus(status task.Status) string {
	if strings.TrimSpace(string(status)) == "" {
		return "unknown"
	}
	return string(status)
}

func (p *Projection) add(groupID GroupID, entry Entry) {
	for i := range p.Groups {
		if p.Groups[i].ID == groupID {
			p.Groups[i].Entries = append(p.Groups[i].Entries, entry)
			return
		}
	}
}

func classifyRetainedWorkflow(lifecycle task.Status, local *LocalTaskState) (policyResult, bool) {
	if local == nil || local.Workflow == nil {
		return policyResult{}, false
	}
	view := local.Workflow
	// An intent-only workflow started before Preparation has not activated the
	// task or established a checkout; let normal open-task readiness rules apply.
	if lifecycle == task.StatusOpen && view.PhaseNumber == 0 && view.Context == nil && !view.ResetPending && local.LatestRun == nil && view.Next.Action == workflow.TaskRunActionStartImplementation {
		return policyResult{}, false
	}
	result := classifyWorkflow(local)
	// Blocking can verify that processes are absent without reconciling the
	// retained running record. Neither that record nor idle work takes
	// precedence over the blocked gates; actionable diagnostics still do.
	return result, lifecycle != task.StatusBlocked || (result.state != readinessIdle && result.state != readinessWorking)
}

func classifyWorkflowAttention(local *LocalTaskState) policyResult {
	next := local.Workflow.Next
	detail := Detail{Kind: DetailUnknownTaskStatus, State: "workflow"}
	switch next.AttentionReason {
	case workflow.TaskRunAttentionSourceConflict:
		if local.LatestRun != nil {
			detail = lifecycleRunConflictDetail(*local.LatestRun)
		}
	case workflow.TaskRunAttentionPRClosedUnmerged:
		detail = Detail{Kind: DetailPRClosedUnmerged}
	case workflow.TaskRunAttentionUnexpectedPRURL:
		detail = Detail{Kind: DetailUnexpectedPRURL, URL: next.PRURL}
	}
	return newPolicyResult(readinessAttention, next.Advice, detail)
}

// classifyWorkflow uses controller-selected actions before task-wide metadata.
// Retained historical PR URLs cannot hide a new local review or decision.
func classifyWorkflow(local *LocalTaskState) policyResult {
	view := local.Workflow
	if view.Next.Action == workflow.TaskRunActionResumeReview && view.Pending == nil {
		advice := view.Next.Advice
		if advice == "" {
			advice = "review continuation ready; run task run"
		}
		return newPolicyResult(readinessReview, advice, Detail{Kind: DetailReviewContinuation, Step: view.Next.Step})
	}
	switch view.Next.Action {
	case workflow.TaskRunActionReviewFollowUp:
		if view.Phase == workflow.PhaseImplementation {
			return classifyInProgress(local.LatestRun)
		}
		return newPolicyResult(readinessReview, "review follow-up ready; run task run", Detail{Kind: DetailReviewFollowUpReady})
	case workflow.TaskRunActionNeedsAttention:
		return classifyWorkflowAttention(local)
	case workflow.TaskRunActionAwaitDecision:
		return newPolicyResult(readinessReview, "publication recovery pending; run task run", Detail{Kind: DetailPublicationRecovery, State: string(view.Phase)})
	case workflow.TaskRunActionPublish:
		return newPolicyResult(readinessReview, "publication authorized; run task run", Detail{Kind: DetailPublicationAuthorized, State: string(view.Phase)})
	case workflow.TaskRunActionRetryFinalization:
		return newPolicyResult(readinessAttention, "delivery verified; run task run for closure", Detail{Kind: DetailFinalizationPending})
	case workflow.TaskRunActionOpenPR:
		return newPolicyResult(readinessReview, view.Next.PRURL, Detail{Kind: DetailPullRequest, URL: view.Next.PRURL})
	case workflow.TaskRunActionCompleted:
		return newPolicyResult(readinessAttention, "finalization recorded but backend task is not closed", Detail{Kind: DetailFinalizedButOpen})
	case workflow.TaskRunActionImplementationActive:
		return classifyInProgress(local.LatestRun)
	case workflow.TaskRunActionFinishImplementation:
		return newPolicyResult(readinessReview, "implementation output pending; run task run", Detail{Kind: DetailImplementationOutputPending})
	case workflow.TaskRunActionRecoverReviewCheckout:
		return newPolicyResult(readinessAttention, view.Next.Advice, Detail{Kind: DetailReviewCheckoutRecovery, Attempt: view.Next.Attempt})
	case workflow.TaskRunActionStartReview, workflow.TaskRunActionResumeReview, workflow.TaskRunActionReviewActive, workflow.TaskRunActionTargetedRepair:
		if result, ok := classifyLatestReview(local.Runs, local.LatestReview); ok {
			return result
		}
		return localReviewPolicyResult()
	case workflow.TaskRunActionPreparePublication:
		return classifyPassedReview()
	default:
		return classifyInProgress(local.LatestRun)
	}
}
