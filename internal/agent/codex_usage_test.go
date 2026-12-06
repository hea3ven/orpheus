package agent_test

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCaptureCodexUsageCorrelatesSessionAndTokenCount(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	must.NoError(os.MkdirAll(workdir, 0o755))
	sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
	must.NoError(os.MkdirAll(sessionDir, 0o755))
	sessionPath := filepath.Join(sessionDir, "rollout-2026-07-07T10-00-00-session-1.jsonl")
	writeCodexSessionLog(t, sessionPath, workdir, "session-1")
	appendSessionLog(t, sessionPath, `{"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{}}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{}}}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":null}}}}
{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"cached_input_tokens":0}}}}
`)

	got := agent.CaptureUsage(agent.UsageCaptureOptions{
		Harness:      "codex",
		ExecutionDir: workdir,
		StartedAt:    time.Date(2026, 7, 7, 9, 59, 0, 0, time.UTC),
		Env:          map[string]string{"CODEX_HOME": root},
	})

	require.NotNil(t, got.Session)
	require.NotNil(t, got.Usage)
	is.Equal("session-1", got.Session.ID)
	is.Equal(sessionPath, got.Session.LogPath)
	is.Equal(taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	is.Equal(123, got.Usage.InputTokens)
	is.Equal(45, got.Usage.CachedInputTokens)
	is.Equal(67, got.Usage.OutputTokens)
	is.Equal(8, got.Usage.ReasoningOutputTokens)
	is.Equal(190, got.Usage.TotalTokens)
	must.NotNil(got.UsageCost)
	is.Equal(agent.UsageCostKindEstimatedAPIEquivalent, got.UsageCost.Kind)
	is.Equal(int64(773), got.UsageCost.AmountMicroUSD)
	must.NotNil(got.UsageCost.Pricing)
	is.Equal("gpt-5", got.UsageCost.Pricing.Model)
	is.Equal("standard", got.UsageCost.Pricing.ServiceTier)
	is.Equal("1.25", got.UsageCost.Pricing.InputUSDPerMillionTokens)
	is.Equal("0.125", got.UsageCost.Pricing.CachedUSDPerMillionTokens)
	is.Equal("10", got.UsageCost.Pricing.OutputUSDPerMillionTokens)
	is.NotEmpty(got.UsageCost.Pricing.ReasoningOutputTreatment)
	is.NotEmpty(got.UsageCost.Pricing.Source)
	is.NotEmpty(got.UsageCost.Pricing.SourcePublished)
}

func TestCaptureCodexUsageRequiresConsistentZeroAcrossSnapshots(t *testing.T) {
	workdir := testutil.CanonicalTempDir(t)
	session := writeResumeTestSessionWithoutUsage(t, "codex", workdir, "codex-zero")
	opts := agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir, Env: resumeTestEnvironment("codex", session),
		StartedAt: time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
	}
	appendSessionLog(t, session.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0}}}}
{"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{}}}

`)
	zero := agent.CaptureCodexUsage(opts)
	require.Equal(t, &taskstate.AgentUsage{}, zero.Usage)
	assert.Equal(t, agent.UsageCaptureReasonMeasuredCodexZero, zero.UsageCapture.Reason)

	// Isolate each report so earlier contradictory evidence cannot mask a
	// reader that silently skips this line.
	for _, tc := range []struct {
		name string
		line string
		want *taskstate.AgentUsage
	}{
		{name: "last-call-only report contradicts earlier zero", line: `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":120}}}}`},
		{name: "last call exceeds cumulative zero", line: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0},"last_token_usage":{"total_tokens":120}}}}`},
		{name: "last call does not increase compatible cumulative total", line: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120},"last_token_usage":{"total_tokens":120}}}}`,
			want: &taskstate.AgentUsage{TotalTokens: 120}},
		{name: "negative cache does not erase a positive total", line: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120,"cached_input_tokens":-1}}}}`,
			want: &taskstate.AgentUsage{TotalTokens: 120, CachedInputUnverified: true}},
		{name: "invalid cache type does not erase a positive total", line: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120,"cached_input_tokens":"invalid"}}}}`,
			want: &taskstate.AgentUsage{TotalTokens: 120, CachedInputUnverified: true}},
		{name: "numeric timestamp keeps readable total", line: `{"timestamp":1783418401,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120}}}}`,
			want: &taskstate.AgentUsage{TotalTokens: 120}},
		{name: "truncated record can conceal usage", line: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			malformed := writeResumeTestSessionWithoutUsage(t, "codex", workdir, "codex-malformed")
			appendSessionLog(t, malformed.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0}}}}
`+tc.line)
			malformedOpts := opts
			malformedOpts.Env = resumeTestEnvironment("codex", malformed)

			got := agent.CaptureCodexUsage(malformedOpts)

			assert.Equal(t, &malformed, got.Session)
			assert.Equal(t, tc.want, got.Usage)
			assert.Nil(t, got.UsageCost)
			if tc.want == nil {
				assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
			} else {
				assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
			}
		})
	}

	appendSessionLog(t, session.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"cached_input_tokens":45}}}}
{"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{}}}
`)
	unknown := agent.CaptureCodexUsage(opts)
	assert.Equal(t, &session, unknown.Session)
	assert.Nil(t, unknown.Usage)
	assert.Nil(t, unknown.UsageCost)
	assert.Equal(t, taskstate.UsageCaptureUnknown, unknown.UsageCapture.Status)

	appendSessionLog(t, session.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":50}}}}`+"\n")
	stillPartial := agent.CaptureCodexUsage(opts)
	assert.Nil(t, stillPartial.Usage)
	assert.Equal(t, taskstate.UsageCaptureUnknown, stillPartial.UsageCapture.Status)

	appendSessionLog(t, session.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":50,"cached_input_tokens":45,"output_tokens":10,"total_tokens":60}}}}
`)
	complete := agent.CaptureCodexUsage(opts)
	assert.Equal(t, &taskstate.AgentUsage{InputTokens: 50, CachedInputTokens: 45, OutputTokens: 10, TotalTokens: 60}, complete.Usage)
	assert.Equal(t, taskstate.UsageCaptureCaptured, complete.UsageCapture.Status)

	appendSessionLog(t, session.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"output_tokens":11,"total_tokens":11}}}}`+"\n")
	stale := agent.CaptureCodexUsage(opts)
	assert.Nil(t, stale.Usage, "the last-call output exceeds known cumulative output")
	assert.Nil(t, stale.UsageCost)
	assert.Equal(t, taskstate.UsageCaptureUnknown, stale.UsageCapture.Status)

	appendSessionLog(t, session.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0}}}}
