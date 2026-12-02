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
func CaptureCodexUsage(opts CodexUsageCaptureOptions) taskstate.RecordRunUsageOptions {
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
		return withCodexUsageCost(codexHarness, opts.StartedAt, usageFromCodexSession(candidates[0]))
	default:
		descriptors := codexUsageCaptureCandidates(candidates, opts.StartedAt)
		if candidate, ok := closestCodexSession(candidates, opts.StartedAt); ok {
			result := usageFromCodexSession(candidate)
			if result.UsageCapture.Reason != UsageCaptureReasonMeasuredCodexZero {
				result.UsageCapture.Reason = "matched_closest_codex_session"
			}
			result.UsageCapture.CandidateCount = len(candidates)
			result.Candidates = descriptors
			return withCodexUsageCost(codexHarness, opts.StartedAt, result)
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
	startedAt        time.Time
	usage            *taskstate.AgentUsage
	usageCounters    codexTokenCounters
	zeroContradicted bool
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
	before        time.Time
	from          *codexCounterCheckpoint // Lower boundary of an unchanged interval, if any.
	want          *taskstate.AgentUsage
	count         *codexTokenCount
	components    codexTokenCounters
	intervalCalls codexCallBounds
	trailingCalls codexCallBounds
	conflict      bool
}

func (checkpoint *codexCounterCheckpoint) observe(count *codexTokenCount, at time.Time) {
	if at.IsZero() {
		// An undated count may fall before this cutoff. Rate-limit-only
		// events never reach here because they have no counters.
		checkpoint.observeUnchanged(count)
		return
	}
	if at.Before(checkpoint.before) {
		if !count.lastOnly {
			checkpoint.count = count
			checkpoint.trailingCalls = codexCallBounds{}
		}
		checkpoint.trailingCalls.include(count.lastCall)
		if checkpoint.from != nil && !at.Before(checkpoint.from.before) {
			checkpoint.observeUnchanged(count)
		}
	}
}

func (checkpoint *codexCounterCheckpoint) observeUnchanged(count *codexTokenCount) {
	want := checkpoint.want.TotalTokens
	checkpoint.intervalCalls.include(count.lastCall)
	total, known := count.boundaryTotal()
	checkpoint.conflict = checkpoint.conflict || count.malformed || count.lastCallUnusable ||
		(known && total != want) ||
		!checkpoint.components.agreeWith(count.reported) || !checkpoint.components.fitTotal(want)
}

func (checkpoint *codexCounterCheckpoint) verified() bool {
	count := checkpoint.count
	if checkpoint.conflict || count == nil || count.malformed || count.lastCallUnusable || count.usage != *checkpoint.want {
		return false
	}
	total, known := count.boundaryTotal()
	if !known || total != checkpoint.want.TotalTokens {
		return false
	}
	// Compare with native component evidence, not the zero-filled persisted
	// snapshot. Two reported values must agree; an omitted field says nothing.
	evidence := checkpoint.components
	if !evidence.agreeWith(count.reported) {
		return false
	}
	if checkpoint.from != nil && (checkpoint.from.count == nil || !evidence.agreeWith(checkpoint.from.count.reported)) {
		return false
	}
	lastCalls := checkpoint.intervalCalls
	lastCalls.include(checkpoint.trailingCalls)
	if checkpoint.from != nil {
		lastCalls.include(checkpoint.from.intervalCalls)
		lastCalls.include(checkpoint.from.trailingCalls)
	}
	return evidence.fitTotal(total) && lastCalls.fit(evidence, total)
}

type codexTokenCount struct {
	usage            taskstate.AgentUsage
	reported         codexTokenCounters
	totalKnown       bool
	malformed        bool
	lastCall         codexCallBounds
	lastCallUnusable bool
	lastOnly         bool
}

// boundaryTotal uses a reported total in preference to the normalization
// fallback, which must not erase a conflicting explicit zero.
func (count codexTokenCount) boundaryTotal() (int, bool) {
	if count.reported.Total != nil {
		return *count.reported.Total, true
	}
	return count.usage.TotalTokens, count.totalKnown
}

func (count codexTokenCount) hasValidPositiveTotal() bool {
	total, known := count.boundaryTotal()
	return known && total > 0 && total == count.usage.TotalTokens && count.reported.fitTotal(total)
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
		case "event_msg":
			count = readCodexTokenCount(record.Payload)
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
	positive := count.usage != (taskstate.AgentUsage{}) || count.lastCall.TotalTokens > 0
	session.zeroDisqualified = session.zeroDisqualified || positive || count.malformed || count.lastCallUnusable
	if count.malformed || (count.lastCallUnusable && !count.hasValidPositiveTotal()) {
		// A malformed report may conceal prior usage. An incomplete last-call
		// breakdown is not a reason to discard a valid positive cumulative total.
		session.usage = nil
		session.zeroContradicted = true
		return
	}
	if count.totalKnown {
		if count.usage.TotalTokens == 0 && session.zeroDisqualified {
			// A reset cannot establish zero usage for the whole session.
			session.usage = nil
			session.zeroContradicted = true
		} else {
			session.usage, session.usageCounters = &count.usage, count.reported
			session.zeroContradicted = false
		}
		return
	}
	if positive && session.usage != nil && *session.usage == (taskstate.AgentUsage{}) {
		// A positive partial count disproves the prior zero. Wait for a total.
		session.usage = nil
		session.zeroContradicted = true
	}
	if count.lastOnly && session.usage != nil && !count.lastCall.fit(session.usageCounters, session.usage.TotalTokens) {
		session.usage = nil
		session.zeroContradicted = true
	}
	if !session.zeroContradicted && count.usage.TotalTokens != 0 {
		session.usage, session.usageCounters = &count.usage, count.reported
	}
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

func readCodexTokenCount(payload json.RawMessage) *codexTokenCount {
	var event struct {
		Type string          `json:"type"`
		Info json.RawMessage `json:"info"`
	}
	if err := json.Unmarshal(payload, &event); err != nil || event.Type != "token_count" || len(event.Info) == 0 {
		return nil
	}
	var info struct {
		TotalTokenUsage codexTokenCounters `json:"total_token_usage"`
		LastTokenUsage  json.RawMessage    `json:"last_token_usage"`
	}
	if err := json.Unmarshal(event.Info, &info); err != nil {
		return &codexTokenCount{malformed: true}
	}
	counters := info.TotalTokenUsage
	var usage taskstate.AgentUsage
	measured := false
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
			return &codexTokenCount{malformed: true}
		}
		*counter.target = *counter.value
		measured = true
	}
	lastCall, lastUsable := readCodexCallBounds(info.LastTokenUsage)
	if !measured && lastUsable && lastCall.TotalTokens == 0 {
		return nil
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	}
	// Keep partial updates for checkpoint verification: they cannot prove
	// equality or be silently replaced by an older complete count.
	totalKnown := (counters.Total != nil && *counters.Total == usage.TotalTokens) ||
		(counters.Input != nil && counters.Output != nil)
	count := &codexTokenCount{usage: usage, reported: counters, totalKnown: totalKnown, lastCall: lastCall, lastCallUnusable: !lastUsable, lastOnly: !measured && lastUsable}
	total, known := count.boundaryTotal()
	if !known {
		total = math.MaxInt
	}
	count.malformed = lastUsable && !lastCall.fit(counters, total)
	return count
}

