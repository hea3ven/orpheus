package agent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testguard"
)

const (
	codexUsageCorrelationSlack       = 2 * time.Minute
	codexUsageClosestSessionMaxDelay = 15 * time.Second
	codexUsageClosestSessionMinGap   = 30 * time.Second
	codexUsageClosestSessionRatio    = 5
)

type codexTurnUsage struct {
	model                 string
	inputTokens           int
	cachedInputTokens     int
	cacheWriteInputTokens int
	outputTokens          int
	reasoningOutputTokens int
	totalTokens           int
}

type codexSessionHeader struct {
	path      string
	id        string
	cwd       string
	model     string
	startedAt time.Time
	subagent  bool
}

type codexHeaderCache struct {
	byDir map[string]codexDirHeaders
	open  func(string) (io.ReadCloser, error)
}

type codexDirHeaders struct {
	headers []codexSessionHeader
	err     error
}

func (c *codexHeaderCache) openLog(path string) (io.ReadCloser, error) {
	if c != nil && c.open != nil {
		return c.open(path)
	}
	return os.Open(path)
}

func (c *codexHeaderCache) headersFor(sessionsRoot string, startedAt time.Time) ([]codexSessionHeader, error) {
	if c.byDir == nil {
		c.byDir = make(map[string]codexDirHeaders)
	}
	dirs := codexCandidateDirs(sessionsRoot, startedAt)
	var all []codexSessionHeader
	for _, dir := range dirs {
		entry, ok := c.byDir[dir]
		if !ok {
			entry = c.scanDir(dir, dir == sessionsRoot)
			c.byDir[dir] = entry
		}
		if entry.err != nil {
			return nil, entry.err
		}
		all = append(all, entry.headers...)
	}
	return all, nil
}

// codexCandidateDirs selects the YYYY/MM/DD date directories adjacent to
// startedAt plus the root directory (for flat or custom test layouts).
func codexCandidateDirs(sessionsRoot string, startedAt time.Time) []string {
	dirs := []string{sessionsRoot}
	if startedAt.IsZero() {
		return dirs
	}
	utc := startedAt.UTC()
	seen := map[string]bool{sessionsRoot: true}
	for _, delta := range []time.Duration{-24 * time.Hour, 0, 24 * time.Hour} {
		day := utc.Add(delta)
		candidate := filepath.Join(
			sessionsRoot,
			fmt.Sprintf("%04d", day.Year()),
			fmt.Sprintf("%02d", int(day.Month())),
			fmt.Sprintf("%02d", day.Day()),
		)
		if !seen[candidate] {
			seen[candidate] = true
			dirs = append(dirs, candidate)
		}
	}
	return dirs
}

func (c *codexHeaderCache) scanDir(dir string, topLevelOnly bool) codexDirHeaders {
	var result codexDirHeaders
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return result
	}
	if err != nil {
		result.err = err
		return result
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			// Date directories (YYYY/MM/DD) are visited directly via codexCandidateDirs.
			// Walk non-year subdirectories if a custom layout puts logs there.
			if !topLevelOnly || isFourDigitYear(entry.Name()) {
				continue
			}
			nested := c.walkSubdir(path)
			if nested.err != nil {
				result.err = nested.err
				return result
			}
			result.headers = append(result.headers, nested.headers...)
			continue
		}
		if filepath.Ext(path) != ".jsonl" {
			continue
		}
		if header, parseErr := readCodexSessionHeader(path, c.openLog); parseErr == nil {
			result.headers = append(result.headers, header)
		}
	}
	return result
}

func (c *codexHeaderCache) walkSubdir(root string) codexDirHeaders {
	var result codexDirHeaders
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		if header, parseErr := readCodexSessionHeader(path, c.openLog); parseErr == nil {
			result.headers = append(result.headers, header)
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		result.err = err
	}
	return result
}

func isFourDigitYear(name string) bool {
	if len(name) != 4 {
		return false
	}
	for i := 0; i < 4; i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	return true
}

