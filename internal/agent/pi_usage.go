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

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testguard"
)

const (
	piFreshLaunchWindow = 2 * time.Minute
	piStartClockSkew    = 2 * time.Second
)

var piSessionNameLineBreaks = regexp.MustCompile("[\r\n]+")

func (c *UsageCollector) capturePi(opts UsageCaptureOptions) harnessObservation {
	dirs := opts.cleanDirs()
	window := newExecutionWindow(opts)

	if sessionPath := opts.effectiveSessionPath(); sessionPath != "" {
		return c.capturePiDirect(sessionPath, opts, dirs, window)
	}

	if opts.StartedAt.IsZero() {
		return unknownPiObservation("pi_execution_window_unavailable", 0)
	}
	root, err := piSessionRoot(opts.Env)
	if err != nil {
		return unknownPiObservation("pi_session_dir_unavailable: "+err.Error(), 0)
	}

	candidates, err := c.matchingPiSessions(root, opts.SessionName, dirs, window)
	if err != nil {
		return unknownPiObservation("read_pi_sessions_failed: "+err.Error(), 0)
	}
	switch len(candidates) {
	case 0:
		return unknownPiObservation("no_matching_pi_session", 0)
	case 1:
		return observationFromPiSession(candidates[0], false, opts.ForRecalculation)
	default:
		return harnessObservation{
			status:         taskstate.UsageCaptureAmbiguous,
			reason:         "multiple_matching_pi_sessions",
			candidateCount: len(candidates),
			candidates:     piCaptureCandidates(candidates, opts.StartedAt),
		}
	}
}

func (c *UsageCollector) capturePiDirect(
	sessionPath string,
	opts UsageCaptureOptions,
	dirs []string,
	window executionWindow,
) harnessObservation {
	resumed := opts.isResumed()
	parsed, err := readPiSession(sessionPath, window, false, c.pi.openLog)
	if err != nil {
		obs := unknownPiObservation("read_pi_session_failed: "+err.Error(), 0)
		if resumed && opts.Launch.SourceSession != nil {
			obs.session = cloneAgentSession(opts.Launch.SourceSession)
			obs.candidateCount = 1
		}
		return obs
	}
	if resumed && opts.Launch.SourceSession != nil {
		expectedID := strings.TrimSpace(opts.Launch.SourceSession.ID)
		if expectedID != "" && parsed.id != expectedID {
			obs := unknownPiObservation(
				fmt.Sprintf("read_pi_session_failed: session id mismatch: recorded %q, log contains %q", expectedID, parsed.id),
				1,
			)
			obs.session = cloneAgentSession(opts.Launch.SourceSession)
			return obs
		}
	}
	if !cwdMatchesAny(parsed.cwd, dirs) {
		obs := unknownPiObservation("pi_session_cwd_mismatch", 1)
		if resumed && opts.Launch.SourceSession != nil {
			obs.session = cloneAgentSession(opts.Launch.SourceSession)
		}
		return obs
	}
	return observationFromPiSession(parsed, resumed, opts.ForRecalculation)
}

