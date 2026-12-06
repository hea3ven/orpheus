package agent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/pathutil"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testguard"
)

const (
	codexUsageCorrelationSlack       = 2 * time.Minute
	codexUsageClosestSessionMaxDelay = 15 * time.Second
	codexUsageClosestSessionMinGap   = 30 * time.Second
	codexUsageClosestSessionRatio    = 5
)

// CodexUsageCaptureOptions describes the launched Codex-backed process.
type CodexUsageCaptureOptions struct {
	ExecutionDir  string
	ExecutionDirs []string
	StartedAt     time.Time
	Env           map[string]string
}

// CaptureCodexUsage correlates an Orpheus run with one Codex session log.
// CaptureUsage combines this observation with launch facts for pricing.
func CaptureCodexUsage(opts CodexUsageCaptureOptions) taskstate.RecordRunUsageOptions {
	return captureCodexUsage(opts, taskstate.AgentExecution{Harness: codexHarness, StartedAt: opts.StartedAt})
}

func captureCodexUsage(opts CodexUsageCaptureOptions, execution taskstate.AgentExecution) taskstate.RecordRunUsageOptions {
	root, err := codexRoot(opts.Env)
	if err != nil {
		return unknownUsage("codex_home_unavailable: "+err.Error(), 0)
	}

	candidates, err := matchingCodexSessions(filepath.Join(root, "sessions"), opts)
	if err != nil {
		return unknownUsage("read_codex_sessions_failed: "+err.Error(), 0)
	}
	switch len(candidates) {
	case 0:
		return unknownUsage("no_matching_codex_session", 0)
	case 1:
		return usageFromCodexSession(candidates[0], execution)
	default:
		descriptors := codexUsageCaptureCandidates(candidates, opts.StartedAt)
		if candidate, ok := closestCodexSession(candidates, opts.StartedAt); ok {
			result := usageFromCodexSession(candidate, execution)
			if result.UsageCapture.Reason != UsageCaptureReasonMeasuredCodexZero {
				result.UsageCapture.Reason = "matched_closest_codex_session"
			}
			result.UsageCapture.CandidateCount = len(candidates)
			result.Candidates = descriptors
			return result
		}
		return taskstate.RecordRunUsageOptions{
			Candidates: descriptors,
			UsageCapture: taskstate.AgentUsageCapture{
				Status:         taskstate.UsageCaptureAmbiguous,
				Reason:         "multiple_matching_codex_sessions",
				CandidateCount: len(candidates),
			},
		}
	}
}

func codexUsageCaptureCandidates(
	candidates []codexSessionCandidate,
	startedAt time.Time,
) []taskstate.UsageCaptureCandidate {
	descriptors := make([]taskstate.UsageCaptureCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		descriptors = append(descriptors, taskstate.UsageCaptureCandidate{
			SessionID:         candidate.id,
			LogPath:           candidate.path,
			CWD:               candidate.cwd,
			Model:             candidate.model,
			StartedAt:         candidate.startedAt,
			StartOffsetMillis: codexSessionStartOffset(candidate, startedAt).Milliseconds(),
		})
	}
	return descriptors
}

func closestCodexSession(
	candidates []codexSessionCandidate,
	startedAt time.Time,
) (codexSessionCandidate, bool) {
	sort.Slice(candidates, func(i int, j int) bool {
		return codexSessionStartOffset(candidates[i], startedAt) <
			codexSessionStartOffset(candidates[j], startedAt)
	})
	closestOffset := codexSessionStartOffset(candidates[0], startedAt)
	secondOffset := codexSessionStartOffset(candidates[1], startedAt)
	closeEnough := closestOffset <= codexUsageClosestSessionMaxDelay
	clearlyCloser := secondOffset >= closestOffset*codexUsageClosestSessionRatio
	largeEnoughGap := secondOffset-closestOffset >= codexUsageClosestSessionMinGap
	return candidates[0], closeEnough && clearlyCloser && largeEnoughGap
}

func codexSessionStartOffset(candidate codexSessionCandidate, startedAt time.Time) time.Duration {
	offset := candidate.startedAt.Sub(startedAt)
	if offset < 0 {
		return -offset
	}
	return offset
}

func codexRoot(env map[string]string) (string, error) {
	if env == nil {
		env = map[string]string{}
	}
	if value := strings.TrimSpace(env["CODEX_HOME"]); value != "" {
		if !filepath.IsAbs(value) {
			return "", fmt.Errorf("CODEX_HOME must be absolute, got %q", value)
		}
		return filepath.Clean(value), nil
	}
	home := strings.TrimSpace(env["HOME"])
	if home == "" {
		if testguard.IsTestProcess() {
			home = testguard.IsolatedUsageRoots().Home
		} else {
			var err error
			home, err = os.UserHomeDir()
			if err != nil {
				return "", err
			}
		}
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("HOME must be absolute, got %q", home)
	}
	return filepath.Join(filepath.Clean(home), ".codex"), nil
}

type codexSessionCandidate struct {
	path             string
	id               string
	cwd              string
	model            string
	turnModel        string
	modelsDisagree   bool
	startedAt        time.Time
	usage            *taskstate.AgentUsage
	usageCounters    codexTokenCounters
	minimum          codexUsageBounds
	cacheFloor       codexCacheFloorBounds
	zeroDisqualified bool
}

func matchingCodexSessions(root string, opts CodexUsageCaptureOptions) ([]codexSessionCandidate, error) {
	var candidates []codexSessionCandidate
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		if session, parseErr := parseCodexSession(path); parseErr == nil && codexSessionMatches(session, opts) {
			candidates = append(candidates, session)
		}
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return candidates, nil
}

