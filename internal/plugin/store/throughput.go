package store

import (
	"encoding/json"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	throughputShortWindow     = time.Minute
	throughputLongWindow      = 5 * time.Minute
	throughputMemoryRetention = 6 * time.Minute
	throughputSparkMinutes    = 60
	throughputPeakMinutes     = 24 * 60
	throughputPruneBatchSize  = 256
	throughputPruneInterval   = 30 * time.Second
	throughputShrinkMinCap    = 1024
)

// ThroughputWindow carries real-time RPM/TPM rates and exact token/request
// totals over a continuous sliding window anchored to now. InputTokens is
// retained as part of the public JSON payload alongside output and cache totals
// so external API consumers can read the full breakdown directly.
type ThroughputWindow struct {
	WindowSeconds        int     `json:"window_seconds"`
	RPM                  float64 `json:"rpm"`
	TPM                  float64 `json:"tpm"`
	Requests             uint64  `json:"requests"`
	FailedRequests       uint64  `json:"failed_requests"`
	InputTokens          uint64  `json:"input_tokens"`
	OutputTokens         uint64  `json:"output_tokens"`
	CacheReadTokens      uint64  `json:"cache_read_tokens"`
	TotalTokens          uint64  `json:"total_tokens"`
	CacheRateNumerator   uint64  `json:"cache_rate_numerator,omitempty"`
	CacheRateDenominator uint64  `json:"cache_rate_denominator,omitempty"`
}

// ThroughputMinutePoint is one 1-minute bucket in the 60-minute sparkline.
// FailedRequests is retained in the public JSON payload for API completeness.
type ThroughputMinutePoint struct {
	BucketStart    string `json:"bucket_start"`
	Partial        bool   `json:"partial,omitempty"`
	Requests       uint64 `json:"requests"`
	FailedRequests uint64 `json:"failed_requests"`
	TotalTokens    uint64 `json:"total_tokens"`
}

// ThroughputPeak records the highest single-minute RPM and TPM totals observed
// across the rolling 24-hour window (1440 natural minute buckets). Because
// Window1m is a continuous second-level sliding window while Peak24h is derived
// from natural minute buckets, a burst straddling a minute boundary can briefly
// exceed a single bucket's peak without invalidating either figure.
type ThroughputPeak struct {
	RPM     uint64 `json:"rpm"`
	RPMTime string `json:"rpm_time,omitempty"`
	TPM     uint64 `json:"tpm"`
	TPMTime string `json:"tpm_time,omitempty"`
}

// ThroughputResponse powers the real-time RPM/TPM gauge panel attached to
// /stats/health.
type ThroughputResponse struct {
	Window1m  ThroughputWindow        `json:"window_1m"`
	Window5m  ThroughputWindow        `json:"window_5m"`
	Avg1hRPM  float64                 `json:"avg_1h_rpm"`
	Avg1hTPM  float64                 `json:"avg_1h_tpm"`
	Peak24h   ThroughputPeak          `json:"peak_24h"`
	Minutes60 []ThroughputMinutePoint `json:"minutes_60"`
}

// throughputSample is a compact in-memory projection of one recent request used
// to compute continuous 1m/5m sliding windows without repeatedly decoding bbolt
// request payloads on every dashboard poll.
type throughputSample struct {
	RequestedAt          time.Time
	Dimensions           Dimensions
	NonGenerate          bool
	Requests             uint64
	FailedRequests       uint64
	InputTokens          uint64
	OutputTokens         uint64
	CacheReadTokens      uint64
	TotalTokens          uint64
	CacheRateNumerator   uint64
	CacheRateDenominator uint64
}

// throughputSampleFromUsage builds a compact in-memory sample. APIKey
// ciphertext is cleared to match aggregate-key filter semantics and avoid
// retaining encrypted key material in the rolling memory buffer.
func throughputSampleFromUsage(usage Usage) throughputSample {
	dims := SanitizeDimensionsSource(usage.Dimensions)
	dims.APIKey = ""
	accounting := resolveUsageAccounting(usage)
	projected := tokensForAccounting(usage.Counters, accounting)
	var rateNum, rateDen uint64
	if num, den, ok := canonicalCacheRateParts(&accounting); ok {
		rateNum, rateDen = num, den
	}
	return throughputSample{
		RequestedAt:          usage.RequestedAt.UTC(),
		Dimensions:           dims,
		NonGenerate:          usage.NonGenerate,
		Requests:             usage.Counters.Requests,
		FailedRequests:       usage.Counters.FailedRequests,
		InputTokens:          projected.InputTokens,
		OutputTokens:         projected.OutputTokens,
		CacheReadTokens:      projected.CacheReadTokens,
		TotalTokens:          projected.TotalTokens,
		CacheRateNumerator:   rateNum,
		CacheRateDenominator: rateDen,
	}
}

