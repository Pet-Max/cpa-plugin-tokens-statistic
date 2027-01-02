package store

import (
	"encoding/json"
	"time"

	bolt "go.etcd.io/bbolt"
)

// HealthPoint is one fixed-width bucket of the dashboard health panel. The
// embedded Counters carry sums (latency/TTFT totals plus sample counts) so the
// dashboard can compute per-bucket averages and success rates itself.
// CacheRateNumerator/CacheRateDenominator accumulate the accounting-aware
// cache-rate pair at query time; rows with an unknown provider contribute
// nothing, so a zero denominator means "unclassified", not "no cache".
type HealthPoint struct {
	BucketStart          string `json:"bucket_start"`
	BucketEnd            string `json:"bucket_end"`
	Partial              bool   `json:"partial"`
	CacheRateNumerator   uint64 `json:"cache_rate_numerator"`
	CacheRateDenominator uint64 `json:"cache_rate_denominator"`
	Counters
}

// cacheAccountingForDimensions delegates protocol cache-accounting semantics
// to ClassifyProtocol so bucket cache rates follow the single source of truth.
func cacheAccountingForDimensions(d Dimensions) (cacheAccounting, bool) {
	cacheKind, _, known := ClassifyProtocol(d)
	return cacheKind, known
}

// cacheRateParts reduces one aggregate row to the numerator/denominator pair
// of its accounting-aware cache rate using ResolveCacheRead so write-only
// cache echoes and inconsistent alias buckets are never double-counted.
func cacheRateParts(kind cacheAccounting, c Counters) (numerator, denominator uint64, ok bool) {
	var okCache bool
	numerator, okCache = ResolveCacheRead(kind, true, c)
	if !okCache {
		return 0, 0, false
	}
	if kind == cacheAccountingIndependent {
		denominator = saturatingAdd(c.InputTokens, saturatingAdd(c.CacheCreationTokens, numerator))
	} else {
		denominator = c.InputTokens
	}
	if denominator == 0 {
		return 0, 0, false
	}
	return numerator, denominator, true
}

// HealthCall is one individual request shown in the live tail of the health
// panel. API-key identities are omitted. Accounting-aware cache sums are
// computed in the store so the panel does not need to infer token semantics.
type HealthCall struct {
	Time                 string          `json:"time"`
	Failed               bool            `json:"failed"`
	LatencyNS            uint64          `json:"latency_ns"`
	TTFTNS               uint64          `json:"ttft_ns"`
	TotalTokens          uint64          `json:"total_tokens"`
	InputTokens          uint64          `json:"input_tokens"`
	CacheReadTokens      uint64          `json:"cache_read_tokens"`
	CachedTokens         uint64          `json:"cached_tokens"`
	CacheCreationTokens  uint64          `json:"cache_creation_tokens"`
	Model                string          `json:"model"`
	Provider             string          `json:"provider"`
	ExecutorType         string          `json:"executor_type"`
	NonGenerate          bool            `json:"non_generate,omitempty"`
	Operation            string          `json:"operation,omitempty"`
	CacheRateNumerator   uint64          `json:"cache_rate_numerator,omitempty"`
	CacheRateDenominator uint64          `json:"cache_rate_denominator,omitempty"`
	Accounting           *CanonicalUsage `json:"accounting,omitempty"`
}

// HealthResponse carries the rolling windows of the health panel: Day
// (24h × 1h) and Days (24d × 1day), both anchored at the current bucket and
// ordered oldest → newest, Calls (the live tail of individual requests backing
// the "recent" row), and Throughput (real-time RPM/TPM gauges, 24h peaks, and
// 60-minute sparklines).
type HealthResponse struct {
	SchemaVersion uint32              `json:"schema_version"`
	GeneratedAt   string              `json:"generated_at"`
	Scope         string              `json:"scope,omitempty"`
	TZName        string              `json:"tz_name,omitempty"`
	WarnPercent   int                 `json:"warn_percent"`
	CritPercent   int                 `json:"crit_percent"`
	Day           []HealthPoint       `json:"day"`
	Days          []HealthPoint       `json:"days"`
	Calls         []HealthCall        `json:"calls"`
	Throughput    *ThroughputResponse `json:"throughput,omitempty"`
}

