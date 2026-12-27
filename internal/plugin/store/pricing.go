package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxModelPriceEntries = 10_000
	maxContextPriceTiers = 16
	maxServiceTierPrices = 16
	maxTokenPricePerM    = 1_000_000.0

	accountingModeInputExcludesCache = "input_excludes_cache"
	accountingModeInputIncludesCache = "input_includes_cache"

	PriceSourceManual    = "manual"
	PriceSourceModelsDev = "models.dev"
)

// TokenRates stores USD prices per one million tokens for each billable counter
// (and USD per image when ImageCount > 0).
type TokenRates struct {
	Input            float64 `json:"input"`
	Output           float64 `json:"output"`
	CacheRead        float64 `json:"cache_read"`
	CacheCreation    float64 `json:"cache_creation"`
	CacheCreation5m  float64 `json:"cache_creation_5m,omitempty"`
	CacheCreation30m float64 `json:"cache_creation_30m,omitempty"`
	CacheCreation1h  float64 `json:"cache_creation_1h,omitempty"`
	CacheCreation12h float64 `json:"cache_creation_12h,omitempty"`
	InputAudio       float64 `json:"input_audio,omitempty"`
	OutputAudio      float64 `json:"output_audio,omitempty"`
	Reasoning        float64 `json:"reasoning,omitempty"`
	ImageOutput      float64 `json:"image_output,omitempty"`
	ImageCount       float64 `json:"image_count,omitempty"`
}

// ContextPriceTier replaces the base rates when one request exceeds Threshold context tokens.
type ContextPriceTier struct {
	Threshold        uint64  `json:"threshold"`
	Input            float64 `json:"input"`
	Output           float64 `json:"output"`
	CacheRead        float64 `json:"cache_read"`
	CacheCreation    float64 `json:"cache_creation"`
	CacheCreation5m  float64 `json:"cache_creation_5m,omitempty"`
	CacheCreation30m float64 `json:"cache_creation_30m,omitempty"`
	CacheCreation1h  float64 `json:"cache_creation_1h,omitempty"`
	CacheCreation12h float64 `json:"cache_creation_12h,omitempty"`
	InputAudio       float64 `json:"input_audio,omitempty"`
	OutputAudio      float64 `json:"output_audio,omitempty"`
	Reasoning        float64 `json:"reasoning,omitempty"`
	ImageOutput      float64 `json:"image_output,omitempty"`
	ImageCount       float64 `json:"image_count,omitempty"`
}

// ServiceTierPrice replaces the base price schedule for one request service or speed tier.
// It may define its own context tiers because catalog mode pricing can vary by
// both tier and context size.
type ServiceTierPrice struct {
	Input            float64            `json:"input"`
	Output           float64            `json:"output"`
	CacheRead        float64            `json:"cache_read"`
	CacheCreation    float64            `json:"cache_creation"`
	CacheCreation5m  float64            `json:"cache_creation_5m,omitempty"`
	CacheCreation30m float64            `json:"cache_creation_30m,omitempty"`
	CacheCreation1h  float64            `json:"cache_creation_1h,omitempty"`
	CacheCreation12h float64            `json:"cache_creation_12h,omitempty"`
	InputAudio       float64            `json:"input_audio,omitempty"`
	OutputAudio      float64            `json:"output_audio,omitempty"`
	Reasoning        float64            `json:"reasoning,omitempty"`
	ImageOutput      float64            `json:"image_output,omitempty"`
	ImageCount       float64            `json:"image_count,omitempty"`
	ContextTiers     []ContextPriceTier `json:"context_tiers,omitempty"`
}

