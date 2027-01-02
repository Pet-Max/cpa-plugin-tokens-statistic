package store

import (
	"math"
	"testing"
	"time"
)

func almostEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func makeThroughputUsage(at time.Time, model, provider, executor string, failed, nonGen bool, counters Counters) Usage {
	return Usage{
		RequestedAt: at.UTC(),
		NonGenerate: nonGen,
		Dimensions: Dimensions{
			Model:        model,
			Provider:     provider,
			ExecutorType: executor,
			Source:       "src-a",
			Failed:       failed,
		},
		Counters: counters,
	}
}

func TestThroughputSlidingWindowsAndPeakAggregation(t *testing.T) {
	st, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	now := time.Now().UTC().Truncate(time.Second)

	// 1) Inside 1m window (-20s): success OpenAI (subset cache: input includes cached).
	if err := st.Record(makeThroughputUsage(
		now.Add(-20*time.Second), "gpt-5", "openai", "openai-compatibility", false, false,
		Counters{Requests: 1, InputTokens: 1000, OutputTokens: 200, CachedTokens: 400, CacheReadTokens: 400, TotalTokens: 1200},
	)); err != nil {
		t.Fatal(err)
	}
	// 2) Inside 1m window (-59s): failed request (still counts in RPM & failed_requests).
	if err := st.Record(makeThroughputUsage(
		now.Add(-59*time.Second), "gpt-5", "openai", "openai-compatibility", true, false,
		Counters{Requests: 1, FailedRequests: 1, InputTokens: 300, OutputTokens: 0, TotalTokens: 300},
	)); err != nil {
		t.Fatal(err)
	}
	// 3) Outside 1m, inside 5m (-61s): Claude independent cache accounting.
	// Canonical Total = input(500) + cache_read(300) + cache_creation(200) + output(100) = 1100.
	if err := st.Record(makeThroughputUsage(
		now.Add(-61*time.Second), "claude-sonnet-4", "anthropic", "claude", false, false,
		Counters{Requests: 1, InputTokens: 500, OutputTokens: 100, CacheReadTokens: 300, CacheCreationTokens: 200, TotalTokens: 1100},
	)); err != nil {
		t.Fatal(err)
	}
	// 4) Inside 5m boundary (-299s).
	if err := st.Record(makeThroughputUsage(
		now.Add(-299*time.Second), "gemini-2.5-pro", "google", "gemini", false, false,
		Counters{Requests: 1, InputTokens: 800, OutputTokens: 200, CachedTokens: 200, TotalTokens: 1000},
	)); err != nil {
		t.Fatal(err)
	}
	// 5) Outside 5m (-301s) and inside 24h peak minute (-3h): two different models in the SAME minute
	// must be summed together before taking 24h peak.
	peakMinute := now.Truncate(time.Minute).Add(-3 * time.Hour)
	for i := 0; i < 3; i++ {
		if err := st.Record(makeThroughputUsage(
			peakMinute.Add(time.Duration(i)*time.Second), "gpt-5", "openai", "openai-compatibility", false, false,
			Counters{Requests: 1, InputTokens: 10000, OutputTokens: 2000, TotalTokens: 12000},
		)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := st.Record(makeThroughputUsage(
			peakMinute.Add(time.Duration(10+i)*time.Second), "claude-sonnet-4", "anthropic", "claude", false, false,
			Counters{Requests: 1, InputTokens: 5000, OutputTokens: 1000, TotalTokens: 6000},
		)); err != nil {
			t.Fatal(err)
		}
	}
	// 6) Non-generate request inside 1m (excluded by default generate scope, included in all/non_generate).
	if err := st.Record(makeThroughputUsage(
		now.Add(-10*time.Second), "gpt-5", "openai", "openai-compatibility", false, true,
		Counters{Requests: 1, InputTokens: 100, OutputTokens: 0, TotalTokens: 100},
	)); err != nil {
		t.Fatal(err)
	}

	resp, err := st.QueryHealthWithOptions(Filter{}, QueryOptions{Scope: ScopeGenerate})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Throughput == nil {
		t.Fatal("expected non-nil Throughput in HealthResponse")
	}
	tp := resp.Throughput
	if len(tp.Minutes60) != throughputSparkMinutes {
		t.Fatalf("len(Minutes60) = %d, want %d", len(tp.Minutes60), throughputSparkMinutes)
	}
	if !tp.Minutes60[throughputSparkMinutes-1].Partial {
		t.Fatal("last Minutes60 bucket must be marked partial")
	}

	// 1m window: req #1 (1200) + req #2 (300, failed) = 2 reqs, 1 failed, 1500 tokens.
	if tp.Window1m.WindowSeconds != 60 || tp.Window1m.Requests != 2 || tp.Window1m.FailedRequests != 1 || tp.Window1m.TotalTokens != 1500 {
		t.Fatalf("unexpected Window1m: %+v", tp.Window1m)
	}
	if !almostEqual(tp.Window1m.RPM, 2.0) || !almostEqual(tp.Window1m.TPM, 1500.0) {
		t.Fatalf("unexpected Window1m rates: rpm=%v tpm=%v", tp.Window1m.RPM, tp.Window1m.TPM)
	}
	if tp.Window1m.CacheRateNumerator != 400 || tp.Window1m.CacheRateDenominator != 1300 {
		t.Fatalf("unexpected Window1m cache rate parts: %d / %d", tp.Window1m.CacheRateNumerator, tp.Window1m.CacheRateDenominator)
	}

	// 5m window: #1 (1200) + #2 (300) + #3 (1100) + #4 (1000) = 4 reqs, 1 failed, 3600 tokens.
	if tp.Window5m.WindowSeconds != 300 || tp.Window5m.Requests != 4 || tp.Window5m.FailedRequests != 1 || tp.Window5m.TotalTokens != 3600 {
		t.Fatalf("unexpected Window5m: %+v", tp.Window5m)
	}
	if !almostEqual(tp.Window5m.RPM, 4.0/5.0) || !almostEqual(tp.Window5m.TPM, 3600.0/5.0) {
		t.Fatalf("unexpected Window5m rates: rpm=%v tpm=%v", tp.Window5m.RPM, tp.Window5m.TPM)
	}

	// 24h peak: peakMinute has 3 + 2 = 5 reqs, 36000 + 12000 = 48000 tokens.
	if tp.Peak24h.RPM != 5 || tp.Peak24h.TPM != 48000 {
		t.Fatalf("unexpected Peak24h: %+v", tp.Peak24h)
	}
	if tp.Peak24h.RPMTime != peakMinute.Format(time.RFC3339) || tp.Peak24h.TPMTime != peakMinute.Format(time.RFC3339) {
		t.Fatalf("unexpected Peak24h times: rpm=%s tpm=%s want=%s", tp.Peak24h.RPMTime, tp.Peak24h.TPMTime, peakMinute.Format(time.RFC3339))
	}

	// Scope=all must include the non-generate request in 1m window (3 reqs, 1600 tokens).
	allResp, err := st.QueryHealthWithOptions(Filter{}, QueryOptions{Scope: ScopeAll})
	if err != nil {
		t.Fatal(err)
	}
	if allResp.Throughput.Window1m.Requests != 3 || allResp.Throughput.Window1m.TotalTokens != 1600 {
		t.Fatalf("scope=all Window1m = %+v, want 3 reqs / 1600 tokens", allResp.Throughput.Window1m)
	}

	// Filter by model=claude-sonnet-4 must exclude gpt-5 and gemini.
	filteredResp, err := st.QueryHealthWithOptions(Filter{Model: "claude-sonnet-4"}, QueryOptions{Scope: ScopeGenerate})
	if err != nil {
		t.Fatal(err)
	}
	if filteredResp.Throughput.Window1m.Requests != 0 || filteredResp.Throughput.Window5m.Requests != 1 || filteredResp.Throughput.Window5m.TotalTokens != 1100 {
		t.Fatalf("filtered claude throughput = 1m:%+v 5m:%+v", filteredResp.Throughput.Window1m, filteredResp.Throughput.Window5m)
	}
	if filteredResp.Throughput.Peak24h.RPM != 2 || filteredResp.Throughput.Peak24h.TPM != 12000 {
		t.Fatalf("filtered claude Peak24h = %+v, want 2 / 12000", filteredResp.Throughput.Peak24h)
	}
}

// TestThroughputMemoryFastPathParityWithDBScan verifies that the in-memory
// sliding-window fast path matches a direct bbolt requestsBucket scan across
// exact boundary timestamps, failed requests, custom request counts, protocol
// accounting, scopes, and dimension filters.
func TestThroughputMemoryFastPathParityWithDBScan(t *testing.T) {
	cfg := testConfig(t)
	st, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	now := time.Now().UTC().Truncate(time.Second)
	samples := []Usage{
		makeThroughputUsage(now.Add(-5*time.Second), "gpt-5", "openai", "openai-compatibility", false, false,
			Counters{Requests: 1, InputTokens: 2000, OutputTokens: 500, CachedTokens: 800, CacheReadTokens: 800, TotalTokens: 2500}),
		makeThroughputUsage(now.Add(-60*time.Second), "claude-opus-4", "anthropic", "claude", false, false,
			Counters{Requests: 1, InputTokens: 400, OutputTokens: 150, CacheReadTokens: 600, CacheCreationTokens: 100, TotalTokens: 1250}),
		makeThroughputUsage(now.Add(-60*time.Second-time.Millisecond), "gpt-5", "openai", "openai-compatibility", true, false,
			Counters{Requests: 1, FailedRequests: 1, InputTokens: 100, TotalTokens: 100}),
		makeThroughputUsage(now.Add(-300*time.Second), "gemini-2.5-flash", "google", "gemini", false, false,
			Counters{Requests: 1, InputTokens: 900, OutputTokens: 300, CachedTokens: 300, TotalTokens: 1200}),
		makeThroughputUsage(now.Add(-300*time.Second-time.Millisecond), "gpt-5", "openai", "openai-compatibility", false, false,
			Counters{Requests: 1, InputTokens: 9999, OutputTokens: 9999, TotalTokens: 19998}),
		makeThroughputUsage(now.Add(-15*time.Second), "unknown-model", "custom", "unknown-exec", false, false,
			Counters{Requests: 2, FailedRequests: 1, InputTokens: 700, OutputTokens: 200, TotalTokens: 900}),
		makeThroughputUsage(now.Add(-12*time.Second), "zero-req-model", "custom", "unknown-exec", false, false,
			Counters{Requests: 0, InputTokens: 500, TotalTokens: 500}),
		makeThroughputUsage(now.Add(-25*time.Second), "gpt-5", "openai", "openai-compatibility", false, true,
			Counters{Requests: 1, InputTokens: 50, TotalTokens: 50}),
	}
	for _, u := range samples {
		if err := st.Record(u); err != nil {
			t.Fatal(err)
		}
	}
	// Trigger a flush via QueryHealthWithOptions so bbolt requestsBucket is up to date.
	if _, err := st.QueryHealthWithOptions(Filter{}, QueryOptions{Scope: ScopeAll}); err != nil {
		t.Fatal(err)
	}
	// Close and reopen to also exercise startup warm-up parity.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	db, lease, err := openStoreDatabase(cfg.DataPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = db.Close()
		lease.release()
	}()

	actor := &storeActor{
		db:                   db,
		config:               cfg,
		data:                 make(map[aggregateKey]Counters),
		dirty:                make(map[aggregateKey]struct{}),
		dashboardPreferences: defaultDashboardPreferences(),
		apiKeyCiphertexts:    make(map[string]string),
		apiKeyLabels:         make(map[string]string),
	}
	if err := actor.initialize(); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		filter Filter
		scope  string
	}{
		{"all_unfiltered", Filter{}, ScopeAll},
		{"generate_unfiltered", Filter{}, ScopeGenerate},
		{"non_generate", Filter{}, ScopeNonGenerate},
		{"model_gpt5", Filter{Model: "gpt-5"}, ScopeGenerate},
		{"model_claude", Filter{Model: "claude-opus-4"}, ScopeGenerate},
		{"model_custom_multi", Filter{Model: "unknown-model"}, ScopeGenerate},
		{"model_zero_req", Filter{Model: "zero-req-model"}, ScopeGenerate},
		{"source_a", Filter{Source: "src-a"}, ScopeGenerate},
		{"source_miss", Filter{Source: "other"}, ScopeAll},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mem1m, mem5m := actor.computeRollingThroughputFromMemory(tc.filter, now, tc.scope)
			db1m, db5m := actor.scanRollingThroughputFromDB(tc.filter, now, tc.scope)
			if mem1m != db1m {
				t.Fatalf("Window1m mismatch:\n  mem=%+v\n   db=%+v", mem1m, db1m)
			}
			if mem5m != db5m {
				t.Fatalf("Window5m mismatch:\n  mem=%+v\n   db=%+v", mem5m, db5m)
			}
		})
	}
}

