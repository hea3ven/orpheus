package agent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/pathutil"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testguard"
)

const piFreshLaunchWindow = 2 * time.Minute

var piSessionNameLineBreaks = regexp.MustCompile("[\r\n]+")

// PiUsageCaptureOptions describes the launched Pi-backed process.
type PiUsageCaptureOptions struct {
	ExecutionDir   string
	ExecutionDirs  []string
	SessionName    string
	StartedAt      time.Time
	ObservedExitAt time.Time
	Env            map[string]string
}

// piUsageWindow bounds native append times by the recorded execution interval.
type piUsageWindow struct {
	start time.Time
	exit  time.Time
}

func (w piUsageWindow) valid() bool {
	return !w.start.IsZero() && !w.exit.Before(w.start)
}

// CapturePiUsage correlates an Orpheus run with one Pi session log.
func CapturePiUsage(opts PiUsageCaptureOptions) taskstate.RecordRunUsageOptions {
	return capturePiUsage(opts, nil)
}

func capturePiUsage(opts PiUsageCaptureOptions, discovery *piSessionDiscovery) taskstate.RecordRunUsageOptions {
	window := piUsageWindow{start: opts.StartedAt, exit: opts.ObservedExitAt}
	if !window.valid() {
		return unknownUsage("pi_execution_window_unavailable", 0)
	}
	root, err := piSessionRoot(opts.Env)
	if err != nil {
		return unknownUsage("pi_session_dir_unavailable: "+err.Error(), 0)
	}

	candidates, err := matchingPiSessions(root, opts, window, discovery)
	if err != nil {
		return unknownUsage("read_pi_sessions_failed: "+err.Error(), 0)
	}
	switch len(candidates) {
	case 0:
		return unknownUsage("no_matching_pi_session", 0)
	case 1:
		return usageFromPiSession(candidates[0])
	default:
		return taskstate.RecordRunUsageOptions{
			Candidates: piUsageCaptureCandidates(candidates, opts.StartedAt),
			UsageCapture: taskstate.AgentUsageCapture{
				Status:         taskstate.UsageCaptureAmbiguous,
				Reason:         "multiple_matching_pi_sessions",
				CandidateCount: len(candidates),
			},
		}
	}
}

func piUsageCaptureCandidates(
	candidates []piSessionCandidate,
	startedAt time.Time,
) []taskstate.UsageCaptureCandidate {
	descriptors := make([]taskstate.UsageCaptureCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		var offsetMillis int64
		if !candidate.startedAt.IsZero() {
			offsetMillis = candidate.startedAt.Sub(startedAt).Abs().Milliseconds()
		}
		descriptors = append(descriptors, taskstate.UsageCaptureCandidate{
			SessionID:         candidate.id,
			SessionName:       candidate.name,
			LogPath:           candidate.path,
			CWD:               candidate.cwd,
			Model:             candidate.model,
			StartedAt:         candidate.startedAt,
			StartOffsetMillis: offsetMillis,
		})
	}
	return descriptors
}

func piSessionRoot(env map[string]string) (string, error) {
	if env == nil {
		env = map[string]string{}
	}
	if value := strings.TrimSpace(env["PI_CODING_AGENT_SESSION_DIR"]); value != "" {
		if !filepath.IsAbs(value) {
			return "", fmt.Errorf("PI_CODING_AGENT_SESSION_DIR must be absolute, got %q", value)
		}
		return filepath.Clean(value), nil
	}
	if value := strings.TrimSpace(env["PI_CODING_AGENT_DIR"]); value != "" {
		if !filepath.IsAbs(value) {
			return "", fmt.Errorf("PI_CODING_AGENT_DIR must be absolute, got %q", value)
		}
		return filepath.Join(filepath.Clean(value), "sessions"), nil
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
	return filepath.Join(filepath.Clean(home), ".pi", "agent", "sessions"), nil
}

type piSessionCandidate struct {
	path        string
	id          string
	name        string
	cwd         string
	model       string
	startedAt   time.Time
	totals      piUsageTotals
	beforeStart piUsageTotals
	recordErr   error
	unsafeUsage bool
	headerSeen  bool
	messageSeen bool
	hasParent   bool
}

type piUsageTotals struct {
	usage           *taskstate.AgentUsage
	usageIncomplete bool
	costUSD         *big.Rat
	costIncomplete  bool
}

func matchingPiSessions(root string, opts PiUsageCaptureOptions, window piUsageWindow, discovery *piSessionDiscovery) ([]piSessionCandidate, error) {
	var candidates []piSessionCandidate
	match := func(path string) {
		session, err := readPiSession(path, window, false, discovery.openLog)
		if err != nil {
			session.recordErr = err
		}
		if piSessionMatches(session, opts, window) {
			candidates = append(candidates, session)
		}
	}
	if discovery == nil {
		if err := walkPiSessionLogs(root, match); err != nil {
			return nil, err
		}
		return candidates, nil
	}
	index := discovery.index(root)
	if index.err != nil {
		return nil, index.err
	}
	for _, header := range index.headers {
		if piSessionMatches(header, opts, window) {
			match(header.path)
		}
	}
	return candidates, nil
}

func walkPiSessionLogs(root string, visit func(string)) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if path == root && entry == nil && errors.Is(walkErr, os.ErrNotExist) {
			return nil
		}
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		visit(path)
		return nil
	})
}