`)
	reset := agent.CaptureCodexUsage(opts)
	assert.Equal(t, &session, reset.Session)
	assert.Nil(t, reset.Usage, "a reset does not erase the earlier measured usage")
	assert.Nil(t, reset.UsageCost)
	assert.Equal(t, taskstate.UsageCaptureUnknown, reset.UsageCapture.Status)
}

func TestCaptureCodexUsageKeepsCumulativeCountWithIncompleteLastCallBreakdown(t *testing.T) {
	workdir := testutil.CanonicalTempDir(t)
	session := writeResumeTestSessionWithoutUsage(t, "codex", workdir, "codex-interrupted")
	appendSessionLog(t, session.LogPath, `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2352992,"cached_input_tokens":2190080,"output_tokens":17323,"reasoning_output_tokens":4776,"total_tokens":2370315},"last_token_usage":{"input_tokens":0,"cached_input_tokens":0,"output_tokens":0,"reasoning_output_tokens":0,"total_tokens":89478}}}}
`)

	got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir, Env: resumeTestEnvironment("codex", session),
		StartedAt: time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
	})

	assert.Equal(t, &session, got.Session)
	assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	assert.Equal(t, &taskstate.AgentUsage{
		InputTokens: 2352992, CachedInputTokens: 2190080, OutputTokens: 17323, ReasoningOutputTokens: 4776, TotalTokens: 2370315,
	}, got.Usage)
}

func TestCaptureUsagePricesVerifiedCodexLaunches(t *testing.T) {
	astraStart := time.Date(2026, 9, 3, 0, 0, 0, 0, time.UTC)
	const short = `{"input_tokens":123,"cached_input_tokens":0,"output_tokens":67,"total_tokens":190}`
	const shortWithoutCache = `{"input_tokens":123,"output_tokens":67,"total_tokens":190}`
	const larger = `{"input_tokens":2000,"output_tokens":67,"total_tokens":2067}`
	const partialInput = `{"input_tokens":2000}`
	const invalidCacheSubset = `{"input_tokens":100,"cached_input_tokens":1024,"output_tokens":10,"total_tokens":110}`
	const measuredShort = `{"input_tokens":100,"output_tokens":10,"total_tokens":110}`
	const invalidPartialCache = `{"input_tokens":100,"cached_input_tokens":1024}`
	const invalidLastCallCache = `{"input_tokens":100,"cached_input_tokens":101,"output_tokens":10,"total_tokens":110}`
	const split = `{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":2050}`
	const noReads = `{"input_tokens":2000,"cached_input_tokens":0,"output_tokens":50,"total_tokens":2050}`
	const splitOmitted = `{"input_tokens":2000,"output_tokens":50,"total_tokens":2050}`
	const splitWithoutOutput = `{"input_tokens":2000,"total_tokens":2050}`
	const splitWithCacheWithoutOutput = `{"input_tokens":2000,"cached_input_tokens":1024,"total_tokens":2050}`
	const callWithAllOutput = `{"input_tokens":1500,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":1550}`
	const splitWithoutInput = `{"output_tokens":50,"total_tokens":2050}`
	const readGrowthWithoutInput = `{"cached_input_tokens":2048,"output_tokens":50,"total_tokens":3074}`
	const mixed = `{"input_tokens":2048,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":2098}`
	const allRead = `{"input_tokens":4096,"cached_input_tokens":4096,"output_tokens":100,"total_tokens":4196}`
	const readStart = `{"input_tokens":2048,"cached_input_tokens":2048,"output_tokens":50,"total_tokens":2098}`
	const shortReadIncrement = `{"input_tokens":2560,"cached_input_tokens":2560,"output_tokens":100,"total_tokens":2660}`
	const subminimumOutsideCall = `{"input_tokens":2048,"cached_input_tokens":2048,"output_tokens":100,"total_tokens":2148}`
	const allReadLastCall = `{"input_tokens":1536,"cached_input_tokens":1536,"output_tokens":50,"total_tokens":1586}`
	const newCachedCall = `{"input_tokens":3000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":3050}`
	legacyFloorDay := time.Date(2026, 7, 11, 0, 0, 0, 0, time.UTC)
	const badCall = `{"input_tokens":999,"output_tokens":0,"total_tokens":10}`
	const shortCachedCall = `{"input_tokens":512,"cached_input_tokens":128,"output_tokens":10,"total_tokens":522}`
	const partialCachedCall = `{"cached_input_tokens":128}`
	const wholeUncachedCall = `{"cached_input_tokens":0,"total_tokens":2050}`
	const smallTotal = `{"total_tokens":522}`
	for _, tc := range []struct {
		name, model, selected, date string
		startedAt                   time.Time
		counts                      []string
		lastCall                    string
		lastCallAt                  int
		wantTokens                  int
		amount                      int64
		wantCacheUnverified         bool
		modelOmitted                bool
		wantUnknownReason           string
	}{
		{name: "Terra uses the reduced rate", model: "gpt-5.6-terra", date: "2026-07-30",
			startedAt: time.Date(2026, 7, 30, 0, 0, 0, 0, time.UTC), counts: []string{short}, wantTokens: 190, amount: 1_050},
		{name: "Astra with absent total", date: "2026-09-03",
			counts: []string{`{"input_tokens":123,"cached_input_tokens":0,"output_tokens":67}`}, wantTokens: 190, amount: 4_580},
		{name: "Astra keeps its total with compatible reasoning detail", date: "2026-09-03",
			counts: []string{short, `{"reasoning_output_tokens":10}`}, wantTokens: 190, amount: 4_580},
		{name: "Astra with contradictory zero", counts: []string{`{"input_tokens":123,"output_tokens":67,"total_tokens":0}`}},
		{name: "Astra reports measured totals when cache exceeds measured input",
			counts: []string{invalidCacheSubset}, wantTokens: 110, wantCacheUnverified: true},
		{name: "Astra cannot price a repeat that omits an earlier impossible cache count",
			counts: []string{invalidCacheSubset, `{"input_tokens":100,"output_tokens":10,"total_tokens":110}`}, wantTokens: 110, wantCacheUnverified: true},
		{name: "Astra retains a measured total when trailing partial cache exceeds input",
			counts: []string{measuredShort, invalidPartialCache}, wantTokens: 110, wantCacheUnverified: true},
		{name: "Astra cannot price a repeat after trailing partial cache exceeds input",
			counts: []string{measuredShort, invalidPartialCache, measuredShort}, wantTokens: 110, wantCacheUnverified: true},
		{name: "Astra retains a measured total when only the last-call cache exceeds input",
			counts: []string{measuredShort}, lastCall: `{"cached_input_tokens":1024}`, wantTokens: 110, wantCacheUnverified: true},
		{name: "Astra cannot price a repeat after a cache-only last-call contradiction",
			counts: []string{measuredShort, measuredShort}, lastCall: `{"cached_input_tokens":1024}`, wantTokens: 110, wantCacheUnverified: true},
		{name: "Astra retains a measured total when a later last-call-only cache exceeds input",
			counts: []string{measuredShort, `{}`}, lastCallAt: 1, lastCall: `{"cached_input_tokens":1024}`, wantTokens: 110, wantCacheUnverified: true},
		{name: "Astra retains a measured total after a negative last-call-only cache count",
			counts: []string{measuredShort, `{}`}, lastCallAt: 1, lastCall: `{"cached_input_tokens":-1}`, wantTokens: 110, wantCacheUnverified: true},
		{name: "Astra cannot price a repeat after malformed last-call-only cache telemetry",
			counts: []string{measuredShort, `{}`, measuredShort}, lastCallAt: 1, lastCall: `{"cached_input_tokens":"invalid"}`, wantTokens: 110, wantCacheUnverified: true},
		{name: "Astra still rejects excessive last-call output with malformed cache",
			counts: []string{measuredShort, `{}`}, lastCallAt: 1, lastCall: `{"output_tokens":11,"cached_input_tokens":-1}`},
		{name: "Astra keeps usage when same-event last-call cache exceeds its own input",
			counts: []string{measuredShort}, lastCall: invalidLastCallCache, wantTokens: 110, wantCacheUnverified: true},
		{name: "Astra keeps usage when trailing last-call cache exceeds its own input",
			counts: []string{measuredShort, `{}`}, lastCallAt: 1, lastCall: invalidLastCallCache, wantTokens: 110, wantCacheUnverified: true},
		{name: "Astra still rejects a trailing last call with inconsistent parents and total",
			counts: []string{measuredShort, `{}`}, lastCallAt: 1, lastCall: `{"input_tokens":100,"cached_input_tokens":101,"output_tokens":10,"total_tokens":109}`},
		{name: "Astra cannot price a repeat after invalid cumulative cache telemetry",
			counts: []string{`{"input_tokens":100,"cached_input_tokens":-1,"output_tokens":10,"total_tokens":110}`, measuredShort}, wantTokens: 110, wantCacheUnverified: true},
		{name: "Astra still rejects last-call measured input exceeding cumulative input",
			counts: []string{measuredShort}, lastCall: `{"input_tokens":1024,"cached_input_tokens":1024}`},
		{name: "Astra still rejects a contradictory total with an impossible cache count",
			counts: []string{`{"input_tokens":100,"cached_input_tokens":1024,"output_tokens":10,"total_tokens":90}`}},
		{name: "Astra with stale short-context total", counts: []string{short, partialInput}},
		{name: "Astra rejects a total below partial evidence", counts: []string{short, partialInput, short}},
		{name: "Astra rejects a total below a known total", counts: []string{short, larger, short}},
		{name: "Astra rejects a cumulative input count smaller than the implied last-call input",
			counts:   []string{`{"input_tokens":100,"cached_input_tokens":0,"output_tokens":3000,"total_tokens":3100}`},
			lastCall: `{"total_tokens":3050,"output_tokens":50}`},
		{name: "Astra rejects a growing total that loses implied input",
			counts: []string{`{"total_tokens":3050,"output_tokens":50}`, `{"input_tokens":100,"cached_input_tokens":0,"output_tokens":3000,"total_tokens":3100}`}},
		{name: "Astra retains a valid last call despite negative cumulative input",
			counts: []string{`{"input_tokens":-1}`, short}, lastCall: larger},
		{name: "Astra retains a valid last call despite invalid cumulative field type",
			counts: []string{`{"input_tokens":"invalid"}`, short}, lastCall: larger},
		{name: "Astra with a new complete total", counts: []string{short, partialInput, larger}, wantTokens: 2_067},
		{name: "GPT-5.5 keeps explicit zero reads across a repeated total", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{noReads, splitOmitted}, wantTokens: 2_050, amount: 11_500},
		{name: "GPT-5.5 keeps measured reads across a repeated total", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{split, splitOmitted}, wantTokens: 2_050, amount: 6_892},
		{name: "GPT-5.5 total-only repeat retains the complete priced breakdown", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{split, `{"total_tokens":2050}`}, wantTokens: 2_050, amount: 6_892},
		{name: "GPT-5.5 trailing last-call-only report can disprove the retained split", model: "gpt-5.5",
			counts: []string{split, `{}`}, lastCallAt: 1, lastCall: `{"cached_input_tokens":0,"total_tokens":2000}`,
			wantTokens: 2_050, wantCacheUnverified: true},
		{name: "GPT-5.5 keeps retained reads when a trailing last-call-only report fits", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{split, `{}`}, lastCallAt: 1, lastCall: `{"cached_input_tokens":974,"total_tokens":2000}`,
			wantTokens: 2_050, amount: 6_892},
		{name: "GPT-5.5 total-only repeat cannot restore impossible cache reads", model: "gpt-5.5",
			counts: []string{split, `{"total_tokens":2050}`}, lastCallAt: 1, lastCall: `{"cached_input_tokens":0,"total_tokens":2000}`,
			wantTokens: 2_050, wantCacheUnverified: true},
		{name: "GPT-5.5 another repeat cannot erase a restored split's contradiction", model: "gpt-5.5",
			counts: []string{split, `{"total_tokens":2050}`, split}, lastCallAt: 1, lastCall: `{"cached_input_tokens":0,"total_tokens":2000}`,
			wantTokens: 2_050, wantCacheUnverified: true},
		{name: "GPT-5.5 total-only repeat retains cache reads when the last call fits", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{split, `{"total_tokens":2050}`}, lastCallAt: 1, lastCall: `{"cached_input_tokens":974,"total_tokens":2000}`,
			wantTokens: 2_050, amount: 6_892},
		{name: "GPT-5.5 repeat without input keeps the verified price", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{split, splitWithoutInput}, wantTokens: 2_050, amount: 6_892},
		{name: "GPT-5.5 repeat without output keeps the verified price", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{split, splitWithoutOutput}, wantTokens: 2_050, amount: 6_892},
		{name: "GPT-5 repeat without output does not undercharge", model: "gpt-5",
			counts: []string{split, splitWithoutOutput}, wantTokens: 2_050, amount: 1_848},
		{name: "GPT-5.5 uses exact cache reads from a last call covering the measured total", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{splitOmitted}, lastCall: `{"cached_input_tokens":1024,"total_tokens":2050}`, wantTokens: 2_050, amount: 6_892},
		{name: "GPT-5.5 retains exact zero reads from a whole last call across a repeat", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{splitOmitted, splitOmitted}, lastCall: `{"cached_input_tokens":0,"total_tokens":2050}`, wantTokens: 2_050, amount: 11_500},
		{name: "GPT-5.5 cannot treat a smaller last call's cache reads as exact", model: "gpt-5.5",
			counts: []string{splitOmitted}, lastCall: `{"cached_input_tokens":1024,"total_tokens":2000}`, wantTokens: 2_050, wantCacheUnverified: true},
		{name: "GPT-5.5 keeps total when whole last call disagrees with cumulative reads", model: "gpt-5.5",
			counts: []string{split}, lastCall: wholeUncachedCall, wantTokens: 2_050, wantCacheUnverified: true},
		{name: "GPT-5.5 repeating the total and allocation does not clear a cache conflict", model: "gpt-5.5",
			counts: []string{split, split}, lastCall: wholeUncachedCall, wantTokens: 2_050, wantCacheUnverified: true},
		{name: "GPT-5.5 trailing cumulative output reset invalidates the snapshot", model: "gpt-5.5",
			counts: []string{split, `{"output_tokens":10}`}},
		{name: "GPT-5.5 trailing cumulative input reset invalidates the snapshot", model: "gpt-5.5",
			counts: []string{split, `{"input_tokens":1000}`}},
		{name: "GPT-5.5 unchanged partial parent and smaller last-call output still fit", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{split, `{"output_tokens":50}`}, lastCallAt: 1, lastCall: `{"output_tokens":10}`, wantTokens: 2050, amount: 6892},
		{name: "GPT-5.5 trailing explicit cumulative cache decrease keeps total but blocks cost", model: "gpt-5.5",
			counts: []string{split, `{"cached_input_tokens":0}`}, wantTokens: 2_050, wantCacheUnverified: true},
		{name: "GPT-5.5 a trailing last-call zero is not a cumulative cache decrease", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{split, `{}`}, lastCallAt: 1, lastCall: `{"cached_input_tokens":0}`, wantTokens: 2_050, amount: 6_892},
		{name: "GPT-5.5 trailing partial cache conflict leaves the retained total unpriced", model: "gpt-5.5",
			counts: []string{split, `{"cached_input_tokens":1024}`}, lastCallAt: 1,
			lastCall: `{"cached_input_tokens":1200}`, wantTokens: 2_050, wantCacheUnverified: true},
		{name: "GPT-5.5 retains usage when outside tokens are output rather than available input", model: "gpt-5.5",
			counts: []string{split}, lastCall: `{"input_tokens":2000,"cached_input_tokens":1000,"output_tokens":10,"total_tokens":2010}`,
			wantTokens: 2_050, wantCacheUnverified: true},
		{name: "GPT-5.5 keeps usage when a new call conflicts with previously measured reads", model: "gpt-5.5", date: "2026-04-24",
			counts:     []string{split, `{"input_tokens":5000,"cached_input_tokens":1024,"output_tokens":100,"total_tokens":5100}`},
			lastCallAt: 1, lastCall: newCachedCall, wantTokens: 5_100, wantCacheUnverified: true},
		{name: "GPT-5.5 prices a new call when earlier reads fit outside it", model: "gpt-5.5", date: "2026-04-24",
			counts:     []string{split, `{"input_tokens":5000,"cached_input_tokens":2048,"output_tokens":100,"total_tokens":5100}`},
			lastCallAt: 1, lastCall: newCachedCall, wantTokens: 5_100, amount: 18_784},
		{name: "GPT-5.5 retains usage when claimed outside reads exceed outside tokens", model: "gpt-5.5",
			counts: []string{split}, lastCall: `{"cached_input_tokens":0,"total_tokens":2000}`, wantTokens: 2_050, wantCacheUnverified: true},
		{name: "GPT-5.5 retains usage when measured last-call reads exceed cumulative reads", model: "gpt-5.5",
			counts: []string{noReads}, lastCall: `{"cached_input_tokens":1024,"total_tokens":2000}`, wantTokens: 2_050, wantCacheUnverified: true},
		{name: "GPT-5.5 accepts reads equal to the tokens outside the last call", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{split}, lastCall: `{"cached_input_tokens":974,"total_tokens":2000}`, wantTokens: 2_050, amount: 6_892},
		{name: "GPT-5.5 still rejects contradictory totals when cache counts also disagree", model: "gpt-5.5",
			counts: []string{split}, lastCall: `{"cached_input_tokens":0,"total_tokens":2051}`},
		{name: "GPT-5.5 last call independently establishes omitted output and cache reads", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{splitWithoutOutput}, lastCall: split, wantTokens: 2_050, amount: 6_892},
		{name: "GPT-5 last call independently establishes omitted output and cache reads", model: "gpt-5",
			counts: []string{splitWithoutOutput}, lastCall: split, wantTokens: 2_050, amount: 1_848},
		{name: "GPT-5 combines cumulative input with all output from a smaller call", model: "gpt-5",
			counts: []string{splitWithCacheWithoutOutput}, lastCall: callWithAllOutput, wantTokens: 2_050, amount: 1_848},
		{name: "GPT-5.5 combines cumulative input with all output from a smaller call", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{splitWithCacheWithoutOutput}, lastCall: callWithAllOutput, wantTokens: 2_050, amount: 6_892},
		{name: "GPT-5.5 combines cumulative output with all input from a smaller call", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{splitWithoutInput}, lastCall: `{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":10,"total_tokens":2010}`, wantTokens: 2_050, amount: 6_892},
		{name: "GPT-5.5 does not fill cumulative output from an insufficient lower bound", model: "gpt-5.5",
			counts: []string{splitWithCacheWithoutOutput}, lastCall: shortCachedCall, wantTokens: 2_050},
		{name: "GPT-5 retains independently proven ordinary input when input is omitted", model: "gpt-5",
			counts: []string{split, readGrowthWithoutInput}, wantTokens: 3_074, amount: 1_976},
		{name: "GPT-5.5 prices the same split proved by disjoint input classes", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{split, readGrowthWithoutInput}, wantTokens: 3_074, amount: 7_404},
		{name: "GPT-5.5 larger total alone does not establish a breakdown", model: "gpt-5.5",
			counts: []string{split, `{"total_tokens":2150}`}, wantTokens: 2_150, wantCacheUnverified: true, wantUnknownReason: agent.UsageCostUnknownBillableUsageMissing},
		{name: "GPT-5.5 does not keep an exact split after input grows", model: "gpt-5.5",
			counts: []string{split, `{"input_tokens":2100,"output_tokens":50,"total_tokens":2150}`}, wantTokens: 2_150, wantCacheUnverified: true},
		{name: "GPT-5.5 with omitted reads", model: "gpt-5.5", counts: []string{larger}, wantTokens: 2_067},
		{name: "conflicting launch model", model: "gpt-5.5", selected: "gpt-5.6-sol",
			startedAt: time.Date(2026, 7, 30, 0, 0, 0, 0, time.UTC), counts: []string{mixed}, wantTokens: 2_098},
		{name: "Astra retains measured usage when a later split erases non-read input", counts: []string{mixed, allRead, allRead}, wantTokens: 4_196, wantCacheUnverified: true},
		{name: "Astra cannot price reads outside a call when remaining input is below the floor",
			counts: []string{subminimumOutsideCall}, lastCall: allReadLastCall, wantTokens: 2_148, wantCacheUnverified: true},
		{name: "Astra applies the outside-call floor to a retained snapshot",
			counts: []string{subminimumOutsideCall, `{}`}, lastCallAt: 1, lastCall: allReadLastCall,
			wantTokens: 2_148, wantCacheUnverified: true},
		{name: "Astra prices outside reads when remaining input reaches the floor", date: "2026-09-03",
			counts: []string{shortReadIncrement}, lastCall: allReadLastCall, wantTokens: 2_660, amount: 7_560},
		{name: "GPT-5.5 does not apply the outside-call floor on an unverified date", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{subminimumOutsideCall}, lastCall: allReadLastCall, wantTokens: 2_148, amount: 4_024},
		{name: "Astra cannot price cache reads in a subminimum input increment",
			counts: []string{readStart, shortReadIncrement}, wantTokens: 2_660, wantCacheUnverified: true},
		{name: "Astra input-only checkpoint disproves a later all-read allocation",
			counts: []string{readStart, `{"input_tokens":2560}`, allRead}, wantTokens: 4_196, wantCacheUnverified: true},
		{name: "Astra output-only checkpoint does not establish a new input interval",
			counts: []string{readStart, `{"output_tokens":75}`, allRead}, wantTokens: 4_196, date: "2026-09-03", amount: 9_096},
		{name: "Astra can price a cacheable all-read increment at the inclusive floor", date: "2026-09-03",
			counts: []string{readStart, `{"input_tokens":3072,"cached_input_tokens":3072,"output_tokens":100,"total_tokens":3172}`}, wantTokens: 3_172, amount: 8_072},
		{name: "GPT-5.5 does not assume a minimum for an increment on an unverified date", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{readStart, shortReadIncrement}, wantTokens: 2_660, amount: 4_280},
		{name: "Astra cannot erase earlier uncacheable input with an all-read total",
			counts: []string{shortWithoutCache, allRead}, wantTokens: 4_196, wantCacheUnverified: true},
		{name: "Astra applies the cache floor when only the launch names the model", modelOmitted: true,
			counts: []string{shortWithoutCache, allRead}, wantTokens: 4_196, wantCacheUnverified: true},
		{name: "Astra can price a consistent all-read split from the selected model alone", modelOmitted: true, date: "2026-09-03",
			counts: []string{allRead}, wantTokens: 4_196, amount: 9_096},
		{name: "GPT-5.5 rejects reads in a subminimum last call on the verified date", model: "gpt-5.5", startedAt: legacyFloorDay,
			counts: []string{mixed}, lastCall: shortCachedCall, wantTokens: 2_098, wantCacheUnverified: true},
		{name: "GPT-5.5 rejects reads when the measured last-call total is below the verified floor", model: "gpt-5.5", startedAt: legacyFloorDay,
			counts: []string{mixed}, lastCall: `{"total_tokens":522,"cached_input_tokens":128}`, wantTokens: 2_098, wantCacheUnverified: true},
		{name: "GPT-5.5 rejects reads in a subminimum cumulative total with no parents", model: "gpt-5.5", startedAt: legacyFloorDay,
			counts: []string{`{"total_tokens":522,"cached_input_tokens":128}`, mixed}, wantTokens: 2_098, wantCacheUnverified: true},
		{name: "GPT-5.5 cumulative upper bound disproves reads in a partial last call", model: "gpt-5.5", startedAt: legacyFloorDay,
			counts: []string{smallTotal, mixed}, lastCall: partialCachedCall, wantTokens: 2_098, wantCacheUnverified: true},
		{name: "GPT-5.5 cumulative total and last-call reasoning jointly disprove reads", model: "gpt-5.5", startedAt: legacyFloorDay,
			counts: []string{`{"total_tokens":1030}`, mixed}, lastCall: `{"reasoning_output_tokens":30,"cached_input_tokens":128}`, wantTokens: 2_098, wantCacheUnverified: true},
		{name: "GPT-5.5 does not apply the cross-counter floor on an unverified date", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{smallTotal, mixed}, lastCall: partialCachedCall, wantTokens: 2_098, amount: 7_132},
		{name: "GPT-5.5 reasoning bounds last-call input below the cache floor", model: "gpt-5.5", startedAt: legacyFloorDay,
			counts: []string{mixed}, lastCall: `{"total_tokens":1030,"reasoning_output_tokens":30,"cached_input_tokens":128}`, wantTokens: 2_098, wantCacheUnverified: true},
		{name: "GPT-5.5 does not treat an unmeasured last-call total as an upper bound", model: "gpt-5.5", startedAt: legacyFloorDay, date: "2026-04-24",
			counts: []string{mixed}, lastCall: `{"cached_input_tokens":128}`, wantTokens: 2_098, amount: 7_132},
		{name: "GPT-5.5 does not assume a last-call floor on an unverified date", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{mixed}, lastCall: shortCachedCall, wantTokens: 2_098, amount: 7_132},
		{name: "GPT-5.5 applies the historical floor on the verified date", model: "gpt-5.5", startedAt: legacyFloorDay,
			counts: []string{shortWithoutCache, allRead}, wantTokens: 4_196, wantCacheUnverified: true},
		{name: "GPT-5.5 cannot price a later mixed split after an impossible cache increment", model: "gpt-5.5", startedAt: legacyFloorDay,
			counts: []string{readStart, shortReadIncrement, `{"input_tokens":3584,"cached_input_tokens":2560,"output_tokens":150,"total_tokens":3734}`}, wantTokens: 3_734, wantCacheUnverified: true},
		{name: "GPT-5.5 does not infer a floor on an unverified date", model: "gpt-5.5", date: "2026-04-24",
			counts: []string{shortWithoutCache, allRead}, wantTokens: 4_196, amount: 5_048},
		{name: "Astra can price independently consistent all-read totals", date: "2026-09-03",
			counts: []string{allRead}, wantTokens: 4_196, amount: 9_096},
		{name: "Astra ignores an unusable last-call bound", date: "2026-09-03",
			counts: []string{short}, lastCall: badCall, wantTokens: 190, amount: 4_580},
		{name: "Astra retains a partial cumulative bound despite an unusable last call",
			counts: []string{partialInput, short}, lastCall: badCall},
		{name: "Astra retains tokens but cannot price unallocated cache reads",
			counts: []string{shortWithoutCache, `{"cached_input_tokens":45}`}, wantTokens: 190, wantCacheUnverified: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testutil.CanonicalTempDir(t)
			workdir := testutil.CanonicalTempDir(t)
			path := filepath.Join(root, "sessions", "session.jsonl")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			model, selected, startedAt := tc.model, tc.selected, tc.startedAt
			if model == "" {
				model = "gpt-6-astra"
			}
			if selected == "" {
				selected = model
			}
			if startedAt.IsZero() {
				startedAt = astraStart
			}
			log := `{"type":"session_meta","payload":{"id":"session","timestamp":` + strconv.Quote(startedAt.Format(time.RFC3339)) +
				`,"cwd":` + strconv.Quote(workdir)
			if tc.modelOmitted {
				model = ""
			} else {
				log += `,"model":` + strconv.Quote(model)
			}
			log += "}}\n"
			for i, count := range tc.counts {
				log += `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":` + count
				if i == tc.lastCallAt && tc.lastCall != "" {
					log += `,"last_token_usage":` + tc.lastCall
				}
				log += "}}}\n"
			}
			require.NoError(t, os.WriteFile(path, []byte(log), 0o644))

			got := agent.CaptureUsage(agent.UsageCaptureOptions{
				Harness: "codex", Command: "codex", Args: []string{"exec", "--model", selected, "Review"},
				ExecutionDir: workdir, StartedAt: startedAt, Env: map[string]string{"CODEX_HOME": root},
			})
			assert.Equal(t, model, got.Model)
			if tc.wantTokens == 0 {
				require.NotNil(t, got.Session)
				assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
				assert.Nil(t, got.Usage, "contradictory or stale counters must not be stored for later pricing")
			} else {
				require.NotNil(t, got.Usage)
				assert.Equal(t, tc.wantTokens, got.Usage.TotalTokens)
				assert.Equal(t, tc.wantCacheUnverified, got.Usage.CachedInputUnverified)
			}
			if tc.wantCacheUnverified {
				assertRecordedCodexCostUnknown(t, taskstate.AgentExecution{
					Harness: "codex", Command: "codex", Args: []string{"exec", "--model", selected, "Review"},
					StartedAt: startedAt, Model: got.Model, Usage: got.Usage, UsageCapture: got.UsageCapture,
				}, tc.wantUnknownReason)
			}
			assertCapturedCodexCost(t, got.UsageCost, tc.amount, tc.date)
		})
	}
}

