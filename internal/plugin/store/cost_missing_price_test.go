package store

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// missingPriceDiagnosticFixture returns a store holding one request for every
// class the missing-price list has to tell apart:
//
//   - "complete": fully priced.
//   - "noprice": no price for the model.
//   - "partial": one billing step priced, one step without a price.
//   - "ambiguous": priced, but the accounting basis cannot be determined.
//   - "legacy": priced, but only the aggregate row survived (no details).
//   - "tier": priced, but the requested service tier has no schedule.
func missingPriceDiagnosticFixture(t *testing.T) *Store {
	t.Helper()
	config := testConfig(t)
	s, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveModelPrices(map[string]ModelPrice{
		"complete":  {Input: 1, Output: 2},
		"partial":   {Input: 3, Output: 4},
		"ambiguous": {Input: 1, Output: 2, CacheRead: 0.1},
		"legacy":    {Input: 1, Output: 2},
		"tier":      {Input: 1, Output: 2},
	}); err != nil {
		t.Fatal(err)
	}
	in, out := uint64(1000), uint64(100)
	in2, out2 := uint64(2000), uint64(200)
	now := time.Now().UTC().Truncate(time.Minute).Add(-2 * time.Minute)
	for index, usage := range []Usage{
		{Dimensions: Dimensions{Provider: "openai", Model: "complete"}, Counters: Counters{Requests: 1, InputTokens: 1000, OutputTokens: 100, TotalTokens: 1100}},
		{Dimensions: Dimensions{Provider: "openai", Model: "noprice"}, Counters: Counters{Requests: 1, InputTokens: 1000, OutputTokens: 100, TotalTokens: 1100}},
		{Dimensions: Dimensions{Provider: "anthropic", Model: "partial"}, Counters: Counters{Requests: 1, InputTokens: 3000, OutputTokens: 300, TotalTokens: 3300},
			Extended: &UsageExtended{Iterations: []UsageIterationRecord{
				{Model: "unpriced-child", InputTokens: &in, OutputTokens: &out},
				{InputTokens: &in2, OutputTokens: &out2},
			}}},
		{Dimensions: Dimensions{Provider: "unclassified", Model: "ambiguous"}, Counters: Counters{Requests: 1, InputTokens: 1000, CacheReadTokens: 400, TotalTokens: 1400}},
		{Dimensions: Dimensions{Provider: "openai", Model: "legacy"}, Counters: Counters{Requests: 1, InputTokens: 1000, OutputTokens: 100, TotalTokens: 1100}},
		{Dimensions: Dimensions{Provider: "openai", Model: "tier", ServiceTier: "priority"}, Counters: Counters{Requests: 1, InputTokens: 1000, OutputTokens: 100, TotalTokens: 1100}},
	} {
		usage.RequestedAt = now.Add(time.Duration(index) * time.Second)
		if err := s.Record(usage); err != nil {
			t.Fatal(err)
		}
	}
	closeStore(t, s)

	// Keep the aggregate row of "legacy" while removing its request detail,
	// the state a retention cleanup of an old database leaves behind.
	db, err := bolt.Open(config.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		cursor := tx.Bucket(requestsBucket).Cursor()
		for k, v := cursor.First(); k != nil; k, v = cursor.Next() {
			var item RequestDetail
			if err := json.Unmarshal(v, &item); err != nil {
				return err
			}
			if item.Model == "legacy" {
				if err := cursor.Delete(); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	s, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// The missing-price list names exactly the models that have a request without
// a usable price. A request that is unpriced for another reason (unclear
// accounting basis, lost details, an unsupported tier) does not belong there,
// and a request that is only partly priced because one step has no price does.
func TestMissingPriceListFollowsMissingPriceReason(t *testing.T) {
	s := missingPriceDiagnosticFixture(t)

	// The fixture has to reach every class it claims to cover.
	page, err := s.QueryRequests("24h", 0, 100, "")
	if err != nil || page.Total != 5 {
		t.Fatalf("request details: total=%d err=%v", page.Total, err)
	}
	seen := map[string]EstimatedCost{}
	for _, item := range page.Items {
		if item.EstimatedCost == nil {
			t.Fatalf("request %s has no estimate", item.Model)
		}
		seen[item.Model] = *item.EstimatedCost
	}
	classes := map[string]struct {
		priced   bool
		coverage string
		reasons  []string
	}{
		"complete": {true, "complete", nil},
		"noprice":  {false, "unpriced", []string{"missing_price"}},
		"partial":  {true, "partial", []string{"missing_price"}},
		// "legacy" has no detail left; it is covered through the summary below.
		"ambiguous": {false, "unpriced", []string{"ambiguous_accounting"}},
		"tier":      {true, "partial", []string{"missing_service_tier:priority"}},
	}
	for model, want := range classes {
		got, ok := seen[model]
		if !ok {
			t.Fatalf("model %s has no request detail", model)
		}
		if got.Priced != want.priced || got.Coverage != want.coverage || !slices.Equal(got.MissingReasons, want.reasons) {
			t.Fatalf("fixture class %s = priced=%v coverage=%q reasons=%q, want %v %q %q", model, got.Priced, got.Coverage, got.MissingReasons, want.priced, want.coverage, want.reasons)
		}
	}

	costs, err := s.QueryCosts("24h")
	if err != nil {
		t.Fatal(err)
	}
	if costs.Summary.Requests != 6 || costs.Summary.PricedRequests != 3 || costs.Summary.UnpricedRequests != 3 || !slices.Equal(costs.Summary.MissingReasons, []string{"ambiguous_accounting", "missing_price", "missing_request_details", "missing_service_tier:priority"}) {
		t.Fatalf("summary = %+v", costs.Summary)
	}
	want := []MissingPriceStats{
		{Provider: "openai", Model: "noprice", Requests: 1},
		{Provider: "anthropic", Model: "partial", Requests: 1},
	}
	if !slices.Equal(costs.MissingPrices, want) {
		t.Fatalf("missing prices = %+v, want %+v", costs.MissingPrices, want)
	}
}