func (c *UsageCollector) captureCodex(opts UsageCaptureOptions) harnessObservation {
	dirs := opts.cleanDirs()
	window := newExecutionWindow(opts)

	if sessionPath := opts.effectiveSessionPath(); sessionPath != "" {
		return c.captureCodexDirect(sessionPath, opts, dirs, window)
	}

	root, err := codexRoot(opts.Env)
	if err != nil {
		return unknownCodexObservation("codex_home_unavailable: "+err.Error(), 0)
	}
	headers, err := c.codex.headersFor(filepath.Join(root, "sessions"), opts.StartedAt)
	if err != nil {
		return unknownCodexObservation("read_codex_sessions_failed: "+err.Error(), 0)
	}

	var matched []codexSessionHeader
	for _, header := range headers {
		if codexHeaderMatches(header, dirs, opts.StartedAt, window.upperCutoff()) {
			matched = append(matched, header)
		}
	}

	switch len(matched) {
	case 0:
		return unknownCodexObservation("no_matching_codex_session", 0)
	case 1:
		return c.parseCodexObservation(matched[0].path, false, window, "matched_codex_session", 1, nil)
	default:
		descriptors := codexCaptureCandidates(matched, opts.StartedAt)
		if closest, ok := closestCodexHeader(matched, opts.StartedAt); ok {
			return c.parseCodexObservation(closest.path, false, window, "matched_closest_codex_session", len(matched), descriptors)
		}
		return harnessObservation{
			status:         taskstate.UsageCaptureAmbiguous,
			reason:         "multiple_matching_codex_sessions",
			candidateCount: len(matched),
			candidates:     descriptors,
		}
	}
}

func (c *UsageCollector) captureCodexDirect(
	sessionPath string,
	opts UsageCaptureOptions,
	dirs []string,
	window executionWindow,
) harnessObservation {
	header, err := readCodexSessionHeader(sessionPath, c.codex.openLog)
	if err != nil {
		obs := unknownCodexObservation("read_codex_session_failed: "+err.Error(), 0)
		if opts.isResumed() && opts.Launch.SourceSession != nil {
			obs.session = cloneAgentSession(opts.Launch.SourceSession)
			obs.candidateCount = 1
		}
		return obs
	}
	if opts.isResumed() && opts.Launch.SourceSession != nil {
		expectedID := strings.TrimSpace(opts.Launch.SourceSession.ID)
		if expectedID != "" && header.id != expectedID {
			obs := unknownCodexObservation(
				fmt.Sprintf("read_codex_session_failed: session id mismatch: recorded %q, log contains %q", expectedID, header.id),
				1,
			)
			obs.session = cloneAgentSession(opts.Launch.SourceSession)
			return obs
		}
	}
	if !cwdMatchesAny(header.cwd, dirs) {
		obs := unknownCodexObservation("codex_session_cwd_mismatch", 1)
		if opts.isResumed() && opts.Launch.SourceSession != nil {
			obs.session = cloneAgentSession(opts.Launch.SourceSession)
		}
		return obs
	}

	reason := "matched_codex_session"
	if opts.isResumed() {
		reason = "matched_resumed_codex_session"
	}
	return c.parseCodexObservation(sessionPath, opts.isResumed(), window, reason, 1, nil)
}

func (c *UsageCollector) parseCodexObservation(
	path string,
	resumed bool,
	window executionWindow,
	matchedReason string,
	candidateCount int,
	candidates []taskstate.UsageCaptureCandidate,
) harnessObservation {
	parsed, err := parseCodexSessionFile(path, resumed, window, c.codex.openLog)
	if err != nil {
		return unknownCodexObservation("read_codex_session_failed: "+err.Error(), candidateCount)
	}
	obs := harnessObservation{
		session: &taskstate.AgentSession{
			ID:      parsed.header.id,
			LogPath: path,
		},
		model:          parsed.observedModel,
		candidateCount: candidateCount,
		candidates:     candidates,
	}
	if len(parsed.turns) == 0 {
		obs.status = taskstate.UsageCaptureUnknown
		if resumed {
			obs.reason = "resumed_session_has_no_incremental_usage"
		} else {
			obs.reason = "matching_codex_session_has_no_token_count"
		}
		return obs
	}
	usage := sumCodexTurns(parsed.turns)
	obs.usage = &usage
	obs.codexTurns = parsed.turns
	obs.status = taskstate.UsageCaptureCaptured
	obs.reason = matchedReason
	return obs
}

