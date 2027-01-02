package taskstats

import (
	"maps"
	"slices"
	"strings"
	"time"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

// DurationValue represents one per-task duration observation.
type DurationValue struct {
	Applicable bool
	Known      bool
	Value      time.Duration
}

// CostBases records the pricing origins that contributed to measured costs.
type CostBases struct {
	HarnessReported bool
	APIEquivalent   bool
	Other           []string
}

// Merge combines pricing origins from other into b.
func (b *CostBases) Merge(other CostBases) {
	b.HarnessReported = b.HarnessReported || other.HarnessReported
	b.APIEquivalent = b.APIEquivalent || other.APIEquivalent
	for _, kind := range other.Other {
		if !slices.Contains(b.Other, kind) {
			b.Other = append(b.Other, kind)
		}
	}
	slices.Sort(b.Other)
}

// Label describes the observed pricing origins for display.
func (b CostBases) Label() string {
	parts := make([]string, 0, 2+len(b.Other))
	if b.HarnessReported {
		parts = append(parts, "harness-reported")
	}
	if b.APIEquivalent {
		parts = append(parts, "API-equivalent")
	}
	parts = append(parts, b.Other...)
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	default:
		return "mixed (" + strings.Join(parts, " + ") + ")"
	}
}

// IsMixed reports whether multiple pricing origins contributed.
func (b CostBases) IsMixed() bool {
	count := len(b.Other)
	if b.HarnessReported {
		count++
	}
	if b.APIEquivalent {
		count++
	}
	return count > 1
}

// UsageObservation captures per-task execution count, timing, token, and cost
// measurements for either the whole task or one execution role.
type UsageObservation struct {
	Executions int

	Elapsed DurationValue
	Working DurationValue
	Agent   DurationValue
	Tools   DurationValue

	TokensApplicable bool
	TokensMeasured   bool
	TokensComplete   bool
	KnownTokens      int64

	CostApplicable    bool
	CostMeasured      bool
	CostComplete      bool
	KnownCostMicroUSD int64
	CostBases         CostBases
}

// ImplementationObservation captures implementation-scoped per-task metrics.
type ImplementationObservation struct {
	Built       bool
	Attempts    int
	Failures    int
	Interrupted int
	Handoff     DurationValue
	Usage       UsageObservation
}

// ReviewObservation captures review-scoped per-task metrics.
type ReviewObservation struct {
	Reviewed           bool
	Attempts           int
	AIReviewed         bool
	ManualOnly         bool
	ChecksOnly         bool
	ManualParticipated bool
	FirstPass          bool
	RepairCycles       int
	Repaired           bool
	Blocked            int
	OperationalFails   int
	Aborted            int
	Paused             int
	RepeatReviews      int
	Duration           DurationValue
	AIUsage            UsageObservation
}

// TaskObservation is the single derived observation for one completed task
// identified by (RepoID, TaskID).
type TaskObservation struct {
	RepoID      string
	RepoName    string
	TaskID      string
	CreatedAt   *time.Time
	CompletedAt time.Time

	Implementer ModelIdentity
	Reviewer    ModelIdentity

	Full  DurationValue
	Flow  DurationValue
	Whole UsageObservation

	Implementation ImplementationObservation
	Review         ReviewObservation
	SyncConflict   UsageObservation

	// ContributingWorkflowExperiments holds the recorded experiment selections
	// (cloned, or nil when unrecorded) for each workflow that contributed
	// implementation, review, or sync work. Empty reset placeholders are excluded.
	ContributingWorkflowExperiments []map[string]string
}

// Selection holds the selected completed-task observations and effective window.
type Selection struct {
	Window                     DateWindow
	Observations               []TaskObservation
	TasksWithoutCompletionDate int
}

