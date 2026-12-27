package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
	"time"

	bolt "go.etcd.io/bbolt"
)

func (s *Store) Query(rangeName string) (StatsResponse, error) {
	queryRange, err := presetUsageRange(rangeName, time.Now().UTC())
	if err != nil {
		return StatsResponse{}, err
	}
	return s.queryStats(queryRange)
}

func (s *Store) queryStats(queryRange Range) (StatsResponse, error) {
	return s.QueryStatsByFilter(queryRange, Filter{})
}

func (s *Store) queryStatsBySource(queryRange Range, source string) (StatsResponse, error) {
	return s.QueryStatsByFilter(queryRange, newUsageFilter(source, ""))
}

func (s *Store) QueryStatsByFilter(queryRange Range, filter Filter) (StatsResponse, error) {
	return s.QueryStatsWithOptions(queryRange, filter, QueryOptions{Scope: ScopeGenerate})
}

func (s *Store) QueryStatsWithOptions(queryRange Range, filter Filter, opts QueryOptions) (StatsResponse, error) {
	result, err := requestStore(s, func(resp chan queryResult) any {
		return queryCommand{queryRange: queryRange, filter: filter, scope: opts.normalizedScope(), tzName: opts.TZName, tzMinutes: opts.TZMinutes, location: opts.Location, resp: resp}
	})
	if err != nil {
		return StatsResponse{}, err
	}
	return result.stats, result.err
}

func (s *Store) QueryInitialStatsByFilterWithGranularity(queryRange Range, filter Filter, granularity string) (InitialStatsResponse, error) {
	return s.QueryInitialStatsWithOptions(queryRange, filter, granularity, QueryOptions{Scope: ScopeGenerate})
}

func (s *Store) QueryInitialStatsWithOptions(queryRange Range, filter Filter, granularity string, opts QueryOptions) (InitialStatsResponse, error) {
	result, err := requestStore(s, func(resp chan queryResult) any {
		return queryCommand{queryRange: queryRange, filter: filter, granularity: granularity, scope: opts.normalizedScope(), tzName: opts.TZName, tzMinutes: opts.TZMinutes, location: opts.Location, mode: statsQueryInitial, resp: resp}
	})
	if err != nil {
		return InitialStatsResponse{}, err
	}
	return result.initial, result.err
}

func (s *Store) QueryStatsTrendByFilterWithGranularity(queryRange Range, filter Filter, granularity string) (StatsTrendResponse, error) {
	return s.QueryStatsTrendWithOptions(queryRange, filter, granularity, QueryOptions{Scope: ScopeGenerate})
}

func (s *Store) QueryStatsTrendWithOptions(queryRange Range, filter Filter, granularity string, opts QueryOptions) (StatsTrendResponse, error) {
	result, err := requestStore(s, func(resp chan queryResult) any {
		return queryCommand{queryRange: queryRange, filter: filter, granularity: granularity, scope: opts.normalizedScope(), tzName: opts.TZName, tzMinutes: opts.TZMinutes, location: opts.Location, mode: statsQueryTrend, resp: resp}
	})
	if err != nil {
		return StatsTrendResponse{}, err
	}
	return result.trend, result.err
}

func (s *Store) QueryGroupsByFilter(queryRange Range, filter Filter, spec GroupSpec) (GroupStatsPage, error) {
	return s.QueryGroupsWithOptions(queryRange, filter, spec, QueryOptions{Scope: ScopeGenerate})
}

func (s *Store) QueryGroupsWithOptions(queryRange Range, filter Filter, spec GroupSpec, opts QueryOptions) (GroupStatsPage, error) {
	result, err := requestStore(s, func(resp chan queryResult) any {
		return queryCommand{queryRange: queryRange, filter: filter, spec: spec, scope: opts.normalizedScope(), tzName: opts.TZName, tzMinutes: opts.TZMinutes, location: opts.Location, mode: statsQueryGroups, resp: resp}
	})
	if err != nil {
		return GroupStatsPage{}, err
	}
	return result.groups, result.err
}

// QueryEmptyGroupsWithOptions returns an empty group page populated with the
// actor's live metadata (including PriceBookRevision) when combined filters are
// disjoint, avoiding a full cost scan while keeping revision checks aligned.
func (s *Store) QueryEmptyGroupsWithOptions(queryRange Range, opts QueryOptions) (GroupStatsPage, error) {
	result, err := requestStore(s, func(resp chan queryResult) any {
		return queryCommand{queryRange: queryRange, emptyResult: true, scope: opts.normalizedScope(), tzName: opts.TZName, tzMinutes: opts.TZMinutes, location: opts.Location, mode: statsQueryGroups, resp: resp}
	})
	if err != nil {
		return GroupStatsPage{}, err
	}
	return result.groups, result.err
}

