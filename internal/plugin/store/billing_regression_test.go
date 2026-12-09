package store

import (
	"math"
	"slices"
	"testing"
	"time"
)

func TestBillingModalityCachePartition(t *testing.T) {
	audio, cached := uint64(80), uint64(60)
	r := RequestDetail{Dimensions: Dimensions{Provider: "gemini", Model: "m"}, Counters: Counters{InputTokens: 100, CacheReadTokens: 60, TotalTokens: 100}, Extended: &UsageExtended{Modalities: &UsageModalityCounters{AudioInputTokens: &audio, CachedAudioTokens: &cached}}}
	p := map[string]ModelPrice{"m": {Input: 1, InputAudio: 10, CacheRead: .1}}
	c := estimateRequestCost(r, p)
	if math.Abs(c.TotalUSD-.000226) > 1e-12 || c.Coverage != "complete" {
		t.Fatalf("cached audio charged as uncached: %+v", c)
	}
	r.Extended.Modalities.CachedAudioTokens = nil
	c = estimateRequestCost(r, p)
	if c.Coverage != "partial" || !slices.Contains(c.MissingReasons, "ambiguous_modality_cache:input_audio") {
		t.Fatalf("missing cache split must be partial: %+v", c)
	}
}

func TestBillingServiceTierAliasesAndLegacySpeed(t *testing.T) {
	for _, tc := range []struct {
		name        string
		r           RequestDetail
		p           ModelPrice
		want        float64
		tier, speed string
	}{
		{"google priority", RequestDetail{Dimensions: Dimensions{Provider: "gemini", Model: "m", ServiceTier: "auto"}, ResponseServiceTier: "PRIORITY", UpstreamServiceTier: "ON_DEMAND_PRIORITY"}, ModelPrice{Input: 1, Output: 2, ServiceTiers: map[string]ServiceTierPrice{"priority": {Input: 2, Output: 4}}}, .0004, "priority", ""},
		{"legacy claude fast", RequestDetail{Dimensions: Dimensions{Provider: "anthropic", Model: "m", ServiceTier: "auto"}, ResponseServiceTier: "fast"}, ModelPrice{Input: 1, Output: 2, SpeedTiers: map[string]ServiceTierPrice{"fast": {Input: 6, Output: 12}}}, .0012, "", "fast"},
		{"legacy claude standard speed", RequestDetail{Dimensions: Dimensions{Provider: "anthropic", Model: "m", ServiceTier: "priority"}, ResponseServiceTier: "standard"}, ModelPrice{Input: 1, Output: 2, ServiceTiers: map[string]ServiceTierPrice{"priority": {Input: 2, Output: 4}}}, .0004, "priority", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.r.Counters = Counters{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}
			c := estimateRequestCost(tc.r, map[string]ModelPrice{"m": tc.p})
			if math.Abs(c.TotalUSD-tc.want) > 1e-12 || c.PriceServiceTier != tc.tier || c.PriceSpeedTier != tc.speed || c.Coverage != "complete" {
				t.Fatalf("unexpected tier price: %+v", c)
			}
		})
	}
}

func TestBillingRejectsImpossibleReasoningSubset(t *testing.T) {
	u := Usage{Dimensions: Dimensions{Provider: "openai", Model: "m"}, Counters: Counters{OutputTokens: 10, ReasoningTokens: 20, TotalTokens: 10}}
	a := NormalizeUsageAccounting(u)
	if a.Status != AccountingStatusInconsistent || a.OutputTotalTokens != 10 {
		t.Fatalf("invalid subset classified: %+v", a)
	}
	c := estimateRequestCost(RequestDetail{Dimensions: u.Dimensions, Counters: u.Counters, Accounting: &a}, map[string]ModelPrice{"m": {Output: 1}})
	if c.TotalUSD > .00001+1e-12 || c.Coverage == "complete" {
		t.Fatalf("invalid subset expanded billed output: %+v", c)
	}
}

func TestBillingUnsupportedUnitsAndExplicitLegModel(t *testing.T) {
	search, seconds, in, out := uint64(2), 12.5, uint64(100), uint64(50)
	for _, tc := range []struct {
		name   string
		ext    *UsageExtended
		geo    string
		reason string
	}{
		{"search", &UsageExtended{ToolUsageDetails: &UsageToolDetailsRecord{WebSearchCalls: &search}}, "", "unsupported_tool_pricing"},
		{"audio duration", &UsageExtended{MediaCounts: &UsageMediaCountsRecord{AudioSeconds: &seconds}}, "", "unsupported_media_pricing"},
		{"geo", nil, "us", "unsupported_inference_geo:us"},
		{"different leg model", &UsageExtended{Iterations: []UsageIterationRecord{{Model: "unpriced-child", InputTokens: &in, OutputTokens: &out}}}, "", "missing_price"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := RequestDetail{Dimensions: Dimensions{Provider: "anthropic", Model: "parent"}, Counters: Counters{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}, Extended: tc.ext, InferenceGeo: tc.geo}
			c := estimateRequestCost(r, map[string]ModelPrice{"parent": {Input: 1, Output: 2}})
			if c.Coverage == "complete" || !slices.Contains(c.MissingReasons, tc.reason) {
				t.Fatalf("uncovered fees reported complete: %+v", c)
			}
		})
	}
}