// SelectCompletedTasks applies the shared completed-task selection policy once
// across selected repositories and derives one observation per completed task.
func SelectCompletedTasks(
	snapshot taskmodel.SnapshotResult,
	stateLoader StateLoader,
	opts SelectionOptions,
) (Selection, []taskmodel.RepoFailure) {
	window := ResolveWindow(opts.From, opts.To, opts.Now)
	repoFilter := newRepositoryFilter(opts.Repositories)
	selection := Selection{
		Window:       window,
		Observations: make([]TaskObservation, 0),
	}
	failures := make([]taskmodel.RepoFailure, 0)

	for _, repoSnapshot := range snapshot.Repositories {
		if !repoFilter.matches(repoSnapshot.Repository) {
			continue
		}
		for _, taskItem := range repoSnapshot.Tasks {
			if taskItem.IssueType == taskmodel.IssueTypeEpic || taskItem.Status != taskmodel.StatusClosed {
				continue
			}
			state, err := stateLoader.LoadForInspection(repoSnapshot.Repository.ID, taskItem.ID, true)
			if err != nil {
				failures = append(failures, taskmodel.RepoFailure{
					Repository: repoSnapshot.Repository,
					Source:     "task_state",
					Operation:  "load",
					Err:        err,
				})
				continue
			}
			completedAt, ok := completionTimestamp(taskItem, state)
			if !ok {
				selection.TasksWithoutCompletionDate++
				continue
			}
			if !window.Contains(completedAt) {
				continue
			}
			selection.Observations = append(selection.Observations, ObserveTask(repoSnapshot.Repository, taskItem, state, completedAt))
		}
	}
	return selection, failures
}

// ObserveTask derives a reusable TaskObservation from a closed task and its
// read-only projected state.
func ObserveTask(
	repo taskmodel.Repository,
	taskItem taskmodel.Task,
	state taskstate.TaskState,
	completedAt time.Time,
) TaskObservation {
	completedAt = completedAt.UTC()
	implExecs := implementationExecutions(state)
	reviewExecs, reviewerID, manualParticipated := inspectReviews(state)
	syncExecs := syncConflictExecutions(state)
	allExecs := make([]taskstate.AgentExecution, 0, len(implExecs)+len(reviewExecs)+len(syncExecs))
	allExecs = append(allExecs, implExecs...)
	allExecs = append(allExecs, reviewExecs...)
	allExecs = append(allExecs, syncExecs...)

	reviewObs := observeReview(state, reviewerID, manualParticipated, reviewExecs)

	return TaskObservation{
		RepoID:                          repo.ID,
		RepoName:                        repo.Name,
		TaskID:                          taskItem.ID,
		CreatedAt:                       cloneTimeUTC(taskItem.CreatedAt),
		CompletedAt:                     completedAt,
		Implementer:                     deriveImplementerIdentity(implExecs),
		Reviewer:                        reviewerID,
		Full:                            observeFullDuration(taskItem.CreatedAt, completedAt),
		Flow:                            observeFlowDuration(state, completedAt),
		Whole:                           observeUsage(allExecs),
		Implementation:                  observeImplementation(state, implExecs),
		Review:                          reviewObs,
		SyncConflict:                    observeUsage(syncExecs),
		ContributingWorkflowExperiments: contributingWorkflowExperiments(state),
	}
}

// ExperimentAssignmentKind classifies how a completed task maps to an experiment.
type ExperimentAssignmentKind string

const (
	ExperimentAssignmentArm        ExperimentAssignmentKind = "arm"
	ExperimentAssignmentMixed      ExperimentAssignmentKind = "mixed"
	ExperimentAssignmentUnrecorded ExperimentAssignmentKind = "unrecorded"
)