func (c *UsageCollector) matchingPiSessions(
	root string,
	sessionName string,
	dirs []string,
	window executionWindow,
) ([]piSessionCandidate, error) {
	index := c.pi.index(root)
	if index.err != nil {
		return nil, index.err
	}
	var candidates []piSessionCandidate
	for _, header := range index.headers {
		if !piHeaderMatches(header, sessionName, dirs, window) {
			continue
		}
		session, err := readPiSession(header.path, window, false, c.pi.openLog)
		if err != nil {
			session.recordErr = err
		}
		if piHeaderMatches(session, sessionName, dirs, window) {
			candidates = append(candidates, session)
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

func piHeaderMatches(session piSessionCandidate, sessionName string, dirs []string, window executionWindow) bool {
	// Exclude forked sessions: they may copy usage inside this launch's window.
	if session.hasParent {
		return false
	}
	if !session.startedAt.IsZero() {
		if !window.start.IsZero() && session.startedAt.Before(window.start.Add(-piStartClockSkew)) {
			return false
		}
		if !window.start.IsZero() && session.startedAt.After(window.start.Add(piFreshLaunchWindow)) {
			return false
		}
		if cutoff := window.upperCutoff(); !cutoff.IsZero() && session.startedAt.After(cutoff) {
			return false
		}
	}
	return piLaunchNameMatches(sessionName, session.name) &&
		(session.cwd == "" || cwdMatchesAny(session.cwd, dirs))
}

func piLaunchNameMatches(expected, native string) bool {
	// Pi's session_info replaces each run of CR/LF characters with one space.
	expected = strings.TrimSpace(piSessionNameLineBreaks.ReplaceAllString(expected, " "))
	return expected == "" || native == "" || expected == native
}

func piCaptureCandidates(candidates []piSessionCandidate, startedAt time.Time) []taskstate.UsageCaptureCandidate {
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
	path           string
	id             string
	name           string
	cwd            string
	model          string
	startedAt      time.Time
	totals         piUsageTotals
	timing         piTiming
	recordErr      error
	unreadableTail bool
	pastCutoff     bool
	unsafeUsage    bool
	headerSeen     bool
	messageSeen    bool
	hasParent      bool
}

type piUsageTotals struct {
	usage           *taskstate.AgentUsage
	usageIncomplete bool
	costUSD         *big.Rat
	costIncomplete  bool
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
	piTimingFields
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

func readPiSession(path string, window executionWindow, headerOnly bool, open func(string) (io.ReadCloser, error)) (piSessionCandidate, error) {
	session := piSessionCandidate{path: path, startedAt: piTimestampFromFilename(path)}
	file, err := open(path)
	if err != nil {
		return session, err
	}
	defer func() {
		_ = file.Close()
	}()

	var pendingBad error
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if pendingBad != nil && session.recordErr == nil {
			// A malformed line before EOF (not just a truncated final line) is unsafe.
			session.recordErr = pendingBad
		}
		var record piLogRecord
		if err := json.Unmarshal(line, &record); err != nil {
			// Ordinary capture tolerates any final decode failure. Recalculation
			// can only ignore an interrupted write.
			session.unreadableTail = !truncatedJSONRecord(line)
			// A later resume can end mid-write. Only a dated entry beyond
			// this execution's cutoff places that tail outside its window.
			if !session.pastCutoff || session.unreadableTail {
				session.timing.incomplete = true
			}
			pendingBad = fmt.Errorf("decode session entry: %w", err)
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
	if err := scanner.Err(); err != nil {
		session.recordErr = fmt.Errorf("read session entries: %w", err)
	}
	return session, nil
}

func (session *piSessionCandidate) applyRecord(record piLogRecord, window executionWindow) {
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
	session.pastCutoff = (!window.exitAt.IsZero() && recordedAt.After(window.exitAt)) ||
		(!window.upperBound.IsZero() && !recordedAt.Before(window.upperBound))
	if session.pastCutoff {
		return
	}
	switch record.Type {
	case "session_info":
		// Launch name is set before conversation; a later rename is not launch evidence.
		if !session.messageSeen && session.name == "" && !recordedAt.IsZero() {
			session.name = strings.TrimSpace(record.Name)
		}
	case "model_change":
		if window.upperCutoff().IsZero() || !recordedAt.IsZero() {
			applyPiModelChange(session, record)
		}
	case "message":
		session.timing.add(record.Message, recordedAt, window)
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

func (session *piSessionCandidate) addEntryUsage(record piLogRecord, recordedAt time.Time, window executionWindow) {
	var usage piUsageRecord
	if len(record.Usage) == 0 {
		if record.Type != "usage" {
			return
		}
	} else if err := json.Unmarshal(record.Usage, &usage); err != nil {
		session.unsafeUsage = true
		return
	}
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

func (session *piSessionCandidate) addUsage(usage piUsageRecord, recordedAt time.Time, window executionWindow) {
	if recordedAt.IsZero() && (!window.start.IsZero() || !window.upperCutoff().IsZero()) {
		session.unsafeUsage = true
		return
	}
	if !window.start.IsZero() && recordedAt.Before(window.start) {
		return
	}
	session.totals.add(usage)
}

func (totals piUsageTotals) costMicroUSD() *int64 {
	if totals.costUSD == nil {
		return nil
	}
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
		if number == "" {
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
	return usage, zeroConsistent && (hasTotal || (hasInput && hasOutput))
}

func piTimestampFromFilename(path string) time.Time {
	name := filepath.Base(path)
	prefix, _, ok := strings.Cut(name, "_")
	if !ok || len(prefix) != len("2006-01-02T15-04-05-000Z") {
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

func observationFromPiSession(session piSessionCandidate, resumed, strict bool) harnessObservation {
	if session.recordErr != nil || (strict && session.unreadableTail) {
		return unknownPiObservation("pi_session_usage_window_unsafe", 1)
	}
	identity := &taskstate.AgentSession{ID: session.id, LogPath: session.path}
	timing := session.timing.measure()
	if session.unsafeUsage {
		// An unplaceable usage entry need not invalidate timed messages.
		obs := unknownPiObservation("pi_session_usage_window_unsafe", 1)
		if timing != nil {
			obs.session, obs.timing = identity, timing
		}
		return obs
	}
	obs := harnessObservation{
		session:        identity,
		model:          session.model,
		usage:          session.totals.usage,
		timing:         timing,
		harnessCost:    session.totals.usageCost(),
		candidateCount: 1,
	}
	if obs.usage == nil {
		defaultReason := "matching_pi_session_has_no_assistant_usage"
		if resumed {
			defaultReason = "resumed_session_has_no_incremental_usage"
		}
		obs.status = taskstate.UsageCaptureUnknown
		obs.reason = session.totals.unknownTokenReason(defaultReason)
		return obs
	}
	obs.status = taskstate.UsageCaptureCaptured
	if resumed {
		obs.reason = "matched_resumed_pi_session"
	} else {
		obs.reason = "matched_pi_session"
	}
	return obs
}

func unknownPiObservation(reason string, candidateCount int) harnessObservation {
	return harnessObservation{
		status:         taskstate.UsageCaptureUnknown,
		reason:         reason,
		candidateCount: candidateCount,
	}
}
