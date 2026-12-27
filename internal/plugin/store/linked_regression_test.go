package store

import (
	"encoding/json"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestHistoricalTotalOnlyAccountingAcrossQueries(t *testing.T) {
	cfg := testConfig(t)
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	u, err := DecodeUsage([]byte(`{"provider":"openai","model":"m","detail":{"total_tokens":3}}`), at)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Record(u); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Reproduce the v10 shape: a positive raw total and a classified zero partition.
	db, err := bolt.Open(cfg.DataPath, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(requestsBucket)
		k, v := b.Cursor().First()
		var item RequestDetail
		if err := json.Unmarshal(v, &item); err != nil {
			return err
		}
		item.Accounting = &CanonicalUsage{Status: AccountingStatusClassified, Mode: AccountingModeSubsetIncludedReasoning}
		item.Counters.DisplayTokens = nil
		encoded, err := json.Marshal(item)
		if err != nil {
			return err
		}
		if err := b.Put(k, encoded); err != nil {
			return err
		}
		hours := tx.Bucket(hoursBucket)
		h, _ := hours.Cursor().First()
		bucket := hours.Bucket(h)
		key, value := bucket.Cursor().First()
		var c Counters
		if err := json.Unmarshal(value, &c); err != nil {
			return err
		}
		c.DisplayTokens = nil
		c.CanonicalClassifiedRequests, c.CanonicalUnclassifiedRequests = 1, 0
		encoded, err = json.Marshal(c)
		if err != nil {
			return err
		}
		return bucket.Put(key, encoded)
	})
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	s, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []Range{{Name: "retention"}, {Name: "custom", Start: at.Add(-time.Second), End: at.Add(time.Second)}} {
		stats, err := s.QueryStatsWithOptions(q, Filter{}, QueryOptions{})
		if err != nil || stats.Summary.TotalTokens != 3 || stats.Summary.CanonicalUnclassifiedRequests != 1 {
			t.Fatalf("history query %s: %+v, %v", q.Name, stats.Summary, err)
		}
	}
	page, err := s.QueryRequestPageWithOptions(Range{Name: "retention"}, 0, 10, "", Filter{}, "", QueryOptions{})
	if err != nil || len(page.Items) != 1 || page.Items[0].TotalTokens != 3 || page.Items[0].Accounting.Status != AccountingStatusUnclassified {
		t.Fatalf("history details: %+v, %v", page, err)
	}
}

func TestBillingCoverageRejectsUnusableUnits(t *testing.T) {
	for _, tc := range []struct{ name, raw, reason string }{
		{"ttl", `{"provider":"anthropic","model":"m","detail":{"input_tokens":10,"cache_creation_tokens":5,"CacheCreation1hTokens":10}}`, "inconsistent_cache_creation_ttl"},
		{"image_count", `{"provider":"openai","model":"m","detail":{"ImageCount":2}}`, "missing_modality_rate:image_count"},
		{"audio_output", `{"provider":"openai","model":"m","detail":{"output_tokens":10,"AudioOutputTokens":20}}`, "inconsistent_modality:output_audio"},
		{"image_output", `{"provider":"openai","model":"m","detail":{"output_tokens":10,"ImageOutputTokens":20}}`, "inconsistent_modality:image_output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, err := DecodeUsage([]byte(tc.raw), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			cost := estimateRequestCost(requestDetailForUsage(u, 1), map[string]ModelPrice{"m": {Input: 1, Output: 2, CacheCreation: 1.25, ImageOutput: 10, OutputAudio: 20}})
			if cost.Coverage != "partial" || !strings.Contains(strings.Join(cost.MissingReasons, ","), tc.reason) {
				t.Fatalf("incomplete units claimed complete: %+v", cost)
			}
			if tc.name == "ttl" && (u.CacheCreation1hTokens != 10 || u.Accounting.CacheCreation1hTokens != 0) {
				t.Fatal("reported TTL lost or invalid TTL priced")
			}
		})
	}
	u, _ := DecodeUsage([]byte(`{"provider":"openai","model":"m","detail":{"output_tokens":10,"reasoning_tokens":5}}`), time.Now())
	cost := estimateRequestCost(requestDetailForUsage(u, 1), map[string]ModelPrice{"m": {Output: 2}})
	if math.Abs(cost.TotalUSD-.00002) > 1e-12 || math.Abs(cost.ReasoningUSD-.00001) > 1e-12 || cost.ReasoningUSD > cost.OutputUSD {
		t.Fatalf("reasoning subtotal: %+v", cost)
	}
}

