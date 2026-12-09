package store

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestDecodeUsageLongAPIKeyPreservesFullKeyAndSkipsOversizedIdentity(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prefix := strings.Repeat("k", MaxDimensionRunes+10)
	rawA := `{"provider":"openai","model":"gpt-5","api_key":"` + prefix + `suffix-A"}`
	rawB := `{"provider":"openai","model":"gpt-5","api_key":"` + prefix + `suffix-B"}`

	uA, err := DecodeUsage([]byte(rawA), now)
	if err != nil {
		t.Fatal(err)
	}
	uB, err := DecodeUsage([]byte(rawB), now)
	if err != nil {
		t.Fatal(err)
	}
	if uA.RawAPIKey == uB.RawAPIKey || uA.Dimensions.APIKey == uB.Dimensions.APIKey {
		t.Fatalf("distinct long API keys collapsed: %q vs %q", uA.RawAPIKey, uB.RawAPIKey)
	}
	if len([]rune(uA.RawAPIKey)) <= MaxDimensionRunes {
		t.Fatalf("RawAPIKey truncated to %d runes", len([]rune(uA.RawAPIKey)))
	}

	oversized := `{"provider":"openai","model":"gpt-5","api_key":"` + strings.Repeat("x", MaxRawAPIKeyRunes+1) + `"}`
	u, err := DecodeUsage([]byte(oversized), now)
	if err != nil || u.Counters.Requests != 1 || u.RawAPIKey != "" || u.Dimensions.APIKey != "" || u.Dimensions.APIKeyStatus != "identity_missing" {
		t.Fatalf("oversized identity must retain usage without a truncated key: %+v, %v", u, err)
	}
}

func TestDecodeUsageExtendedFieldsAndPrewarm(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	raw := []byte(`{
		"Provider":"anthropic",
		"ExecutorType":"claude",
		"Model":"claude-opus-4-6",
		"Generate":false,
		"operation":"prewarm",
		"ServiceTier":"standard",
		"EffectiveServiceTier":"priority",
		"ResponseServiceTier":"fast",
		"RequestedAt":"2026-12-08T11:59:00Z",
		"Detail":{
			"InputTokens":120,
			"OutputTokens":0,
			"CacheCreationTokens":500,
			"CacheCreation5mTokens":200,
			"CacheCreation1hTokens":300,
			"upstream_service_tier":"priority",
			"speed":"fast",
			"inference_geo":"us",
			"AudioInputTokens":42,
			"TokenBreakdown":{
				"schema_version":2,
				"quality":"complete",
				"total_tokens":620,
				"input":{"total_tokens":620,"uncached_tokens":120,"cache_read_tokens":0,"cache_write_tokens":500},
				"output":{"total_tokens":0,"non_reasoning_tokens":0,"reasoning_tokens":0}
			},
			"measurements":[{"name":"credits","value":1.5,"unit":"credits"}],
			"cost_details":{"upstream_inference_cost":0.012,"is_byok":true}
		}
	}`)
	u, err := DecodeUsage(raw, now)
	if err != nil {
		t.Fatal(err)
	}
	if !u.NonGenerate || u.Operation != "prewarm" {
		t.Fatalf("NonGenerate=%v Operation=%q, want true/prewarm", u.NonGenerate, u.Operation)
	}
	if u.EffectiveServiceTier != "priority" || u.ResponseServiceTier != "fast" || u.UpstreamServiceTier != "priority" || u.Speed != "fast" || u.InferenceGeo != "us" {
		t.Fatalf("unexpected tier/geo fields: %+v", u)
	}
	if u.CacheCreation5mTokens != 200 || u.CacheCreation1hTokens != 300 {
		t.Fatalf("TTL buckets = 5m:%d 1h:%d, want 200/300", u.CacheCreation5mTokens, u.CacheCreation1hTokens)
	}
	if u.Extended == nil || u.Extended.Modalities == nil || u.Extended.Modalities.AudioInputTokens == nil || *u.Extended.Modalities.AudioInputTokens != 42 {
		t.Fatalf("modalities missing: %+v", u.Extended)
	}
	if len(u.Extended.Measurements) != 1 || *u.Extended.Measurements[0].Value != 1.5 {
		t.Fatalf("measurements missing: %+v", u.Extended.Measurements)
	}
	if u.Extended.CostDetails == nil || *u.Extended.CostDetails.UpstreamInferenceCost != 0.012 || !*u.Extended.CostDetails.IsBYOK {
		t.Fatalf("cost details missing: %+v", u.Extended.CostDetails)
	}
	if u.Accounting == nil || u.Accounting.Status != AccountingStatusClassified || u.Accounting.UncachedInputTokens != 120 || u.Accounting.CacheCreationTokens != 500 {
		t.Fatalf("accounting = %+v", u.Accounting)
	}
}