// throughputSampleFromDetail builds the same projection from a persisted
// RequestDetail, clearing APIKey ciphertext for the same reason as
// throughputSampleFromUsage.
func throughputSampleFromDetail(requestedAt time.Time, item RequestDetail) throughputSample {
	dims := SanitizeDimensionsSource(item.Dimensions)
	dims.APIKey = ""
	usage := usageForDetail(item)
	accounting := resolveUsageAccounting(usage)
	projected := tokensForAccounting(usage.Counters, accounting)
	var rateNum, rateDen uint64
	if num, den, ok := canonicalCacheRateParts(&accounting); ok {
		rateNum, rateDen = num, den
	}
	return throughputSample{
		RequestedAt:          requestedAt.UTC(),
		Dimensions:           dims,
		NonGenerate:          item.NonGenerate,
		Requests:             usage.Counters.Requests,
		FailedRequests:       usage.Counters.FailedRequests,
		InputTokens:          projected.InputTokens,
		OutputTokens:         projected.OutputTokens,
		CacheReadTokens:      projected.CacheReadTokens,
		TotalTokens:          projected.TotalTokens,
		CacheRateNumerator:   rateNum,
		CacheRateDenominator: rateDen,
	}
}

// loadRecentThroughputFromBucket warms the in-memory sliding window from the
// tail of requestsBucket using a reverse cursor that stops at now-6m.
func loadRecentThroughputFromBucket(requests *bolt.Bucket, now time.Time) ([]throughputSample, time.Time) {
	cutoff := now.UTC().Add(-throughputMemoryRetention)
	if requests == nil {
		return nil, cutoff
	}
	var samples []throughputSample
	cursor := requests.Cursor()
	for key, value := cursor.Last(); key != nil; key, value = cursor.Prev() {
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
		sample := throughputSampleFromDetail(requestedAt, item)
		if sample.Requests == 0 {
			continue
		}
		samples = append(samples, sample)
	}
	for left, right := 0, len(samples)-1; left < right; left, right = left+1, right-1 {
		samples[left], samples[right] = samples[right], samples[left]
	}
	return samples, cutoff
}

func (a *storeActor) appendThroughputSample(usage Usage) {
	sample := throughputSampleFromUsage(usage)
	if sample.Requests == 0 {
		return
	}
	if a.recentThroughputSince.IsZero() || !sample.RequestedAt.Before(a.recentThroughputSince) {
		a.recentThroughput = append(a.recentThroughput, sample)
	}
	a.maybePruneRecentThroughput(time.Now().UTC())
}

// maybePruneRecentThroughput throttles pruning so writes and polling queries
// remain amortized O(1) under bursts while still bounding memory after bursts.
func (a *storeActor) maybePruneRecentThroughput(now time.Time) {
	if len(a.recentThroughput) < throughputPruneBatchSize {
		return
	}
	now = now.UTC()
	if a.recentThroughputPrunedAt.IsZero() || now.Sub(a.recentThroughputPrunedAt) >= throughputPruneInterval {
		a.pruneRecentThroughput(now)
	}
}

// pruneRecentThroughput drops samples strictly older than now-6m and advances
// recentThroughputSince so the invariant "recentThroughput contains every
// request with RequestedAt >= recentThroughputSince" always holds. When the
// backing array grew large during a burst and has since drained, it shrinks to
// a compact slice so peak memory is released.
func (a *storeActor) pruneRecentThroughput(now time.Time) {
	now = now.UTC()
	if a.recentThroughputPrunedAt.IsZero() || now.After(a.recentThroughputPrunedAt) {
		a.recentThroughputPrunedAt = now
	}
	cutoff := now.Add(-throughputMemoryRetention)
	if !a.recentThroughputSince.IsZero() && !cutoff.After(a.recentThroughputSince) {
		return
	}
	dst := a.recentThroughput[:0]
	for _, sample := range a.recentThroughput {
		if !sample.RequestedAt.Before(cutoff) {
			dst = append(dst, sample)
		}
	}
	if cap(a.recentThroughput) >= throughputShrinkMinCap && len(dst)*4 <= cap(a.recentThroughput) {
		if len(dst) == 0 {
			a.recentThroughput = nil
		} else {
			compact := make([]throughputSample, len(dst))
			copy(compact, dst)
			a.recentThroughput = compact
		}
	} else {
		clear(a.recentThroughput[len(dst):])
		a.recentThroughput = dst
	}
	a.recentThroughputSince = cutoff
}