// ExperimentAssignment resolves this task's arm for experiment across all
// contributing workflows. Two distinct recorded arms yield mixed even if other
// contributing workflows lack a selection; missing selections or no contributing
// history yield unrecorded.
func (o TaskObservation) ExperimentAssignment(experiment string) (ExperimentAssignmentKind, string) {
	if len(o.ContributingWorkflowExperiments) == 0 {
		return ExperimentAssignmentUnrecorded, ""
	}
	var firstArm string
	hasMissing := false
	for _, selections := range o.ContributingWorkflowExperiments {
		arm := strings.TrimSpace(selections[experiment])
		if arm == "" {
			hasMissing = true
			continue
		}
		if firstArm == "" {
			firstArm = arm
		} else if arm != firstArm {
			return ExperimentAssignmentMixed, ""
		}
	}
	if hasMissing || firstArm == "" {
		return ExperimentAssignmentUnrecorded, ""
	}
	return ExperimentAssignmentArm, firstArm
}

func contributingWorkflowExperiments(state taskstate.TaskState) []map[string]string {
	workflowSet := map[int]struct{}{}
	for _, run := range state.Runs {
		workflowSet[run.Address.Workflow] = struct{}{}
	}
	for _, reviewAttempt := range state.Reviews {
		workflowSet[reviewAttempt.Address.Workflow] = struct{}{}
	}
	for _, event := range state.Events {
		switch event.Type {
		case taskstate.EventSyncConflictStarted,
			taskstate.EventSyncConflictFinished,
			taskstate.EventSyncConflictFailed,
			taskstate.EventBranchSyncStarted:
			workflowSet[event.Address.Workflow] = struct{}{}
		}
	}
	if len(workflowSet) == 0 {
		return nil
	}
	indices := make([]int, 0, len(workflowSet))
	for wi := range workflowSet {
		indices = append(indices, wi)
	}
	slices.Sort(indices)

	selections := make([]map[string]string, 0, len(indices))
	for _, wi := range indices {
		if state.Work != nil && wi >= 0 && wi < len(state.Work.Workflows) && len(state.Work.Workflows[wi].Experiments) > 0 {
			selections = append(selections, maps.Clone(state.Work.Workflows[wi].Experiments))
		} else {
			selections = append(selections, nil)
		}
	}
	return selections
}

func completionTimestamp(taskItem taskmodel.Task, state taskstate.TaskState) (time.Time, bool) {
	finalization := taskstate.FinalizationFacts(state)
	if finalization.ClosedAt != nil && !finalization.ClosedAt.IsZero() {
		return finalization.ClosedAt.UTC(), true
	}
	if closedAt, ok := latestTaskClosedEventAt(state); ok {
		return closedAt.UTC(), true
	}
	if taskItem.ClosedAt != nil && !taskItem.ClosedAt.IsZero() {
		return taskItem.ClosedAt.UTC(), true
	}
	if taskItem.CompletedAt != nil && !taskItem.CompletedAt.IsZero() {
		return taskItem.CompletedAt.UTC(), true
	}
	return time.Time{}, false
}

func latestTaskClosedEventAt(state taskstate.TaskState) (time.Time, bool) {
	var latest time.Time
	for _, event := range state.Events {
		if event.Type != taskstate.EventTaskClosed || event.At.IsZero() {
			continue
		}
		if latest.IsZero() || event.At.After(latest) {
			latest = event.At
		}
	}
	return latest, !latest.IsZero()
}

func implementationExecutions(state taskstate.TaskState) []taskstate.AgentExecution {
	execs := make([]taskstate.AgentExecution, 0, len(state.Runs))
	for _, run := range state.Runs {
		execs = append(execs, run.Execution)
	}
	return execs
}

func syncConflictExecutions(state taskstate.TaskState) []taskstate.AgentExecution {
	execs := make([]taskstate.AgentExecution, 0)
	for _, event := range state.Events {
		if (event.Type != taskstate.EventSyncConflictFinished && event.Type != taskstate.EventSyncConflictFailed) || event.Execution == nil {
			continue
		}
		execs = append(execs, *event.Execution)
	}
	return execs
}