func TestAccountingNormalizerProtocolsAndSolver(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	t.Run("openai-compatibility overrides claude executor", func(t *testing.T) {
		u := Usage{
			Dimensions: Dimensions{Provider: "openai-compatibility", ExecutorType: "claude", Model: "claude-sonnet-4"},
			Counters:   Counters{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 40},
		}
		c := NormalizeUsageAccounting(u)
		if c.Status != AccountingStatusClassified || c.UncachedInputTokens != 60 || c.CacheReadTokens != 40 || c.InputTotalTokens != 100 {
			t.Fatalf("unexpected compat accounting: %+v", c)
		}
	})

	t.Run("copilot dispatches by claude vs openai model", func(t *testing.T) {
		claudeCopilot := Usage{
			Dimensions: Dimensions{Provider: "copilot", Model: "claude-3.7-sonnet"},
			Counters:   Counters{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 40},
		}
		cClaude := NormalizeUsageAccounting(claudeCopilot)
		if cClaude.Status != AccountingStatusClassified || cClaude.UncachedInputTokens != 100 || cClaude.InputTotalTokens != 140 {
			t.Fatalf("copilot claude accounting = %+v", cClaude)
		}

		gptCopilot := Usage{
			Dimensions: Dimensions{Provider: "copilot", Model: "gpt-4o"},
			Counters:   Counters{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 40},
		}
		cGPT := NormalizeUsageAccounting(gptCopilot)
		if cGPT.Status != AccountingStatusClassified || cGPT.UncachedInputTokens != 60 || cGPT.InputTotalTokens != 100 {
			t.Fatalf("copilot gpt accounting = %+v", cGPT)
		}
	})

	t.Run("devin uses separate reasoning and subset cache", func(t *testing.T) {
		devin := Usage{
			Dimensions: Dimensions{Provider: "devin", Model: "devin/swe-2"},
			Counters:   Counters{InputTokens: 100, CacheReadTokens: 30, OutputTokens: 20, ReasoningTokens: 10},
		}
		c := NormalizeUsageAccounting(devin)
		if c.Status != AccountingStatusClassified || c.UncachedInputTokens != 70 || c.OutputTotalTokens != 30 {
			t.Fatalf("devin accounting = %+v", c)
		}
	})

	t.Run("unknown explicit total unique vs ambiguous", func(t *testing.T) {
		rawUnique := []byte(`{"provider":"custom-unknown","model":"m1","requested_at":"` + now.Format(time.RFC3339) + `","latency":"2s","detail":{"input_tokens":10,"output_tokens":20,"reasoning_tokens":5,"total_tokens":35}}`)
		uUnique, err := DecodeUsage(rawUnique, now)
		if err != nil {
			t.Fatal(err)
		}
		if uUnique.Accounting == nil || uUnique.Accounting.Status != AccountingStatusClassified || uUnique.Accounting.OutputTotalTokens != 25 {
			t.Fatalf("unique solver failed: %+v", uUnique.Accounting)
		}
		// Write-time and read-time TPS must agree even after Losing explicitTotalTokens flag across persistence.
		written := requestDetailForUsage(uUnique, 1)
		reloaded := finalizeRequestDetail(RequestDetail{
			Sequence:     written.Sequence,
			Time:         written.Time,
			Dimensions:   written.Dimensions,
			Counters:     written.Counters,
			Result:       written.Result,
			LatencyNS:    written.LatencyNS,
			TTFTNS:       written.TTFTNS,
			GenerationNS: written.GenerationNS,
			Accounting:   written.Accounting,
		}, modelPriceResolver{})
		if math.Abs(written.TPS-reloaded.TPS) > 1e-9 || math.Abs(written.TPS-12.5) > 1e-9 {
			t.Fatalf("write/read TPS mismatch: written=%v reloaded=%v want=12.5", written.TPS, reloaded.TPS)
		}

		// CR(20) + CW(0) == R(20) and Total(170): Subset+Separate gives 100+50+20=170 (output=70, uncached=80),
		// Independent+Included gives 100+20+50=170 (output=50, uncached=100) -> MUST stay unclassified.
		rawAmbiguous := []byte(`{"provider":"custom-unknown","model":"m1","detail":{"input_tokens":100,"cache_read_tokens":20,"output_tokens":50,"reasoning_tokens":20,"total_tokens":170}}`)
		uAmbiguous, err := DecodeUsage(rawAmbiguous, now)
		if err != nil {
			t.Fatal(err)
		}
		if uAmbiguous.Accounting == nil || uAmbiguous.Accounting.Status != AccountingStatusUnclassified {
			t.Fatalf("ambiguous unknown should stay unclassified, got %+v", uAmbiguous.Accounting)
		}
	})

	t.Run("compaction iterations replace top-level usage", func(t *testing.T) {
		raw := []byte(`{
			"provider":"anthropic",
			"model":"claude-opus-4-6",
			"detail":{
				"input_tokens":3000,
				"output_tokens":1000,
				"iterations":[
					{"type":"compaction","input_tokens":150000,"output_tokens":3500,"cache_creation_input_tokens":0},
					{"type":"message","input_tokens":50000,"output_tokens":1000,"cache_creation_input_tokens":3000,"cache_creation_1h_tokens":3000}
				]
			}
		}`)
		u, err := DecodeUsage(raw, now)
		if err != nil {
			t.Fatal(err)
		}
		legs, agg := ResolveBillingLegs(u)
		if len(legs) != 2 || agg.Mode != AccountingModeIterations || !agg.HasIterations {
			t.Fatalf("iterations legs=%d agg=%+v", len(legs), agg)
		}
		if agg.UncachedInputTokens != 200000 || agg.CacheCreationTokens != 3000 || agg.CacheCreation1hTokens != 3000 || agg.OutputTotalTokens != 4500 {
			t.Fatalf("unexpected iteration sums: %+v", agg)
		}
	})
}
