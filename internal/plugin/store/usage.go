package store

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
)

const (
	MaxDimensionRunes = 160
	MaxRawAPIKeyRunes = 4096
)

type Usage struct {
	Dimensions             Dimensions
	RequestedAt            time.Time
	LatencyNS              uint64
	TTFTNS                 uint64
	Counters               Counters
	AuthIndex              string          `json:"-"`
	BaseURL                string          `json:"-"`
	RawAPIKey              string          `json:"-"`
	Operation              string          `json:"operation,omitempty"`
	NonGenerate            bool            `json:"non_generate,omitempty"`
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

	// explicitTotalTokens records whether TotalTokens was supplied by the
	// upstream record rather than filled in by DecodeUsage.
	explicitTotalTokens bool
}

func DecodeUsage(raw []byte, now time.Time) (Usage, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return Usage{}, fmt.Errorf("decode usage record: %w", err)
	}

	requestedAt := firstTime(root, "RequestedAt", "requested_at")
	now = now.UTC()
	if requestedAt.IsZero() || requestedAt.After(now.Add(24*time.Hour)) {
		requestedAt = now
	} else {
		requestedAt = requestedAt.UTC()
	}

	failure := firstObject(root, "Failure", "failure")
	detail := firstObject(root, "Detail", "detail")
	inputTokens := firstInt64(detail, "InputTokens", "input_tokens")
	outputTokens := firstInt64(detail, "OutputTokens", "output_tokens")
	reasoningTokens := firstInt64(detail, "ReasoningTokens", "reasoning_tokens")
	cachedTokens := firstInt64(detail, "CachedTokens", "cached_tokens")
	cacheReadTokens := firstInt64(detail, "CacheReadTokens", "cache_read_tokens")
	cacheCreationTokens := firstInt64(detail, "CacheCreationTokens", "cache_creation_tokens")
	total := firstInt64(detail, "TotalTokens", "total_tokens")
	explicitTotalTokens := total > 0
	if total <= 0 {
		// Keep a provisional total for unknown protocols. Classified records replace
		// it below with the non-overlapping total after protocol normalization.
		total = saturatingInt64Sum(saturatingInt64Sum(inputTokens, outputTokens), reasoningTokens)
		if total == 0 {
			total = cachedTokens
		}
	}

	failed := firstBool(root, "Failed", "failed")
	provider := NormalizeDimension(firstString(root, "Provider", "provider"))
	executorType := NormalizeDimension(firstString(root, "ExecutorType", "executor_type"))
	authType := NormalizeDimension(firstString(root, "AuthType", "auth_type"))
	suppliedAPIKey := firstString(root, "APIKey", "api_key")
	rawAPIKey, keyErr := normalizeRawAPIKey(suppliedAPIKey)
	baseURL := SanitizeServiceURL(firstString(root, "BaseURL", "base_url"))

	operation := NormalizeDimension(strings.ToLower(firstString(root, "Operation", "operation")))
	generateVal, hasGenerate := firstBoolPresent(root, "Generate", "generate")
	nonGenerate := operation == "prewarm" || operation == "non_generate" || operation == "count_tokens" || operation == "counttokens" ||
		(hasGenerate && !generateVal && positiveUint(outputTokens) == 0 && positiveUint(reasoningTokens) == 0)
	if nonGenerate && operation == "" {
		operation = "non_generate"
	}

	effectiveServiceTier := NormalizeDimension(firstString(root, "EffectiveServiceTier", "effective_service_tier"))
	responseServiceTier := NormalizeDimension(firstString(root, "ResponseServiceTier", "response_service_tier"))
	if responseServiceTier == "" {
		responseServiceTier = NormalizeDimension(firstString(detail, "ResponseServiceTier", "response_service_tier"))
	}
	upstreamServiceTier := NormalizeDimension(firstString(detail, "UpstreamServiceTier", "upstream_service_tier"))
	speed := NormalizeDimension(firstString(detail, "Speed", "speed"))
	if speed == "" {
		speed = NormalizeDimension(firstString(root, "Speed", "speed"))
	}
	inferenceGeo := NormalizeDimension(firstString(detail, "InferenceGeo", "inference_geo"))

	extended := decodeUsageExtended(detail)
	w5m := positiveUint(firstInt64(detail, "CacheCreation5mTokens", "cache_creation_5m_tokens"))
	w30m := positiveUint(firstInt64(detail, "CacheCreation30mTokens", "cache_creation_30m_tokens"))
	w1h := positiveUint(firstInt64(detail, "CacheCreation1hTokens", "cache_creation_1h_tokens"))
	w12h := positiveUint(firstInt64(detail, "CacheCreation12hTokens", "cache_creation_12h_tokens"))
	var cacheDetails *UsageCacheDetailsRecord
	if extended != nil {
		cacheDetails = extended.CacheDetails
	}
	w5m, w30m, w1h, w12h = collectTTLCreationBuckets(w5m, w30m, w1h, w12h, cacheDetails)
	if _, supplied := firstInt64Present(detail, "CacheCreationTokens", "cache_creation_tokens"); !supplied {
		cacheCreationTokens = int64(min(uint64(^uint64(0)>>1), saturatingAdd(saturatingAdd(w5m, w30m), saturatingAdd(w1h, w12h))))
	}

	usage := Usage{
		Dimensions: Dimensions{
			Provider:        provider,
			ExecutorType:    executorType,
			Model:           NormalizeDimension(firstString(root, "Model", "model")),
			ResponseModel:   NormalizeDimension(firstString(root, "ResponseModel", "response_model")),
			Alias:           NormalizeDimension(firstString(root, "Alias", "alias")),
			Source:          safeUsageSource(firstString(root, "Source", "source"), suppliedAPIKey, provider, executorType, authType, baseURL),
			APIKey:          rawAPIKey,
			AuthType:        authType,
			ServiceTier:     NormalizeDimension(firstString(root, "ServiceTier", "service_tier")),
			ReasoningEffort: NormalizeDimension(firstString(root, "ReasoningEffort", "reasoning_effort")),
			Failed:          failed,
			FailureStatus:   clampStatus(firstInt64(failure, "StatusCode", "status_code")),
		},
		RequestedAt:            requestedAt,
		LatencyNS:              positiveDurationNS(root, "Latency", "latency", "latency_ns"),
		TTFTNS:                 positiveDurationNS(root, "TTFT", "ttft", "ttft_ns"),
		AuthIndex:              strings.TrimSpace(firstString(root, "AuthIndex", "auth_index")),
		BaseURL:                baseURL,
		RawAPIKey:              rawAPIKey,
		Operation:              operation,
		NonGenerate:            nonGenerate,
		EffectiveServiceTier:   effectiveServiceTier,
		ResponseServiceTier:    responseServiceTier,
		UpstreamServiceTier:    upstreamServiceTier,
		Speed:                  speed,
		InferenceGeo:           inferenceGeo,
		CacheCreation5mTokens:  w5m,
		CacheCreation30mTokens: w30m,
		CacheCreation1hTokens:  w1h,
		CacheCreation12hTokens: w12h,
		Extended:               extended,
		explicitTotalTokens:    explicitTotalTokens,
		Counters: Counters{
			Requests:            1,
			FailedRequests:      boolCount(failed),
			InputTokens:         positiveUint(inputTokens),
			OutputTokens:        positiveUint(outputTokens),
			ReasoningTokens:     positiveUint(reasoningTokens),
			CachedTokens:        positiveUint(cachedTokens),
			CacheReadTokens:     positiveUint(cacheReadTokens),
			CacheCreationTokens: positiveUint(cacheCreationTokens),
			TotalTokens:         positiveUint(total),
		},
	}
	if keyErr != nil {
		// Identity limits must not discard the request's accounting record.
		usage.Dimensions.APIKeyStatus = apikey.StatusIdentityMissing
	}
	usage.Speed = resolvedSpeedTier(usage.Dimensions, usage.Speed, usage.ResponseServiceTier)
	canonical := NormalizeUsageAccounting(usage)
	usage.Accounting = &canonical
	if !explicitTotalTokens && canonical.Status == AccountingStatusClassified {
		usage.Counters.TotalTokens = canonical.TotalTokens
	}
	return usage, nil
}

