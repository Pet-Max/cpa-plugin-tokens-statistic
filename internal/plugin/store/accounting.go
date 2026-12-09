package store

import (
	"math"
	"strings"
)

// AccountingStatus describes how reliably a request's token counters were normalized.
type AccountingStatus string

const (
	AccountingStatusClassified    AccountingStatus = "classified"
	AccountingStatusUnclassified  AccountingStatus = "unclassified"
	AccountingStatusInconsistent  AccountingStatus = "inconsistent"
	AccountingStatusLegacyUnknown AccountingStatus = "legacy_unknown"
)

// AccountingMode records which rule produced CanonicalUsage for a request or leg.
type AccountingMode string

const (
	AccountingModeBreakdown               AccountingMode = "token_breakdown"
	AccountingModeIterations              AccountingMode = "iterations"
	AccountingModeSubsetSeparateReasoning AccountingMode = "subset_separate_reasoning"
	AccountingModeSubsetIncludedReasoning AccountingMode = "subset_included_reasoning"
	AccountingModeIndependent             AccountingMode = "independent"
	AccountingModeInferredUnique          AccountingMode = "inferred_unique"
	AccountingModeUnknown                 AccountingMode = "unknown"
)

type cacheAccounting uint8

const (
	cacheAccountingSubset cacheAccounting = iota
	cacheAccountingIndependent
)

type reasoningTokenAccounting uint8

const (
	reasoningAccountingUnknown reasoningTokenAccounting = iota
	reasoningAccountingIncludedInOutput
	reasoningAccountingSeparateFromOutput
)

// UsageModalityCounters holds optional modality and prediction token counters.
type UsageModalityCounters struct {
	TextInputTokens          *uint64 `json:"text_input_tokens,omitempty"`
	ImageInputTokens         *uint64 `json:"image_input_tokens,omitempty"`
	AudioInputTokens         *uint64 `json:"audio_input_tokens,omitempty"`
	VideoInputTokens         *uint64 `json:"video_input_tokens,omitempty"`
	FileInputTokens          *uint64 `json:"file_input_tokens,omitempty"`
	CachedTextTokens         *uint64 `json:"cached_text_tokens,omitempty"`
	CachedImageTokens        *uint64 `json:"cached_image_tokens,omitempty"`
	CachedAudioTokens        *uint64 `json:"cached_audio_tokens,omitempty"`
	TextOutputTokens         *uint64 `json:"text_output_tokens,omitempty"`
	ImageOutputTokens        *uint64 `json:"image_output_tokens,omitempty"`
	AudioOutputTokens        *uint64 `json:"audio_output_tokens,omitempty"`
	AcceptedPredictionTokens *uint64 `json:"accepted_prediction_tokens,omitempty"`
	RejectedPredictionTokens *uint64 `json:"rejected_prediction_tokens,omitempty"`
}

// UsageCacheDetailsRecord mirrors upstream prompt cache retention and TTL breakdowns.
type UsageCacheDetailsRecord struct {
	Mode                    string            `json:"mode,omitempty"`
	TTL                     string            `json:"ttl,omitempty"`
	Retention               string            `json:"retention,omitempty"`
	Ephemeral5mInputTokens  *uint64           `json:"ephemeral_5m_input_tokens,omitempty"`
	Ephemeral30mInputTokens *uint64           `json:"ephemeral_30m_input_tokens,omitempty"`
	Ephemeral1hInputTokens  *uint64           `json:"ephemeral_1h_input_tokens,omitempty"`
	Ephemeral12hInputTokens *uint64           `json:"ephemeral_12h_input_tokens,omitempty"`
	ByTTL                   map[string]uint64 `json:"by_ttl,omitempty"`
}

// UsageMediaCountsRecord carries media item counts and audio/video durations.
type UsageMediaCountsRecord struct {
	PromptMedia     *uint64  `json:"prompt_media,omitempty"`
	CompletionMedia *uint64  `json:"completion_media,omitempty"`
	PromptAudio     *uint64  `json:"prompt_audio,omitempty"`
	AudioSeconds    *float64 `json:"audio_seconds,omitempty"`
}

// UsageToolDetailsRecord carries structured server-side tool execution counters.
type UsageToolDetailsRecord struct {
	WebSearchCalls         *uint64           `json:"web_search_calls,omitempty"`
	WebSearchQueries       *uint64           `json:"web_search_queries,omitempty"`
	WebFetchCalls          *uint64           `json:"web_fetch_calls,omitempty"`
	NumSearchResults       *uint64           `json:"num_search_results,omitempty"`
	NumSourcesUsed         *uint64           `json:"num_sources_used,omitempty"`
	NumServerSideToolsUsed *uint64           `json:"num_server_side_tools_used,omitempty"`
	ToolCallsRequested     *uint64           `json:"tool_calls_requested,omitempty"`
	ToolCallsExecuted      *uint64           `json:"tool_calls_executed,omitempty"`
	XSearchCalls           *uint64           `json:"x_search_calls,omitempty"`
	XPostsFetched          *uint64           `json:"x_posts_fetched,omitempty"`
	XUsersFetched          *uint64           `json:"x_users_fetched,omitempty"`
	CodeExecutionCalls     *uint64           `json:"code_execution_calls,omitempty"`
	FileSearchCalls        *uint64           `json:"file_search_calls,omitempty"`
	MCPCalls               *uint64           `json:"mcp_calls,omitempty"`
	DocumentSearchCalls    *uint64           `json:"document_search_calls,omitempty"`
	ImageGenerationCalls   *uint64           `json:"image_generation_calls,omitempty"`
	Extra                  map[string]uint64 `json:"extra,omitempty"`
}

