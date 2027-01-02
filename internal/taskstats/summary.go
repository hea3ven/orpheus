package taskstats

import (
	"math"
	"slices"
	"time"
)

// DurationSummary summarizes a per-task duration distribution and its coverage.
type DurationSummary struct {
	Selected   int
	Applicable int
	Known      int
	Mean       time.Duration
	MeanNanos  float64
	Median     time.Duration
	P75        time.Duration
	HasSD      bool
	SD         time.Duration
	SDNanos    float64
}

// IntSummary summarizes a per-task integer distribution (such as repair cycles or executions).
type IntSummary struct {
	Selected   int
	Applicable int
	Known      int
	Total      int
	Mean       float64
	Median     float64
	P75        float64
	HasSD      bool
	SD         float64
}

// TokenSummary summarizes whole-task or role-scoped token usage.
// KnownTotal includes measured executions from incomplete tasks;
// Mean, Median, P75, and SD include only complete applicable tasks.
type TokenSummary struct {
	Selected     int
	Applicable   int
	Complete     int
	HasTotal     bool
	TotalPartial bool
	KnownTotal   int64
	Mean         float64
	Median       float64
	P75          float64
	HasSD        bool
	SD           float64
}

// CostSummary summarizes whole-task or role-scoped estimated USD cost in micro-USD.
// KnownTotalMicroUSD includes measured executions from incomplete tasks;
// MeanMicroUSD, MedianMicroUSD, P75MicroUSD, and SDMicroUSD include only complete applicable tasks.
type CostSummary struct {
	Selected           int
	Applicable         int
	Complete           int
	HasTotal           bool
	TotalPartial       bool
	KnownTotalMicroUSD int64
	MeanMicroUSD       float64
	MedianMicroUSD     float64
	P75MicroUSD        float64
	HasSD              bool
	SDMicroUSD         float64
	Bases              CostBases
}

// RoleSummary summarizes executions, timing, tokens, and cost for one role.
type RoleSummary struct {
	Tasks      int
	Executions int
	Elapsed    DurationSummary
	Working    DurationSummary
	Agent      DurationSummary
	Tools      DurationSummary
	Tokens     TokenSummary
	Cost       CostSummary
}

// ImplementationSummary summarizes implementation-scoped counts, timings, and usage.
type ImplementationSummary struct {
	BuiltTasks  int
	Attempts    int
	Failures    int
	Interrupted int
	Handoff     DurationSummary
	Role        RoleSummary
}

// ReviewSummary summarizes review outcomes, intervals, repair cycles, and AI review usage.
type ReviewSummary struct {
	ReviewedTasks           int
	Attempts                int
	AttemptCounts           IntSummary
	AIReviewedTasks         int
	ManualOnlyTasks         int
	ChecksOnlyTasks         int
	ManualParticipatedTasks int
	FirstPassTasks          int
	RepairedTasks           int
	BlockedAttempts         int
	OperationalFailures     int
	AbortedAttempts         int
	PausedAttempts          int
	RepeatReviews           int
	ReviewDuration          DurationSummary
	RepairCycles            IntSummary
	AIRole                  RoleSummary
}

// GroupSummary is the shared metric summary for any partition of completed tasks.
type GroupSummary struct {
	Selected            int
	TasksWithExecutions int
	Executions          int
	ExecutionCounts     IntSummary
	Full                DurationSummary
	Flow                DurationSummary
	Working             DurationSummary
	Agent               DurationSummary
	Tools               DurationSummary
	ReviewIntervals     DurationSummary
	Tokens              TokenSummary
	Cost                CostSummary

	Implementation ImplementationSummary
	Review         ReviewSummary
	SyncConflict   RoleSummary
}

// Summarize computes all shared per-task metrics and coverage summaries over
// a partition of completed task observations.
func Summarize(observations []TaskObservation) GroupSummary {
	selected := len(observations)
	summary := GroupSummary{Selected: selected}
	if selected == 0 {
		return summary
	}

	whole := summarizeUsage(observations, func(o TaskObservation) UsageObservation { return o.Whole })
	implRole := summarizeUsage(observations, func(o TaskObservation) UsageObservation { return o.Implementation.Usage })
	reviewRole := summarizeUsage(observations, func(o TaskObservation) UsageObservation { return o.Review.AIUsage })
	syncRole := summarizeUsage(observations, func(o TaskObservation) UsageObservation { return o.SyncConflict })

	execCounts := make([]int, len(observations))
	for i, obs := range observations {
		execCounts[i] = obs.Whole.Executions
	}

	summary.TasksWithExecutions = whole.Tasks
	summary.Executions = whole.Executions
	summary.ExecutionCounts = summarizeInts(selected, execCounts)
	summary.Full = summarizeDurations(observations, func(o TaskObservation) DurationValue { return o.Full })
	summary.Flow = summarizeDurations(observations, func(o TaskObservation) DurationValue { return o.Flow })
	summary.Working = whole.Working
	summary.Agent = whole.Agent
	summary.Tools = whole.Tools
	summary.ReviewIntervals = summarizeDurations(observations, func(o TaskObservation) DurationValue { return o.Review.Duration })
	summary.Tokens = whole.Tokens
	summary.Cost = whole.Cost
	summary.Implementation = summarizeImplementation(observations, implRole)
	summary.Review = summarizeReview(observations, reviewRole, summary.ReviewIntervals)
	summary.SyncConflict = syncRole
	return summary
}

