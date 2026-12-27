package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// EstimatedCost is calculated from one persisted request using the current model price.
type EstimatedCost struct {
	Priced                bool     `json:"priced"`
	Coverage              string   `json:"coverage,omitempty"`
	MissingReasons        []string `json:"missing_reasons,omitempty"`
	Source                string   `json:"source,omitempty"`
	AccountingMode        string   `json:"accounting_mode,omitempty"`
	PriceServiceTier      string   `json:"price_service_tier,omitempty"`
	PriceSpeedTier        string   `json:"price_speed_tier,omitempty"`
	TierThreshold         uint64   `json:"tier_threshold,omitempty"`
	ContextTokens         uint64   `json:"context_tokens,omitempty"`
	BillableInputTokens   uint64   `json:"billable_input_tokens,omitempty"`
	BilledCacheReadTokens uint64   `json:"billed_cache_read_tokens,omitempty"`
	InputUSD              float64  `json:"input_usd"`
	OutputUSD             float64  `json:"output_usd"`
	ReasoningUSD          float64  `json:"reasoning_usd,omitempty"`
	CacheReadUSD          float64  `json:"cache_read_usd"`
	CacheCreationUSD      float64  `json:"cache_creation_usd"`
	CacheCreation1hUSD    float64  `json:"cache_creation_1h_usd,omitempty"`
	TotalUSD              float64  `json:"total_usd"`
	ReportedCostUSD       *float64 `json:"reported_cost_usd,omitempty"`
}

type CostAmounts struct {
	MissingReasons          []string `json:"missing_reasons,omitempty"`
	Requests                uint64   `json:"requests"`
	PricedRequests          uint64   `json:"priced_requests"`
	PartiallyPricedRequests uint64   `json:"partially_priced_requests,omitempty"`
	UnpricedRequests        uint64   `json:"unpriced_requests"`
	Coverage                string   `json:"coverage,omitempty"`
	InputUSD                float64  `json:"input_usd"`
	OutputUSD               float64  `json:"output_usd"`
	ReasoningUSD            float64  `json:"reasoning_usd,omitempty"`
	CacheReadUSD            float64  `json:"cache_read_usd"`
	CacheCreationUSD        float64  `json:"cache_creation_usd"`
	CacheCreation1hUSD      float64  `json:"cache_creation_1h_usd,omitempty"`
	TotalUSD                float64  `json:"total_usd"`
	ReportedCostUSD         *float64 `json:"reported_cost_usd,omitempty"`
}

type ModelCostStats struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	CostAmounts
}