func accumulateThroughputSample(win *ThroughputWindow, s throughputSample) {
	win.Requests = saturatingAdd(win.Requests, s.Requests)
	win.FailedRequests = saturatingAdd(win.FailedRequests, s.FailedRequests)
	win.InputTokens = saturatingAdd(win.InputTokens, s.InputTokens)
	win.OutputTokens = saturatingAdd(win.OutputTokens, s.OutputTokens)
	win.CacheReadTokens = saturatingAdd(win.CacheReadTokens, s.CacheReadTokens)
	win.TotalTokens = saturatingAdd(win.TotalTokens, s.TotalTokens)
	win.CacheRateNumerator = saturatingAdd(win.CacheRateNumerator, s.CacheRateNumerator)
	win.CacheRateDenominator = saturatingAdd(win.CacheRateDenominator, s.CacheRateDenominator)
}

func finalizeThroughputWindow(win *ThroughputWindow, seconds int) {
	win.WindowSeconds = seconds
	minutes := float64(seconds) / 60.0
	if minutes <= 0 {
		minutes = 1
	}
	win.RPM = float64(win.Requests) / minutes
	win.TPM = float64(win.TotalTokens) / minutes
}

// computeRollingThroughputWindows computes continuous 1m and 5m windows
// anchored to now. When the in-memory ring covers [now-5m, +inf), it runs
// entirely in memory; otherwise it falls back to a reverse scan of
// requestsBucket.
func (a *storeActor) computeRollingThroughputWindows(filter Filter, now time.Time, scope string) (ThroughputWindow, ThroughputWindow) {
	now = now.UTC()
	cutoff5m := now.Add(-throughputLongWindow)
	if !a.recentThroughputSince.IsZero() && !cutoff5m.Before(a.recentThroughputSince) {
		a.maybePruneRecentThroughput(now)
		return a.computeRollingThroughputFromMemory(filter, now, scope)
	}
	return a.scanRollingThroughputFromDB(filter, now, scope)
}

func (a *storeActor) computeRollingThroughputFromMemory(filter Filter, now time.Time, scope string) (ThroughputWindow, ThroughputWindow) {
	cutoff1m := now.Add(-throughputShortWindow)
	cutoff5m := now.Add(-throughputLongWindow)
	var win1m, win5m ThroughputWindow
	for _, sample := range a.recentThroughput {
		if sample.Requests == 0 {
			continue
		}
		if sample.RequestedAt.Before(cutoff5m) || sample.RequestedAt.After(now) {
			continue
		}
		if !matchesScope(scope, sample.NonGenerate) {
			continue
		}
		if !filter.matches(sample.Dimensions) {
			continue
		}
		accumulateThroughputSample(&win5m, sample)
		if !sample.RequestedAt.Before(cutoff1m) {
			accumulateThroughputSample(&win1m, sample)
		}
	}
	finalizeThroughputWindow(&win1m, int(throughputShortWindow/time.Second))
	finalizeThroughputWindow(&win5m, int(throughputLongWindow/time.Second))
	return win1m, win5m
}

// scanRollingThroughputFromDB is the fallback path used when the in-memory
// buffer does not cover [now-5m, +inf) (for example after a backward clock jump
// or on an uninitialized actor). It applies the exact same [now-window, now]
// boundaries and filter/scope semantics as computeRollingThroughputFromMemory.
func (a *storeActor) scanRollingThroughputFromDB(filter Filter, now time.Time, scope string) (ThroughputWindow, ThroughputWindow) {
	cutoff1m := now.Add(-throughputShortWindow)
	cutoff5m := now.Add(-throughputLongWindow)
	var win1m, win5m ThroughputWindow
	_ = a.db.View(func(tx *bolt.Tx) error {
		requests := tx.Bucket(requestsBucket)
		if requests == nil {
			return nil
		}
		cursor := requests.Cursor()
		for key, value := cursor.Last(); key != nil; key, value = cursor.Prev() {
			if len(key) != 16 || value == nil {
				continue
			}
			requestedAt := time.Unix(0, decodeInt64(key[:8])).UTC()
			if requestedAt.Before(cutoff5m) {
				break
			}
			if requestedAt.After(now) {
				continue
			}
			var item RequestDetail
			if err := json.Unmarshal(value, &item); err != nil {
				continue
			}
			if !matchesScope(scope, item.NonGenerate) {
				continue
			}
			sample := throughputSampleFromDetail(requestedAt, item)
			if sample.Requests == 0 || !filter.matches(sample.Dimensions) {
				continue
			}
			accumulateThroughputSample(&win5m, sample)
			if !requestedAt.Before(cutoff1m) {
				accumulateThroughputSample(&win1m, sample)
			}
		}
		return nil
	})
	finalizeThroughputWindow(&win1m, int(throughputShortWindow/time.Second))
	finalizeThroughputWindow(&win5m, int(throughputLongWindow/time.Second))
	return win1m, win5m
}

