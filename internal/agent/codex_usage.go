package agent

import (
	"bufio"
	"bytes"
	"crypto/sha256"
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

type codexSessionHeader struct {
	path           string
	id             string
	parentThreadID string
	forkedFromID   string
	cwd            string
	model          string
	startedAt      time.Time
	subagent       bool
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
	return c.headersForDirs(sessionsRoot, codexCandidateDirs(sessionsRoot, startedAt))
}

func (c *codexHeaderCache) headersForSubagents(
	sessionsRoot string,
	rootStartedAt time.Time,
	window executionWindow,
) ([]codexSessionHeader, error) {
	dirs, err := codexSubagentCandidateDirs(sessionsRoot, rootStartedAt, window)
	if err != nil {
		return nil, err
	}
	return c.headersForDirs(sessionsRoot, dirs)
}

func (c *codexHeaderCache) headersForDirs(sessionsRoot string, dirs []string) ([]codexSessionHeader, error) {
	if c.byDir == nil {
		c.byDir = make(map[string]codexDirHeaders)
	}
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
	baseDay := utcDateStart(startedAt)
	for _, offset := range []int{-1, 0, 1} {
		dirs = append(dirs, codexDateDir(sessionsRoot, baseDay.AddDate(0, 0, offset)))
	}
	return dirs
}

// codexSubagentCandidateDirs selects the sessions root plus every existing
// YYYY/MM/DD date directory from the root session's lifetime start through the
// execution window's upper cutoff (or through all existing later date
// directories when the window has no upper cutoff). Keeping intermediate dates
// ensures resumed executions still discover prior subagent ancestors and any
// descendants spawned through them; execution time-window filtering happens on
// turns rather than by pruning ancestor headers.
func codexSubagentCandidateDirs(sessionsRoot string, rootStartedAt time.Time, window executionWindow) ([]string, error) {
	dirs := []string{sessionsRoot}
	var minBase time.Time
	if !rootStartedAt.IsZero() {
		minBase = rootStartedAt
	}
	if !window.start.IsZero() && (minBase.IsZero() || window.start.Before(minBase)) {
		minBase = window.start
	}
	var minDay time.Time
	if !minBase.IsZero() {
		minDay = utcDateStart(minBase.UTC().Add(-24 * time.Hour))
	}
	var maxDay time.Time
	if cutoff := window.upperCutoff(); !cutoff.IsZero() {
		maxDay = utcDateStart(cutoff.UTC().Add(24 * time.Hour))
	}
	dateDirs, err := existingCodexDateDirsInRange(sessionsRoot, minDay, maxDay)
	if err != nil {
		return nil, err
	}
	dirs = append(dirs, dateDirs...)
	return dirs, nil
}

func utcDateStart(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func codexDateDir(sessionsRoot string, day time.Time) string {
	return filepath.Join(
		sessionsRoot,
		fmt.Sprintf("%04d", day.Year()),
		fmt.Sprintf("%02d", int(day.Month())),
		fmt.Sprintf("%02d", day.Day()),
	)
}

func existingCodexDateDirsInRange(sessionsRoot string, minDay, maxDay time.Time) ([]string, error) {
	if !minDay.IsZero() && !maxDay.IsZero() && maxDay.Before(minDay) {
		return nil, nil
	}
	var minKey, maxKey string
	if !minDay.IsZero() {
		minKey = minDay.Format("2006-01-02")
	}
	if !maxDay.IsZero() {
		maxKey = maxDay.Format("2006-01-02")
	}
	years, err := os.ReadDir(sessionsRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var matched []string
	for _, yearEntry := range years {
		if !yearEntry.IsDir() || !isFourDigitYear(yearEntry.Name()) {
			continue
		}
		year := yearEntry.Name()
		if (minKey != "" && year < minKey[:4]) || (maxKey != "" && year > maxKey[:4]) {
			continue
		}
		monthDirs, err := existingCodexMonthDirsInRange(sessionsRoot, year, minKey, maxKey)
		if err != nil {
			return nil, err
		}
		matched = append(matched, monthDirs...)
	}
	return matched, nil
}

func existingCodexMonthDirsInRange(sessionsRoot, year, minKey, maxKey string) ([]string, error) {
	months, err := os.ReadDir(filepath.Join(sessionsRoot, year))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var matched []string
	for _, monthEntry := range months {
		if !monthEntry.IsDir() || !isTwoDigitNumber(monthEntry.Name()) {
			continue
		}
		ym := year + "-" + monthEntry.Name()
		if (minKey != "" && ym < minKey[:7]) || (maxKey != "" && ym > maxKey[:7]) {
			continue
		}
		days, err := os.ReadDir(filepath.Join(sessionsRoot, year, monthEntry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, dayEntry := range days {
			if !dayEntry.IsDir() || !isTwoDigitNumber(dayEntry.Name()) {
				continue
			}
			key := ym + "-" + dayEntry.Name()
			if (minKey == "" || key >= minKey) && (maxKey == "" || key <= maxKey) {
				matched = append(matched, filepath.Join(sessionsRoot, year, monthEntry.Name(), dayEntry.Name()))
			}
		}
	}
	return matched, nil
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

func isTwoDigitNumber(name string) bool {
	return len(name) == 2 && name[0] >= '0' && name[0] <= '9' && name[1] >= '0' && name[1] <= '9'
}

func isPathWithinDir(rootDir, targetPath string) bool {
	cleanRoot := filepath.Clean(strings.TrimSpace(rootDir))
	cleanTarget := filepath.Clean(strings.TrimSpace(targetPath))
	if cleanRoot == "" || cleanTarget == "" {
		return false
	}
	if canonicalRoot, err := filepath.EvalSymlinks(cleanRoot); err == nil {
		cleanRoot = filepath.Clean(canonicalRoot)
	}
	if canonicalTarget, err := filepath.EvalSymlinks(cleanTarget); err == nil {
		cleanTarget = filepath.Clean(canonicalTarget)
	}
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func codexSessionsRootForDirect(sessionPath string, env map[string]string) string {
	if root, err := codexRoot(env); err == nil {
		candidate := filepath.Join(root, "sessions")
		if isPathWithinDir(candidate, sessionPath) {
			return candidate
		}
	}
	dir := filepath.Dir(filepath.Clean(sessionPath))
	dayName := filepath.Base(dir)
	monthDir := filepath.Dir(dir)
	monthName := filepath.Base(monthDir)
	yearDir := filepath.Dir(monthDir)
	yearName := filepath.Base(yearDir)
	if isTwoDigitNumber(dayName) && isTwoDigitNumber(monthName) && isFourDigitYear(yearName) {
		return filepath.Dir(yearDir)
	}
	return dir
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
	sessionsRoot := filepath.Join(root, "sessions")
	headers, err := c.codex.headersFor(sessionsRoot, opts.StartedAt)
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
		return c.parseCodexObservation(sessionsRoot, matched[0].path, false, window, "matched_codex_session", 1, nil)
	default:
		descriptors := codexCaptureCandidates(matched, opts.StartedAt)
		if closest, ok := closestCodexHeader(matched, opts.StartedAt); ok {
			return c.parseCodexObservation(sessionsRoot, closest.path, false, window, "matched_closest_codex_session", len(matched), descriptors)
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
	if header.subagent {
		obs := unknownCodexObservation("codex_session_is_subagent", 1)
		if opts.isResumed() && opts.Launch.SourceSession != nil {
			obs.session = cloneAgentSession(opts.Launch.SourceSession)
		}
		return obs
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
	sessionsRoot := codexSessionsRootForDirect(sessionPath, opts.Env)
	return c.parseCodexObservation(sessionsRoot, sessionPath, opts.isResumed(), window, reason, 1, nil)
}

func (c *UsageCollector) parseCodexObservation(
	sessionsRoot string,
	path string,
	resumed bool,
	window executionWindow,
	matchedReason string,
	candidateCount int,
	candidates []taskstate.UsageCaptureCandidate,
) harnessObservation {
	parsed, err := parseCodexSessionFile(path, resumed, false, window, nil, c.codex.openLog)
	if err != nil {
		return unknownCodexObservation("read_codex_session_failed: "+err.Error(), candidateCount)
	}
	subTurns, err := c.codexSubagentTurns(sessionsRoot, parsed.header, parsed.records, resumed, window)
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
	turns := make([]apiTurnUsage, 0, len(parsed.turns)+len(subTurns))
	turns = append(turns, parsed.turns...)
	turns = append(turns, subTurns...)
	if len(turns) == 0 {
		obs.status = taskstate.UsageCaptureUnknown
		if resumed {
			obs.reason = "resumed_session_has_no_incremental_usage"
		} else {
			obs.reason = "matching_codex_session_has_no_token_count"
		}
		return obs
	}
	usage := sumAPITurns(turns)
	obs.usage = &usage
	obs.apiTurns = turns
	obs.status = taskstate.UsageCaptureCaptured
	obs.reason = matchedReason
	return obs
}

type parsedCodexSubagent struct {
	header codexSessionHeader
	turns  []apiTurnUsage
}

func (c *UsageCollector) codexSubagentTurns(
	sessionsRoot string,
	root codexSessionHeader,
	rootRecords []codexRecordSig,
	resumed bool,
	window executionWindow,
) ([]apiTurnUsage, error) {
	descendants, err := c.codexDescendantSubagents(sessionsRoot, root, window)
	if err != nil || len(descendants) == 0 {
		return nil, err
	}
	recordsByID := map[string][]codexRecordSig{
		root.id: rootRecords,
	}
	parsedSubs := make([]parsedCodexSubagent, 0, len(descendants))
	for _, sub := range descendants {
		parentRecords := recordsByID[sub.parentThreadID]
		if len(parentRecords) == 0 && sub.forkedFromID != "" {
			parentRecords = recordsByID[sub.forkedFromID]
		}
		subParsed, err := parseCodexSessionFile(sub.path, resumed, true, window, parentRecords, c.codex.openLog)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if sub.id != "" {
			if _, exists := recordsByID[sub.id]; !exists {
				recordsByID[sub.id] = subParsed.records
			}
		}
		parsedSubs = append(parsedSubs, parsedCodexSubagent{
			header: sub,
			turns:  subParsed.turns,
		})
	}
	sort.Slice(parsedSubs, func(i, j int) bool {
		return codexHeaderLess(parsedSubs[i].header, parsedSubs[j].header)
	})
	var turns []apiTurnUsage
	for _, sub := range parsedSubs {
		turns = append(turns, sub.turns...)
	}
	return turns, nil
}

func codexHeaderLess(a, b codexSessionHeader) bool {
	if !a.startedAt.Equal(b.startedAt) {
		return a.startedAt.Before(b.startedAt)
	}
	if a.id != b.id {
		return a.id < b.id
	}
	return a.path < b.path
}

// codexDescendantSubagents returns all transitive descendant subagents in BFS
// topological order so each parent is guaranteed to precede its children.
func (c *UsageCollector) codexDescendantSubagents(
	sessionsRoot string,
	root codexSessionHeader,
	window executionWindow,
) ([]codexSessionHeader, error) {
	if strings.TrimSpace(sessionsRoot) == "" || strings.TrimSpace(root.id) == "" {
		return nil, nil
	}
	headers, err := c.codex.headersForSubagents(sessionsRoot, root.startedAt, window)
	if err != nil {
		return nil, err
	}
	childrenByParent := make(map[string][]codexSessionHeader)
	for _, header := range headers {
		if header.subagent && header.parentThreadID != "" {
			childrenByParent[header.parentThreadID] = append(childrenByParent[header.parentThreadID], header)
		}
	}
	if len(childrenByParent) == 0 {
		return nil, nil
	}
	for parentID, children := range childrenByParent {
		sort.Slice(children, func(i, j int) bool {
			return codexHeaderLess(children[i], children[j])
		})
		childrenByParent[parentID] = children
	}

	visitedIDs := map[string]bool{root.id: true}
	visitedPaths := map[string]bool{filepath.Clean(root.path): true}
	queue := []string{root.id}
	var descendants []codexSessionHeader
	for len(queue) > 0 {
		parentID := queue[0]
		queue = queue[1:]
		for _, child := range childrenByParent[parentID] {
			cleanPath := filepath.Clean(child.path)
			if visitedPaths[cleanPath] {
				continue
			}
			visitedPaths[cleanPath] = true
			descendants = append(descendants, child)
			if child.id != "" && !visitedIDs[child.id] {
				visitedIDs[child.id] = true
				queue = append(queue, child.id)
			}
		}
	}
	return descendants, nil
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
	turns         []apiTurnUsage
	records       []codexRecordSig
}

// codexRecordSig captures the timestamp-independent identity and token payload
// of one Codex rollout record so forked subagent logs can distinguish inherited
// parent history from child-owned turns without retaining raw JSON payloads.
type codexRecordSig struct {
	recordedAt  time.Time
	kind        string
	sessionID   string
	turnID      string
	traceID     string
	model       string
	hasTotal    bool
	total       codexWireUsage
	hasLast     bool
	last        codexWireUsage
	payloadHash [32]byte
	forkProof   bool
}

func codexSignatureForRecord(record codexLogRecord) codexRecordSig {
	sig := codexRecordSig{kind: record.Type}
	if parsed, err := time.Parse(time.RFC3339Nano, record.Timestamp); err == nil {
		sig.recordedAt = parsed.UTC()
	}
	switch record.Type {
	case "session_meta":
		var meta map[string]any
		if json.Unmarshal(record.Payload, &meta) == nil {
			sig.sessionID = firstString(meta, "session_id", "id")
		}
	case "turn_context":
		var turn struct {
			TurnID  string `json:"turn_id"`
			TraceID string `json:"trace_id"`
			Model   string `json:"model"`
		}
		if json.Unmarshal(record.Payload, &turn) == nil {
			sig.turnID = strings.TrimSpace(turn.TurnID)
			sig.traceID = strings.TrimSpace(turn.TraceID)
			sig.model = strings.TrimSpace(turn.Model)
			sig.forkProof = sig.turnID != "" || sig.traceID != ""
		}
	case "event_msg":
		var event struct {
			Type string          `json:"type"`
			Info json.RawMessage `json:"info"`
		}
		if json.Unmarshal(record.Payload, &event) == nil && event.Type == "token_count" {
			sig.kind = "event_msg:token_count"
			if len(event.Info) > 0 && string(bytes.TrimSpace(event.Info)) != "null" {
				var info struct {
					Total json.RawMessage `json:"total_token_usage"`
					Last  json.RawMessage `json:"last_token_usage"`
				}
				if json.Unmarshal(event.Info, &info) == nil {
					sig.total, sig.hasTotal = decodeCodexWireUsage(info.Total)
					sig.last, sig.hasLast = decodeCodexWireUsage(info.Last)
					sig.forkProof = sig.hasTotal && sig.hasLast && sig.total != sig.last
				}
			}
			return sig
		}
		sig.kind = "event_msg:" + strings.TrimSpace(event.Type)
		sig.payloadHash = canonicalJSONHash(record.Payload)
		sig.forkProof = true
	default:
		sig.payloadHash = canonicalJSONHash(record.Payload)
		sig.forkProof = true
	}
	return sig
}

func canonicalJSONHash(raw json.RawMessage) [32]byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return sha256.Sum256(nil)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		return sha256.Sum256(trimmed)
	}
	canonical, err := json.Marshal(decoded)
	if err != nil {
		return sha256.Sum256(trimmed)
	}
	return sha256.Sum256(canonical)
}

func codexRecordSigMatches(child, parent codexRecordSig) bool {
	if child.kind != parent.kind {
		return false
	}
	switch child.kind {
	case "session_meta":
		return child.sessionID != "" && child.sessionID == parent.sessionID
	case "turn_context":
		return child.turnID == parent.turnID &&
			child.traceID == parent.traceID &&
			child.model == parent.model
	case "event_msg:token_count":
		return child.hasTotal == parent.hasTotal &&
			child.total == parent.total &&
			child.hasLast == parent.hasLast &&
			child.last == parent.last
	default:
		return child.payloadHash == parent.payloadHash
	}
}

// codexForkedReplayEnd returns the first index after headerIdx in childSigs
// that belongs to the child itself rather than replayed history copied from its
// parent rollout during InitialHistory::Forked initialization.
func codexForkedReplayEnd(
	childHeader codexSessionHeader,
	childHeaderRecordedAt time.Time,
	headerIdx int,
	childSigs []codexRecordSig,
	parentSigs []codexRecordSig,
) int {
	start := headerIdx + 1
	if len(parentSigs) == 0 || start >= len(childSigs) {
		return start
	}
	forkCutoff := childHeader.startedAt
	if !childHeaderRecordedAt.IsZero() && (forkCutoff.IsZero() || childHeaderRecordedAt.After(forkCutoff)) {
		forkCutoff = childHeaderRecordedAt
	}
	eligibleParent := make([]codexRecordSig, 0, len(parentSigs))
	for _, pSig := range parentSigs {
		if forkCutoff.IsZero() || pSig.recordedAt.IsZero() || !pSig.recordedAt.After(forkCutoff) {
			eligibleParent = append(eligibleParent, pSig)
		}
	}
	if len(eligibleParent) == 0 {
		return start
	}

	pIdx := 0
	matchedEnd := start
	forkConfirmed := childHeader.forkedFromID != ""
	for cIdx := start; cIdx < len(childSigs); cIdx++ {
		cSig := childSigs[cIdx]
		found := -1
		for j := pIdx; j < len(eligibleParent); j++ {
			if codexRecordSigMatches(cSig, eligibleParent[j]) {
				found = j
				break
			}
		}
		if found < 0 {
			break
		}
		if cSig.forkProof || (cSig.kind == "session_meta" && cSig.sessionID != childHeader.id) {
			forkConfirmed = true
		}
		pIdx = found + 1
		matchedEnd = cIdx + 1
	}
	if !forkConfirmed {
		return start
	}
	return matchedEnd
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
	resumed       bool
	subagent      bool
	window        executionWindow
	parsed        parsedCodexSession
	currentModel  string
	prevTotalSeen bool
	prevTotal     codexWireUsage
}

func (s *codexParseState) applyReplayed(sig codexRecordSig) {
	if sig.kind != "event_msg:token_count" || !sig.hasTotal {
		return
	}
	if s.prevTotalSeen {
		s.prevTotal = mergeCodexWireMax(s.prevTotal, sig.total)
		return
	}
	s.prevTotalSeen = true
	s.prevTotal = sig.total
}

func (s *codexParseState) applySig(sig codexRecordSig) {
	switch sig.kind {
	case "turn_context":
		if sig.model != "" {
			s.currentModel = sig.model
		}
	case "event_msg:token_count":
		turn, ok := codexTokenTurnFromSig(sig, s.currentModel, &s.prevTotalSeen, &s.prevTotal)
		if !ok {
			return
		}
		if !codexEventInWindow(sig.recordedAt, s.resumed, s.subagent, s.window) {
			return
		}
		turn.fromSubagent = s.subagent
		s.parsed.turns = append(s.parsed.turns, turn)
		if turn.model != "" {
			s.parsed.observedModel = turn.model
		}
	}
}

type scannedCodexSession struct {
	header           codexSessionHeader
	headerIdx        int
	headerRecordedAt time.Time
	sigs             []codexRecordSig
}

func readCodexSessionRecords(
	path string,
	open func(string) (io.ReadCloser, error),
) (scannedCodexSession, error) {
	file, err := open(path)
	if err != nil {
		return scannedCodexSession{}, err
	}
	defer func() { _ = file.Close() }()

	var (
		out        scannedCodexSession
		headerSeen bool
		pendingBad error
	)

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if pendingBad != nil {
			// A malformed line in the middle of the file (not trailing EOF) is an error.
			return scannedCodexSession{}, pendingBad
		}
		var record codexLogRecord
		if err := json.Unmarshal(line, &record); err != nil {
			// Defer error: if this is the final line (truncated on kill), tolerate it.
			pendingBad = fmt.Errorf("decode codex record: %w", err)
			continue
		}
		sig := codexSignatureForRecord(record)
		if !headerSeen && record.Type == "session_meta" {
			if decoded, ok := decodeCodexSessionMeta(path, record); ok {
				out.header = decoded
				out.headerIdx = len(out.sigs)
				out.headerRecordedAt = sig.recordedAt
				headerSeen = true
			}
		}
		out.sigs = append(out.sigs, sig)
	}
	if err := scanner.Err(); err != nil {
		return scannedCodexSession{}, err
	}
	if !headerSeen {
		return scannedCodexSession{}, errors.New("missing session metadata")
	}
	return out, nil
}

func parseCodexSessionFile(
	path string,
	resumed bool,
	subagent bool,
	window executionWindow,
	parentSigs []codexRecordSig,
	open func(string) (io.ReadCloser, error),
) (parsedCodexSession, error) {
	scanned, err := readCodexSessionRecords(path, open)
	if err != nil {
		return parsedCodexSession{}, err
	}

	replayEnd := scanned.headerIdx + 1
	if subagent && len(parentSigs) > 0 {
		replayEnd = codexForkedReplayEnd(
			scanned.header,
			scanned.headerRecordedAt,
			scanned.headerIdx,
			scanned.sigs,
			parentSigs,
		)
	}

	state := codexParseState{
		resumed:  resumed,
		subagent: subagent,
		window:   window,
		parsed: parsedCodexSession{
			header:  scanned.header,
			records: scanned.sigs,
		},
	}
	for i := 0; i < scanned.headerIdx; i++ {
		state.applySig(scanned.sigs[i])
	}
	if scanned.header.model != "" {
		state.currentModel = scanned.header.model
	}
	for i := scanned.headerIdx + 1; i < replayEnd; i++ {
		state.applyReplayed(scanned.sigs[i])
	}
	for i := replayEnd; i < len(scanned.sigs); i++ {
		state.applySig(scanned.sigs[i])
	}
	if state.parsed.observedModel == "" {
		state.parsed.observedModel = firstNonEmptyString(state.currentModel, state.parsed.header.model)
	}
	return state.parsed, nil
}

func codexEventInWindow(recordedAt time.Time, resumed, subagent bool, window executionWindow) bool {
	if recordedAt.IsZero() {
		// Undated token_count lines (seen in minimal fixtures) apply to fresh
		// executions without a tighter upper cutoff, not shared resumed windows.
		return !resumed && window.upperBound.IsZero()
	}
	if (resumed || subagent) && !window.start.IsZero() && recordedAt.Before(window.start) {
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
	parentThreadID := codexSubagentParentThreadID(meta)
	header := codexSessionHeader{
		path:           path,
		id:             firstString(meta, "session_id", "id"),
		parentThreadID: parentThreadID,
		forkedFromID:   firstString(meta, "forked_from_id"),
		cwd:            firstString(meta, "cwd"),
		model:          firstString(meta, "model", "model_slug"),
		subagent:       isCodexSubagentMeta(meta) || parentThreadID != "",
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
	if header.startedAt.IsZero() || (!header.subagent && strings.TrimSpace(header.cwd) == "") {
		return codexSessionHeader{}, false
	}
	return header, true
}

func codexSubagentParentThreadID(meta map[string]any) string {
	src, ok := meta["source"].(map[string]any)
	if !ok {
		return ""
	}
	sub, ok := src["subagent"].(map[string]any)
	if !ok {
		return ""
	}
	if spawn, ok := sub["thread_spawn"].(map[string]any); ok {
		if id := firstString(spawn, "parent_thread_id"); id != "" {
			return id
		}
	}
	return firstString(sub, "parent_thread_id")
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

func codexTokenTurnFromSig(
	sig codexRecordSig,
	model string,
	prevSeen *bool,
	prev *codexWireUsage,
) (apiTurnUsage, bool) {
	if sig.hasTotal {
		delta := sig.total
		if *prevSeen {
			delta = codexWireDelta(*prev, sig.total)
			*prev = mergeCodexWireMax(*prev, sig.total)
			if !delta.hasValues() {
				return apiTurnUsage{}, false
			}
			return codexTurnFromWire(model, delta, sig.total.Total == 0), true
		}
		*prevSeen = true
		*prev = sig.total
		return codexTurnFromWire(model, delta, sig.total.Total == 0), true
	}

	if !sig.hasLast || !sig.last.hasValues() {
		return apiTurnUsage{}, false
	}
	return codexTurnFromWire(model, sig.last, true), true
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

func codexTurnFromWire(model string, usage codexWireUsage, backfillTotal bool) apiTurnUsage {
	if backfillTotal && usage.Total == 0 && (usage.Input > 0 || usage.Output > 0) {
		usage.Total = usage.Input + usage.Output
	}
	return apiTurnUsage{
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

func sumAPITurns(turns []apiTurnUsage) taskstate.AgentUsage {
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
