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
	path                string
	id                  string
	parentThreadID      string
	parentClaims        []codexParentLink
	forkedFromID        string
	historyStartOrdinal int
	cwd                 string
	model               string
	startedAt           time.Time
	subagent            bool
}

type codexParentLink struct {
	threadID string
	parentID string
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
		return c.parseCodexObservation(sessionsRoot, matched[0].path, false, window, opts.ForRecalculation, "matched_codex_session", 1, nil)
	default:
		descriptors := codexCaptureCandidates(matched, opts.StartedAt)
		if closest, ok := closestCodexHeader(matched, opts.StartedAt); ok {
			return c.parseCodexObservation(sessionsRoot, closest.path, false, window, opts.ForRecalculation, "matched_closest_codex_session", len(matched), descriptors)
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
	return c.parseCodexObservation(sessionsRoot, sessionPath, opts.isResumed(), window, opts.ForRecalculation, reason, 1, nil)
}

func (c *UsageCollector) parseCodexObservation(
	sessionsRoot string,
	path string,
	resumed bool,
	window executionWindow,
	strict bool,
	matchedReason string,
	candidateCount int,
	candidates []taskstate.UsageCaptureCandidate,
) harnessObservation {
	parsed, err := parseCodexSessionFile(path, codexParseState{
		resumed: resumed, window: window, strict: strict,
	}, nil, c.codex.openLog)
	if err != nil {
		return unknownCodexObservation("read_codex_session_failed: "+err.Error(), candidateCount)
	}
	if err := c.rollUpCodexSubagents(sessionsRoot, &parsed, resumed, window, strict); err != nil {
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
	if parsed.timingComplete {
		obs.timing = parsed.timeline.measure()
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
	usage := sumAPITurns(parsed.turns)
	obs.usage = &usage
	obs.apiTurns = parsed.turns
	obs.status = taskstate.UsageCaptureCaptured
	obs.reason = matchedReason
	return obs
}

type parsedCodexSubagent struct {
	header codexSessionHeader
	turns  []apiTurnUsage
}

func (c *UsageCollector) rollUpCodexSubagents(
	sessionsRoot string,
	root *parsedCodexSession,
	resumed bool,
	window executionWindow,
	requireLogs bool,
) error {
	descendants, err := c.codexDescendantSubagents(sessionsRoot, root.header, window, requireLogs)
	if err != nil {
		return err
	}
	threads := map[string]parsedCodexSession{root.header.id: *root}
	parsedSubs := make([]parsedCodexSubagent, 0, len(descendants))
	for _, sub := range descendants {
		parentRecords := threads[sub.parentThreadID].records
		if len(parentRecords) == 0 && sub.forkedFromID != "" {
			parentRecords = threads[sub.forkedFromID].records
		}
		subParsed, err := parseCodexSessionFile(sub.path, codexParseState{
			resumed: resumed, subagent: true, window: window, strict: requireLogs,
		}, parentRecords, c.codex.openLog)
		if err != nil {
			if !requireLogs && errors.Is(err, os.ErrNotExist) {
				root.timingComplete = false
				continue
			}
			return err
		}
		if sub.id != "" {
			if _, exists := threads[sub.id]; !exists {
				threads[sub.id] = subParsed
			}
		}
		root.activeChildren = append(root.activeChildren, subParsed.activeChildren...)
		root.timeline = append(root.timeline, subParsed.timeline...)
		root.timingComplete = root.timingComplete && subParsed.timingComplete
		parsedSubs = append(parsedSubs, parsedCodexSubagent{
			header: sub,
			turns:  subParsed.turns,
		})
	}
	// A referenced child may already have disappeared before discovery.
	// Do not publish a partial timeline, but keep the available usage.
	for _, id := range root.activeChildren {
		if len(threads[id].timeline) == 0 {
			root.timingComplete = false
			break
		}
	}
	sort.Slice(parsedSubs, func(i, j int) bool {
		return codexHeaderLess(parsedSubs[i].header, parsedSubs[j].header)
	})
	for _, sub := range parsedSubs {
		root.turns = append(root.turns, sub.turns...)
	}
	return nil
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
	requireLogs bool,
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
	if requireLogs {
		if err := validateCodexRollouts(headers, visitedIDs); err != nil {
			return nil, err
		}
	}
	return descendants, nil
}

// Check only this root's reachable threads. Other roots can have their own
// duplicate rollouts or missing parents in the same session directories.
func validateCodexRollouts(headers []codexSessionHeader, reachable map[string]bool) error {
	byID := make(map[string]*codexSessionHeader, len(headers))
	for i := range headers {
		header := &headers[i]
		if prior := byID[header.id]; reachable[header.id] && prior != nil && prior.path != header.path {
			return fmt.Errorf("multiple Codex rollouts for thread %q", header.id)
		}
		byID[header.id] = header
	}

	// A disputed link affects both the root that owns the standalone
	// rollout and the root named by the fork or replay.
	for _, header := range headers {
		for _, claim := range header.parentClaims {
			if !reachable[claim.threadID] && !reachable[claim.parentID] {
				continue
			}
			rollout := byID[claim.threadID]
			if rollout == nil {
				return fmt.Errorf("missing Codex subagent rollout for %q", claim.threadID)
			}
			if rollout.parentThreadID != claim.parentID {
				return fmt.Errorf("conflicting Codex parents for thread %q", claim.threadID)
			}
		}
	}
	return nil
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

// A reported zero is a known counter, unlike an omitted or null field.
type codexCounterSet uint8

const (
	codexInput codexCounterSet = 1 << iota
	codexCached
	codexCacheWrite
	codexOutput
	codexReasoning
	codexTotal
	allCodexCounters = codexInput | codexCached | codexCacheWrite | codexOutput | codexReasoning | codexTotal
)

func (c codexCounterSet) any() bool { return c != 0 }

type parsedCodexSession struct {
	header         codexSessionHeader
	observedModel  string
	turns          []apiTurnUsage
	records        []codexRecordSig
	timeline       executionTimeline
	timingComplete bool
	activeChildren []string
}

// codexRecordSig captures the timestamp-independent identity and token payload
// of one Codex rollout record so forked subagent logs can distinguish inherited
// parent history from child-owned turns without retaining raw JSON payloads.
type codexRecordSig struct {
	recordedAt   time.Time
	timing       *codexTimingEvent
	kind         string
	threadID     string
	turnID       string
	traceID      string
	model        string
	turnContexts int
	mixedModels  bool
	invalidUsage bool
	totalFields  codexCounterSet
	total        codexWireUsage
	lastFields   codexCounterSet
	last         codexWireUsage
	payloadHash  [32]byte
	forkProof    bool
}

func (sig codexRecordSig) hasTokenCount() bool {
	if sig.kind != "event_msg:token_count" {
		return false
	}
	if sig.invalidUsage || sig.totalFields.any() || sig.last.hasValues() {
		return true
	}
	// A zero-only report is harmless only if its counters establish zero
	// usage. Pass incomplete reports through for strict validation.
	last := codexLastReport{sig.last, sig.lastFields}
	return sig.lastFields.any() && !last.resolveStandalone()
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
			sig.threadID = codexThreadID(meta)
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
			sig.timing = codexTurnEvidence(sig.turnID)
		}
		return sig
	case "event_msg":
		var event struct {
			Type string          `json:"type"`
			Info json.RawMessage `json:"info"`
		}
		if json.Unmarshal(record.Payload, &event) == nil && event.Type == "token_count" {
			sig.kind = "event_msg:token_count"
			sig.decodeTokenCount(event.Info)
			return sig
		}
		sig.kind = "event_msg:" + strings.TrimSpace(event.Type)
		sig.payloadHash = canonicalJSONHash(record.Payload)
		sig.forkProof = true
	default:
		sig.payloadHash = canonicalJSONHash(record.Payload)
		sig.forkProof = true
	}
	sig.timing = decodeCodexTiming(sig.kind, record.Payload)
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
		return child.threadID != "" && child.threadID == parent.threadID
	case "turn_context":
		return child.turnID == parent.turnID &&
			child.traceID == parent.traceID &&
			child.model == parent.model
	case "event_msg:token_count":
		return child.totalFields.any() == parent.totalFields.any() &&
			child.total == parent.total &&
			child.lastFields.any() == parent.lastFields.any() &&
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
	// Paginated rollouts count the child header at ordinal zero. The
	// inherited prefix can contain rewritten messages that no longer
	// match the parent. A truncated prefix has no child-owned records.
	if ordinal := childHeader.historyStartOrdinal; ordinal >= start {
		return min(ordinal, len(childSigs))
	}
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
		if cSig.forkProof || (cSig.kind == "session_meta" && cSig.threadID != childHeader.id) {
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

// readCodexSessionHeader uses the first session_meta for identity. A fork may
// also replay its ancestors' metadata immediately after its own header.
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
		header.parentClaims = codexParentClaims(scanner, header)
		return header, nil
	}
	if err := scanner.Err(); err != nil {
		return codexSessionHeader{}, err
	}
	return codexSessionHeader{}, errors.New("missing session metadata")
}

// A child can identify its parent through a fork source or copied header
// even when its spawn metadata disagrees. Keep these links as evidence,
// never as independent rollouts or extra edges for ordinary capture.
func codexParentClaims(scanner *bufio.Scanner, child codexSessionHeader) []codexParentLink {
	var claims []codexParentLink
	for child.subagent {
		if child.forkedFromID != "" && child.forkedFromID != child.parentThreadID {
			claims = append(claims, codexParentLink{child.id, child.forkedFromID})
		}
		var record codexLogRecord
		if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &record) != nil || record.Type != "session_meta" {
			break
		}
		parent, ok := decodeCodexSessionMeta("", record)
		if !ok || parent.id == "" {
			break
		}
		if parent.id != child.parentThreadID && parent.id != child.forkedFromID {
			claims = append(claims, codexParentLink{child.id, parent.id})
		}
		if parent.parentThreadID != "" {
			claims = append(claims, codexParentLink{parent.id, parent.parentThreadID})
		}
		child = parent
	}
	return claims
}

type codexParseState struct {
	strict             bool
	resumed            bool
	subagent           bool
	window             executionWindow
	parsed             parsedCodexSession
	currentModel       string
	prevTotalSeen      bool
	prevTotal          codexWireUsage
	missingBaseline    codexCounterSet
	unreliableBaseline bool
	lastOnlyCounts     []codexLastReport
}

// Replays and earlier turns establish the baseline for cumulative deltas.
// A repeat can add detail to the same total, but an advancing snapshot
// cannot borrow missing counters from an earlier total.
func (s *codexParseState) applyBaseline(sig codexRecordSig) {
	if !sig.hasTokenCount() {
		return
	}
	if !s.strict {
		if sig.totalFields.any() {
			s.prevTotalSeen = true
			s.prevTotal = mergeCodexWireMax(s.prevTotal, sig.total)
		}
		return
	}
	if !sig.ensureTotal() {
		// A gap prevents subtraction, but does not erase the counters we
		// must compare if the same cumulative total appears again.
		s.unreliableBaseline = true
		if sig.last.hasValues() {
			s.rememberLastOnly(codexLastReport{sig.last, sig.lastFields})
		}
		return
	}

	// Only a newer snapshot can supersede a dispute. Another repeat of
	// the same total can't tell us which of two conflicting counts to use.
	if s.prevTotalSeen && sig.total.Total <= s.prevTotal.Total {
		common := sig.totalFields &^ s.missingBaseline
		if sig.total.Total < s.prevTotal.Total || !s.prevTotal.agrees(sig.total, common) {
			s.unreliableBaseline = true
			return
		}
		s.missingBaseline &^= sig.totalFields
		s.prevTotal = mergeCodexWireMax(s.prevTotal, sig.total)
		return
	}
	s.unreliableBaseline = false
	s.missingBaseline = allCodexCounters &^ sig.totalFields
	s.prevTotalSeen = true
	s.prevTotal = sig.total
}

// During recalculation, price a cumulative snapshot only after its repeats
// have supplied any missing counters. Keep the model of the first observation
// and leave the original records intact for child replay matching.
func (s *codexParseState) applyRecords(records []codexRecordSig) error {
	var pending codexRecordSig
	var turnContexts int
	var mixedModels bool
	for _, sig := range records {
		if sig.kind == "turn_context" {
			model := firstNonEmptyString(sig.model, s.currentModel)
			if s.strict && codexEventInWindow(sig.recordedAt, s.resumed, s.subagent, s.window) {
				if turnContexts > 0 && s.currentModel != model {
					mixedModels = true
				}
				turnContexts++
			}
			s.currentModel = model
			continue
		}
		if !sig.hasTokenCount() {
			continue
		}
		sig.model = s.currentModel
		sig.turnContexts = turnContexts
		sig.mixedModels = mixedModels
		// A repeat of the baseline or pending snapshot adds no usage.
		// Its model contexts still belong to the next increase.
		previousTotal := max(s.prevTotal.Total, pending.total.Total)
		if err := s.applyTokenCount(&pending, sig); err != nil {
			return err
		}
		if pending.total.Total > previousTotal {
			turnContexts, mixedModels = 0, false
		}
	}
	return s.chargeSnapshot(pending)
}

func (s *codexParseState) applyTokenCount(pending *codexRecordSig, sig codexRecordSig) error {
	if s.strict && s.window.unplacedUsage(sig.recordedAt, s.resumed) {
		return fmt.Errorf("missing or invalid usage timestamp in thread %q", s.parsed.header.id)
	}
	inWindow := codexEventInWindow(sig.recordedAt, s.resumed, s.subagent, s.window)
	if s.strict && inWindow {
		if sig.invalidUsage {
			return fmt.Errorf("invalid token count in thread %q at %s", s.parsed.header.id, sig.recordedAt)
		}
		if sig.totalFields.any() {
			return s.accumulateSnapshot(pending, sig)
		}
	}
	if pending.totalFields.any() {
		if err := s.chargeSnapshot(*pending); err != nil {
			return err
		}
		*pending = codexRecordSig{}
	}
	if !inWindow {
		s.applyBaseline(sig)
		return nil
	}
	return s.addTurn(sig)
}

func (sig *codexRecordSig) ensureTotal() bool {
	if sig.totalFields&codexTotal != 0 {
		return true
	}
	if sig.totalFields&(codexInput|codexOutput) != codexInput|codexOutput {
		return false
	}
	sig.total.Total = sig.total.Input + sig.total.Output
	sig.totalFields |= codexTotal
	return true
}

func (s *codexParseState) accumulateSnapshot(pending *codexRecordSig, sig codexRecordSig) error {
	if !sig.ensureTotal() {
		return fmt.Errorf("incomplete Codex token total at %s", sig.recordedAt)
	}
	if !pending.totalFields.any() || pending.total.Total != sig.total.Total {
		if err := s.chargeSnapshot(*pending); err != nil {
			return err
		}
		*pending = sig
		return nil
	}
	if !pending.total.agrees(sig.total, pending.totalFields&sig.totalFields) ||
		!pending.last.agrees(sig.last, pending.lastFields&sig.lastFields) {
		return fmt.Errorf("conflicting Codex token snapshots at %s", sig.recordedAt)
	}
	pending.total = mergeCodexWireMax(pending.total, sig.total)
	pending.totalFields |= sig.totalFields
	pending.last = mergeCodexWireMax(pending.last, sig.last)
	pending.lastFields |= sig.lastFields
	return nil
}

func (a codexWireUsage) agrees(b codexWireUsage, fields codexCounterSet) bool {
	return (fields&codexInput == 0 || a.Input == b.Input) &&
		(fields&codexCached == 0 || a.Cached == b.Cached) &&
		(fields&codexCacheWrite == 0 || a.CacheWrite == b.CacheWrite) &&
		(fields&codexOutput == 0 || a.Output == b.Output) &&
		(fields&codexReasoning == 0 || a.Reasoning == b.Reasoning) &&
		(fields&codexTotal == 0 || a.Total == b.Total)
}

func (s *codexParseState) chargeSnapshot(sig codexRecordSig) error {
	if !sig.totalFields.any() {
		return nil
	}
	if s.unreliableBaseline || sig.totalFields&s.missingBaseline != 0 {
		return fmt.Errorf("unreliable token baseline in thread %q at %s", s.parsed.header.id, sig.recordedAt)
	}
	if s.prevTotalSeen && sig.total.Total == s.prevTotal.Total {
		if !s.prevTotal.agrees(sig.total, sig.totalFields) {
			return fmt.Errorf("conflicting Codex token baseline at %s", sig.recordedAt)
		}
		return nil
	}
	required := codexInput | codexOutput | sig.lastFields
	if s.prevTotalSeen {
		required |= allCodexCounters &^ s.missingBaseline
	}
	if required&^sig.totalFields != 0 {
		return fmt.Errorf("incomplete Codex token snapshot at %s", sig.recordedAt)
	}
	if sig.total.Input+sig.total.Output != sig.total.Total || mergeCodexWireMax(s.prevTotal, sig.total) != sig.total {
		return fmt.Errorf("conflicting Codex token counts at %s", sig.recordedAt)
	}
	delta := codexWireDelta(s.prevTotal, sig.total)
	last := codexLastReport{sig.last, sig.lastFields}
	if !last.resolve(delta) {
		return fmt.Errorf("conflicting Codex last-turn and cumulative counts at %s", sig.recordedAt)
	}
	s.prevTotalSeen = true
	s.prevTotal = sig.total
	s.missingBaseline = allCodexCounters &^ sig.totalFields

	turn := codexTurnFromWire(sig.model, delta, false)
	if !sig.lastFields.any() {
		// With no last-turn evidence, the entire increment is an aggregate.
		turn.maySpanTurns = true
		turn.turnContexts = sig.turnContexts
		turn.incompleteBreakdown = sig.mixedModels
		return s.appendTurn(turn, sig.recordedAt)
	}
	if last.counts.Total == delta.Total {
		return s.appendTurn(turn, sig.recordedAt)
	}
	// The aggregate is measured even when its per-turn pricing isn't.
	if sig.mixedModels || !last.canSplit(delta) {
		turn.incompleteBreakdown = true
		return s.appendTurn(turn, sig.recordedAt)
	}
	earlier := codexTurnFromWire(sig.model, codexWireDelta(last.counts, delta), false)
	earlier.maySpanTurns = true
	earlier.turnContexts = max(0, sig.turnContexts-1)
	if err := s.appendTurn(earlier, sig.recordedAt); err != nil {
		return err
	}
	return s.appendTurn(codexTurnFromWire(sig.model, last.counts, false), sig.recordedAt)
}

type codexLastReport struct {
	counts codexWireUsage
	fields codexCounterSet
}

// Resolve the last turn within the cumulative increment. Known reads and
// writes need room both in this turn and in the preceding turns. A reported
// total constrains input even when neither input nor output was supplied.
func (last *codexLastReport) resolve(delta codexWireUsage) bool {
	u := &last.counts
	if mergeCodexWireMax(delta, *u) != delta {
		return false
	}
	minInput, maxInput := u.Cached+u.CacheWrite, delta.Input
	if last.fields&codexCached != 0 {
		maxInput -= delta.Cached - u.Cached
	}
	if last.fields&codexCacheWrite != 0 {
		maxInput -= delta.CacheWrite - u.CacheWrite
	}
	if last.fields&codexInput != 0 {
		minInput = max(minInput, u.Input)
		maxInput = min(maxInput, u.Input)
	}
	if last.fields&codexTotal != 0 {
		minOutput, maxOutput := 0, delta.Output
		if last.fields&codexOutput != 0 {
			minOutput, maxOutput = u.Output, u.Output
		}
		minInput = max(minInput, u.Total-maxOutput)
		maxInput = min(maxInput, u.Total-minOutput)
	}
	if minInput > maxInput {
		return false
	}
	if minInput == maxInput {
		u.Input = minInput
		last.fields |= codexInput
		if last.fields&codexTotal != 0 {
			u.Output = u.Total - u.Input
			last.fields |= codexOutput
		} else if last.fields&codexOutput != 0 {
			u.Total = u.Input + u.Output
			last.fields |= codexTotal
		}
	}
	return u.Total != delta.Total || delta.agrees(*u, last.fields)
}

func (last codexLastReport) canSplit(delta codexWireUsage) bool {
	return last.fields&codexTotal != 0 && last.fields&codexInput != 0 &&
		(delta.Cached == 0 || last.fields&codexCached != 0) &&
		(delta.CacheWrite == 0 || last.fields&codexCacheWrite != 0) &&
		(delta.Reasoning == 0 || last.fields&codexReasoning != 0)
}

// Without cumulative progress, a missing counter is not evidence that two
// last-turn notifications describe different turns.
func (s *codexParseState) rememberLastOnly(last codexLastReport) bool {
	for _, prev := range s.lastOnlyCounts {
		if prev.counts.agrees(last.counts, prev.fields&last.fields) {
			return false
		}
	}
	s.lastOnlyCounts = append(s.lastOnlyCounts, last)
	return true
}

// A standalone report has no cumulative increment to constrain it. Only
// derive a missing counter when the other two were explicitly measured.
func (last *codexLastReport) resolveStandalone() bool {
	const required = codexInput | codexOutput | codexTotal
	u := &last.counts
	switch last.fields & required {
	case required:
		return u.Total-u.Input == u.Output
	case codexInput | codexOutput:
		u.Total = u.Input + u.Output
	case codexInput | codexTotal:
		u.Output = u.Total - u.Input
	case codexOutput | codexTotal:
		u.Input = u.Total - u.Output
	default:
		return false
	}
	last.fields |= required
	return u.Total >= 0 && u.Input >= 0 && u.Output >= 0
}

func (s *codexParseState) addTurn(sig codexRecordSig) error {
	if s.strict && !sig.totalFields.any() {
		// A last-only record can repeat the preceding snapshot. Conversely,
		// the next cumulative delta could charge this fallback twice.
		if s.prevTotalSeen {
			return fmt.Errorf("ambiguous last-turn usage after cumulative baseline at %s", sig.recordedAt)
		}
		last := codexLastReport{sig.last, sig.lastFields}
		if !last.resolveStandalone() {
			return fmt.Errorf("incomplete or conflicting Codex last-turn counts at %s", sig.recordedAt)
		}
		if !s.rememberLastOnly(last) {
			return fmt.Errorf("ambiguous repeated Codex last-turn usage at %s", sig.recordedAt)
		}
		s.unreliableBaseline = true
		return s.appendTurn(codexTurnFromWire(sig.model, last.counts, false), sig.recordedAt)
	}
	turn, ok := codexTokenTurnFromSig(sig, &s.prevTotalSeen, &s.prevTotal)
	if !ok {
		return nil
	}
	return s.appendTurn(turn, sig.recordedAt)
}

func (s *codexParseState) appendTurn(turn apiTurnUsage, recordedAt time.Time) error {
	// Check the actual turn, not just the cumulative counts: subtraction
	// can expose impossible cache usage that pricing would otherwise cap.
	if s.strict && (turn.cachedInputTokens > turn.inputTokens ||
		turn.cacheWriteInputTokens > turn.inputTokens-turn.cachedInputTokens ||
		turn.totalTokens != turn.inputTokens+turn.outputTokens) {
		return fmt.Errorf("conflicting Codex turn counts at %s", recordedAt)
	}
	turn.fromSubagent = s.subagent
	s.parsed.turns = append(s.parsed.turns, turn)
	if turn.model != "" {
		s.parsed.observedModel = turn.model
	}
	return nil
}

type scannedCodexSession struct {
	header           codexSessionHeader
	headerIdx        int
	headerRecordedAt time.Time
	sigs             []codexRecordSig
}

func readCodexSessionRecords(
	path string,
	strict bool,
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
			pendingBad = fmt.Errorf("decode codex record: %w", err)
			if strict && !truncatedJSONRecord(line) {
				return scannedCodexSession{}, pendingBad
			}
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
	state codexParseState,
	parentSigs []codexRecordSig,
	open func(string) (io.ReadCloser, error),
) (parsedCodexSession, error) {
	scanned, err := readCodexSessionRecords(path, state.strict, open)
	if err != nil {
		return parsedCodexSession{}, err
	}

	replayEnd := scanned.headerIdx + 1
	if state.subagent {
		replayEnd = codexForkedReplayEnd(
			scanned.header,
			scanned.headerRecordedAt,
			scanned.headerIdx,
			scanned.sigs,
			parentSigs,
		)
	}

	state.parsed = parsedCodexSession{header: scanned.header, records: scanned.sigs}
	if err := state.applyRecords(scanned.sigs[:scanned.headerIdx]); err != nil {
		return parsedCodexSession{}, err
	}
	if scanned.header.model != "" {
		state.currentModel = scanned.header.model
	}
	for i := scanned.headerIdx + 1; i < replayEnd; i++ {
		state.applyBaseline(scanned.sigs[i])
	}
	owned := scanned.sigs[replayEnd:]
	if err := state.applyRecords(owned); err != nil {
		return parsedCodexSession{}, err
	}
	state.parsed.collectTiming(replayEnd, state.window)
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
	return window.beforeCutoff(recordedAt)
}

// Codex shares session_id across a root and all its descendants. Only id
// identifies a particular thread for parent links and fork replay matching.
func codexThreadID(meta map[string]any) string {
	return firstString(meta, "id", "session_id")
}

func decodeCodexSessionMeta(path string, record codexLogRecord) (codexSessionHeader, bool) {
	var meta map[string]any
	if err := json.Unmarshal(record.Payload, &meta); err != nil {
		return codexSessionHeader{}, false
	}
	parentThreadID := codexSubagentParentThreadID(meta)
	header := codexSessionHeader{
		path:           path,
		id:             codexThreadID(meta),
		parentThreadID: parentThreadID,
		forkedFromID:   firstString(meta, "forked_from_id"),
		cwd:            firstString(meta, "cwd"),
		model:          firstString(meta, "model", "model_slug"),
		subagent:       isCodexSubagentMeta(meta) || parentThreadID != "",
	}
	if header.subagent && header.parentThreadID == "" {
		header.parentThreadID = firstString(meta, "parent_thread_id")
	}
	if ordinal, ok := meta["subagent_history_start_ordinal"].(float64); ok && ordinal == float64(int(ordinal)) {
		header.historyStartOrdinal = int(ordinal)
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
	prevSeen *bool,
	prev *codexWireUsage,
) (apiTurnUsage, bool) {
	if sig.totalFields.any() {
		delta := sig.total
		if *prevSeen {
			delta = codexWireDelta(*prev, sig.total)
			*prev = mergeCodexWireMax(*prev, sig.total)
			if !delta.hasValues() {
				return apiTurnUsage{}, false
			}
		} else {
			*prevSeen = true
			*prev = sig.total
		}
		return codexTurnFromWire(sig.model, delta, sig.total.Total == 0), true
	}

	if !sig.lastFields.any() || !sig.last.hasValues() {
		return apiTurnUsage{}, false
	}
	return codexTurnFromWire(sig.model, sig.last, true), true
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

func (sig *codexRecordSig) decodeTokenCount(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var info struct {
		Total json.RawMessage `json:"total_token_usage"`
		Last  json.RawMessage `json:"last_token_usage"`
	}
	if json.Unmarshal(raw, &info) != nil {
		sig.invalidUsage = true
		return
	}
	sig.total, sig.totalFields = sig.decodeUsage(info.Total)
	sig.last, sig.lastFields = sig.decodeUsage(info.Last)
	sig.forkProof = sig.totalFields.any() && sig.lastFields.any() && sig.total != sig.last
}

// Remember malformed counts separately from absent snapshots so a fallback
// to the other snapshot cannot hide a decode failure during recalculation.
func (sig *codexRecordSig) decodeUsage(raw json.RawMessage) (codexWireUsage, codexCounterSet) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" || string(trimmed) == "{}" {
		return codexWireUsage{}, 0
	}
	var fields map[string]json.RawMessage
	var usage codexWireUsage
	if json.Unmarshal(trimmed, &fields) != nil || json.Unmarshal(trimmed, &usage) != nil {
		sig.invalidUsage = true
		return codexWireUsage{}, 0
	}
	if usage.Input < 0 || usage.Cached < 0 || usage.CacheWrite < 0 || usage.Output < 0 || usage.Reasoning < 0 || usage.Total < 0 {
		sig.invalidUsage = true
		return codexWireUsage{}, 0
	}
	var present codexCounterSet
	for _, counter := range []struct {
		key string
		bit codexCounterSet
	}{
		{"input_tokens", codexInput}, {"cached_input_tokens", codexCached},
		{"cache_write_input_tokens", codexCacheWrite}, {"output_tokens", codexOutput},
		{"reasoning_output_tokens", codexReasoning}, {"total_tokens", codexTotal},
	} {
		if val, ok := fields[counter.key]; ok && string(bytes.TrimSpace(val)) != "null" {
			present |= counter.bit
		}
	}
	return usage, present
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