func codexHeaderMatches(header codexSessionHeader, dirs []string, startedAt, upperCutoff time.Time) bool {
	if header.subagent {
		return false
	}
	if !cwdMatchesAny(header.cwd, dirs) {
		return false
	}
	if startedAt.IsZero() {
		return false
	}
	if header.startedAt.Before(startedAt.Add(-codexUsageCorrelationSlack)) ||
		header.startedAt.After(startedAt.Add(codexUsageCorrelationSlack)) {
		return false
	}
	if !upperCutoff.IsZero() && header.startedAt.After(upperCutoff) {
		return false
	}
	return true
}

func closestCodexHeader(candidates []codexSessionHeader, startedAt time.Time) (codexSessionHeader, bool) {
	ordered := append([]codexSessionHeader(nil), candidates...)
	sort.Slice(ordered, func(i, j int) bool {
		return codexHeaderOffset(ordered[i], startedAt) < codexHeaderOffset(ordered[j], startedAt)
	})
	closestOffset := codexHeaderOffset(ordered[0], startedAt)
	secondOffset := codexHeaderOffset(ordered[1], startedAt)
	closeEnough := closestOffset <= codexUsageClosestSessionMaxDelay
	clearlyCloser := secondOffset >= closestOffset*codexUsageClosestSessionRatio
	largeEnoughGap := secondOffset-closestOffset >= codexUsageClosestSessionMinGap
	return ordered[0], closeEnough && clearlyCloser && largeEnoughGap
}

func codexHeaderOffset(candidate codexSessionHeader, startedAt time.Time) time.Duration {
	offset := candidate.startedAt.Sub(startedAt)
	if offset < 0 {
		return -offset
	}
	return offset
}

func codexCaptureCandidates(candidates []codexSessionHeader, startedAt time.Time) []taskstate.UsageCaptureCandidate {
	descriptors := make([]taskstate.UsageCaptureCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		descriptors = append(descriptors, taskstate.UsageCaptureCandidate{
			SessionID:         candidate.id,
			LogPath:           candidate.path,
			CWD:               candidate.cwd,
			Model:             candidate.model,
			StartedAt:         candidate.startedAt,
			StartOffsetMillis: codexHeaderOffset(candidate, startedAt).Milliseconds(),
		})
	}
	return descriptors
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

type codexLogRecord struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexWireUsage struct {
	Input      int `json:"input_tokens"`
	Cached     int `json:"cached_input_tokens"`
	CacheWrite int `json:"cache_write_input_tokens"`
	Output     int `json:"output_tokens"`
	Reasoning  int `json:"reasoning_output_tokens"`
	Total      int `json:"total_tokens"`
}

func (u codexWireUsage) hasValues() bool {
	return u.Input > 0 || u.Cached > 0 || u.CacheWrite > 0 || u.Output > 0 || u.Reasoning > 0 || u.Total > 0
}

type parsedCodexSession struct {
	header        codexSessionHeader
	observedModel string
	turns         []codexTurnUsage
}

// readCodexSessionHeader reads only up to the first session_meta line.
func readCodexSessionHeader(path string, open func(string) (io.ReadCloser, error)) (codexSessionHeader, error) {
	file, err := open(path)
	if err != nil {
		return codexSessionHeader{}, err
	}
	defer func() { _ = file.Close() }()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var record codexLogRecord
		if err := json.Unmarshal(line, &record); err != nil {
			continue
		}
		if record.Type != "session_meta" {
			continue
		}
		header, ok := decodeCodexSessionMeta(path, record)
		if !ok {
			return codexSessionHeader{}, errors.New("missing session metadata")
		}
		return header, nil
	}
	if err := scanner.Err(); err != nil {
		return codexSessionHeader{}, err
	}
	return codexSessionHeader{}, errors.New("missing session metadata")
}

type codexParseState struct {
	path          string
	resumed       bool
	window        executionWindow
	parsed        parsedCodexSession
	headerSeen    bool
	currentModel  string
	prevTotalSeen bool
	prevTotal     codexWireUsage
}