func summarizeImplementation(observations []TaskObservation, role RoleSummary) ImplementationSummary {
	impl := ImplementationSummary{
		Handoff: summarizeDurations(observations, func(o TaskObservation) DurationValue { return o.Implementation.Handoff }),
		Role:    role,
	}
	for _, obs := range observations {
		if obs.Implementation.Built {
			impl.BuiltTasks++
		}
		impl.Attempts += obs.Implementation.Attempts
		impl.Failures += obs.Implementation.Failures
		impl.Interrupted += obs.Implementation.Interrupted
	}
	return impl
}

func summarizeReview(observations []TaskObservation, aiRole RoleSummary, reviewDuration DurationSummary) ReviewSummary {
	rev := ReviewSummary{
		ReviewDuration: reviewDuration,
		AIRole:         aiRole,
	}
	attemptValues := make([]int, 0, len(observations))
	cycleValues := make([]int, 0, len(observations))
	for _, obs := range observations {
		r := obs.Review
		if r.Reviewed {
			rev.ReviewedTasks++
			attemptValues = append(attemptValues, r.Attempts)
		}
		rev.Attempts += r.Attempts
		if r.AIReviewed {
			rev.AIReviewedTasks++
		}
		if r.ManualOnly {
			rev.ManualOnlyTasks++
		}
		if r.ChecksOnly {
			rev.ChecksOnlyTasks++
		}
		if r.ManualParticipated {
			rev.ManualParticipatedTasks++
		}
		if r.FirstPass {
			rev.FirstPassTasks++
		}
		if r.Repaired {
			rev.RepairedTasks++
		}
		rev.BlockedAttempts += r.Blocked
		rev.OperationalFailures += r.OperationalFails
		rev.AbortedAttempts += r.Aborted
		rev.PausedAttempts += r.Paused
		rev.RepeatReviews += r.RepeatReviews
		cycleValues = append(cycleValues, r.RepairCycles)
	}
	rev.AttemptCounts = summarizeInts(len(observations), attemptValues)
	rev.RepairCycles = summarizeInts(len(observations), cycleValues)
	return rev
}

func summarizeUsage(observations []TaskObservation, pick func(TaskObservation) UsageObservation) RoleSummary {
	selected := len(observations)
	role := RoleSummary{
		Elapsed: DurationSummary{Selected: selected},
		Working: DurationSummary{Selected: selected},
		Agent:   DurationSummary{Selected: selected},
		Tools:   DurationSummary{Selected: selected},
		Tokens:  TokenSummary{Selected: selected},
		Cost:    CostSummary{Selected: selected},
	}

	var elapsedVals, workingVals, agentVals, toolVals []time.Duration
	var completeTokens, completeCosts []float64

	for _, obs := range observations {
		u := pick(obs)
		if u.Executions > 0 {
			role.Tasks++
			role.Executions += u.Executions
		}
		elapsedVals = collectDuration(&role.Elapsed, elapsedVals, u.Elapsed)
		workingVals = collectDuration(&role.Working, workingVals, u.Working)
		agentVals = collectDuration(&role.Agent, agentVals, u.Agent)
		toolVals = collectDuration(&role.Tools, toolVals, u.Tools)
		completeTokens = collectTokens(&role.Tokens, completeTokens, u)
		completeCosts = collectCost(&role.Cost, completeCosts, u)
	}

	finishDurationSummary(&role.Elapsed, elapsedVals)
	finishDurationSummary(&role.Working, workingVals)
	finishDurationSummary(&role.Agent, agentVals)
	finishDurationSummary(&role.Tools, toolVals)
	finishTokenSummary(&role.Tokens, completeTokens)
	finishCostSummary(&role.Cost, completeCosts)
	return role
}

func collectDuration(summary *DurationSummary, values []time.Duration, dv DurationValue) []time.Duration {
	if !dv.Applicable {
		return values
	}
	summary.Applicable++
	if dv.Known {
		values = append(values, dv.Value)
	}
	return values
}