func TestCaptureUsageRetainsCodexModelConflicts(t *testing.T) {
	for _, tc := range []struct {
		name, sessionModel, records string
		wantConflict                bool
	}{
		{name: "matching turn without session model", records: `{"type":"turn_context","payload":{"model":"gpt-5.5"}}`},
		{name: "contrary turn without session model", records: `{"type":"turn_context","payload":{"model":"gpt-5.6-sol"}}`, wantConflict: true},
		{name: "switch back does not erase the contrary turn", sessionModel: "gpt-5.5", wantConflict: true, records: `{"type":"turn_context","payload":{"model":"gpt-5.6-sol"}}
{"type":"turn_context","payload":{"model":"gpt-5.5"}}`},
		{name: "native reroute", sessionModel: "gpt-5.5", wantConflict: true, records: `{"type":"event_msg","payload":{"type":"model_reroute","from_model":"gpt-5.5","to_model":"gpt-5.6-sol"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, dir := testutil.CanonicalTempDir(t), testutil.CanonicalTempDir(t)
			started := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
			path := filepath.Join(root, "sessions", "session.jsonl")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			log := `{"timestamp":"2026-11-18T10:00:00Z","type":"session_meta","payload":{"id":"session","cwd":` + strconv.Quote(dir) +
				`,"model":` + strconv.Quote(tc.sessionModel) + "}}\n" + tc.records + "\n" +
				`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":2050}}}}` + "\n"
			require.NoError(t, os.WriteFile(path, []byte(log), 0o600))

			args := []string{"--model", "gpt-5.5", "Review"}
			got := agent.CaptureUsage(agent.UsageCaptureOptions{
				Harness: "codex", Command: "codex", Args: args, StartedAt: started,
				ExecutionDir: dir, Env: map[string]string{"CODEX_HOME": root},
			})
			assert.Equal(t, tc.sessionModel, got.Model)
			assert.Equal(t, &taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, OutputTokens: 50, TotalTokens: 2050}, got.Usage)
			assert.Equal(t, tc.wantConflict, got.UsageCapture.ModelConflict)
			if tc.wantConflict {
				assert.Nil(t, got.UsageCost)
				assertRecordedCodexCostUnknown(t, taskstate.AgentExecution{
					Harness: "codex", Command: "codex", Args: args, StartedAt: started,
					Model: got.Model, Usage: got.Usage, UsageCapture: got.UsageCapture,
				}, agent.UsageCostUnknownModelUnverified)
				return
			}
			assertCapturedCodexCost(t, got.UsageCost, 6_892, "2026-04-24")
		})
	}
}