func codexSessionMatches(session codexSessionCandidate, opts CodexUsageCaptureOptions) bool {
	if !codexSessionCWDMatches(session.cwd, opts) {
		return false
	}
	started := opts.StartedAt.Add(-codexUsageCorrelationSlack)
	finished := opts.StartedAt.Add(codexUsageCorrelationSlack)
	return !session.startedAt.Before(started) && !session.startedAt.After(finished)
}

func codexSessionCWDMatches(cwd string, opts CodexUsageCaptureOptions) bool {
	cleanCWD := cleanCodexExecutionDir(cwd)
	if cleanCWD == "" {
		return false
	}
	for _, dir := range codexExecutionDirs(opts) {
		if cleanCWD == dir {
			return true
		}
	}
	return false
}

func codexExecutionDirs(opts CodexUsageCaptureOptions) []string {
	dirs := make([]string, 0, len(opts.ExecutionDirs)+1)
	dirs = appendCleanCodexExecutionDir(dirs, opts.ExecutionDir)
	for _, dir := range opts.ExecutionDirs {
		dirs = appendCleanCodexExecutionDir(dirs, dir)
	}
	return dirs
}

func appendCleanCodexExecutionDir(dirs []string, dir string) []string {
	cleaned := cleanCodexExecutionDir(dir)
	if cleaned == "" {
		return dirs
	}
	for _, existing := range dirs {
		if existing == cleaned {
			return dirs
		}
	}
	return append(dirs, cleaned)
}

func cleanCodexExecutionDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if filepath.IsAbs(dir) {
		if canonicalDir, err := pathutil.CanonicalAbs(dir); err == nil {
			return canonicalDir
		}
	}
	return filepath.Clean(dir)
}