func TestThroughputResetAndEmptyStore(t *testing.T) {
	st, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	// Empty store returns 60 zero buckets and zero rates.
	emptyResp, err := st.QueryHealthWithOptions(Filter{}, QueryOptions{Scope: ScopeGenerate})
	if err != nil {
		t.Fatal(err)
	}
	if emptyResp.Throughput == nil || len(emptyResp.Throughput.Minutes60) != 60 {
		t.Fatalf("empty store throughput invalid: %+v", emptyResp.Throughput)
	}
	if emptyResp.Throughput.Window1m.Requests != 0 || emptyResp.Throughput.Peak24h.RPM != 0 {
		t.Fatalf("empty store expected zeroes: %+v", emptyResp.Throughput)
	}

	// Record one request, verify non-zero, then Reset and verify cleared.
	if err := st.Record(makeThroughputUsage(
		time.Now().UTC().Add(-5*time.Second), "gpt-5", "openai", "openai-compatibility", false, false,
		Counters{Requests: 1, InputTokens: 500, OutputTokens: 100, TotalTokens: 600},
	)); err != nil {
		t.Fatal(err)
	}
	beforeReset, err := st.QueryHealthWithOptions(Filter{}, QueryOptions{Scope: ScopeGenerate})
	if err != nil {
		t.Fatal(err)
	}
	if beforeReset.Throughput.Window1m.Requests != 1 || beforeReset.Throughput.Window1m.TotalTokens != 600 {
		t.Fatalf("before reset Window1m = %+v", beforeReset.Throughput.Window1m)
	}

	if err := st.Reset(st.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	afterReset, err := st.QueryHealthWithOptions(Filter{}, QueryOptions{Scope: ScopeGenerate})
	if err != nil {
		t.Fatal(err)
	}
	if afterReset.Throughput.Window1m.Requests != 0 || afterReset.Throughput.Window5m.Requests != 0 || afterReset.Throughput.Peak24h.RPM != 0 {
		t.Fatalf("after reset throughput not cleared: %+v", afterReset.Throughput)
	}
}

func TestThroughputPruneThrottleAndShrink(t *testing.T) {
	now := time.Now().UTC()
	actor := &storeActor{
		recentThroughputSince:    now.Add(-throughputMemoryRetention),
		recentThroughputPrunedAt: now,
	}

	// Burst above throughputPruneBatchSize + throughputShrinkMinCap within the prune interval:
	// writes must append without triggering premature pruning.
	const burstCount = throughputShrinkMinCap + 128
	for i := 0; i < burstCount; i++ {
		actor.appendThroughputSample(makeThroughputUsage(
			now.Add(time.Duration(i)*time.Millisecond), "gpt-5", "openai", "openai-compatibility", false, false,
			Counters{Requests: 1, InputTokens: 100, TotalTokens: 100},
		))
	}
	if len(actor.recentThroughput) != burstCount {
		t.Fatalf("len(recentThroughput) = %d, want %d before throttle interval elapses", len(actor.recentThroughput), burstCount)
	}
	if actor.recentThroughputPrunedAt != now {
		t.Fatalf("recentThroughputPrunedAt advanced unexpectedly during burst throttle: %v != %v", actor.recentThroughputPrunedAt, now)
	}

	// Throttled check well inside interval must remain a no-op.
	actor.maybePruneRecentThroughput(now.Add(throughputPruneInterval / 2))
	if len(actor.recentThroughput) != burstCount {
		t.Fatalf("throttled prune ran early: len = %d", len(actor.recentThroughput))
	}

	// Once samples fall outside retention and the interval elapses, prune drains and shrinks capacity.
	drainAt := now.Add(throughputMemoryRetention + time.Minute)
	actor.maybePruneRecentThroughput(drainAt)
	if len(actor.recentThroughput) != 0 || cap(actor.recentThroughput) != 0 {
		t.Fatalf("expected drained burst buffer to shrink to nil, got len=%d cap=%d", len(actor.recentThroughput), cap(actor.recentThroughput))
	}
	if actor.recentThroughputPrunedAt != drainAt {
		t.Fatalf("recentThroughputPrunedAt = %v, want %v", actor.recentThroughputPrunedAt, drainAt)
	}
	wantSince := drainAt.Add(-throughputMemoryRetention)
	if actor.recentThroughputSince != wantSince {
		t.Fatalf("recentThroughputSince = %v, want %v", actor.recentThroughputSince, wantSince)
	}
}

func TestThroughputCustomRequestCountMatchesAggregates(t *testing.T) {
	st, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	now := time.Now().UTC().Truncate(time.Second)
	if err := st.Record(makeThroughputUsage(
		now.Add(-15*time.Second), "gpt-5", "openai", "openai-compatibility", false, false,
		Counters{Requests: 3, FailedRequests: 1, InputTokens: 600, OutputTokens: 300, TotalTokens: 900},
	)); err != nil {
		t.Fatal(err)
	}
	// Zero-request record on an independent key must be ignored consistently by rolling windows and minute aggregates.
	if err := st.Record(makeThroughputUsage(
		now.Add(-10*time.Second), "zero-req-model", "openai", "openai-compatibility", false, false,
		Counters{Requests: 0, InputTokens: 999, TotalTokens: 999},
	)); err != nil {
		t.Fatal(err)
	}

	resp, err := st.QueryHealthWithOptions(Filter{}, QueryOptions{Scope: ScopeGenerate})
	if err != nil {
		t.Fatal(err)
	}
	tp := resp.Throughput
	if tp.Window1m.Requests != 3 || tp.Window1m.FailedRequests != 1 || tp.Window1m.TotalTokens != 900 {
		t.Fatalf("Window1m did not honor Counters.Requests/FailedRequests: %+v", tp.Window1m)
	}
	if tp.Peak24h.RPM != 3 || tp.Peak24h.TPM != 900 {
		t.Fatalf("Peak24h = %+v, want RPM=3 TPM=900", tp.Peak24h)
	}
}