type CostSeriesPoint struct {
	Hour     string `json:"hour"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	CostAmounts
}

type MissingPriceStats struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Requests uint64 `json:"requests"`
}

type CostResponse struct {
	SchemaVersion     uint32              `json:"schema_version"`
	GeneratedAt       time.Time           `json:"generated_at"`
	Range             string              `json:"range"`
	Scope             string              `json:"scope,omitempty"`
	Currency          string              `json:"currency"`
	EstimateBasis     string              `json:"estimate_basis"`
	PriceBookRevision uint64              `json:"price_book_revision"`
	HighWater         uint64              `json:"high_water,omitempty"`
	DataGeneration    uint64              `json:"data_generation,omitempty"`
	Summary           CostAmounts         `json:"summary"`
	Models            []ModelCostStats    `json:"models"`
	Series            []CostSeriesPoint   `json:"series"`
	MissingPrices     []MissingPriceStats `json:"missing_prices"`
}

type GroupCostResult struct {
	PriceBookRevision uint64
	HighWater         uint64
	DataGeneration    uint64
	Scope             string
	Summary           CostAmounts
	Groups            map[Dimensions]CostAmounts
	PriceSources      map[Dimensions][]string
}

func (c *CostResponse) Redact() {}

func (c *CostResponse) Reveal(decrypt DecryptFunc) {}

const maxCostCacheEntries = 16

type costQuerySnapshot struct {
	Range         string
	Start         time.Time
	End           time.Time
	GeneratedAt   time.Time
	Prices        map[string]ModelPrice
	PriceSettings PriceSyncSettings
	PriceRevision uint64
	HighWater     uint64
	Generation    uint64
	Filter        Filter
	Scope         string
	readTx        *bolt.Tx
}

type costCacheKey struct {
	Range         string
	StartUnix     int64
	EndUnix       int64
	PriceRevision uint64
	HighWater     uint64
	Generation    uint64
	Filter        Filter
	Scope         string
}

type costFlight struct {
	done     chan struct{}
	response CostResponse
	err      error
}

type resolvedModelPrice struct {
	price     ModelPrice
	ambiguous bool
}

type modelPriceResolver struct {
	exact      map[string]ModelPrice
	settings   PriceSyncSettings
	normalized map[string]resolvedModelPrice
}

// newModelPriceResolver builds the normalized fallback index once per price-book snapshot.
func newModelPriceResolver(prices map[string]ModelPrice, settings PriceSyncSettings) modelPriceResolver {
	resolver := modelPriceResolver{exact: prices}
	normalizedSettings, err := NormalizePriceSyncSettings(settings)
	if err != nil {
		return resolver
	}
	resolver.settings = normalizedSettings
	resolver.normalized = make(map[string]resolvedModelPrice, len(prices))

	keys := make([]string, 0, len(prices))
	for key := range prices {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		comparison := ComparisonModelName(key, normalizedSettings)
		if comparison == "" {
			continue
		}
		price := prices[key]
		current, exists := resolver.normalized[comparison]
		if !exists {
			resolver.normalized[comparison] = resolvedModelPrice{price: price}
			continue
		}
		// Never choose arbitrarily when equivalent model names carry different billable rates.
		if !sameEditableModelPrice(current.price, price) {
			current.ambiguous = true
			resolver.normalized[comparison] = current
		}
	}
	return resolver
}

func (r modelPriceResolver) resolve(model string) (ModelPrice, bool) {
	// An explicit price key always wins over suffix or mapping fallback candidates.
	if price, ok := r.exact[model]; ok {
		return price, true
	}
	if len(r.normalized) == 0 {
		return ModelPrice{}, false
	}
	comparison := ComparisonModelName(model, r.settings)
	match, ok := r.normalized[comparison]
	if !ok || match.ambiguous {
		return ModelPrice{}, false
	}
	return match.price, true
}

func (s *Store) QueryCosts(rangeName string) (CostResponse, error) {
	queryRange, err := presetUsageRange(rangeName, time.Now().UTC())
	if err != nil {
		return CostResponse{}, err
	}
	return s.queryCosts(queryRange)
}

func (s *Store) queryCosts(queryRange Range) (CostResponse, error) {
	return s.QueryCostsByFilter(queryRange, Filter{})
}

func (s *Store) QueryCostsByFilter(queryRange Range, filter Filter) (CostResponse, error) {
	return s.QueryCostsWithOptions(queryRange, filter, QueryOptions{Scope: ScopeGenerate})
}

func (s *Store) QueryCostsWithOptions(queryRange Range, filter Filter, opts QueryOptions) (CostResponse, error) {
	snapshot, err := s.acquireCostSnapshot(queryRange, filter, opts)
	if err != nil {
		return CostResponse{}, err
	}
	defer snapshot.readTx.Rollback()
	key := costCacheKey{
		Range:         snapshot.Range,
		StartUnix:     snapshot.Start.UnixNano(),
		EndUnix:       snapshot.End.UnixNano(),
		PriceRevision: snapshot.PriceRevision,
		HighWater:     snapshot.HighWater,
		Generation:    snapshot.Generation,
		Filter:        snapshot.Filter,
		Scope:         snapshot.Scope,
	}

	s.costMu.Lock()
	if cached, ok := s.costCache[key]; ok {
		s.costMu.Unlock()
		return cloneCostResponse(cached), nil
	}
	if flight, ok := s.costFlights[key]; ok {
		s.costMu.Unlock()
		// Release this reader before waiting for another scan; it may block a writer.
		_ = snapshot.readTx.Rollback()
		<-flight.done
		return cloneCostResponse(flight.response), flight.err
	}
	flight := &costFlight{done: make(chan struct{})}
	s.costFlights[key] = flight
	hook := s.costScanHook
	s.costMu.Unlock()

	if hook != nil {
		hook()
	}
	response, _, err := s.scanCostsInternal(snapshot, nil)

	s.costMu.Lock()
	flight.response = cloneCostResponse(response)
	flight.err = err
	if err == nil {
		if _, exists := s.costCache[key]; !exists {
			s.costOrder = append(s.costOrder, key)
		}
		s.costCache[key] = cloneCostResponse(response)
		for len(s.costOrder) > maxCostCacheEntries {
			oldest := s.costOrder[0]
			s.costOrder = s.costOrder[1:]
			delete(s.costCache, oldest)
		}
	}
	delete(s.costFlights, key)
	close(flight.done)
	s.costMu.Unlock()
	return response, err
}

func (s *Store) acquireCostSnapshot(queryRange Range, filter Filter, opts QueryOptions) (costQuerySnapshot, error) {
	scope := opts.normalizedScope()
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	if s.closed {
		return costQuerySnapshot{}, ErrStoreClosed
	}
	resp := make(chan costSnapshotResult, 1)
	cmd := costSnapshotCommand{queryRange: queryRange, filter: filter, scope: scope, resp: resp}
	select {
	case <-s.done:
		return costQuerySnapshot{}, s.terminalFailure()
	case s.commands <- cmd:
	}
	result, err := waitResponse(s, resp)
	if err != nil {
		return costQuerySnapshot{}, err
	}
	if result.err != nil {
		return costQuerySnapshot{}, result.err
	}
	return result.snapshot, nil
}

func cloneCostResponse(input CostResponse) CostResponse {
	input.Summary.MissingReasons = append([]string(nil), input.Summary.MissingReasons...)
	input.Summary.ReportedCostUSD = cloneFloat64Ptr(input.Summary.ReportedCostUSD)
	input.Models = append([]ModelCostStats(nil), input.Models...)
	for i := range input.Models {
		input.Models[i].MissingReasons = append([]string(nil), input.Models[i].MissingReasons...)
		input.Models[i].ReportedCostUSD = cloneFloat64Ptr(input.Models[i].ReportedCostUSD)
	}
	input.Series = append([]CostSeriesPoint(nil), input.Series...)
	for i := range input.Series {
		input.Series[i].MissingReasons = append([]string(nil), input.Series[i].MissingReasons...)
		input.Series[i].ReportedCostUSD = cloneFloat64Ptr(input.Series[i].ReportedCostUSD)
	}
	input.MissingPrices = append([]MissingPriceStats(nil), input.MissingPrices...)
	return input
}

func cloneFloat64Ptr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func (s *Store) scanCostsInternal(snapshot costQuerySnapshot, groupSpec *GroupSpec) (CostResponse, GroupCostResult, error) {
	return s.scanCostsWithView(snapshot, groupSpec, func(fn func(*bolt.Tx) error) error { return fn(snapshot.readTx) })
}

func (s *Store) scanCostsWithView(snapshot costQuerySnapshot, groupSpec *GroupSpec, view func(func(*bolt.Tx) error) error) (CostResponse, GroupCostResult, error) {
	scope := snapshot.Scope
	if scope == "" {
		scope = ScopeGenerate
	}
	response := CostResponse{
		SchemaVersion:     1,
		GeneratedAt:       snapshot.GeneratedAt,
		Range:             snapshot.Range,
		Scope:             scope,
		Currency:          "USD",
		EstimateBasis:     "current_price_book",
		PriceBookRevision: snapshot.PriceRevision,
		HighWater:         snapshot.HighWater,
		DataGeneration:    snapshot.Generation,
	}
	groupResult := GroupCostResult{
		PriceBookRevision: snapshot.PriceRevision,
		HighWater:         snapshot.HighWater,
		DataGeneration:    snapshot.Generation,
		Scope:             scope,
	}
	var groupAmounts map[Dimensions]CostAmounts
	var groupSources map[Dimensions]map[string]struct{}
	if groupSpec != nil {
		groupAmounts = make(map[Dimensions]CostAmounts)
		groupSources = make(map[Dimensions]map[string]struct{})
	}
	type modelKey struct{ Provider, Model string }
	type seriesKey struct {
		Hour            int64
		Provider, Model string
	}
	models := make(map[modelKey]CostAmounts)
	series := make(map[seriesKey]CostAmounts)
	missing := make(map[modelKey]uint64)
	detailCounts := make(map[aggregateKey]uint64)
	resolver := newModelPriceResolver(snapshot.Prices, snapshot.PriceSettings)

	err := view(func(tx *bolt.Tx) error {
		requests := tx.Bucket(requestsBucket)
		if requests == nil {
			return errors.New("requests bucket is missing")
		}
		cursor := requests.Cursor()
		for key, value := seekRequestStart(cursor, snapshot.Start); key != nil; key, value = cursor.Next() {
			if len(key) != 16 || value == nil {
				continue
			}
			requestedAt := time.Unix(0, decodeInt64(key[:8])).UTC()
			if !snapshot.Start.IsZero() && requestedAt.Before(snapshot.Start) {
				continue
			}
			if !snapshot.End.IsZero() && !requestedAt.Before(snapshot.End) {
				break
			}
			var request RequestDetail
			if err := json.Unmarshal(value, &request); err != nil {
				return fmt.Errorf("decode request detail: %w", err)
			}
			if request.Sequence > snapshot.HighWater {
				continue
			}
			if !matchesScope(scope, request.NonGenerate) {
				continue
			}
			request.Dimensions = SanitizeDimensionsSource(request.Dimensions)
			if !snapshot.Filter.matches(request.Dimensions) {
				continue
			}
			dimensions := request.Dimensions
			dimensions.APIKey = ""
			bucket := aggregateKey{Hour: requestedAt.Truncate(time.Minute).Unix(), Dimensions: dimensions}
			detailCounts[bucket] = saturatingAdd(detailCounts[bucket], 1)
			request.EstimatedCost = nil
			cost := estimateRequestCostWithResolver(request, resolver)
			addEstimatedCost(&response.Summary, cost)
			if groupSpec != nil {
				id := groupIdentity(request.Dimensions, *groupSpec)
				id.APIKey = ""
				gAmt := groupAmounts[id]
				addEstimatedCost(&gAmt, cost)
				groupAmounts[id] = gAmt
				if cost.Source != "" {
					if groupSources[id] == nil {
						groupSources[id] = make(map[string]struct{})
					}
					groupSources[id][cost.Source] = struct{}{}
				}
				continue
			}
			provider := request.Provider
			model := CompactModelName(request.Model)
			mKey := modelKey{Provider: provider, Model: model}
			sKey := seriesKey{Hour: requestedAt.Truncate(time.Minute).Unix(), Provider: provider, Model: model}
			modelAmounts := models[mKey]
			seriesAmounts := series[sKey]
			addEstimatedCost(&modelAmounts, cost)
			addEstimatedCost(&seriesAmounts, cost)
			models[mKey] = modelAmounts
			series[sKey] = seriesAmounts
			// Only a request without a usable price belongs in the missing-price
			// list. A request that is unpriced for another reason (unclear
			// accounting basis, an unsupported tier) has a price, and a request
			// that is partly priced because one billing step has no price still
			// needs one.
			if slices.Contains(cost.MissingReasons, "missing_price") {
				missing[mKey]++
			}
		}
		missingDetails, err := missingCostRequestCounts(tx, snapshot, detailCounts)
		if err != nil {
			return err
		}
		for key, count := range missingDetails {
			addMissingRequestCosts(&response.Summary, count)
			if groupSpec != nil {
				id := groupIdentity(key.Dimensions, *groupSpec)
				id.APIKey = ""
				amount := groupAmounts[id]
				addMissingRequestCosts(&amount, count)
				groupAmounts[id] = amount
				continue
			}
			mKey := modelKey{Provider: key.Dimensions.Provider, Model: CompactModelName(key.Dimensions.Model)}
			sKey := seriesKey{Hour: key.Hour, Provider: mKey.Provider, Model: mKey.Model}
			modelAmount, seriesAmount := models[mKey], series[sKey]
			addMissingRequestCosts(&modelAmount, count)
			addMissingRequestCosts(&seriesAmount, count)
			models[mKey], series[sKey] = modelAmount, seriesAmount
		}
		return nil
	})
	if err != nil {
		return CostResponse{}, GroupCostResult{}, fmt.Errorf("query estimated costs: %w", err)
	}
	finalizeCostAmountsCoverage(&response.Summary)
	if groupSpec != nil {
		for k, amt := range groupAmounts {
			finalizeCostAmountsCoverage(&amt)
			groupAmounts[k] = amt
		}
		groupResult.Summary = response.Summary
		groupResult.Groups = groupAmounts
		groupResult.PriceSources = make(map[Dimensions][]string, len(groupSources))
		for k, srcs := range groupSources {
			list := make([]string, 0, len(srcs))
			for s := range srcs {
				list = append(list, s)
			}
			sort.Strings(list)
			groupResult.PriceSources[k] = list
		}
		return CostResponse{}, groupResult, nil
	}

	response.Models = make([]ModelCostStats, 0, len(models))
	for key, amounts := range models {
		finalizeCostAmountsCoverage(&amounts)
		response.Models = append(response.Models, ModelCostStats{Provider: key.Provider, Model: key.Model, CostAmounts: amounts})
	}
	sort.Slice(response.Models, func(i, j int) bool {
		if response.Models[i].TotalUSD != response.Models[j].TotalUSD {
			return response.Models[i].TotalUSD > response.Models[j].TotalUSD
		}
		if response.Models[i].Model != response.Models[j].Model {
			return response.Models[i].Model < response.Models[j].Model
		}
		return response.Models[i].Provider < response.Models[j].Provider
	})

	response.Series = make([]CostSeriesPoint, 0, len(series))
	for key, amounts := range series {
		finalizeCostAmountsCoverage(&amounts)
		response.Series = append(response.Series, CostSeriesPoint{
			Hour:        time.Unix(key.Hour, 0).UTC().Format(time.RFC3339),
			Provider:    key.Provider,
			Model:       key.Model,
			CostAmounts: amounts,
		})
	}
	sort.Slice(response.Series, func(i, j int) bool {
		if response.Series[i].Hour != response.Series[j].Hour {
			return response.Series[i].Hour < response.Series[j].Hour
		}
		if response.Series[i].Model != response.Series[j].Model {
			return response.Series[i].Model < response.Series[j].Model
		}
		return response.Series[i].Provider < response.Series[j].Provider
	})

	response.MissingPrices = make([]MissingPriceStats, 0, len(missing))
	for key, requests := range missing {
		response.MissingPrices = append(response.MissingPrices, MissingPriceStats{Provider: key.Provider, Model: key.Model, Requests: requests})
	}
	sort.Slice(response.MissingPrices, func(i, j int) bool {
		if response.MissingPrices[i].Requests != response.MissingPrices[j].Requests {
			return response.MissingPrices[i].Requests > response.MissingPrices[j].Requests
		}
		if response.MissingPrices[i].Model != response.MissingPrices[j].Model {
			return response.MissingPrices[i].Model < response.MissingPrices[j].Model
		}
		return response.MissingPrices[i].Provider < response.MissingPrices[j].Provider
	})
	return response, GroupCostResult{}, nil
}

// Count missing details only for complete minute buckets in this read snapshot.
// Partial boundary minutes cannot establish how many requests fall in the range.
func missingCostRequestCounts(tx *bolt.Tx, snapshot costQuerySnapshot, details map[aggregateKey]uint64) (map[aggregateKey]uint64, error) {
	hours := tx.Bucket(hoursBucket)
	if hours == nil {
		return nil, errors.New("hours bucket is missing")
	}
	expected := make(map[aggregateKey]uint64)
	cursor := hours.Cursor()
	key, value := cursor.First()
	if !snapshot.Start.IsZero() {
		key, value = cursor.Seek(encodeInt64(snapshot.Start.Truncate(time.Minute).Unix()))
	}
	for ; key != nil; key, value = cursor.Next() {
		if len(key) != 8 || value != nil {
			continue
		}
		start := time.Unix(decodeInt64(key), 0).UTC()
		if !snapshot.End.IsZero() && !start.Before(snapshot.End) {
			break
		}
		if (!snapshot.Start.IsZero() && start.Before(snapshot.Start)) || (!snapshot.End.IsZero() && start.Add(time.Minute).After(snapshot.End)) {
			continue
		}
		if err := hours.Bucket(key).ForEach(func(rawDimensions, rawCounters []byte) error {
			if rawCounters == nil {
				return nil
			}
			var dimensions Dimensions
			if err := json.Unmarshal(rawDimensions, &dimensions); err != nil {
				return fmt.Errorf("decode dimensions for cost coverage: %w", err)
			}
			dimensions = SanitizeDimensionsSource(dimensions)
			dimensions.APIKey = ""
			if !snapshot.Filter.matches(dimensions) {
				return nil
			}
			var counters Counters
			if err := json.Unmarshal(rawCounters, &counters); err != nil {
				return fmt.Errorf("decode counters for cost coverage: %w", err)
			}
			bucket := aggregateKey{Hour: start.Unix(), Dimensions: dimensions}
			expected[bucket] = saturatingAdd(expected[bucket], counters.ForScope(snapshot.Scope).Requests)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	for key, count := range expected {
		if count > details[key] {
			expected[key] = count - details[key]
		} else {
			delete(expected, key)
		}
	}
	return expected, nil
}

func addMissingRequestCosts(amounts *CostAmounts, count uint64) {
	amounts.Requests = saturatingAdd(amounts.Requests, count)
	amounts.UnpricedRequests = saturatingAdd(amounts.UnpricedRequests, count)
	if !slices.Contains(amounts.MissingReasons, "missing_request_details") {
		amounts.MissingReasons = append(amounts.MissingReasons, "missing_request_details")
		sort.Strings(amounts.MissingReasons)
	}
}

func finalizeCostAmountsCoverage(amounts *CostAmounts) {
	if amounts.Requests == 0 {
		amounts.Coverage = ""
		return
	}
	switch {
	case amounts.PricedRequests == 0:
		amounts.Coverage = "unpriced"
	case amounts.PartiallyPricedRequests == 0 && amounts.UnpricedRequests == 0:
		amounts.Coverage = "complete"
	default:
		amounts.Coverage = "partial"
	}
}

func addEstimatedCost(amounts *CostAmounts, cost EstimatedCost) {
	if len(cost.MissingReasons) > 0 {
		reasons := make(map[string]struct{}, len(amounts.MissingReasons)+len(cost.MissingReasons))
		for _, reason := range append(append([]string(nil), amounts.MissingReasons...), cost.MissingReasons...) {
			reasons[reason] = struct{}{}
		}
		amounts.MissingReasons = sortedSetKeys(reasons)
	}
	amounts.Requests++
	if cost.Priced {
		amounts.PricedRequests++
		if cost.Coverage == "partial" {
			amounts.PartiallyPricedRequests++
		}
	} else {
		amounts.UnpricedRequests++
	}
	amounts.InputUSD += cost.InputUSD
	amounts.OutputUSD += cost.OutputUSD
	amounts.ReasoningUSD += cost.ReasoningUSD
	amounts.CacheReadUSD += cost.CacheReadUSD
	amounts.CacheCreationUSD += cost.CacheCreationUSD
	amounts.CacheCreation1hUSD += cost.CacheCreation1hUSD
	amounts.TotalUSD += cost.TotalUSD
	if cost.ReportedCostUSD != nil {
		sum := *cost.ReportedCostUSD
		if amounts.ReportedCostUSD != nil {
			sum += *amounts.ReportedCostUSD
		}
		amounts.ReportedCostUSD = &sum
	}
}

func estimateRequestCost(request RequestDetail, prices map[string]ModelPrice) EstimatedCost {
	return estimateRequestCostWithResolver(request, newModelPriceResolver(prices, DefaultPriceSyncSettings()))
}

func reportedCostFromExtended(ext *UsageExtended) *float64 {
	if ext == nil || ext.CostDetails == nil {
		return nil
	}
	if ext.CostDetails.UpstreamInferenceCost != nil {
		v := *ext.CostDetails.UpstreamInferenceCost
		return &v
	}
	if ext.CostDetails.Cost != nil {
		v := *ext.CostDetails.Cost
		return &v
	}
	return nil
}

func resolveModelForRequestOrLeg(legModel string, request RequestDetail, resolver modelPriceResolver) (ModelPrice, bool) {
	candidates := make([]string, 0, 3)
	if legModel != "" {
		candidates = append(candidates, legModel)
	}
	if request.Model != "" && request.Model != legModel {
		candidates = append(candidates, request.Model)
	}
	if request.ResponseModel != "" && request.ResponseModel != request.Model && request.ResponseModel != legModel {
		candidates = append(candidates, request.ResponseModel)
	}
	for _, candidate := range candidates {
		if price, ok := resolver.resolve(candidate); ok {
			return price, true
		}
	}
	if request.Model == "" && request.ResponseModel == "" && legModel == "" {
		if price, ok := resolver.resolve(LegacyUntitledModelName); ok {
			return price, true
		}
	}
	return ModelPrice{}, false
}

// Price raw accounting legs against one price-book snapshot. Presentation totals
// never feed back into billing; unavailable rate components produce partial coverage.
func estimateRequestCostWithResolver(request RequestDetail, resolver modelPriceResolver) EstimatedCost {
	if request.RawTokens != nil {
		request.Counters = request.Counters.withTokenTotals(*request.RawTokens)
	}
	reportedUSD := reportedCostFromExtended(request.Extended)
	parentPrice, parentOK := resolveModelForRequestOrLeg("", request, resolver)
	legs, canonical := ResolveBillingLegsForDetail(request)

	// Unclassified/inconsistent unknown protocols without an explicit price accounting_mode
	// cannot safely be billed unless all overlap fields (cache/reasoning) are zero.
	usableInconsistent := canonical.Status == AccountingStatusInconsistent && canonical.Mode != AccountingModeUnknown &&
		canonical.OutputTotalTokens == saturatingAdd(canonical.NonReasoningOutputTokens, canonical.ReasoningTokens)
	if canonical.Status != AccountingStatusClassified && !usableInconsistent {
		if !parentOK {
			return EstimatedCost{
				Priced:          false,
				Coverage:        "unpriced",
				MissingReasons:  []string{"missing_price"},
				ReportedCostUSD: reportedUSD,
			}
		}
		explicitMode := strings.TrimSpace(parentPrice.AccountingMode)
		hasOverlaps := request.CacheReadTokens > 0 || request.CachedTokens > 0 || request.CacheCreationTokens > 0 || request.ReasoningTokens > 0
		if explicitMode == "" && hasOverlaps {
			return EstimatedCost{
				Priced:          false,
				Coverage:        "unpriced",
				MissingReasons:  []string{"ambiguous_accounting"},
				ReportedCostUSD: reportedUSD,
			}
		}
		if explicitMode == "" {
			explicitMode = defaultAccountingMode(request.Provider, request.ExecutorType)
		}
		var cacheKind cacheAccounting
		if explicitMode == accountingModeInputExcludesCache {
			cacheKind = cacheAccountingIndependent
		} else {
			cacheKind = cacheAccountingSubset
		}
		fallbackCanonical := canonicalForKnownHypothesis(Usage{
			Dimensions:             request.Dimensions,
			Counters:               request.Counters,
			CacheCreation5mTokens:  request.CacheCreation5mTokens,
			CacheCreation30mTokens: request.CacheCreation30mTokens,
			CacheCreation1hTokens:  request.CacheCreation1hTokens,
			CacheCreation12hTokens: request.CacheCreation12hTokens,
			Extended:               request.Extended,
		}, nil, request.Counters, cacheKind, reasoningAccountingIncludedInOutput)
		if fallbackCanonical.Status != AccountingStatusClassified {
			return EstimatedCost{
				Priced:          false,
				Coverage:        "unpriced",
				MissingReasons:  []string{"ambiguous_accounting"},
				ReportedCostUSD: reportedUSD,
			}
		}
		legs = []BillingLeg{{
			Type:      firstNonEmpty(request.Operation, "request"),
			Model:     request.Model,
			Canonical: fallbackCanonical,
		}}
	}

	speedTier := resolvedSpeedTier(request.Dimensions, request.Speed, request.ResponseServiceTier)
	serviceTier := ResolveEffectiveServiceTier(
		request.ServiceTier,
		request.EffectiveServiceTier,
		request.ResponseServiceTier,
		request.UpstreamServiceTier,
		speedTier,
	)

	var (
		totalResult   EstimatedCost
		pricedLegs    int
		missingReason = make(map[string]struct{})
		sourceSet     = make(map[string]struct{})
	)
	if usableInconsistent {
		missingReason["inconsistent_accounting"] = struct{}{}
	}
	addUnsupportedPricingReasons(request, missingReason)

	for i, leg := range legs {
		explicitIterationModel := canonical.HasIterations && leg.ExplicitModel
		var legPrice ModelPrice
		var ok bool
		if explicitIterationModel {
			legPrice, ok = resolver.resolve(leg.Model)
		} else {
			legPrice, ok = resolveModelForRequestOrLeg(leg.Model, request, resolver)
		}
		if !ok {
			if i == 0 && parentOK && !explicitIterationModel {
				legPrice = parentPrice
				ok = true
			}
		}
		if !ok {
			missingReason["missing_price"] = struct{}{}
			continue
		}
		pricedLegs++
		if legPrice.Source != "" {
			sourceSet[legPrice.Source] = struct{}{}
		}

		legCanon := leg.Canonical
		// Apply explicit ModelPrice.AccountingMode override on single-leg heuristic rows
		// while preserving authoritative Mode=Breakdown/Iterations splits.
		if legPrice.AccountingMode != "" && len(legs) == 1 && legCanon.Mode != AccountingModeBreakdown && legCanon.Mode != AccountingModeIterations {
			var cacheKind cacheAccounting
			if legPrice.AccountingMode == accountingModeInputExcludesCache {
				cacheKind = cacheAccountingIndependent
			} else {
				cacheKind = cacheAccountingSubset
			}
			_, rKind, _ := ClassifyProtocol(request.Dimensions)
			overridden := canonicalForKnownHypothesis(Usage{
				Dimensions:             request.Dimensions,
				Counters:               request.Counters,
				CacheCreation5mTokens:  request.CacheCreation5mTokens,
				CacheCreation30mTokens: request.CacheCreation30mTokens,
				CacheCreation1hTokens:  request.CacheCreation1hTokens,
				CacheCreation12hTokens: request.CacheCreation12hTokens,
				Extended:               request.Extended,
			}, nil, request.Counters, cacheKind, rKind)
			if overridden.Status == AccountingStatusClassified {
				legCanon = overridden
			}
		}

		modeStr := accountingModeInputIncludesCache
		if legCanon.CacheIncludedInInput != nil && !*legCanon.CacheIncludedInInput {
			modeStr = accountingModeInputExcludesCache
		} else if legPrice.AccountingMode != "" && legCanon.Mode != AccountingModeBreakdown && legCanon.Mode != AccountingModeIterations {
			modeStr = legPrice.AccountingMode
		}

		rates := legPrice.tokenRates()
		contextTiers := legPrice.ContextTiers
		appliedServiceTier := ""
		appliedSpeedTier := ""
		// Each schedule is a complete set of rates. A joint service/speed price
		// cannot be inferred by stacking two independent schedules.
		if serviceTier != "" && serviceTier != "standard" && serviceTier != "default" && speedTier != "" && speedTier != "standard" {
			missingReason["unsupported_tier_combination:"+serviceTier+"+"+speedTier] = struct{}{}
		}
		if speedTier != "" && speedTier != "standard" {
			if schedule, exists := legPrice.SpeedTiers[speedTier]; exists {
				rates = schedule.tokenRates()
				contextTiers = schedule.ContextTiers
				appliedSpeedTier = speedTier
			} else {
				missingReason["missing_speed_tier:"+speedTier] = struct{}{}
			}
		}
		if appliedSpeedTier == "" && serviceTier != "" {
			if schedule, exists := legPrice.ServiceTiers[serviceTier]; exists {
				rates = schedule.tokenRates()
				contextTiers = schedule.ContextTiers
				appliedServiceTier = serviceTier
			} else if serviceTier != "standard" && serviceTier != "default" {
				missingReason["missing_service_tier:"+serviceTier] = struct{}{}
			}
		}

		contextTokens := legCanon.InputTotalTokens
		var selectedThreshold uint64
		for _, tier := range contextTiers {
			if contextTokens > tier.Threshold && tier.Threshold >= selectedThreshold {
				rates = tier.tokenRates()
				selectedThreshold = tier.Threshold
			}
		}

		// Input pricing (with optional audio modality split when single-leg aligns with request counters).
		billableInput := legCanon.UncachedInputTokens
		var inputUSD float64
		if len(legs) == 1 && request.Extended != nil && request.Extended.Modalities != nil &&
			request.Extended.Modalities.AudioInputTokens != nil && *request.Extended.Modalities.AudioInputTokens > 0 {
			mod := request.Extended.Modalities
			audioIn := *mod.AudioInputTokens
			validSplit := audioIn <= legCanon.InputTotalTokens
			if legCanon.CacheReadTokens > 0 || legCanon.CacheCreationTokens > 0 {
				if mod.CachedAudioTokens == nil || *mod.CachedAudioTokens > audioIn || *mod.CachedAudioTokens > legCanon.CacheReadTokens || legCanon.CacheCreationTokens > 0 {
					validSplit = false
				} else {
					audioIn -= *mod.CachedAudioTokens
				}
			} else if mod.CachedAudioTokens != nil && *mod.CachedAudioTokens > 0 {
				validSplit = false
			}
			if audioIn > billableInput {
				validSplit = false
			}
			if !validSplit {
				missingReason["ambiguous_modality_cache:input_audio"] = struct{}{}
				inputUSD = tokenCostUSD(billableInput, rates.Input)
			} else if rates.InputAudio > 0 {
				inputUSD += tokenCostUSD(audioIn, rates.InputAudio)
				inputUSD += tokenCostUSD(billableInput-audioIn, rates.Input)
			} else {
				missingReason["missing_modality_rate:input_audio"] = struct{}{}
				inputUSD = tokenCostUSD(billableInput, rates.Input)
			}
		} else {
			inputUSD = tokenCostUSD(billableInput, rates.Input)
		}

		// Output pricing: ReasoningUSD and ImageOutput sub-breakdowns sit INSIDE OutputUSD.
		var outputUSD, reasoningUSD float64
		nonReasoningOut := legCanon.NonReasoningOutputTokens
		reasoningOut := legCanon.ReasoningTokens
		if len(legs) == 1 && request.Extended != nil && request.Extended.Modalities != nil {
			mod := request.Extended.Modalities
			var deducted uint64
			if mod.AudioOutputTokens != nil && *mod.AudioOutputTokens > 0 {
				ao := *mod.AudioOutputTokens
				if ao <= nonReasoningOut {
					if rates.OutputAudio > 0 {
						outputUSD += tokenCostUSD(ao, rates.OutputAudio)
						deducted += ao
					} else {
						missingReason["missing_modality_rate:output_audio"] = struct{}{}
					}
				} else {
					missingReason["inconsistent_modality:output_audio"] = struct{}{}
				}
			}
			if mod.ImageOutputTokens != nil && *mod.ImageOutputTokens > 0 {
				io := *mod.ImageOutputTokens
				if io <= nonReasoningOut-deducted {
					if rates.ImageOutput > 0 {
						outputUSD += tokenCostUSD(io, rates.ImageOutput)
						deducted += io
					} else {
						missingReason["missing_modality_rate:image_output"] = struct{}{}
					}
				} else {
					missingReason["inconsistent_modality:image_output"] = struct{}{}
				}
			}
			nonReasoningOut -= deducted
		}
		reasoningRate := rates.Reasoning
		if reasoningRate == 0 {
			reasoningRate = rates.Output
		}
		reasoningUSD = tokenCostUSD(reasoningOut, reasoningRate)
		if rates.Reasoning > 0 && reasoningOut > 0 {
			outputUSD += tokenCostUSD(nonReasoningOut, rates.Output) + reasoningUSD
		} else {
			// Keep base-rate arithmetic unchanged; ReasoningUSD is a subtotal.
			outputUSD += tokenCostUSD(saturatingAdd(nonReasoningOut, reasoningOut), rates.Output)
		}

		// Per-image count pricing (only single leg, added as output cost if configured).
		if len(legs) == 1 && request.Extended != nil && request.Extended.ImageCount != nil && *request.Extended.ImageCount > 0 {
			if rates.ImageCount > 0 {
				outputUSD += float64(*request.Extended.ImageCount) * rates.ImageCount
			} else if rates.ImageOutput == 0 || request.Extended.Modalities == nil || request.Extended.Modalities.ImageOutputTokens == nil || *request.Extended.Modalities.ImageOutputTokens == 0 {
				missingReason["missing_modality_rate:image_count"] = struct{}{}
			}
		}

		cacheReadUSD := tokenCostUSD(legCanon.CacheReadTokens, rates.CacheRead)

		// Cache creation TTL pricing (1hUSD is already included inside cacheCreationUSD).
		var cacheCreationUSD, cacheCreation1hUSD float64
		w5m, w30m, w1h, w12h := legCanon.CacheCreation5mTokens, legCanon.CacheCreation30mTokens, legCanon.CacheCreation1hTokens, legCanon.CacheCreation12hTokens
		ttlSum := saturatingAdd(saturatingAdd(w5m, w30m), saturatingAdd(w1h, w12h))
		remWrite := uint64(0)
		if legCanon.CacheCreationTokens > ttlSum {
			remWrite = legCanon.CacheCreationTokens - ttlSum
		}
		defaultWriteRate := rates.CacheCreation
		if defaultWriteRate == 0 && rates.CacheCreation5m > 0 {
			defaultWriteRate = rates.CacheCreation5m
		}
		if w5m > 0 {
			rate5m := rates.CacheCreation5m
			if rate5m == 0 {
				rate5m = defaultWriteRate
			}
			cacheCreationUSD += tokenCostUSD(w5m, rate5m)
		}
		if w30m > 0 {
			rate30m := rates.CacheCreation30m
			if rate30m == 0 {
				rate30m = defaultWriteRate
				missingReason["missing_ttl_rate:30m"] = struct{}{}
			}
			cacheCreationUSD += tokenCostUSD(w30m, rate30m)
		}
		if w1h > 0 {
			rate1h := rates.CacheCreation1h
			if rate1h == 0 {
				rate1h = defaultWriteRate
				missingReason["missing_ttl_rate:1h"] = struct{}{}
			}
			c1hUSD := tokenCostUSD(w1h, rate1h)
			cacheCreation1hUSD += c1hUSD
			cacheCreationUSD += c1hUSD
		}
		if w12h > 0 {
			rate12h := rates.CacheCreation12h
			if rate12h == 0 {
				rate12h = defaultWriteRate
				missingReason["missing_ttl_rate:12h"] = struct{}{}
			}
			cacheCreationUSD += tokenCostUSD(w12h, rate12h)
		}
		if remWrite > 0 {
			cacheCreationUSD += tokenCostUSD(remWrite, defaultWriteRate)
		}

		if pricedLegs == 1 {
			totalResult.AccountingMode = modeStr
			totalResult.PriceServiceTier = appliedServiceTier
			totalResult.PriceSpeedTier = appliedSpeedTier
			totalResult.TierThreshold = selectedThreshold
		}
		totalResult.ContextTokens = saturatingAdd(totalResult.ContextTokens, contextTokens)
		totalResult.BillableInputTokens = saturatingAdd(totalResult.BillableInputTokens, billableInput)
		totalResult.BilledCacheReadTokens = saturatingAdd(totalResult.BilledCacheReadTokens, legCanon.CacheReadTokens)
		totalResult.InputUSD += inputUSD
		totalResult.OutputUSD += outputUSD
		totalResult.ReasoningUSD += reasoningUSD
		totalResult.CacheReadUSD += cacheReadUSD
		totalResult.CacheCreationUSD += cacheCreationUSD
		totalResult.CacheCreation1hUSD += cacheCreation1hUSD
	}

	if pricedLegs == 0 {
		reasons := sortedSetKeys(missingReason)
		if len(reasons) == 0 {
			reasons = []string{"missing_price"}
		}
		return EstimatedCost{
			Priced:          false,
			Coverage:        "unpriced",
			MissingReasons:  reasons,
			ReportedCostUSD: reportedUSD,
		}
	}

	sources := sortedSetKeys(sourceSet)
	totalResult.Priced = true
	totalResult.Source = firstNonEmpty(strings.Join(sources, ","), parentPrice.Source)
	totalResult.TotalUSD = totalResult.InputUSD + totalResult.OutputUSD + totalResult.CacheReadUSD + totalResult.CacheCreationUSD
	totalResult.ReportedCostUSD = reportedUSD
	totalResult.MissingReasons = sortedSetKeys(missingReason)
	if len(totalResult.MissingReasons) > 0 || pricedLegs < len(legs) {
		totalResult.Coverage = "partial"
	} else {
		totalResult.Coverage = "complete"
	}
	return totalResult
}

// Preserve token estimates while making unsupported billing units visible to callers.
func addUnsupportedPricingReasons(request RequestDetail, reasons map[string]struct{}) {
	var details *UsageCacheDetailsRecord
	if request.Extended != nil {
		details = request.Extended.CacheDetails
	}
	w5m, w30m, w1h, w12h := collectTTLCreationBuckets(request.CacheCreation5mTokens, request.CacheCreation30mTokens, request.CacheCreation1hTokens, request.CacheCreation12hTokens, details)
	if saturatingAdd(saturatingAdd(w5m, w30m), saturatingAdd(w1h, w12h)) > usageForDetail(request).Counters.CacheCreationTokens {
		reasons["inconsistent_cache_creation_ttl"] = struct{}{}
	}
	if geo := strings.ToLower(strings.TrimSpace(request.InferenceGeo)); geo != "" && geo != "global" {
		reasons["unsupported_inference_geo:"+geo] = struct{}{}
	}
	ext := request.Extended
	if ext == nil {
		return
	}
	for _, iteration := range ext.Iterations {
		var w5m, w1h uint64
		if iteration.CacheCreation5mTokens != nil {
			w5m = *iteration.CacheCreation5mTokens
		}
		if iteration.CacheCreation1hTokens != nil {
			w1h = *iteration.CacheCreation1hTokens
		}
		a, b, c, d := collectTTLCreationBuckets(w5m, 0, w1h, 0, iteration.CacheCreation)
		if iteration.CacheCreationInputTokens != nil && saturatingAdd(saturatingAdd(a, b), saturatingAdd(c, d)) > *iteration.CacheCreationInputTokens {
			reasons["inconsistent_cache_creation_ttl"] = struct{}{}
		}
	}
	positive := func(value *uint64) bool { return value != nil && *value > 0 }
	if positive(ext.WebSearchRequests) {
		reasons["unsupported_tool_pricing"] = struct{}{}
	}
	if tools := ext.ToolUsageDetails; tools != nil {
		for _, value := range []*uint64{tools.WebSearchCalls, tools.WebSearchQueries, tools.WebFetchCalls,
			tools.CodeExecutionCalls, tools.FileSearchCalls, tools.MCPCalls, tools.DocumentSearchCalls,
			tools.XSearchCalls, tools.ImageGenerationCalls, tools.NumServerSideToolsUsed} {
			if positive(value) {
				reasons["unsupported_tool_pricing"] = struct{}{}
			}
		}
		for _, value := range tools.Extra {
			if value > 0 {
				reasons["unsupported_tool_pricing"] = struct{}{}
			}
		}
	}
	if media := ext.MediaCounts; media != nil && media.AudioSeconds != nil && *media.AudioSeconds > 0 {
		mod := ext.Modalities
		if mod == nil || (!positive(mod.AudioInputTokens) && !positive(mod.AudioOutputTokens)) {
			reasons["unsupported_media_pricing"] = struct{}{}
		}
	}
	for _, measurement := range ext.Measurements {
		if measurement.Value != nil && *measurement.Value > 0 {
			reasons["unsupported_measurement_pricing:"+measurement.Name] = struct{}{}
		}
	}
}

func sortedSetKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// defaultAccountingMode delegates to cacheAccountingForDimensions so cost
// calculation follows the same provider cache-accounting rules as statistics.
func defaultAccountingMode(provider, executor string) string {
	if kind, known := cacheAccountingForDimensions(Dimensions{Provider: provider, ExecutorType: executor}); known && kind == cacheAccountingIndependent {
		return accountingModeInputExcludesCache
	}
	return accountingModeInputIncludesCache
}

func tokenCostUSD(tokens uint64, pricePerMillion float64) float64 {
	return float64(tokens) * pricePerMillion / 1_000_000
}