type codexLogRecord struct {
	Timestamp json.RawMessage `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

// codexCounterCheckpoint verifies a persisted boundary against the native log.
type codexCounterCheckpoint struct {
	before             time.Time
	from               *codexCounterCheckpoint // Lower boundary of an unchanged interval, if any.
	want               *taskstate.AgentUsage
	count              *codexTokenCount
	components         codexTokenCounters
	intervalCalls      codexUsageBounds
	trailingComponents codexTokenCounters
	minimum            codexUsageBounds
	beforeCount        codexUsageBounds
	trailingConflict   bool
	undatedBadCounters bool
	conflict           bool
}

func (checkpoint *codexCounterCheckpoint) observe(count *codexTokenCount, at time.Time) {
	if at.IsZero() {
		// An undated count may fall before this cutoff. Rate-limit-only
		// events never reach here because they have no counters.
		checkpoint.undatedBadCounters = checkpoint.undatedBadCounters || count.malformed || count.lastCallConflicts
		checkpoint.observeUnchanged(count)
		return
	}
	if at.Before(checkpoint.before) {
		prior := checkpoint.minimum
		checkpoint.minimum.includeCount(count)
		// Only a measured total (or an unusable observation) replaces the
		// endpoint. Partial reports constrain it without measuring a total.
		switch {
		case count.totalKnown || count.malformed || count.lastCallConflicts:
			checkpoint.count, checkpoint.beforeCount = count, prior
			checkpoint.trailingComponents = codexTokenCounters{}
			checkpoint.trailingConflict = false
		case count.lastCallUnusable:
			// Unusable detail cannot verify equality or replace the endpoint.
			checkpoint.trailingConflict = true
		case !count.lastOnly:
			checkpoint.trailingConflict = checkpoint.trailingConflict || !checkpoint.trailingComponents.agreeWith(checkpoint.withVerifiedCache(count.boundaryCounters()))
		}
		if checkpoint.from != nil && !at.Before(checkpoint.from.before) {
			checkpoint.observeUnchanged(count)
		}
	}
}

func (checkpoint *codexCounterCheckpoint) observeUnchanged(count *codexTokenCount) {
	want := checkpoint.want.TotalTokens
	checkpoint.intervalCalls.include(count.lastCallBounds())
	checkpoint.conflict = checkpoint.conflict || count.malformed || count.lastCallUnusable || count.lastCallConflicts ||
		(count.totalKnown && count.usage.TotalTokens != want) ||
		!checkpoint.components.agreeWith(checkpoint.withVerifiedCache(count.boundaryCounters())) || !checkpoint.components.fitTotal(want)
}

func (checkpoint *codexCounterCheckpoint) verified(unchanged bool) bool {
	count := checkpoint.count
	if count != nil && (count.malformed || count.lastCallConflicts) {
		return false
	}
	if !unchanged && !needsNativeCodexTotal(*checkpoint.want) {
		// Ordinarily the saved total must fit the dated lower bounds. If
		// an undated contradiction could have supplied it, require a
		// matching dated measurement rather than relying on that snapshot.
		return (!checkpoint.undatedBadCounters || checkpoint.matchesEndpoint()) &&
			checkpoint.minimum.fitsSavedUsage(*checkpoint.want)
	}
	if checkpoint.conflict || checkpoint.trailingConflict || count == nil {
		return false
	}
	// Unusable last-call detail cannot prove zero, but is not evidence
	// against an independently measured positive endpoint.
	if count.lastCallUnusable && (unchanged || count.usage.TotalTokens == 0) {
		return false
	}
	if !checkpoint.matchesEndpoint() {
		return false
	}
	total := count.usage.TotalTokens
	// Compare with native component evidence, not the zero-filled persisted
	// snapshot. Two reported values must agree; an omitted field says nothing.
	evidence := checkpoint.withVerifiedCache(checkpoint.components)
	if !evidence.agreeWith(checkpoint.withVerifiedCache(count.boundaryCounters())) ||
		!evidence.agreeWith(checkpoint.withVerifiedCache(checkpoint.trailingComponents)) {
		return false
	}
	minimum := checkpoint.minimum
	minimum.cacheConflict = minimum.cacheConflict || checkpoint.want.CachedInputUnverified
	minimum.include(checkpoint.intervalCalls)
	if lower := checkpoint.from; lower != nil {
		if lower.count == nil || !evidence.agreeWith(lower.withVerifiedCache(lower.count.boundaryCounters())) ||
			!evidence.agreeWith(lower.withVerifiedCache(lower.trailingComponents)) {
			return false
		}
		minimum.include(lower.minimum)
		minimum.include(lower.intervalCalls)
	}
	return evidence.fitTotal(total) && minimum.fit(evidence.withImpliedParents(total), total)
}

func (checkpoint *codexCounterCheckpoint) withVerifiedCache(counters codexTokenCounters) codexTokenCounters {
	if checkpoint.want.CachedInputUnverified || checkpoint.minimum.cacheConflict {
		counters.Cached = nil
	}
	return counters
}

func (checkpoint *codexCounterCheckpoint) matchesEndpoint() bool {
	count := checkpoint.count
	if count == nil || !count.totalKnown {
		return false
	}
	// Evidence flags are not native counters.
	want := *checkpoint.want
	want.CachedInputUnverified = false
	want.CachedInputMeasuredZero = false
	want.ReasoningOutputMeasuredZero = false
	observed, _ := count.billableBreakdown(checkpoint.minimum, checkpoint.beforeCount)
	// Historical snapshots could omit detail now inferred from bounds.
	if count.reported.Input == nil && want.InputTokens == 0 {
		observed.InputTokens = 0
	}
	if count.reported.Output == nil && want.OutputTokens == 0 {
		observed.OutputTokens = 0
	}
	if (count.reported.Cached == nil && want.CachedInputTokens == 0) || checkpoint.minimum.cacheConflict || checkpoint.want.CachedInputUnverified {
		want.CachedInputTokens, observed.CachedInputTokens = 0, 0
	}
	return observed == want
}

type codexTokenCount struct {
	usage             taskstate.AgentUsage
	reported          codexTokenCounters
	totalKnown        bool
	malformed         bool
	lastCall          codexCallObservation
	lastCallUnusable  bool
	lastCallConflicts bool
	cacheConflict     bool
	lastOnly          bool
}

type codexTokenCounters struct {
	Input     *int `json:"input_tokens"`
	Cached    *int `json:"cached_input_tokens"`
	Output    *int `json:"output_tokens"`
	Reasoning *int `json:"reasoning_output_tokens"`
	Total     *int `json:"total_tokens"`
}

// agreeWith accumulates reported components. Totals are checked separately.
func (seen *codexTokenCounters) agreeWith(reported codexTokenCounters) bool {
	for _, field := range []struct {
		seen     **int
		reported *int
	}{
		{&seen.Input, reported.Input},
		{&seen.Cached, reported.Cached},
		{&seen.Output, reported.Output},
		{&seen.Reasoning, reported.Reasoning},
	} {
		if field.reported == nil {
			continue
		}
		if *field.seen != nil && **field.seen != *field.reported {
			return false
		}
		*field.seen = field.reported
	}
	return true
}

// fitTotal checks whether the reported fields can describe one token total.
// Cache and reasoning are subsets of input and output respectively.
func (seen codexTokenCounters) fitTotal(total int) bool {
	exceeds := func(detail, parent *int) bool { return detail != nil && parent != nil && *detail > *parent }
	if exceeds(seen.Cached, seen.Input) || exceeds(seen.Reasoning, seen.Output) {
		return false
	}
	input := max(valueOrZero(seen.Input), valueOrZero(seen.Cached))
	output := max(valueOrZero(seen.Output), valueOrZero(seen.Reasoning))
	// Use subtraction to avoid overflow when checking input plus output.
	if input > total || output > total-input {
		return false
	}
	return seen.Input == nil || seen.Output == nil || output == total-input
}

// nonReadInput returns the measured difference, not a difference of bounds.
func (seen codexTokenCounters) nonReadInput() int {
	if seen.Input == nil || seen.Cached == nil {
		return 0
	}
	return *seen.Input - *seen.Cached
}

// subminimumInput records measured input, not a lower bound that might hide
// a cacheable request. Only the model's pricing policy can rule out reads.
func (seen codexTokenCounters) subminimumInput() int {
	if input := valueOrZero(seen.Input); input < minCacheableInputTokens {
		return input
	}
	return 0
}

// inputBelowCacheFloor uses only measured upper bounds on request input.
func (seen codexTokenCounters) inputBelowCacheFloor(totalKnown bool, total, outputLowerBound int) bool {
	if seen.Input != nil {
		return *seen.Input < minCacheableInputTokens
	}
	output := max(outputLowerBound, valueOrZero(seen.Output), valueOrZero(seen.Reasoning))
	return totalKnown && total-output < minCacheableInputTokens
}

// withImpliedParents constrains later snapshots without filling omitted usage fields.
func (seen codexTokenCounters) withImpliedParents(total int) codexTokenCounters {
	if seen.Input == nil && seen.Output != nil {
		seen.Input = new(total - *seen.Output)
	}
	if seen.Output == nil && seen.Input != nil {
		seen.Output = new(total - *seen.Input)
	}
	return seen
}

func parseCodexSession(path string, checkpoints ...*codexCounterCheckpoint) (codexSessionCandidate, error) {
	file, err := os.Open(path)
	if err != nil {
		return codexSessionCandidate{}, err
	}
	defer func() {
		_ = file.Close()
	}()

	session := codexSessionCandidate{path: path}
	scanner := bufio.NewScanner(file)
	buffer := make([]byte, 0, 64*1024)
	scanner.Buffer(buffer, 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) != 0 {
			session.applyLogLine(line, checkpoints)
		}
	}
	if err := scanner.Err(); err != nil {
		return codexSessionCandidate{}, err
	}
	if session.startedAt.IsZero() || strings.TrimSpace(session.cwd) == "" {
		return codexSessionCandidate{}, errors.New("missing session metadata")
	}
	if session.usage != nil && (session.minimum.cacheConflict ||
		(session.usageCounters.Cached == nil && session.minimum.CachedInputTokens > 0)) {
		// Partial reports can dispute an earlier snapshot without measuring a new total.
		session.usage.CachedInputUnverified = true
		session.usage.CachedInputMeasuredZero = false
	}
	return session, nil
}

func (session *codexSessionCandidate) applyLogLine(line []byte, checkpoints []*codexCounterCheckpoint) {
	var record codexLogRecord
	var recordedAt time.Time
	var count *codexTokenCount
	if err := json.Unmarshal(line, &record); err != nil {
		// An unreadable record may conceal counters and cannot be dated.
		count = &codexTokenCount{malformed: true}
	} else {
		// An invalid timestamp should not hide otherwise readable counters.
		var timestamp string
		if json.Unmarshal(record.Timestamp, &timestamp) == nil {
			recordedAt, _ = time.Parse(time.RFC3339Nano, timestamp)
		}
		switch record.Type {
		case "session_meta":
			applyCodexSessionMeta(session, record.Payload, recordedAt)
		case "turn_context":
			var turn struct{ Model string }
			if json.Unmarshal(record.Payload, &turn) == nil {
				session.observeTurnModel(turn.Model)
			}
		case "event_msg":
			count = session.readCodexTokenCount(record.Payload)
		}
	}
	if count == nil {
		return
	}
	session.applyTokenCount(count)
	for _, checkpoint := range checkpoints {
		checkpoint.observe(count, recordedAt)
	}
}

func (session *codexSessionCandidate) applyTokenCount(count *codexTokenCount) {
	positive := count.usage != (taskstate.AgentUsage{}) || count.lastCall.hasUsage() || count.cacheConflict
	session.zeroDisqualified = session.zeroDisqualified || positive || count.malformed || count.lastCallUnusable
	prior := session.minimum
	parentRegressed := !count.totalKnown && prior.parentRegressed(count.reported)
	session.minimum.includeCount(count)
	// Input can be measured even when output and total are missing.
	if !count.totalKnown && !count.malformed && !count.lastCallConflicts && count.reported.Input != nil {
		session.cacheFloor.observe(*count.reported.Input, session.minimum)
	}
	if parentRegressed || count.malformed || count.lastCallConflicts || (count.lastCallUnusable && !count.totalKnown) {
		session.usage = nil
		return
	}
	if count.totalKnown {
		parents := count.cumulativeCounters().withImpliedParents(count.usage.TotalTokens)
		if (count.usage.TotalTokens == 0 && session.zeroDisqualified) ||
			!session.fitsMeasuredUsage(parents, count.usage.TotalTokens) {
			session.usage = nil
		} else {
			session.recordUsage(count, prior)
		}
		return
	}
	if session.usage != nil {
		session.checkRetainedUsage(count.lastCall)
	}
}

// checkRetainedUsage constrains the earlier measurement without replacing it.
func (session *codexSessionCandidate) checkRetainedUsage(call codexCallObservation) {
	total := session.usage.TotalTokens
	parents := session.usageCounters.withImpliedParents(total)
	if !session.fitsMeasuredUsage(parents, total) {
		session.usage = nil
		return
	}
	session.checkCacheOutsideCall(call, parents, total)
}

// checkCacheOutsideCall applies the same checks to native, restored, and
// retained splits. The floor evidence is used only if pricing verifies it.
func (session *codexSessionCandidate) checkCacheOutsideCall(call codexCallObservation, parents codexTokenCounters, total int) {
	reads, capacity, known := call.outsideCache(parents, total, true)
	if !known {
		return
	}
	session.minimum.cacheConflict = session.minimum.cacheConflict || reads < session.priorReadsOutside(call) || reads > capacity
	session.minimum.subminimumReads = session.minimum.subminimumReads || (reads > 0 && capacity < minCacheableInputTokens)
}

// priorReadsOutside excludes overlap only when the call cannot have fit
// inside the earlier measurement, independently of its cache allocation.
func (session *codexSessionCandidate) priorReadsOutside(call codexCallObservation) int {
	if session.usage == nil || valueOrZero(session.usageCounters.Cached) == 0 {
		return 0
	}
	total := session.usage.TotalTokens
	if call.withoutCacheSplit().fit(session.usageCounters.withImpliedParents(total), total) {
		return 0
	}
	return *session.usageCounters.Cached
}

// fitsMeasuredUsage retains a positive total if only its cache split conflicts.
func (session *codexSessionCandidate) fitsMeasuredUsage(counters codexTokenCounters, total int) bool {
	if session.minimum.fit(counters, total) {
		return true
	}
	if total == 0 {
		return false
	}
	minimum := session.minimum
	minimum.cacheConflict = true
	if !minimum.fit(counters, total) {
		return false
	}
	session.minimum.cacheConflict = true
	return true
}

func (session *codexSessionCandidate) recordUsage(count *codexTokenCount, prior codexUsageBounds) {
	usage, counters := count.billableBreakdown(session.minimum, prior)
	parents := counters.withImpliedParents(usage.TotalTokens)
	session.checkCacheOutsideCall(count.lastCall, parents, usage.TotalTokens)
	usage.CachedInputMeasuredZero = valueOrZero(parents.Input) > 0 && counters.Cached != nil && *counters.Cached == 0
	usage.ReasoningOutputMeasuredZero = valueOrZero(parents.Output) > 0 && counters.Reasoning != nil && *counters.Reasoning == 0
	session.usage, session.usageCounters = &usage, counters
	if parents.Input != nil {
		session.cacheFloor.observe(*parents.Input, session.minimum)
	}
}

// codexCacheFloorBounds tracks non-read input proven only if the execution's
// model and date establish a cache floor. Each measured increment is counted
// once; omitted input does not establish a new interval boundary.
type codexCacheFloorBounds struct {
	input, nonReadInput int
	contradicted        bool
}

func (bounds *codexCacheFloorBounds) observe(input int, minimum codexUsageBounds) {
	increment := input - bounds.input
	if increment < 0 {
		return
	}
	if increment < minCacheableInputTokens {
		bounds.nonReadInput += increment
	}
	bounds.input = input
	bounds.nonReadInput = max(bounds.nonReadInput, minimum.nonReadInput, minimum.subminimumInput)
	// A later increase in non-read input cannot make impossible earlier reads valid.
	bounds.contradicted = bounds.contradicted || minimum.CachedInputTokens > input-bounds.nonReadInput
}

func applyCodexSessionMeta(session *codexSessionCandidate, payload json.RawMessage, fallback time.Time) {
	var meta map[string]any
	if err := json.Unmarshal(payload, &meta); err != nil {
		return
	}
	session.id = firstString(meta, "session_id", "id")
	session.cwd = firstString(meta, "cwd")
	session.model = firstString(meta, "model", "model_slug")
	if value := firstString(meta, "timestamp"); value != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
			session.startedAt = parsed.UTC()
		}
	}
	if session.startedAt.IsZero() {
		session.startedAt = fallback.UTC()
	}
}

func (session *codexSessionCandidate) observeTurnModel(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	if session.turnModel == "" {
		session.turnModel = model
	} else if session.turnModel != model {
		session.modelsDisagree = true
	}
}

func (session *codexSessionCandidate) modelConflictWith(selected string) bool {
	return session.modelsDisagree || (session.turnModel != "" &&
		((session.model != "" && session.turnModel != session.model) || (selected != "" && session.turnModel != selected)))
}

func (session *codexSessionCandidate) readCodexTokenCount(payload json.RawMessage) *codexTokenCount {
	var event struct {
		Type      string          `json:"type"`
		Info      json.RawMessage `json:"info"`
		FromModel string          `json:"from_model"`
		ToModel   string          `json:"to_model"`
	}
	if err := json.Unmarshal(payload, &event); err != nil {
		return nil
	}
	if event.Type == "model_reroute" {
		session.observeTurnModel(event.FromModel)
		session.observeTurnModel(event.ToModel)
	}
	if event.Type != "token_count" || len(event.Info) == 0 {
		return nil
	}
	var info struct {
		TotalTokenUsage json.RawMessage `json:"total_token_usage"`
		LastTokenUsage  json.RawMessage `json:"last_token_usage"`
	}
	if err := json.Unmarshal(event.Info, &info); err != nil {
		return &codexTokenCount{malformed: true}
	}
	lastCall, lastUsable := readCodexCallBounds(info.LastTokenUsage)
	count := codexTokenCount{lastCall: lastCall, lastCallUnusable: !lastUsable}
	count.readCumulativeCounters(info.TotalTokenUsage)
	count.cacheConflict = count.cacheConflict || lastCall.cacheConflict
	if count.malformed {
		return &count
	}
	if count.reported == (codexTokenCounters{}) && lastUsable {
		if !lastCall.hasUsage() && !count.cacheConflict {
			return nil
		}
		count.lastOnly = true
	}
	total := math.MaxInt
	if count.totalKnown {
		total = count.usage.TotalTokens
	}
	count.checkLastCall(total)
	return &count
}

func (count *codexTokenCount) checkLastCall(total int) {
	if count.lastCallUnusable {
		return
	}
	call, counters := count.lastCall, count.reported
	if reads, capacity, known := call.outsideCache(counters, total, count.totalKnown); known {
		count.cacheConflict = count.cacheConflict || reads < 0 || reads > capacity
	}
	if !count.cacheConflict && call.fit(counters, total) {
		return
	}
	// Separate cache-derived bounds from measured input/output and total.
	counters.Cached = nil
	count.lastCallConflicts = !call.withoutCacheSplit().fit(counters, total)
	count.cacheConflict = count.cacheConflict || !count.lastCallConflicts
}

// outsideCache compares exact reads with the most input that can fit outside
// the call. A total constrains capacity only when it was measured.
func (call codexCallObservation) outsideCache(counters codexTokenCounters, total int, totalKnown bool) (reads, capacity int, known bool) {
	if counters.Cached == nil || call.cached == nil {
		return 0, 0, false
	}
	limit := math.MaxInt
	if totalKnown && call.measuredTotal {
		limit = total - call.TotalTokens
	}
	if counters.Input != nil {
		limit = min(limit, *counters.Input-call.InputTokens)
	} else if totalKnown {
		output := max(valueOrZero(counters.Output), valueOrZero(counters.Reasoning), call.OutputTokens)
		limit = min(limit, max(0, total-output)-call.InputTokens)
	}
	return *counters.Cached - *call.cached, limit, true
}

// readCumulativeCounters validates the telemetry without folding a disputed
// cache subset into the validity of an independently measured positive total.
func (count *codexTokenCount) readCumulativeCounters(raw json.RawMessage) {
	if !count.decodeCumulativeCounters(raw) {
		count.malformed = true
		count.cacheConflict = false
		return
	}
	counters := count.reported
	total := math.MaxInt
	count.totalKnown = counters.Total != nil || (counters.Input != nil && counters.Output != nil)
	if count.totalKnown {
		total = count.usage.TotalTokens
	}
	badCache := count.cacheConflict || !counters.fitTotal(total)
	counters.Cached = nil
	// Partial reports can dispute a split without replacing a measured total.
	// Contradictory zero reports still cannot establish measured zero usage.
	count.malformed = !counters.fitTotal(total) || (badCache && total == 0)
	count.cacheConflict = badCache && !count.malformed
}

func decodeCodexCounters(raw json.RawMessage) (counters codexTokenCounters, badCache, ok bool) {
	// Shadow the cache field so a bad cache value cannot prevent decoding
	// independent counters. A null value remains an ordinary omission.
	var wire struct {
		codexTokenCounters
		Cached json.RawMessage `json:"cached_input_tokens"`
	}
	if len(raw) != 0 && json.Unmarshal(raw, &wire) != nil {
		return codexTokenCounters{}, false, false
	}
	counters = wire.codexTokenCounters
	badCache = len(wire.Cached) != 0 && (json.Unmarshal(wire.Cached, &counters.Cached) != nil || valueOrZero(counters.Cached) < 0)
	if badCache {
		counters.Cached = nil
	}
	return counters, badCache, true
}

func (count *codexTokenCount) decodeCumulativeCounters(raw json.RawMessage) bool {
	counters, badCache, ok := decodeCodexCounters(raw)
	if !ok {
		return false
	}
	count.cacheConflict = badCache
	usage := &count.usage
	for _, counter := range []struct{ value, target *int }{
		{counters.Input, &usage.InputTokens},
		{counters.Cached, &usage.CachedInputTokens},
		{counters.Output, &usage.OutputTokens},
		{counters.Reasoning, &usage.ReasoningOutputTokens},
		{counters.Total, &usage.TotalTokens},
	} {
		if counter.value == nil {
			continue
		}
		if *counter.value < 0 {
			return false
		}
		*counter.target = *counter.value
	}
	// Only complete parents can supply an absent total. A reported total,
	// including zero, must agree with the reported components.
	if counters.Total == nil && counters.Input != nil && counters.Output != nil {
		if usage.OutputTokens > math.MaxInt-usage.InputTokens {
			return false
		}
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	}
	count.reported = counters
	return true
}

// wholeCallCacheReads are cumulative only when both measured totals agree.
func (count *codexTokenCount) wholeCallCacheReads() *int {
	if count.totalKnown && count.lastCall.measuredTotal && count.lastCall.TotalTokens == count.usage.TotalTokens {
		return count.lastCall.cached
	}
	return nil
}

func (count *codexTokenCount) cumulativeCounters() codexTokenCounters {
	counters := count.reported
	if counters.Cached == nil {
		counters.Cached = count.wholeCallCacheReads()
	}
	return counters
}

func (count *codexTokenCount) boundaryCounters() codexTokenCounters {
	counters := count.cumulativeCounters()
	if count.cacheConflict {
		counters.Cached = nil
	}
	return counters
}

func (count *codexTokenCount) cumulativeBounds() codexUsageBounds {
	counters := count.cumulativeCounters()
	if count.totalKnown {
		counters = counters.withImpliedParents(count.usage.TotalTokens)
	}
	lower := count.usage
	lower.InputTokens, lower.OutputTokens = valueOrZero(counters.Input), valueOrZero(counters.Output)
	lower.CachedInputTokens = valueOrZero(counters.Cached)
	return codexUsageBounds{
		AgentUsage: lower, nonReadInput: counters.nonReadInput(), subminimumInput: counters.subminimumInput(),
		// The last call's reads are part of the cumulative input even
		// when its cached count is absent from the cumulative object.
		subminimumReads: max(lower.CachedInputTokens, count.lastCall.CachedInputTokens) > 0 &&
			counters.inputBelowCacheFloor(count.totalKnown, lower.TotalTokens, count.lastCall.OutputTokens),
	}
}

// billableBreakdown restores omitted counts only when the corresponding lower
// bounds account for the whole measurement. It does not change native presence.
func (count *codexTokenCount) billableBreakdown(bounds, prior codexUsageBounds) (taskstate.AgentUsage, codexTokenCounters) {
	usage, counters := count.usage, count.cumulativeCounters()
	// With only one native parent, keep its measurement but require
	// independent evidence for the missing parent.
	parents := bounds
	if (counters.Input == nil) != (counters.Output == nil) {
		parents = prior
		parents.include(count.lastCallBounds())
	}
	parents.cacheConflict = bounds.cacheConflict
	input, output, fit := parents.minimumParents(counters, usage.TotalTokens)
	if fit && usage.TotalTokens > 0 && usage.TotalTokens-input == output {
		usage.InputTokens, usage.OutputTokens = input, output
		counters.Input, counters.Output = &usage.InputTokens, &usage.OutputTokens
	}
	if counters.Cached == nil && !bounds.cacheConflict {
		parents := counters.withImpliedParents(usage.TotalTokens)
		counters.Cached = bounds.exactCacheReads(parents.Input)
	}
	usage.CachedInputTokens = valueOrZero(counters.Cached)
	return usage, counters
}

// codexUsageBounds retain the largest observations that a total must explain.
// They do not supply a measured total or add increments.
type codexUsageBounds struct {
	taskstate.AgentUsage
	nonReadInput    int
	subminimumInput int
	subminimumReads bool
	cacheConflict   bool
}

func (bounds *codexUsageBounds) include(call codexUsageBounds) {
	bounds.TotalTokens = max(bounds.TotalTokens, call.TotalTokens)
	bounds.InputTokens = max(bounds.InputTokens, call.InputTokens)
	bounds.OutputTokens = max(bounds.OutputTokens, call.OutputTokens)
	bounds.CachedInputTokens = max(bounds.CachedInputTokens, call.CachedInputTokens)
	bounds.ReasoningOutputTokens = max(bounds.ReasoningOutputTokens, call.ReasoningOutputTokens)
	bounds.nonReadInput = max(bounds.nonReadInput, call.nonReadInput)
	bounds.subminimumInput = max(bounds.subminimumInput, call.subminimumInput)
	bounds.subminimumReads = bounds.subminimumReads || call.subminimumReads
	bounds.cacheConflict = bounds.cacheConflict || call.cacheConflict
}

// Keep independently valid bounds even if both reports cannot establish a snapshot.
// An unusable last call contributes no bounds.
func (bounds *codexUsageBounds) includeCount(count *codexTokenCount) {
	if !count.malformed {
		// Check explicit cumulative readings before maxima hide a decrease.
		// A last-call count alone is not a cumulative reading.
		if cached := count.cumulativeCounters().Cached; cached != nil && *cached < bounds.CachedInputTokens {
			bounds.cacheConflict = true
		}
		bounds.include(count.cumulativeBounds())
	}
	bounds.include(count.lastCallBounds())
	// Repeating a count cannot settle a contradiction in cumulative evidence.
	bounds.cacheConflict = bounds.cacheConflict || count.cacheConflict
}

// codexCallObservation retains presence for the two fields needed to
// distinguish exact cache reads from ordinary last-call lower bounds.
type codexCallObservation struct {
	codexUsageBounds
	measuredTotal bool
	cached        *int
}

func (count *codexTokenCount) lastCallBounds() codexUsageBounds {
	if count.cacheConflict {
		return count.lastCall.withoutCacheSplit()
	}
	return count.lastCall.codexUsageBounds
}

func (call codexCallObservation) hasUsage() bool {
	return call.TotalTokens > 0 || call.CachedInputTokens > 0
}

func readCodexCallBounds(raw json.RawMessage) (codexCallObservation, bool) {
	last, badCache, ok := decodeCodexCounters(raw)
	if !ok {
		return codexCallObservation{}, false
	}
	for _, field := range []*int{last.Input, last.Output, last.Reasoning, last.Total} {
		if field != nil && *field < 0 {
			return codexCallObservation{}, false
		}
	}
	// Store only cache-independent bounds on input and total. fit combines
	// the cache subset with other classes when the split is trustworthy.
	input := valueOrZero(last.Input)
	output := max(valueOrZero(last.Output), valueOrZero(last.Reasoning))
	if output > math.MaxInt-input {
		return codexCallObservation{}, false
	}
	total := input + output
	if last.Total != nil {
		total = *last.Total
	}
	limit := total
	if last.Total == nil && (last.Input == nil || last.Output == nil) {
		limit = math.MaxInt
	}
	if !last.fitTotal(limit) {
		// An impossible cached subset does not invalidate the other counters.
		last.Cached = nil
		if !last.fitTotal(limit) {
			return codexCallObservation{}, false
		}
		badCache = true
	}
	if last.Total != nil {
		last = last.withImpliedParents(total)
		input = max(input, valueOrZero(last.Input))
		output = max(output, valueOrZero(last.Output))
	}
	totalKnown := last.Total != nil || (last.Input != nil && last.Output != nil)
	return codexCallObservation{
		codexUsageBounds: codexUsageBounds{
			AgentUsage: taskstate.AgentUsage{
				TotalTokens: total, InputTokens: input, OutputTokens: output,
				CachedInputTokens: valueOrZero(last.Cached), ReasoningOutputTokens: valueOrZero(last.Reasoning),
			},
			nonReadInput: last.nonReadInput(), subminimumInput: last.subminimumInput(),
			subminimumReads: valueOrZero(last.Cached) > 0 && last.inputBelowCacheFloor(totalKnown, total, output),
			cacheConflict:   badCache,
		},
		measuredTotal: totalKnown,
		cached:        last.Cached,
	}, true
}

func (bounds codexUsageBounds) parentRegressed(counters codexTokenCounters) bool {
	return (counters.Input != nil && *counters.Input < bounds.InputTokens) ||
		(counters.Output != nil && *counters.Output < bounds.OutputTokens)
}

func (bounds codexUsageBounds) withoutCacheSplit() codexUsageBounds {
	bounds.CachedInputTokens, bounds.nonReadInput = 0, 0
	return bounds
}

func (bounds codexUsageBounds) fit(cumulative codexTokenCounters, total int) bool {
	if bounds == (codexUsageBounds{}) {
		return true
	}
	_, _, fit := bounds.minimumParents(cumulative, total)
	return fit
}

// minimumParents combines disjoint counts without double-counting cache reads
// or reasoning. A fit includes enough room for both parents and their details.
func (minimum codexUsageBounds) minimumParents(counters codexTokenCounters, total int) (input, output int, fit bool) {
	bounds := minimum
	if bounds.cacheConflict {
		bounds = bounds.withoutCacheSplit()
		counters.Cached = nil
	}
	within := func(minimum int, reported *int) bool { return reported == nil || minimum <= *reported }
	cached := max(bounds.CachedInputTokens, valueOrZero(counters.Cached))
	if cached > total || bounds.nonReadInput > total-cached {
		return 0, 0, false
	}
	input = max(bounds.InputTokens, cached+bounds.nonReadInput, valueOrZero(counters.Input))
	output = max(bounds.OutputTokens, bounds.ReasoningOutputTokens, valueOrZero(counters.Output), valueOrZero(counters.Reasoning))
	fit = bounds.TotalTokens <= total && input <= total && output <= total-input &&
		within(input, counters.Input) && within(output, counters.Output) &&
		within(bounds.CachedInputTokens, counters.Cached) && within(bounds.ReasoningOutputTokens, counters.Reasoning)
	return input, output, fit
}

// exactCacheReads recovers an omitted split only when the two lower bounds
// account for every measured input token. After unmeasured input growth,
// earlier readings remain bounds, not an exact split for the new total.
func (bounds codexUsageBounds) exactCacheReads(input *int) *int {
	if input != nil && *input > 0 && *input-bounds.CachedInputTokens == bounds.nonReadInput {
		return &bounds.CachedInputTokens
	}
	return nil
}

func (minimum codexUsageBounds) fitsSavedUsage(usage taskstate.AgentUsage) bool {
	bounds := minimum
	bounds.cacheConflict = bounds.cacheConflict || usage.CachedInputUnverified
	var counters codexTokenCounters
	if input, output, known := codexResumeParents(usage); known {
		counters.Input, counters.Output = &input, &output
	}
	if !usage.CachedInputUnverified && (usage.CachedInputTokens > 0 || usage.CachedInputMeasuredZero) {
		counters.Cached = &usage.CachedInputTokens
	}
	if usage.ReasoningOutputTokens > 0 || usage.ReasoningOutputMeasuredZero {
		counters.Reasoning = &usage.ReasoningOutputTokens
	}
	return bounds.fit(counters, usage.TotalTokens)
}

func valueOrZero(n *int) int {
	if n == nil {
		return 0
	}
	return *n
}

func usageFromCodexSession(session codexSessionCandidate, execution taskstate.AgentExecution) taskstate.RecordRunUsageOptions {
	result := taskstate.RecordRunUsageOptions{
		Session: &taskstate.AgentSession{
			ID:      session.id,
			LogPath: session.path,
		},
		Model: session.model,
	}
	if session.usage == nil {
		result.UsageCapture = taskstate.AgentUsageCapture{
			Status:         taskstate.UsageCaptureUnknown,
			Reason:         "matching_codex_session_has_no_token_count",
			CandidateCount: 1,
		}
		return result
	}
	reason := "matched_codex_session"
	if *session.usage == (taskstate.AgentUsage{}) {
		reason = UsageCaptureReasonMeasuredCodexZero
	}
	result.Usage = session.usage
	execution.Model = session.model
	if price, reason := executionUsagePrice(execution); reason == "" && price.context.hasCacheFloor(execution.StartedAt) {
		minimum := session.minimum
		minimum.nonReadInput = max(minimum.nonReadInput, minimum.subminimumInput, session.cacheFloor.nonReadInput)
		parents := session.usageCounters.withImpliedParents(session.usage.TotalTokens)
		if minimum.subminimumReads || session.cacheFloor.contradicted || !minimum.fit(parents, session.usage.TotalTokens) {
			// Keep the total but do not save or backfill a cost from a cache
			// allocation that contradicts earlier uncacheable input.
			result.Usage.CachedInputUnverified = true
		}
	}
	selected, _ := recordedCodexModel(execution)
	result.UsageCapture = taskstate.AgentUsageCapture{
		Status:         taskstate.UsageCaptureCaptured,
		Reason:         reason,
		CandidateCount: 1,
		ModelConflict:  session.modelConflictWith(selected),
	}
	return result
}

// CodexUsageCaptureEnvironment returns environment values needed to find Codex session logs.
func CodexUsageCaptureEnvironment() map[string]string {
	env := map[string]string{}
	for _, key := range []string{"CODEX_HOME", "HOME"} {
		if value, ok := usageCaptureEnvironmentValue(key); ok {
			env[key] = value
		}
	}
	return env
}

func unknownUsage(reason string, candidateCount int) taskstate.RecordRunUsageOptions {
	return taskstate.RecordRunUsageOptions{
		UsageCapture: taskstate.AgentUsageCapture{
			Status:         taskstate.UsageCaptureUnknown,
			Reason:         reason,
			CandidateCount: candidateCount,
		},
	}
}

func firstString(values map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := values[key]
		if !ok {
			continue
		}
		if text, ok := value.(string); ok {
			return strings.TrimSpace(text)
		}
	}
	return ""
}