func deriveImplementerIdentity(execs []taskstate.AgentExecution) ModelIdentity {
	if len(execs) == 0 {
		return ModelIdentity{Kind: ModelIdentityUnknown}
	}
	return collapseIdentities(execs)
}

func inspectReviews(state taskstate.TaskState) ([]taskstate.AgentExecution, ModelIdentity, bool) {
	if len(state.Reviews) == 0 {
		return nil, ModelIdentity{Kind: ModelIdentityUnreviewed}, false
	}

	aiExecs := make([]taskstate.AgentExecution, 0)
	hasManual := false
	hasCheck := false
	for _, reviewAttempt := range state.Reviews {
		if reviewAttempt.BuiltinManual {
			hasManual = true
		}
		for _, step := range reviewAttempt.Steps {
			switch step.Kind {
			case taskstate.ReviewStepKindAgentReview:
				if step.Execution != nil {
					aiExecs = append(aiExecs, *step.Execution)
				} else {
					aiExecs = append(aiExecs, taskstate.AgentExecution{Purpose: taskstate.AgentExecutionPurposeReview})
				}
			case taskstate.ReviewStepKindManual:
				hasManual = true
			case taskstate.ReviewStepKindCheck:
				hasCheck = true
			default:
				if step.Execution != nil {
					aiExecs = append(aiExecs, *step.Execution)
				}
			}
		}
	}

	if len(aiExecs) > 0 {
		return aiExecs, collapseIdentities(aiExecs), hasManual
	}
	if hasManual {
		return nil, ModelIdentity{Kind: ModelIdentityManual}, true
	}
	if hasCheck {
		return nil, ModelIdentity{Kind: ModelIdentityChecksOnly}, false
	}
	if kind, ok := reviewerKindFromContracts(state); ok {
		return nil, ModelIdentity{Kind: kind}, kind == ModelIdentityManual
	}
	return nil, ModelIdentity{Kind: ModelIdentityUnknown}, false
}

func reviewerKindFromContracts(state taskstate.TaskState) (ModelIdentityKind, bool) {
	if state.Work == nil {
		return "", false
	}
	hasManual := false
	hasCheck := false
	hasAgent := false
	for _, w := range state.Work.Workflows {
		for _, phase := range w.Phases {
			rp, ok := phase.(*work.ReviewPhase)
			if !ok || rp == nil || rp.Contract < 0 || rp.Contract >= len(w.ReviewContracts) {
				continue
			}
			contract := w.ReviewContracts[rp.Contract]
			if contract.BuiltinManual {
				hasManual = true
			}
			for _, slot := range contract.Slots {
				switch slot.Kind {
				case work.ReviewAgent:
					hasAgent = true
				case work.ReviewManual:
					hasManual = true
				case work.ReviewCheck:
					hasCheck = true
				}
			}
		}
	}
	if hasAgent {
		return ModelIdentityUnknown, true
	}
	if hasManual {
		return ModelIdentityManual, true
	}
	if hasCheck {
		return ModelIdentityChecksOnly, true
	}
	return "", false
}

func collapseIdentities(execs []taskstate.AgentExecution) ModelIdentity {
	first := ModelIdentityFromExecution(execs[0])
	for _, exec := range execs[1:] {
		if ModelIdentityFromExecution(exec) != first {
			return ModelIdentity{Kind: ModelIdentityMixed}
		}
	}
	return first
}

func observeFullDuration(createdAt *time.Time, completedAt time.Time) DurationValue {
	if createdAt == nil || createdAt.IsZero() || completedAt.Before(createdAt.UTC()) {
		return DurationValue{Applicable: true}
	}
	return DurationValue{
		Applicable: true,
		Known:      true,
		Value:      completedAt.Sub(createdAt.UTC()),
	}
}