// ModelPrice stores the active rates and optional synchronization provenance for one model.
type ModelPrice struct {
	Input            float64                     `json:"input"`
	Output           float64                     `json:"output"`
	CacheRead        float64                     `json:"cache_read"`
	CacheCreation    float64                     `json:"cache_creation"`
	CacheCreation5m  float64                     `json:"cache_creation_5m,omitempty"`
	CacheCreation30m float64                     `json:"cache_creation_30m,omitempty"`
	CacheCreation1h  float64                     `json:"cache_creation_1h,omitempty"`
	CacheCreation12h float64                     `json:"cache_creation_12h,omitempty"`
	InputAudio       float64                     `json:"input_audio,omitempty"`
	OutputAudio      float64                     `json:"output_audio,omitempty"`
	Reasoning        float64                     `json:"reasoning,omitempty"`
	ImageOutput      float64                     `json:"image_output,omitempty"`
	ImageCount       float64                     `json:"image_count,omitempty"`
	ContextTiers     []ContextPriceTier          `json:"context_tiers,omitempty"`
	ServiceTiers     map[string]ServiceTierPrice `json:"service_tiers,omitempty"`
	SpeedTiers       map[string]ServiceTierPrice `json:"speed_tiers,omitempty"`
	AccountingMode   string                      `json:"accounting_mode,omitempty"`
	Source           string                      `json:"source,omitempty"`
	CatalogProvider  string                      `json:"catalog_provider,omitempty"`
	CatalogModel     string                      `json:"catalog_model,omitempty"`
	UpdatedAt        time.Time                   `json:"updated_at,omitempty"`
}

type PriceSyncMapping struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type PriceSyncSettings struct {
	ProviderPriority []string           `json:"provider_priority"`
	IgnoredSuffixes  []string           `json:"ignored_suffixes"`
	Mappings         []PriceSyncMapping `json:"mappings"`
}

type PriceSyncMetadata struct {
	Source        string    `json:"source"`
	CompletedAt   time.Time `json:"completed_at"`
	Observed      int       `json:"observed"`
	Matched       int       `json:"matched"`
	Created       int       `json:"created"`
	Updated       int       `json:"updated"`
	SkippedManual int       `json:"skipped_manual"`
	Unmatched     int       `json:"unmatched"`
}

type ModelPricesResponse struct {
	SchemaVersion uint32                `json:"schema_version"`
	Revision      uint64                `json:"revision"`
	Prices        map[string]ModelPrice `json:"prices"`
	SyncSettings  PriceSyncSettings     `json:"sync_settings"`
	LastSync      *PriceSyncMetadata    `json:"last_sync,omitempty"`
	SavedAt       *time.Time            `json:"saved_at,omitempty"`
	// StoreEpoch identifies the database instance this book was read from.
	// Every write must echo it, so a page that was opened before a restore,
	// reset, or reopen cannot write into the database that replaced it.
	StoreEpoch string `json:"store_epoch"`
	// EntryVersions maps each model to the opaque version of its own entry.
	// A single-entry write echoes the version it edited, so concurrent edits
	// of different models never conflict while edits of the same model do.
	// An absent model has version "".
	EntryVersions map[string]string `json:"entry_versions"`
	// SettingsVersion is the version of the price matching settings, echoed by
	// settings writes and by reference-price restores that matched with them.
	SettingsVersion string `json:"settings_version"`
	// EntryLimit and OverEntryLimit tell the dashboard when a pre-limit
	// persisted book exceeds the limit, so growth can stay blocked while the
	// user removes entries.
	EntryLimit     int  `json:"entry_limit"`
	OverEntryLimit bool `json:"over_entry_limit"`
}

// PriceEntryVersion derives an opaque version from a price entry's effective
// content: rates, context, service, and speed tiers, accounting mode, and
// provenance. The last-updated timestamp is left out on purpose, because a
// whole-book save refreshes it for entries the writer did not touch. The
// version therefore changes only when this entry really changes.
func PriceEntryVersion(price ModelPrice) string {
	price.UpdatedAt = time.Time{}
	return contentVersion(price)
}

// PriceSyncSettingsVersion is PriceEntryVersion for normalized price matching
// settings (provider priority, ignored suffixes, and model mappings), which
// take part in every price lookup.
func PriceSyncSettingsVersion(settings PriceSyncSettings) string {
	return contentVersion(settings)
}