const healthCallWindow = time.Hour

func (a *storeActor) queryHealthWithOptions(filter Filter, now time.Time, opts QueryOptions) (HealthResponse, error) {
	scope := opts.normalizedScope()
	resp := buildHealthWindowsWithOptions(a.data, filter, now, opts)
	resp.Calls = a.lastCallsWithScope(filter, 24, now, scope)
	if resp.Throughput != nil {
		resp.Throughput.Window1m, resp.Throughput.Window5m = a.computeRollingThroughputWindows(filter, now, scope)
	}
	return resp, nil
}

// lastCallsWithScope returns up to limit individual requests from the last hour,
// oldest → newest, filtered by object dimensions and scope.
func (a *storeActor) lastCallsWithScope(filter Filter, limit int, now time.Time, scope string) []HealthCall {
	cutoff := now.Add(-healthCallWindow)
	collected := make([]HealthCall, 0, limit)
	_ = a.db.View(func(tx *bolt.Tx) error {
		requests := tx.Bucket(requestsBucket)
		if requests == nil {
			return nil
		}
		cursor := requests.Cursor()
		for key, value := cursor.Last(); key != nil && len(collected) < limit; key, value = cursor.Prev() {
			if len(key) != 16 || value == nil {
				continue
			}
			requestedAt := time.Unix(0, decodeInt64(key[:8])).UTC()
			if requestedAt.Before(cutoff) {
				break
			}
			var item RequestDetail
			if err := json.Unmarshal(value, &item); err != nil {
				continue
			}
			if !matchesScope(scope, item.NonGenerate) {
				continue
			}
			dimensions := SanitizeDimensionsSource(item.Dimensions)
			if !filter.matches(dimensions) {
				continue
			}
			var rateNum, rateDen uint64
			usage := usageForDetail(item)
			accounting := resolveUsageAccounting(usage)
			item.Accounting = &accounting
			item.Counters = usage.Counters.withTokenTotals(tokensForAccounting(usage.Counters, accounting))
			if num, den, ok := canonicalCacheRateParts(item.Accounting); ok {
				rateNum, rateDen = num, den
			}
			collected = append(collected, HealthCall{
				Time:                 requestedAt.Format(time.RFC3339),
				Failed:               dimensions.Failed,
				LatencyNS:            item.LatencyNS,
				TTFTNS:               item.TTFTNS,
				TotalTokens:          item.Counters.TotalTokens,
				InputTokens:          item.Counters.InputTokens,
				CacheReadTokens:      item.Counters.CacheReadTokens,
				CachedTokens:         item.Counters.CachedTokens,
				CacheCreationTokens:  item.Counters.CacheCreationTokens,
				Model:                CompactModelName(dimensions.Model),
				Provider:             dimensions.Provider,
				ExecutorType:         dimensions.ExecutorType,
				NonGenerate:          item.NonGenerate,
				Operation:            item.Operation,
				CacheRateNumerator:   rateNum,
				CacheRateDenominator: rateDen,
				Accounting:           item.Accounting,
			})
		}
		return nil
	})
	for left, right := 0, len(collected)-1; left < right; left, right = left+1, right-1 {
		collected[left], collected[right] = collected[right], collected[left]
	}
	return collected
}

func buildHealthWindows(data map[aggregateKey]Counters, filter Filter, now time.Time, tzSeconds int64) HealthResponse {
	return buildHealthWindowsWithOptions(data, filter, now, QueryOptions{Scope: ScopeGenerate, TZMinutes: int(tzSeconds / 60)})
}

