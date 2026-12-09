package store

import (
	"encoding/json"
	"time"

	bolt "go.etcd.io/bbolt"
)

// TokenTotals is a token-only projection. Raw request counters remain persisted
// separately from this presentation view.
type TokenTotals struct {
	InputTokens         uint64 `json:"input_tokens"`
	OutputTokens        uint64 `json:"output_tokens"`
	ReasoningTokens     uint64 `json:"reasoning_tokens"`
	CachedTokens        uint64 `json:"cached_tokens"`
	CacheReadTokens     uint64 `json:"cache_read_tokens"`
	CacheCreationTokens uint64 `json:"cache_creation_tokens"`
	TotalTokens         uint64 `json:"total_tokens"`
}

func (c Counters) rawTokenTotals() TokenTotals {
	return TokenTotals{c.InputTokens, c.OutputTokens, c.ReasoningTokens, c.CachedTokens, c.CacheReadTokens, c.CacheCreationTokens, c.TotalTokens}
}

func (c Counters) hasDisplayAccounting() bool {
	return c.DisplayTokens != nil || c.CanonicalClassifiedRequests > 0 || c.CanonicalUnclassifiedRequests > 0
}

func tokensForAccounting(c Counters, a CanonicalUsage) TokenTotals {
	if a.Status != AccountingStatusClassified {
		return c.rawTokenTotals()
	}
	return TokenTotals{a.InputTotalTokens, a.OutputTotalTokens, a.ReasoningTokens, a.CacheReadTokens, a.CacheReadTokens, a.CacheCreationTokens, a.TotalTokens}
}

// Prefer a saved display projection, then complete validated accounting, then
// raw totals. Mixed or incomplete accounting cannot replace the whole bucket.
func (c Counters) displayTokenTotals() TokenTotals {
	if c.DisplayTokens != nil {
		return *c.DisplayTokens
	}
	if c.Requests > 0 && c.CanonicalClassifiedRequests == c.Requests && c.CanonicalUnclassifiedRequests == 0 && !invalidAggregateAccounting(c) {
		return TokenTotals{c.CanonicalInputTotalTokens, c.CanonicalOutputTotalTokens, c.CanonicalReasoningTokens, c.CanonicalCacheReadTokens, c.CanonicalCacheReadTokens, c.CanonicalCacheCreationTokens, c.CanonicalTotalTokens}
	}
	return c.rawTokenTotals()
}

func (t TokenTotals) add(other TokenTotals) TokenTotals {
	return TokenTotals{saturatingAdd(t.InputTokens, other.InputTokens), saturatingAdd(t.OutputTokens, other.OutputTokens), saturatingAdd(t.ReasoningTokens, other.ReasoningTokens), saturatingAdd(t.CachedTokens, other.CachedTokens), saturatingAdd(t.CacheReadTokens, other.CacheReadTokens), saturatingAdd(t.CacheCreationTokens, other.CacheCreationTokens), saturatingAdd(t.TotalTokens, other.TotalTokens)}
}

func (t TokenTotals) sub(other TokenTotals) TokenTotals {
	return TokenTotals{saturatingSub(t.InputTokens, other.InputTokens), saturatingSub(t.OutputTokens, other.OutputTokens), saturatingSub(t.ReasoningTokens, other.ReasoningTokens), saturatingSub(t.CachedTokens, other.CachedTokens), saturatingSub(t.CacheReadTokens, other.CacheReadTokens), saturatingSub(t.CacheCreationTokens, other.CacheCreationTokens), saturatingSub(t.TotalTokens, other.TotalTokens)}
}

func (c Counters) withTokenTotals(t TokenTotals) Counters {
	c.InputTokens, c.OutputTokens, c.ReasoningTokens = t.InputTokens, t.OutputTokens, t.ReasoningTokens
	c.CachedTokens, c.CacheReadTokens, c.CacheCreationTokens, c.TotalTokens = t.CachedTokens, t.CacheReadTokens, t.CacheCreationTokens, t.TotalTokens
	return c
}

// ForDisplay replaces only token fields, preserving request counts and coverage.
func (c Counters) ForDisplay() Counters {
	return c.withTokenTotals(c.displayTokenTotals())
}

