package store

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
	"math"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	minRequestUnixNanoTime = time.Unix(0, math.MinInt64).UTC()
	maxRequestUnixNanoTime = time.Unix(0, math.MaxInt64).UTC()
)

func (s *Store) QueryRequests(rangeName string, offset, limit int, model string) (RequestPage, error) {
	queryRange, err := presetUsageRange(rangeName, time.Now().UTC())
	if err != nil {
		return RequestPage{}, err
	}
	return s.queryRequestPage(queryRange, offset, limit, model)
}

func (s *Store) queryRequestPage(queryRange Range, offset, limit int, model string) (RequestPage, error) {
	return s.QueryRequestPageByFilter(queryRange, offset, limit, model, Filter{}, "")
}

func (s *Store) queryRequestPageBySource(queryRange Range, offset, limit int, model, source, resultFilter string) (RequestPage, error) {
	return s.QueryRequestPageByFilter(queryRange, offset, limit, model, newUsageFilter(source, ""), resultFilter)
}

func (s *Store) QueryRequestPageByFilter(queryRange Range, offset, limit int, model string, filter Filter, resultFilter string) (RequestPage, error) {
	return s.QueryRequestPageWithOptions(queryRange, offset, limit, model, filter, resultFilter, QueryOptions{Scope: ScopeGenerate})
}

func (s *Store) QueryRequestPageWithOptions(queryRange Range, offset, limit int, model string, filter Filter, resultFilter string, opts QueryOptions) (RequestPage, error) {
	return s.QueryRequestPageWithModelKind(queryRange, offset, limit, model, ModelKind(""), filter, resultFilter, opts)
}

// QueryRequestPageWithModelKind filters the page by the table's model under
// an explicit kind (see ModelKind), next to the dashboard-wide filter.
func (s *Store) QueryRequestPageWithModelKind(queryRange Range, offset, limit int, model string, modelKind ModelKind, filter Filter, resultFilter string, opts QueryOptions) (RequestPage, error) {
	scope := opts.normalizedScope()
	result, err := requestStore(s, func(resp chan requestQueryResult) any {
		return requestQueryCommand{queryRange: queryRange, offset: offset, limit: limit, model: model, modelKind: modelKind, filter: filter, result: resultFilter, scope: scope, resp: resp}
	})
	if err != nil {
		return RequestPage{}, err
	}
	return result.page, result.err
}

func (a *storeActor) queryRequestsWithScope(queryRange Range, offset, limit int, model string, modelKind ModelKind, filter Filter, resultFilter, scope string, now time.Time) (RequestPage, error) {
	if err := queryRange.validate(); err != nil {
		return RequestPage{}, errs.WithStatus(400, "%v", err)
	}
	scope, err := ParseScope(scope)
	if err != nil {
		return RequestPage{}, err
	}
	if offset < 0 {
		return RequestPage{}, errs.WithStatus(400, "offset must not be negative")
	}
	if limit == 0 {
		limit = DefaultRequestPageSize
	}
	if limit < 1 || limit > maxRequestPageSize {
		return RequestPage{}, errs.WithStatus(400, "limit must be between 1 and %d", maxRequestPageSize)
	}
	if resultFilter != "" && resultFilter != "success" && resultFilter != "failed" {
		return RequestPage{}, errs.WithStatus(400, "result must be success or failed")
	}

	resolver := newModelPriceResolver(a.modelPrices, a.priceSyncSettings)
	page := RequestPage{
		GeneratedAt:       now.UTC(),
		Range:             queryRange.Name,
		Scope:             scope,
		PriceBookRevision: a.priceRevision,
		HighWater:         a.nextRequestSeq,
		DataGeneration:    a.costGeneration,
		Offset:            offset,
		Limit:             limit,
		Items:             make([]RequestDetail, 0, limit),
	}
	unfiltered := scope == ScopeAll && model == "" && modelKind == "" && resultFilter == "" && filter == (Filter{})
	err = a.db.View(func(tx *bolt.Tx) error {
		requests := tx.Bucket(requestsBucket)
		if requests == nil {
			return errors.New("requests bucket is missing")
		}
		cursor := requests.Cursor()
		for key, value := seekRequestEnd(cursor, queryRange.End); key != nil; key, value = cursor.Prev() {
			if len(key) != 16 || value == nil {
				continue
			}
			requestedAt := time.Unix(0, decodeInt64(key[:8])).UTC()
			if !queryRange.End.IsZero() && !requestedAt.Before(queryRange.End) {
				continue
			}
			if !queryRange.Start.IsZero() && requestedAt.Before(queryRange.Start) {
				break
			}
			if unfiltered {
				page.Total++
				if page.Total <= offset || len(page.Items) >= limit {
					continue
				}
				var item RequestDetail
				if err := json.Unmarshal(value, &item); err != nil {
					return fmt.Errorf("decode request detail: %w", err)
				}
				item.Dimensions = SanitizeDimensionsSource(item.Dimensions)
				page.Items = append(page.Items, finalizeRequestDetail(item, resolver))
				continue
			}
			var item RequestDetail
			if err := json.Unmarshal(value, &item); err != nil {
				return fmt.Errorf("decode request detail: %w", err)
			}
			if !matchesScope(scope, item.NonGenerate) {
				continue
			}
			item.Dimensions = SanitizeDimensionsSource(item.Dimensions)
			if (model != "" || modelKind != "") && !modelKind.matches(model, item.Model) {
				continue
			}
			if !filter.matches(item.Dimensions) {
				continue
			}
			if (resultFilter == "success" && item.Failed) || (resultFilter == "failed" && !item.Failed) {
				continue
			}
			page.Total++
			if page.Total <= offset || len(page.Items) >= limit {
				continue
			}
			page.Items = append(page.Items, finalizeRequestDetail(item, resolver))
		}
		return nil
	})
	if err != nil {
		return RequestPage{}, fmt.Errorf("query request details: %w", err)
	}
	return page, nil
}