func assertRecordedCodexCostUnknown(t *testing.T, execution taskstate.AgentExecution, wantReason string) {
	t.Helper()
	if wantReason == "" {
		wantReason = agent.UsageCostUnknownPricingContextUnverified
	}
	resolved := agent.ResolveExecutionUsageCost(execution)
	assert.False(t, resolved.Known, "recorded facts alone must not produce an estimate")
	assert.Equal(t, wantReason, resolved.UnknownReason)
}

func assertCapturedCodexCost(t *testing.T, cost *taskstate.AgentUsageCost, amount int64, date string) {
	t.Helper()
	if amount == 0 {
		assert.Nil(t, cost)
		return
	}
	require.NotNil(t, cost)
	require.NotNil(t, cost.Pricing)
	assert.Equal(t, amount, cost.AmountMicroUSD)
	assert.Equal(t, date, cost.Pricing.EffectiveDate)
}

func TestCaptureCodexUsageReportsAmbiguousMatches(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
	must.NoError(os.MkdirAll(sessionDir, 0o755))
	writeCodexSessionLog(t, filepath.Join(sessionDir, "one.jsonl"), workdir, "one")
	writeCodexSessionLog(t, filepath.Join(sessionDir, "two.jsonl"), workdir, "two")

	got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir,
		StartedAt:    time.Date(2026, 7, 7, 9, 59, 0, 0, time.UTC),
		Env:          map[string]string{"CODEX_HOME": root},
	})

	is.Nil(got.Session)
	is.Nil(got.Usage)
	is.Equal(taskstate.UsageCaptureAmbiguous, got.UsageCapture.Status)
	is.Equal("multiple_matching_codex_sessions", got.UsageCapture.Reason)
	is.Equal(2, got.UsageCapture.CandidateCount)
}