func safeUsageSource(rawSource, apiKey, provider, executorType, authType, baseURL string) string {
	source := strings.TrimSpace(rawSource)
	if safeURL := SanitizeServiceURL(source); safeURL != "" {
		return NormalizeDimension(safeURL)
	}

	// CLIProxyAPI currently uses the selected upstream API key itself as Source
	// for API-key credentials. Never persist that value. When the host exposes
	// the configured base_url, prefer it over the provider's public service URL
	// so relays and custom endpoints stay distinguishable.
	if IsAPIKeyAuth(authType) || sameSecret(source, apiKey) || LooksLikeCredential(source) {
		if safeURL := SanitizeServiceURL(baseURL); safeURL != "" {
			return NormalizeDimension(safeURL)
		}
		return NormalizeDimension(providerServiceAddress(provider, executorType))
	}
	return NormalizeDimension(source)
}

func canonicalUsageSource(dimensions Dimensions) string {
	return CanonicalUsageSourceWithIdentity(dimensions, "", "")
}

func CanonicalUsageSourceWithIdentity(dimensions Dimensions, authProvider, authAccount string) string {
	source := safeUsageSource(dimensions.Source, "", dimensions.Provider, dimensions.ExecutorType, dimensions.AuthType, "")
	if provider, account := DisplayAuthProvider(authProvider), SafeAuthAccount(authAccount); provider != "" && account != "" {
		return NormalizeDimension(provider + "-" + account)
	}
	if isOpenAICompatibleProvider(dimensions.Provider, dimensions.ExecutorType) {
		const prefix = "openai-compatible-"
		if strings.HasPrefix(strings.ToLower(source), prefix) {
			if name := NormalizeDimension(source[len(prefix):]); name != "" {
				return name
			}
		}
	}
	return source
}