func finalizeRequestDetail(item RequestDetail, resolver modelPriceResolver) RequestDetail {
	// Price the raw record before applying the shared presentation projection.
	gen := !item.NonGenerate
	item.Generate = &gen
	_, accounting := ResolveBillingLegsForDetail(item)
	item.Accounting = &accounting
	item.Speed = resolvedSpeedTier(item.Dimensions, item.Speed, item.ResponseServiceTier)
	item.BillingServiceTier = ResolveEffectiveServiceTier(item.ServiceTier, item.EffectiveServiceTier, item.ResponseServiceTier, item.UpstreamServiceTier, item.Speed)
	if item.Accounting != nil && item.Accounting.Status == AccountingStatusClassified {
		item.CacheHit = item.Accounting.CacheReadTokens > 0
	}
	item.TPS = requestTPS(item, false)
	cost := estimateRequestCostWithResolver(item, resolver)
	item.EstimatedCost = &cost
	if item.Accounting != nil {
		raw := item.Counters.rawTokenTotals()
		projected := tokensForAccounting(item.Counters, *item.Accounting)
		if projected != raw {
			item.RawTokens = &raw
		}
		item.Counters = item.Counters.withTokenTotals(projected)
	}
	return item
}

// seekRequestStart positions cursor at the oldest entry at or after start,
// falling back safely when start is zero or outside int64 UnixNano bounds.
func seekRequestStart(cursor *bolt.Cursor, start time.Time) ([]byte, []byte) {
	if start.IsZero() {
		return cursor.First()
	}
	startUTC := start.UTC()
	if !startUTC.After(minRequestUnixNanoTime) {
		return cursor.First()
	}
	if startUTC.After(maxRequestUnixNanoTime) {
		return nil, nil
	}
	return cursor.Seek(encodeRequestKey(startUTC.UnixNano(), 0))
}

// seekRequestEnd positions cursor at the newest entry strictly before end,
// falling back safely when end is zero or outside int64 UnixNano bounds.
func seekRequestEnd(cursor *bolt.Cursor, end time.Time) ([]byte, []byte) {
	if end.IsZero() {
		return cursor.Last()
	}
	endUTC := end.UTC()
	if !endUTC.Before(maxRequestUnixNanoTime) {
		return cursor.Last()
	}
	if !endUTC.After(minRequestUnixNanoTime) {
		return nil, nil
	}
	key, _ := cursor.Seek(encodeRequestKey(endUTC.UnixNano(), 0))
	if key == nil {
		return cursor.Last()
	}
	return cursor.Prev()
}

func encodeRequestKey(unixNano int64, sequence uint64) []byte {
	result := make([]byte, 16)
	copy(result[:8], encodeInt64(unixNano))
	binary.BigEndian.PutUint64(result[8:], sequence)
	return result
}

// pruneRequestsBucket deletes request entries older than cutoffUnixNano. When
// collectDeletedRefs is true, it decodes only API key fields from deleted
// entries to return affected refs (using fallbackGeneration for pre-v8 records).
func pruneRequestsBucket(requests *bolt.Bucket, cutoffUnixNano int64, collectDeletedRefs bool, fallbackGeneration uint64) (int, map[string]struct{}, error) {
	deleted := 0
	var deletedRefs map[string]struct{}
	cursor := requests.Cursor()
	for key, value := cursor.First(); key != nil; key, value = cursor.Next() {
		if len(key) != 16 {
			continue
		}
		if decodeInt64(key[:8]) >= cutoffUnixNano {
			break
		}
		if collectDeletedRefs && value != nil {
			var fields requestAPIKeyFields
			if err := json.Unmarshal(value, &fields); err != nil {
				return deleted, nil, fmt.Errorf("decode request while pruning API key state: %w", err)
			}
			if ref := prunedAPIKeyRef(fields.APIKeyGeneration, fields.APIKeyHash, fallbackGeneration); ref != "" {
				if deletedRefs == nil {
					deletedRefs = make(map[string]struct{})
				}
				deletedRefs[ref] = struct{}{}
			}
		}
		if err := cursor.Delete(); err != nil {
			return deleted, nil, err
		}
		deleted++
	}
	return deleted, deletedRefs, nil
}
