package agent

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testguard"
	_ "modernc.org/sqlite" // Register pure-Go SQLite driver for read-only conversation summary queries.
)

const (
	antigravityFreshLaunchWindow = 2 * time.Minute
	antigravityStartClockSkew    = 2 * time.Second
	antigravitySummariesDBFile   = "conversation_summaries.db"
)

type antigravitySummaryRow struct {
	conversationID string
	workspaceDirs  []string
	subagent       bool
}

type antigravitySummaryIndex struct {
	rows  []antigravitySummaryRow
	byID  map[string]antigravitySummaryRow
	found bool
	err   error
}

type antigravityTranscriptHeader struct {
	startedAt   time.Time
	userPrompt  string
	sessionName string
}

type antigravityCachedHeader struct {
	header antigravityTranscriptHeader
	err    error
}

type antigravitySessionCandidate struct {
	id          string
	logPath     string
	cwd         string
	sessionName string
	startedAt   time.Time
}

type antigravitySessionDiscovery struct {
	roots   map[string]antigravitySummaryIndex
	headers map[string]antigravityCachedHeader
	open    func(string) (io.ReadCloser, error)
}

func (d *antigravitySessionDiscovery) openLog(path string) (io.ReadCloser, error) {
	if d != nil && d.open != nil {
		return d.open(path)
	}
	return os.Open(path)
}

func (d *antigravitySessionDiscovery) index(root string) antigravitySummaryIndex {
	if d.roots == nil {
		d.roots = make(map[string]antigravitySummaryIndex)
	}
	if cached, ok := d.roots[root]; ok {
		return cached
	}
	idx := loadAntigravitySummaryIndex(root)
	d.roots[root] = idx
	return idx
}

func (d *antigravitySessionDiscovery) header(path string) (antigravityTranscriptHeader, error) {
	if d.headers == nil {
		d.headers = make(map[string]antigravityCachedHeader)
	}
	if cached, ok := d.headers[path]; ok {
		return cached.header, cached.err
	}
	header, err := readAntigravityTranscriptHeader(path, d.openLog)
	d.headers[path] = antigravityCachedHeader{header: header, err: err}
	return header, err
}

func (c *UsageCollector) captureAntigravity(opts UsageCaptureOptions) harnessObservation {
	dirs := opts.cleanDirs()
	window := newExecutionWindow(opts)

	if sessionPath := opts.effectiveSessionPath(); sessionPath != "" {
		return c.captureAntigravityDirect(sessionPath, opts, dirs, window)
	}
	if opts.StartedAt.IsZero() {
		return unknownAntigravityObservation("antigravity_execution_window_unavailable", 0)
	}

	root, err := antigravityRoot(opts.Env)
	if err != nil {
		return unknownAntigravityObservation("antigravity_home_unavailable: "+err.Error(), 0)
	}
	candidates, err := c.matchingAntigravitySessions(root, opts.SessionName, dirs, window)
	if err != nil {
		return unknownAntigravityObservation("read_antigravity_sessions_failed: "+err.Error(), 0)
	}

	switch len(candidates) {
	case 0:
		return unknownAntigravityObservation("no_matching_antigravity_session", 0)
	case 1:
		return c.parseAntigravityObservation(candidates[0].id, candidates[0].logPath, false, window, "matched_antigravity_session", 1, nil)
	default:
		return harnessObservation{
			status:         taskstate.UsageCaptureAmbiguous,
			reason:         "multiple_matching_antigravity_sessions",
			candidateCount: len(candidates),
			candidates:     antigravityCaptureCandidates(candidates, opts.StartedAt),
		}
	}
}

