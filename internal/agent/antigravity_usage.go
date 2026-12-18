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
	rows             []antigravitySummaryRow
	byID             map[string]antigravitySummaryRow
	parentByID       map[string]string
	childrenBy       map[string][]string
	conflictByParent map[string]string
	found            bool
	err              error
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
		return c.parseAntigravityObservation(root, candidates[0], window, opts.ForRecalculation)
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
	parsed, err := parseAntigravityTranscript(sessionPath, antigravityParseState{
		resumed: resumed, window: window, strict: opts.ForRecalculation,
	}, c.antigravity.openLog)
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

	root := antigravityRootForDirect(sessionPath, opts.Env)
	if mismatchReason := c.validateAntigravitySummaryRow(root, opts.Env, convID, dirs); mismatchReason != "" {
		return directAntigravityFailure(opts, mismatchReason, 1)
	}

	err = c.collectAntigravityUsage(root, convID, &parsed, resumed, window, opts.ForRecalculation)
	if err != nil {
		return directAntigravityFailure(opts, "read_antigravity_session_failed: "+err.Error(), 1)
	}

	reason := "matched_antigravity_session"
	if resumed {
		reason = "matched_resumed_antigravity_session"
	}
	return observationFromAntigravityTranscript(convID, sessionPath, parsed, resumed, reason)
}

func (c *UsageCollector) parseAntigravityObservation(
	root string,
	match antigravitySessionCandidate,
	window executionWindow,
	strict bool,
) harnessObservation {
	parsed, err := parseAntigravityTranscript(match.logPath, antigravityParseState{
		window: window, strict: strict,
	}, c.antigravity.openLog)
	if err != nil {
		return unknownAntigravityObservation("read_antigravity_session_failed: "+err.Error(), 1)
	}
	err = c.collectAntigravityUsage(root, match.id, &parsed, false, window, strict)
	if err != nil {
		return unknownAntigravityObservation("read_antigravity_session_failed: "+err.Error(), 1)
	}
	return observationFromAntigravityTranscript(match.id, match.logPath, parsed, false, "matched_antigravity_session")
}