func TestCaptureCodexUsageSelectsClearlyClosestSession(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
	must.NoError(os.MkdirAll(sessionDir, 0o755))
	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	closestPath := filepath.Join(sessionDir, "closest.jsonl")
	writeCodexSessionLogAt(t, closestPath, workdir, "closest", startedAt.Add(time.Second))
	writeCodexSessionLogAt(t, filepath.Join(sessionDir, "other.jsonl"), workdir, "other", startedAt.Add(111*time.Second))

	got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir,
		StartedAt:    startedAt,
		Env:          map[string]string{"CODEX_HOME": root},
	})

	must.NotNil(got.Session)
	is.Equal("closest", got.Session.ID)
	is.Equal(taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	is.Equal("matched_closest_codex_session", got.UsageCapture.Reason)
	is.Equal(2, got.UsageCapture.CandidateCount)

	log := `{"timestamp":"2026-07-07T10:00:01Z","type":"session_meta","payload":{"id":"closest","cwd":"` + workdir + `","model":"gpt-5"}}
{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0}}}}
`
	must.NoError(os.WriteFile(closestPath, []byte(log), 0o600))
	zero := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir, StartedAt: startedAt, Env: map[string]string{"CODEX_HOME": root},
	})

	must.NotNil(zero.Session)
	is.Equal("closest", zero.Session.ID)
	is.Equal(&taskstate.AgentUsage{}, zero.Usage)
	is.Equal(taskstate.UsageCaptureCaptured, zero.UsageCapture.Status)
	is.Equal(agent.UsageCaptureReasonMeasuredCodexZero, zero.UsageCapture.Reason)
	is.Equal(2, zero.UsageCapture.CandidateCount)
}