func isOpenAICompatibleProvider(provider, executorType string) bool {
	provider = strings.ToLower(strings.TrimSpace(provider))
	executorType = strings.ToLower(strings.TrimSpace(executorType))
	return strings.HasPrefix(provider, "openai-compatible-") || provider == "openai-compatibility" || executorType == "openaicompatexecutor"
}
func SanitizeDimensionsSource(dimensions Dimensions) Dimensions {
	dimensions.Source = canonicalUsageSource(dimensions)
	return dimensions
}

func SanitizeServiceURL(value string) string {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return ""
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	return strings.TrimRight(parsed.String(), "/")
}

func IsAPIKeyAuth(value string) bool {
	normalized := strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(strings.TrimSpace(value)))
	return normalized == "apikey"
}

func sameSecret(left, right string) bool {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	return left != "" && right != "" && left == right
}

func LooksLikeCredential(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	lower := strings.ToLower(value)
	for _, prefix := range []string{
		"bearer ", "basic ", "token ", "apikey ", "api-key ", "api_key ",
		"sk-", "sk_", "xai-", "gsk_", "AIza", "key-", "sess-",
	} {
		if strings.HasPrefix(lower, strings.ToLower(prefix)) {
			return true
		}
	}
	if len(value) < 24 || strings.ContainsAny(value, " /\\:@") {
		return false
	}
	var letters, digits int
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
			letters++
		case r >= '0' && r <= '9':
			digits++
		case r == '-' || r == '_' || r == '.':
		default:
			return false
		}
	}
	return letters > 0 && digits > 0
}

func providerServiceAddress(provider, executorType string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	executorType = strings.ToLower(strings.TrimSpace(executorType))
	candidate := provider
	if candidate == "" {
		candidate = executorType
	}
	switch {
	case candidate == "openai", candidate == "codex", candidate == "openai-api":
		return "https://api.openai.com/v1"
	case candidate == "anthropic", candidate == "claude", candidate == "anthropic-api":
		return "https://api.anthropic.com"
	case candidate == "gemini", candidate == "gemini-interactions", candidate == "aistudio", candidate == "google":
		return "https://generativelanguage.googleapis.com"
	case candidate == "vertex", candidate == "gemini-vertex":
		return "https://aiplatform.googleapis.com"
	case candidate == "xai", candidate == "x-ai", candidate == "grok":
		return "https://api.x.ai/v1"
	case candidate == "kimi", candidate == "moonshot":
		return "https://api.kimi.com/coding"
	case candidate == "deepseek":
		return "https://api.deepseek.com"
	case candidate == "groq":
		return "https://api.groq.com/openai/v1"
	case candidate == "mistral":
		return "https://api.mistral.ai/v1"
	case candidate == "openrouter":
		return "https://openrouter.ai/api/v1"
	case candidate == "qwen", candidate == "dashscope", candidate == "alibaba":
		return "https://dashscope.aliyuncs.com/compatible-mode/v1"
	case candidate == "cohere":
		return "https://api.cohere.com"
	case candidate == "cerebras":
		return "https://api.cerebras.ai/v1"
	case candidate == "together", candidate == "togetherai":
		return "https://api.together.xyz/v1"
	case candidate == "siliconflow":
		return "https://api.siliconflow.cn/v1"
	}
	if provider != "" {
		return provider
	}
	if executorType != "" {
		return executorType
	}
	return ""
}

