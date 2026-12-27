package store

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestDisplayTotalsAcrossQueriesScopesAndRestart(t *testing.T) {
	cfg := testConfig(t)
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	now := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	inputs := []string{
		`{"provider":"openai","model":"m","detail":{"input_tokens":100,"output_tokens":50,"reasoning_tokens":20}}`,
		`{"provider":"openai","model":"m","detail":{"input_tokens":10,"output_tokens":5,"reasoning_tokens":10}}`,
		`{"provider":"anthropic","model":"c","detail":{"input_tokens":23000,"output_tokens":1000,"total_tokens":24000,"iterations":[{"input_tokens":180000,"output_tokens":3500},{"input_tokens":23000,"output_tokens":1000}]}}`,
		`{"provider":"openai","model":"m","generate":false,"operation":"prewarm","detail":{"input_tokens":20}}`,
	}
	for _, raw := range inputs {
		u, err := DecodeUsage([]byte(raw), now)
		if err != nil {
			t.Fatal(err)
		}
		u.RequestedAt = now
		if err := s.Record(u); err != nil {
			t.Fatal(err)
		}
	}
	check := func() {
		t.Helper()
		for _, tc := range []struct {
			scope string
			total uint64
		}{{ScopeGenerate, 207675}, {ScopeAll, 207695}, {ScopeNonGenerate, 20}} {
			opts := QueryOptions{Scope: tc.scope}
			stats, err := s.QueryStatsWithOptions(Range{Name: "retention"}, Filter{}, opts)
			if err != nil || stats.Summary.TotalTokens != tc.total {
				t.Fatalf("stats %s: total=%d, err=%v", tc.scope, stats.Summary.TotalTokens, err)
			}
			initial, err := s.QueryInitialStatsWithOptions(Range{Name: "retention"}, Filter{}, "hour", opts)
			if err != nil || initial.Summary.TotalTokens != tc.total {
				t.Fatalf("initial %s: %+v, %v", tc.scope, initial.Summary, err)
			}
			trend, err := s.QueryStatsTrendWithOptions(Range{Name: "retention"}, Filter{}, "hour", opts)
			if err != nil {
				t.Fatal(err)
			}
			var trendTotal uint64
			for _, p := range trend.ModelSeries {
				trendTotal += p.TotalTokens
			}
			if trendTotal != tc.total {
				t.Fatalf("trend %s=%d, want %d", tc.scope, trendTotal, tc.total)
			}
			page, err := s.QueryRequestPageWithOptions(Range{Name: "retention"}, 0, 100, "", Filter{}, "", opts)
			if err != nil {
				t.Fatal(err)
			}
			var requestTotal uint64
			for _, r := range page.Items {
				requestTotal += r.TotalTokens
				if r.ReasoningTokens == 20 && r.TotalTokens != 150 {
					t.Fatalf("reasoning counted twice: %+v", r)
				}
				if r.Model == "c" && (r.RawTokens == nil || r.RawTokens.TotalTokens != 24000) {
					t.Fatalf("raw compaction request lost: %+v", r)
				}
			}
			if requestTotal != tc.total {
				t.Fatalf("requests %s=%d, want %d", tc.scope, requestTotal, tc.total)
			}
		}
	}
	check()
	backup, err := s.Backup()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Reset(s.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreBackup(backup, s.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	check()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	check()
	// Simulate a v10 mixed bucket that predates optional presentation metadata.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := bolt.Open(cfg.DataPath, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(hoursBucket).ForEach(func(k, v []byte) error {
			b := tx.Bucket(hoursBucket).Bucket(k)
			return b.ForEach(func(key, value []byte) error {
				var c Counters
				if err := json.Unmarshal(value, &c); err != nil {
					return err
				}
				c.DisplayTokens = nil
				if c.NonGenerate != nil {
					c.NonGenerate.DisplayTokens = nil
				}
				encoded, err := json.Marshal(c)
				if err != nil {
					return err
				}
				return b.Put(key, encoded)
			})
		})
	})
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	s, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	check()
}

func TestGroupSnapshotPinsRecordsAndPrices(t *testing.T) {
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
	result, err := requestStore(s, func(resp chan queryResult) any {
		return queryCommand{queryRange: Range{Name: "retention"}, mode: statsQueryGroups, spec: allGroupFields(), scope: ScopeGenerate, includeCosts: true, resp: resp}
	})
	if err != nil || result.err != nil {
		t.Fatalf("snapshot: %v, %v", err, result.err)
	}
	defer result.costTx.Rollback()
	updated := make(chan error, 1)
	go func() {
		if err := s.Record(u); err != nil {
			updated <- err
			return
		}
		_, err := s.SaveModelPrices(map[string]ModelPrice{"m": {Input: 2}})
		updated <- err
	}()
	_, costs, err := s.scanCostsWithView(result.costSnapshot, &GroupSpec{}, func(fn func(*bolt.Tx) error) error { return fn(result.costTx) })
	if err != nil || costs.Summary.Requests != 1 || math.Abs(costs.Summary.TotalUSD-.0001) > 1e-12 || result.groups.Items[0].Requests != 1 {
		t.Fatalf("split snapshot: %+v, %+v, %v", result.groups, costs, err)
	}
	_ = result.costTx.Rollback()
	select {
	case err := <-updated:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("writer blocked after snapshot release")
	}
	groups, err := s.QueryGroupsWithCosts(Range{Name: "retention"}, Filter{}, GroupSpec{}, QueryOptions{Scope: ScopeGenerate})
	if err != nil || len(groups.Items) != 1 || groups.Items[0].Requests != 2 || groups.Items[0].EstimatedCost == nil || math.Abs(groups.Items[0].EstimatedCost.TotalUSD-.0004) > 1e-12 || groups.Items[0].EstimatedCost.Requests != 2 {
		t.Fatalf("joint group response: %+v, %v", groups, err)
	}
}