func observeFlowDuration(state taskstate.TaskState, completedAt time.Time) DurationValue {
	if len(state.Runs) == 0 {
		return DurationValue{}
	}
	firstLaunch, ok := firstImplementationLaunchAt(state)
	if !ok || completedAt.Before(firstLaunch) {
		return DurationValue{Applicable: true}
	}
	return DurationValue{
		Applicable: true,
		Known:      true,
		Value:      completedAt.Sub(firstLaunch),
	}
}

func firstImplementationLaunchAt(state taskstate.TaskState) (time.Time, bool) {
	var first time.Time
	for _, run := range state.Runs {
		startedAt := run.Execution.StartedAt
		if startedAt.IsZero() {
			continue
		}
		if first.IsZero() || startedAt.Before(first) {
			first = startedAt
		}
	}
	return first.UTC(), !first.IsZero()
}

func observeImplementation(state taskstate.TaskState, implExecs []taskstate.AgentExecution) ImplementationObservation {
	obs := ImplementationObservation{
		Built:    len(state.Runs) > 0,
		Attempts: len(state.Runs),
		Handoff:  observeHandoffDuration(state),
		Usage:    observeUsage(implExecs),
	}
	for _, run := range state.Runs {
		switch {
		case run.Status == taskstate.RunStatusFailed || run.Execution.Status == taskstate.RunStatusFailed:
			obs.Failures++
		case run.Status == taskstate.RunStatusInterrupted || run.Execution.Status == taskstate.RunStatusInterrupted:
			obs.Interrupted++
		}
	}
	return obs
}

func observeHandoffDuration(state taskstate.TaskState) DurationValue {
	if len(state.Runs) == 0 {
		return DurationValue{}
	}
	var total time.Duration
	for _, run := range state.Runs {
		if run.Completion == nil || run.Completion.CompletedAt.IsZero() || run.Execution.StartedAt.IsZero() {
			return DurationValue{Applicable: true}
		}
		delta := run.Completion.CompletedAt.Sub(run.Execution.StartedAt)
		if delta < 0 {
			return DurationValue{Applicable: true}
		}
		total += delta
	}
	return DurationValue{Applicable: true, Known: true, Value: total}
}

func observeReview(
	state taskstate.TaskState,
	reviewerID ModelIdentity,
	manualParticipated bool,
	reviewExecs []taskstate.AgentExecution,
) ReviewObservation {
	cycles := repairCycleCount(state)
	obs := ReviewObservation{
		Reviewed:           len(state.Reviews) > 0,
		Attempts:           len(state.Reviews),
		AIReviewed:         len(reviewExecs) > 0,
		ManualOnly:         reviewerID.Kind == ModelIdentityManual,
		ChecksOnly:         reviewerID.Kind == ModelIdentityChecksOnly,
		ManualParticipated: manualParticipated,
		FirstPass:          firstReviewPassed(state),
		RepairCycles:       cycles,
		Repaired:           cycles > 0,
		RepeatReviews:      repeatReviewCount(state),
		Duration:           observeReviewDuration(state),
		AIUsage:            observeUsage(reviewExecs),
	}
	for _, reviewAttempt := range state.Reviews {
		switch reviewAttempt.Status {
		case taskstate.ReviewStatusBlocked:
			obs.Blocked++
		case taskstate.ReviewStatusFailed:
			obs.OperationalFails++
		case taskstate.ReviewStatusAborted:
			obs.Aborted++
		case taskstate.ReviewStatusWaitingForManual, taskstate.ReviewStatusWaitingForAutomatedDecision:
			obs.Paused++
		}
	}
	return obs
}

func observeReviewDuration(state taskstate.TaskState) DurationValue {
	if len(state.Reviews) == 0 {
		return DurationValue{}
	}
	var total time.Duration
	for _, reviewAttempt := range state.Reviews {
		if reviewAttempt.StartedAt.IsZero() || reviewAttempt.FinishedAt == nil || reviewAttempt.FinishedAt.IsZero() {
			return DurationValue{Applicable: true}
		}
		delta := reviewAttempt.FinishedAt.Sub(reviewAttempt.StartedAt)
		if delta < 0 {
			return DurationValue{Applicable: true}
		}
		total += delta
	}
	return DurationValue{Applicable: true, Known: true, Value: total}
}