func piSessionMatches(session piSessionCandidate, opts PiUsageCaptureOptions, window piUsageWindow) bool {
	// A derived session can contain copied usage inside this launch's window.
	if session.hasParent {
		return false
	}
	// Unreadable identity metadata cannot rule a log out. Known directory or
	// time evidence still can, including a native filename timestamp.
	if !session.startedAt.IsZero() && (session.startedAt.Before(window.start) ||
		session.startedAt.After(window.exit) || session.startedAt.After(window.start.Add(piFreshLaunchWindow))) {
		return false
	}
	return piLaunchNameMatches(opts.SessionName, session.name) &&
		(session.cwd == "" || piSessionCWDMatches(session.cwd, opts))
}

func piLaunchNameMatches(expected, native string) bool {
	// Pi's session_info replaces each run of CR/LF characters with one space.
	expected = strings.TrimSpace(piSessionNameLineBreaks.ReplaceAllString(expected, " "))
	return expected == "" || native == "" || expected == native
}

func piSessionCWDMatches(cwd string, opts PiUsageCaptureOptions) bool {
	cleanCWD := cleanPiExecutionDir(cwd)
	if cleanCWD == "" {
		return false
	}
	for _, dir := range piExecutionDirs(opts) {
		if cleanCWD == dir {
			return true
		}
	}
	return false
}

func piExecutionDirs(opts PiUsageCaptureOptions) []string {
	dirs := make([]string, 0, len(opts.ExecutionDirs)+1)
	dirs = appendCleanPiExecutionDir(dirs, opts.ExecutionDir)
	for _, dir := range opts.ExecutionDirs {
		dirs = appendCleanPiExecutionDir(dirs, dir)
	}
	return dirs
}