func TestCaptureCodexUsageKeepsUnsafeClosestMatchesAmbiguous(t *testing.T) {
	tests := []struct {
		name    string
		offsets []time.Duration
	}{
		{name: "candidates too close together", offsets: []time.Duration{time.Second, 6 * time.Second}},
		{name: "closest candidate too far from start", offsets: []time.Duration{20 * time.Second, 110 * time.Second}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			is := assert.New(t)
			must := require.New(t)
			root := testutil.CanonicalTempDir(t)
			workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
			sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
			must.NoError(os.MkdirAll(sessionDir, 0o755))
			startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
			for index, offset := range tt.offsets {
				sessionID := strconv.Itoa(index)
				writeCodexSessionLogAt(
					t,
					filepath.Join(sessionDir, sessionID+".jsonl"),
					workdir,
					sessionID,
					startedAt.Add(offset),
				)
			}

			got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
				ExecutionDir: workdir,
				StartedAt:    startedAt,
				Env:          map[string]string{"CODEX_HOME": root},
			})

			is.Nil(got.Session)
			is.Equal(taskstate.UsageCaptureAmbiguous, got.UsageCapture.Status)
			is.Equal(2, got.UsageCapture.CandidateCount)
		})
	}
}

func TestCaptureCodexUsageIgnoresSessionsNearExecutionFinish(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
	must.NoError(os.MkdirAll(sessionDir, 0o755))
	writeCodexSessionLogAt(
		t,
		filepath.Join(sessionDir, "started.jsonl"),
		workdir,
		"started",
		time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
	)
	writeCodexSessionLogAt(
		t,
		filepath.Join(sessionDir, "finish-boundary.jsonl"),
		workdir,
		"finish-boundary",
		time.Date(2026, 7, 7, 10, 58, 30, 0, time.UTC),
	)

	got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir,
		StartedAt:    time.Date(2026, 7, 7, 9, 59, 0, 0, time.UTC),
		Env:          map[string]string{"CODEX_HOME": root},
	})

	require.NotNil(t, got.Session)
	is.Equal(taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	is.Equal("started", got.Session.ID)
}

