package store

import (
	"fmt"
	"time"
)

const (
	DefaultRequestPageSize = 100
	maxRequestPageSize     = 500
)

// RequestDetail contains metadata and usage counters for one model request.
// Prompt and response content are intentionally never persisted.
type RequestDetail struct {
	Sequence uint64    `json:"sequence"`
	Time     time.Time `json:"time"`
	Dimensions
	Counters
	RawTokens              *TokenTotals    `json:"raw_tokens,omitempty"`
	BillingServiceTier     string          `json:"billing_service_tier,omitempty"`
	Result                 string          `json:"result"`
	LatencyNS              uint64          `json:"latency_ns"`
	TTFTNS                 uint64          `json:"ttft_ns"`
	GenerationNS           uint64          `json:"generation_ns"`
	TPS                    float64         `json:"tps"`
	CacheHit               bool            `json:"cache_hit"`
	NonGenerate            bool            `json:"non_generate,omitempty"`
	Generate               *bool           `json:"generate,omitempty"`
	Operation              string          `json:"operation,omitempty"`
	EffectiveServiceTier   string          `json:"effective_service_tier,omitempty"`
	ResponseServiceTier    string          `json:"response_service_tier,omitempty"`
	UpstreamServiceTier    string          `json:"upstream_service_tier,omitempty"`
	Speed                  string          `json:"speed,omitempty"`
	InferenceGeo           string          `json:"inference_geo,omitempty"`
	CacheCreation5mTokens  uint64          `json:"cache_creation_5m_tokens,omitempty"`
	CacheCreation30mTokens uint64          `json:"cache_creation_30m_tokens,omitempty"`
	CacheCreation1hTokens  uint64          `json:"cache_creation_1h_tokens,omitempty"`
	CacheCreation12hTokens uint64          `json:"cache_creation_12h_tokens,omitempty"`
	Accounting             *CanonicalUsage `json:"accounting,omitempty"`
	Extended               *UsageExtended  `json:"extended,omitempty"`
	EstimatedCost          *EstimatedCost  `json:"estimated_cost,omitempty"`
}

type RequestPage struct {
	GeneratedAt       time.Time       `json:"generated_at"`
	Range             string          `json:"range"`
	Scope             string          `json:"scope,omitempty"`
	PriceBookRevision uint64          `json:"price_book_revision"`
	HighWater         uint64          `json:"high_water,omitempty"`
	DataGeneration    uint64          `json:"data_generation,omitempty"`
	Total             int             `json:"total"`
	Offset            int             `json:"offset"`
	Limit             int             `json:"limit"`
	Items             []RequestDetail `json:"items"`
}

func (p *RequestPage) Redact() {
	for i := range p.Items {
		p.Items[i].Dimensions.Redact()
	}
}

func (p *RequestPage) Reveal(decrypt DecryptFunc) {
	for i := range p.Items {
		p.Items[i].Dimensions.Reveal(decrypt)
	}
}

// reasoningAccountingForDimensions delegates protocol reasoning-accounting
// semantics to ClassifyProtocol.
func reasoningAccountingForDimensions(dimensions Dimensions) reasoningTokenAccounting {
	_, reasoningKind, _ := ClassifyProtocol(dimensions)
	return reasoningKind
}

// effectiveOutputTokensForTPS returns the token numerator for TPS. Known
// protocol semantics take precedence. For unknown providers, only unambiguous
// arithmetic evidence may add reasoning tokens; otherwise the historical
// output-only numerator is retained.
func effectiveOutputTokensForTPS(dimensions Dimensions, counters Counters, explicitTotal bool) uint64 {
	if counters.ReasoningTokens == 0 {
		return counters.OutputTokens
	}
	switch reasoningAccountingForDimensions(dimensions) {
	case reasoningAccountingIncludedInOutput:
		return counters.OutputTokens
	case reasoningAccountingSeparateFromOutput:
		return saturatingAdd(counters.OutputTokens, counters.ReasoningTokens)
	}

	if counters.ReasoningTokens > counters.OutputTokens {
		return saturatingAdd(counters.OutputTokens, counters.ReasoningTokens)
	}
	if !explicitTotal {
		return counters.OutputTokens
	}
	inputAndOutput := saturatingAdd(counters.InputTokens, counters.OutputTokens)
	inputOutputAndReasoning := saturatingAdd(inputAndOutput, counters.ReasoningTokens)
	if counters.TotalTokens == inputOutputAndReasoning {
		return saturatingAdd(counters.OutputTokens, counters.ReasoningTokens)
	}
	return counters.OutputTokens
}

// requestTPS computes average throughput over total request latency so pre-TTFT
// reasoning tokens are not attributed to post-TTFT generation time.
// When canonical Accounting has already resolved a Classified total output, that
// value is preferred over a fresh inference from raw counters.
func requestTPS(item RequestDetail, explicitTotal bool) float64 {
	if item.LatencyNS == 0 {
		return 0
	}
	var outputTokens uint64
	if item.Accounting != nil && item.Accounting.Status == AccountingStatusClassified {
		outputTokens = item.Accounting.OutputTotalTokens
	} else {
		outputTokens = effectiveOutputTokensForTPS(item.Dimensions, item.Counters, explicitTotal)
	}
	return float64(outputTokens) / (float64(item.LatencyNS) / float64(time.Second))
}

func requestDetailForUsage(usage Usage, sequence uint64) RequestDetail {
	usage.RawAPIKey = ""
	generationNS := usage.LatencyNS
	if usage.TTFTNS > 0 && usage.LatencyNS >= usage.TTFTNS {
		generationNS = usage.LatencyNS - usage.TTFTNS
	}
	result := "成功"
	if usage.Dimensions.Failed {
		result = "失败"
		if usage.Dimensions.FailureStatus > 0 {
			result = fmt.Sprintf("失败 (HTTP %d)", usage.Dimensions.FailureStatus)
		}
	}

	canonical := resolveUsageAccounting(usage)

	var cacheHit bool
	if canonical.Status == AccountingStatusClassified {
		cacheHit = canonical.CacheReadTokens > 0
	} else {
		cacheKind, _, known := ClassifyProtocol(usage.Dimensions)
		cacheRead, okCache := ResolveCacheRead(cacheKind, known, usage.Counters)
		cacheHit = okCache && cacheRead > 0
	}

	item := RequestDetail{
		Sequence:               sequence,
		Time:                   usage.RequestedAt.UTC(),
		Dimensions:             usage.Dimensions,
		Counters:               usage.Counters,
		Result:                 result,
		LatencyNS:              usage.LatencyNS,
		TTFTNS:                 usage.TTFTNS,
		GenerationNS:           generationNS,
		CacheHit:               cacheHit,
		NonGenerate:            usage.NonGenerate,
		Operation:              usage.Operation,
		EffectiveServiceTier:   usage.EffectiveServiceTier,
		ResponseServiceTier:    usage.ResponseServiceTier,
		UpstreamServiceTier:    usage.UpstreamServiceTier,
		Speed:                  usage.Speed,
		InferenceGeo:           usage.InferenceGeo,
		CacheCreation5mTokens:  usage.CacheCreation5mTokens,
		CacheCreation30mTokens: usage.CacheCreation30mTokens,
		CacheCreation1hTokens:  usage.CacheCreation1hTokens,
		CacheCreation12hTokens: usage.CacheCreation12hTokens,
		Accounting:             &canonical,
		Extended:               usage.Extended,
	}
	item.TPS = requestTPS(item, usage.explicitTotalTokens)
	return item
}