func (c *UsageCollector) captureAntigravityDirect(
	sessionPath string,
	opts UsageCaptureOptions,
	dirs []string,
	window executionWindow,
) harnessObservation {
	resumed := opts.isResumed()
	parsed, err := parseAntigravityTranscript(sessionPath, resumed, window, c.antigravity.openLog)
	if err != nil {
		return directAntigravityFailure(opts, "read_antigravity_session_failed: "+err.Error(), 0)
	}

	convID, okID := antigravityConversationIDFromLogPath(sessionPath)
	if resumed && opts.Launch.SourceSession != nil {
		expectedID := strings.TrimSpace(opts.Launch.SourceSession.ID)
		if expectedID != "" && (!okID || convID != expectedID) {
			return directAntigravityFailure(
				opts,
				fmt.Sprintf("read_antigravity_session_failed: session id mismatch: recorded %q, log contains %q", expectedID, convID),
				1,
			)
		}
		if !okID {
			convID = expectedID
		}
	}
	if convID == "" {
		return directAntigravityFailure(opts, "read_antigravity_session_failed: missing conversation id in log path", 1)
	}

	if mismatchReason := c.validateAntigravitySummaryRow(opts.Env, convID, dirs); mismatchReason != "" {
		return directAntigravityFailure(opts, mismatchReason, 1)
	}

	reason := "matched_antigravity_session"
	if resumed {
		reason = "matched_resumed_antigravity_session"
	}
	return observationFromAntigravityTranscript(convID, sessionPath, parsed, resumed, reason, 1, nil)
}

func (c *UsageCollector) parseAntigravityObservation(
	convID string,
	path string,
	resumed bool,
	window executionWindow,
	matchedReason string,
	candidateCount int,
	candidates []taskstate.UsageCaptureCandidate,
) harnessObservation {
	parsed, err := parseAntigravityTranscript(path, resumed, window, c.antigravity.openLog)
	if err != nil {
		return unknownAntigravityObservation("read_antigravity_session_failed: "+err.Error(), candidateCount)
	}
	return observationFromAntigravityTranscript(convID, path, parsed, resumed, matchedReason, candidateCount, candidates)
}

func observationFromAntigravityTranscript(
	convID string,
	path string,
	parsed parsedAntigravityTranscript,
	resumed bool,
	matchedReason string,
	candidateCount int,
	candidates []taskstate.UsageCaptureCandidate,
) harnessObservation {
	obs := harnessObservation{
		session: &taskstate.AgentSession{
			ID:      convID,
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
			obs.reason = "matching_antigravity_session_has_no_token_usage"
		}
		return obs
	}
	usage := sumAPITurns(parsed.turns)
	obs.usage = &usage
	obs.apiTurns = parsed.turns
	obs.status = taskstate.UsageCaptureCaptured
	obs.reason = matchedReason
	return obs
}

func (c *UsageCollector) validateAntigravitySummaryRow(env map[string]string, convID string, dirs []string) string {
	root, err := antigravityRoot(env)
	if err != nil {
		return ""
	}
	idx := c.antigravity.index(root)
	if idx.err != nil || !idx.found {
		return ""
	}
	row, ok := idx.byID[convID]
	if !ok {
		return ""
	}
	if row.subagent {
		return "antigravity_session_is_subagent"
	}
	if _, matched := matchAntigravityWorkspace(row.workspaceDirs, dirs); !matched {
		return "antigravity_session_cwd_mismatch"
	}
	return ""
}

func directAntigravityFailure(opts UsageCaptureOptions, reason string, candidateCount int) harnessObservation {
	obs := unknownAntigravityObservation(reason, candidateCount)
	if opts.isResumed() && opts.Launch.SourceSession != nil {
		obs.session = cloneAgentSession(opts.Launch.SourceSession)
		if obs.candidateCount == 0 {
			obs.candidateCount = 1
		}
	}
	return obs
}