// UsageMeasurementRecord preserves upstream-metered non-token metrics.
type UsageMeasurementRecord struct {
	Name  string   `json:"name"`
	Value *float64 `json:"value,omitempty"`
	Unit  string   `json:"unit,omitempty"`
}

// UsageTokenInputBreakdownRecord holds non-overlapping input buckets from upstream TokenBreakdown.
type UsageTokenInputBreakdownRecord struct {
	TotalTokens      uint64 `json:"total_tokens"`
	UncachedTokens   uint64 `json:"uncached_tokens"`
	CacheReadTokens  uint64 `json:"cache_read_tokens"`
	CacheWriteTokens uint64 `json:"cache_write_tokens"`
}

// UsageTokenOutputBreakdownRecord holds non-overlapping output buckets from upstream TokenBreakdown.
type UsageTokenOutputBreakdownRecord struct {
	TotalTokens        uint64 `json:"total_tokens"`
	NonReasoningTokens uint64 `json:"non_reasoning_tokens"`
	ReasoningTokens    uint64 `json:"reasoning_tokens"`
}

// UsageTokenBreakdownRecord preserves non-overlapping input and output totals.
type UsageTokenBreakdownRecord struct {
	SchemaVersion      int                             `json:"schema_version"`
	Quality            string                          `json:"quality"`
	TotalTokens        uint64                          `json:"total_tokens"`
	Input              UsageTokenInputBreakdownRecord  `json:"input"`
	Output             UsageTokenOutputBreakdownRecord `json:"output"`
	UnclassifiedTokens uint64                          `json:"unclassified_tokens,omitempty"`
}

// UsageIterationRecord stores one billing leg reported inside compaction responses.
type UsageIterationRecord struct {
	Type                     string                   `json:"type,omitempty"`
	Model                    string                   `json:"model,omitempty"`
	InputTokens              *uint64                  `json:"input_tokens,omitempty"`
	OutputTokens             *uint64                  `json:"output_tokens,omitempty"`
	ThinkingTokens           *uint64                  `json:"thinking_tokens,omitempty"`
	ReasoningTokens          *uint64                  `json:"reasoning_tokens,omitempty"`
	CacheReadInputTokens     *uint64                  `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens *uint64                  `json:"cache_creation_input_tokens,omitempty"`
	CacheCreation5mTokens    *uint64                  `json:"cache_creation_5m_tokens,omitempty"`
	CacheCreation1hTokens    *uint64                  `json:"cache_creation_1h_tokens,omitempty"`
	CacheCreation            *UsageCacheDetailsRecord `json:"cache_creation,omitempty"`
	Invalid                  bool                     `json:"invalid,omitempty"`
}

// UsageCostDetailsRecord preserves upstream-reported monetary metadata without
// merging it into plugin-calculated ModelPrice estimates.
type UsageCostDetailsRecord struct {
	Cost                             *float64 `json:"cost,omitempty"`
	CostInUSDTicks                   *int64   `json:"cost_in_usd_ticks,omitempty"`
	IsBYOK                           *bool    `json:"is_byok,omitempty"`
	UpstreamInferenceCost            *float64 `json:"upstream_inference_cost,omitempty"`
	UpstreamInferencePromptCost      *float64 `json:"upstream_inference_prompt_cost,omitempty"`
	UpstreamInferenceCompletionsCost *float64 `json:"upstream_inference_completions_cost,omitempty"`
}

// UsageExtended holds optional upstream telemetry used for accounting and pricing.
// It is omitted when no extended telemetry fields are present.
type UsageExtended struct {
	Modalities        *UsageModalityCounters     `json:"modalities,omitempty"`
	CacheDetails      *UsageCacheDetailsRecord   `json:"cache_details,omitempty"`
	MediaCounts       *UsageMediaCountsRecord    `json:"media_counts,omitempty"`
	ToolUsageDetails  *UsageToolDetailsRecord    `json:"tool_usage_details,omitempty"`
	WebSearchRequests *uint64                    `json:"web_search_requests,omitempty"`
	ImageCount        *uint64                    `json:"image_count,omitempty"`
	Measurements      []UsageMeasurementRecord   `json:"measurements,omitempty"`
	TokenBreakdown    *UsageTokenBreakdownRecord `json:"token_breakdown,omitempty"`
	Iterations        []UsageIterationRecord     `json:"iterations,omitempty"`
	CostDetails       *UsageCostDetailsRecord    `json:"cost_details,omitempty"`
}

// CanonicalUsage is the normalized, non-overlapping view of a single request or leg.
type CanonicalUsage struct {
	Status                    AccountingStatus `json:"status"`
	Mode                      AccountingMode   `json:"mode,omitempty"`
	CacheIncludedInInput      *bool            `json:"cache_included_in_input,omitempty"`
	ReasoningIncludedInOutput *bool            `json:"reasoning_included_in_output,omitempty"`
	InputTotalTokens          uint64           `json:"input_total_tokens,omitempty"`
	UncachedInputTokens       uint64           `json:"uncached_input_tokens,omitempty"`
	CacheReadTokens           uint64           `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens       uint64           `json:"cache_creation_tokens,omitempty"`
	CacheCreation5mTokens     uint64           `json:"cache_creation_5m_tokens,omitempty"`
	CacheCreation30mTokens    uint64           `json:"cache_creation_30m_tokens,omitempty"`
	CacheCreation1hTokens     uint64           `json:"cache_creation_1h_tokens,omitempty"`
	CacheCreation12hTokens    uint64           `json:"cache_creation_12h_tokens,omitempty"`
	OutputTotalTokens         uint64           `json:"output_total_tokens,omitempty"`
	NonReasoningOutputTokens  uint64           `json:"non_reasoning_output_tokens,omitempty"`
	ReasoningTokens           uint64           `json:"reasoning_tokens,omitempty"`
	TotalTokens               uint64           `json:"total_tokens,omitempty"`
	UnclassifiedTokens        uint64           `json:"unclassified_tokens,omitempty"`
	HasIterations             bool             `json:"has_iterations,omitempty"`
}