func contentVersion(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		// ModelPrice and PriceSyncSettings only hold JSON-safe types; keep the
		// result deterministic and distinct from any real version anyway.
		return "invalid:" + err.Error()
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:8])
}

func DefaultPriceSyncSettings() PriceSyncSettings {
	return PriceSyncSettings{
		ProviderPriority: []string{"openai", "google", "anthropic"},
		IgnoredSuffixes: []string{
			"-thinking", "-preview", "-high", "-low", "(thinking)", "(xhigh)", "(high)", "(low)",
		},
	}
}

func NormalizePriceSyncSettings(input PriceSyncSettings) (PriceSyncSettings, error) {
	defaults := DefaultPriceSyncSettings()
	result := PriceSyncSettings{}
	if len(input.ProviderPriority) == 0 {
		result.ProviderPriority = append([]string(nil), defaults.ProviderPriority...)
	} else {
		seen := make(map[string]struct{}, len(input.ProviderPriority))
		for _, raw := range input.ProviderPriority {
			value := NormalizeCatalogName(raw)
			if value == "" {
				continue
			}
			if _, exists := seen[value]; exists {
				continue
			}
			seen[value] = struct{}{}
			result.ProviderPriority = append(result.ProviderPriority, value)
		}
		if len(result.ProviderPriority) == 0 {
			result.ProviderPriority = append([]string(nil), defaults.ProviderPriority...)
		}
	}
	if len(input.IgnoredSuffixes) == 0 {
		result.IgnoredSuffixes = append([]string(nil), defaults.IgnoredSuffixes...)
	} else {
		seen := make(map[string]struct{}, len(input.IgnoredSuffixes))
		for _, raw := range input.IgnoredSuffixes {
			value := strings.ToLower(strings.TrimSpace(raw))
			if value == "" {
				continue
			}
			if !validOptionalDimension(value) {
				return PriceSyncSettings{}, fmt.Errorf("ignored model suffix %q is invalid or too long", raw)
			}
			if _, exists := seen[value]; exists {
				continue
			}
			seen[value] = struct{}{}
			result.IgnoredSuffixes = append(result.IgnoredSuffixes, value)
		}
		if len(result.IgnoredSuffixes) == 0 {
			result.IgnoredSuffixes = append([]string(nil), defaults.IgnoredSuffixes...)
		}
	}
	if len(input.Mappings) > MaxModelPriceEntries {
		return PriceSyncSettings{}, fmt.Errorf("model price mappings must contain at most %d entries", MaxModelPriceEntries)
	}
	seenMappings := make(map[string]struct{}, len(input.Mappings))
	for _, mapping := range input.Mappings {
		source := NormalizeCatalogName(mapping.Source)
		target := NormalizeCatalogName(mapping.Target)
		if source == "" || target == "" {
			return PriceSyncSettings{}, fmt.Errorf("model price mappings require non-empty source and target")
		}
		key := source + "\x00" + target
		if _, exists := seenMappings[key]; exists {
			continue
		}
		seenMappings[key] = struct{}{}
		result.Mappings = append(result.Mappings, PriceSyncMapping{Source: source, Target: target})
	}
	return result, nil
}

func (p ModelPrice) tokenRates() TokenRates {
	return TokenRates{
		Input:            p.Input,
		Output:           p.Output,
		CacheRead:        p.CacheRead,
		CacheCreation:    p.CacheCreation,
		CacheCreation5m:  p.CacheCreation5m,
		CacheCreation30m: p.CacheCreation30m,
		CacheCreation1h:  p.CacheCreation1h,
		CacheCreation12h: p.CacheCreation12h,
		InputAudio:       p.InputAudio,
		OutputAudio:      p.OutputAudio,
		Reasoning:        p.Reasoning,
		ImageOutput:      p.ImageOutput,
		ImageCount:       p.ImageCount,
	}
}