func buildHealthWindowsWithOptions(data map[aggregateKey]Counters, filter Filter, now time.Time, opts QueryOptions) HealthResponse {
	scope := opts.normalizedScope()
	loc := opts.resolvedLocation()
	localNow := now.In(loc)

	type healthWindow struct {
		starts []int64
		ends   []int64
		points []HealthPoint
	}
	makeHourWindow := func() healthWindow {
		const count = 24
		w := healthWindow{
			starts: make([]int64, count),
			ends:   make([]int64, count),
			points: make([]HealthPoint, count),
		}
		base := localHourStart(now, loc)
		for i := 0; i < count; i++ {
			s := base.Add(time.Duration(i-(count-1)) * time.Hour)
			e := s.Add(time.Hour)
			w.starts[i] = s.UTC().Unix()
			w.ends[i] = e.UTC().Unix()
			w.points[i] = HealthPoint{
				BucketStart: s.UTC().Format(time.RFC3339),
				BucketEnd:   e.UTC().Format(time.RFC3339),
				Partial:     i == count-1,
			}
		}
		return w
	}
	makeDayWindow := func() healthWindow {
		const count = 24
		w := healthWindow{
			starts: make([]int64, count),
			ends:   make([]int64, count),
			points: make([]HealthPoint, count),
		}
		base := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
		for i := 0; i < count; i++ {
			s := base.AddDate(0, 0, i-(count-1))
			e := s.AddDate(0, 0, 1)
			w.starts[i] = s.UTC().Unix()
			w.ends[i] = e.UTC().Unix()
			w.points[i] = HealthPoint{
				BucketStart: s.UTC().Format(time.RFC3339),
				BucketEnd:   e.UTC().Format(time.RFC3339),
				Partial:     i == count-1,
			}
		}
		return w
	}

	windows := []healthWindow{makeHourWindow(), makeDayWindow()}
	throughputAcc := newThroughputMinuteAccumulator(now)
	findBucket := func(w healthWindow, minute int64) int {
		if len(w.starts) == 0 || minute < w.starts[0] || minute >= w.ends[len(w.ends)-1] {
			return -1
		}
		lo, hi := 0, len(w.starts)-1
		for lo <= hi {
			mid := (lo + hi) / 2
			if minute < w.starts[mid] {
				hi = mid - 1
			} else if minute >= w.ends[mid] {
				lo = mid + 1
			} else {
				return mid
			}
		}
		return -1
	}

	for key, rawCounters := range data {
		dimensions := SanitizeDimensionsSource(key.Dimensions)
		if !filter.matches(dimensions) {
			continue
		}
		counters := rawCounters.ForScope(scope).ForDisplay()
		if counters.Requests == 0 {
			continue
		}
		minute := key.Hour
		throughputAcc.add(minute, counters)
		numerator, denominator, hasRate := aggregateCacheRateParts(dimensions, counters)
		for wi := range windows {
			index := findBucket(windows[wi], minute)
			if index < 0 {
				continue
			}
			windows[wi].points[index].Counters.add(counters)
			if hasRate {
				windows[wi].points[index].CacheRateNumerator = saturatingAdd(windows[wi].points[index].CacheRateNumerator, numerator)
				windows[wi].points[index].CacheRateDenominator = saturatingAdd(windows[wi].points[index].CacheRateDenominator, denominator)
			}
		}
	}
	tzLabel := opts.TZName
	if tzLabel == "" && loc != nil {
		tzLabel = loc.String()
	}
	return HealthResponse{
		SchemaVersion: 1,
		GeneratedAt:   now.UTC().Format(time.RFC3339),
		Scope:         scope,
		TZName:        tzLabel,
		Day:           windows[0].points,
		Days:          windows[1].points,
		Throughput:    throughputAcc.finalize(),
	}
}

func (s *Store) QueryHealthByFilter(filter Filter, tzMinutes int) (HealthResponse, error) {
	return s.QueryHealthWithOptions(filter, QueryOptions{Scope: ScopeGenerate, TZMinutes: tzMinutes})
}

func (s *Store) QueryHealthWithOptions(filter Filter, opts QueryOptions) (HealthResponse, error) {
	result, err := requestStore(s, func(resp chan queryResult) any {
		return queryCommand{
			filter:    filter,
			tzMinutes: opts.TZMinutes,
			tzName:    opts.TZName,
			location:  opts.Location,
			scope:     opts.normalizedScope(),
			mode:      statsQueryHealth,
			resp:      resp,
		}
	})
	if err != nil {
		return HealthResponse{}, err
	}
	return result.health, result.err
}