func TestExplicitZeroProjectionSurvivesDetailPruning(t *testing.T) {
	cfg := testConfig(t)
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Record(Usage{Dimensions: Dimensions{Provider: "openai", Model: "m"}, RequestedAt: time.Now().UTC(), Counters: Counters{Requests: 1, TotalTokens: 3}, Accounting: &CanonicalUsage{Status: AccountingStatusClassified, Mode: AccountingModeBreakdown}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := bolt.Open(cfg.DataPath, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(requestsBucket)
		cursor := bucket.Cursor()
		for k, _ := cursor.First(); k != nil; k, _ = cursor.Next() {
			if err := cursor.Delete(); err != nil {
				return err
			}
		}
		return nil
	})
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	s, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	stats, err := s.QueryStatsWithOptions(Range{Name: "retention"}, Filter{}, QueryOptions{})
	if err != nil || stats.Summary.TotalTokens != 0 || stats.Summary.CanonicalClassifiedRequests != 1 {
		t.Fatalf("authoritative zero was replaced by raw totals: %+v, %v", stats.Summary, err)
	}
}

func TestStatsExactAndHealthShareAccounting(t *testing.T) {
	s, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	u, _ := DecodeUsage([]byte(`{"provider":"gemini","model":"m","detail":{"input_tokens":100,"output_tokens":50,"reasoning_tokens":20}}`), at)
	if err := s.Record(u); err != nil {
		t.Fatal(err)
	}
	for _, q := range []Range{{Name: "retention"}, {Name: "custom", Start: at.Add(-time.Second), End: at.Add(time.Second)}} {
		stats, err := s.QueryStatsWithOptions(q, Filter{}, QueryOptions{})
		if err != nil || stats.Summary.OutputTokens != 70 || stats.Summary.TotalTokens != 170 {
			t.Fatalf("stats: %+v, %v", stats.Summary, err)
		}
	}
	h, err := s.QueryHealthWithOptions(Filter{}, QueryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var output, total uint64
	for _, b := range h.Day {
		output += b.OutputTokens
		total += b.TotalTokens
	}
	if output != 70 || total != 170 {
		t.Fatalf("health: output=%d total=%d", output, total)
	}
	bad := Usage{RequestedAt: at, Dimensions: Dimensions{Provider: "openai", Model: "bad"}, Counters: Counters{Requests: 1, InputTokens: 5, OutputTokens: 10, ReasoningTokens: 20, TotalTokens: 15}, Accounting: &CanonicalUsage{Status: AccountingStatusClassified, InputTotalTokens: 5, OutputTotalTokens: 10, ReasoningTokens: 20, TotalTokens: 15}}
	if err := s.Record(bad); err != nil {
		t.Fatal(err)
	}
	for _, q := range []Range{{Name: "retention"}, {Name: "custom", Start: at.Add(-time.Second), End: at.Add(time.Second)}} {
		stats, err := s.QueryStatsWithOptions(q, Filter{Model: "bad"}, QueryOptions{})
		if err != nil || stats.Summary.CanonicalUnclassifiedRequests != 1 || stats.Summary.CanonicalClassifiedRequests != 0 {
			t.Fatalf("inconsistent query: %+v, %v", stats.Summary, err)
		}
	}
}

func TestExportSnapshotMatchesRequestAndGroupCosts(t *testing.T) {
	s, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.SaveModelPrices(map[string]ModelPrice{"m": {Input: 1}}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	for i := range 3 {
		u := Usage{Dimensions: Dimensions{Provider: "openai", Model: "m", Source: "cli"}, RequestedAt: at.Add(time.Duration(i) * time.Second), Counters: Counters{Requests: 1, InputTokens: 100, TotalTokens: 100}, NonGenerate: i == 2}
		if err := s.Record(u); err != nil {
			t.Fatal(err)
		}
	}
	for _, scope := range []string{ScopeGenerate, ScopeNonGenerate, ScopeAll} {
		snap, err := s.QueryExportWithOptions(Range{Name: "custom", Start: at.Add(-time.Second), End: at.Add(time.Minute)}, Filter{Source: "cli"}, QueryOptions{Scope: scope}, ExportFilters{})
		if err != nil {
			t.Fatal(err)
		}
		want := 2
		if scope == ScopeAll {
			want = 3
		}
		if scope == ScopeNonGenerate {
			want = 1
		}
		if len(snap.Requests) != want || len(snap.Groups) != 1 || snap.Groups[0].Requests != uint64(want) {
			t.Fatalf("export scope %s: %+v", scope, snap)
		}
		var amount float64
		seen := map[uint64]bool{}
		for _, r := range snap.Requests {
			if seen[r.Sequence] || r.Sequence > snap.HighWater {
				t.Fatal("unstable export sequence")
			}
			seen[r.Sequence] = true
			amount += r.EstimatedCost.TotalUSD
		}
		if math.Abs(amount-snap.Groups[0].EstimatedCost.TotalUSD) > 1e-12 {
			t.Fatal("export cost mismatch")
		}
	}
}

func TestCostSnapshotSurvivesConcurrentRestore(t *testing.T) {
	openPriced := func(input uint64, rate float64) *Store {
		t.Helper()
		s, err := Open(testConfig(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if _, err := s.SaveModelPrices(map[string]ModelPrice{"m": {Input: rate}}); err != nil {
			t.Fatal(err)
		}
		if err := s.Record(Usage{Dimensions: Dimensions{Provider: "openai", Model: "m"}, RequestedAt: time.Now().UTC().Add(-time.Minute), Counters: Counters{Requests: 1, InputTokens: input, TotalTokens: input}}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s, replacement := openPriced(100, 1), openPriced(1000, 10)
	backup, err := replacement.Backup()
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	s.costScanHook = func() { close(started); <-release }
	type result struct {
		response CostResponse
		err      error
	}
	queried := make(chan result, 1)
	go func() { r, err := s.QueryCosts("24h"); queried <- result{r, err} }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("cost snapshot was not acquired")
	}
	restored := make(chan error, 1)
	go func() { restored <- s.RestoreBackup(backup, s.StoreEpoch()) }()
	once.Do(func() { close(release) })
	select {
	case r := <-queried:
		if r.err != nil || r.response.Summary.Requests != 1 || math.Abs(r.response.Summary.TotalUSD-.0001) > 1e-12 {
			t.Fatalf("query mixed old prices with restored records: %+v, %v", r.response, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pinned query did not finish")
	}
	select {
	case err := <-restored:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("restore remained blocked after query release")
	}
	s.costScanHook = nil
	after, err := s.QueryCosts("24h")
	if err != nil || math.Abs(after.Summary.TotalUSD-.01) > 1e-12 {
		t.Fatalf("restored cost: %+v, %v", after, err)
	}
}

func TestExportPinsRecordsAndPricesDuringWrites(t *testing.T) {
	cfg := testConfig(t)
	cfg.FlushBatchSize = 1
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.SaveModelPrices(map[string]ModelPrice{"m": {Input: 1}}); err != nil {
		t.Fatal(err)
	}
	u := Usage{Dimensions: Dimensions{Provider: "openai", Model: "m"}, RequestedAt: time.Now().UTC().Add(-time.Minute), Counters: Counters{Requests: 1, InputTokens: 100, TotalTokens: 100}}
	if err := s.Record(u); err != nil {
		t.Fatal(err)
	}
	q := Range{Name: "retention"}
	groups, snapshot, err := s.acquireGroupCostSnapshot(q, Filter{}, allGroupFields(), QueryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.readTx.Rollback()
	updated := make(chan error, 1)
	go func() {
		if err := s.Record(u); err != nil {
			updated <- err
			return
		}
		_, err := s.SaveModelPrices(map[string]ModelPrice{"m": {Input: 2}})
		updated <- err
	}()
	before, err := exportFromSnapshot(snapshot, q, Filter{}, ExportFilters{}, groups.Items)
	if err != nil || len(before.Requests) != 1 || len(before.Groups) != 1 || math.Abs(before.Requests[0].EstimatedCost.TotalUSD-.0001) > 1e-12 || math.Abs(before.Groups[0].EstimatedCost.TotalUSD-.0001) > 1e-12 {
		t.Fatalf("export mixed snapshots: %+v, %v", before, err)
	}
	_ = snapshot.readTx.Rollback()
	select {
	case err := <-updated:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("export reader did not release writer")
	}
	after, err := s.QueryExportWithOptions(q, Filter{}, QueryOptions{}, ExportFilters{})
	if err != nil || len(after.Requests) != 2 || math.Abs(after.Groups[0].EstimatedCost.TotalUSD-.0004) > 1e-12 || after.HighWater <= before.HighWater || after.PriceBookRevision <= before.PriceBookRevision {
		t.Fatalf("new export missed committed changes: %+v, %v", after, err)
	}
}
