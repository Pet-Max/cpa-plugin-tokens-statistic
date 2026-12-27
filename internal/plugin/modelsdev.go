package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
	"io"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	modelsDevCatalogURL      = "https://models.dev/api.json"
	modelsDevRequestTimeout  = 15 * time.Second
	modelsDevMaxResponseSize = 16 << 20
	modelsDevMaxModels       = 20_000
)

type modelsDevFetcher struct {
	client *http.Client
	url    string
}

type modelsDevProvider struct {
	ID     string                    `json:"id"`
	Name   string                    `json:"name"`
	Label  string                    `json:"label"`
	Models map[string]modelsDevModel `json:"models"`
}

type modelsDevModel struct {
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	Cost         *modelsDevCost         `json:"cost"`
	Experimental *modelsDevExperimental `json:"experimental"`
}

type modelsDevExperimental struct {
	Modes map[string]modelsDevMode `json:"modes"`
}

type modelsDevMode struct {
	Cost     *modelsDevCost        `json:"cost"`
	Provider modelsDevModeProvider `json:"provider"`
}

type modelsDevModeProvider struct {
	Body modelsDevModeBody `json:"body"`
}

type modelsDevModeBody struct {
	ServiceTier string `json:"service_tier"`
	Speed       string `json:"speed"`
}

type modelsDevCost struct {
	Input           float64             `json:"input"`
	Output          float64             `json:"output"`
	CacheRead       float64             `json:"cache_read"`
	CacheCreation   float64             `json:"cache_write"`
	CacheCreation5m float64             `json:"cache_write_5m"`
	CacheCreation1h float64             `json:"cache_write_1h"`
	InputAudio      float64             `json:"input_audio"`
	OutputAudio     float64             `json:"output_audio"`
	Reasoning       float64             `json:"reasoning"`
	ImageOutput     float64             `json:"image_output"`
	Tiers           []modelsDevCostTier `json:"tiers"`
}

type modelsDevCostTier struct {
	Input           float64           `json:"input"`
	Output          float64           `json:"output"`
	CacheRead       float64           `json:"cache_read"`
	CacheCreation   float64           `json:"cache_write"`
	CacheCreation5m float64           `json:"cache_write_5m"`
	CacheCreation1h float64           `json:"cache_write_1h"`
	InputAudio      float64           `json:"input_audio"`
	OutputAudio     float64           `json:"output_audio"`
	Reasoning       float64           `json:"reasoning"`
	ImageOutput     float64           `json:"image_output"`
	Tier            modelsDevTierKind `json:"tier"`
}

type modelsDevTierKind struct {
	Type string `json:"type"`
	Size uint64 `json:"size"`
}

type modelsDevCandidate struct {
	provider string
	model    string
	price    store.ModelPrice
	rank     int
}

type modelsDevMatchResult struct {
	Prices    map[string]store.ModelPrice
	Observed  int
	Matched   int
	Unmatched int
}

// beginPriceSync claims the batch synchronization slot so two batch runs
// cannot fetch the catalog and race each other. The returned function releases it.
func (r *pluginRuntime) beginPriceSync() (func(), error) {
	r.priceSyncMu.Lock()
	if r.priceSyncing {
		r.priceSyncMu.Unlock()
		return nil, errs.WithStatus(http.StatusConflict, "model price synchronization is already running")
	}
	r.priceSyncing = true
	r.priceSyncMu.Unlock()
	return func() {
		r.priceSyncMu.Lock()
		r.priceSyncing = false
		r.priceSyncMu.Unlock()
	}, nil
}

// currentPriceContext returns the store and the catalog fetcher to use, or an error.
func (r *pluginRuntime) currentPriceContext() (*store.Store, *modelsDevFetcher, error) {
	r.mu.RLock()
	st := r.store
	fetcher := r.modelsDevFetcher
	r.mu.RUnlock()
	if st == nil {
		return nil, nil, errs.WithStatus(http.StatusServiceUnavailable, "plugin storage is not initialized")
	}
	if fetcher == nil {
		fetcher = newModelsDevFetcher()
	}
	return st, fetcher, nil
}