func observeUsage(execs []taskstate.AgentExecution) UsageObservation {
	if len(execs) == 0 {
		return UsageObservation{}
	}
	obs := UsageObservation{
		Executions:       len(execs),
		Elapsed:          DurationValue{Applicable: true},
		Working:          DurationValue{Applicable: true},
		Agent:            DurationValue{Applicable: true},
		Tools:            DurationValue{Applicable: true},
		TokensApplicable: true,
		CostApplicable:   true,
	}

	var elapsed time.Duration
	elapsedAllKnown := true
	var workingMS, toolMS, agentMS int64
	timingAllKnown := true
	tokensMeasured := 0
	costMeasured := 0

	for _, exec := range execs {
		if dur, ok := exec.ObservedDuration(); ok {
			elapsed += dur
		} else {
			elapsedAllKnown = false
		}
		if exec.Timing == nil || exec.Timing.WorkingMillis < 0 || exec.Timing.ToolMillis < 0 || exec.Timing.WorkingMillis < exec.Timing.ToolMillis {
			timingAllKnown = false
		} else {
			workingMS += exec.Timing.WorkingMillis
			toolMS += exec.Timing.ToolMillis
			agentMS += exec.Timing.AgentMillis()
		}
		if exec.Usage != nil && exec.Usage.TotalTokens >= 0 {
			tokensMeasured++
			obs.KnownTokens += int64(exec.Usage.TotalTokens)
		}
		if amount, basis, ok := executionCost(exec); ok {
			costMeasured++
			obs.KnownCostMicroUSD += amount
			obs.CostBases.Merge(basis)
		}
	}

	if elapsedAllKnown {
		obs.Elapsed = DurationValue{Applicable: true, Known: true, Value: elapsed}
	}
	if timingAllKnown {
		obs.Working = DurationValue{Applicable: true, Known: true, Value: time.Duration(workingMS) * time.Millisecond}
		obs.Tools = DurationValue{Applicable: true, Known: true, Value: time.Duration(toolMS) * time.Millisecond}
		obs.Agent = DurationValue{Applicable: true, Known: true, Value: time.Duration(agentMS) * time.Millisecond}
	}
	obs.TokensMeasured = tokensMeasured > 0
	obs.TokensComplete = tokensMeasured == len(execs)
	obs.CostMeasured = costMeasured > 0
	obs.CostComplete = costMeasured == len(execs)
	return obs
}

func executionCost(exec taskstate.AgentExecution) (int64, CostBases, bool) {
	if exec.UsageCost == nil || exec.UsageCost.AmountMicroUSD < 0 {
		return 0, CostBases{}, false
	}
	kind := strings.TrimSpace(exec.UsageCost.Kind)
	if kind == "" && exec.UsageCost.AmountMicroUSD == 0 {
		return 0, CostBases{}, false
	}
	var basis CostBases
	switch kind {
	case work.UsageCostKindPiReportedEstimated:
		basis.HarnessReported = true
	case "", work.UsageCostKindEstimatedAPIEquivalent:
		basis.APIEquivalent = true
	default:
		basis.Other = []string{kind}
	}
	return exec.UsageCost.AmountMicroUSD, basis, true
}

func repairCycleCount(state taskstate.TaskState) int {
	if state.Work != nil {
		return repairCycleCountFromWork(state)
	}
	type attemptKey struct {
		workflow int
		attempt  int
	}
	blocked := map[attemptKey]bool{}
	for _, reviewAttempt := range state.Reviews {
		if reviewAttempt.Status == taskstate.ReviewStatusBlocked {
			blocked[attemptKey{workflow: reviewAttempt.Address.Workflow, attempt: reviewAttempt.Attempt}] = false
		}
	}
	for _, run := range state.Runs {
		if run.ReviewFollowUp == nil {
			continue
		}
		key := attemptKey{workflow: run.Address.Workflow, attempt: run.ReviewFollowUp.ReviewAttempt}
		if _, ok := blocked[key]; ok {
			blocked[key] = true
		}
	}
	return countTrueValues(blocked)
}