func (t ContextPriceTier) tokenRates() TokenRates {
	return TokenRates{
		Input:            t.Input,
		Output:           t.Output,
		CacheRead:        t.CacheRead,
		CacheCreation:    t.CacheCreation,
		CacheCreation5m:  t.CacheCreation5m,
		CacheCreation30m: t.CacheCreation30m,
		CacheCreation1h:  t.CacheCreation1h,
		CacheCreation12h: t.CacheCreation12h,
		InputAudio:       t.InputAudio,
		OutputAudio:      t.OutputAudio,
		Reasoning:        t.Reasoning,
		ImageOutput:      t.ImageOutput,
		ImageCount:       t.ImageCount,
	}
}

func (p ServiceTierPrice) tokenRates() TokenRates {
	return TokenRates{
		Input:            p.Input,
		Output:           p.Output,
		CacheRead:        p.CacheRead,
		CacheCreation:    p.CacheCreation,
		CacheCreation5m:  p.CacheCreation5m,
		CacheCreation30m: p.CacheCreation30m,
		CacheCreation1h:  p.CacheCreation1h,
		CacheCreation12h: p.CacheCreation12h,
		InputAudio:       p.InputAudio,
		OutputAudio:      p.OutputAudio,
		Reasoning:        p.Reasoning,
		ImageOutput:      p.ImageOutput,
		ImageCount:       p.ImageCount,
	}
}

// NormalizeModelPrices validates a price book supplied by a caller whose final
// size is known up front, so the entry limit applies to the input itself.
func NormalizeModelPrices(input map[string]ModelPrice) (map[string]ModelPrice, error) {
	return normalizeModelPrices(input, true)
}

// normalizeModelPricesUnbounded validates every entry without a total-count
// limit. It is for books whose final size is only known after they are merged
// into the live one (synchronization, whole-book replacement) and for books
// read back from disk that were written before the merge result was checked.
// Callers that write must still pass the merged book through
// checkPriceBookCapacity.
func normalizeModelPricesUnbounded(input map[string]ModelPrice) (map[string]ModelPrice, error) {
	return normalizeModelPrices(input, false)
}

func normalizeModelPrices(input map[string]ModelPrice, enforceLimit bool) (map[string]ModelPrice, error) {
	if enforceLimit && len(input) > MaxModelPriceEntries {
		return nil, fmt.Errorf("model prices must contain at most %d entries", MaxModelPriceEntries)
	}
	result := make(map[string]ModelPrice, len(input))
	seen := make(map[string]string, len(input))
	for rawModel, rawPrice := range input {
		model := strings.TrimSpace(rawModel)
		if model == "" {
			return nil, fmt.Errorf("model price name must not be empty")
		}
		if !utf8.ValidString(model) || utf8.RuneCountInString(model) > MaxDimensionRunes {
			return nil, fmt.Errorf("model price name %q is invalid or too long", model)
		}
		if previous, exists := seen[model]; exists {
			return nil, fmt.Errorf("model price names %q and %q normalize to the same model", previous, rawModel)
		}
		seen[model] = rawModel

		price, err := normalizeModelPrice(model, rawPrice)
		if err != nil {
			return nil, err
		}
		if price.Source == "" {
			price.Source = PriceSourceManual
		}
		result[model] = price
	}
	return result, nil
}