// syncModelsDev runs the batch models.dev synchronization for sourceModels.
// It uses only the persisted matching settings: settings typed into the form
// but not saved must not change how any model's price is looked up. epoch must
// be the database instance the caller read, and the merged book is committed
// only if it is still the live one and its revision did not move meanwhile.
func (r *pluginRuntime) syncModelsDev(epoch string, sourceModels []string) (store.ModelPricesResponse, error) {
	release, err := r.beginPriceSync()
	if err != nil {
		return store.ModelPricesResponse{}, err
	}
	defer release()

	st, fetcher, err := r.currentPriceContext()
	if err != nil {
		return store.ModelPricesResponse{}, err
	}
	priceBook, err := st.QueryPriceBook()
	if err != nil {
		return store.ModelPricesResponse{}, err
	}
	if priceBook.StoreEpoch != epoch {
		return store.ModelPricesResponse{}, errStoreEpochMismatch
	}
	activeSettings := priceBook.SyncSettings
	models, err := normalizeSyncModels(sourceModels)
	if err != nil {
		return store.ModelPricesResponse{}, errs.WithStatus(http.StatusBadRequest, "%v", err)
	}
	catalog, err := fetchModelsDevCatalog(fetcher)
	if err != nil {
		return store.ModelPricesResponse{}, publicModelsDevError(err)
	}
	now := time.Now().UTC()
	matched, err := matchModelsDevPrices(catalog, models, activeSettings, now)
	if err != nil {
		return store.ModelPricesResponse{}, errs.WithStatus(http.StatusBadGateway, "models.dev returned an invalid price catalog")
	}
	metadata := store.PriceSyncMetadata{
		Source:      store.PriceSourceModelsDev,
		CompletedAt: now,
		Observed:    matched.Observed,
		Matched:     matched.Matched,
		Unmatched:   matched.Unmatched,
	}
	return st.ApplyModelPriceSync(matched.Prices, activeSettings, metadata, priceBook.Revision, epoch)
}

// restoreModelReferencePrice replaces one model's price with its models.dev
// reference price in a single commit. Cached entry and settings versions are
// preflighted against expected versions before fetching the remote catalog so
// stale callers receive a 409 conflict promptly without triggering an external
// request or having an unmatched catalog result mask concurrency conflicts;
// nothing is deleted up front, an unmatched model or failed fetch leaves the
// stored price untouched, and the store commit re-verifies all versions
// atomically. Changes to other models do not block it.
func (r *pluginRuntime) restoreModelReferencePrice(epoch, model string, expectedEntryVersion, expectedSettingsVersion string) (store.ModelPricesResponse, error) {
	st, fetcher, err := r.currentPriceContext()
	if err != nil {
		return store.ModelPricesResponse{}, err
	}
	priceBook, err := st.QueryPriceBook()
	if err != nil {
		return store.ModelPricesResponse{}, err
	}
	if priceBook.StoreEpoch != epoch {
		return store.ModelPricesResponse{}, errStoreEpochMismatch
	}
	models, err := normalizeSyncModels([]string{model})
	if err != nil {
		return store.ModelPricesResponse{}, errs.WithStatus(http.StatusBadRequest, "%v", err)
	}
	// A name made of blanks only normalizes to no model at all: nothing is looked up for it.
	if len(models) != 1 {
		return store.ModelPricesResponse{}, errs.WithStatus(http.StatusBadRequest, "model price name must not be empty")
	}
	if priceBook.EntryVersions[models[0]] != expectedEntryVersion {
		return store.ModelPricesResponse{}, store.PriceEntryConflictError(models[0])
	}
	if priceBook.SettingsVersion != expectedSettingsVersion {
		return store.ModelPricesResponse{}, store.ErrSyncSettingsConflict
	}
	activeSettings := priceBook.SyncSettings
	catalog, err := fetchModelsDevCatalog(fetcher)
	if err != nil {
		return store.ModelPricesResponse{}, publicModelsDevError(err)
	}
	matched, err := matchModelsDevPrices(catalog, models, activeSettings, time.Now().UTC())
	if err != nil {
		return store.ModelPricesResponse{}, errs.WithStatus(http.StatusBadGateway, "models.dev returned an invalid price catalog")
	}
	if matched.Matched == 0 || len(matched.Prices) != 1 {
		return store.ModelPricesResponse{}, errs.WithCode(http.StatusUnprocessableEntity, "reference_price_unmatched", "models.dev has no reference price for model %q; the stored price was kept", models[0])
	}
	return st.RestoreModelReferencePrice(models[0], matched.Prices[models[0]], expectedEntryVersion, expectedSettingsVersion, epoch)
}

func fetchModelsDevCatalog(fetcher *modelsDevFetcher) (map[string]modelsDevProvider, error) {
	ctx, cancel := context.WithTimeout(context.Background(), modelsDevRequestTimeout)
	defer cancel()
	return fetcher.fetch(ctx)
}

func normalizeSyncModels(input []string) ([]string, error) {
	if len(input) > store.MaxModelPriceEntries {
		return nil, fmt.Errorf("model synchronization must contain at most %d models", store.MaxModelPriceEntries)
	}
	seen := make(map[string]struct{}, len(input))
	models := make([]string, 0, len(input))
	for _, raw := range input {
		model := strings.TrimSpace(raw)
		if model == "" {
			continue
		}
		if !utf8.ValidString(model) || utf8.RuneCountInString(model) > store.MaxDimensionRunes {
			return nil, fmt.Errorf("synchronized model name %q is invalid or too long", model)
		}
		if _, exists := seen[model]; exists {
			continue
		}
		seen[model] = struct{}{}
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("model synchronization requires at least one CLIProxyAPI model")
	}
	sort.Strings(models)
	return models, nil
}