func repairCycleCountFromWork(state taskstate.TaskState) int {
	type phaseKey struct {
		workflow int
		phase    int
	}
	blocked := map[phaseKey]bool{}
	for _, reviewAttempt := range state.Reviews {
		if reviewAttempt.Status == taskstate.ReviewStatusBlocked {
			blocked[phaseKey{workflow: reviewAttempt.Address.Workflow, phase: reviewAttempt.Address.Phase}] = false
		}
	}
	if len(blocked) == 0 {
		return 0
	}
	for wi := range state.Work.Workflows {
		for _, phase := range state.Work.Workflows[wi].Phases {
			impl, ok := phase.(*work.ImplementationPhase)
			if !ok || impl == nil {
				continue
			}
			if impl.FollowUp != nil {
				key := phaseKey{workflow: wi, phase: impl.FollowUp.Phase}
				if _, isBlocked := blocked[key]; isBlocked {
					blocked[key] = true
				}
			}
			for _, target := range impl.TargetFindings {
				key := phaseKey{workflow: wi, phase: target.Phase}
				if _, isBlocked := blocked[key]; isBlocked {
					blocked[key] = true
				}
			}
		}
	}
	return countTrueValues(blocked)
}

func countTrueValues[K comparable](entries map[K]bool) int {
	count := 0
	for _, matched := range entries {
		if matched {
			count++
		}
	}
	return count
}

func firstReviewPassed(state taskstate.TaskState) bool {
	if len(state.Reviews) == 0 {
		return false
	}
	first := state.Reviews[0]
	for _, candidate := range state.Reviews[1:] {
		if reviewComesBefore(candidate, first) {
			first = candidate
		}
	}
	return first.Status == taskstate.ReviewStatusPassed
}

func reviewComesBefore(a taskstate.ReviewAttempt, b taskstate.ReviewAttempt) bool {
	if a.Address.Workflow != b.Address.Workflow {
		return a.Address.Workflow < b.Address.Workflow
	}
	if a.Address.Phase != b.Address.Phase {
		return a.Address.Phase < b.Address.Phase
	}
	if a.Attempt > 0 && b.Attempt > 0 && a.Attempt != b.Attempt {
		return a.Attempt < b.Attempt
	}
	if !a.StartedAt.IsZero() && !b.StartedAt.IsZero() && !a.StartedAt.Equal(b.StartedAt) {
		return a.StartedAt.Before(b.StartedAt)
	}
	return false
}

func repeatReviewCount(state taskstate.TaskState) int {
	if len(state.Reviews) <= 1 {
		return 0
	}
	countsByWorkflow := map[int]int{}
	for _, reviewAttempt := range state.Reviews {
		countsByWorkflow[reviewAttempt.Address.Workflow]++
	}
	repeats := 0
	for _, count := range countsByWorkflow {
		if count > 1 {
			repeats += count - 1
		}
	}
	return repeats
}

type repositoryFilter map[string]struct{}

func newRepositoryFilter(values []string) repositoryFilter {
	filter := repositoryFilter{}
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" {
			continue
		}
		filter[value] = struct{}{}
	}
	return filter
}

func (f repositoryFilter) matches(repository taskmodel.Repository) bool {
	if len(f) == 0 {
		return true
	}
	_, idOK := f[strings.ToLower(strings.TrimSpace(repository.ID))]
	_, nameOK := f[strings.ToLower(strings.TrimSpace(repository.Name))]
	return idOK || nameOK
}