// throughputMinuteTotals accumulates all matching dimensions for a single
// minute before taking 24h peak RPM/TPM.
type throughputMinuteTotals struct {
	requests uint64
	tokens   uint64
}

type throughputMinuteAccumulator struct {
	currentMinute int64
	sparkStart    int64
	peakStart     int64
	minutes60     []ThroughputMinutePoint
	peakByMinute  map[int64]throughputMinuteTotals
}

// newThroughputMinuteAccumulator initializes 60 natural-minute sparkline
// buckets (with the trailing bucket marked partial for the in-progress minute)
// and a 24-hour (1440-minute) peak map anchored at now truncated to the minute.
func newThroughputMinuteAccumulator(now time.Time) *throughputMinuteAccumulator {
	base := now.UTC().Truncate(time.Minute)
	points := make([]ThroughputMinutePoint, throughputSparkMinutes)
	for i := 0; i < throughputSparkMinutes; i++ {
		bucket := base.Add(time.Duration(i-(throughputSparkMinutes-1)) * time.Minute)
		points[i] = ThroughputMinutePoint{
			BucketStart: bucket.Format(time.RFC3339),
			Partial:     i == throughputSparkMinutes-1,
		}
	}
	return &throughputMinuteAccumulator{
		currentMinute: base.Unix(),
		sparkStart:    base.Add(-time.Duration(throughputSparkMinutes-1) * time.Minute).Unix(),
		peakStart:     base.Add(-time.Duration(throughputPeakMinutes-1) * time.Minute).Unix(),
		minutes60:     points,
		peakByMinute:  make(map[int64]throughputMinuteTotals),
	}
}

func (acc *throughputMinuteAccumulator) add(minute int64, counters Counters) {
	if minute < acc.peakStart || minute > acc.currentMinute {
		return
	}
	totals := acc.peakByMinute[minute]
	totals.requests = saturatingAdd(totals.requests, counters.Requests)
	totals.tokens = saturatingAdd(totals.tokens, counters.TotalTokens)
	acc.peakByMinute[minute] = totals

	if minute >= acc.sparkStart {
		idx := int((minute - acc.sparkStart) / 60)
		if idx >= 0 && idx < len(acc.minutes60) {
			acc.minutes60[idx].Requests = saturatingAdd(acc.minutes60[idx].Requests, counters.Requests)
			acc.minutes60[idx].FailedRequests = saturatingAdd(acc.minutes60[idx].FailedRequests, counters.FailedRequests)
			acc.minutes60[idx].TotalTokens = saturatingAdd(acc.minutes60[idx].TotalTokens, counters.TotalTokens)
		}
	}
}

// finalize computes 1-hour averages across the 60-minute sparkline and selects
// the highest single-minute RPM/TPM peaks across the 24-hour window, breaking
// ties in favor of the most recent minute.
func (acc *throughputMinuteAccumulator) finalize() *ThroughputResponse {
	var totalReqs1h, totalTokens1h uint64
	for _, point := range acc.minutes60 {
		totalReqs1h = saturatingAdd(totalReqs1h, point.Requests)
		totalTokens1h = saturatingAdd(totalTokens1h, point.TotalTokens)
	}

	var peak ThroughputPeak
	var maxRPMMinute, maxTPMMinute int64
	for minute, totals := range acc.peakByMinute {
		if totals.requests > peak.RPM || (totals.requests > 0 && totals.requests == peak.RPM && minute > maxRPMMinute) {
			peak.RPM = totals.requests
			maxRPMMinute = minute
		}
		if totals.tokens > peak.TPM || (totals.tokens > 0 && totals.tokens == peak.TPM && minute > maxTPMMinute) {
			peak.TPM = totals.tokens
			maxTPMMinute = minute
		}
	}
	if peak.RPM > 0 {
		peak.RPMTime = time.Unix(maxRPMMinute, 0).UTC().Format(time.RFC3339)
	}
	if peak.TPM > 0 {
		peak.TPMTime = time.Unix(maxTPMMinute, 0).UTC().Format(time.RFC3339)
	}

	return &ThroughputResponse{
		Avg1hRPM:  float64(totalReqs1h) / float64(throughputSparkMinutes),
		Avg1hTPM:  float64(totalTokens1h) / float64(throughputSparkMinutes),
		Peak24h:   peak,
		Minutes60: acc.minutes60,
	}
}