func (s *codexParseState) apply(record codexLogRecord) {
	switch record.Type {
	case "session_meta":
		if s.headerSeen {
			return
		}
		if header, ok := decodeCodexSessionMeta(s.path, record); ok {
			s.parsed.header = header
			s.headerSeen = true
			if header.model != "" {
				s.currentModel = header.model
			}
		}
	case "turn_context":
		var turn struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(record.Payload, &turn) == nil {
			if model := strings.TrimSpace(turn.Model); model != "" {
				s.currentModel = model
			}
		}
	case "event_msg":
		turn, ok := decodeCodexTokenEvent(record, s.currentModel, &s.prevTotalSeen, &s.prevTotal)
		if !ok {
			return
		}
		recordedAt, _ := time.Parse(time.RFC3339Nano, record.Timestamp)
		if !codexEventInWindow(recordedAt, s.resumed, s.window) {
			return
		}
		s.parsed.turns = append(s.parsed.turns, turn)
		if turn.model != "" {
			s.parsed.observedModel = turn.model
		}
	}
}

func parseCodexSessionFile(
	path string,
	resumed bool,
	window executionWindow,
	open func(string) (io.ReadCloser, error),
) (parsedCodexSession, error) {
	file, err := open(path)
	if err != nil {
		return parsedCodexSession{}, err
	}
	defer func() { _ = file.Close() }()

	state := codexParseState{path: path, resumed: resumed, window: window}
	var pendingBad error

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if pendingBad != nil {
			// A malformed line in the middle of the file (not trailing EOF) is an error.
			return parsedCodexSession{}, pendingBad
		}
		var record codexLogRecord
		if err := json.Unmarshal(line, &record); err != nil {
			// Defer error: if this is the final line (truncated on kill), tolerate it.
			pendingBad = fmt.Errorf("decode codex record: %w", err)
			continue
		}
		state.apply(record)
	}
	if err := scanner.Err(); err != nil {
		return parsedCodexSession{}, err
	}
	if !state.headerSeen {
		return parsedCodexSession{}, errors.New("missing session metadata")
	}
	if state.parsed.observedModel == "" {
		state.parsed.observedModel = firstNonEmptyString(state.currentModel, state.parsed.header.model)
	}
	return state.parsed, nil
}

func codexEventInWindow(recordedAt time.Time, resumed bool, window executionWindow) bool {
	if recordedAt.IsZero() {
		// Undated token_count lines (seen in minimal fixtures) apply to fresh
		// executions without a tighter upper cutoff, not shared resumed windows.
		return !resumed && window.upperBound.IsZero()
	}
	if resumed && !window.start.IsZero() && recordedAt.Before(window.start) {
		return false
	}
	if !window.exitAt.IsZero() && recordedAt.After(window.exitAt) {
		return false
	}
	if !window.upperBound.IsZero() && !recordedAt.Before(window.upperBound) {
		return false
	}
	return true
}

func decodeCodexSessionMeta(path string, record codexLogRecord) (codexSessionHeader, bool) {
	var meta map[string]any
	if err := json.Unmarshal(record.Payload, &meta); err != nil {
		return codexSessionHeader{}, false
	}
	header := codexSessionHeader{
		path:     path,
		id:       firstString(meta, "session_id", "id"),
		cwd:      firstString(meta, "cwd"),
		model:    firstString(meta, "model", "model_slug"),
		subagent: isCodexSubagentMeta(meta),
	}
	if value := firstString(meta, "timestamp"); value != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
			header.startedAt = parsed.UTC()
		}
	}
	if header.startedAt.IsZero() && record.Timestamp != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, record.Timestamp); err == nil {
			header.startedAt = parsed.UTC()
		}
	}
	if header.startedAt.IsZero() || strings.TrimSpace(header.cwd) == "" {
		return codexSessionHeader{}, false
	}
	return header, true
}

func isCodexSubagentMeta(meta map[string]any) bool {
	if strings.EqualFold(firstString(meta, "thread_source"), "subagent") {
		return true
	}
	if src, ok := meta["source"].(map[string]any); ok {
		if _, hasSubagent := src["subagent"]; hasSubagent {
			return true
		}
	}
	return false
}