// BillingLeg represents one independently priced execution leg (normally one per
// request, or one per valid compaction/message iteration).
type BillingLeg struct {
	Type          string
	Model         string
	ExplicitModel bool
	Canonical     CanonicalUsage
}

func boolPtr(value bool) *bool {
	v := value
	return &v
}

// ClassifyProtocol returns default cache and reasoning semantics inferred from
// request dimensions. A valid explicit token breakdown takes precedence.
// Precedence ensures OpenAI-compatible relays are never misclassified as native Claude,
// and Copilot requests are dispatched by upstream target model (Claude vs OpenAI).
func ClassifyProtocol(d Dimensions) (cacheAccounting, reasoningTokenAccounting, bool) {
	provider := strings.ToLower(strings.TrimSpace(d.Provider))
	executor := strings.ToLower(strings.TrimSpace(d.ExecutorType))
	value := strings.TrimSpace(provider + " " + executor)
	if value == "" || value == "unknown" || value == "unknown unknown" {
		return cacheAccountingSubset, reasoningAccountingUnknown, false
	}

	if isOpenAICompatibleProvider(provider, executor) {
		return cacheAccountingSubset, reasoningAccountingIncludedInOutput, true
	}

	if strings.Contains(value, "copilot") {
		model := strings.ToLower(strings.TrimSpace(firstNonEmpty(d.ResponseModel, d.Model)))
		if strings.Contains(model, "claude") || strings.Contains(model, "anthropic") {
			return cacheAccountingIndependent, reasoningAccountingIncludedInOutput, true
		}
		return cacheAccountingSubset, reasoningAccountingIncludedInOutput, true
	}

	if strings.Contains(value, "claude") || strings.Contains(value, "anthropic") {
		return cacheAccountingIndependent, reasoningAccountingIncludedInOutput, true
	}

	for _, marker := range []string{"gemini", "google", "aistudio", "antigravity", "vertex", "interaction", "devin"} {
		if strings.Contains(value, marker) {
			return cacheAccountingSubset, reasoningAccountingSeparateFromOutput, true
		}
	}

	for _, marker := range []string{"openai", "codex", "xai", "grok", "kimi", "qwen", "deepseek", "openrouter", "meta"} {
		if strings.Contains(value, marker) {
			return cacheAccountingSubset, reasoningAccountingIncludedInOutput, true
		}
	}

	return cacheAccountingSubset, reasoningAccountingUnknown, false
}

// ResolveCacheRead resolves canonical cache-read tokens and reports whether the cache
// fields are mutually consistent under the protocol's cache-accounting flavour.
func ResolveCacheRead(kind cacheAccounting, known bool, c Counters) (uint64, bool) {
	if c.CacheReadTokens > 0 {
		return c.CacheReadTokens, true
	}
	// A write-only cache echo is not a cache read.
	if c.CacheCreationTokens > 0 && c.CachedTokens == c.CacheCreationTokens {
		return 0, true
	}
	if known && kind == cacheAccountingIndependent {
		if c.CacheCreationTokens == 0 && c.CachedTokens > 0 {
			return c.CachedTokens, true
		}
		if c.CachedTokens != 0 {
			return 0, false
		}
		return 0, true
	}
	if c.CachedTokens > 0 {
		return c.CachedTokens, true
	}
	return 0, true
}

func collectTTLCreationBuckets(w5m, w30m, w1h, w12h uint64, details *UsageCacheDetailsRecord) (out5m, out30m, out1h, out12h uint64) {
	out5m, out30m, out1h, out12h = w5m, w30m, w1h, w12h
	if details != nil {
		if out5m == 0 && details.Ephemeral5mInputTokens != nil {
			out5m = *details.Ephemeral5mInputTokens
		}
		if out30m == 0 && details.Ephemeral30mInputTokens != nil {
			out30m = *details.Ephemeral30mInputTokens
		}
		if out1h == 0 && details.Ephemeral1hInputTokens != nil {
			out1h = *details.Ephemeral1hInputTokens
		}
		if out12h == 0 && details.Ephemeral12hInputTokens != nil {
			out12h = *details.Ephemeral12hInputTokens
		}
		if details.ByTTL != nil {
			if out5m == 0 {
				out5m = details.ByTTL["5m"]
			}
			if out30m == 0 {
				out30m = details.ByTTL["30m"]
			}
			if out1h == 0 {
				out1h = details.ByTTL["1h"]
			}
			if out12h == 0 {
				out12h = details.ByTTL["12h"]
			}
		}
	}
	return out5m, out30m, out1h, out12h
}