func normalizeModelPrice(model string, price ModelPrice) (ModelPrice, error) {
	if err := validateTokenRates(price.tokenRates(), model, "base"); err != nil {
		return ModelPrice{}, err
	}
	price.AccountingMode = strings.TrimSpace(price.AccountingMode)
	switch price.AccountingMode {
	case "", accountingModeInputExcludesCache, accountingModeInputIncludesCache:
	default:
		return ModelPrice{}, fmt.Errorf("accounting mode for model %q must be %q or %q", model, accountingModeInputExcludesCache, accountingModeInputIncludesCache)
	}

	price.Source = strings.TrimSpace(price.Source)
	switch price.Source {
	case "", PriceSourceManual, PriceSourceModelsDev:
	default:
		return ModelPrice{}, fmt.Errorf("price source for model %q is invalid", model)
	}
	price.CatalogProvider = strings.TrimSpace(price.CatalogProvider)
	price.CatalogModel = strings.TrimSpace(price.CatalogModel)
	if !validOptionalDimension(price.CatalogProvider) || !validOptionalDimension(price.CatalogModel) {
		return ModelPrice{}, fmt.Errorf("catalog identity for model %q is invalid or too long", model)
	}

	tiers, err := normalizeContextPriceTiers(model, "", price.ContextTiers)
	if err != nil {
		return ModelPrice{}, err
	}
	price.ContextTiers = tiers

	serviceTiers, err := normalizeTierPriceMap(model, "service tier", price.ServiceTiers)
	if err != nil {
		return ModelPrice{}, err
	}
	price.ServiceTiers = serviceTiers
	speedTiers, err := normalizeTierPriceMap(model, "speed tier", price.SpeedTiers)
	if err != nil {
		return ModelPrice{}, err
	}
	price.SpeedTiers = speedTiers
	return price, nil
}

func normalizeTierPriceMap(model, kind string, input map[string]ServiceTierPrice) (map[string]ServiceTierPrice, error) {
	if len(input) > maxServiceTierPrices {
		return nil, fmt.Errorf("model %q must contain at most %d %s prices", model, maxServiceTierPrices, kind)
	}
	if len(input) == 0 {
		return nil, nil
	}
	out := make(map[string]ServiceTierPrice, len(input))
	for rawTier, rawSchedule := range input {
		tier := strings.ToLower(strings.TrimSpace(rawTier))
		if tier == "" || !validOptionalDimension(tier) {
			return nil, fmt.Errorf("%s %q for model %q is invalid or too long", kind, rawTier, model)
		}
		if _, exists := out[tier]; exists {
			return nil, fmt.Errorf("%s prices for model %q normalize to the same tier %q", kind, model, tier)
		}
		if err := validateTokenRates(rawSchedule.tokenRates(), model, kind+" "+tier); err != nil {
			return nil, err
		}
		scheduleTiers, err := normalizeContextPriceTiers(model, kind+" "+tier+" ", rawSchedule.ContextTiers)
		if err != nil {
			return nil, err
		}
		rawSchedule.ContextTiers = scheduleTiers
		out[tier] = rawSchedule
	}
	return out, nil
}

func normalizeContextPriceTiers(model, scope string, input []ContextPriceTier) ([]ContextPriceTier, error) {
	if len(input) > maxContextPriceTiers {
		return nil, fmt.Errorf("model %q must contain at most %d %scontext price tiers", model, maxContextPriceTiers, scope)
	}
	tiers := append([]ContextPriceTier(nil), input...)
	sort.Slice(tiers, func(i, j int) bool { return tiers[i].Threshold < tiers[j].Threshold })
	for index := range tiers {
		tier := tiers[index]
		if tier.Threshold == 0 {
			return nil, fmt.Errorf("%scontext price threshold for model %q must be greater than zero", scope, model)
		}
		if index > 0 && tiers[index-1].Threshold == tier.Threshold {
			return nil, fmt.Errorf("%scontext price thresholds for model %q must be unique", scope, model)
		}
		if err := validateTokenRates(tier.tokenRates(), model, fmt.Sprintf("%scontext tier %d", scope, tier.Threshold)); err != nil {
			return nil, err
		}
	}
	return tiers, nil
}

func validateTokenRates(rates TokenRates, model, scope string) error {
	for _, value := range []struct {
		name  string
		price float64
	}{
		{name: "input", price: rates.Input},
		{name: "output", price: rates.Output},
		{name: "cache read", price: rates.CacheRead},
		{name: "cache creation", price: rates.CacheCreation},
		{name: "cache creation 5m", price: rates.CacheCreation5m},
		{name: "cache creation 30m", price: rates.CacheCreation30m},
		{name: "cache creation 1h", price: rates.CacheCreation1h},
		{name: "cache creation 12h", price: rates.CacheCreation12h},
		{name: "input audio", price: rates.InputAudio},
		{name: "output audio", price: rates.OutputAudio},
		{name: "reasoning", price: rates.Reasoning},
		{name: "image output", price: rates.ImageOutput},
		{name: "image count", price: rates.ImageCount},
	} {
		if err := validateTokenPrice(value.price, model, scope+" "+value.name); err != nil {
			return err
		}
	}
	return nil
}