func publicModelsDevError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return errs.WithStatus(http.StatusGatewayTimeout, "models.dev synchronization timed out")
	}
	return errs.WithStatus(http.StatusBadGateway, "models.dev synchronization failed")
}

func newModelsDevFetcher() *modelsDevFetcher {
	expected, _ := url.Parse(modelsDevCatalogURL)
	client := &http.Client{
		Timeout: modelsDevRequestTimeout,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("models.dev redirected too many times")
			}
			if request.URL.Scheme != "https" || !strings.EqualFold(request.URL.Host, expected.Host) {
				return errors.New("models.dev redirect must remain on the HTTPS models.dev host")
			}
			return nil
		},
	}
	return &modelsDevFetcher{client: client, url: modelsDevCatalogURL}
}

func (f *modelsDevFetcher) fetch(ctx context.Context) (map[string]modelsDevProvider, error) {
	if f == nil || f.client == nil {
		return nil, errors.New("models.dev HTTP client is unavailable")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url, nil)
	if err != nil {
		return nil, fmt.Errorf("create models.dev request: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "tokens-statistic/"+version)
	response, err := f.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("fetch models.dev catalog: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch models.dev catalog: HTTP %d", response.StatusCode)
	}
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return nil, fmt.Errorf("fetch models.dev catalog: expected application/json response")
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, modelsDevMaxResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("read models.dev catalog: %w", err)
	}
	if len(body) > modelsDevMaxResponseSize {
		return nil, fmt.Errorf("read models.dev catalog: response exceeds %d bytes", modelsDevMaxResponseSize)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	var catalog map[string]modelsDevProvider
	if err := decoder.Decode(&catalog); err != nil {
		return nil, fmt.Errorf("decode models.dev catalog: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("decode models.dev catalog: trailing JSON value")
		}
		return nil, fmt.Errorf("decode models.dev catalog: %w", err)
	}
	if len(catalog) == 0 {
		return nil, errors.New("decode models.dev catalog: no providers found")
	}
	count := 0
	for _, provider := range catalog {
		count += len(provider.Models)
		if count > modelsDevMaxModels {
			return nil, fmt.Errorf("decode models.dev catalog: more than %d models", modelsDevMaxModels)
		}
	}
	return catalog, nil
}

func matchModelsDevPrices(catalog map[string]modelsDevProvider, observed []string, settings store.PriceSyncSettings, now time.Time) (modelsDevMatchResult, error) {
	normalizedSettings, err := store.NormalizePriceSyncSettings(settings)
	if err != nil {
		return modelsDevMatchResult{}, err
	}
	priority := make(map[string]int, len(normalizedSettings.ProviderPriority))
	for rank, provider := range normalizedSettings.ProviderPriority {
		priority[provider] = rank
	}

	candidates := make(map[string]modelsDevCandidate)
	for providerKey, provider := range catalog {
		providerName := firstNonEmpty(provider.ID, provider.Name, provider.Label, providerKey)
		normalizedProvider := store.NormalizeCatalogName(providerName)
		rank, prioritized := priority[normalizedProvider]
		if !prioritized {
			rank = len(priority)
		}
		for modelKey, model := range provider.Models {
			if model.Cost == nil {
				continue
			}
			catalogModel := firstNonEmpty(model.ID, modelKey, model.Name)
			comparison := store.ComparisonModelName(catalogModel, normalizedSettings)
			if comparison == "" {
				continue
			}
			price := modelPriceFromModelsDev(model, normalizedProvider, catalogModel, now)
			candidate := modelsDevCandidate{provider: normalizedProvider, model: catalogModel, price: price, rank: rank}
			current, exists := candidates[comparison]
			if !exists || candidateLess(candidate, current) {
				candidates[comparison] = candidate
			}
		}
	}

	uniqueObserved := make(map[string]struct{}, len(observed))
	for _, raw := range observed {
		model := strings.TrimSpace(raw)
		if model != "" {
			uniqueObserved[model] = struct{}{}
		}
	}
	models := make([]string, 0, len(uniqueObserved))
	for model := range uniqueObserved {
		models = append(models, model)
	}
	sort.Strings(models)

	result := modelsDevMatchResult{Prices: make(map[string]store.ModelPrice), Observed: len(models)}
	for _, model := range models {
		candidate, ok := candidates[store.ComparisonModelName(model, normalizedSettings)]
		if !ok {
			result.Unmatched++
			continue
		}
		result.Prices[model] = candidate.price
		result.Matched++
	}
	normalized, err := store.NormalizeModelPrices(result.Prices)
	if err != nil {
		return modelsDevMatchResult{}, fmt.Errorf("validate synchronized model prices: %w", err)
	}
	result.Prices = normalized
	return result, nil
}

func modelPriceFromModelsDev(catalogModel modelsDevModel, provider, model string, now time.Time) store.ModelPrice {
	cost := *catalogModel.Cost
	price := store.ModelPrice{
		Input:           cost.Input,
		Output:          cost.Output,
		CacheRead:       cost.CacheRead,
		CacheCreation:   cost.CacheCreation,
		CacheCreation5m: cost.CacheCreation5m,
		CacheCreation1h: cost.CacheCreation1h,
		InputAudio:      cost.InputAudio,
		OutputAudio:     cost.OutputAudio,
		Reasoning:       cost.Reasoning,
		ImageOutput:     cost.ImageOutput,
		Source:          store.PriceSourceModelsDev,
		CatalogProvider: provider,
		CatalogModel:    model,
		UpdatedAt:       now.UTC(),
	}
	for _, tier := range cost.Tiers {
		if tier.Tier.Type != "context" || tier.Tier.Size == 0 {
			continue
		}
		price.ContextTiers = append(price.ContextTiers, store.ContextPriceTier{
			Threshold:       tier.Tier.Size,
			Input:           tier.Input,
			Output:          tier.Output,
			CacheRead:       tier.CacheRead,
			CacheCreation:   tier.CacheCreation,
			CacheCreation5m: tier.CacheCreation5m,
			CacheCreation1h: tier.CacheCreation1h,
			InputAudio:      tier.InputAudio,
			OutputAudio:     tier.OutputAudio,
			Reasoning:       tier.Reasoning,
			ImageOutput:     tier.ImageOutput,
		})
	}
	if catalogModel.Experimental != nil {
		modeNames := make([]string, 0, len(catalogModel.Experimental.Modes))
		for name := range catalogModel.Experimental.Modes {
			modeNames = append(modeNames, name)
		}
		sort.Strings(modeNames)
		for _, name := range modeNames {
			mode := catalogModel.Experimental.Modes[name]
			if mode.Cost == nil {
				continue
			}
			schedule := serviceTierPriceFromModelsDev(*mode.Cost)
			if serviceTier := strings.ToLower(strings.TrimSpace(mode.Provider.Body.ServiceTier)); serviceTier != "" {
				if price.ServiceTiers == nil {
					price.ServiceTiers = make(map[string]store.ServiceTierPrice)
				}
				if _, exists := price.ServiceTiers[serviceTier]; !exists {
					price.ServiceTiers[serviceTier] = schedule
				}
			}
			if speed := strings.ToLower(strings.TrimSpace(mode.Provider.Body.Speed)); speed != "" {
				if price.SpeedTiers == nil {
					price.SpeedTiers = make(map[string]store.ServiceTierPrice)
				}
				if _, exists := price.SpeedTiers[speed]; !exists {
					price.SpeedTiers[speed] = schedule
				}
			}
		}
	}
	return price
}

func serviceTierPriceFromModelsDev(cost modelsDevCost) store.ServiceTierPrice {
	price := store.ServiceTierPrice{
		Input: cost.Input, Output: cost.Output, CacheRead: cost.CacheRead, CacheCreation: cost.CacheCreation,
		CacheCreation5m: cost.CacheCreation5m, CacheCreation1h: cost.CacheCreation1h,
		InputAudio: cost.InputAudio, OutputAudio: cost.OutputAudio, Reasoning: cost.Reasoning, ImageOutput: cost.ImageOutput,
	}
	for _, tier := range cost.Tiers {
		if tier.Tier.Type != "context" || tier.Tier.Size == 0 {
			continue
		}
		price.ContextTiers = append(price.ContextTiers, store.ContextPriceTier{
			Threshold: tier.Tier.Size, Input: tier.Input, Output: tier.Output,
			CacheRead: tier.CacheRead, CacheCreation: tier.CacheCreation,
			CacheCreation5m: tier.CacheCreation5m, CacheCreation1h: tier.CacheCreation1h,
			InputAudio: tier.InputAudio, OutputAudio: tier.OutputAudio, Reasoning: tier.Reasoning, ImageOutput: tier.ImageOutput,
		})
	}
	return price
}

func candidateLess(left, right modelsDevCandidate) bool {
	if left.rank != right.rank {
		return left.rank < right.rank
	}
	if left.provider != right.provider {
		return left.provider < right.provider
	}
	return left.model < right.model
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