// QueryGroupsWithCosts uses a shared actor snapshot and a pinned read transaction
// so records, prices, restore and retention changes cannot split a response.
func (s *Store) QueryGroupsWithCosts(queryRange Range, filter Filter, spec GroupSpec, opts QueryOptions) (GroupStatsPage, error) {
	page, snapshot, err := s.acquireGroupCostSnapshot(queryRange, filter, spec, opts)
	if err != nil {
		return GroupStatsPage{}, err
	}
	defer snapshot.readTx.Rollback()
	return page, nil
}

// acquireGroupCostSnapshot keeps grouped aggregates, request costs and prices in
// one snapshot. The caller must release the returned read transaction.
func (s *Store) acquireGroupCostSnapshot(queryRange Range, filter Filter, spec GroupSpec, opts QueryOptions) (GroupStatsPage, costQuerySnapshot, error) {
	result, err := requestStore(s, func(resp chan queryResult) any {
		return queryCommand{queryRange: queryRange, filter: filter, spec: spec, scope: opts.normalizedScope(), tzName: opts.TZName, tzMinutes: opts.TZMinutes, location: opts.Location, mode: statsQueryGroups, includeCosts: true, resp: resp}
	})
	if err != nil {
		return GroupStatsPage{}, costQuerySnapshot{}, err
	}
	if result.err != nil {
		return GroupStatsPage{}, costQuerySnapshot{}, result.err
	}
	snapshot := result.costSnapshot
	snapshot.readTx = result.costTx
	_, costs, err := s.scanCostsInternal(snapshot, &spec)
	if err != nil {
		_ = snapshot.readTx.Rollback()
		return GroupStatsPage{}, costQuerySnapshot{}, err
	}
	for i := range result.groups.Items {
		key := result.groups.Items[i].Dimensions
		key.APIKey = ""
		if amount, ok := costs.Groups[key]; ok {
			copy := amount
			result.groups.Items[i].EstimatedCost = &copy
		}
		result.groups.Items[i].PriceSources = costs.PriceSources[key]
	}
	return result.groups, snapshot, nil
}

func (a *storeActor) groupQueryResult(page GroupStatsPage, cmd queryCommand, now time.Time) queryResult {
	result := queryResult{groups: page}
	if !cmd.includeCosts {
		return result
	}
	result.costSnapshot = costQuerySnapshot{
		Range: cmd.queryRange.Name, Start: cmd.queryRange.Start, End: cmd.queryRange.End, GeneratedAt: now,
		Prices: CloneModelPrices(a.modelPrices), PriceSettings: clonePriceSyncSettings(a.priceSyncSettings),
		PriceRevision: a.priceRevision, HighWater: a.nextRequestSeq, Generation: a.costGeneration, Filter: cmd.filter, Scope: cmd.scope,
	}
	result.costTx, result.err = a.db.Begin(false)
	return result
}

func requiresExactStats(queryRange Range) bool {
	return queryRange.Name == "custom" &&
		(queryRange.Start.Second() != 0 || queryRange.Start.Nanosecond() != 0 ||
			queryRange.End.Second() != 0 || queryRange.End.Nanosecond() != 0)
}

func (a *storeActor) queryExactStatsWithOptions(queryRange Range, filter Filter, spec GroupSpec, now time.Time, opts QueryOptions) (StatsResponse, error) {
	if err := queryRange.validate(); err != nil {
		return StatsResponse{}, errs.WithStatus(400, "%v", err)
	}
	data := make(map[aggregateKey]Counters)
	err := a.db.View(func(tx *bolt.Tx) error {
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
			if !requestedAt.Before(queryRange.End) {
				continue
			}
			if requestedAt.Before(queryRange.Start) {
				break
			}
			var item RequestDetail
			if err := json.Unmarshal(value, &item); err != nil {
				return fmt.Errorf("decode request detail: %w", err)
			}
			dimensions := SanitizeDimensionsSource(item.Dimensions)
			dimensions.APIKey = ""
			counters := countersForUsage(usageForDetail(item))
			bucket := aggregateKey{Hour: requestedAt.Truncate(time.Minute).Unix(), Dimensions: dimensions}
			combined := data[bucket]
			combined.add(counters)
			data[bucket] = combined
		}
		return nil
	})
	if err != nil {
		return StatsResponse{}, fmt.Errorf("query exact stats: %w", err)
	}
	return buildStatsWithOptions(data, a.since, a.lastUsed, Range{Name: queryRange.Name}, filter, now, a.apiKeyCiphertexts, spec, opts), nil
}