func decodeCodexTokenEvent(
	record codexLogRecord,
	model string,
	prevSeen *bool,
	prev *codexWireUsage,
) (codexTurnUsage, bool) {
	var event struct {
		Type string          `json:"type"`
		Info json.RawMessage `json:"info"`
	}
	if err := json.Unmarshal(record.Payload, &event); err != nil || event.Type != "token_count" {
		return codexTurnUsage{}, false
	}
	if len(event.Info) == 0 || string(bytes.TrimSpace(event.Info)) == "null" {
		return codexTurnUsage{}, false
	}
	var info struct {
		Total json.RawMessage `json:"total_token_usage"`
		Last  json.RawMessage `json:"last_token_usage"`
	}
	if err := json.Unmarshal(event.Info, &info); err != nil {
		return codexTurnUsage{}, false
	}

	total, hasTotal := decodeCodexWireUsage(info.Total)
	if hasTotal {
		delta := total
		if *prevSeen {
			delta = codexWireDelta(*prev, total)
			*prev = mergeCodexWireMax(*prev, total)
			if !delta.hasValues() {
				return codexTurnUsage{}, false
			}
			return codexTurnFromWire(model, delta, total.Total == 0), true
		}
		*prevSeen = true
		*prev = total
		return codexTurnFromWire(model, delta, total.Total == 0), true
	}

	last, hasLast := decodeCodexWireUsage(info.Last)
	if !hasLast || !last.hasValues() {
		return codexTurnUsage{}, false
	}
	return codexTurnFromWire(model, last, true), true
}

func mergeCodexWireMax(prev, total codexWireUsage) codexWireUsage {
	return codexWireUsage{
		Input:      max(prev.Input, total.Input),
		Cached:     max(prev.Cached, total.Cached),
		CacheWrite: max(prev.CacheWrite, total.CacheWrite),
		Output:     max(prev.Output, total.Output),
		Reasoning:  max(prev.Reasoning, total.Reasoning),
		Total:      max(prev.Total, total.Total),
	}
}

func codexWireDelta(prev, total codexWireUsage) codexWireUsage {
	return codexWireUsage{
		Input:      maxNonNegative(total.Input - prev.Input),
		Cached:     maxNonNegative(total.Cached - prev.Cached),
		CacheWrite: maxNonNegative(total.CacheWrite - prev.CacheWrite),
		Output:     maxNonNegative(total.Output - prev.Output),
		Reasoning:  maxNonNegative(total.Reasoning - prev.Reasoning),
		Total:      maxNonNegative(total.Total - prev.Total),
	}
}

func codexTurnFromWire(model string, usage codexWireUsage, backfillTotal bool) codexTurnUsage {
	if backfillTotal && usage.Total == 0 && (usage.Input > 0 || usage.Output > 0) {
		usage.Total = usage.Input + usage.Output
	}
	return codexTurnUsage{
		model:                 model,
		inputTokens:           usage.Input,
		cachedInputTokens:     usage.Cached,
		cacheWriteInputTokens: usage.CacheWrite,
		outputTokens:          usage.Output,
		reasoningOutputTokens: usage.Reasoning,
		totalTokens:           usage.Total,
	}
}

func decodeCodexWireUsage(raw json.RawMessage) (codexWireUsage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" || string(trimmed) == "{}" {
		return codexWireUsage{}, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil || len(fields) == 0 {
		return codexWireUsage{}, false
	}
	var usage codexWireUsage
	if err := json.Unmarshal(trimmed, &usage); err != nil {
		return codexWireUsage{}, false
	}
	if usage.Input < 0 || usage.Cached < 0 || usage.CacheWrite < 0 || usage.Output < 0 || usage.Reasoning < 0 || usage.Total < 0 {
		return codexWireUsage{}, false
	}
	// Require at least one non-null numeric counter field.
	for _, key := range []string{"input_tokens", "cached_input_tokens", "cache_write_input_tokens", "output_tokens", "reasoning_output_tokens", "total_tokens"} {
		if val, ok := fields[key]; ok && string(bytes.TrimSpace(val)) != "null" {
			return usage, true
		}
	}
	return codexWireUsage{}, false
}

func sumCodexTurns(turns []codexTurnUsage) taskstate.AgentUsage {
	var total taskstate.AgentUsage
	for _, turn := range turns {
		total.InputTokens += turn.inputTokens
		total.CachedInputTokens += turn.cachedInputTokens
		total.OutputTokens += turn.outputTokens
		total.ReasoningOutputTokens += turn.reasoningOutputTokens
		total.TotalTokens += turn.totalTokens
	}
	return total
}

func unknownCodexObservation(reason string, candidateCount int) harnessObservation {
	return harnessObservation{
		status:         taskstate.UsageCaptureUnknown,
		reason:         reason,
		candidateCount: candidateCount,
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