func (c *UsageCollector) matchingAntigravitySessions(
	root string,
	sessionName string,
	dirs []string,
	window executionWindow,
) ([]antigravitySessionCandidate, error) {
	idx := c.antigravity.index(root)
	if idx.err != nil {
		return nil, idx.err
	}
	if !idx.found {
		return nil, nil
	}

	var candidates []antigravitySessionCandidate
	for _, row := range idx.rows {
		if row.subagent {
			continue
		}
		matchedDir, ok := matchAntigravityWorkspace(row.workspaceDirs, dirs)
		if !ok {
			continue
		}
		logPath := antigravityTranscriptPath(root, row.conversationID)
		header, err := c.antigravity.header(logPath)
		if err != nil {
			continue
		}
		if !antigravityHeaderMatches(header, sessionName, window) {
			continue
		}
		candidates = append(candidates, antigravitySessionCandidate{
			id:          row.conversationID,
			logPath:     logPath,
			cwd:         matchedDir,
			sessionName: header.sessionName,
			startedAt:   header.startedAt,
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].startedAt.Equal(candidates[j].startedAt) {
			return candidates[i].startedAt.Before(candidates[j].startedAt)
		}
		return candidates[i].id < candidates[j].id
	})
	return candidates, nil
}

func antigravityHeaderMatches(header antigravityTranscriptHeader, sessionName string, window executionWindow) bool {
	if header.startedAt.IsZero() {
		return false
	}
	if !window.start.IsZero() {
		if header.startedAt.Before(window.start.Add(-antigravityStartClockSkew)) {
			return false
		}
		if header.startedAt.After(window.start.Add(antigravityFreshLaunchWindow)) {
			return false
		}
	}
	if cutoff := window.upperCutoff(); !cutoff.IsZero() && header.startedAt.After(cutoff) {
		return false
	}
	return antigravityLaunchNameMatches(sessionName, header.userPrompt)
}

func antigravityLaunchNameMatches(expected, userPrompt string) bool {
	expected = normalizeAntigravityPromptText(expected)
	if expected == "" {
		return true
	}
	prompt := normalizeAntigravityPromptText(userPrompt)
	return strings.HasPrefix(prompt, expected+" - ")
}

func normalizeAntigravityPromptText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.TrimSpace(text)
}

func antigravityCaptureCandidates(candidates []antigravitySessionCandidate, startedAt time.Time) []taskstate.UsageCaptureCandidate {
	descriptors := make([]taskstate.UsageCaptureCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		var offsetMillis int64
		if !candidate.startedAt.IsZero() {
			offsetMillis = candidate.startedAt.Sub(startedAt).Abs().Milliseconds()
		}
		descriptors = append(descriptors, taskstate.UsageCaptureCandidate{
			SessionID:         candidate.id,
			SessionName:       candidate.sessionName,
			LogPath:           candidate.logPath,
			CWD:               candidate.cwd,
			StartedAt:         candidate.startedAt,
			StartOffsetMillis: offsetMillis,
		})
	}
	return descriptors
}