func firstObject(root map[string]json.RawMessage, keys ...string) map[string]json.RawMessage {
	for _, key := range keys {
		if value, ok := root[key]; ok {
			var result map[string]json.RawMessage
			if json.Unmarshal(value, &result) == nil {
				return result
			}
		}
	}
	return map[string]json.RawMessage{}
}

func firstString(root map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		if value, ok := root[key]; ok {
			var result string
			if json.Unmarshal(value, &result) == nil {
				return result
			}
		}
	}
	return ""
}

func firstBool(root map[string]json.RawMessage, keys ...string) bool {
	value, _ := firstBoolPresent(root, keys...)
	return value
}

func firstBoolPresent(root map[string]json.RawMessage, keys ...string) (bool, bool) {
	for _, key := range keys {
		if value, ok := root[key]; ok {
			var result bool
			if json.Unmarshal(value, &result) == nil {
				return result, true
			}
		}
	}
	return false, false
}

func firstUint64PtrPresent(root map[string]json.RawMessage, keys ...string) *uint64 {
	v, ok := firstInt64Present(root, keys...)
	if !ok {
		return nil
	}
	u := positiveUint(v)
	return &u
}

func firstFloat64PtrPresent(root map[string]json.RawMessage, keys ...string) *float64 {
	for _, key := range keys {
		value, ok := root[key]
		if !ok {
			continue
		}
		var result float64
		if json.Unmarshal(value, &result) == nil && isFiniteFloat64(result) {
			return &result
		}
	}
	return nil
}

func firstNonNegativeFloat64PtrPresent(root map[string]json.RawMessage, keys ...string) *float64 {
	ptr := firstFloat64PtrPresent(root, keys...)
	if ptr == nil || *ptr < 0 {
		return nil
	}
	return ptr
}