func resolveTTLCreationBuckets(totalWrite, w5m, w30m, w1h, w12h uint64, details *UsageCacheDetailsRecord) (out5m, out30m, out1h, out12h uint64) {
	out5m, out30m, out1h, out12h = collectTTLCreationBuckets(w5m, w30m, w1h, w12h, details)
	// A reported aggregate bounds all TTL sub-buckets, including an explicit zero.
	sum := saturatingAdd(saturatingAdd(out5m, out30m), saturatingAdd(out1h, out12h))
	if sum > totalWrite {
		return 0, 0, 0, 0
	}
	return out5m, out30m, out1h, out12h
}

func canonicalCacheRateParts(a *CanonicalUsage) (numerator, denominator uint64, ok bool) {
	if a == nil || a.Status != AccountingStatusClassified || a.InputTotalTokens == 0 {
		return 0, 0, false
	}
	return a.CacheReadTokens, a.InputTotalTokens, true
}

// aggregateCacheRateParts extracts cache-rate numerator and denominator from
// aggregate Counters. When canonical accounting fields are present, only
// classified requests contribute (so mixed buckets do not drop known traffic or
// get diluted by unclassified traffic). Synthetic rows without canonical fields
// fall back to protocol classification for legacy aggregate rows.
func aggregateCacheRateParts(d Dimensions, c Counters) (numerator, denominator uint64, ok bool) {
	if c.CanonicalClassifiedRequests > 0 || c.CanonicalUnclassifiedRequests > 0 {
		if c.CanonicalInputTotalTokens == 0 {
			return 0, 0, false
		}
		return c.CanonicalCacheReadTokens, c.CanonicalInputTotalTokens, true
	}
	if kind, known := cacheAccountingForDimensions(d); known {
		return cacheRateParts(kind, c)
	}
	return 0, 0, false
}

// ResolveBillingLegs produces one BillingLeg per valid compaction/message iteration when
// present and valid; otherwise returns a single leg derived from NormalizeUsageAccounting.
func ResolveBillingLegs(u Usage) ([]BillingLeg, CanonicalUsage) {
	if legs, ok := canonicalLegsFromIterations(u); ok {
		agg := aggregateIterationCanonical(legs)
		return legs, agg
	}
	canonical := resolveUsageAccounting(u)
	return []BillingLeg{{
		Type:      firstNonEmpty(u.Operation, "request"),
		Model:     firstNonEmpty(u.Dimensions.ResponseModel, u.Dimensions.Model),
		Canonical: canonical,
	}}, canonical
}

func usageForDetail(d RequestDetail) Usage {
	counters := d.Counters
	if d.RawTokens != nil {
		counters = counters.withTokenTotals(*d.RawTokens)
	}
	accounting := d.Accounting
	if accounting != nil && !validCanonicalForUsage(*accounting, counters) {
		accounting = nil
	}
	return Usage{
		Dimensions:             d.Dimensions,
		Counters:               counters,
		RequestedAt:            d.Time,
		LatencyNS:              d.LatencyNS,
		TTFTNS:                 d.TTFTNS,
		Accounting:             accounting,
		Operation:              d.Operation,
		NonGenerate:            d.NonGenerate,
		EffectiveServiceTier:   d.EffectiveServiceTier,
		ResponseServiceTier:    d.ResponseServiceTier,
		UpstreamServiceTier:    d.UpstreamServiceTier,
		Speed:                  d.Speed,
		InferenceGeo:           d.InferenceGeo,
		CacheCreation5mTokens:  d.CacheCreation5mTokens,
		CacheCreation30mTokens: d.CacheCreation30mTokens,
		CacheCreation1hTokens:  d.CacheCreation1hTokens,
		CacheCreation12hTokens: d.CacheCreation12hTokens,
		Extended:               d.Extended,
	}
}

// ResolveBillingLegsForDetail produces billing legs from a persisted RequestDetail.
func ResolveBillingLegsForDetail(d RequestDetail) ([]BillingLeg, CanonicalUsage) {
	u := usageForDetail(d)
	if legs, ok := canonicalLegsFromIterations(u); ok {
		agg := aggregateIterationCanonical(legs)
		return legs, agg
	}
	if u.Accounting != nil && u.Accounting.Status != "" {
		return []BillingLeg{{
			Type:      firstNonEmpty(d.Operation, "request"),
			Model:     firstNonEmpty(d.ResponseModel, d.Model),
			Canonical: *u.Accounting,
		}}, *u.Accounting
	}
	canonical := resolveUsageAccounting(u)
	return []BillingLeg{{
		Type:      firstNonEmpty(d.Operation, "request"),
		Model:     firstNonEmpty(d.ResponseModel, d.Model),
		Canonical: canonical,
	}}, canonical
}

func validCanonicalPartition(a CanonicalUsage) bool {
	if a.Status != AccountingStatusClassified {
		return true
	}
	return a.InputTotalTokens == saturatingAdd(a.UncachedInputTokens, saturatingAdd(a.CacheReadTokens, a.CacheCreationTokens)) &&
		a.OutputTotalTokens == saturatingAdd(a.NonReasoningOutputTokens, a.ReasoningTokens) &&
		a.TotalTokens == saturatingAdd(a.InputTotalTokens, a.OutputTotalTokens) &&
		saturatingAdd(saturatingAdd(a.CacheCreation5mTokens, a.CacheCreation30mTokens), saturatingAdd(a.CacheCreation1hTokens, a.CacheCreation12hTokens)) <= a.CacheCreationTokens
}

