package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/config"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func testConfig(t *testing.T) config.Config {
	t.Helper()
	return config.Config{
		DataPath:       filepath.Join(t.TempDir(), "usage.db"),
		RetentionDays:  30,
		FlushInterval:  time.Hour,
		FlushBatchSize: 100,
	}
}

func TestStorePersistsAcrossRestartAndReset(t *testing.T) {
	config := testConfig(t)
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	usage := Usage{
		Dimensions:  Dimensions{Provider: "p", Model: "m"},
		RequestedAt: time.Now().UTC(),
		LatencyNS:   uint64(time.Second),
		Counters:    Counters{Requests: 1, InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
	}
	if err := store.Record(usage); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := store.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.TotalTokens != 15 || stats.Summary.Requests != 1 {
		t.Fatalf("persisted stats = %+v", stats.Summary)
	}
	if err := store.Reset(store.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	stats, err = store.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.Requests != 0 || len(stats.Groups) != 0 {
		t.Fatalf("reset did not persist: %+v", stats)
	}
}

func TestExactCustomStatsUseRequestBoundariesAndSourceFilter(t *testing.T) {
	config := testConfig(t)
	config.SyncOnRecord = true
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	start := time.Date(2026, 8, 8, 10, 30, 25, 0, time.UTC)
	end := time.Date(2026, 8, 8, 13, 45, 10, 0, time.UTC)
	for _, usage := range []Usage{
		{Dimensions: Dimensions{Model: "before", Source: "codex"}, RequestedAt: start.Add(-time.Nanosecond), Counters: Counters{Requests: 1, TotalTokens: 1}},
		{Dimensions: Dimensions{Model: "start", Source: "codex"}, RequestedAt: start, Counters: Counters{Requests: 1, TotalTokens: 2}},
		{Dimensions: Dimensions{Model: "inside", Source: "grok"}, RequestedAt: end.Add(-time.Nanosecond), Counters: Counters{Requests: 1, TotalTokens: 4}},
		{Dimensions: Dimensions{Model: "end", Source: "codex"}, RequestedAt: end, Counters: Counters{Requests: 1, TotalTokens: 8}},
	} {
		if err := store.Record(usage); err != nil {
			t.Fatal(err)
		}
	}

	queryRange := Range{Name: "custom", Start: start, End: end}
	stats, err := store.queryStatsBySource(queryRange, "")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.Requests != 2 || stats.Summary.TotalTokens != 6 || len(stats.Series) != 2 {
		t.Fatalf("exact custom stats = %+v", stats)
	}
	filtered, err := store.queryStatsBySource(queryRange, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if filtered.Summary.Requests != 1 || filtered.Summary.TotalTokens != 2 || len(filtered.Sources) != 2 || filtered.Sources[0] != "codex" || filtered.Sources[1] != "grok" {
		t.Fatalf("source-filtered exact stats = %+v", filtered)
	}
}

func TestGroupsPageMergesFailedRecordsAcrossStatusCodes(t *testing.T) {
	config := testConfig(t)
	config.SyncOnRecord = true
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := nowUTC().UTC()
	start := now.Add(-time.Minute).Add(1500 * time.Millisecond)
	end := now.Add(-100 * time.Millisecond)
	base := Dimensions{Provider: "p", Model: "m", Source: "codex"}
	usages := []Usage{
		{Dimensions: base, RequestedAt: start.Add(100 * time.Millisecond), Counters: Counters{Requests: 1, InputTokens: 2, TotalTokens: 2}},
		{Dimensions: base, RequestedAt: start.Add(200 * time.Millisecond), Counters: Counters{Requests: 1, InputTokens: 3, TotalTokens: 3}},
		{Dimensions: func() Dimensions { d := base; d.Failed, d.FailureStatus = true, 500; return d }(), RequestedAt: start.Add(300 * time.Millisecond), Counters: Counters{Requests: 1, FailedRequests: 1}},
		{Dimensions: func() Dimensions { d := base; d.Failed, d.FailureStatus = true, 429; return d }(), RequestedAt: start.Add(400 * time.Millisecond), Counters: Counters{Requests: 1, FailedRequests: 1}},
		{Dimensions: func() Dimensions { d := base; d.Failed = true; return d }(), RequestedAt: start.Add(500 * time.Millisecond), Counters: Counters{Requests: 1, FailedRequests: 1}},
	}
	for _, usage := range usages {
		if err := store.Record(usage); err != nil {
			t.Fatal(err)
		}
	}

	regularRange := Range{Name: "24h", Start: now.Add(-time.Hour)}
	regularGroups, err := store.QueryGroupsByFilter(regularRange, Filter{}, allGroupFields())
	if err != nil {
		t.Fatal(err)
	}
	if regularGroups.Total != 1 || len(regularGroups.Items) != 1 ||
		regularGroups.Items[0].Requests != 5 || regularGroups.Items[0].FailedRequests != 3 ||
		regularGroups.Items[0].Failed || regularGroups.Items[0].FailureStatus != 0 ||
		regularGroups.Items[0].TotalTokens != 5 {
		t.Fatalf("regular groups page = %+v", regularGroups)
	}

	exactRange := Range{Name: "custom", Start: start, End: end}
	exactStats, err := store.QueryStatsByFilter(exactRange, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(exactStats.Groups) != 1 || exactStats.Groups[0].Requests != 5 ||
		exactStats.Groups[0].FailedRequests != 3 || exactStats.Groups[0].Failed ||
		exactStats.Groups[0].FailureStatus != 0 || exactStats.Groups[0].TotalTokens != 5 {
		t.Fatalf("exact stats groups = %+v", exactStats.Groups)
	}
	exactGroups, err := store.QueryGroupsByFilter(exactRange, Filter{}, allGroupFields())
	if err != nil {
		t.Fatal(err)
	}
	if exactGroups.Total != 1 || len(exactGroups.Items) != 1 || exactGroups.Items[0].Requests != 5 ||
		exactGroups.Items[0].FailedRequests != 3 || exactGroups.Items[0].TotalTokens != 5 {
		t.Fatalf("exact groups page = %+v", exactGroups)
	}

	requests, err := store.QueryRequestPageByFilter(exactRange, 0, 100, "", Filter{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if requests.Total != 5 || len(requests.Items) != 5 {
		t.Fatalf("request details total = %d, items = %d", requests.Total, len(requests.Items))
	}
	failedCount, status500Count, status429Count := 0, 0, 0
	results := make(map[string]int)
	for _, item := range requests.Items {
		results[item.Result]++
		if item.Failed {
			failedCount++
			if item.FailureStatus == 500 {
				status500Count++
			}
			if item.FailureStatus == 429 {
				status429Count++
			}
		}
	}
	if failedCount != 3 || status500Count != 1 || status429Count != 1 ||
		results["成功"] != 2 || results["失败 (HTTP 500)"] != 1 ||
		results["失败 (HTTP 429)"] != 1 || results["失败"] != 1 {
		t.Fatalf("request failure details = total %d, 500 %d, 429 %d, results %+v", failedCount, status500Count, status429Count, results)
	}

	failed, err := store.QueryRequestPageByFilter(exactRange, 0, 100, "", Filter{}, "failed")
	if err != nil || failed.Total != 3 || len(failed.Items) != 3 {
		t.Fatalf("failed request filter = %+v, %v", failed, err)
	}
	success, err := store.QueryRequestPageByFilter(exactRange, 0, 100, "", Filter{}, "success")
	if err != nil || success.Total != 2 || len(success.Items) != 2 {
		t.Fatalf("success request filter = %+v, %v", success, err)
	}
}

func TestSourceFilterAppliesToStatsRequestsAndCosts(t *testing.T) {
	config := testConfig(t)
	config.SyncOnRecord = true
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := nowUTC().Add(-time.Minute)
	for _, usage := range []Usage{
		{Dimensions: Dimensions{Model: "alpha", Source: "Codex-user@example.com"}, RequestedAt: now, Counters: Counters{Requests: 1, InputTokens: 2, TotalTokens: 2}},
		{Dimensions: Dimensions{Model: "beta", Source: "Antigravity-user@example.com"}, RequestedAt: now.Add(time.Second), Counters: Counters{Requests: 1, InputTokens: 4, TotalTokens: 4}},
	} {
		if err := store.Record(usage); err != nil {
			t.Fatal(err)
		}
	}
	queryRange := Range{Name: "24h", Start: now.Add(-time.Hour)}
	filter := newUsageFilter("Codex-user@example.com", "")
	stats, err := store.QueryStatsByFilter(queryRange, filter)
	if err != nil || stats.Summary.Requests != 1 || stats.Summary.TotalTokens != 2 || len(stats.Sources) != 2 {
		t.Fatalf("filtered stats = %+v, %v", stats, err)
	}
	page, err := store.QueryRequestPageByFilter(queryRange, 0, 100, "", filter, "")
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].Source != "Codex-user@example.com" {
		t.Fatalf("filtered request page = %+v, %v", page, err)
	}
	costs, err := store.QueryCostsByFilter(queryRange, filter)
	if err != nil || costs.Summary.Requests != 1 {
		t.Fatalf("filtered costs = %+v, %v", costs, err)
	}
}

func TestMinuteAlignedCustomStatsUseAggregatePath(t *testing.T) {
	start := time.Date(2026, 8, 8, 10, 30, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	if requiresExactStats(Range{Name: "custom", Start: start, End: end}) {
		t.Fatal("minute-aligned custom range unexpectedly requires exact stats")
	}
	if !requiresExactStats(Range{Name: "custom", Start: start.Add(time.Second), End: end}) {
		t.Fatal("second-level custom range did not require exact stats")
	}
}
func TestDashboardPreferencesPersistAcrossRestartAndStatsReset(t *testing.T) {
	config := testConfig(t)
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := store.QueryDashboardPreferences()
	if err != nil {
		t.Fatal(err)
	}
	if defaults.RequestPageSize != 100 || defaults.DimensionPageSize != 100 || len(defaults.HiddenRequestColumns) != 0 || len(defaults.HiddenDimensionColumns) != 0 || defaults.TimeRangeMode != "today" || defaults.TokenDisplayMode != "auto" {
		t.Fatalf("default preferences = %+v", defaults)
	}
	want := DashboardPreferences{
		RequestPageSize:        50,
		DimensionPageSize:      200,
		HiddenRequestColumns:   []string{"source", "model", "source"},
		HiddenDimensionColumns: []string{"provider"},
		TimeRangeMode:          "custom",
		TokenDisplayMode:       "B",
		TimeRangeStart:         "2026-07-01",
		TimeRangeEnd:           "2026-08-05",
	}
	saved, err := store.SaveDashboardPreferences(want, store.StoreEpoch())
	if err != nil {
		t.Fatal(err)
	}
	if saved.RequestPageSize != 50 || saved.DimensionPageSize != 200 || len(saved.HiddenRequestColumns) != 2 || saved.HiddenRequestColumns[0] != "model" || saved.HiddenRequestColumns[1] != "source" || saved.TokenDisplayMode != "B" || saved.TimeRangeStart != "2026-07-01" || saved.TimeRangeEnd != "2026-08-05" {
		t.Fatalf("normalized preferences = %+v", saved)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	loaded, err := store.QueryDashboardPreferences()
	if err != nil || loaded.RequestPageSize != 50 || loaded.DimensionPageSize != 200 || len(loaded.HiddenDimensionColumns) != 1 || loaded.HiddenDimensionColumns[0] != "provider" || loaded.TimeRangeMode != "custom" || loaded.TokenDisplayMode != "B" || loaded.TimeRangeStart != "2026-07-01" {
		t.Fatalf("preferences after restart = %+v, %v", loaded, err)
	}
	if err := store.Reset(store.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	loaded, err = store.QueryDashboardPreferences()
	if err != nil || loaded.RequestPageSize != 50 || len(loaded.HiddenRequestColumns) != 2 {
		t.Fatalf("stats reset removed dashboard preferences: %+v, %v", loaded, err)
	}
}

func TestDashboardPreferencesUpgradeLegacyTokenDisplayModeOnLoad(t *testing.T) {
	config := testConfig(t)
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	legacy := defaultDashboardPreferences()
	legacy.TokenDisplayMode = legacyTokenDisplayMode
	if _, err := store.SaveDashboardPreferences(legacy, store.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	loaded, err := store.QueryDashboardPreferences()
	if err != nil || loaded.TokenDisplayMode != "auto" {
		t.Fatalf("legacy token display mode was not upgraded: %+v, %v", loaded, err)
	}

	explicit := defaultDashboardPreferences()
	explicit.TokenDisplayMode = "k"
	if _, err := store.SaveDashboardPreferences(explicit, store.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	loaded, err = store.QueryDashboardPreferences()
	if err != nil || loaded.TokenDisplayMode != "k" {
		t.Fatalf("explicit token display mode was rewritten on load: %+v, %v", loaded, err)
	}
}

func TestDashboardPreferencesValidation(t *testing.T) {
	config := testConfig(t)
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	valid := defaultDashboardPreferences()
	for _, mutate := range []func(*DashboardPreferences){
		func(value *DashboardPreferences) { value.RequestPageSize = 0 },
		func(value *DashboardPreferences) { value.DimensionPageSize = 501 },
		func(value *DashboardPreferences) { value.HiddenRequestColumns = []string{"nonexistent"} },
		func(value *DashboardPreferences) {
			value.HiddenDimensionColumns = append([]string(nil), dimensionColumnKeys...)
		},
		func(value *DashboardPreferences) { value.TimeRangeMode = "yesterday" },
		func(value *DashboardPreferences) { value.TokenDisplayMode = "billion" },
		func(value *DashboardPreferences) { value.TimeRangeMode = "custom"; value.TimeRangeStart = "2026-08-05" },
		func(value *DashboardPreferences) {
			value.TimeRangeMode = "custom"
			value.TimeRangeStart = "2026-08-06"
			value.TimeRangeEnd = "2026-08-05"
		},
	} {
		value := cloneDashboardPreferences(valid)
		mutate(&value)
		if _, err := store.SaveDashboardPreferences(value, store.StoreEpoch()); err == nil || errs.HTTPStatus(err) != 400 {
			t.Fatalf("invalid preferences accepted: %+v, %v", value, err)
		}
	}
}

func TestDashboardPreferencesAcceptRFC3339TimeRangesAndKeepLegacyDates(t *testing.T) {
	base := defaultDashboardPreferences()
	base.TimeRangeMode = "custom"
	legacy := cloneDashboardPreferences(base)
	legacy.TimeRangeStart = "2026-08-08"
	legacy.TimeRangeEnd = "2026-08-08"
	if _, err := NormalizeDashboardPreferences(legacy); err != nil {
		t.Fatalf("legacy date range rejected: %v", err)
	}
	exact := cloneDashboardPreferences(base)
	exact.TimeRangeStart = "2026-08-08T10:30:00+08:00"
	exact.TimeRangeEnd = "2026-08-08T13:45:00+08:00"
	if _, err := NormalizeDashboardPreferences(exact); err != nil {
		t.Fatalf("RFC3339 range rejected: %v", err)
	}
	for _, value := range []DashboardPreferences{
		func() DashboardPreferences {
			item := cloneDashboardPreferences(base)
			item.TimeRangeStart = exact.TimeRangeStart
			item.TimeRangeEnd = "2026-08-08"
			return item
		}(),
		func() DashboardPreferences {
			item := cloneDashboardPreferences(base)
			item.TimeRangeStart = exact.TimeRangeEnd
			item.TimeRangeEnd = exact.TimeRangeStart
			return item
		}(),
		func() DashboardPreferences {
			item := cloneDashboardPreferences(base)
			item.TimeRangeStart = "not-a-time"
			item.TimeRangeEnd = exact.TimeRangeEnd
			return item
		}(),
	} {
		if _, err := NormalizeDashboardPreferences(value); err == nil {
			t.Fatalf("invalid timestamp preferences accepted: %+v", value)
		}
	}
}

func TestModelPricesPersistAcrossRestartAndStatsReset(t *testing.T) {
	config := testConfig(t)
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.SaveModelPrices(map[string]ModelPrice{
		"gpt-test": {Input: 2.5, Output: 10},
		"zero":     {},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 2 || saved["gpt-test"].Output != 10 || saved["zero"].Source != PriceSourceManual {
		t.Fatalf("saved prices = %+v", saved)
	}
	book, err := store.QueryPriceBook()
	if err != nil {
		t.Fatal(err)
	}
	if book.SavedAt == nil {
		t.Fatal("saved_at missing after save")
	}
	savedAt := *book.SavedAt
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	prices, err := store.QueryModelPrices()
	if err != nil || len(prices) != 2 || prices["gpt-test"].Input != 2.5 || prices["zero"].Source != PriceSourceManual {
		t.Fatalf("prices after restart = %+v, %v", prices, err)
	}
	book, err = store.QueryPriceBook()
	if err != nil || book.SavedAt == nil || !book.SavedAt.Equal(savedAt) {
		t.Fatalf("saved_at after restart = %+v, %v", book.SavedAt, err)
	}
	if err := store.Reset(store.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	prices, err = store.QueryModelPrices()
	if err != nil || len(prices) != 2 || prices["gpt-test"].Output != 10 || prices["zero"].Source != PriceSourceManual {
		t.Fatalf("stats reset removed model prices: %+v, %v", prices, err)
	}
	book, err = store.QueryPriceBook()
	if err != nil || book.SavedAt == nil || !book.SavedAt.Equal(savedAt) {
		t.Fatalf("stats reset removed saved_at: %+v, %v", book.SavedAt, err)
	}
}

func TestModelPriceValidation(t *testing.T) {
	config := testConfig(t)
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, prices := range []map[string]ModelPrice{
		{"": {Input: 1}},
		{"bad": {Input: -1}},
		{"bad": {Output: maxTokenPricePerM + 1}},
		{"gpt": {Input: 1}, " gpt ": {Output: 2}},
	} {
		if _, err := store.SaveModelPrices(prices); err == nil || errs.HTTPStatus(err) != 400 {
			t.Fatalf("invalid prices accepted: %+v, %v", prices, err)
		}
	}
}

func TestStoreAggregatesAtMinuteGranularity(t *testing.T) {
	config := testConfig(t)
	config.SyncOnRecord = true
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	base := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Minute)
	for _, requestedAt := range []time.Time{base.Add(10 * time.Second), base.Add(50 * time.Second), base.Add(time.Minute + 5*time.Second)} {
		if err := store.Record(Usage{
			Dimensions:  Dimensions{Model: "minute-model"},
			RequestedAt: requestedAt,
			Counters:    Counters{Requests: 1, TotalTokens: 1},
		}); err != nil {
			t.Fatal(err)
		}
	}

	stats, err := store.Query("24h")
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Series) != 2 || stats.Series[0].Requests != 2 || stats.Series[1].Requests != 1 {
		t.Fatalf("minute series = %+v, want two minute buckets", stats.Series)
	}
	first, err := time.Parse(time.RFC3339, stats.Series[0].Hour)
	if err != nil {
		t.Fatal(err)
	}
	second, err := time.Parse(time.RFC3339, stats.Series[1].Hour)
	if err != nil {
		t.Fatal(err)
	}
	if got := second.Sub(first); got != time.Minute {
		t.Fatalf("minute bucket spacing = %v, want %v", got, time.Minute)
	}
}

func TestStoreSyncOnRecord(t *testing.T) {
	config := testConfig(t)
	config.SyncOnRecord = true
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	usage := Usage{Dimensions: Dimensions{Model: "sync"}, RequestedAt: time.Now().UTC(), Counters: Counters{Requests: 1, TotalTokens: 7}}
	if err := store.Record(usage); err != nil {
		t.Fatal(err)
	}

	replacement, err := Open(config)
	if err != nil {
		t.Fatalf("open replacement store: %v", err)
	}
	defer replacement.Close()
	if _, err := store.Query("retention"); err == nil || err.Error() != "store is closed" {
		t.Fatalf("retired store query error = %v, want store is closed", err)
	}
	stats, err := replacement.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.Requests != 1 || stats.Summary.TotalTokens != 7 {
		t.Fatalf("synchronous record was not preserved across handover: %+v", stats.Summary)
	}
}

func TestStoreReconfigureSamePath(t *testing.T) {
	config := testConfig(t)
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	config.RetentionDays = 7
	config.FlushInterval = 2 * time.Second
	if err := store.Reconfigure(config); err != nil {
		t.Fatal(err)
	}
}

func TestRetentionAdvancesRetainedSinceAndSurvivesRestart(t *testing.T) {
	config := testConfig(t)
	config.RetentionDays = 1
	config.SyncOnRecord = true
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	old := Usage{
		Dimensions:  Dimensions{Model: "expired"},
		RequestedAt: time.Now().UTC().Add(-48 * time.Hour),
		Counters:    Counters{Requests: 1, TotalTokens: 9},
	}
	if err := store.Record(old); err != nil {
		t.Fatal(err)
	}
	stats, err := store.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.Requests != 0 {
		t.Fatalf("expired usage was retained: %+v", stats)
	}
	minimum := time.Now().UTC().Add(-25 * time.Hour)
	if stats.RetainedSince.Before(minimum) {
		t.Fatalf("retained_since did not advance: %v", stats.RetainedSince)
	}
	retainedSince := stats.RetainedSince
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	stats, err = store.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if !stats.RetainedSince.Equal(retainedSince) {
		t.Fatalf("retained_since changed after restart: %v != %v", stats.RetainedSince, retainedSince)
	}
}

func TestStoreConcurrentCloseIsIdempotent(t *testing.T) {
	store, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	const callers = 8
	var wg sync.WaitGroup
	wg.Add(callers)
	errorsFound := make(chan error, callers)
	for range callers {
		go func() {
			defer wg.Done()
			errorsFound <- store.Close()
		}()
	}
	wg.Wait()
	close(errorsFound)
	for err := range errorsFound {
		if err != nil {
			t.Fatalf("close failed: %v", err)
		}
	}
}

func TestStoreDoesNotDropRecordsAfterFlushFailure(t *testing.T) {
	db, err := bolt.Open(filepath.Join(t.TempDir(), "failed-flush.db"), 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	actor := &storeActor{
		db: db,
		config: config.Config{
			RetentionDays:  30,
			FlushInterval:  time.Hour,
			FlushBatchSize: 100,
			SyncOnRecord:   true,
		},
		data:  make(map[aggregateKey]Counters),
		dirty: make(map[aggregateKey]struct{}),
		since: now,
	}
	store := &Store{commands: make(chan any, 8), done: make(chan struct{})}
	go store.run(actor)

	// Closing the database forces every synchronous flush to fail. Both usage
	// calls should report that failure, but neither record may be discarded.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	usage := Usage{
		Dimensions:  Dimensions{Provider: "test", Model: "recovery"},
		RequestedAt: now,
		Counters:    Counters{Requests: 1, TotalTokens: 3},
	}
	if err := store.Record(usage); err == nil {
		t.Fatal("first record should report the forced flush failure")
	}
	if err := store.Record(usage); err == nil {
		t.Fatal("second record should report the forced flush failure")
	}
	_ = store.Close()

	key := aggregateKey{Hour: now.Truncate(time.Minute).Unix(), Dimensions: usage.Dimensions}
	if got := actor.data[key].Requests; got != 2 {
		t.Fatalf("accepted requests = %d, want 2", got)
	}
	if actor.pending != 2 || len(actor.dirty) != 1 {
		t.Fatalf("unexpected pending state: pending=%d dirty=%d", actor.pending, len(actor.dirty))
	}
}

func TestStorePersistsAndQueriesPerRequestDetails(t *testing.T) {
	config := testConfig(t)
	base := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	usages := []Usage{
		{
			Dimensions:  Dimensions{Provider: "openai", Model: "alpha", Source: "cli", ServiceTier: "priority", ReasoningEffort: "high"},
			RequestedAt: base, LatencyNS: uint64(3 * time.Second), TTFTNS: uint64(time.Second),
			Counters: Counters{Requests: 1, InputTokens: 100, OutputTokens: 40, ReasoningTokens: 8, CacheReadTokens: 12, CacheCreationTokens: 3, TotalTokens: 148},
		},
		{
			Dimensions:  Dimensions{Provider: "anthropic", Model: "beta", Source: "web", ServiceTier: "standard", Failed: true, FailureStatus: 500},
			RequestedAt: base.Add(time.Second), LatencyNS: uint64(2 * time.Second), TTFTNS: uint64(500 * time.Millisecond),
			Counters: Counters{Requests: 1, FailedRequests: 1, InputTokens: 20, OutputTokens: 3, TotalTokens: 23},
		},
		{
			Dimensions: Dimensions{Model: "beta", Source: "batch"}, RequestedAt: base.Add(time.Second),
			Counters: Counters{Requests: 1, InputTokens: 7, OutputTokens: 2, TotalTokens: 9},
		},
	}
	for _, usage := range usages {
		if err := store.Record(usage); err != nil {
			t.Fatal(err)
		}
	}

	page, err := store.QueryRequests("24h", 0, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || len(page.Items) != 2 {
		t.Fatalf("unexpected first page: %+v", page)
	}
	if page.Items[0].Sequence <= page.Items[1].Sequence || page.Items[0].Model != "beta" {
		t.Fatalf("requests are not newest-first: %+v", page.Items)
	}
	if page.Items[1].Result != "失败 (HTTP 500)" || page.Items[1].GenerationNS != uint64(1500*time.Millisecond) || page.Items[1].TPS != 1.5 {
		t.Fatalf("unexpected failed request detail: %+v", page.Items[1])
	}
	filtered, err := store.QueryRequests("24h", 0, 100, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if filtered.Total != 1 || len(filtered.Items) != 1 {
		t.Fatalf("unexpected filtered page: %+v", filtered)
	}
	item := filtered.Items[0]
	if item.Result != "成功" || item.GenerationNS != uint64(2*time.Second) || item.TTFTNS != uint64(time.Second) || !item.CacheHit {
		t.Fatalf("unexpected request timings/status: %+v", item)
	}
	if math.Abs(item.TPS-40.0/3.0) > 1e-9 || item.InputTokens != 100 || item.OutputTokens != 40 || item.ReasoningTokens != 8 || item.CacheCreationTokens != 3 {
		t.Fatalf("unexpected request counters: %+v", item)
	}
	queryRange, err := presetUsageRange("24h", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	failed, err := store.queryRequestPageBySource(queryRange, 0, 100, "", "", "failed")
	if err != nil || failed.Total != 1 || len(failed.Items) != 1 || !failed.Items[0].Failed {
		t.Fatalf("unexpected failed-result filter: %+v, %v", failed, err)
	}
	success, err := store.queryRequestPageBySource(queryRange, 0, 100, "alpha", "cli", "success")
	if err != nil || success.Total != 1 || len(success.Items) != 1 || success.Items[0].Failed {
		t.Fatalf("unexpected combined request filters: %+v, %v", success, err)
	}
	if _, err := store.queryRequestPageBySource(queryRange, 0, 100, "", "", "unknown"); err == nil {
		t.Fatal("invalid result filter was accepted")
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	page, err = store.QueryRequests("24h", 2, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || len(page.Items) != 1 || page.Items[0].Model != "alpha" {
		t.Fatalf("request details did not survive restart/pagination: %+v", page)
	}
	if err := store.Reset(store.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	page, err = store.QueryRequests("retention", 0, 100, "")
	if err != nil || page.Total != 0 || len(page.Items) != 0 {
		t.Fatalf("reset did not clear request details: %+v, %v", page, err)
	}
}

func TestRequestDetailsRespectRetention(t *testing.T) {
	config := testConfig(t)
	config.RetentionDays = 1
	config.SyncOnRecord = true
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Record(Usage{
		Dimensions: Dimensions{Model: "expired"}, RequestedAt: time.Now().UTC().Add(-48 * time.Hour),
		Counters: Counters{Requests: 1, TotalTokens: 5},
	}); err != nil {
		t.Fatal(err)
	}
	page, err := store.QueryRequests("retention", 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 0 {
		t.Fatalf("expired request detail was retained: %+v", page)
	}
}

func TestObservedModelsRespectRetention(t *testing.T) {
	config := testConfig(t)
	config.RetentionDays = 1
	config.SyncOnRecord = true
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	for model, requestedAt := range map[string]time.Time{
		"expired": now.Add(-48 * time.Hour),
		"current": now.Add(-time.Hour),
	} {
		if err := store.Record(Usage{Dimensions: Dimensions{Model: model}, RequestedAt: requestedAt, Counters: Counters{Requests: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	models, err := store.ObservedModels()
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0] != "current" {
		t.Fatalf("observed models = %+v", models)
	}
}

func TestSchemaOneDatabaseMigratesRequestBucket(t *testing.T) {
	config := testConfig(t)
	db, err := bolt.Open(config.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		meta, err := tx.CreateBucket(metaBucket)
		if err != nil {
			return err
		}
		if err := meta.Put(schemaKey, encodeUint64(1)); err != nil {
			return err
		}
		if err := meta.Put(sinceKey, encodeInt64(time.Now().UTC().UnixNano())); err != nil {
			return err
		}
		_, err = tx.CreateBucket(hoursBucket)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.QueryRequests("24h", 0, 100, ""); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = bolt.Open(config.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.View(func(tx *bolt.Tx) error {
		if tx.Bucket(requestsBucket) == nil {
			return fmt.Errorf("requests bucket is missing after migration")
		}
		if version := decodeUint64(tx.Bucket(metaBucket).Get(schemaKey)); version != persistenceSchemaVersion {
			return fmt.Errorf("schema version = %d", version)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaFourUsageSourcesMigrateWithoutAPIKeys(t *testing.T) {
	config := testConfig(t)
	db, err := bolt.Open(config.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Minute)
	apiKey := "sk-persisted-secret-1234567890"
	dimensions := Dimensions{Provider: "openai", Model: "gpt-test", Source: apiKey, AuthType: "apikey"}
	counters := Counters{Requests: 1, InputTokens: 3, TotalTokens: 3}
	dimensionKey, _ := json.Marshal(dimensions)
	counterValue, _ := json.Marshal(counters)
	requestValue, _ := json.Marshal(RequestDetail{Sequence: 1, Time: now, Dimensions: dimensions, Counters: counters})
	if err := db.Update(func(tx *bolt.Tx) error {
		meta, err := tx.CreateBucket(metaBucket)
		if err != nil {
			return err
		}
		if err := meta.Put(schemaKey, encodeUint64(4)); err != nil {
			return err
		}
		if err := meta.Put(sinceKey, encodeInt64(now.Add(-time.Hour).UnixNano())); err != nil {
			return err
		}
		if err := meta.Put(requestSequenceKey, encodeUint64(1)); err != nil {
			return err
		}
		hours, err := tx.CreateBucket(hoursBucket)
		if err != nil {
			return err
		}
		hour, err := hours.CreateBucket(encodeInt64(now.Truncate(time.Minute).Unix()))
		if err != nil {
			return err
		}
		if err := hour.Put(dimensionKey, counterValue); err != nil {
			return err
		}
		requests, err := tx.CreateBucket(requestsBucket)
		if err != nil {
			return err
		}
		return requests.Put(encodeRequestKey(now.UnixNano(), 1), requestValue)
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := store.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Groups) != 1 || stats.Groups[0].Source != "https://api.openai.com/v1" {
		t.Fatalf("migrated groups = %+v", stats.Groups)
	}
	page, err := store.QueryRequests("retention", 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Source != "https://api.openai.com/v1" {
		t.Fatalf("migrated requests = %+v", page.Items)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = bolt.Open(config.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.View(func(tx *bolt.Tx) error {
		if version := decodeUint64(tx.Bucket(metaBucket).Get(schemaKey)); version != persistenceSchemaVersion {
			return fmt.Errorf("schema version = %d", version)
		}
		for _, bucketName := range [][]byte{hoursBucket, requestsBucket} {
			bucket := tx.Bucket(bucketName)
			if bucket == nil {
				continue
			}
			if err := bucket.ForEach(func(key, value []byte) error {
				if bytes.Contains(key, []byte(apiKey)) || bytes.Contains(value, []byte(apiKey)) {
					return fmt.Errorf("API key remains in %s bucket", bucketName)
				}
				if value == nil {
					nested := bucket.Bucket(key)
					if nested != nil {
						return nested.ForEach(func(nestedKey, nestedValue []byte) error {
							if bytes.Contains(nestedKey, []byte(apiKey)) || bytes.Contains(nestedValue, []byte(apiKey)) {
								return fmt.Errorf("API key remains in nested %s bucket", bucketName)
							}
							return nil
						})
					}
				}
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaEightUsageSourcesMigrateAuthenticationIdentity(t *testing.T) {
	config := testConfig(t)
	db, err := bolt.Open(config.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Minute)
	type legacyDimensions struct {
		Dimensions
		AuthProvider string `json:"auth_provider"`
		AuthAccount  string `json:"auth_account"`
	}
	type legacyRequestDetail struct {
		Sequence uint64    `json:"sequence"`
		Time     time.Time `json:"time"`
		legacyDimensions
		Counters
		Result string `json:"result"`
	}
	compatible := legacyDimensions{Dimensions: Dimensions{
		Provider: "openai-compatible-测试",
		Model:    "gpt-compatible",
		Source:   "openai-compatible-测试",
	}}
	antigravity := legacyDimensions{Dimensions: Dimensions{
		Provider: "antigravity",
		Model:    "gpt-antigravity",
		Source:   "user@example.com",
	}, AuthProvider: "antigravity", AuthAccount: "user@example.com"}
	antigravityDuplicate := antigravity
	antigravityDuplicate.Source = "legacy-user@example.com"
	entries := []struct {
		dimensions legacyDimensions
		counters   Counters
	}{
		{dimensions: compatible, counters: Counters{Requests: 1, InputTokens: 2, TotalTokens: 2}},
		{dimensions: antigravity, counters: Counters{Requests: 2, InputTokens: 3, TotalTokens: 3}},
		{dimensions: antigravityDuplicate, counters: Counters{Requests: 3, InputTokens: 5, TotalTokens: 5}},
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		meta, err := tx.CreateBucket(metaBucket)
		if err != nil {
			return err
		}
		if err := meta.Put(schemaKey, encodeUint64(8)); err != nil {
			return err
		}
		if err := meta.Put(sinceKey, encodeInt64(now.Add(-time.Hour).UnixNano())); err != nil {
			return err
		}
		if err := meta.Put(requestSequenceKey, encodeUint64(uint64(len(entries)))); err != nil {
			return err
		}
		hours, err := tx.CreateBucket(hoursBucket)
		if err != nil {
			return err
		}
		hour, err := hours.CreateBucket(encodeInt64(now.Truncate(time.Minute).Unix()))
		if err != nil {
			return err
		}
		requests, err := tx.CreateBucket(requestsBucket)
		if err != nil {
			return err
		}
		for index, entry := range entries {
			dimensionKey, err := json.Marshal(entry.dimensions)
			if err != nil {
				return err
			}
			counterValue, err := json.Marshal(entry.counters)
			if err != nil {
				return err
			}
			if err := hour.Put(dimensionKey, counterValue); err != nil {
				return err
			}
			requestValue, err := json.Marshal(legacyRequestDetail{
				Sequence:         uint64(index + 1),
				Time:             now.Add(time.Duration(index) * time.Second),
				legacyDimensions: entry.dimensions,
				Counters:         entry.counters,
				Result:           "success",
			})
			if err != nil {
				return err
			}
			if err := requests.Put(encodeRequestKey(now.Add(time.Duration(index)*time.Second).UnixNano(), uint64(index+1)), requestValue); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := store.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	groups := make(map[string]Counters, len(stats.Groups))
	for _, group := range stats.Groups {
		groups[group.Source] = group.Counters
	}
	if len(groups) != 2 || groups["测试"].Requests != 1 || groups["Antigravity-user@example.com"].Requests != 5 {
		t.Fatalf("migrated groups = %+v", stats.Groups)
	}
	page, err := store.QueryRequests("retention", 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	requestSources := make(map[string]int, len(page.Items))
	for _, item := range page.Items {
		requestSources[item.Source]++
	}
	if len(page.Items) != len(entries) || requestSources["测试"] != 1 || requestSources["Antigravity-user@example.com"] != 2 {
		t.Fatalf("migrated requests = %+v", page.Items)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = bolt.Open(config.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.View(func(tx *bolt.Tx) error {
		if version := decodeUint64(tx.Bucket(metaBucket).Get(schemaKey)); version != persistenceSchemaVersion {
			return fmt.Errorf("schema version = %d", version)
		}
		for _, bucketName := range [][]byte{hoursBucket, requestsBucket} {
			bucket := tx.Bucket(bucketName)
			if bucket == nil {
				return fmt.Errorf("%s bucket is missing", bucketName)
			}
			if err := bucket.ForEach(func(key, value []byte) error {
				if value == nil {
					nested := bucket.Bucket(key)
					return nested.ForEach(func(nestedKey, nestedValue []byte) error {
						if bytes.Contains(nestedKey, []byte("auth_provider")) || bytes.Contains(nestedValue, []byte("auth_provider")) || bytes.Contains(nestedKey, []byte("auth_account")) || bytes.Contains(nestedValue, []byte("auth_account")) {
							return fmt.Errorf("legacy authentication fields remain in %s", bucketName)
						}
						return nil
					})
				}
				if bytes.Contains(key, []byte("auth_provider")) || bytes.Contains(value, []byte("auth_provider")) || bytes.Contains(key, []byte("auth_account")) || bytes.Contains(value, []byte("auth_account")) {
					return fmt.Errorf("legacy authentication fields remain in %s", bucketName)
				}
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaThreePricesMigrateAtomically(t *testing.T) {
	config := testConfig(t)
	db, err := bolt.Open(config.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	legacyPrices, _ := json.Marshal(map[string]any{
		"paid": map[string]any{"input": 2.5, "output": 10.0},
		"free": map[string]any{"input": 0.0, "output": 0.0},
	})
	if err := db.Update(func(tx *bolt.Tx) error {
		meta, err := tx.CreateBucket(metaBucket)
		if err != nil {
			return err
		}
		if err := meta.Put(schemaKey, encodeUint64(3)); err != nil {
			return err
		}
		if err := meta.Put(modelPricesKey, legacyPrices); err != nil {
			return err
		}
		if _, err := tx.CreateBucket(hoursBucket); err != nil {
			return err
		}
		_, err = tx.CreateBucket(requestsBucket)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	book, err := store.QueryPriceBook()
	if err != nil {
		t.Fatal(err)
	}
	if book.Revision != 1 || book.Prices["paid"].Source != PriceSourceManual || book.Prices["free"].Source != PriceSourceManual {
		t.Fatalf("migrated price book = %+v", book)
	}
	if len(book.SyncSettings.ProviderPriority) == 0 {
		t.Fatalf("migrated sync settings = %+v", book.SyncSettings)
	}
	if err := store.Reset(store.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	book, err = store.QueryPriceBook()
	if err != nil || len(book.Prices) != 2 || book.Prices["free"].Source != PriceSourceManual {
		t.Fatalf("migrated prices after reset/restart = %+v, %v", book, err)
	}
}

func TestFailedSchemaThreePriceMigrationKeepsSchema(t *testing.T) {
	config := testConfig(t)
	db, err := bolt.Open(config.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		meta, err := tx.CreateBucket(metaBucket)
		if err != nil {
			return err
		}
		if err := meta.Put(schemaKey, encodeUint64(3)); err != nil {
			return err
		}
		if err := meta.Put(modelPricesKey, []byte(`{"bad":{"input":-1}}`)); err != nil {
			return err
		}
		if _, err := tx.CreateBucket(hoursBucket); err != nil {
			return err
		}
		_, err = tx.CreateBucket(requestsBucket)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if store, err := Open(config); err == nil {
		_ = store.Close()
		t.Fatal("invalid schema-three prices migrated successfully")
	}
	db, err = bolt.Open(config.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.View(func(tx *bolt.Tx) error {
		version := decodeUint64(tx.Bucket(metaBucket).Get(schemaKey))
		if version != 3 {
			return fmt.Errorf("schema version changed to %d after failed migration", version)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStoreBackupAndRestore(t *testing.T) {
	config := testConfig(t)
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC().Truncate(time.Minute)
	if err := store.Record(Usage{
		RequestedAt: now,
		Dimensions:  Dimensions{Provider: "p", Model: "backup-model", Source: "cli"},
		Counters:    Counters{Requests: 1, InputTokens: 11, OutputTokens: 7, TotalTokens: 18},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveDashboardPreferences(DashboardPreferences{RequestPageSize: 25, DimensionPageSize: 50}, store.StoreEpoch()); err != nil {
		t.Fatal(err)
	}

	before, err := store.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if before.Summary.TotalTokens != 18 {
		t.Fatalf("pre-backup tokens = %d, want 18", before.Summary.TotalTokens)
	}

	backup, err := store.Backup()
	if err != nil {
		t.Fatal(err)
	}
	if len(backup) == 0 {
		t.Fatal("expected non-empty backup")
	}

	// Mutate live state so restore has something to reverse.
	if err := store.Reset(store.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	stats, err := store.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.TotalTokens != 0 {
		t.Fatalf("expected empty stats after reset, got %+v", stats.Summary)
	}

	leasePath := config.DataPath + ".handover"
	leaseBefore, err := os.ReadFile(leasePath)
	if err != nil {
		t.Fatalf("read handover lease: %v", err)
	}

	if err := store.RestoreBackup(backup, store.StoreEpoch()); err != nil {
		t.Fatal(err)
	}

	leaseAfter, err := os.ReadFile(leasePath)
	if err != nil {
		t.Fatalf("read handover lease after restore: %v", err)
	}
	if string(leaseBefore) != string(leaseAfter) {
		t.Fatalf("handover lease changed during restore: before=%q after=%q", leaseBefore, leaseAfter)
	}

	stats, err = store.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.TotalTokens != 18 {
		t.Fatalf("restored total tokens = %d, want 18", stats.Summary.TotalTokens)
	}
	preferences, err := store.QueryDashboardPreferences()
	if err != nil {
		t.Fatal(err)
	}
	if preferences.RequestPageSize != 25 || preferences.DimensionPageSize != 50 {
		t.Fatalf("restored preferences = %+v", preferences)
	}

	// Invalid payload must leave the live database usable.
	if err := store.RestoreBackup([]byte("not-a-database"), store.StoreEpoch()); err == nil {
		t.Fatal("expected invalid backup to fail")
	}
	stats, err = store.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.TotalTokens != 18 {
		t.Fatalf("tokens after failed restore = %d, want 18", stats.Summary.TotalTokens)
	}
}

func TestValidateRestoreDatabaseRejectsWrongSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad-schema.db")
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		meta, err := tx.CreateBucket(metaBucket)
		if err != nil {
			return err
		}
		if _, err := tx.CreateBucket(hoursBucket); err != nil {
			return err
		}
		if _, err := tx.CreateBucket(requestsBucket); err != nil {
			return err
		}
		return meta.Put(schemaKey, encodeUint64(4))
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRestoreDatabase(path); err == nil {
		t.Fatal("expected schema mismatch")
	}
}

func TestValidateRestoreDatabaseRejectsMalformedRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad-requests.db")
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		meta, err := tx.CreateBucket(metaBucket)
		if err != nil {
			return err
		}
		if _, err := tx.CreateBucket(hoursBucket); err != nil {
			return err
		}
		requests, err := tx.CreateBucket(requestsBucket)
		if err != nil {
			return err
		}
		if err := meta.Put(schemaKey, encodeUint64(persistenceSchemaVersion)); err != nil {
			return err
		}
		return requests.Put(encodeRequestKey(time.Now().UTC().UnixNano(), 1), []byte("not-json"))
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRestoreDatabase(path); err == nil {
		t.Fatal("expected malformed request payload to fail validation")
	}
}

func TestRecoverInterruptedRestoreUsesRollbackWhenLiveMissing(t *testing.T) {
	config := testConfig(t)
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Record(Usage{
		RequestedAt: time.Now().UTC(),
		Dimensions:  Dimensions{Model: "rollback-model", Source: "cli"},
		Counters:    Counters{Requests: 1, TotalTokens: 12},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	rollbackPath := config.DataPath + ".rollback"
	if err := os.Rename(config.DataPath, rollbackPath); err != nil {
		t.Fatal(err)
	}
	store, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	stats, err := store.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.TotalTokens != 12 {
		t.Fatalf("recovered tokens = %d, want 12", stats.Summary.TotalTokens)
	}
	if _, err := os.Stat(rollbackPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rollback file still present after recovery: %v", err)
	}
}

func TestRecoverInterruptedRestoreDropsRollbackWhenLiveExists(t *testing.T) {
	config := testConfig(t)
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Record(Usage{
		RequestedAt: time.Now().UTC(),
		Dimensions:  Dimensions{Model: "live-model", Source: "cli"},
		Counters:    Counters{Requests: 1, TotalTokens: 8},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	rollbackPath := config.DataPath + ".rollback"
	if err := os.WriteFile(rollbackPath, []byte("stale-rollback"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	stats, err := store.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.TotalTokens != 8 {
		t.Fatalf("live tokens = %d, want 8", stats.Summary.TotalTokens)
	}
	if _, err := os.Stat(rollbackPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale rollback file still present: %v", err)
	}
}

func TestQueryRequestsRecalculatesStoredSeparateReasoningTPS(t *testing.T) {
	config := testConfig(t)
	config.SyncOnRecord = true
	now := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	store, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	usage := Usage{
		Dimensions:  Dimensions{Provider: "gemini", Model: "gemini-thinking"},
		RequestedAt: now,
		LatencyNS:   uint64(2250 * time.Millisecond),
		TTFTNS:      uint64(250 * time.Millisecond),
		Counters: Counters{
			Requests:        1,
			InputTokens:     100,
			OutputTokens:    50,
			ReasoningTokens: 600,
			TotalTokens:     750,
		},
	}
	if err := store.Record(usage); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate a persisted request whose TPS was computed from post-TTFT duration and verify queries recompute TPS from full latency.
	db, err := bolt.Open(config.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	type requestUpdate struct {
		key   []byte
		value []byte
	}
	var updates []requestUpdate
	if err := db.Update(func(tx *bolt.Tx) error {
		requests := tx.Bucket(requestsBucket)
		if requests == nil {
			return errors.New("requests bucket is missing")
		}
		return requests.ForEach(func(key, value []byte) error {
			var item RequestDetail
			if err := json.Unmarshal(value, &item); err != nil {
				return err
			}
			if item.Model != usage.Dimensions.Model {
				return nil
			}
			item.TPS = 325
			encoded, err := json.Marshal(item)
			if err != nil {
				return err
			}
			updates = append(updates, requestUpdate{key: append([]byte(nil), key...), value: encoded})
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	if len(updates) != 1 {
		_ = db.Close()
		t.Fatalf("stored request updates = %d, want 1", len(updates))
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		requests := tx.Bucket(requestsBucket)
		for _, update := range updates {
			if err := requests.Put(update.key, update.value); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	page, err := store.QueryRequests("24h", 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || len(page.Items) != 1 {
		t.Fatalf("unexpected request page: %+v", page)
	}
	item := page.Items[0]
	if item.GenerationNS != uint64(2*time.Second) || math.Abs(item.TPS-650.0/2.25) > 1e-9 {
		t.Fatalf("stored request TPS was not recalculated: %+v", item)
	}
}

func TestRecoverInterruptedRestorePromotesValidRollbackOverCorruptLive(t *testing.T) {
	cfg := testConfig(t)
	st, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Record(Usage{
		RequestedAt: time.Now().UTC(),
		Dimensions:  Dimensions{Model: "rollback-survivor", Source: "cli"},
		Counters:    Counters{Requests: 1, TotalTokens: 42},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	rollbackPath := cfg.DataPath + ".rollback"
	if err := os.Rename(cfg.DataPath, rollbackPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.DataPath, []byte("corrupt-nonempty-bolt-payload"), 0o600); err != nil {
		t.Fatal(err)
	}

	recovered, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open over corrupt live + valid rollback failed: %v", err)
	}
	defer recovered.Close()

	stats, err := recovered.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.TotalTokens != 42 {
		t.Fatalf("recovered tokens = %d, want 42", stats.Summary.TotalTokens)
	}
	if _, statErr := os.Stat(cfg.DataPath + ".corrupt"); statErr != nil {
		t.Fatalf("expected corrupt live copy quarantined: %v", statErr)
	}
}

func writeSyntheticV9DB(t *testing.T, path string, now time.Time) [][]byte {
	t.Helper()
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	type entry struct {
		dim      Dimensions
		counters Counters
	}
	entries := []entry{
		{
			dim:      Dimensions{Provider: "openai", Model: "gpt-5", Source: "https://api.openai.com/v1"},
			counters: Counters{Requests: 1, InputTokens: 100, CacheReadTokens: 40, OutputTokens: 30, ReasoningTokens: 10, TotalTokens: 130},
		},
		{
			dim:      Dimensions{Provider: "claude", Model: "claude-sonnet-4", Source: "https://api.anthropic.com"},
			counters: Counters{Requests: 1, InputTokens: 100, CacheReadTokens: 30, CacheCreationTokens: 20, OutputTokens: 50, TotalTokens: 200},
		},
		{
			dim:      Dimensions{Provider: "mystery-vendor", Model: "mystery-m1", Source: "custom"},
			counters: Counters{Requests: 1, InputTokens: 100, CacheReadTokens: 20, OutputTokens: 50, TotalTokens: 170},
		},
	}

	var hourKeyBytes [][]byte
	if err := db.Update(func(tx *bolt.Tx) error {
		meta, err := tx.CreateBucket(metaBucket)
		if err != nil {
			return err
		}
		if err := meta.Put(schemaKey, encodeUint64(9)); err != nil {
			return err
		}
		if err := meta.Put(sinceKey, encodeInt64(now.Add(-time.Hour).UnixNano())); err != nil {
			return err
		}
		if err := meta.Put(requestSequenceKey, encodeUint64(uint64(len(entries)))); err != nil {
			return err
		}
		hours, err := tx.CreateBucket(hoursBucket)
		if err != nil {
			return err
		}
		hour, err := hours.CreateBucket(encodeInt64(now.Truncate(time.Minute).Unix()))
		if err != nil {
			return err
		}
		requests, err := tx.CreateBucket(requestsBucket)
		if err != nil {
			return err
		}
		for i, e := range entries {
			k, err := json.Marshal(e.dim)
			if err != nil {
				return err
			}
			v, err := json.Marshal(e.counters)
			if err != nil {
				return err
			}
			if err := hour.Put(k, v); err != nil {
				return err
			}
			hourKeyBytes = append(hourKeyBytes, append([]byte(nil), k...))
			reqVal, err := json.Marshal(RequestDetail{
				Sequence:   uint64(i + 1),
				Time:       now.Add(time.Duration(i) * time.Second),
				Dimensions: e.dim,
				Counters:   e.counters,
				Result:     "成功",
			})
			if err != nil {
				return err
			}
			if err := requests.Put(encodeRequestKey(now.Add(time.Duration(i)*time.Second).UnixNano(), uint64(i+1)), reqVal); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return hourKeyBytes
}

func TestV9ToV10MigrationBackfillsKnownAndMarksLegacyUnknownAndRestoreAndDowngrade(t *testing.T) {
	now := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Minute)
	cfg := testConfig(t)
	origKeys := writeSyntheticV9DB(t, cfg.DataPath, now)

	// Verify frozen Dimensions keys and v9->v10 migration on Open.
	st, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open v9 DB failed: %v", err)
	}
	page, err := st.QueryRequests("retention", 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 3 {
		t.Fatalf("requests = %d, want 3", len(page.Items))
	}
	byProvider := make(map[string]RequestDetail, len(page.Items))
	for _, it := range page.Items {
		byProvider[it.Provider] = it
	}
	if byProvider["openai"].Accounting == nil || byProvider["openai"].Accounting.Status != AccountingStatusClassified ||
		byProvider["openai"].Accounting.UncachedInputTokens != 60 {
		t.Fatalf("migrated openai accounting = %+v", byProvider["openai"].Accounting)
	}
	if byProvider["claude"].Accounting == nil || byProvider["claude"].Accounting.Status != AccountingStatusClassified ||
		byProvider["claude"].Accounting.InputTotalTokens != 150 {
		t.Fatalf("migrated claude accounting = %+v", byProvider["claude"].Accounting)
	}
	if byProvider["mystery-vendor"].Accounting == nil || byProvider["mystery-vendor"].Accounting.Status != AccountingStatusLegacyUnknown {
		t.Fatalf("migrated mystery-vendor accounting = %+v, want legacy_unknown", byProvider["mystery-vendor"].Accounting)
	}

	// Verify health / cache rate includes openai+claude (40+30=70 / 100+150=250) and excludes mystery-vendor.
	health, err := st.QueryHealthByFilter(Filter{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	var rateNum, rateDen uint64
	for _, pt := range health.Day {
		rateNum += pt.CacheRateNumerator
		rateDen += pt.CacheRateDenominator
	}
	if rateNum != 70 || rateDen != 250 {
		t.Fatalf("migrated health cache rate = %d/%d, want 70/250", rateNum, rateDen)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify BoltDB schema is 10 and hours B+Tree keys remain byte-for-byte identical.
	db, err := bolt.Open(cfg.DataPath, 0o600, &bolt.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.View(func(tx *bolt.Tx) error {
		if ver := decodeUint64(tx.Bucket(metaBucket).Get(schemaKey)); ver != 10 {
			return fmt.Errorf("schema_version = %d, want 10", ver)
		}
		hour := tx.Bucket(hoursBucket).Bucket(encodeInt64(now.Unix()))
		if hour == nil {
			return errors.New("missing hour bucket")
		}
		for _, wantKey := range origKeys {
			if val := hour.Get(wantKey); val == nil {
				return fmt.Errorf("frozen Dimensions key mutated/missing: %s", wantKey)
			}
		}
		return nil
	}); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = db.Close()

	// Verify restoring a v9 backup bytes migrates smoothly to v10.
	v9BackupPath := filepath.Join(t.TempDir(), "v9-backup.db")
	writeSyntheticV9DB(t, v9BackupPath, now)
	v9Bytes, err := os.ReadFile(v9BackupPath)
	if err != nil {
		t.Fatal(err)
	}
	cfgRestore := testConfig(t)
	st2, err := Open(cfgRestore)
	if err != nil {
		t.Fatal(err)
	}
	if err := st2.RestoreBackup(v9Bytes, st2.StoreEpoch()); err != nil {
		t.Fatalf("RestoreBackup(v9) failed: %v", err)
	}
	page2, err := st2.QueryRequests("retention", 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Items) != 3 {
		t.Fatalf("restored v9 requests = %d, want 3", len(page2.Items))
	}
	_ = st2.Close()

	// Verify future schema version > 10 fails closed rather than opening/downgrading.
	futureDB, err := bolt.Open(cfgRestore.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := futureDB.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(metaBucket).Put(schemaKey, encodeUint64(persistenceSchemaVersion+1))
	}); err != nil {
		t.Fatal(err)
	}
	_ = futureDB.Close()
	if _, err := Open(cfgRestore); err == nil {
		t.Fatal("expected error opening future schema version DB")
	}
}

func nowUTC() time.Time { return time.Now().UTC() }