func firstUint64Map(root map[string]json.RawMessage, keys ...string) map[string]uint64 {
	obj := firstObject(root, keys...)
	if len(obj) == 0 {
		return nil
	}
	out := make(map[string]uint64, len(obj))
	for k, raw := range obj {
		var val int64
		if json.Unmarshal(raw, &val) == nil && val >= 0 {
			out[k] = uint64(val)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func firstArrayObjects(root map[string]json.RawMessage, keys ...string) []map[string]json.RawMessage {
	for _, key := range keys {
		raw, ok := root[key]
		if !ok {
			continue
		}
		var items []map[string]json.RawMessage
		if json.Unmarshal(raw, &items) == nil && len(items) > 0 {
			return items
		}
	}
	return nil
}

func normalizeRawAPIKey(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if !utf8.ValidString(value) {
		value = strings.ToValidUTF8(value, "")
	}
	if utf8.RuneCountInString(value) > MaxRawAPIKeyRunes {
		return "", fmt.Errorf("api_key exceeds %d runes", MaxRawAPIKeyRunes)
	}
	return value, nil
}

func decodeUsageExtended(detail map[string]json.RawMessage) *UsageExtended {
	if len(detail) == 0 {
		return nil
	}
	var ext UsageExtended
	var hasAny bool

	modalities := &UsageModalityCounters{
		TextInputTokens:          firstUint64PtrPresent(detail, "TextInputTokens", "text_input_tokens"),
		ImageInputTokens:         firstUint64PtrPresent(detail, "ImageInputTokens", "image_input_tokens"),
		AudioInputTokens:         firstUint64PtrPresent(detail, "AudioInputTokens", "audio_input_tokens"),
		VideoInputTokens:         firstUint64PtrPresent(detail, "VideoInputTokens", "video_input_tokens"),
		FileInputTokens:          firstUint64PtrPresent(detail, "FileInputTokens", "file_input_tokens"),
		CachedTextTokens:         firstUint64PtrPresent(detail, "CachedTextTokens", "cached_text_tokens"),
		CachedImageTokens:        firstUint64PtrPresent(detail, "CachedImageTokens", "cached_image_tokens"),
		CachedAudioTokens:        firstUint64PtrPresent(detail, "CachedAudioTokens", "cached_audio_tokens"),
		TextOutputTokens:         firstUint64PtrPresent(detail, "TextOutputTokens", "text_output_tokens"),
		ImageOutputTokens:        firstUint64PtrPresent(detail, "ImageOutputTokens", "image_output_tokens"),
		AudioOutputTokens:        firstUint64PtrPresent(detail, "AudioOutputTokens", "audio_output_tokens"),
		AcceptedPredictionTokens: firstUint64PtrPresent(detail, "AcceptedPredictionTokens", "accepted_prediction_tokens"),
		RejectedPredictionTokens: firstUint64PtrPresent(detail, "RejectedPredictionTokens", "rejected_prediction_tokens"),
	}
	if modalities.TextInputTokens != nil || modalities.ImageInputTokens != nil || modalities.AudioInputTokens != nil ||
		modalities.VideoInputTokens != nil || modalities.FileInputTokens != nil || modalities.CachedTextTokens != nil ||
		modalities.CachedImageTokens != nil || modalities.CachedAudioTokens != nil || modalities.TextOutputTokens != nil ||
		modalities.ImageOutputTokens != nil || modalities.AudioOutputTokens != nil ||
		modalities.AcceptedPredictionTokens != nil || modalities.RejectedPredictionTokens != nil {
		ext.Modalities = modalities
		hasAny = true
	}

	if cdObj := firstObject(detail, "CacheDetails", "cache_details"); len(cdObj) > 0 {
		if cd := decodeCacheDetailsObject(cdObj); cd != nil {
			ext.CacheDetails = cd
			hasAny = true
		}
	}

	if mcObj := firstObject(detail, "MediaCounts", "media_counts"); len(mcObj) > 0 {
		mc := &UsageMediaCountsRecord{
			PromptMedia:     firstUint64PtrPresent(mcObj, "PromptMedia", "prompt_media"),
			CompletionMedia: firstUint64PtrPresent(mcObj, "CompletionMedia", "completion_media"),
			PromptAudio:     firstUint64PtrPresent(mcObj, "PromptAudio", "prompt_audio"),
			AudioSeconds:    firstNonNegativeFloat64PtrPresent(mcObj, "AudioSeconds", "audio_seconds"),
		}
		if mc.PromptMedia != nil || mc.CompletionMedia != nil || mc.PromptAudio != nil || mc.AudioSeconds != nil {
			ext.MediaCounts = mc
			hasAny = true
		}
	}

	if tdObj := firstObject(detail, "ToolUsageDetails", "tool_usage_details"); len(tdObj) > 0 {
		td := &UsageToolDetailsRecord{
			WebSearchCalls:         firstUint64PtrPresent(tdObj, "WebSearchCalls", "web_search_calls"),
			WebSearchQueries:       firstUint64PtrPresent(tdObj, "WebSearchQueries", "web_search_queries"),
			WebFetchCalls:          firstUint64PtrPresent(tdObj, "WebFetchCalls", "web_fetch_calls"),
			NumSearchResults:       firstUint64PtrPresent(tdObj, "NumSearchResults", "num_search_results"),
			NumSourcesUsed:         firstUint64PtrPresent(tdObj, "NumSourcesUsed", "num_sources_used"),
			NumServerSideToolsUsed: firstUint64PtrPresent(tdObj, "NumServerSideToolsUsed", "num_server_side_tools_used"),
			ToolCallsRequested:     firstUint64PtrPresent(tdObj, "ToolCallsRequested", "tool_calls_requested"),
			ToolCallsExecuted:      firstUint64PtrPresent(tdObj, "ToolCallsExecuted", "tool_calls_executed"),
			XSearchCalls:           firstUint64PtrPresent(tdObj, "XSearchCalls", "x_search_calls"),
			XPostsFetched:          firstUint64PtrPresent(tdObj, "XPostsFetched", "x_posts_fetched"),
			XUsersFetched:          firstUint64PtrPresent(tdObj, "XUsersFetched", "x_users_fetched"),
			CodeExecutionCalls:     firstUint64PtrPresent(tdObj, "CodeExecutionCalls", "code_execution_calls"),
			FileSearchCalls:        firstUint64PtrPresent(tdObj, "FileSearchCalls", "file_search_calls"),
			MCPCalls:               firstUint64PtrPresent(tdObj, "MCPCalls", "mcp_calls"),
			DocumentSearchCalls:    firstUint64PtrPresent(tdObj, "DocumentSearchCalls", "document_search_calls"),
			ImageGenerationCalls:   firstUint64PtrPresent(tdObj, "ImageGenerationCalls", "image_generation_calls"),
			Extra:                  firstUint64Map(tdObj, "Extra", "extra"),
		}
		if td.WebSearchCalls != nil || td.WebSearchQueries != nil || td.WebFetchCalls != nil ||
			td.NumSearchResults != nil || td.NumSourcesUsed != nil || td.NumServerSideToolsUsed != nil ||
			td.ToolCallsRequested != nil || td.ToolCallsExecuted != nil || td.XSearchCalls != nil ||
			td.XPostsFetched != nil || td.XUsersFetched != nil || td.CodeExecutionCalls != nil ||
			td.FileSearchCalls != nil || td.MCPCalls != nil || td.DocumentSearchCalls != nil ||
			td.ImageGenerationCalls != nil || len(td.Extra) > 0 {
			ext.ToolUsageDetails = td
			hasAny = true
		}
	}

	if ws := firstUint64PtrPresent(detail, "WebSearchRequests", "web_search_requests"); ws != nil {
		ext.WebSearchRequests = ws
		hasAny = true
	}
	if ic := firstUint64PtrPresent(detail, "ImageCount", "image_count"); ic != nil {
		ext.ImageCount = ic
		hasAny = true
	}

	if mItems := firstArrayObjects(detail, "Measurements", "measurements"); len(mItems) > 0 {
		measurements := make([]UsageMeasurementRecord, 0, len(mItems))
		for _, item := range mItems {
			name := NormalizeDimension(firstString(item, "Name", "name"))
			val := firstFloat64PtrPresent(item, "Value", "value")
			if name == "" && val == nil {
				continue
			}
			measurements = append(measurements, UsageMeasurementRecord{
				Name:  name,
				Value: val,
				Unit:  NormalizeDimension(firstString(item, "Unit", "unit")),
			})
		}
		if len(measurements) > 0 {
			ext.Measurements = measurements
			hasAny = true
		}
	}

	if tbObj := firstObject(detail, "TokenBreakdown", "token_breakdown"); len(tbObj) > 0 {
		schemaVer := firstInt64(tbObj, "SchemaVersion", "schema_version")
		quality := NormalizeDimension(firstString(tbObj, "Quality", "quality"))
		tbTotal, okTotal := firstInt64Present(tbObj, "TotalTokens", "total_tokens")
		inObj := firstObject(tbObj, "Input", "input")
		outObj := firstObject(tbObj, "Output", "output")
		if schemaVer > 0 && okTotal && tbTotal >= 0 && len(inObj) > 0 && len(outObj) > 0 {
			tb := &UsageTokenBreakdownRecord{
				SchemaVersion: int(schemaVer),
				Quality:       quality,
				TotalTokens:   positiveUint(tbTotal),
				Input: UsageTokenInputBreakdownRecord{
					TotalTokens:      positiveUint(firstInt64(inObj, "TotalTokens", "total_tokens")),
					UncachedTokens:   positiveUint(firstInt64(inObj, "UncachedTokens", "uncached_tokens")),
					CacheReadTokens:  positiveUint(firstInt64(inObj, "CacheReadTokens", "cache_read_tokens")),
					CacheWriteTokens: positiveUint(firstInt64(inObj, "CacheWriteTokens", "cache_write_tokens")),
				},
				Output: UsageTokenOutputBreakdownRecord{
					TotalTokens:        positiveUint(firstInt64(outObj, "TotalTokens", "total_tokens")),
					NonReasoningTokens: positiveUint(firstInt64(outObj, "NonReasoningTokens", "non_reasoning_tokens")),
					ReasoningTokens:    positiveUint(firstInt64(outObj, "ReasoningTokens", "reasoning_tokens")),
				},
				UnclassifiedTokens: positiveUint(firstInt64(tbObj, "UnclassifiedTokens", "unclassified_tokens")),
			}
			ext.TokenBreakdown = tb
			hasAny = true
		}
	}

	if itItems := firstArrayObjects(detail, "Iterations", "iterations"); len(itItems) > 0 {
		iters := make([]UsageIterationRecord, 0, len(itItems))
		for _, item := range itItems {
			inRaw, hasIn := firstInt64Present(item, "InputTokens", "input_tokens")
			outRaw, hasOut := firstInt64Present(item, "OutputTokens", "output_tokens")
			thinkRaw, hasThink := firstInt64Present(item, "ThinkingTokens", "thinking_tokens")
			reasonRaw, hasReason := firstInt64Present(item, "ReasoningTokens", "reasoning_tokens")
			crRaw, hasCR := firstInt64Present(item, "CacheReadInputTokens", "cache_read_input_tokens")
			cwRaw, hasCW := firstInt64Present(item, "CacheCreationInputTokens", "cache_creation_input_tokens")
			invalid := (hasIn && inRaw < 0) || (hasOut && outRaw < 0) || (hasThink && thinkRaw < 0) ||
				(hasReason && reasonRaw < 0) || (hasCR && crRaw < 0) || (hasCW && cwRaw < 0)

			rec := UsageIterationRecord{
				Type:                     NormalizeDimension(firstString(item, "Type", "type")),
				Model:                    NormalizeDimension(firstString(item, "Model", "model")),
				InputTokens:              firstUint64PtrPresent(item, "InputTokens", "input_tokens"),
				OutputTokens:             firstUint64PtrPresent(item, "OutputTokens", "output_tokens"),
				ThinkingTokens:           firstUint64PtrPresent(item, "ThinkingTokens", "thinking_tokens"),
				ReasoningTokens:          firstUint64PtrPresent(item, "ReasoningTokens", "reasoning_tokens"),
				CacheReadInputTokens:     firstUint64PtrPresent(item, "CacheReadInputTokens", "cache_read_input_tokens"),
				CacheCreationInputTokens: firstUint64PtrPresent(item, "CacheCreationInputTokens", "cache_creation_input_tokens"),
				CacheCreation5mTokens:    firstUint64PtrPresent(item, "CacheCreation5mTokens", "cache_creation_5m_tokens"),
				CacheCreation1hTokens:    firstUint64PtrPresent(item, "CacheCreation1hTokens", "cache_creation_1h_tokens"),
				Invalid:                  invalid,
			}
			if ccObj := firstObject(item, "CacheCreation", "cache_creation"); len(ccObj) > 0 {
				rec.CacheCreation = decodeCacheDetailsObject(ccObj)
			}
			iters = append(iters, rec)
		}
		if len(iters) > 0 {
			ext.Iterations = iters
			hasAny = true
		}
	}

	if cdObj := firstObject(detail, "CostDetails", "cost_details"); len(cdObj) > 0 {
		ticksRaw, hasTicks := firstInt64Present(cdObj, "CostInUSDTicks", "cost_in_usd_ticks")
		var ticksPtr *int64
		if hasTicks && ticksRaw >= 0 {
			v := ticksRaw
			ticksPtr = &v
		}
		var isBYOK *bool
		if b, ok := firstBoolPresent(cdObj, "IsBYOK", "is_byok"); ok {
			isBYOK = boolPtr(b)
		}
		cd := &UsageCostDetailsRecord{
			Cost:                             firstNonNegativeFloat64PtrPresent(cdObj, "Cost", "cost"),
			CostInUSDTicks:                   ticksPtr,
			IsBYOK:                           isBYOK,
			UpstreamInferenceCost:            firstNonNegativeFloat64PtrPresent(cdObj, "UpstreamInferenceCost", "upstream_inference_cost"),
			UpstreamInferencePromptCost:      firstNonNegativeFloat64PtrPresent(cdObj, "UpstreamInferencePromptCost", "upstream_inference_prompt_cost"),
			UpstreamInferenceCompletionsCost: firstNonNegativeFloat64PtrPresent(cdObj, "UpstreamInferenceCompletionsCost", "upstream_inference_completions_cost"),
		}
		if cd.Cost != nil || cd.CostInUSDTicks != nil || cd.IsBYOK != nil ||
			cd.UpstreamInferenceCost != nil || cd.UpstreamInferencePromptCost != nil || cd.UpstreamInferenceCompletionsCost != nil {
			ext.CostDetails = cd
			hasAny = true
		}
	}

	if !hasAny {
		return nil
	}
	return &ext
}

func decodeCacheDetailsObject(cdObj map[string]json.RawMessage) *UsageCacheDetailsRecord {
	cd := &UsageCacheDetailsRecord{
		Mode:                    NormalizeDimension(firstString(cdObj, "Mode", "mode")),
		TTL:                     NormalizeDimension(firstString(cdObj, "TTL", "ttl")),
		Retention:               NormalizeDimension(firstString(cdObj, "Retention", "retention")),
		Ephemeral5mInputTokens:  firstUint64PtrPresent(cdObj, "Ephemeral5mInputTokens", "ephemeral_5m_input_tokens"),
		Ephemeral30mInputTokens: firstUint64PtrPresent(cdObj, "Ephemeral30mInputTokens", "ephemeral_30m_input_tokens"),
		Ephemeral1hInputTokens:  firstUint64PtrPresent(cdObj, "Ephemeral1hInputTokens", "ephemeral_1h_input_tokens"),
		Ephemeral12hInputTokens: firstUint64PtrPresent(cdObj, "Ephemeral12hInputTokens", "ephemeral_12h_input_tokens"),
		ByTTL:                   firstUint64Map(cdObj, "ByTTL", "by_ttl"),
	}
	if cd.Mode == "" && cd.TTL == "" && cd.Retention == "" &&
		cd.Ephemeral5mInputTokens == nil && cd.Ephemeral30mInputTokens == nil &&
		cd.Ephemeral1hInputTokens == nil && cd.Ephemeral12hInputTokens == nil && len(cd.ByTTL) == 0 {
		return nil
	}
	return cd
}

func firstInt64(root map[string]json.RawMessage, keys ...string) int64 {
	value, _ := firstInt64Present(root, keys...)
	return value
}

func firstInt64Present(root map[string]json.RawMessage, keys ...string) (int64, bool) {
	for _, key := range keys {
		value, ok := root[key]
		if !ok {
			continue
		}
		var result int64
		if json.Unmarshal(value, &result) == nil {
			return result, true
		}
	}
	return 0, false
}

func firstTime(root map[string]json.RawMessage, keys ...string) time.Time {
	for _, key := range keys {
		if value, ok := root[key]; ok {
			var result time.Time
			if json.Unmarshal(value, &result) == nil {
				return result
			}
		}
	}
	return time.Time{}
}

func positiveDurationNS(root map[string]json.RawMessage, keys ...string) uint64 {
	for _, key := range keys {
		value, ok := root[key]
		if !ok {
			continue
		}
		var numeric int64
		if json.Unmarshal(value, &numeric) == nil {
			return positiveUint(numeric)
		}
		var text string
		if json.Unmarshal(value, &text) == nil {
			if duration, err := time.ParseDuration(text); err == nil && duration > 0 {
				return uint64(duration)
			}
		}
	}
	return 0
}

func NormalizeDimension(value string) string {
	value = strings.TrimSpace(value)
	if !utf8.ValidString(value) {
		value = strings.ToValidUTF8(value, "�")
	}
	runes := []rune(value)
	if len(runes) > MaxDimensionRunes {
		value = string(runes[:MaxDimensionRunes])
	}
	return value
}

func positiveUint(value int64) uint64 {
	if value <= 0 {
		return 0
	}
	return uint64(value)
}

func boolCount(value bool) uint64 {
	if value {
		return 1
	}
	return 0
}

func clampStatus(value int64) int {
	if value < 0 || value > 999 {
		return 0
	}
	return int(value)
}

func saturatingInt64Sum(left, right int64) int64 {
	if left <= 0 {
		left = 0
	}
	if right <= 0 {
		right = 0
	}
	if left > int64(^uint64(0)>>1)-right {
		return int64(^uint64(0) >> 1)
	}
	return left + right
}

func DisplayAuthProvider(value string) string {
	value = NormalizeDimension(value)
	switch strings.ToLower(value) {
	case "codex":
		return "Codex"
	case "antigravity":
		return "Antigravity"
	case "xai", "x-ai", "grok":
		return "Grok"
	default:
		return value
	}
}

func SafeAuthAccount(value string) string {
	value = NormalizeDimension(value)
	if LooksLikeCredential(value) {
		return ""
	}
	return value
}