func appendCleanPiExecutionDir(dirs []string, dir string) []string {
	cleaned := cleanPiExecutionDir(dir)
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

func cleanPiExecutionDir(dir string) string {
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

type piLogRecord struct {
	Type          string          `json:"type"`
	ID            string          `json:"id"`
	Timestamp     string          `json:"timestamp"`
	CWD           string          `json:"cwd"`
	ParentSession string          `json:"parentSession"`
	Name          string          `json:"name"`
	Title         string          `json:"title"`
	Provider      string          `json:"provider"`
	ModelID       string          `json:"modelId"`
	Message       piMessageRecord `json:"message"`
	Usage         json.RawMessage `json:"usage"`
}

type piMessageRecord struct {
	Role  string        `json:"role"`
	Usage piUsageRecord `json:"usage"`
}

type piUsageRecord struct {
	Input        json.RawMessage `json:"input"`
	Output       json.RawMessage `json:"output"`
	CacheRead    json.RawMessage `json:"cacheRead"`
	CacheWrite   json.RawMessage `json:"cacheWrite"`
	CacheWrite1h json.RawMessage `json:"cacheWrite1h"`
	Reasoning    json.RawMessage `json:"reasoning"`
	TotalTokens  json.RawMessage `json:"totalTokens"`
	Cost         json.RawMessage `json:"cost"`
	present      bool
	requireTotal bool
}

func (usage *piUsageRecord) UnmarshalJSON(data []byte) error {
	type fields piUsageRecord
	if err := json.Unmarshal(data, (*fields)(usage)); err != nil {
		return err
	}
	usage.present = true
	return nil
}

func (usage piUsageRecord) dollars() (*big.Rat, bool) {
	var cost struct {
		Total json.Number `json:"total"`
	}
	if len(usage.Cost) == 0 || json.Unmarshal(usage.Cost, &cost) != nil {
		return nil, false
	}
	return new(big.Rat).SetString(cost.Total.String())
}

func parsePiSession(path string, window piUsageWindow) (piSessionCandidate, error) {
	return readPiSession(path, window, false, openPiLog)
}

func readPiSession(path string, window piUsageWindow, headerOnly bool, open func(string) (io.ReadCloser, error)) (piSessionCandidate, error) {
	session := piSessionCandidate{path: path, startedAt: piTimestampFromFilename(path)}
	file, err := open(path)
	if err != nil {
		return session, err
	}
	defer func() {
		_ = file.Close()
	}()

	scanner := bufio.NewScanner(file)
	buffer := make([]byte, 0, 64*1024)
	scanner.Buffer(buffer, 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var record piLogRecord
		if err := json.Unmarshal(line, &record); err != nil {
			if session.recordErr == nil {
				session.recordErr = fmt.Errorf("decode session entry: %w", err)
			}
			continue
		}
		if headerOnly && record.Type != "session" {
			continue
		}
		session.applyRecord(record, window)
		if headerOnly {
			break
		}
	}
	if session.startedAt.IsZero() || session.id == "" || session.cwd == "" {
		return session, errors.Join(errors.New("missing session metadata"), scanner.Err())
	}
	// Even when the body cannot be read, keep the header for candidate discovery.
	if err := scanner.Err(); err != nil {
		session.recordErr = fmt.Errorf("read session entries: %w", err)
	}
	return session, nil
}

func (session *piSessionCandidate) applyRecord(record piLogRecord, window piUsageWindow) {
	recordedAt, _ := time.Parse(time.RFC3339Nano, record.Timestamp)
	if record.Type == "session" {
		if session.headerSeen {
			session.recordErr = errors.New("multiple session headers")
			return
		}
		session.headerSeen = true
		applyPiSessionMeta(session, record, recordedAt)
		return
	}
	if !window.exit.IsZero() && recordedAt.After(window.exit) {
		return
	}
	switch record.Type {
	case "session_info":
		// The launch name is set before conversation; a later rename is not launch evidence.
		if !session.messageSeen && session.name == "" && !recordedAt.IsZero() {
			session.name = strings.TrimSpace(record.Name)
		}
	case "model_change":
		if window.exit.IsZero() || !recordedAt.IsZero() {
			applyPiModelChange(session, record)
		}
	case "message":
		if record.Message.Role == "user" || record.Message.Role == "assistant" {
			session.messageSeen = true
		}
		if record.Message.Usage.present {
			switch record.Message.Role {
			case "assistant":
				session.addUsage(record.Message.Usage, recordedAt, window)
			case "toolResult":
				usage := record.Message.Usage
				usage.requireTotal = true
				session.addUsage(usage, recordedAt, window)
			}
		}
	case "usage", "compaction", "branch_summary":
		session.addEntryUsage(record, recordedAt, window)
	}
}

func (session *piSessionCandidate) addEntryUsage(record piLogRecord, recordedAt time.Time, window piUsageWindow) {
	var usage piUsageRecord
	if len(record.Usage) == 0 {
		// Summary entries do not always report usage. A dedicated usage
		// entry without its payload cannot contribute a complete measurement.
		if record.Type != "usage" {
			return
		}
	} else if err := json.Unmarshal(record.Usage, &usage); err != nil {
		if session.recordErr == nil {
			session.recordErr = fmt.Errorf("decode Pi %s usage: %w", record.Type, err)
		}
		return
	}
	// Top-level operations such as cache warming may count cache reads in
	// the total. The assistant message fallback does not apply to them.
	usage.requireTotal = true
	session.addUsage(usage, recordedAt, window)
}

func applyPiSessionMeta(session *piSessionCandidate, record piLogRecord, fallback time.Time) {
	session.id = strings.TrimSpace(record.ID)
	session.cwd = strings.TrimSpace(record.CWD)
	session.hasParent = record.ParentSession != ""
	session.name = firstNonEmptyString(record.Name, record.Title)
	if !fallback.IsZero() {
		session.startedAt = fallback.UTC()
	}
}

func applyPiModelChange(session *piSessionCandidate, record piLogRecord) {
	provider := strings.TrimSpace(record.Provider)
	model := strings.TrimSpace(record.ModelID)
	switch {
	case provider != "" && model != "":
		session.model = provider + "/" + model
	case model != "":
		session.model = model
	}
}

func (session *piSessionCandidate) addUsage(usage piUsageRecord, recordedAt time.Time, window piUsageWindow) {
	if !window.exit.IsZero() && recordedAt.IsZero() {
		session.unsafeUsage = true
		return
	}
	if recordedAt.Before(window.start) {
		session.beforeStart.add(usage)
		return
	}
	session.totals.add(usage)
}

// captureResumedPiUsage requires both a verified pre-launch prefix and an
// observed exit. A later launch's baseline could include work done between
// executions, so it cannot substitute for the Pi exit boundary.
func captureResumedPiUsage(opts UsageCaptureOptions) taskstate.RecordRunUsageOptions {
	launch := opts.Launch
	result := taskstate.RecordRunUsageOptions{Session: cloneAgentSession(launch.SourceSession)}
	if launch.UsageBaseline == nil && launch.CostBaseline == nil {
		return unknownResumedCapture(result, "resumed_session_usage_baseline_unavailable")
	}
	window := piUsageWindow{start: opts.StartedAt, exit: opts.ObservedExitAt}
	if !window.valid() {
		return unknownResumedCapture(result, "pi_execution_window_unavailable")
	}
	session, err := resumeSessionFile(launch.SourceSession)
	if err != nil {
		return unknownResumedCapture(result, "read_resumed_session_failed: "+err.Error())
	}
	parsed, err := readPiResumeSession(session, window, usageExecutionDirs(opts))
	if err != nil {
		return unknownResumedCapture(result, "read_resumed_session_failed: "+err.Error())
	}
	if parsed.unsafeUsage || !parsed.startedAt.Before(window.start) {
		return unknownResumedCapture(result, "resumed_pi_session_usage_window_unsafe")
	}
	result.Model = parsed.model
	if launch.UsageBaseline != nil {
		if parsed.beforeStart.usage == nil || *parsed.beforeStart.usage != *launch.UsageBaseline {
			return unknownResumedCapture(result, "resumed_pi_session_usage_window_unsafe")
		}
		result.Usage = parsed.totals.usage
	}
	if baseline := parsed.beforeStart.costMicroUSD(); baseline != nil && launch.CostBaseline != nil && *baseline == *launch.CostBaseline {
		result.UsageCost = parsed.totals.usageCost()
	}
	if launch.UsageBaseline == nil {
		return unknownResumedCapture(result, "resumed_session_usage_baseline_unavailable")
	}
	if result.Usage == nil {
		return unknownResumedCapture(result, parsed.totals.unknownTokenReason("resumed_session_has_no_incremental_usage"))
	}
	result.UsageCapture = taskstate.AgentUsageCapture{
		Status: taskstate.UsageCaptureCaptured, Reason: piUsageCaptureReason(*result.Usage, "matched_resumed_pi_session"), CandidateCount: 1,
	}
	return result
}

func readPiResumeSession(session taskstate.AgentSession, window piUsageWindow, dirs []string) (piSessionCandidate, error) {
	parsed, err := parsePiSession(session.LogPath, window)
	if err != nil {
		return piSessionCandidate{}, fmt.Errorf("parse Pi session log: %w", err)
	}
	if parsed.recordErr != nil {
		return piSessionCandidate{}, fmt.Errorf("parse Pi session log: %w", parsed.recordErr)
	}
	if len(dirs) == 0 {
		return piSessionCandidate{}, errors.New("execution directory is missing")
	}
	for _, dir := range dirs {
		err = validateResumeSessionIdentity(session, parsed.id, parsed.cwd, dir)
		if err == nil {
			return parsed, nil
		}
	}
	return piSessionCandidate{}, err
}

func (totals piUsageTotals) costMicroUSD() *int64 {
	if totals.costUSD == nil {
		return nil
	}
	// Sum native dollars exactly before rounding to the stored precision.
	microUSD := new(big.Rat).Mul(totals.costUSD, big.NewRat(microUSDPerUSD, 1))
	amount, err := strconv.ParseInt(microUSD.FloatString(0), 10, 64)
	if err != nil {
		return nil
	}
	return &amount
}

func (totals piUsageTotals) usageCost() *taskstate.AgentUsageCost {
	amount := totals.costMicroUSD()
	if amount == nil {
		return nil
	}
	cost := PiReportedUsageCost(*amount)
	return &cost
}

func (totals *piUsageTotals) add(record piUsageRecord) {
	totals.addTokens(record)
	if totals.costIncomplete {
		return
	}
	amount, ok := record.dollars()
	if !ok || amount.Sign() < 0 {
		// A partial sum cannot establish the execution's reported cost.
		totals.costUSD = nil
		totals.costIncomplete = true
		return
	}
	if totals.costUSD == nil {
		totals.costUSD = amount
	} else {
		totals.costUSD.Add(totals.costUSD, amount)
	}
}

func (totals *piUsageTotals) addTokens(record piUsageRecord) {
	if totals.usageIncomplete {
		return
	}
	usage, ok := record.tokens()
	if !ok {
		totals.usage = nil
		totals.usageIncomplete = true
		return
	}
	if totals.usage == nil {
		totals.usage = &usage
		return
	}
	totals.usage.InputTokens += usage.InputTokens
	totals.usage.CachedInputTokens += usage.CachedInputTokens
	totals.usage.OutputTokens += usage.OutputTokens
	totals.usage.ReasoningOutputTokens += usage.ReasoningOutputTokens
	totals.usage.TotalTokens += usage.TotalTokens
}

func (record piUsageRecord) tokens() (taskstate.AgentUsage, bool) {
	var usage taskstate.AgentUsage
	var oneHourWrites int
	var hasInput, hasOutput, hasTotal bool
	for _, counter := range []struct {
		value   json.RawMessage
		target  *int
		present *bool
	}{
		{record.Input, &usage.InputTokens, &hasInput},
		{record.Output, &usage.OutputTokens, &hasOutput},
		{record.CacheRead, &usage.CachedInputTokens, nil},
		{record.CacheWrite, &usage.CachedInputTokens, nil},
		{record.CacheWrite1h, &oneHourWrites, nil},
		{record.Reasoning, &usage.ReasoningOutputTokens, nil},
		{record.TotalTokens, &usage.TotalTokens, &hasTotal},
	} {
		if len(counter.value) == 0 {
			continue
		}
		var number json.Number
		if json.Unmarshal(counter.value, &number) != nil {
			return taskstate.AgentUsage{}, false
		}
		if number == "" { // JSON null does not report a measurement.
			continue
		}
		count, err := strconv.Atoi(number.String())
		if err != nil || count < 0 {
			return taskstate.AgentUsage{}, false
		}
		*counter.target += count
		if counter.present != nil {
			*counter.present = true
		}
	}
	// One-hour writes are a subset, not an additional cache-write count.
	zeroConsistent := usage == (taskstate.AgentUsage{}) && oneHourWrites == 0
	if record.requireTotal {
		return usage, hasTotal && (usage.TotalTokens != 0 || zeroConsistent)
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	}
	if usage.TotalTokens != 0 {
		return usage, true
	}
	// Positive cache or reasoning counts contradict a zero total even when
	// the total was reported explicitly or input and output were both zero.
	return usage, zeroConsistent && (hasTotal || (hasInput && hasOutput))
}

func piTimestampFromFilename(path string) time.Time {
	name := filepath.Base(path)
	prefix, _, ok := strings.Cut(name, "_")
	if !ok {
		return time.Time{}
	}
	if len(prefix) != len("2006-01-02T15-04-05-000Z") {
		return time.Time{}
	}
	normalized := prefix[:13] + ":" + prefix[14:16] + ":" + prefix[17:19] + "." + prefix[20:]
	parsed, err := time.Parse("2006-01-02T15:04:05.000Z", normalized)
	if err != nil {
		return time.Time{}
	}
	return parsed.UTC()
}

func (totals piUsageTotals) unknownTokenReason(noUsage string) string {
	if totals.usageIncomplete {
		return "pi_session_token_usage_incomplete"
	}
	return noUsage
}

func piUsageCaptureReason(usage taskstate.AgentUsage, matched string) string {
	if usage == (taskstate.AgentUsage{}) {
		return UsageCaptureReasonMeasuredPiZero
	}
	return matched
}

func usageFromPiSession(session piSessionCandidate) taskstate.RecordRunUsageOptions {
	if session.recordErr != nil || session.unsafeUsage || session.beforeStart.usage != nil || session.beforeStart.usageIncomplete {
		return unknownUsage("pi_session_usage_window_unsafe", 1)
	}
	result := taskstate.RecordRunUsageOptions{
		Session: &taskstate.AgentSession{
			ID:      session.id,
			LogPath: session.path,
		},
		Model:     session.model,
		Usage:     session.totals.usage,
		UsageCost: session.totals.usageCost(),
	}
	if result.Usage == nil {
		result.UsageCapture = taskstate.AgentUsageCapture{
			Status:         taskstate.UsageCaptureUnknown,
			Reason:         session.totals.unknownTokenReason("matching_pi_session_has_no_assistant_usage"),
			CandidateCount: 1,
		}
		return result
	}
	result.UsageCapture = taskstate.AgentUsageCapture{
		Status:         taskstate.UsageCaptureCaptured,
		Reason:         piUsageCaptureReason(*result.Usage, "matched_pi_session"),
		CandidateCount: 1,
	}
	return result
}