// Persisted heuristic partitions must not erase a positive raw total. Explicit
// breakdowns and iterations retain their authority over the parent counters.
func validCanonicalForUsage(a CanonicalUsage, raw Counters) bool {
	return validCanonicalPartition(a) && !(a.Status == AccountingStatusClassified && a.TotalTokens == 0 && raw.TotalTokens > 0 && a.Mode != AccountingModeBreakdown && a.Mode != AccountingModeIterations)
}

func resolveUsageAccounting(u Usage) CanonicalUsage {
	if u.Extended != nil && len(u.Extended.Iterations) > 0 {
		return NormalizeUsageAccounting(u)
	}
	if u.Accounting != nil && u.Accounting.Status != "" && validCanonicalForUsage(*u.Accounting, u.Counters) {
		return *u.Accounting
	}
	return NormalizeUsageAccounting(u)
}

func canonicalLegsFromIterations(u Usage) ([]BillingLeg, bool) {
	if u.Extended == nil || len(u.Extended.Iterations) == 0 {
		return nil, false
	}
	legs := make([]BillingLeg, 0, len(u.Extended.Iterations))
	parentModel := firstNonEmpty(u.Dimensions.ResponseModel, u.Dimensions.Model)
	cacheKind, _, known := ClassifyProtocol(u.Dimensions)
	if !known {
		cacheKind = cacheAccountingIndependent
	}

	for _, it := range u.Extended.Iterations {
		if it.Invalid {
			return nil, false
		}
		if it.InputTokens == nil && it.OutputTokens == nil && it.CacheReadInputTokens == nil && it.CacheCreationInputTokens == nil {
			return nil, false
		}
		var inTok, outTok, thinkTok, cacheRead, cacheWrite uint64
		if it.InputTokens != nil {
			inTok = *it.InputTokens
		}
		if it.OutputTokens != nil {
			outTok = *it.OutputTokens
		}
		if it.ReasoningTokens != nil {
			thinkTok = *it.ReasoningTokens
		} else if it.ThinkingTokens != nil {
			thinkTok = *it.ThinkingTokens
		}
		if it.CacheReadInputTokens != nil {
			cacheRead = *it.CacheReadInputTokens
		}
		if it.CacheCreationInputTokens != nil {
			cacheWrite = *it.CacheCreationInputTokens
		}
		var w5m, w1h, w30m, w12h uint64
		if it.CacheCreation5mTokens != nil {
			w5m = *it.CacheCreation5mTokens
		}
		if it.CacheCreation1hTokens != nil {
			w1h = *it.CacheCreation1hTokens
		}
		w5m, w30m, w1h, w12h = collectTTLCreationBuckets(w5m, 0, w1h, 0, it.CacheCreation)
		if cacheWrite == 0 && (w5m > 0 || w30m > 0 || w1h > 0 || w12h > 0) {
			if it.CacheCreationInputTokens != nil {
				return nil, false
			}
			cacheWrite = saturatingAdd(saturatingAdd(w5m, w30m), saturatingAdd(w1h, w12h))
		}
		w5m, w30m, w1h, w12h = resolveTTLCreationBuckets(cacheWrite, w5m, w30m, w1h, w12h, nil)

		// Apply the resolved cache semantics separately to each billing leg.
		cacheIndependent := cacheKind == cacheAccountingIndependent
		uncached := inTok
		inputTotal := inTok
		if cacheIndependent {
			inputTotal = saturatingAdd(inTok, saturatingAdd(cacheRead, cacheWrite))
		} else {
			cacheSum := saturatingAdd(cacheRead, cacheWrite)
			if cacheSum > uncached {
				return nil, false
			}
			uncached -= cacheSum
		}
		if thinkTok > outTok {
			return nil, false
		}
		nonReasoning := outTok - thinkTok
		legCanonical := CanonicalUsage{
			Status:                    AccountingStatusClassified,
			Mode:                      AccountingModeIterations,
			CacheIncludedInInput:      boolPtr(!cacheIndependent),
			ReasoningIncludedInOutput: boolPtr(true),
			InputTotalTokens:          inputTotal,
			UncachedInputTokens:       uncached,
			CacheReadTokens:           cacheRead,
			CacheCreationTokens:       cacheWrite,
			CacheCreation5mTokens:     w5m,
			CacheCreation30mTokens:    w30m,
			CacheCreation1hTokens:     w1h,
			CacheCreation12hTokens:    w12h,
			OutputTotalTokens:         outTok,
			NonReasoningOutputTokens:  nonReasoning,
			ReasoningTokens:           thinkTok,
			TotalTokens:               saturatingAdd(inputTotal, outTok),
			HasIterations:             true,
		}
		legModel := firstNonEmpty(it.Model, parentModel)
		legs = append(legs, BillingLeg{
			Type:          firstNonEmpty(it.Type, "message"),
			Model:         legModel,
			ExplicitModel: strings.TrimSpace(it.Model) != "",
			Canonical:     legCanonical,
		})
	}
	return legs, len(legs) > 0
}

