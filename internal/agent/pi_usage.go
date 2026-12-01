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
	window := piUsageWindow{start: opts.StartedAt, exit: opts.ObservedExitAt}
	if !window.valid() {
		return unknownUsage("pi_execution_window_unavailable", 0)
	}
	root, err := piSessionRoot(opts.Env)
	if err != nil {
		return unknownUsage("pi_session_dir_unavailable: "+err.Error(), 0)
	}

	candidates, err := matchingPiSessions(root, opts, window)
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
	usage *taskstate.AgentUsage
	cost  *taskstate.AgentUsageCost
}

func matchingPiSessions(root string, opts PiUsageCaptureOptions, window piUsageWindow) ([]piSessionCandidate, error) {
	var candidates []piSessionCandidate
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if path == root && entry == nil && errors.Is(walkErr, os.ErrNotExist) {
			return nil
		}
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		session, parseErr := parsePiSession(path, window)
		if parseErr != nil {
			session.recordErr = parseErr
		}
		if piSessionMatches(session, opts, window) {
			candidates = append(candidates, session)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return candidates, nil
}

func piSessionMatches(session piSessionCandidate, opts PiUsageCaptureOptions, window piUsageWindow) bool {
	// A derived session can contain copied usage inside this launch's window.
	if session.hasParent {
		return false
	}
	// Unreadable identity metadata cannot rule a log out. Known directory or
	// time evidence still can, including a native filename timestamp.
	if session.cwd != "" && !piSessionCWDMatches(session.cwd, opts) {
		return false
	}
	if !session.startedAt.IsZero() && (session.startedAt.Before(window.start) ||
		session.startedAt.After(window.exit) || session.startedAt.After(window.start.Add(piFreshLaunchWindow))) {
		return false
	}
	return piLaunchNameMatches(opts.SessionName, session.name)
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
}

type piMessageRecord struct {
	Role  string        `json:"role"`
	Usage piUsageRecord `json:"usage"`
}

type piUsageRecord struct {
	Input       json.Number       `json:"input"`
	Output      json.Number       `json:"output"`
	CacheRead   json.Number       `json:"cacheRead"`
	CacheWrite  json.Number       `json:"cacheWrite"`
	Reasoning   json.Number       `json:"reasoning"`
	TotalTokens json.Number       `json:"totalTokens"`
	Cost        piUsageCostRecord `json:"cost"`
}

type piUsageCostRecord struct {
	Total json.Number `json:"total"`
}

func parsePiSession(path string, window piUsageWindow) (piSessionCandidate, error) {
	session := piSessionCandidate{path: path, startedAt: piTimestampFromFilename(path)}
	file, err := os.Open(path)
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
		session.applyRecord(record, window)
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
		session.addAssistantUsage(record.Message, recordedAt, window)
	}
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

func (session *piSessionCandidate) addAssistantUsage(message piMessageRecord, recordedAt time.Time, window piUsageWindow) {
	if message.Role != "assistant" || piUsageRecordIsZero(message.Usage) {
		return
	}
	if !window.exit.IsZero() && recordedAt.IsZero() {
		session.unsafeUsage = true
		return
	}
	if recordedAt.Before(window.start) {
		session.beforeStart.add(message.Usage)
		return
	}
	session.totals.add(message.Usage)
}

// captureResumedPiUsage requires both a verified pre-launch prefix and an
// observed exit. A later launch's baseline could include work done between
// executions, so it cannot substitute for the Pi exit boundary.
func captureResumedPiUsage(opts UsageCaptureOptions) taskstate.RecordRunUsageOptions {
	launch := opts.Launch
	result := taskstate.RecordRunUsageOptions{Session: cloneAgentSession(launch.SourceSession)}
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
	if parsed.unsafeUsage || !parsed.startedAt.Before(window.start) ||
		parsed.beforeStart.usage == nil || *parsed.beforeStart.usage != *launch.UsageBaseline {
		return unknownResumedCapture(result, "resumed_pi_session_usage_window_unsafe")
	}
	if parsed.totals.usage == nil || resumeUsageIsZero(*parsed.totals.usage) {
		return unknownResumedCapture(result, "resumed_session_has_no_incremental_usage")
	}
	result.Model = parsed.model
	result.Usage = parsed.totals.usage
	if baseline := parsed.beforeStart.costMicroUSD(); baseline != nil && launch.CostBaseline != nil && *baseline == *launch.CostBaseline {
		result.UsageCost = parsed.totals.cost
	}
	result.UsageCapture = taskstate.AgentUsageCapture{
		Status: taskstate.UsageCaptureCaptured, Reason: "matched_resumed_pi_session", CandidateCount: 1,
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
	if totals.cost == nil {
		return nil
	}
	cost := totals.cost.AmountMicroUSD
	return &cost
}

func (totals *piUsageTotals) add(usageRecord piUsageRecord) {
	usage := taskstate.AgentUsage{}
	if totals.usage != nil {
		usage = *totals.usage
	}
	inputTokens := piJSONInt(usageRecord.Input)
	outputTokens := piJSONInt(usageRecord.Output)
	totalTokens := piJSONInt(usageRecord.TotalTokens)
	if totalTokens == 0 {
		totalTokens = inputTokens + outputTokens
	}
	usage.InputTokens += inputTokens
	usage.CachedInputTokens += piJSONInt(usageRecord.CacheRead) + piJSONInt(usageRecord.CacheWrite)
	usage.OutputTokens += outputTokens
	usage.ReasoningOutputTokens += piJSONInt(usageRecord.Reasoning)
	usage.TotalTokens += totalTokens
	totals.usage = &usage

	costMicroUSD := piCostMicroUSD(usageRecord.Cost.Total)
	if costMicroUSD <= 0 {
		return
	}
	cost := PiReportedUsageCost(costMicroUSD)
	if totals.cost != nil {
		cost.AmountMicroUSD += totals.cost.AmountMicroUSD
	}
	totals.cost = &cost
}

func piUsageRecordIsZero(usage piUsageRecord) bool {
	return usage.Input == "" &&
		usage.Output == "" &&
		usage.CacheRead == "" &&
		usage.CacheWrite == "" &&
		usage.Reasoning == "" &&
		usage.TotalTokens == "" &&
		usage.Cost.Total == ""
}

func piJSONInt(value json.Number) int {
	text := strings.TrimSpace(value.String())
	if text == "" {
		return 0
	}
	integer, err := strconv.Atoi(text)
	if err == nil && integer > 0 {
		return integer
	}
	return 0
}

func piCostMicroUSD(value json.Number) int64 {
	text := strings.TrimSpace(value.String())
	if text == "" {
		return 0
	}
	return decimalUSDMicroUSD(text)
}

func decimalUSDMicroUSD(text string) int64 {
	text = strings.TrimSpace(text)
	if text == "" || strings.HasPrefix(text, "-") {
		return 0
	}
	whole, fraction, _ := strings.Cut(text, ".")
	wholeValue, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		amount, parseErr := strconv.ParseFloat(text, 64)
		if parseErr != nil || amount <= 0 {
			return 0
		}
		return int64(math.Round(amount * float64(microUSDPerUSD)))
	}
	fraction = strings.TrimRight(fraction, " \t\r\n")
	if len(fraction) > 6 {
		round := fraction[6] >= '5'
		fraction = fraction[:6]
		for len(fraction) < 6 {
			fraction += "0"
		}
		fractionValue, err := strconv.ParseInt(fraction, 10, 64)
		if err != nil {
			return 0
		}
		if round {
			fractionValue++
		}
		return wholeValue*microUSDPerUSD + fractionValue
	}
	for len(fraction) < 6 {
		fraction += "0"
	}
	fractionValue, err := strconv.ParseInt(fraction, 10, 64)
	if err != nil {
		return 0
	}
	return wholeValue*microUSDPerUSD + fractionValue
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

func usageFromPiSession(session piSessionCandidate) taskstate.RecordRunUsageOptions {
	if session.recordErr != nil || session.unsafeUsage || session.beforeStart.usage != nil {
		return unknownUsage("pi_session_usage_window_unsafe", 1)
	}
	result := taskstate.RecordRunUsageOptions{
		Session: &taskstate.AgentSession{
			ID:      session.id,
			LogPath: session.path,
		},
		Model: session.model,
	}
	if session.totals.usage == nil {
		result.UsageCapture = taskstate.AgentUsageCapture{
			Status:         taskstate.UsageCaptureUnknown,
			Reason:         "matching_pi_session_has_no_assistant_usage",
			CandidateCount: 1,
		}
		return result
	}
	result.Usage = session.totals.usage
	result.UsageCost = session.totals.cost
	result.UsageCapture = taskstate.AgentUsageCapture{
		Status:         taskstate.UsageCaptureCaptured,
		Reason:         "matched_pi_session",
		CandidateCount: 1,
	}
	return result
}