func antigravityRoot(env map[string]string) (string, error) {
	if env == nil {
		env = map[string]string{}
	}
	if value := strings.TrimSpace(env["ANTIGRAVITY_CLI_DIR"]); value != "" {
		if !filepath.IsAbs(value) {
			return "", fmt.Errorf("ANTIGRAVITY_CLI_DIR must be absolute, got %q", value)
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
	return filepath.Join(filepath.Clean(home), ".gemini", "antigravity-cli"), nil
}

func antigravityTranscriptPath(root, conversationID string) string {
	return filepath.Join(root, "brain", conversationID, ".system_generated", "logs", "transcript.jsonl")
}

func antigravityConversationIDFromLogPath(logPath string) (string, bool) {
	cleaned := filepath.Clean(strings.TrimSpace(logPath))
	if filepath.Base(cleaned) != "transcript.jsonl" {
		return "", false
	}
	logsDir := filepath.Dir(cleaned)
	if filepath.Base(logsDir) != "logs" {
		return "", false
	}
	sysDir := filepath.Dir(logsDir)
	if filepath.Base(sysDir) != ".system_generated" {
		return "", false
	}
	convDir := filepath.Dir(sysDir)
	convID := filepath.Base(convDir)
	if filepath.Base(filepath.Dir(convDir)) != "brain" {
		return "", false
	}
	if !isValidAntigravityConversationID(convID) {
		return "", false
	}
	return convID, true
}

func isValidAntigravityConversationID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, `/\`)
}

func loadAntigravitySummaryIndex(root string) antigravitySummaryIndex {
	dbPath := filepath.Join(root, antigravitySummariesDBFile)
	info, err := os.Stat(dbPath)
	if errors.Is(err, os.ErrNotExist) {
		return antigravitySummaryIndex{found: false}
	}
	if err != nil {
		return antigravitySummaryIndex{err: err}
	}
	if info.IsDir() {
		return antigravitySummaryIndex{err: fmt.Errorf("%q is a directory", dbPath)}
	}

	dsn := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(dbPath),
		RawQuery: "mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(2000)",
	}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return antigravitySummaryIndex{err: err}
	}
	defer func() { _ = db.Close() }()

	rows, err := db.Query(`SELECT conversation_id, COALESCE(workspace_uris, ''), COALESCE(parent_conversation_id, ''), COALESCE(nesting_depth, 0) FROM conversation_summaries`)
	if err != nil {
		return antigravitySummaryIndex{err: err}
	}
	defer func() { _ = rows.Close() }()

	idx := antigravitySummaryIndex{
		byID:  make(map[string]antigravitySummaryRow),
		found: true,
	}
	for rows.Next() {
		var rawID, rawURIs, parentID string
		var nestingDepth int
		if err := rows.Scan(&rawID, &rawURIs, &parentID, &nestingDepth); err != nil {
			return antigravitySummaryIndex{err: err}
		}
		id := strings.TrimSpace(rawID)
		if !isValidAntigravityConversationID(id) {
			continue
		}
		row := antigravitySummaryRow{
			conversationID: id,
			workspaceDirs:  parseAntigravityWorkspaceURIs(rawURIs),
			subagent:       strings.TrimSpace(parentID) != "" || nestingDepth > 0,
		}
		idx.rows = append(idx.rows, row)
		idx.byID[id] = row
	}
	if err := rows.Err(); err != nil {
		return antigravitySummaryIndex{err: err}
	}
	return idx
}

func parseAntigravityWorkspaceURIs(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var uris []string
	if err := json.Unmarshal([]byte(trimmed), &uris); err != nil {
		return nil
	}
	var dirs []string
	for _, rawURI := range uris {
		parsed, err := url.Parse(strings.TrimSpace(rawURI))
		if err != nil || !strings.EqualFold(parsed.Scheme, "file") {
			continue
		}
		if parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost") {
			continue
		}
		dirs = appendCleanDir(dirs, parsed.Path)
	}
	return dirs
}

func matchAntigravityWorkspace(workspaceDirs []string, dirs []string) (string, bool) {
	if len(dirs) == 0 {
		if len(workspaceDirs) > 0 {
			return workspaceDirs[0], true
		}
		return "", true
	}
	for _, workspaceDir := range workspaceDirs {
		if cwdMatchesAny(workspaceDir, dirs) {
			return workspaceDir, true
		}
	}
	return "", false
}

type antigravityTranscriptRecord struct {
	StepIndex       *int            `json:"step_index"`
	Type            string          `json:"type"`
	CreatedAt       string          `json:"created_at"`
	Content         string          `json:"content"`
	Model           string          `json:"model"`
	InputTokens     json.RawMessage `json:"input_tokens"`
	CacheReadTokens json.RawMessage `json:"cache_read_tokens"`
	OutputTokens    json.RawMessage `json:"output_tokens"`
}

type parsedAntigravityTranscript struct {
	header        antigravityTranscriptHeader
	observedModel string
	turns         []apiTurnUsage
}

type antigravityParseState struct {
	resumed         bool
	window          executionWindow
	parsed          parsedAntigravityTranscript
	headerSeen      bool
	currentModel    string
	lastWindowModel string
}

func (s *antigravityParseState) apply(record antigravityTranscriptRecord) error {
	if !s.headerSeen && (record.StepIndex == nil || *record.StepIndex == 0) && record.Type == "USER_INPUT" {
		header, err := decodeAntigravityTranscriptHeader(record)
		if err != nil {
			return err
		}
		s.parsed.header = header
		s.headerSeen = true
		return nil
	}

	if model := strings.TrimSpace(record.Model); model != "" {
		s.currentModel = model
	}

	if record.Type != "PLANNER_RESPONSE" && record.Type != "CHECKPOINT" {
		return nil
	}

	recordedAt, _ := time.Parse(time.RFC3339Nano, strings.TrimSpace(record.CreatedAt))
	if !antigravityRecordInWindow(recordedAt, s.resumed, s.window) {
		return nil
	}

	turnModel := firstNonEmptyString(record.Model, s.currentModel)
	if turnModel != "" {
		s.lastWindowModel = turnModel
	}

	input, cacheRead, output, ok := decodeAntigravityStepTokens(record)
	if !ok {
		return nil
	}
	s.parsed.turns = append(s.parsed.turns, apiTurnUsage{
		model:             turnModel,
		inputTokens:       input,
		cachedInputTokens: cacheRead,
		outputTokens:      output,
		totalTokens:       input + cacheRead + output,
		additiveInput:     true,
	})
	if turnModel != "" {
		s.parsed.observedModel = turnModel
	}
	return nil
}

func parseAntigravityTranscript(
	path string,
	resumed bool,
	window executionWindow,
	open func(string) (io.ReadCloser, error),
) (parsedAntigravityTranscript, error) {
	file, err := open(path)
	if err != nil {
		return parsedAntigravityTranscript{}, err
	}
	defer func() { _ = file.Close() }()

	state := antigravityParseState{resumed: resumed, window: window}
	var truncatedErr error

	reader := bufio.NewReaderSize(file, 64*1024)
	for {
		rawLine, readErr := reader.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return parsedAntigravityTranscript{}, readErr
		}
		line := bytes.TrimSpace(rawLine)
		if len(line) > 0 {
			var record antigravityTranscriptRecord
			if err := json.Unmarshal(line, &record); err != nil {
				decodeErr := fmt.Errorf("decode antigravity transcript record: %w", err)
				// A newline-terminated malformed line is a complete corrupt record;
				// only an unterminated final fragment at EOF (truncated on kill) is tolerated.
				if bytes.HasSuffix(rawLine, []byte{'\n'}) {
					return parsedAntigravityTranscript{}, decodeErr
				}
				truncatedErr = decodeErr
			} else if err := state.apply(record); err != nil {
				return parsedAntigravityTranscript{}, err
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	if !state.headerSeen {
		if truncatedErr != nil {
			return parsedAntigravityTranscript{}, truncatedErr
		}
		return parsedAntigravityTranscript{}, errors.New("missing step 0 USER_INPUT record")
	}
	if state.parsed.observedModel == "" {
		state.parsed.observedModel = state.lastWindowModel
	}
	return state.parsed, nil
}

func antigravityRecordInWindow(recordedAt time.Time, resumed bool, window executionWindow) bool {
	if recordedAt.IsZero() {
		return !resumed && window.upperBound.IsZero()
	}
	if resumed {
		if !window.start.IsZero() && recordedAt.Before(antigravityWindowBound(window.start, recordedAt)) {
			return false
		}
	} else if !window.start.IsZero() && recordedAt.Before(window.start.Add(-antigravityStartClockSkew)) {
		return false
	}
	if !window.exitAt.IsZero() && recordedAt.After(window.exitAt) {
		return false
	}
	if !window.upperBound.IsZero() && !recordedAt.Before(antigravityWindowBound(window.upperBound, recordedAt)) {
		return false
	}
	return true
}

func antigravityWindowBound(bound, recordedAt time.Time) time.Time {
	// Antigravity serializes created_at with whole-second precision; align
	// execution boundaries to whole seconds for whole-second records so
	// interrupted UpperBoundAt and resumed StartedAt partition cleanly.
	if recordedAt.Nanosecond() == 0 {
		return bound.Truncate(time.Second)
	}
	return bound
}

func decodeAntigravityStepTokens(record antigravityTranscriptRecord) (input, cacheRead, output int, ok bool) {
	var hasField bool
	for _, field := range []struct {
		raw    json.RawMessage
		target *int
	}{
		{record.InputTokens, &input},
		{record.CacheReadTokens, &cacheRead},
		{record.OutputTokens, &output},
	} {
		value, present, valid := parseAntigravityTokenCount(field.raw)
		if !valid {
			return 0, 0, 0, false
		}
		if present {
			*field.target = value
			hasField = true
		}
	}
	if !hasField || (input == 0 && cacheRead == 0 && output == 0) {
		return 0, 0, 0, false
	}
	return input, cacheRead, output, true
}

func parseAntigravityTokenCount(raw json.RawMessage) (value int, present bool, valid bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return 0, false, true
	}
	var number json.Number
	if err := json.Unmarshal(trimmed, &number); err != nil {
		return 0, false, false
	}
	count, err := strconv.Atoi(number.String())
	if err != nil || count < 0 {
		return 0, false, false
	}
	return count, true, true
}

func decodeAntigravityTranscriptHeader(record antigravityTranscriptRecord) (antigravityTranscriptHeader, error) {
	parsedAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(record.CreatedAt))
	if err != nil || parsedAt.IsZero() {
		return antigravityTranscriptHeader{}, errors.New("missing step 0 USER_INPUT timestamp")
	}
	prompt := extractAntigravityUserPrompt(record.Content)
	return antigravityTranscriptHeader{
		startedAt:   parsedAt.UTC(),
		userPrompt:  prompt,
		sessionName: extractAntigravitySessionName(prompt),
	}, nil
}

func readAntigravityTranscriptHeader(
	path string,
	open func(string) (io.ReadCloser, error),
) (antigravityTranscriptHeader, error) {
	file, err := open(path)
	if err != nil {
		return antigravityTranscriptHeader{}, err
	}
	defer func() { _ = file.Close() }()

	reader := bufio.NewReaderSize(file, 64*1024)
	for {
		rawLine, readErr := reader.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return antigravityTranscriptHeader{}, readErr
		}
		line := bytes.TrimSpace(rawLine)
		if len(line) > 0 {
			var record antigravityTranscriptRecord
			if err := json.Unmarshal(line, &record); err != nil {
				return antigravityTranscriptHeader{}, fmt.Errorf("decode antigravity transcript record: %w", err)
			}
			if record.StepIndex != nil && *record.StepIndex > 0 {
				break
			}
			if record.Type == "USER_INPUT" {
				return decodeAntigravityTranscriptHeader(record)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	return antigravityTranscriptHeader{}, errors.New("missing step 0 USER_INPUT record")
}

func extractAntigravityUserPrompt(content string) string {
	trimmed := strings.TrimSpace(content)
	if start := strings.Index(trimmed, "<USER_REQUEST>"); start >= 0 {
		rest := trimmed[start+len("<USER_REQUEST>"):]
		if end := strings.Index(rest, "</USER_REQUEST>"); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
		return strings.TrimSpace(rest)
	}
	return trimmed
}

func extractAntigravitySessionName(userPrompt string) string {
	prompt := normalizeAntigravityPromptText(userPrompt)
	firstLine, _, _ := strings.Cut(prompt, "\n")
	prefix, _, ok := strings.Cut(firstLine, " - ")
	if !ok {
		return ""
	}
	return strings.TrimSpace(prefix)
}

func unknownAntigravityObservation(reason string, candidateCount int) harnessObservation {
	return harnessObservation{
		status:         taskstate.UsageCaptureUnknown,
		reason:         reason,
		candidateCount: candidateCount,
	}
}
