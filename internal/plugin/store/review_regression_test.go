package store

import (
	"math"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestScopeCatalogsMatchAvailableRequests(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	data := map[aggregateKey]Counters{}
	for i, ng := range []bool{false, true} {
		name := []string{"generate", "auxiliary"}[i]
		d := Dimensions{Provider: "openai", Model: name, Source: name, APIKeyHash: []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}[i], APIKeyGeneration: 1}
		data[aggregateKey{Hour: now.Unix(), Dimensions: d}] = countersForUsage(Usage{Dimensions: d, NonGenerate: ng, Counters: Counters{Requests: 1, InputTokens: 10, TotalTokens: 10}})
	}
	for _, scope := range []string{ScopeGenerate, ScopeNonGenerate, ScopeAll} {
		t.Run(scope, func(t *testing.T) {
			want := []string{"generate"}
			if scope == ScopeNonGenerate {
				want = []string{"auxiliary"}
			}
			if scope == ScopeAll {
				want = []string{"auxiliary", "generate"}
			}
			opts := QueryOptions{Scope: scope}
			stats := buildStatsWithOptions(data, now, now, Range{Name: "retention"}, Filter{}, now, nil, allGroupFields(), opts)
			initial := buildInitialStatsWithOptions(data, now, now, Range{Name: "retention"}, Filter{}, now, nil, "", opts)
			if !reflect.DeepEqual(stats.AllModels, want) || !reflect.DeepEqual(initial.AllModels, want) || !reflect.DeepEqual(stats.Sources, want) || !reflect.DeepEqual(initial.Sources, want) || len(stats.APIKeys) != len(want) || len(initial.APIKeys) != len(want) {
				t.Fatalf("scope catalogs disagree: stats=%+v initial=%+v want=%v", stats, initial, want)
			}
		})
	}
	// Exact-second scans must use the same catalog rules as aggregate scans.
	s, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i, ng := range []bool{false, true} {
		name := []string{"generate", "auxiliary"}[i]
		if err := s.Record(Usage{Dimensions: Dimensions{Provider: "openai", Model: name, Source: name}, RequestedAt: now.Add(30 * time.Second), NonGenerate: ng, Counters: Counters{Requests: 1, InputTokens: 10, TotalTokens: 10}}); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := s.QueryStatsWithOptions(Range{Name: "custom", Start: now.Add(15 * time.Second), End: now.Add(55 * time.Second)}, Filter{}, QueryOptions{Scope: ScopeNonGenerate})
	if err != nil || !reflect.DeepEqual(stats.AllModels, []string{"auxiliary"}) {
		t.Fatalf("exact catalog: %+v, %v", stats, err)
	}
	for _, scope := range []string{ScopeGenerate, ScopeNonGenerate, ScopeAll} {
		mixed := countersForUsage(Usage{Counters: Counters{Requests: 1}, NonGenerate: false})
		mixed.add(countersForUsage(Usage{Counters: Counters{Requests: 1}, NonGenerate: true}))
		data := map[aggregateKey]Counters{{Hour: now.Unix(), Dimensions: Dimensions{Model: "shared", Source: "shared"}}: mixed}
		initial := buildInitialStatsWithOptions(data, now, now, Range{Name: "retention"}, Filter{}, now, nil, "", QueryOptions{Scope: scope})
		wantRequests := uint64(1)
		if scope == ScopeAll {
			wantRequests = 2
		}
		if initial.Summary.Requests != wantRequests || !reflect.DeepEqual(initial.AllModels, []string{"shared"}) {
			t.Fatalf("mixed scope %s: %+v", scope, initial)
		}
	}
	empty := buildInitialStatsWithOptions(map[aggregateKey]Counters{{Hour: now.Unix(), Dimensions: Dimensions{Model: "zero", Source: "zero"}}: {}}, now, now, Range{Name: "retention"}, Filter{}, now, nil, "", QueryOptions{})
	if len(empty.AllModels) != 0 || len(empty.Sources) != 0 || len(empty.APIKeys) != 0 {
		t.Fatalf("empty catalog: %+v", empty)
	}
}

func TestCombinedServiceAndSpeedUsesOneSchedule(t *testing.T) {
	prices := map[string]ModelPrice{"m": {Input: 1, Output: 2, Source: PriceSourceManual, ServiceTiers: map[string]ServiceTierPrice{"priority": {Input: 2, Output: 4}}, SpeedTiers: map[string]ServiceTierPrice{"fast": {Input: 3, Output: 6}}}}
	for _, tc := range []struct {
		service, speed, appliedService, appliedSpeed, coverage string
		usd                                                    float64
	}{
		{"priority", "fast", "", "fast", "partial", 9},
		{"priority", "standard", "priority", "", "complete", 6},
		{"standard", "fast", "", "fast", "complete", 9},
		{"priority", "missing", "priority", "", "partial", 6},
	} {
		t.Run(tc.service+"/"+tc.speed, func(t *testing.T) {
			cost := estimateRequestCost(RequestDetail{Dimensions: Dimensions{Provider: "anthropic", Model: "m", ServiceTier: tc.service}, Speed: tc.speed, Counters: Counters{Requests: 1, InputTokens: 1000000, OutputTokens: 1000000, TotalTokens: 2000000}}, prices)
			if math.Abs(cost.TotalUSD-tc.usd) > 1e-12 || cost.PriceServiceTier != tc.appliedService || cost.PriceSpeedTier != tc.appliedSpeed || cost.Coverage != tc.coverage {
				t.Fatalf("schedule: %+v", cost)
			}
			if tc.service == "priority" && tc.speed == "fast" && !slices.Contains(cost.MissingReasons, "unsupported_tier_combination:priority+fast") {
				t.Fatalf("missing joint-schedule warning: %+v", cost)
			}
		})
	}
}