// Legacy mixed buckets and zero-valued heuristic partitions need retained details
// to rebuild their accounting projection. Require complete detail coverage.
// This changes in-memory values and leaves frozen dimension keys and raw counters intact.
func backfillDisplayTokens(tx *bolt.Tx, data map[aggregateKey]Counters) error {
	pending := make(map[aggregateKey]Counters)
	for key, c := range data {
		if (c.DisplayTokens == nil && c.CanonicalClassifiedRequests > 0 && c.CanonicalUnclassifiedRequests > 0) || invalidAggregateAccounting(c) {
			pending[key] = Counters{}
		}
	}
	if len(pending) == 0 {
		return nil
	}
	err := tx.Bucket(requestsBucket).ForEach(func(key, value []byte) error {
		var item RequestDetail
		if err := json.Unmarshal(value, &item); err != nil {
			return err
		}
		dimensions := SanitizeDimensionsSource(item.Dimensions)
		dimensions.APIKey = ""
		bucket := aggregateKey{Hour: item.Time.Truncate(time.Minute).Unix(), Dimensions: dimensions}
		if _, needed := pending[bucket]; !needed {
			return nil
		}
		c := countersForUsage(usageForDetail(item))
		combined := pending[bucket]
		combined.add(c)
		pending[bucket] = combined
		return nil
	})
	if err != nil {
		return err
	}
	for key, rebuilt := range pending {
		original := data[key]
		if rebuilt.Requests != original.Requests {
			if invalidAggregateAccounting(original) {
				// Missing details cannot justify a new partition of historical totals.
				unknown := Counters{CanonicalUnclassifiedRequests: original.Requests}
				raw := original.rawTokenTotals()
				unknown.DisplayTokens = &raw
				original = replaceAccountingProjection(original, unknown)
				if original.NonGenerate != nil {
					part := countersFromScope(*original.NonGenerate)
					partRaw := part.rawTokenTotals()
					part = replaceAccountingProjection(part, Counters{DisplayTokens: &partRaw, CanonicalUnclassifiedRequests: part.Requests})
					original.NonGenerate = part.toScopeCounters()
				}
				data[key] = original
			}
			continue
		}
		original = replaceAccountingProjection(original, rebuilt)
		if original.NonGenerate != nil && rebuilt.NonGenerate != nil && original.NonGenerate.Requests == rebuilt.NonGenerate.Requests {
			copy := replaceAccountingProjection(countersFromScope(*original.NonGenerate), countersFromScope(*rebuilt.NonGenerate))
			original.NonGenerate = copy.toScopeCounters()
		}
		data[key] = original
	}
	return nil
}

func replaceAccountingProjection(original, rebuilt Counters) Counters {
	original.DisplayTokens = rebuilt.DisplayTokens
	original.CanonicalClassifiedRequests = rebuilt.CanonicalClassifiedRequests
	original.CanonicalUnclassifiedRequests = rebuilt.CanonicalUnclassifiedRequests
	original.CanonicalUncachedInputTokens = rebuilt.CanonicalUncachedInputTokens
	original.CanonicalInputTotalTokens = rebuilt.CanonicalInputTotalTokens
	original.CanonicalCacheReadTokens = rebuilt.CanonicalCacheReadTokens
	original.CanonicalCacheCreationTokens = rebuilt.CanonicalCacheCreationTokens
	original.CanonicalCacheCreation5m = rebuilt.CanonicalCacheCreation5m
	original.CanonicalCacheCreation30m = rebuilt.CanonicalCacheCreation30m
	original.CanonicalCacheCreation1h = rebuilt.CanonicalCacheCreation1h
	original.CanonicalCacheCreation12h = rebuilt.CanonicalCacheCreation12h
	original.CanonicalNonReasoningOutput = rebuilt.CanonicalNonReasoningOutput
	original.CanonicalReasoningTokens = rebuilt.CanonicalReasoningTokens
	original.CanonicalOutputTotalTokens = rebuilt.CanonicalOutputTotalTokens
	original.CanonicalTotalTokens = rebuilt.CanonicalTotalTokens
	return original
}

func invalidAggregateAccounting(c Counters) bool {
	if c.CanonicalClassifiedRequests == 0 {
		return false
	}
	a := CanonicalUsage{Status: AccountingStatusClassified,
		InputTotalTokens: c.CanonicalInputTotalTokens, UncachedInputTokens: c.CanonicalUncachedInputTokens,
		CacheReadTokens: c.CanonicalCacheReadTokens, CacheCreationTokens: c.CanonicalCacheCreationTokens,
		CacheCreation5mTokens: c.CanonicalCacheCreation5m, CacheCreation30mTokens: c.CanonicalCacheCreation30m,
		CacheCreation1hTokens: c.CanonicalCacheCreation1h, CacheCreation12hTokens: c.CanonicalCacheCreation12h,
		OutputTotalTokens: c.CanonicalOutputTotalTokens, NonReasoningOutputTokens: c.CanonicalNonReasoningOutput,
		ReasoningTokens: c.CanonicalReasoningTokens, TotalTokens: c.CanonicalTotalTokens}
	// An explicit presentation projection may legitimately be zero even when the
	// parent raw total is positive (for example, an authoritative breakdown).
	return !validCanonicalPartition(a) || (c.DisplayTokens == nil && c.CanonicalClassifiedRequests == c.Requests && c.CanonicalUnclassifiedRequests == 0 && a.TotalTokens == 0 && c.TotalTokens > 0)
}
