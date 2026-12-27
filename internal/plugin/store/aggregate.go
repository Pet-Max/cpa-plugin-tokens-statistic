package store

import (
	"cmp"
	"fmt"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

// LegacyUntitledModelName is retained only to accept old API filters and legacy
// price-book entries; it is not emitted in new statistics responses.
const LegacyUntitledModelName = "未标记模型"

// untitledModelFilter is the locale-independent filter value for records
// without a model name. The dashboard sends it instead of the localized
// presentation label (e.g. "Unnamed model"), which ModelFilterMatches would
// never find in the stored dimensions.
const untitledModelFilter = "__untitled__"

type Dimensions struct {
	Provider         string `json:"provider"`
	ExecutorType     string `json:"executor_type"`
	Model            string `json:"model"`
	ResponseModel    string `json:"response_model,omitempty"`
	Alias            string `json:"alias"`
	Source           string `json:"source"`
	APIKey           string `json:"api_key,omitempty"`
	APIKeyHash       string `json:"api_key_hash,omitempty"`
	APIKeyGeneration uint64 `json:"api_key_generation,omitempty"`
	APIKeyRef        string `json:"api_key_ref,omitempty"`
	APIKeyStatus     string `json:"api_key_status,omitempty"`
	AuthType         string `json:"auth_type"`
	ServiceTier      string `json:"service_tier"`
	ReasoningEffort  string `json:"reasoning_effort"`
	Failed           bool   `json:"failed"`
	FailureStatus    int    `json:"failure_status"`
}

// GroupSpec selects which dimension fields participate in the dimension-row
// group identity. Model is always part of the identity; fields switched off
// are zeroed so rows that differ only by them merge into one row. This backs
// the dashboard's pivot semantics: visible dimension columns split rows,
// hidden ones merge them.
type GroupSpec struct {
	alias           bool
	responseModel   bool
	provider        bool
	source          bool
	executorType    bool
	authType        bool
	serviceTier     bool
	reasoningEffort bool
	apiKey          bool
}

// allGroupFields enables every toggleable group field, matching the grouping
// semantics of a dashboard that shows every dimension column.
func allGroupFields() GroupSpec {
	return GroupSpec{alias: true, responseModel: true, provider: true, source: true, executorType: true, authType: true, serviceTier: true, reasoningEffort: true, apiKey: true}
}

// ParseGroupSpec builds a GroupSpec from the dashboard's group_by query
// parameter: a comma-separated list of dimension field names. Unknown names
// are rejected so a stale client cannot silently change grouping semantics.
// An empty list selects every group field, matching the default dashboard
// view where every dimension column is visible.
func ParseGroupSpec(values []string) (GroupSpec, error) {
	spec := GroupSpec{}
	seen := false
	for _, raw := range values {
		for _, name := range strings.Split(raw, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			seen = true
			switch name {
			case "model":
				// The anchor column is always part of the identity; the
				// dashboard sends it to express "group by model only".
			case "alias":
				spec.alias = true
			case "response_model":
				spec.responseModel = true
			case "provider":
				spec.provider = true
			case "source":
				spec.source = true
			case "executor_type":
				spec.executorType = true
			case "auth_type":
				spec.authType = true
			case "service_tier":
				spec.serviceTier = true
			case "reasoning_effort":
				spec.reasoningEffort = true
			case "api_key":
				spec.apiKey = true
			default:
				return GroupSpec{}, errs.WithStatus(400, "unsupported group_by field %q", name)
			}
		}
	}
	if !seen {
		return allGroupFields(), nil
	}
	return spec, nil
}

// groupIdentity zeroes failure-only fields and any group field switched off
// by spec so rows that differ only by those fields merge into one dimension
// row. Failure counts stay visible through Counters.FailedRequests, and
// per-request failure details and upstream response models remain available
// on the /requests endpoint. response_model participates as reported:
// unreported records keep an empty value and surface as their own row, which
// the dashboard renders as an "—"-marked row until the records age out.
func groupIdentity(dimensions Dimensions, spec GroupSpec) Dimensions {
	dimensions.Failed = false
	dimensions.FailureStatus = 0
	if !spec.responseModel {
		dimensions.ResponseModel = ""
	}
	if !spec.alias {
		dimensions.Alias = ""
	}
	if !spec.provider {
		dimensions.Provider = ""
	}
	if !spec.source {
		dimensions.Source = ""
	}
	if !spec.executorType {
		dimensions.ExecutorType = ""
	}
	if !spec.authType {
		dimensions.AuthType = ""
	}
	if !spec.serviceTier {
		dimensions.ServiceTier = ""
	}
	if !spec.reasoningEffort {
		dimensions.ReasoningEffort = ""
	}
	if !spec.apiKey {
		dimensions.APIKey = ""
		dimensions.APIKeyHash = ""
		dimensions.APIKeyGeneration = 0
		dimensions.APIKeyRef = ""
		dimensions.APIKeyStatus = ""
	}
	return dimensions
}

// Filter scopes every analytics surface to the same persisted dimensions.
// Empty fields intentionally mean no restriction, which preserves legacy callers.
type Filter struct {
	Source           string
	APIKeyHash       string
	APIKeyGeneration uint64
	APIKeyRefSet     string
	Model            string
	ModelKind        ModelKind
}

// withoutModel drops the model filter, kind included, for the catalogs that
// list what exists regardless of the selected model.
func (f Filter) withoutModel() Filter {
	f.Model, f.ModelKind = "", ""
	return f
}

func newUsageFilter(source, apiKeyIdentity string) Filter {
	if apiKeyIdentity == "" {
		return Filter{Source: NormalizeDimension(source)}
	}
	return NewFilterFromIdentities(source, []string{apiKeyIdentity})
}

func NewFilterFromIdentities(source string, identities []string) Filter {
	filter := Filter{Source: NormalizeDimension(source)}
	seen := make(map[string]struct{})
	refs := make([]string, 0, len(identities))
	for _, identity := range identities {
		identity = NormalizeDimension(identity)
		if identity == "" {
			continue
		}
		if generation, hash, ok := apikey.ParseRef(identity); ok {
			ref := apikey.Ref(generation, hash)
			if _, exists := seen[ref]; exists {
				continue
			}
			seen[ref] = struct{}{}
			refs = append(refs, ref)
			continue
		}
		filter.APIKeyHash = identity
	}
	if len(refs) > 0 {
		sort.Strings(refs)
		filter.APIKeyRefSet = strings.Join(refs, "\n")
	}
	return filter
}

func (f Filter) matches(dimensions Dimensions) bool {
	if f.Source != "" && dimensions.Source != f.Source {
		return false
	}
	if (f.Model != "" || f.ModelKind != "") && !f.ModelKind.matches(f.Model, dimensions.Model) {
		return false
	}
	if f.APIKeyRefSet != "" {
		ref := apikey.Ref(dimensions.APIKeyGeneration, dimensions.APIKeyHash)
		if ref == "" {
			return false
		}
		for _, candidate := range strings.Split(f.APIKeyRefSet, "\n") {
			if candidate == ref {
				return true
			}
		}
		return false
	}
	return (f.APIKeyHash == "" || dimensions.APIKeyHash == f.APIKeyHash) &&
		(f.APIKeyGeneration == 0 || dimensions.APIKeyGeneration == f.APIKeyGeneration)
}

func (d *Dimensions) Redact() {
	d.APIKey = ""
	d.APIKeyHash = ""
	d.APIKeyGeneration = 0
	d.APIKeyRef = ""
	d.APIKeyStatus = ""
}

func (d *Dimensions) Reveal(decrypt DecryptFunc) {
	if d.APIKeyHash == "" || d.APIKeyGeneration == 0 {
		return
	}
	d.APIKeyRef = apikey.Ref(d.APIKeyGeneration, d.APIKeyHash)
	plaintext, status := decrypt(d.APIKey, d.APIKeyHash, d.APIKeyGeneration)
	d.APIKey = plaintext
	d.APIKeyStatus = status
}

type ScopeCounters struct {
	DisplayTokens                 *TokenTotals `json:"display_tokens,omitempty"`
	Requests                      uint64       `json:"requests,omitempty"`
	FailedRequests                uint64       `json:"failed_requests,omitempty"`
	InputTokens                   uint64       `json:"input_tokens,omitempty"`
	OutputTokens                  uint64       `json:"output_tokens,omitempty"`
	ReasoningTokens               uint64       `json:"reasoning_tokens,omitempty"`
	CachedTokens                  uint64       `json:"cached_tokens,omitempty"`
	CacheReadTokens               uint64       `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens           uint64       `json:"cache_creation_tokens,omitempty"`
	TotalTokens                   uint64       `json:"total_tokens,omitempty"`
	TotalLatencyNS                uint64       `json:"total_latency_ns,omitempty"`
	TotalTTFTNS                   uint64       `json:"total_ttft_ns,omitempty"`
	LatencySamples                uint64       `json:"latency_samples,omitempty"`
	TTFTSamples                   uint64       `json:"ttft_samples,omitempty"`
	CanonicalClassifiedRequests   uint64       `json:"canonical_classified_requests,omitempty"`
	CanonicalUnclassifiedRequests uint64       `json:"canonical_unclassified_requests,omitempty"`
	CanonicalUncachedInputTokens  uint64       `json:"canonical_uncached_input_tokens,omitempty"`
	CanonicalInputTotalTokens     uint64       `json:"canonical_input_total_tokens,omitempty"`
	CanonicalCacheReadTokens      uint64       `json:"canonical_cache_read_tokens,omitempty"`
	CanonicalCacheCreationTokens  uint64       `json:"canonical_cache_creation_tokens,omitempty"`
	CanonicalCacheCreation5m      uint64       `json:"canonical_cache_creation_5m,omitempty"`
	CanonicalCacheCreation30m     uint64       `json:"canonical_cache_creation_30m,omitempty"`
	CanonicalCacheCreation1h      uint64       `json:"canonical_cache_creation_1h,omitempty"`
	CanonicalCacheCreation12h     uint64       `json:"canonical_cache_creation_12h,omitempty"`
	CanonicalNonReasoningOutput   uint64       `json:"canonical_non_reasoning_output,omitempty"`
	CanonicalReasoningTokens      uint64       `json:"canonical_reasoning_tokens,omitempty"`
	CanonicalOutputTotalTokens    uint64       `json:"canonical_output_total_tokens,omitempty"`
	CanonicalTotalTokens          uint64       `json:"canonical_total_tokens,omitempty"`
}

func (s *ScopeCounters) add(other ScopeCounters) {
	left, right := countersFromScope(*s), countersFromScope(other)
	if left.hasDisplayAccounting() || right.hasDisplayAccounting() {
		tokens := left.displayTokenTotals().add(right.displayTokenTotals())
		s.DisplayTokens = &tokens
	}
	s.Requests = saturatingAdd(s.Requests, other.Requests)
	s.FailedRequests = saturatingAdd(s.FailedRequests, other.FailedRequests)
	s.InputTokens = saturatingAdd(s.InputTokens, other.InputTokens)
	s.OutputTokens = saturatingAdd(s.OutputTokens, other.OutputTokens)
	s.ReasoningTokens = saturatingAdd(s.ReasoningTokens, other.ReasoningTokens)
	s.CachedTokens = saturatingAdd(s.CachedTokens, other.CachedTokens)
	s.CacheReadTokens = saturatingAdd(s.CacheReadTokens, other.CacheReadTokens)
	s.CacheCreationTokens = saturatingAdd(s.CacheCreationTokens, other.CacheCreationTokens)
	s.TotalTokens = saturatingAdd(s.TotalTokens, other.TotalTokens)
	s.TotalLatencyNS = saturatingAdd(s.TotalLatencyNS, other.TotalLatencyNS)
	s.TotalTTFTNS = saturatingAdd(s.TotalTTFTNS, other.TotalTTFTNS)
	s.LatencySamples = saturatingAdd(s.LatencySamples, other.LatencySamples)
	s.TTFTSamples = saturatingAdd(s.TTFTSamples, other.TTFTSamples)
	s.CanonicalClassifiedRequests = saturatingAdd(s.CanonicalClassifiedRequests, other.CanonicalClassifiedRequests)
	s.CanonicalUnclassifiedRequests = saturatingAdd(s.CanonicalUnclassifiedRequests, other.CanonicalUnclassifiedRequests)
	s.CanonicalUncachedInputTokens = saturatingAdd(s.CanonicalUncachedInputTokens, other.CanonicalUncachedInputTokens)
	s.CanonicalInputTotalTokens = saturatingAdd(s.CanonicalInputTotalTokens, other.CanonicalInputTotalTokens)
	s.CanonicalCacheReadTokens = saturatingAdd(s.CanonicalCacheReadTokens, other.CanonicalCacheReadTokens)
	s.CanonicalCacheCreationTokens = saturatingAdd(s.CanonicalCacheCreationTokens, other.CanonicalCacheCreationTokens)
	s.CanonicalCacheCreation5m = saturatingAdd(s.CanonicalCacheCreation5m, other.CanonicalCacheCreation5m)
	s.CanonicalCacheCreation30m = saturatingAdd(s.CanonicalCacheCreation30m, other.CanonicalCacheCreation30m)
	s.CanonicalCacheCreation1h = saturatingAdd(s.CanonicalCacheCreation1h, other.CanonicalCacheCreation1h)
	s.CanonicalCacheCreation12h = saturatingAdd(s.CanonicalCacheCreation12h, other.CanonicalCacheCreation12h)
	s.CanonicalNonReasoningOutput = saturatingAdd(s.CanonicalNonReasoningOutput, other.CanonicalNonReasoningOutput)
	s.CanonicalReasoningTokens = saturatingAdd(s.CanonicalReasoningTokens, other.CanonicalReasoningTokens)
	s.CanonicalOutputTotalTokens = saturatingAdd(s.CanonicalOutputTotalTokens, other.CanonicalOutputTotalTokens)
	s.CanonicalTotalTokens = saturatingAdd(s.CanonicalTotalTokens, other.CanonicalTotalTokens)
}

type Counters struct {
	DisplayTokens                 *TokenTotals   `json:"display_tokens,omitempty"`
	Requests                      uint64         `json:"requests"`
	FailedRequests                uint64         `json:"failed_requests"`
	InputTokens                   uint64         `json:"input_tokens"`
	OutputTokens                  uint64         `json:"output_tokens"`
	ReasoningTokens               uint64         `json:"reasoning_tokens"`
	CachedTokens                  uint64         `json:"cached_tokens"`
	CacheReadTokens               uint64         `json:"cache_read_tokens"`
	CacheCreationTokens           uint64         `json:"cache_creation_tokens"`
	TotalTokens                   uint64         `json:"total_tokens"`
	TotalLatencyNS                uint64         `json:"total_latency_ns"`
	TotalTTFTNS                   uint64         `json:"total_ttft_ns"`
	LatencySamples                uint64         `json:"latency_samples"`
	TTFTSamples                   uint64         `json:"ttft_samples"`
	CanonicalClassifiedRequests   uint64         `json:"canonical_classified_requests,omitempty"`
	CanonicalUnclassifiedRequests uint64         `json:"canonical_unclassified_requests,omitempty"`
	CanonicalUncachedInputTokens  uint64         `json:"canonical_uncached_input_tokens,omitempty"`
	CanonicalInputTotalTokens     uint64         `json:"canonical_input_total_tokens,omitempty"`
	CanonicalCacheReadTokens      uint64         `json:"canonical_cache_read_tokens,omitempty"`
	CanonicalCacheCreationTokens  uint64         `json:"canonical_cache_creation_tokens,omitempty"`
	CanonicalCacheCreation5m      uint64         `json:"canonical_cache_creation_5m,omitempty"`
	CanonicalCacheCreation30m     uint64         `json:"canonical_cache_creation_30m,omitempty"`
	CanonicalCacheCreation1h      uint64         `json:"canonical_cache_creation_1h,omitempty"`
	CanonicalCacheCreation12h     uint64         `json:"canonical_cache_creation_12h,omitempty"`
	CanonicalNonReasoningOutput   uint64         `json:"canonical_non_reasoning_output,omitempty"`
	CanonicalReasoningTokens      uint64         `json:"canonical_reasoning_tokens,omitempty"`
	CanonicalOutputTotalTokens    uint64         `json:"canonical_output_total_tokens,omitempty"`
	CanonicalTotalTokens          uint64         `json:"canonical_total_tokens,omitempty"`
	NonGenerate                   *ScopeCounters `json:"non_generate,omitempty"`
}

func (c Counters) toScopeCounters() *ScopeCounters {
	return &ScopeCounters{
		DisplayTokens:                 c.DisplayTokens,
		Requests:                      c.Requests,
		FailedRequests:                c.FailedRequests,
		InputTokens:                   c.InputTokens,
		OutputTokens:                  c.OutputTokens,
		ReasoningTokens:               c.ReasoningTokens,
		CachedTokens:                  c.CachedTokens,
		CacheReadTokens:               c.CacheReadTokens,
		CacheCreationTokens:           c.CacheCreationTokens,
		TotalTokens:                   c.TotalTokens,
		TotalLatencyNS:                c.TotalLatencyNS,
		TotalTTFTNS:                   c.TotalTTFTNS,
		LatencySamples:                c.LatencySamples,
		TTFTSamples:                   c.TTFTSamples,
		CanonicalClassifiedRequests:   c.CanonicalClassifiedRequests,
		CanonicalUnclassifiedRequests: c.CanonicalUnclassifiedRequests,
		CanonicalUncachedInputTokens:  c.CanonicalUncachedInputTokens,
		CanonicalInputTotalTokens:     c.CanonicalInputTotalTokens,
		CanonicalCacheReadTokens:      c.CanonicalCacheReadTokens,
		CanonicalCacheCreationTokens:  c.CanonicalCacheCreationTokens,
		CanonicalCacheCreation5m:      c.CanonicalCacheCreation5m,
		CanonicalCacheCreation30m:     c.CanonicalCacheCreation30m,
		CanonicalCacheCreation1h:      c.CanonicalCacheCreation1h,
		CanonicalCacheCreation12h:     c.CanonicalCacheCreation12h,
		CanonicalNonReasoningOutput:   c.CanonicalNonReasoningOutput,
		CanonicalReasoningTokens:      c.CanonicalReasoningTokens,
		CanonicalOutputTotalTokens:    c.CanonicalOutputTotalTokens,
		CanonicalTotalTokens:          c.CanonicalTotalTokens,
	}
}

func countersFromScope(s ScopeCounters) Counters {
	return Counters{
		DisplayTokens:                 s.DisplayTokens,
		Requests:                      s.Requests,
		FailedRequests:                s.FailedRequests,
		InputTokens:                   s.InputTokens,
		OutputTokens:                  s.OutputTokens,
		ReasoningTokens:               s.ReasoningTokens,
		CachedTokens:                  s.CachedTokens,
		CacheReadTokens:               s.CacheReadTokens,
		CacheCreationTokens:           s.CacheCreationTokens,
		TotalTokens:                   s.TotalTokens,
		TotalLatencyNS:                s.TotalLatencyNS,
		TotalTTFTNS:                   s.TotalTTFTNS,
		LatencySamples:                s.LatencySamples,
		TTFTSamples:                   s.TTFTSamples,
		CanonicalClassifiedRequests:   s.CanonicalClassifiedRequests,
		CanonicalUnclassifiedRequests: s.CanonicalUnclassifiedRequests,
		CanonicalUncachedInputTokens:  s.CanonicalUncachedInputTokens,
		CanonicalInputTotalTokens:     s.CanonicalInputTotalTokens,
		CanonicalCacheReadTokens:      s.CanonicalCacheReadTokens,
		CanonicalCacheCreationTokens:  s.CanonicalCacheCreationTokens,
		CanonicalCacheCreation5m:      s.CanonicalCacheCreation5m,
		CanonicalCacheCreation30m:     s.CanonicalCacheCreation30m,
		CanonicalCacheCreation1h:      s.CanonicalCacheCreation1h,
		CanonicalCacheCreation12h:     s.CanonicalCacheCreation12h,
		CanonicalNonReasoningOutput:   s.CanonicalNonReasoningOutput,
		CanonicalReasoningTokens:      s.CanonicalReasoningTokens,
		CanonicalOutputTotalTokens:    s.CanonicalOutputTotalTokens,
		CanonicalTotalTokens:          s.CanonicalTotalTokens,
	}
}

func saturatingSub(left, right uint64) uint64 {
	if left <= right {
		return 0
	}
	return left - right
}

// ForScope projects aggregate Counters onto "generate", "non_generate", or "all",
// stripping the internal NonGenerate breakdown pointer from the returned value.
func (c Counters) ForScope(scope string) Counters {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "all":
		c.NonGenerate = nil
		return c
	case "non_generate":
		if c.NonGenerate == nil {
			return Counters{}
		}
		return countersFromScope(*c.NonGenerate)
	default:
		if c.NonGenerate == nil {
			return c
		}
		ng := *c.NonGenerate
		var display *TokenTotals
		if c.hasDisplayAccounting() || countersFromScope(ng).hasDisplayAccounting() {
			tokens := c.displayTokenTotals().sub(countersFromScope(ng).displayTokenTotals())
			display = &tokens
		}
		return Counters{
			DisplayTokens:                 display,
			Requests:                      saturatingSub(c.Requests, ng.Requests),
			FailedRequests:                saturatingSub(c.FailedRequests, ng.FailedRequests),
			InputTokens:                   saturatingSub(c.InputTokens, ng.InputTokens),
			OutputTokens:                  saturatingSub(c.OutputTokens, ng.OutputTokens),
			ReasoningTokens:               saturatingSub(c.ReasoningTokens, ng.ReasoningTokens),
			CachedTokens:                  saturatingSub(c.CachedTokens, ng.CachedTokens),
			CacheReadTokens:               saturatingSub(c.CacheReadTokens, ng.CacheReadTokens),
			CacheCreationTokens:           saturatingSub(c.CacheCreationTokens, ng.CacheCreationTokens),
			TotalTokens:                   saturatingSub(c.TotalTokens, ng.TotalTokens),
			TotalLatencyNS:                saturatingSub(c.TotalLatencyNS, ng.TotalLatencyNS),
			TotalTTFTNS:                   saturatingSub(c.TotalTTFTNS, ng.TotalTTFTNS),
			LatencySamples:                saturatingSub(c.LatencySamples, ng.LatencySamples),
			TTFTSamples:                   saturatingSub(c.TTFTSamples, ng.TTFTSamples),
			CanonicalClassifiedRequests:   saturatingSub(c.CanonicalClassifiedRequests, ng.CanonicalClassifiedRequests),
			CanonicalUnclassifiedRequests: saturatingSub(c.CanonicalUnclassifiedRequests, ng.CanonicalUnclassifiedRequests),
			CanonicalUncachedInputTokens:  saturatingSub(c.CanonicalUncachedInputTokens, ng.CanonicalUncachedInputTokens),
			CanonicalInputTotalTokens:     saturatingSub(c.CanonicalInputTotalTokens, ng.CanonicalInputTotalTokens),
			CanonicalCacheReadTokens:      saturatingSub(c.CanonicalCacheReadTokens, ng.CanonicalCacheReadTokens),
			CanonicalCacheCreationTokens:  saturatingSub(c.CanonicalCacheCreationTokens, ng.CanonicalCacheCreationTokens),
			CanonicalCacheCreation5m:      saturatingSub(c.CanonicalCacheCreation5m, ng.CanonicalCacheCreation5m),
			CanonicalCacheCreation30m:     saturatingSub(c.CanonicalCacheCreation30m, ng.CanonicalCacheCreation30m),
			CanonicalCacheCreation1h:      saturatingSub(c.CanonicalCacheCreation1h, ng.CanonicalCacheCreation1h),
			CanonicalCacheCreation12h:     saturatingSub(c.CanonicalCacheCreation12h, ng.CanonicalCacheCreation12h),
			CanonicalNonReasoningOutput:   saturatingSub(c.CanonicalNonReasoningOutput, ng.CanonicalNonReasoningOutput),
			CanonicalReasoningTokens:      saturatingSub(c.CanonicalReasoningTokens, ng.CanonicalReasoningTokens),
			CanonicalOutputTotalTokens:    saturatingSub(c.CanonicalOutputTotalTokens, ng.CanonicalOutputTotalTokens),
			CanonicalTotalTokens:          saturatingSub(c.CanonicalTotalTokens, ng.CanonicalTotalTokens),
		}
	}
}

func (c *Counters) add(other Counters) {
	if c.hasDisplayAccounting() || other.hasDisplayAccounting() {
		tokens := c.displayTokenTotals().add(other.displayTokenTotals())
		c.DisplayTokens = &tokens
	}
	c.Requests = saturatingAdd(c.Requests, other.Requests)
	c.FailedRequests = saturatingAdd(c.FailedRequests, other.FailedRequests)
	c.InputTokens = saturatingAdd(c.InputTokens, other.InputTokens)
	c.OutputTokens = saturatingAdd(c.OutputTokens, other.OutputTokens)
	c.ReasoningTokens = saturatingAdd(c.ReasoningTokens, other.ReasoningTokens)
	c.CachedTokens = saturatingAdd(c.CachedTokens, other.CachedTokens)
	c.CacheReadTokens = saturatingAdd(c.CacheReadTokens, other.CacheReadTokens)
	c.CacheCreationTokens = saturatingAdd(c.CacheCreationTokens, other.CacheCreationTokens)
	c.TotalTokens = saturatingAdd(c.TotalTokens, other.TotalTokens)
	c.TotalLatencyNS = saturatingAdd(c.TotalLatencyNS, other.TotalLatencyNS)
	c.TotalTTFTNS = saturatingAdd(c.TotalTTFTNS, other.TotalTTFTNS)
	c.LatencySamples = saturatingAdd(c.LatencySamples, other.LatencySamples)
	c.TTFTSamples = saturatingAdd(c.TTFTSamples, other.TTFTSamples)
	c.CanonicalClassifiedRequests = saturatingAdd(c.CanonicalClassifiedRequests, other.CanonicalClassifiedRequests)
	c.CanonicalUnclassifiedRequests = saturatingAdd(c.CanonicalUnclassifiedRequests, other.CanonicalUnclassifiedRequests)
	c.CanonicalUncachedInputTokens = saturatingAdd(c.CanonicalUncachedInputTokens, other.CanonicalUncachedInputTokens)
	c.CanonicalInputTotalTokens = saturatingAdd(c.CanonicalInputTotalTokens, other.CanonicalInputTotalTokens)
	c.CanonicalCacheReadTokens = saturatingAdd(c.CanonicalCacheReadTokens, other.CanonicalCacheReadTokens)
	c.CanonicalCacheCreationTokens = saturatingAdd(c.CanonicalCacheCreationTokens, other.CanonicalCacheCreationTokens)
	c.CanonicalCacheCreation5m = saturatingAdd(c.CanonicalCacheCreation5m, other.CanonicalCacheCreation5m)
	c.CanonicalCacheCreation30m = saturatingAdd(c.CanonicalCacheCreation30m, other.CanonicalCacheCreation30m)
	c.CanonicalCacheCreation1h = saturatingAdd(c.CanonicalCacheCreation1h, other.CanonicalCacheCreation1h)
	c.CanonicalCacheCreation12h = saturatingAdd(c.CanonicalCacheCreation12h, other.CanonicalCacheCreation12h)
	c.CanonicalNonReasoningOutput = saturatingAdd(c.CanonicalNonReasoningOutput, other.CanonicalNonReasoningOutput)
	c.CanonicalReasoningTokens = saturatingAdd(c.CanonicalReasoningTokens, other.CanonicalReasoningTokens)
	c.CanonicalOutputTotalTokens = saturatingAdd(c.CanonicalOutputTotalTokens, other.CanonicalOutputTotalTokens)
	c.CanonicalTotalTokens = saturatingAdd(c.CanonicalTotalTokens, other.CanonicalTotalTokens)
	if other.NonGenerate != nil {
		// Copy-on-write prevents map value copies from sharing mutable NonGenerate state.
		var merged ScopeCounters
		if c.NonGenerate != nil {
			merged = *c.NonGenerate
		}
		merged.add(*other.NonGenerate)
		c.NonGenerate = &merged
	}
}

func (c Counters) averageLatencyNS() uint64 {
	if c.LatencySamples == 0 {
		return 0
	}
	return c.TotalLatencyNS / c.LatencySamples
}

func (c Counters) averageTTFTNS() uint64 {
	if c.TTFTSamples == 0 {
		return 0
	}
	return c.TotalTTFTNS / c.TTFTSamples
}

func countersForUsage(usage Usage) Counters {
	result := usage.Counters
	if usage.LatencyNS > 0 {
		result.TotalLatencyNS = usage.LatencyNS
		result.LatencySamples = 1
	}
	if usage.TTFTNS > 0 {
		result.TotalTTFTNS = usage.TTFTNS
		result.TTFTSamples = 1
	}
	canonical := resolveUsageAccounting(usage)
	applyCanonicalToCounters(&result, canonical)
	if usage.NonGenerate {
		result.NonGenerate = result.toScopeCounters()
	}
	return result
}

func applyCanonicalToCounters(c *Counters, canonical CanonicalUsage) {
	if c == nil || c.Requests == 0 {
		return
	}
	tokens := tokensForAccounting(*c, canonical)
	c.DisplayTokens = &tokens
	if canonical.Status == AccountingStatusClassified {
		c.CanonicalClassifiedRequests = saturatingAdd(c.CanonicalClassifiedRequests, c.Requests)
		c.CanonicalUncachedInputTokens = saturatingAdd(c.CanonicalUncachedInputTokens, canonical.UncachedInputTokens)
		c.CanonicalInputTotalTokens = saturatingAdd(c.CanonicalInputTotalTokens, canonical.InputTotalTokens)
		c.CanonicalCacheReadTokens = saturatingAdd(c.CanonicalCacheReadTokens, canonical.CacheReadTokens)
		c.CanonicalCacheCreationTokens = saturatingAdd(c.CanonicalCacheCreationTokens, canonical.CacheCreationTokens)
		c.CanonicalCacheCreation5m = saturatingAdd(c.CanonicalCacheCreation5m, canonical.CacheCreation5mTokens)
		c.CanonicalCacheCreation30m = saturatingAdd(c.CanonicalCacheCreation30m, canonical.CacheCreation30mTokens)
		c.CanonicalCacheCreation1h = saturatingAdd(c.CanonicalCacheCreation1h, canonical.CacheCreation1hTokens)
		c.CanonicalCacheCreation12h = saturatingAdd(c.CanonicalCacheCreation12h, canonical.CacheCreation12hTokens)
		c.CanonicalNonReasoningOutput = saturatingAdd(c.CanonicalNonReasoningOutput, canonical.NonReasoningOutputTokens)
		c.CanonicalReasoningTokens = saturatingAdd(c.CanonicalReasoningTokens, canonical.ReasoningTokens)
		c.CanonicalOutputTotalTokens = saturatingAdd(c.CanonicalOutputTotalTokens, canonical.OutputTotalTokens)
		c.CanonicalTotalTokens = saturatingAdd(c.CanonicalTotalTokens, canonical.TotalTokens)
		return
	}
	c.CanonicalUnclassifiedRequests = saturatingAdd(c.CanonicalUnclassifiedRequests, c.Requests)
}

func saturatingAdd(left, right uint64) uint64 {
	if math.MaxUint64-left < right {
		return math.MaxUint64
	}
	return left + right
}

type aggregateKey struct {
	Hour       int64
	Dimensions Dimensions
}

type GroupStats struct {
	Dimensions
	Counters
	AverageLatencyNS uint64       `json:"average_latency_ns"`
	AverageTTFTNS    uint64       `json:"average_ttft_ns"`
	EstimatedCost    *CostAmounts `json:"estimated_cost,omitempty"`
	PriceSources     []string     `json:"price_sources,omitempty"`
}

// ModelStats is the compact per-model aggregate used by the initial dashboard
// response. Provider and executor are retained so the dashboard can classify each
// model's cache accounting kind, and CacheRateNumerator/CacheRateDenominator carry
// accounting-aware cache-rate sums so unknown-provider rows do not dilute known rates.
type ModelStats struct {
	Model                string `json:"model"`
	Provider             string `json:"provider"`
	ExecutorType         string `json:"executor_type"`
	CacheRateNumerator   uint64 `json:"cache_rate_numerator"`
	CacheRateDenominator uint64 `json:"cache_rate_denominator"`
	Counters
	AverageLatencyNS uint64 `json:"average_latency_ns"`
	AverageTTFTNS    uint64 `json:"average_ttft_ns"`
}

// SeriesPoint is one time-bucketed aggregate across filtered dimensions, carrying
// accounting-aware cache-rate sums alongside request and token counters.
type SeriesPoint struct {
	Hour                 string `json:"hour"`
	BucketStart          string `json:"bucket_start,omitempty"`
	BucketEnd            string `json:"bucket_end,omitempty"`
	CacheRateNumerator   uint64 `json:"cache_rate_numerator"`
	CacheRateDenominator uint64 `json:"cache_rate_denominator"`
	Counters
}

// ModelSeriesPoint preserves the time-bucketed model split and cache-rate sums needed
// by the dashboard for stacked trends, model drill-down, and cost calculations without
// retaining prompt contents.
type ModelSeriesPoint struct {
	Hour                 string `json:"hour"`
	BucketStart          string `json:"bucket_start,omitempty"`
	BucketEnd            string `json:"bucket_end,omitempty"`
	Model                string `json:"model"`
	CacheRateNumerator   uint64 `json:"cache_rate_numerator"`
	CacheRateDenominator uint64 `json:"cache_rate_denominator"`
	Counters
}

// seriesBucket accumulates time-bucket counters together with accounting-aware
// cache-rate numerators and denominators. Unresolved accounting is excluded;
// resolved buckets retain their exact sums regardless of provider name.
type seriesBucket struct {
	counters             Counters
	cacheRateNumerator   uint64
	cacheRateDenominator uint64
}

func (b *seriesBucket) add(counters Counters, dimensions Dimensions) {
	b.counters.add(counters)
	if num, den, ok := aggregateCacheRateParts(dimensions, counters); ok {
		b.cacheRateNumerator = saturatingAdd(b.cacheRateNumerator, num)
		b.cacheRateDenominator = saturatingAdd(b.cacheRateDenominator, den)
	}
}

func (b *seriesBucket) merge(counters Counters, numerator, denominator uint64) {
	b.counters.add(counters)
	if denominator > 0 {
		b.cacheRateNumerator = saturatingAdd(b.cacheRateNumerator, numerator)
		b.cacheRateDenominator = saturatingAdd(b.cacheRateDenominator, denominator)
	}
}

type StatsResponse struct {
	SchemaVersion     uint32             `json:"schema_version"`
	GeneratedAt       time.Time          `json:"generated_at"`
	Range             string             `json:"range"`
	Scope             string             `json:"scope,omitempty"`
	PriceBookRevision uint64             `json:"price_book_revision,omitempty"`
	HighWater         uint64             `json:"high_water,omitempty"`
	DataGeneration    uint64             `json:"data_generation,omitempty"`
	RetainedSince     time.Time          `json:"retained_since"`
	LastUsed          time.Time          `json:"last_used"`
	Summary           Counters           `json:"summary"`
	Groups            []GroupStats       `json:"groups"`
	Series            []SeriesPoint      `json:"series"`
	ModelSeries       []ModelSeriesPoint `json:"model_series"`
	Sources           []string           `json:"sources"`
	AllModels         []string           `json:"all_models"`
	HasUntitledModel  bool               `json:"has_untitled_model"`
	APIKeys           []APIKeyOption     `json:"api_keys,omitempty"`
}

// InitialStatsResponse excludes dimension rows and per-model time points so the
// dashboard can render its first screen without parsing the largest payloads.
type InitialStatsResponse struct {
	SchemaVersion     uint32        `json:"schema_version"`
	GeneratedAt       time.Time     `json:"generated_at"`
	Range             string        `json:"range"`
	Scope             string        `json:"scope,omitempty"`
	TZName            string        `json:"tz_name,omitempty"`
	PriceBookRevision uint64        `json:"price_book_revision,omitempty"`
	HighWater         uint64        `json:"high_water,omitempty"`
	DataGeneration    uint64        `json:"data_generation,omitempty"`
	RetainedSince     time.Time     `json:"retained_since"`
	LastUsed          time.Time     `json:"last_used"`
	BucketSeconds     uint64        `json:"bucket_seconds"`
	Summary           Counters      `json:"summary"`
	Models            []ModelStats  `json:"models"`
	Series            []SeriesPoint `json:"series"`
	Sources           []string      `json:"sources"`
	AllModels         []string      `json:"all_models"`
	// HasUntitledModel reports that requests without a model name exist in
	// range. They are not listed in AllModels; the dashboard offers them under
	// its own localized label and selects them with model kind untitled.
	HasUntitledModel bool           `json:"has_untitled_model"`
	APIKeys          []APIKeyOption `json:"api_keys,omitempty"`
}

type StatsTrendResponse struct {
	SchemaVersion uint32             `json:"schema_version"`
	GeneratedAt   time.Time          `json:"generated_at"`
	Range         string             `json:"range"`
	Scope         string             `json:"scope,omitempty"`
	TZName        string             `json:"tz_name,omitempty"`
	HighWater     uint64             `json:"high_water,omitempty"`
	BucketSeconds uint64             `json:"bucket_seconds"`
	ModelSeries   []ModelSeriesPoint `json:"model_series"`
}

type GroupStatsPage struct {
	SchemaVersion     uint32       `json:"schema_version"`
	GeneratedAt       time.Time    `json:"generated_at"`
	Range             string       `json:"range"`
	Scope             string       `json:"scope,omitempty"`
	PriceBookRevision uint64       `json:"price_book_revision,omitempty"`
	HighWater         uint64       `json:"high_water,omitempty"`
	DataGeneration    uint64       `json:"data_generation,omitempty"`
	Items             []GroupStats `json:"items"`
	Total             int          `json:"total"`
}

type APIKeyOption struct {
	Ref        string `json:"ref"`
	Hash       string `json:"hash"`
	Generation uint64 `json:"generation"`
	Key        string `json:"key,omitempty"`
	Status     string `json:"status,omitempty"`
}

func (s *StatsResponse) Redact() {
	for i := range s.Groups {
		s.Groups[i].Dimensions.Redact()
	}
	s.APIKeys = nil
}

func (s *StatsResponse) Reveal(decrypt DecryptFunc) {
	for i := range s.Groups {
		s.Groups[i].Dimensions.Reveal(decrypt)
	}
	for i := range s.APIKeys {
		plaintext, status := decrypt(s.APIKeys[i].Key, s.APIKeys[i].Hash, s.APIKeys[i].Generation)
		s.APIKeys[i].Key = plaintext
		s.APIKeys[i].Status = status
	}
}

func (s *InitialStatsResponse) Redact() { s.APIKeys = nil }

func (s *InitialStatsResponse) Reveal(decrypt DecryptFunc) {
	for i := range s.APIKeys {
		plaintext, status := decrypt(s.APIKeys[i].Key, s.APIKeys[i].Hash, s.APIKeys[i].Generation)
		s.APIKeys[i].Key = plaintext
		s.APIKeys[i].Status = status
	}
}

func (p *GroupStatsPage) Redact() {
	for i := range p.Items {
		p.Items[i].Dimensions.Redact()
	}
}

func (p *GroupStatsPage) Reveal(decrypt DecryptFunc) {
	for i := range p.Items {
		p.Items[i].Dimensions.Reveal(decrypt)
	}
}

type Range struct {
	Name  string
	Start time.Time
	End   time.Time
}

func buildStats(data map[aggregateKey]Counters, since, lastUsed time.Time, requestedRange string, now time.Time) (StatsResponse, error) {
	queryRange, err := presetUsageRange(requestedRange, now)
	if err != nil {
		return StatsResponse{}, err
	}
	return buildStatsForRange(data, since, lastUsed, queryRange, "", now), nil
}

func buildStatsForRange(data map[aggregateKey]Counters, since, lastUsed time.Time, queryRange Range, source string, now time.Time) StatsResponse {
	return buildStatsForRangeWithFilter(data, since, lastUsed, queryRange, newUsageFilter(source, ""), now, nil, allGroupFields())
}

func buildStatsForRangeWithFilter(data map[aggregateKey]Counters, since, lastUsed time.Time, queryRange Range, filter Filter, now time.Time, apiKeyCiphertexts map[string]string, spec GroupSpec) StatsResponse {
	return buildStatsWithOptions(data, since, lastUsed, queryRange, filter, now, apiKeyCiphertexts, spec, QueryOptions{Scope: ScopeGenerate})
}

func buildStatsWithOptions(data map[aggregateKey]Counters, since, lastUsed time.Time, queryRange Range, filter Filter, now time.Time, apiKeyCiphertexts map[string]string, spec GroupSpec, opts QueryOptions) StatsResponse {
	scope := opts.normalizedScope()
	groups := make(map[Dimensions]Counters)
	series := make(map[int64]seriesBucket)
	modelSeries := make(map[struct {
		Hour  int64
		Model string
	}]seriesBucket)
	summary := Counters{}
	sources := make(map[string]struct{})
	apiKeyRefs := make(map[string]struct{})
	modelFreeFilter := filter.withoutModel()
	allModels := make(map[string]struct{})
	hasUntitledModel := false
	catalogFilter := filter.withoutModel()
	catalogFilter.Source = ""
	for key, rawCounters := range data {
		bucketTime := time.Unix(key.Hour, 0).UTC()
		if !queryRange.Start.IsZero() && bucketTime.Before(queryRange.Start) {
			continue
		}
		if !queryRange.End.IsZero() && !bucketTime.Before(queryRange.End) {
			continue
		}
		counters := rawCounters.ForScope(scope).ForDisplay()
		if counters.Requests == 0 {
			continue
		}
		dimensions := SanitizeDimensionsSource(key.Dimensions)
		if dimensions.Source != "" && catalogFilter.matches(dimensions) {
			sources[dimensions.Source] = struct{}{}
		}
		if modelFreeFilter.matches(dimensions) {
			if model := CompactModelName(dimensions.Model); model != "" {
				allModels[model] = struct{}{}
			} else if counters.Requests > 0 {
				hasUntitledModel = true
			}
		}
		if ref := apikey.Ref(dimensions.APIKeyGeneration, dimensions.APIKeyHash); ref != "" {
			apiKeyRefs[ref] = struct{}{}
		}
		if !filter.matches(dimensions) {
			continue
		}
		identity := groupIdentity(dimensions, spec)
		group := groups[identity]
		group.add(counters)
		groups[identity] = group

		point := series[key.Hour]
		point.add(counters, dimensions)
		series[key.Hour] = point

		model := CompactModelName(key.Dimensions.Model)
		modelKey := struct {
			Hour  int64
			Model string
		}{Hour: key.Hour, Model: model}
		modelPoint := modelSeries[modelKey]
		modelPoint.add(counters, dimensions)
		modelSeries[modelKey] = modelPoint

		summary.add(counters)
	}

	groupRows := make([]GroupStats, 0, len(groups))
	for dimensions, counters := range groups {
		if ref := apikey.Ref(dimensions.APIKeyGeneration, dimensions.APIKeyHash); ref != "" {
			dimensions.APIKey = apiKeyCiphertexts[ref]
		}
		groupRows = append(groupRows, GroupStats{
			Dimensions:       dimensions,
			Counters:         counters,
			AverageLatencyNS: counters.averageLatencyNS(),
			AverageTTFTNS:    counters.averageTTFTNS(),
		})
	}
	sort.Slice(groupRows, func(i, j int) bool {
		if groupRows[i].TotalTokens != groupRows[j].TotalTokens {
			return groupRows[i].TotalTokens > groupRows[j].TotalTokens
		}
		return CompareDimensions(groupRows[i].Dimensions, groupRows[j].Dimensions) < 0
	})

	hours := make([]int64, 0, len(series))
	for hour := range series {
		hours = append(hours, hour)
	}
	sort.Slice(hours, func(i, j int) bool { return hours[i] < hours[j] })
	points := make([]SeriesPoint, 0, len(hours))
	for _, hour := range hours {
		bucket := series[hour]
		startISO := time.Unix(hour, 0).UTC().Format(time.RFC3339)
		endISO := time.Unix(hour+60, 0).UTC().Format(time.RFC3339)
		points = append(points, SeriesPoint{
			Hour:                 startISO,
			BucketStart:          startISO,
			BucketEnd:            endISO,
			CacheRateNumerator:   bucket.cacheRateNumerator,
			CacheRateDenominator: bucket.cacheRateDenominator,
			Counters:             bucket.counters,
		})
	}

	modelKeys := make([]struct {
		Hour  int64
		Model string
	}, 0, len(modelSeries))
	for key := range modelSeries {
		modelKeys = append(modelKeys, key)
	}
	sort.Slice(modelKeys, func(i, j int) bool {
		if modelKeys[i].Hour != modelKeys[j].Hour {
			return modelKeys[i].Hour < modelKeys[j].Hour
		}
		return modelKeys[i].Model < modelKeys[j].Model
	})
	modelPoints := make([]ModelSeriesPoint, 0, len(modelKeys))
	for _, key := range modelKeys {
		bucket := modelSeries[key]
		startISO := time.Unix(key.Hour, 0).UTC().Format(time.RFC3339)
		endISO := time.Unix(key.Hour+60, 0).UTC().Format(time.RFC3339)
		modelPoints = append(modelPoints, ModelSeriesPoint{
			Hour:                 startISO,
			BucketStart:          startISO,
			BucketEnd:            endISO,
			Model:                key.Model,
			CacheRateNumerator:   bucket.cacheRateNumerator,
			CacheRateDenominator: bucket.cacheRateDenominator,
			Counters:             bucket.counters,
		})
	}
	sourceValues := make([]string, 0, len(sources))
	for value := range sources {
		sourceValues = append(sourceValues, value)
	}
	sort.Strings(sourceValues)
	apiKeys := make([]APIKeyOption, 0, len(apiKeyRefs))
	for ref := range apiKeyRefs {
		generation, hash, _ := apikey.ParseRef(ref)
		apiKeys = append(apiKeys, APIKeyOption{Ref: ref, Hash: hash, Generation: generation, Key: apiKeyCiphertexts[ref]})
	}
	sort.Slice(apiKeys, func(i, j int) bool { return apiKeys[i].Ref < apiKeys[j].Ref })

	return StatsResponse{
		SchemaVersion:    1,
		GeneratedAt:      now.UTC(),
		Range:            queryRange.Name,
		Scope:            scope,
		RetainedSince:    since.UTC(),
		LastUsed:         lastUsed.UTC(),
		Summary:          summary,
		Groups:           groupRows,
		Series:           points,
		ModelSeries:      modelPoints,
		Sources:          sourceValues,
		AllModels:        sortedStringSet(allModels),
		HasUntitledModel: hasUntitledModel,
		APIKeys:          apiKeys,
	}
}

const (
	// Allow 25h for minute buckets and 31d+1h for hour buckets so full single-day
	// and full-month local ranges remain eligible across DST fall-back transitions.
	maxMinuteGranularitySpan = 25 * time.Hour
	maxHourGranularitySpan   = 31*24*time.Hour + time.Hour
	maxDayGranularitySpan    = 4 * 366 * 24 * time.Hour
)

// ParseGranularity validates the optional stats trend aggregation parameter.
func ParseGranularity(value string) (string, error) {
	value = strings.TrimSpace(value)
	switch value {
	case "", "minute", "hour", "day", "week", "month":
		return value, nil
	default:
		return "", errs.WithStatus(400, "unsupported granularity %q", value)
	}
}

// rangeSpan computes the positive duration of queryRange, falling back to
// since/now when either boundary is zero.
func rangeSpan(queryRange Range, since, now time.Time) time.Duration {
	start := queryRange.Start
	if start.IsZero() {
		start = since
	}
	end := queryRange.End
	if end.IsZero() {
		end = now
	}
	if start.IsZero() || !start.Before(end) {
		return 0
	}
	return end.Sub(start)
}

func compactBucketSeconds(queryRange Range, since, now time.Time) uint64 {
	switch queryRange.Name {
	case "24h":
		return uint64((5 * time.Minute) / time.Second)
	case "7d":
		return uint64(time.Hour / time.Second)
	case "30d":
		return uint64((6 * time.Hour) / time.Second)
	}
	span := rangeSpan(queryRange, since, now)
	if span <= 0 {
		return uint64(time.Hour / time.Second)
	}
	spanSeconds := uint64(span / time.Second)
	for _, width := range []uint64{60, 300, 900, 3600, 21600, 86400, 604800} {
		if spanSeconds/width <= 360 {
			return width
		}
	}
	return 604800
}

// bucketSecondsForGranularity lowers the bucket width to match a requested
// frontend chart granularity when the range span stays within safe bucket-count
// limits, while never coarsening beyond compactBucketSeconds so local timezone
// day/week/month boundaries remain accurate on the client.
func bucketSecondsForGranularity(queryRange Range, since, now time.Time, granularity string) uint64 {
	defaultWidth := compactBucketSeconds(queryRange, since, now)
	var desired uint64
	var maxSpan time.Duration
	switch granularity {
	case "minute":
		desired = 60
		maxSpan = maxMinuteGranularitySpan
	case "hour":
		desired = 3600
		maxSpan = maxHourGranularitySpan
	case "day":
		desired = 86400
		maxSpan = maxDayGranularitySpan
	default:
		return defaultWidth
	}
	if desired >= defaultWidth {
		return defaultWidth
	}
	span := rangeSpan(queryRange, since, now)
	if span > 0 && span <= maxSpan {
		return desired
	}
	return defaultWidth
}

func compactBucket(unix int64, bucketSeconds uint64) int64 {
	return unix / int64(bucketSeconds) * int64(bucketSeconds)
}

func CompactModelName(model string) string {
	return model
}

// ModelFilterMatches keeps the old Chinese "unnamed model" filter value
// working while API payloads remain backend-neutral and let the dashboard
// localize presentation. untitledModelFilter is the same empty-model filter
// in a language-neutral spelling that the dashboard sends for unnamed-model
// drill-down in every locale.
func ModelFilterMatches(requested, model string) bool {
	model = CompactModelName(model)
	if model == requested {
		return true
	}
	return model == "" && (requested == LegacyUntitledModelName || requested == untitledModelFilter)
}

// ModelKind makes a model filter unambiguous. "named" matches exactly the
// model carrying the filter value as its name; "untitled" matches requests
// without a model name. Without a kind the value keeps its older meaning
// (ModelFilterMatches), under which the unnamed-model spellings cannot be
// told apart from a model that really carries such a name.
type ModelKind string

const (
	ModelKindNamed    ModelKind = "named"
	ModelKindUntitled ModelKind = "untitled"
)

// ParseModelKind reads a model kind; "" keeps the older meaning of the value.
func ParseModelKind(raw string) (ModelKind, error) {
	switch ModelKind(strings.TrimSpace(raw)) {
	case "":
		return ModelKind(""), nil
	case ModelKindNamed:
		return ModelKindNamed, nil
	case ModelKindUntitled:
		return ModelKindUntitled, nil
	}
	return ModelKind(""), errs.WithStatus(400, "model kind must be named or untitled")
}

// matches reports whether a stored model satisfies a filter for requested.
func (k ModelKind) matches(requested, model string) bool {
	switch k {
	case ModelKindNamed:
		return requested != "" && model == CompactModelName(requested)
	case ModelKindUntitled:
		return model == ""
	}
	return ModelFilterMatches(requested, model)
}

// values lists the stored model names a filter accepts, the empty string
// standing for requests without a model name. Two filters can match the same
// request only when their lists share a value.
func (k ModelKind) values(requested string) []string {
	switch k {
	case ModelKindNamed:
		if requested == "" {
			return nil
		}
		return []string{requested}
	case ModelKindUntitled:
		return []string{""}
	}
	if requested == untitledModelFilter || requested == LegacyUntitledModelName {
		return []string{requested, ""}
	}
	return []string{requested}
}

// ModelFiltersOverlap reports whether two model filters can match the same
// request: true unless every model one accepts is rejected by the other.
func ModelFiltersOverlap(leftKind ModelKind, left string, rightKind ModelKind, right string) bool {
	_, _, ok := IntersectModelFilter(leftKind, left, rightKind, right)
	return ok
}

// IntersectModelFilter narrows one model filter by another: the result accepts
// exactly the stored model names both accept, so a query can carry both
// filters as one. A filter without a kind and without a value is no filter.
// ok is false when the filters share nothing. The result takes the narrowest
// spelling of what they share: the unnamed requests, one named model, or, when
// both sides mean the same older unnamed-model spelling, that spelling.
func IntersectModelFilter(leftKind ModelKind, left string, rightKind ModelKind, right string) (kind ModelKind, name string, ok bool) {
	if leftKind == "" && left == "" {
		return rightKind, right, true
	}
	if rightKind == "" && right == "" {
		return leftKind, left, true
	}
	rightValues := rightKind.values(CompactModelName(right))
	var common []string
	for _, value := range leftKind.values(CompactModelName(left)) {
		if slices.Contains(rightValues, value) {
			common = append(common, value)
		}
	}
	switch len(common) {
	case 0:
		return "", "", false
	case 1:
		if common[0] == "" {
			return ModelKindUntitled, "", true
		}
		return ModelKindNamed, common[0], true
	default:
		return "", common[0], true
	}
}

// ModelIsExcluded reports whether a stored model is left out by an exclusion
// list: the listed names under their kind, plus requests without a model name
// when excludeUntitled is set.
func ModelIsExcluded(model string, excluded []string, kind ModelKind, excludeUntitled bool) bool {
	if excludeUntitled && model == "" {
		return true
	}
	for _, name := range excluded {
		if kind.matches(name, model) {
			return true
		}
	}
	return false
}

type bucketIntervalKey struct {
	start int64
	end   int64
}

func resolveCalendarBucketStrategy(queryRange Range, since, now time.Time, granularity string, opts QueryOptions) (uint64, string, *time.Location) {
	bucketSeconds := bucketSecondsForGranularity(queryRange, since, now, granularity)
	loc := opts.resolvedLocation()
	hasExplicitLoc := strings.TrimSpace(opts.TZName) != "" || opts.TZMinutes != 0 || (opts.Location != nil && opts.Location != time.UTC)
	span := rangeSpan(queryRange, since, now)
	switch granularity {
	case "week", "month":
		return bucketSeconds, granularity, loc
	case "minute":
		if span > 0 && span <= maxMinuteGranularitySpan {
			return bucketSeconds, "minute", loc
		}
	case "hour":
		if span > 0 && span <= maxHourGranularitySpan && (hasExplicitLoc || bucketSeconds == 3600) {
			return bucketSeconds, "hour", loc
		}
	case "day":
		if span > 0 && span <= maxDayGranularitySpan && (hasExplicitLoc || bucketSeconds == 86400) {
			return bucketSeconds, "day", loc
		}
	}
	return bucketSeconds, "", loc
}

func sortedCompactSeriesIntervals(series map[bucketIntervalKey]seriesBucket) []SeriesPoint {
	keys := make([]bucketIntervalKey, 0, len(series))
	for key := range series {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].start != keys[j].start {
			return keys[i].start < keys[j].start
		}
		return keys[i].end < keys[j].end
	})
	points := make([]SeriesPoint, 0, len(keys))
	for _, key := range keys {
		bucket := series[key]
		startISO := time.Unix(key.start, 0).UTC().Format(time.RFC3339)
		endISO := time.Unix(key.end, 0).UTC().Format(time.RFC3339)
		points = append(points, SeriesPoint{
			Hour:                 startISO,
			BucketStart:          startISO,
			BucketEnd:            endISO,
			CacheRateNumerator:   bucket.cacheRateNumerator,
			CacheRateDenominator: bucket.cacheRateDenominator,
			Counters:             bucket.counters,
		})
	}
	return points
}

// compactModelAggregate merges counters for one model name while collecting its
// observed provider/executor candidates and accumulating accounting-aware cache-rate
// sums per dimension. The dashboard uses deterministic provider/executor values to
// classify cache accounting when per-bucket cache-rate sums are unavailable.
type compactModelAggregate struct {
	counters             Counters
	cacheRateNumerator   uint64
	cacheRateDenominator uint64
	providers            map[string]struct{}
	executors            map[string]struct{}
}

func (a *compactModelAggregate) add(counters Counters, provider, executor string) {
	a.counters.add(counters)
	if num, den, ok := aggregateCacheRateParts(Dimensions{Provider: provider, ExecutorType: executor}, counters); ok {
		a.cacheRateNumerator = saturatingAdd(a.cacheRateNumerator, num)
		a.cacheRateDenominator = saturatingAdd(a.cacheRateDenominator, den)
	}
	if provider != "" {
		if a.providers == nil {
			a.providers = make(map[string]struct{})
		}
		a.providers[provider] = struct{}{}
	}
	if executor != "" {
		if a.executors == nil {
			a.executors = make(map[string]struct{})
		}
		a.executors[executor] = struct{}{}
	}
}

func firstSortedValue(values map[string]struct{}) string {
	if len(values) == 0 {
		return ""
	}
	sorted := make([]string, 0, len(values))
	for value := range values {
		sorted = append(sorted, value)
	}
	sort.Strings(sorted)
	return sorted[0]
}

func sortedCompactModels(models map[string]compactModelAggregate) []ModelStats {
	rows := make([]ModelStats, 0, len(models))
	for model, aggregate := range models {
		counters := aggregate.counters
		rows = append(rows, ModelStats{
			Model:                model,
			Provider:             firstSortedValue(aggregate.providers),
			ExecutorType:         firstSortedValue(aggregate.executors),
			CacheRateNumerator:   aggregate.cacheRateNumerator,
			CacheRateDenominator: aggregate.cacheRateDenominator,
			Counters:             counters,
			AverageLatencyNS:     counters.averageLatencyNS(),
			AverageTTFTNS:        counters.averageTTFTNS(),
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].TotalTokens != rows[j].TotalTokens {
			return rows[i].TotalTokens > rows[j].TotalTokens
		}
		return rows[i].Model < rows[j].Model
	})
	return rows
}

func initialStatsFromFullWithGranularity(stats StatsResponse, queryRange Range, granularity string) InitialStatsResponse {
	return initialStatsFromFullWithGranularityAndLocation(stats, queryRange, granularity, nil)
}

func initialStatsFromFullWithGranularityAndLocation(stats StatsResponse, queryRange Range, granularity string, loc *time.Location) InitialStatsResponse {
	tzName := ""
	if loc != nil && loc != time.UTC {
		tzName = loc.String()
	}
	bucketSeconds, calGranularity, resolvedLoc := resolveCalendarBucketStrategy(queryRange, stats.RetainedSince, stats.GeneratedAt, granularity, QueryOptions{TZName: tzName, Location: loc})
	series := make(map[bucketIntervalKey]seriesBucket)
	models := make(map[string]compactModelAggregate)
	for _, point := range stats.Series {
		timestamp, err := time.Parse(time.RFC3339, point.Hour)
		if err != nil {
			continue
		}
		bStart, bEnd := calendarBucket(timestamp, calGranularity, resolvedLoc, bucketSeconds)
		bKey := bucketIntervalKey{start: bStart, end: bEnd}
		value := series[bKey]
		value.merge(point.Counters, point.CacheRateNumerator, point.CacheRateDenominator)
		series[bKey] = value
	}
	for _, group := range stats.Groups {
		model := CompactModelName(group.Model)
		value := models[model]
		value.add(group.Counters, group.Provider, group.ExecutorType)
		models[model] = value
	}
	return InitialStatsResponse{
		SchemaVersion: 2,
		GeneratedAt:   stats.GeneratedAt,
		Range:         stats.Range,
		Scope:         stats.Scope,
		TZName:        tzName,
		RetainedSince: stats.RetainedSince,
		LastUsed:      stats.LastUsed,
		BucketSeconds: bucketSeconds,
		Summary:       stats.Summary,
		Models:        sortedCompactModels(models),
		Series:        sortedCompactSeriesIntervals(series),
		Sources:       stats.Sources,
		AllModels:     stats.AllModels,
		APIKeys:       stats.APIKeys,
	}
}

func trendStatsFromFullWithGranularity(stats StatsResponse, queryRange Range, granularity string) StatsTrendResponse {
	return trendStatsFromFullWithGranularityAndLocation(stats, queryRange, granularity, nil)
}

func trendStatsFromFullWithGranularityAndLocation(stats StatsResponse, queryRange Range, granularity string, loc *time.Location) StatsTrendResponse {
	tzName := ""
	if loc != nil && loc != time.UTC {
		tzName = loc.String()
	}
	bucketSeconds, calGranularity, resolvedLoc := resolveCalendarBucketStrategy(queryRange, stats.RetainedSince, stats.GeneratedAt, granularity, QueryOptions{TZName: tzName, Location: loc})
	series := make(map[struct {
		bucket bucketIntervalKey
		model  string
	}]seriesBucket)
	for _, point := range stats.ModelSeries {
		timestamp, err := time.Parse(time.RFC3339, point.Hour)
		if err != nil {
			continue
		}
		bStart, bEnd := calendarBucket(timestamp, calGranularity, resolvedLoc, bucketSeconds)
		key := struct {
			bucket bucketIntervalKey
			model  string
		}{bucket: bucketIntervalKey{start: bStart, end: bEnd}, model: CompactModelName(point.Model)}
		value := series[key]
		value.merge(point.Counters, point.CacheRateNumerator, point.CacheRateDenominator)
		series[key] = value
	}
	keys := make([]struct {
		bucket bucketIntervalKey
		model  string
	}, 0, len(series))
	for key := range series {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].bucket.start != keys[j].bucket.start {
			return keys[i].bucket.start < keys[j].bucket.start
		}
		return keys[i].model < keys[j].model
	})
	points := make([]ModelSeriesPoint, 0, len(keys))
	for _, key := range keys {
		bucket := series[key]
		startISO := time.Unix(key.bucket.start, 0).UTC().Format(time.RFC3339)
		endISO := time.Unix(key.bucket.end, 0).UTC().Format(time.RFC3339)
		points = append(points, ModelSeriesPoint{
			Hour:                 startISO,
			BucketStart:          startISO,
			BucketEnd:            endISO,
			Model:                key.model,
			CacheRateNumerator:   bucket.cacheRateNumerator,
			CacheRateDenominator: bucket.cacheRateDenominator,
			Counters:             bucket.counters,
		})
	}
	return StatsTrendResponse{SchemaVersion: 2, GeneratedAt: stats.GeneratedAt, Range: stats.Range, Scope: stats.Scope, TZName: tzName, BucketSeconds: bucketSeconds, ModelSeries: points}
}

func sortedStatsAPIKeys(refs map[string]struct{}, ciphertexts map[string]string) []APIKeyOption {
	values := make([]APIKeyOption, 0, len(refs))
	for ref := range refs {
		generation, hash, _ := apikey.ParseRef(ref)
		values = append(values, APIKeyOption{Ref: ref, Hash: hash, Generation: generation, Key: ciphertexts[ref]})
	}
	sort.Slice(values, func(i, j int) bool { return values[i].Ref < values[j].Ref })
	return values
}

func buildInitialStatsForRangeWithGranularity(data map[aggregateKey]Counters, since, lastUsed time.Time, queryRange Range, filter Filter, now time.Time, apiKeyCiphertexts map[string]string, granularity string) InitialStatsResponse {
	return buildInitialStatsWithOptions(data, since, lastUsed, queryRange, filter, now, apiKeyCiphertexts, granularity, QueryOptions{Scope: ScopeGenerate})
}

func buildInitialStatsWithOptions(data map[aggregateKey]Counters, since, lastUsed time.Time, queryRange Range, filter Filter, now time.Time, apiKeyCiphertexts map[string]string, granularity string, opts QueryOptions) InitialStatsResponse {
	scope := opts.normalizedScope()
	bucketSeconds, calGranularity, loc := resolveCalendarBucketStrategy(queryRange, since, now, granularity, opts)
	series := make(map[bucketIntervalKey]seriesBucket)
	models := make(map[string]compactModelAggregate)
	sources := make(map[string]struct{})
	apiKeyRefs := make(map[string]struct{})
	modelFreeFilter := filter.withoutModel()
	allModels := make(map[string]struct{})
	hasUntitledModel := false
	catalogFilter := filter.withoutModel()
	catalogFilter.Source = ""
	summary := Counters{}
	for key, rawCounters := range data {
		bucketTime := time.Unix(key.Hour, 0).UTC()
		if (!queryRange.Start.IsZero() && bucketTime.Before(queryRange.Start)) || (!queryRange.End.IsZero() && !bucketTime.Before(queryRange.End)) {
			continue
		}
		counters := rawCounters.ForScope(scope).ForDisplay()
		if counters.Requests == 0 {
			continue
		}
		dimensions := SanitizeDimensionsSource(key.Dimensions)
		if dimensions.Source != "" && catalogFilter.matches(dimensions) {
			sources[dimensions.Source] = struct{}{}
		}
		if modelFreeFilter.matches(dimensions) {
			if model := CompactModelName(dimensions.Model); model != "" {
				allModels[model] = struct{}{}
			} else if counters.Requests > 0 {
				hasUntitledModel = true
			}
		}
		if ref := apikey.Ref(dimensions.APIKeyGeneration, dimensions.APIKeyHash); ref != "" {
			apiKeyRefs[ref] = struct{}{}
		}
		if !filter.matches(dimensions) {
			continue
		}
		bStart, bEnd := calendarBucket(bucketTime, calGranularity, loc, bucketSeconds)
		sKey := bucketIntervalKey{start: bStart, end: bEnd}
		point := series[sKey]
		point.add(counters, dimensions)
		series[sKey] = point
		model := CompactModelName(dimensions.Model)
		value := models[model]
		value.add(counters, dimensions.Provider, dimensions.ExecutorType)
		models[model] = value
		summary.add(counters)
	}
	sourceValues := make([]string, 0, len(sources))
	for source := range sources {
		sourceValues = append(sourceValues, source)
	}
	sort.Strings(sourceValues)
	return InitialStatsResponse{SchemaVersion: 2, GeneratedAt: now.UTC(), Range: queryRange.Name, Scope: scope, TZName: opts.TZName, RetainedSince: since.UTC(), LastUsed: lastUsed.UTC(), BucketSeconds: bucketSeconds, Summary: summary, Models: sortedCompactModels(models), Series: sortedCompactSeriesIntervals(series), Sources: sourceValues, AllModels: sortedStringSet(allModels), HasUntitledModel: hasUntitledModel, APIKeys: sortedStatsAPIKeys(apiKeyRefs, apiKeyCiphertexts)}
}

func sortedStringSet(values map[string]struct{}) []string {
	keys := make([]string, 0, len(values))
	for value := range values {
		keys = append(keys, value)
	}
	sort.Strings(keys)
	return keys
}

func buildStatsTrendForRangeWithGranularity(data map[aggregateKey]Counters, since time.Time, queryRange Range, filter Filter, now time.Time, granularity string) StatsTrendResponse {
	return buildStatsTrendWithOptions(data, since, queryRange, filter, now, granularity, QueryOptions{Scope: ScopeGenerate})
}

func buildStatsTrendWithOptions(data map[aggregateKey]Counters, since time.Time, queryRange Range, filter Filter, now time.Time, granularity string, opts QueryOptions) StatsTrendResponse {
	scope := opts.normalizedScope()
	bucketSeconds, calGranularity, loc := resolveCalendarBucketStrategy(queryRange, since, now, granularity, opts)
	series := make(map[struct {
		bucket bucketIntervalKey
		model  string
	}]seriesBucket)
	for key, rawCounters := range data {
		bucketTime := time.Unix(key.Hour, 0).UTC()
		if (!queryRange.Start.IsZero() && bucketTime.Before(queryRange.Start)) || (!queryRange.End.IsZero() && !bucketTime.Before(queryRange.End)) {
			continue
		}
		dimensions := SanitizeDimensionsSource(key.Dimensions)
		if !filter.matches(dimensions) {
			continue
		}
		counters := rawCounters.ForScope(scope).ForDisplay()
		if counters.Requests == 0 {
			continue
		}
		bStart, bEnd := calendarBucket(bucketTime, calGranularity, loc, bucketSeconds)
		modelKey := struct {
			bucket bucketIntervalKey
			model  string
		}{bucket: bucketIntervalKey{start: bStart, end: bEnd}, model: CompactModelName(dimensions.Model)}
		point := series[modelKey]
		point.add(counters, dimensions)
		series[modelKey] = point
	}
	keys := make([]struct {
		bucket bucketIntervalKey
		model  string
	}, 0, len(series))
	for key := range series {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].bucket.start != keys[j].bucket.start {
			return keys[i].bucket.start < keys[j].bucket.start
		}
		return keys[i].model < keys[j].model
	})
	points := make([]ModelSeriesPoint, 0, len(keys))
	for _, key := range keys {
		bucket := series[key]
		startISO := time.Unix(key.bucket.start, 0).UTC().Format(time.RFC3339)
		endISO := time.Unix(key.bucket.end, 0).UTC().Format(time.RFC3339)
		points = append(points, ModelSeriesPoint{
			Hour:                 startISO,
			BucketStart:          startISO,
			BucketEnd:            endISO,
			Model:                key.model,
			CacheRateNumerator:   bucket.cacheRateNumerator,
			CacheRateDenominator: bucket.cacheRateDenominator,
			Counters:             bucket.counters,
		})
	}
	return StatsTrendResponse{SchemaVersion: 2, GeneratedAt: now.UTC(), Range: queryRange.Name, Scope: scope, TZName: opts.TZName, BucketSeconds: bucketSeconds, ModelSeries: points}
}

func buildGroupsForRange(data map[aggregateKey]Counters, queryRange Range, filter Filter, now time.Time, apiKeyCiphertexts map[string]string, spec GroupSpec) GroupStatsPage {
	return buildGroupsWithOptions(data, queryRange, filter, now, apiKeyCiphertexts, spec, QueryOptions{Scope: ScopeGenerate})
}

func buildGroupsWithOptions(data map[aggregateKey]Counters, queryRange Range, filter Filter, now time.Time, apiKeyCiphertexts map[string]string, spec GroupSpec, opts QueryOptions) GroupStatsPage {
	scope := opts.normalizedScope()
	groups := make(map[Dimensions]Counters)
	for key, rawCounters := range data {
		bucketTime := time.Unix(key.Hour, 0).UTC()
		if (!queryRange.Start.IsZero() && bucketTime.Before(queryRange.Start)) || (!queryRange.End.IsZero() && !bucketTime.Before(queryRange.End)) {
			continue
		}
		dimensions := SanitizeDimensionsSource(key.Dimensions)
		if !filter.matches(dimensions) {
			continue
		}
		counters := rawCounters.ForScope(scope).ForDisplay()
		if counters.Requests == 0 {
			continue
		}
		identity := groupIdentity(dimensions, spec)
		group := groups[identity]
		group.add(counters)
		groups[identity] = group
	}
	items := make([]GroupStats, 0, len(groups))
	for dimensions, counters := range groups {
		if ref := apikey.Ref(dimensions.APIKeyGeneration, dimensions.APIKeyHash); ref != "" {
			dimensions.APIKey = apiKeyCiphertexts[ref]
		}
		items = append(items, GroupStats{Dimensions: dimensions, Counters: counters, AverageLatencyNS: counters.averageLatencyNS(), AverageTTFTNS: counters.averageTTFTNS()})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].TotalTokens != items[j].TotalTokens {
			return items[i].TotalTokens > items[j].TotalTokens
		}
		return CompareDimensions(items[i].Dimensions, items[j].Dimensions) < 0
	})
	return GroupStatsPage{SchemaVersion: 2, GeneratedAt: now.UTC(), Range: queryRange.Name, Scope: scope, Items: items, Total: len(items)}
}

func queryCutoff(value string, now time.Time) (string, time.Time, error) {
	queryRange, err := presetUsageRange(value, now)
	return queryRange.Name, queryRange.Start, err
}

func presetUsageRange(value string, now time.Time) (Range, error) {
	now = now.UTC()
	switch value {
	case "", "24h":
		return Range{Name: "24h", Start: now.Add(-24 * time.Hour).Truncate(time.Minute)}, nil
	case "7d":
		return Range{Name: "7d", Start: now.Add(-7 * 24 * time.Hour).Truncate(time.Minute)}, nil
	case "30d":
		return Range{Name: "30d", Start: now.Add(-30 * 24 * time.Hour).Truncate(time.Minute)}, nil
	case "retention":
		return Range{Name: "retention"}, nil
	default:
		return Range{}, errs.WithStatus(400, "unsupported range %q", value)
	}
}

func RangeFromQuery(rangeValue, startValue, endValue string, now time.Time) (Range, error) {
	if startValue == "" && endValue == "" {
		return presetUsageRange(rangeValue, now)
	}
	if rangeValue != "" && rangeValue != "custom" {
		return Range{}, errs.WithStatus(400, "range must be custom when start and end are provided")
	}
	if startValue == "" || endValue == "" {
		return Range{}, errs.WithStatus(400, "start and end must be provided together")
	}
	start, err := time.Parse(time.RFC3339, startValue)
	if err != nil {
		return Range{}, errs.WithStatus(400, "invalid start time: %v", err)
	}
	end, err := time.Parse(time.RFC3339, endValue)
	if err != nil {
		return Range{}, errs.WithStatus(400, "invalid end time: %v", err)
	}
	start = start.UTC()
	end = end.UTC()
	if !start.Before(end) {
		return Range{}, errs.WithStatus(400, "start must be before end")
	}
	return Range{Name: "custom", Start: start, End: end}, nil
}

func (r Range) validate() error {
	if r.Name == "" {
		return fmt.Errorf("range name is required")
	}
	if !r.End.IsZero() && (r.Start.IsZero() || !r.Start.Before(r.End)) {
		return fmt.Errorf("invalid time range")
	}
	return nil
}

func CompareDimensions(left, right Dimensions) int {
	for _, comparison := range []int{
		cmp.Compare(left.Provider, right.Provider),
		cmp.Compare(left.ExecutorType, right.ExecutorType),
		cmp.Compare(left.Model, right.Model),
		cmp.Compare(left.ResponseModel, right.ResponseModel),
		cmp.Compare(left.Alias, right.Alias),
		cmp.Compare(left.Source, right.Source),
		cmp.Compare(left.APIKeyGeneration, right.APIKeyGeneration),
		cmp.Compare(left.APIKeyHash, right.APIKeyHash),
		cmp.Compare(left.AuthType, right.AuthType),
		cmp.Compare(left.ServiceTier, right.ServiceTier),
		cmp.Compare(left.ReasoningEffort, right.ReasoningEffort),
		cmp.Compare(boolInt(left.Failed), boolInt(right.Failed)),
		cmp.Compare(left.FailureStatus, right.FailureStatus),
	} {
		if comparison != 0 {
			return comparison
		}
	}
	return 0
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