func aggregateIterationCanonical(legs []BillingLeg) CanonicalUsage {
	agg := CanonicalUsage{
		Status:                    AccountingStatusClassified,
		Mode:                      AccountingModeIterations,
		CacheIncludedInInput:      boolPtr(false),
		ReasoningIncludedInOutput: boolPtr(true),
		HasIterations:             true,
	}
	if len(legs) > 0 && legs[0].Canonical.CacheIncludedInInput != nil {
		agg.CacheIncludedInInput = boolPtr(*legs[0].Canonical.CacheIncludedInInput)
	}
	for _, leg := range legs {
		c := leg.Canonical
		agg.InputTotalTokens = saturatingAdd(agg.InputTotalTokens, c.InputTotalTokens)
		agg.UncachedInputTokens = saturatingAdd(agg.UncachedInputTokens, c.UncachedInputTokens)
		agg.CacheReadTokens = saturatingAdd(agg.CacheReadTokens, c.CacheReadTokens)
		agg.CacheCreationTokens = saturatingAdd(agg.CacheCreationTokens, c.CacheCreationTokens)
		agg.CacheCreation5mTokens = saturatingAdd(agg.CacheCreation5mTokens, c.CacheCreation5mTokens)
		agg.CacheCreation30mTokens = saturatingAdd(agg.CacheCreation30mTokens, c.CacheCreation30mTokens)
		agg.CacheCreation1hTokens = saturatingAdd(agg.CacheCreation1hTokens, c.CacheCreation1hTokens)
		agg.CacheCreation12hTokens = saturatingAdd(agg.CacheCreation12hTokens, c.CacheCreation12hTokens)
		agg.OutputTotalTokens = saturatingAdd(agg.OutputTotalTokens, c.OutputTotalTokens)
		agg.NonReasoningOutputTokens = saturatingAdd(agg.NonReasoningOutputTokens, c.NonReasoningOutputTokens)
		agg.ReasoningTokens = saturatingAdd(agg.ReasoningTokens, c.ReasoningTokens)
		agg.TotalTokens = saturatingAdd(agg.TotalTokens, c.TotalTokens)
	}
	return agg
}