func collectTokens(summary *TokenSummary, complete []float64, u UsageObservation) []float64 {
	if !u.TokensApplicable {
		return complete
	}
	summary.Applicable++
	if u.TokensMeasured {
		summary.HasTotal = true
		summary.KnownTotal += u.KnownTokens
	}
	if u.TokensComplete {
		complete = append(complete, float64(u.KnownTokens))
	}
	return complete
}

func collectCost(summary *CostSummary, complete []float64, u UsageObservation) []float64 {
	if !u.CostApplicable {
		return complete
	}
	summary.Applicable++
	if u.CostMeasured {
		summary.HasTotal = true
		summary.KnownTotalMicroUSD += u.KnownCostMicroUSD
		summary.Bases.Merge(u.CostBases)
	}
	if u.CostComplete {
		complete = append(complete, float64(u.KnownCostMicroUSD))
	}
	return complete
}

func summarizeDurations(observations []TaskObservation, pick func(TaskObservation) DurationValue) DurationSummary {
	summary := DurationSummary{Selected: len(observations)}
	values := make([]time.Duration, 0, len(observations))
	for _, obs := range observations {
		dv := pick(obs)
		if !dv.Applicable {
			continue
		}
		summary.Applicable++
		if dv.Known {
			values = append(values, dv.Value)
		}
	}
	finishDurationSummary(&summary, values)
	return summary
}

func finishDurationSummary(summary *DurationSummary, values []time.Duration) {
	summary.Known = len(values)
	if len(values) == 0 {
		return
	}
	slices.Sort(values)
	floats := make([]float64, len(values))
	for i, v := range values {
		floats[i] = float64(v)
	}
	meanNanos := meanFloat64(floats)
	summary.MeanNanos = meanNanos
	summary.Mean = time.Duration(math.Round(meanNanos))
	summary.Median = medianDuration(values)
	summary.P75 = p75Duration(values)
	if sdNanos, ok := sampleSDFloat64(floats, meanNanos); ok {
		summary.HasSD = true
		summary.SDNanos = sdNanos
		summary.SD = time.Duration(math.Round(sdNanos))
	}
}

func summarizeInts(selected int, values []int) IntSummary {
	summary := IntSummary{
		Selected:   selected,
		Applicable: len(values),
		Known:      len(values),
	}
	if len(values) == 0 {
		return summary
	}
	floats := make([]float64, len(values))
	for i, v := range values {
		summary.Total += v
		floats[i] = float64(v)
	}
	slices.Sort(floats)
	summary.Mean = meanFloat64(floats)
	summary.Median = medianFloat64(floats)
	summary.P75 = p75Float64(floats)
	summary.SD, summary.HasSD = sampleSDFloat64(floats, summary.Mean)
	return summary
}

func finishTokenSummary(summary *TokenSummary, completeValues []float64) {
	summary.Complete = len(completeValues)
	summary.TotalPartial = summary.HasTotal && summary.Complete < summary.Applicable
	if len(completeValues) == 0 {
		return
	}
	slices.Sort(completeValues)
	summary.Mean = meanFloat64(completeValues)
	summary.Median = medianFloat64(completeValues)
	summary.P75 = p75Float64(completeValues)
	summary.SD, summary.HasSD = sampleSDFloat64(completeValues, summary.Mean)
}

func finishCostSummary(summary *CostSummary, completeValues []float64) {
	summary.Complete = len(completeValues)
	summary.TotalPartial = summary.HasTotal && summary.Complete < summary.Applicable
	if len(completeValues) == 0 {
		return
	}
	slices.Sort(completeValues)
	summary.MeanMicroUSD = meanFloat64(completeValues)
	summary.MedianMicroUSD = medianFloat64(completeValues)
	summary.P75MicroUSD = p75Float64(completeValues)
	summary.SDMicroUSD, summary.HasSD = sampleSDFloat64(completeValues, summary.MeanMicroUSD)
}

func sampleSDFloat64(values []float64, mean float64) (float64, bool) {
	if len(values) < 2 {
		return 0, false
	}
	var sumSq float64
	for _, v := range values {
		diff := v - mean
		sumSq += diff * diff
	}
	return math.Sqrt(sumSq / float64(len(values)-1)), true
}

func medianDuration(sorted []time.Duration) time.Duration {
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

func p75Duration(sorted []time.Duration) time.Duration {
	return sorted[nearestRankP75Index(len(sorted))]
}

func meanFloat64(values []float64) float64 {
	var sum float64
	for _, v := range values {
		sum += v
	}
	return sum / float64(len(values))
}

func medianFloat64(sorted []float64) float64 {
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

func p75Float64(sorted []float64) float64 {
	return sorted[nearestRankP75Index(len(sorted))]
}

// nearestRankP75Index returns the 0-based index for rank ceil(0.75 * n).
func nearestRankP75Index(n int) int {
	if n <= 1 {
		return 0
	}
	rank := (3*n + 3) / 4
	return rank - 1
}