func validateTokenPrice(value float64, model, kind string) error {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > maxTokenPricePerM {
		return fmt.Errorf("%s price for model %q must be between 0 and %.0f USD per 1M tokens", kind, model, maxTokenPricePerM)
	}
	return nil
}

func validOptionalDimension(value string) bool {
	return value == "" || utf8.ValidString(value) && utf8.RuneCountInString(value) <= MaxDimensionRunes
}

func sameContextTiers(left, right []ContextPriceTier) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func sameTierPriceMaps(left, right map[string]ServiceTierPrice) bool {
	if len(left) != len(right) {
		return false
	}
	for tier, leftSchedule := range left {
		rightSchedule, ok := right[tier]
		if !ok || leftSchedule.tokenRates() != rightSchedule.tokenRates() || !sameContextTiers(leftSchedule.ContextTiers, rightSchedule.ContextTiers) {
			return false
		}
	}
	return true
}

func sameEditableModelPrice(left, right ModelPrice) bool {
	return left.tokenRates() == right.tokenRates() &&
		left.AccountingMode == right.AccountingMode &&
		sameContextTiers(left.ContextTiers, right.ContextTiers) &&
		sameTierPriceMaps(left.ServiceTiers, right.ServiceTiers) &&
		sameTierPriceMaps(left.SpeedTiers, right.SpeedTiers)
}

func cloneTierPriceMap(input map[string]ServiceTierPrice) map[string]ServiceTierPrice {
	if len(input) == 0 {
		return nil
	}
	out := make(map[string]ServiceTierPrice, len(input))
	for tier, schedule := range input {
		schedule.ContextTiers = append([]ContextPriceTier(nil), schedule.ContextTiers...)
		out[tier] = schedule
	}
	return out
}

func CloneModelPrices(input map[string]ModelPrice) map[string]ModelPrice {
	result := make(map[string]ModelPrice, len(input))
	for model, price := range input {
		price.ContextTiers = append([]ContextPriceTier(nil), price.ContextTiers...)
		price.ServiceTiers = cloneTierPriceMap(price.ServiceTiers)
		price.SpeedTiers = cloneTierPriceMap(price.SpeedTiers)
		result[model] = price
	}
	return result
}

func clonePriceSyncSettings(input PriceSyncSettings) PriceSyncSettings {
	return PriceSyncSettings{
		ProviderPriority: append([]string(nil), input.ProviderPriority...),
		IgnoredSuffixes:  append([]string(nil), input.IgnoredSuffixes...),
		Mappings:         append([]PriceSyncMapping(nil), input.Mappings...),
	}
}

func clonePriceSyncMetadata(input *PriceSyncMetadata) *PriceSyncMetadata {
	if input == nil {
		return nil
	}
	result := *input
	return &result
}

func cloneTimePtr(input *time.Time) *time.Time {
	if input == nil {
		return nil
	}
	result := *input
	return &result
}

func ComparisonModelName(value string, settings PriceSyncSettings) string {
	value = NormalizeCatalogName(value)
	for _, mapping := range settings.Mappings {
		if value == mapping.Source {
			value = mapping.Target
			break
		}
	}
	for {
		previous := value
		for _, suffix := range settings.IgnoredSuffixes {
			if strings.HasSuffix(value, suffix) {
				value = strings.TrimSpace(strings.TrimSuffix(value, suffix))
				break
			}
		}
		if value == previous {
			return value
		}
	}
}

func NormalizeCatalogName(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	parts := strings.Split(value, "/")
	return strings.TrimSpace(parts[len(parts)-1])
}