// NormalizeUsageAccounting converts raw upstream counters into non-overlapping CanonicalUsage
// via the tiered classification order:
// 1. Complete compaction iterations
// 2. Valid complete TokenBreakdown (SchemaVersion >= 2)
// 3. Known protocol classification (ClassifyProtocol)
// 4. Unknown protocol 4-way algebraic uniqueness solver against explicit TotalTokens
// 5. Fallback unclassified when ambiguous or unprovable
func NormalizeUsageAccounting(u Usage) CanonicalUsage {
	if legs, ok := canonicalLegsFromIterations(u); ok {
		return aggregateIterationCanonical(legs)
	}

	var details *UsageCacheDetailsRecord
	var tb *UsageTokenBreakdownRecord
	if u.Extended != nil {
		details = u.Extended.CacheDetails
		tb = u.Extended.TokenBreakdown
	}

	if tb != nil && tb.SchemaVersion >= 2 && strings.EqualFold(tb.Quality, "complete") &&
		saturatingAdd(tb.Input.TotalTokens, tb.Output.TotalTokens) <= tb.TotalTokens {
		inputSum := saturatingAdd(tb.Input.UncachedTokens, saturatingAdd(tb.Input.CacheReadTokens, tb.Input.CacheWriteTokens))
		outputSum := saturatingAdd(tb.Output.NonReasoningTokens, tb.Output.ReasoningTokens)
		if inputSum == tb.Input.TotalTokens && outputSum == tb.Output.TotalTokens &&
			saturatingAdd(tb.Input.TotalTokens, tb.Output.TotalTokens) == tb.TotalTokens {
			w5m, w30m, w1h, w12h := resolveTTLCreationBuckets(
				tb.Input.CacheWriteTokens,
				u.CacheCreation5mTokens, u.CacheCreation30mTokens, u.CacheCreation1hTokens, u.CacheCreation12hTokens,
				details,
			)
			cacheIncluded := tb.Input.TotalTokens == u.Counters.InputTokens &&
				(tb.Input.CacheReadTokens > 0 || tb.Input.CacheWriteTokens > 0 || u.Counters.InputTokens == 0)
			if tb.Input.TotalTokens > u.Counters.InputTokens && u.Counters.InputTokens == tb.Input.UncachedTokens {
				cacheIncluded = false
			}
			reasoningIncluded := tb.Output.TotalTokens == u.Counters.OutputTokens
			if tb.Output.TotalTokens > u.Counters.OutputTokens && u.Counters.OutputTokens == tb.Output.NonReasoningTokens {
				reasoningIncluded = false
			}
			return CanonicalUsage{
				Status:                    AccountingStatusClassified,
				Mode:                      AccountingModeBreakdown,
				CacheIncludedInInput:      boolPtr(cacheIncluded),
				ReasoningIncludedInOutput: boolPtr(reasoningIncluded),
				InputTotalTokens:          tb.Input.TotalTokens,
				UncachedInputTokens:       tb.Input.UncachedTokens,
				CacheReadTokens:           tb.Input.CacheReadTokens,
				CacheCreationTokens:       tb.Input.CacheWriteTokens,
				CacheCreation5mTokens:     w5m,
				CacheCreation30mTokens:    w30m,
				CacheCreation1hTokens:     w1h,
				CacheCreation12hTokens:    w12h,
				OutputTotalTokens:         tb.Output.TotalTokens,
				NonReasoningOutputTokens:  tb.Output.NonReasoningTokens,
				ReasoningTokens:           tb.Output.ReasoningTokens,
				TotalTokens:               tb.TotalTokens,
			}
		}
	}

	c := u.Counters
	cacheKind, reasoningKind, known := ClassifyProtocol(u.Dimensions)
	if known {
		return canonicalForKnownHypothesis(u, details, c, cacheKind, reasoningKind)
	}

	// Unknown protocol: only classify if explicit TotalTokens mathematically proves a unique partitioning.
	if !u.explicitTotalTokens || c.TotalTokens == 0 {
		return CanonicalUsage{
			Status:             AccountingStatusUnclassified,
			Mode:               AccountingModeUnknown,
			TotalTokens:        c.TotalTokens,
			UnclassifiedTokens: c.TotalTokens,
		}
	}

	type hypothesis struct {
		cache     cacheAccounting
		reasoning reasoningTokenAccounting
	}
	candidates := []hypothesis{
		{cacheAccountingSubset, reasoningAccountingIncludedInOutput},
		{cacheAccountingSubset, reasoningAccountingSeparateFromOutput},
		{cacheAccountingIndependent, reasoningAccountingIncludedInOutput},
		{cacheAccountingIndependent, reasoningAccountingSeparateFromOutput},
	}

	var matched *CanonicalUsage
	for _, h := range candidates {
		cacheRead, okCache := ResolveCacheRead(h.cache, true, c)
		if !okCache {
			continue
		}
		cacheTotal := saturatingAdd(cacheRead, c.CacheCreationTokens)
		var inputTotal, uncachedInput uint64
		if h.cache == cacheAccountingSubset {
			if cacheTotal > c.InputTokens {
				continue
			}
			inputTotal = c.InputTokens
			uncachedInput = c.InputTokens - cacheTotal
		} else {
			uncachedInput = c.InputTokens
			inputTotal = saturatingAdd(c.InputTokens, cacheTotal)
		}

		var outputTotal, nonReasoning uint64
		if h.reasoning == reasoningAccountingIncludedInOutput {
			if c.ReasoningTokens > c.OutputTokens {
				continue
			}
			outputTotal = c.OutputTokens
			nonReasoning = c.OutputTokens - c.ReasoningTokens
		} else {
			nonReasoning = c.OutputTokens
			outputTotal = saturatingAdd(c.OutputTokens, c.ReasoningTokens)
		}

		if saturatingAdd(inputTotal, outputTotal) != c.TotalTokens {
			continue
		}

		w5m, w30m, w1h, w12h := resolveTTLCreationBuckets(
			c.CacheCreationTokens,
			u.CacheCreation5mTokens, u.CacheCreation30mTokens, u.CacheCreation1hTokens, u.CacheCreation12hTokens,
			details,
		)
		cand := CanonicalUsage{
			Status:                    AccountingStatusClassified,
			Mode:                      AccountingModeInferredUnique,
			CacheIncludedInInput:      boolPtr(h.cache == cacheAccountingSubset),
			ReasoningIncludedInOutput: boolPtr(h.reasoning == reasoningAccountingIncludedInOutput),
			InputTotalTokens:          inputTotal,
			UncachedInputTokens:       uncachedInput,
			CacheReadTokens:           cacheRead,
			CacheCreationTokens:       c.CacheCreationTokens,
			CacheCreation5mTokens:     w5m,
			CacheCreation30mTokens:    w30m,
			CacheCreation1hTokens:     w1h,
			CacheCreation12hTokens:    w12h,
			OutputTotalTokens:         outputTotal,
			NonReasoningOutputTokens:  nonReasoning,
			ReasoningTokens:           c.ReasoningTokens,
			TotalTokens:               c.TotalTokens,
		}
		if matched == nil {
			matched = &cand
			continue
		}
		// Accept multiple matching hypotheses ONLY when canonical billing buckets are identical.
		if !canonicalBucketsEqual(*matched, cand) {
			return CanonicalUsage{
				Status:             AccountingStatusUnclassified,
				Mode:               AccountingModeUnknown,
				TotalTokens:        c.TotalTokens,
				UnclassifiedTokens: c.TotalTokens,
			}
		}
	}

	if matched != nil {
		return *matched
	}

	return CanonicalUsage{
		Status:             AccountingStatusUnclassified,
		Mode:               AccountingModeUnknown,
		TotalTokens:        c.TotalTokens,
		UnclassifiedTokens: c.TotalTokens,
	}
}

func canonicalBucketsEqual(left, right CanonicalUsage) bool {
	return left.InputTotalTokens == right.InputTotalTokens &&
		left.UncachedInputTokens == right.UncachedInputTokens &&
		left.CacheReadTokens == right.CacheReadTokens &&
		left.CacheCreationTokens == right.CacheCreationTokens &&
		left.OutputTotalTokens == right.OutputTotalTokens &&
		left.NonReasoningOutputTokens == right.NonReasoningOutputTokens &&
		left.ReasoningTokens == right.ReasoningTokens &&
		left.TotalTokens == right.TotalTokens
}