func TestDecodeDisplayTotalDoesNotDoubleCountReasoning(t *testing.T) {
	u, err := DecodeUsage([]byte(`{"Provider":"openai","Detail":{"InputTokens":100,"OutputTokens":50,"ReasoningTokens":20}}`), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if u.Accounting.TotalTokens != 150 || u.Counters.TotalTokens != 150 {
		t.Fatalf("accounting=%+v, counters=%+v", u.Accounting, u.Counters)
	}
}

func TestCacheCreationTTLWithoutAggregateCount(t *testing.T) {
	u, err := DecodeUsage([]byte(`{"provider":"anthropic","detail":{"CacheCreation1hTokens":25}}`), time.Now())
	if err != nil || u.CacheCreation1hTokens != 25 || u.Accounting.CacheCreationTokens != 25 || u.Counters.TotalTokens != 25 {
		t.Fatalf("TTL-only usage lost: %+v, %v", u, err)
	}
	in, out, ttl := uint64(100), uint64(10), uint64(25)
	u = Usage{Dimensions: Dimensions{Provider: "anthropic", Model: "m"}, Extended: &UsageExtended{Iterations: []UsageIterationRecord{{InputTokens: &in, OutputTokens: &out, CacheCreation1hTokens: &ttl}}}}
	legs, a := ResolveBillingLegs(u)
	if len(legs) != 1 || !a.HasIterations || a.CacheCreationTokens != 25 || a.TotalTokens != 135 {
		t.Fatalf("iteration TTL-only usage lost: %+v", a)
	}
	zero := uint64(0)
	u.Extended.Iterations[0].CacheCreationInputTokens = &zero
	if _, ok := canonicalLegsFromIterations(u); ok {
		t.Fatal("TTL buckets overrode an explicit zero cache write total")
	}
	if _, _, oneHour, _ := resolveTTLCreationBuckets(0, 0, 0, 25, 0, nil); oneHour != 0 {
		t.Fatal("TTL sub-bucket exceeded authoritative aggregate")
	}
}

func TestIterationModelDoesNotBorrowParentPrice(t *testing.T) {
	in, out := uint64(100), uint64(50)
	r := RequestDetail{Dimensions: Dimensions{Provider: "anthropic", Model: "parent", ResponseModel: "unpriced-child"}, Extended: &UsageExtended{Iterations: []UsageIterationRecord{{Model: "unpriced-child", InputTokens: &in, OutputTokens: &out}}}}
	c := estimateRequestCost(r, map[string]ModelPrice{"parent": {Input: 1, Output: 2}})
	if c.Priced || c.Coverage != "unpriced" || !slices.Contains(c.MissingReasons, "missing_price") {
		t.Fatalf("explicit iteration model borrowed parent price: %+v", c)
	}
}

func TestPersistedInvalidPartitionAndDisplayedRequestPricing(t *testing.T) {
	r := RequestDetail{Dimensions: Dimensions{Provider: "openai", Model: "m"}, Counters: Counters{Requests: 1, OutputTokens: 10, ReasoningTokens: 20, TotalTokens: 10}, Accounting: &CanonicalUsage{Status: AccountingStatusClassified, Mode: AccountingModeSubsetIncludedReasoning, OutputTotalTokens: 10, ReasoningTokens: 20, TotalTokens: 10}, LatencyNS: uint64(time.Second)}
	resolver := newModelPriceResolver(map[string]ModelPrice{"m": {Output: 1}}, DefaultPriceSyncSettings())
	item := finalizeRequestDetail(r, resolver)
	if item.Accounting.Status != AccountingStatusInconsistent || item.TPS != 10 || item.EstimatedCost.TotalUSD > .00001+1e-12 || item.EstimatedCost.Coverage != "partial" {
		t.Fatalf("persisted invalid partition trusted: %+v", item)
	}
	r = RequestDetail{Dimensions: Dimensions{Provider: "anthropic", Model: "m"}, Counters: Counters{Requests: 1, InputTokens: 100, CacheReadTokens: 40, TotalTokens: 140}}
	resolver = newModelPriceResolver(map[string]ModelPrice{"m": {Input: 1, CacheRead: .1, AccountingMode: accountingModeInputExcludesCache}}, DefaultPriceSyncSettings())
	item = finalizeRequestDetail(r, resolver)
	if item.InputTokens != 140 || item.RawTokens == nil || item.RawTokens.InputTokens != 100 {
		t.Fatalf("raw input not preserved: %+v", item)
	}
	pricedAgain := estimateRequestCostWithResolver(item, resolver)
	if math.Abs(pricedAgain.TotalUSD-item.EstimatedCost.TotalUSD) > 1e-12 {
		t.Fatalf("pricing changed after display projection: %+v vs %+v", pricedAgain, item.EstimatedCost)
	}
}