func observationFromAntigravityTranscript(
	convID string,
	path string,
	parsed parsedAntigravityTranscript,
	resumed bool,
	matchedReason string,
) harnessObservation {
	obs := harnessObservation{
		session: &taskstate.AgentSession{
			ID:      convID,
			LogPath: path,
		},
		model:          parsed.observedModel,
		candidateCount: 1,
		timing:         parsed.timeline.measure(),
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

func (c *UsageCollector) validateAntigravitySummaryRow(root string, env map[string]string, convID string, dirs []string) string {
	if root == "" {
		resolved, err := antigravityRoot(env)
		if err != nil {
			return ""
		}
		root = resolved
	}
	idx := c.antigravity.index(root)
	if idx.err != nil || !idx.found {
		return ""
	}
	if _, isChild := idx.parentByID[convID]; isChild {
		return "antigravity_session_is_subagent"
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

type antigravitySubagentRollup struct {
	convID      string
	firstTurnAt time.Time
	startedAt   time.Time
	turns       []apiTurnUsage
}

func (c *UsageCollector) collectAntigravityUsage(
	root string,
	rootConvID string,
	session *parsedAntigravityTranscript,
	resumed bool,
	window executionWindow,
	requireLogs bool,
) error {
	if root == "" {
		return nil
	}
	descendants, attributed, err := c.antigravity.index(root).descendantIDs(rootConvID, requireLogs)
	if err != nil {
		return err
	}
	var timeline executionTimeline
	// An out-of-window child can contribute nothing. The root must provide
	// a completed turn of its own before any child intervals are added.
	complete := attributed && session.collectTiming(root, rootConvID, window, &timeline) && len(timeline) > 0
	var rollups []antigravitySubagentRollup
	for _, childID := range descendants {
		childPath := antigravityTranscriptPath(root, childID)
		parsed, err := parseAntigravityTranscript(childPath, antigravityParseState{
			resumed: resumed, subagent: true, window: window, strict: requireLogs,
		}, c.antigravity.openLog)
		if err != nil {
			if requireLogs {
				return fmt.Errorf("subagent %q: %w", childID, err)
			}
			if errors.Is(err, os.ErrNotExist) {
				complete = false
				continue
			}
			return err
		}
		if requireLogs && !parsed.hasRecords {
			return fmt.Errorf("no readable transcript records for subagent %q", childID)
		}
		complete = complete && parsed.collectTiming(root, childID, window, &timeline)
		if len(parsed.turns) == 0 {
			continue
		}
		rollups = append(rollups, antigravitySubagentRollup{
			convID:      childID,
			firstTurnAt: parsed.firstTurnAt,
			startedAt:   parsed.header.startedAt,
			turns:       parsed.turns,
		})
	}
	sortAntigravitySubagentRollups(rollups)
	for _, rollup := range rollups {
		session.turns = append(session.turns, rollup.turns...)
	}
	if complete {
		session.timeline = timeline
	}
	return nil
}

// Ordinary capture can price the preferred subtree even when attribution
// is incomplete. Timing and explicit recalculation need unambiguous links.
func (idx antigravitySummaryIndex) descendantIDs(rootID string, requireLogs bool) (ids []string, attributed bool, err error) {
	if idx.err != nil {
		return nil, false, idx.err
	}
	if !idx.found {
		if requireLogs {
			return nil, false, fmt.Errorf("missing %s for subagent attribution", antigravitySummariesDBFile)
		}
		return nil, false, nil
	}
	// A rebuilt index can omit older roots while their transcripts remain.
	_, attributed = idx.byID[rootID]
	if requireLogs && !attributed {
		return nil, false, fmt.Errorf("conversation %q missing from %s", rootID, antigravitySummariesDBFile)
	}
	visited := map[string]bool{rootID: true}
	queue := []string{rootID}
	for len(queue) > 0 {
		parentID := queue[0]
		queue = queue[1:]
		if childID, conflict := idx.conflictByParent[parentID]; conflict {
			if requireLogs {
				return nil, false, fmt.Errorf("conflicting parents for subagent %q", childID)
			}
			attributed = false
		}
		for _, childID := range idx.childrenBy[parentID] {
			if visited[childID] {
				continue
			}
			visited[childID] = true
			ids = append(ids, childID)
			queue = append(queue, childID)
		}
	}
	return ids, attributed, nil
}

func sortAntigravitySubagentRollups(rollups []antigravitySubagentRollup) {
	sort.Slice(rollups, func(i, j int) bool {
		if cmp := compareOptionalTimes(rollups[i].firstTurnAt, rollups[j].firstTurnAt); cmp != 0 {
			return cmp < 0
		}
		if cmp := compareOptionalTimes(rollups[i].startedAt, rollups[j].startedAt); cmp != 0 {
			return cmp < 0
		}
		return rollups[i].convID < rollups[j].convID
	})
}

func compareOptionalTimes(left, right time.Time) int {
	switch {
	case left.IsZero() && right.IsZero():
		return 0
	case left.IsZero():
		return 1
	case right.IsZero():
		return -1
	case left.Before(right):
		return -1
	case left.After(right):
		return 1
	default:
		return 0
	}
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
	_, convID, ok := parseAntigravityLogPath(logPath)
	return convID, ok
}

func antigravityRootFromLogPath(logPath string) (string, bool) {
	root, _, ok := parseAntigravityLogPath(logPath)
	return root, ok
}

func parseAntigravityLogPath(logPath string) (root, convID string, ok bool) {
	cleaned := filepath.Clean(strings.TrimSpace(logPath))
	if filepath.Base(cleaned) != "transcript.jsonl" {
		return "", "", false
	}
	logsDir := filepath.Dir(cleaned)
	if filepath.Base(logsDir) != "logs" {
		return "", "", false
	}
	sysDir := filepath.Dir(logsDir)
	if filepath.Base(sysDir) != ".system_generated" {
		return "", "", false
	}
	convDir := filepath.Dir(sysDir)
	convID = filepath.Base(convDir)
	brainDir := filepath.Dir(convDir)
	if filepath.Base(brainDir) != "brain" {
		return "", "", false
	}
	if !isValidAntigravityConversationID(convID) {
		return "", "", false
	}
	return filepath.Dir(brainDir), convID, true
}

func antigravityRootForDirect(sessionPath string, env map[string]string) string {
	if root, err := antigravityRoot(env); err == nil && isPathWithinDir(root, sessionPath) {
		return root
	}
	if root, ok := antigravityRootFromLogPath(sessionPath); ok {
		return root
	}
	return ""
}

func isValidAntigravityConversationID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, `/\`)
}

func openAntigravityDB(dbPath string) (*sql.DB, error) {
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(dbPath),
		RawQuery: "mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(2000)",
	}).String()
	return sql.Open("sqlite", dsn)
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

	db, err := openAntigravityDB(dbPath)
	if err != nil {
		return antigravitySummaryIndex{err: err}
	}
	defer func() { _ = db.Close() }()

	idx := antigravitySummaryIndex{
		byID:             make(map[string]antigravitySummaryRow),
		parentByID:       make(map[string]string),
		conflictByParent: make(map[string]string),
		found:            true,
	}
	if err := loadAntigravitySummaryRows(db, &idx); err != nil {
		return antigravitySummaryIndex{err: err}
	}
	if err := loadAntigravityConversationParents(db, &idx); err != nil {
		return antigravitySummaryIndex{err: err}
	}
	idx.childrenBy = buildAntigravityChildrenIndex(idx.parentByID)
	return idx
}

func loadAntigravitySummaryRows(db *sql.DB, idx *antigravitySummaryIndex) error {
	rows, err := db.Query(`SELECT conversation_id, COALESCE(workspace_uris, ''), COALESCE(parent_conversation_id, ''), COALESCE(nesting_depth, 0) FROM conversation_summaries`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var rawID, rawURIs, parentID string
		var nestingDepth int
		if err := rows.Scan(&rawID, &rawURIs, &parentID, &nestingDepth); err != nil {
			return err
		}
		id := strings.TrimSpace(rawID)
		if !isValidAntigravityConversationID(id) {
			continue
		}
		trimmedParent := strings.TrimSpace(parentID)
		idx.recordParent(id, trimmedParent)
		row := antigravitySummaryRow{
			conversationID: id,
			workspaceDirs:  parseAntigravityWorkspaceURIs(rawURIs),
			subagent:       trimmedParent != "" || nestingDepth > 0,
		}
		idx.rows = append(idx.rows, row)
		idx.byID[id] = row
	}
	return rows.Err()
}

func loadAntigravityConversationParents(db *sql.DB, idx *antigravitySummaryIndex) error {
	var exists int
	err := db.QueryRow(`SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'conversation_parents' LIMIT 1`).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := db.Query(`SELECT conversation_id, COALESCE(parent_id, '') FROM conversation_parents`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var rawChildID, rawParentID string
		if err := rows.Scan(&rawChildID, &rawParentID); err != nil {
			return err
		}
		idx.recordParent(strings.TrimSpace(rawChildID), strings.TrimSpace(rawParentID))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range idx.rows {
		if _, isChild := idx.parentByID[idx.rows[i].conversationID]; isChild && !idx.rows[i].subagent {
			idx.rows[i].subagent = true
			idx.byID[idx.rows[i].conversationID] = idx.rows[i]
		}
	}
	return nil
}

// Ordinary capture prefers conversation_parents, loaded last. Mark both
// branches so recalculation rejects any root that reaches either parent.
func (idx *antigravitySummaryIndex) recordParent(childID, parentID string) {
	if !isValidAntigravityConversationID(childID) || !isValidAntigravityConversationID(parentID) || childID == parentID {
		return
	}
	if previous := idx.parentByID[childID]; previous != "" && previous != parentID {
		idx.conflictByParent[previous] = childID
		idx.conflictByParent[parentID] = childID
	}
	idx.parentByID[childID] = parentID
}

func buildAntigravityChildrenIndex(parentByID map[string]string) map[string][]string {
	if len(parentByID) == 0 {
		return nil
	}
	childrenBy := make(map[string][]string)
	for childID, parentID := range parentByID {
		childrenBy[parentID] = append(childrenBy[parentID], childID)
	}
	for parentID := range childrenBy {
		sort.Strings(childrenBy[parentID])
	}
	return childrenBy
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
	ToolCalls       json.RawMessage `json:"tool_calls"`
	Model           string          `json:"model"`
	InputTokens     json.RawMessage `json:"input_tokens"`
	CacheReadTokens json.RawMessage `json:"cache_read_tokens"`
	OutputTokens    json.RawMessage `json:"output_tokens"`
}

type parsedAntigravityTranscript struct {
	steps         []antigravityStep
	timeline      executionTimeline
	hasRecords    bool
	header        antigravityTranscriptHeader
	observedModel string
	firstTurnAt   time.Time
	turns         []apiTurnUsage
}

type antigravityParseState struct {
	strict          bool
	resumed         bool
	subagent        bool
	window          executionWindow
	parsed          parsedAntigravityTranscript
	headerSeen      bool
	currentModel    string
	lastWindowModel string
}

func (s *antigravityParseState) apply(record antigravityTranscriptRecord) error {
	step := record.timingStep()
	s.parsed.steps = append(s.parsed.steps, step)
	// A readable child can have all its turns outside this execution window.
	if strings.TrimSpace(record.Type) != "" {
		s.parsed.hasRecords = true
	}
	if !s.headerSeen && (record.StepIndex == nil || *record.StepIndex == 0) && record.Type == "USER_INPUT" {
		header, err := decodeAntigravityTranscriptHeader(record)
		if err != nil {
			if s.subagent {
				return nil
			}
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

	recordedAt := step.created
	if s.strict && s.window.unplacedUsage(recordedAt, s.resumed) {
		for _, raw := range []json.RawMessage{record.InputTokens, record.CacheReadTokens, record.OutputTokens} {
			if count, valid := parseAntigravityTokenCount(raw); !valid || count != 0 {
				return fmt.Errorf("missing or invalid usage timestamp in %s", record.Type)
			}
		}
		return nil
	}
	if !antigravityRecordInWindow(recordedAt, s.resumed, s.window) {
		return nil
	}
	return s.applyTurn(record, recordedAt)
}

func (s *antigravityParseState) applyTurn(record antigravityTranscriptRecord, recordedAt time.Time) error {
	turnModel := firstNonEmptyString(record.Model, s.currentModel)
	if turnModel != "" {
		s.lastWindowModel = turnModel
	}

	input, inputOK := parseAntigravityTokenCount(record.InputTokens)
	cacheRead, cacheOK := parseAntigravityTokenCount(record.CacheReadTokens)
	output, outputOK := parseAntigravityTokenCount(record.OutputTokens)
	if !inputOK || !cacheOK || !outputOK {
		if s.strict {
			return fmt.Errorf("invalid token count in %s at %s", record.Type, recordedAt)
		}
		return nil
	}
	if input == 0 && cacheRead == 0 && output == 0 {
		return nil
	}
	if !recordedAt.IsZero() && (s.parsed.firstTurnAt.IsZero() || recordedAt.Before(s.parsed.firstTurnAt)) {
		s.parsed.firstTurnAt = recordedAt
	}
	s.parsed.turns = append(s.parsed.turns, apiTurnUsage{
		model:             turnModel,
		inputTokens:       input,
		cachedInputTokens: cacheRead,
		outputTokens:      output,
		totalTokens:       input + cacheRead + output,
		additiveInput:     true,
		fromSubagent:      s.subagent,
	})
	if turnModel != "" {
		s.parsed.observedModel = turnModel
	}
	return nil
}

func parseAntigravityTranscript(
	path string,
	state antigravityParseState,
	open func(string) (io.ReadCloser, error),
) (parsedAntigravityTranscript, error) {
	file, err := open(path)
	if err != nil {
		return parsedAntigravityTranscript{}, err
	}
	defer func() { _ = file.Close() }()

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
				// Recalculation needs evidence of an interrupted write: a missing
				// newline alone doesn't make a schema error safe to ignore.
				if bytes.HasSuffix(rawLine, []byte{'\n'}) || (state.strict && !truncatedJSONRecord(line)) {
					return parsedAntigravityTranscript{}, decodeErr
				}
				truncatedErr = decodeErr
				state.parsed.steps = append(state.parsed.steps, antigravityStep{index: -1})
			} else if err := state.apply(record); err != nil {
				return parsedAntigravityTranscript{}, err
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	if !state.subagent && !state.headerSeen {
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

// Omitted or null counters contribute zero; malformed counters are not zero.
func parseAntigravityTokenCount(raw json.RawMessage) (int, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return 0, true
	}
	var number json.Number
	if err := json.Unmarshal(trimmed, &number); err != nil {
		return 0, false
	}
	count, err := strconv.Atoi(number.String())
	return count, err == nil && count >= 0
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