func TestCaptureCodexUsageRequiresMatchingSessionCWD(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	otherDir := filepath.Join(testutil.CanonicalTempDir(t), "other-worktree")
	sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
	must.NoError(os.MkdirAll(sessionDir, 0o755))
	writeCodexSessionLog(t, filepath.Join(sessionDir, "matching.jsonl"), workdir, "matching")
	writeCodexSessionLog(t, filepath.Join(sessionDir, "other.jsonl"), otherDir, "other")

	got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir,
		StartedAt:    time.Date(2026, 7, 7, 9, 59, 0, 0, time.UTC),
		Env:          map[string]string{"CODEX_HOME": root},
	})

	require.NotNil(t, got.Session)
	is.Equal(taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	is.Equal("matching", got.Session.ID)
}

func writeCodexSessionLog(t *testing.T, path string, cwd string, sessionID string) {
	t.Helper()

	writeCodexSessionLogAt(t, path, cwd, sessionID, time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC))
}

func writeCodexSessionLogAt(t *testing.T, path string, cwd string, sessionID string, startedAt time.Time) {
	t.Helper()

	timestamp := startedAt.UTC().Format(time.RFC3339Nano)
	tokenTimestamp := startedAt.Add(time.Minute).UTC().Format(time.RFC3339Nano)
	content := `{"timestamp":"` + timestamp + `","type":"session_meta","payload":{"session_id":"` + sessionID + `","id":"` + sessionID + `","timestamp":"` + timestamp + `","cwd":"` + cwd + `","model":"gpt-5"}}
{"timestamp":"` + tokenTimestamp + `","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":123,"cached_input_tokens":45,"output_tokens":67,"reasoning_output_tokens":8,"total_tokens":190}}}}
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}