func canonicalForKnownHypothesis(u Usage, details *UsageCacheDetailsRecord, c Counters, cacheKind cacheAccounting, reasoningKind reasoningTokenAccounting) CanonicalUsage {
	if c.TotalTokens > 0 && c.InputTokens == 0 && c.OutputTokens == 0 && c.ReasoningTokens == 0 && c.CacheReadTokens == 0 && c.CachedTokens == 0 && c.CacheCreationTokens == 0 {
		return CanonicalUsage{Status: AccountingStatusUnclassified, Mode: AccountingModeUnknown, TotalTokens: c.TotalTokens, UnclassifiedTokens: c.TotalTokens}
	}
	cacheRead, okCache := ResolveCacheRead(cacheKind, true, c)
	if !okCache {
		return CanonicalUsage{
			Status:             AccountingStatusInconsistent,
			Mode:               AccountingModeUnknown,
			TotalTokens:        c.TotalTokens,
			UnclassifiedTokens: c.TotalTokens,
		}
	}

	cacheTotal := saturatingAdd(cacheRead, c.CacheCreationTokens)
	var inputTotal, uncachedInput uint64
	if cacheKind == cacheAccountingSubset {
		if cacheTotal > c.InputTokens {
			return CanonicalUsage{
				Status:             AccountingStatusInconsistent,
				Mode:               AccountingModeUnknown,
				TotalTokens:        c.TotalTokens,
				UnclassifiedTokens: c.TotalTokens,
			}
		}
		inputTotal = c.InputTokens
		uncachedInput = c.InputTokens - cacheTotal
	} else {
		uncachedInput = c.InputTokens
		inputTotal = saturatingAdd(c.InputTokens, cacheTotal)
	}

	var outputTotal, nonReasoning uint64
	reasoning := c.ReasoningTokens
	status := AccountingStatusClassified
	var mode AccountingMode
	if reasoningKind == reasoningAccountingSeparateFromOutput {
		nonReasoning = c.OutputTokens
		outputTotal = saturatingAdd(c.OutputTokens, c.ReasoningTokens)
		mode = AccountingModeSubsetSeparateReasoning
	} else {
		if c.ReasoningTokens > c.OutputTokens {
			// Preserve total output; the invalid reasoning subset cannot be priced separately.
			outputTotal = c.OutputTokens
			nonReasoning = c.OutputTokens
			reasoning = 0
			status = AccountingStatusInconsistent
		} else {
			outputTotal = c.OutputTokens
			nonReasoning = c.OutputTokens - c.ReasoningTokens
		}
		if cacheKind == cacheAccountingIndependent {
			mode = AccountingModeIndependent
		} else {
			mode = AccountingModeSubsetIncludedReasoning
		}
	}

	w5m, w30m, w1h, w12h := resolveTTLCreationBuckets(
		c.CacheCreationTokens,
		u.CacheCreation5mTokens, u.CacheCreation30mTokens, u.CacheCreation1hTokens, u.CacheCreation12hTokens,
		details,
	)

	return CanonicalUsage{
		Status:                    status,
		Mode:                      mode,
		CacheIncludedInInput:      boolPtr(cacheKind == cacheAccountingSubset),
		ReasoningIncludedInOutput: boolPtr(reasoningKind == reasoningAccountingIncludedInOutput),
		InputTotalTokens:          inputTotal,
		UncachedInputTokens:       uncachedInput,
		CacheReadTokens:           cacheRead,
		CacheCreationTokens:       c.CacheCreationTokens,
		CacheCreation5mTokens:     w5m,
		CacheCreation30mTokens:    w30m,
		CacheCreation1hTokens:     w1h,
		CacheCreation12hTokens:    w12h,
		OutputTotalTokens:         outputTotal,
		NonReasoningOutputTokens:  nonReasoning,
		ReasoningTokens:           reasoning,
		TotalTokens:               saturatingAdd(inputTotal, outputTotal),
	}
}

func isFiniteFloat64(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// ResolveEffectiveServiceTier selects the authoritative billing service tier
// while keeping a legacy response speed value separate from the service tier.
func ResolveEffectiveServiceTier(requested, effective, response, upstream, speed string) string {
	norm := normalizeServiceTier
	speedNorm := norm(speed)
	respNorm := norm(response)
	if respNorm != "" && respNorm != "auto" && (speedNorm == "" || respNorm != speedNorm) {
		return respNorm
	}
	if upNorm := norm(upstream); upNorm != "" && upNorm != "auto" {
		return upNorm
	}
	if effNorm := norm(effective); effNorm != "" && effNorm != "auto" {
		return effNorm
	}
	if reqNorm := norm(requested); reqNorm != "" && reqNorm != "auto" {
		return reqNorm
	}
	return ""
}

func normalizeServiceTier(value string) string {
	switch value = strings.ToLower(strings.TrimSpace(value)); value {
	case "on_demand_priority":
		return "priority"
	case "on_demand_flex":
		return "flex"
	case "on_demand", "on_demand_standard":
		return "standard"
	default:
		return value
	}
}

func resolvedSpeedTier(d Dimensions, speed, response string) string {
	if value := strings.ToLower(strings.TrimSpace(speed)); value != "" {
		return value
	}
	cache, _, known := ClassifyProtocol(d)
	if value := strings.ToLower(strings.TrimSpace(response)); known && cache == cacheAccountingIndependent && (value == "fast" || value == "standard") {
		return value
	}
	return ""
}