// codexCallBounds constrain cumulative counters without supplying increments.
// Each field retains the largest applicable last-call observation.
type codexCallBounds taskstate.AgentUsage

func (bounds *codexCallBounds) include(call codexCallBounds) {
	bounds.TotalTokens = max(bounds.TotalTokens, call.TotalTokens)
	bounds.InputTokens = max(bounds.InputTokens, call.InputTokens)
	bounds.OutputTokens = max(bounds.OutputTokens, call.OutputTokens)
	bounds.CachedInputTokens = max(bounds.CachedInputTokens, call.CachedInputTokens)
	bounds.ReasoningOutputTokens = max(bounds.ReasoningOutputTokens, call.ReasoningOutputTokens)
}

func readCodexCallBounds(raw json.RawMessage) (codexCallBounds, bool) {
	var last codexTokenCounters
	if len(raw) != 0 && json.Unmarshal(raw, &last) != nil {
		return codexCallBounds{}, false
	}
	for _, field := range []*int{last.Input, last.Output, last.Cached, last.Reasoning, last.Total} {
		if field != nil && *field < 0 {
			return codexCallBounds{}, false
		}
	}
	// fitTotal requires an exact sum when both main components are known.
	// Without a reported total, use that sum, or the minimum for partial counts.
	input := max(valueOrZero(last.Input), valueOrZero(last.Cached))
	output := max(valueOrZero(last.Output), valueOrZero(last.Reasoning))
	if output > math.MaxInt-input {
		return codexCallBounds{}, false
	}
	total := input + output
	if last.Total != nil {
		total = *last.Total
	}
	return codexCallBounds{
		TotalTokens: total, InputTokens: input, OutputTokens: output,
		CachedInputTokens: valueOrZero(last.Cached), ReasoningOutputTokens: valueOrZero(last.Reasoning),
	}, last.fitTotal(total)
}

func (bounds codexCallBounds) fit(cumulative codexTokenCounters, total int) bool {
	if bounds == (codexCallBounds{}) {
		return true
	}
	within := func(minimum int, reported *int) bool { return reported == nil || minimum <= *reported }
	input := max(bounds.InputTokens, valueOrZero(cumulative.Input), valueOrZero(cumulative.Cached))
	output := max(bounds.OutputTokens, valueOrZero(cumulative.Output), valueOrZero(cumulative.Reasoning))
	return bounds.TotalTokens <= total && input <= total && output <= total-input &&
		within(bounds.InputTokens, cumulative.Input) && within(bounds.OutputTokens, cumulative.Output) &&
		within(bounds.CachedInputTokens, cumulative.Cached) && within(bounds.ReasoningOutputTokens, cumulative.Reasoning)
}

func valueOrZero(n *int) int {
	if n == nil {
		return 0
	}
	return *n
}

func usageFromCodexSession(session codexSessionCandidate) taskstate.RecordRunUsageOptions {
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
	result.UsageCapture = taskstate.AgentUsageCapture{
		Status:         taskstate.UsageCaptureCaptured,
		Reason:         reason,
		CandidateCount: 1,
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
