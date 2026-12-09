package store

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestHistoricalCostCoverageIncludesMissingDetails(t *testing.T) {
	for _, retained := range []int{0, 1, 3} {
		t.Run(strconv.Itoa(retained)+"_retained", func(t *testing.T) {
			cfg := testConfig(t)
			s, err := Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.SaveModelPrices(map[string]ModelPrice{"m": {Input: 1}}); err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC().Truncate(time.Minute).Add(-2 * time.Minute)
			for i, alias := range []string{"A", "B", "B"} {
				u := Usage{Dimensions: Dimensions{Provider: "openai", Model: "m", Alias: alias, Source: alias}, RequestedAt: at.Add(time.Duration(i) * time.Second), Counters: Counters{Requests: 1, InputTokens: 1000000, TotalTokens: 1000000}}
				if err := s.Record(u); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Record(Usage{Dimensions: Dimensions{Provider: "openai", Model: "m", Source: "auxiliary"}, RequestedAt: at, NonGenerate: true, Counters: Counters{Requests: 1, InputTokens: 1000000, TotalTokens: 1000000}}); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			// Keep the aggregate rows while removing older details from a legacy database.
			db, err := bolt.Open(cfg.DataPath, 0600, nil)
			if err != nil {
				t.Fatal(err)
			}
			err = db.Update(func(tx *bolt.Tx) error {
				if err := tx.Bucket(metaBucket).Put(schemaKey, encodeUint64(9)); err != nil {
					return err
				}
				cursor := tx.Bucket(requestsBucket).Cursor()
				for k, v := cursor.First(); k != nil; k, v = cursor.Next() {
					var item RequestDetail
					if err := json.Unmarshal(v, &item); err != nil {
						return err
					}
					if item.Sequence <= uint64(3-retained) {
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
			s, err = Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if err := ValidateRestoreDatabase(cfg.DataPath); err != nil {
				t.Fatal(err)
			}
			s, err = Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			check := func(cost *CostAmounts, requests, priced uint64) {
				t.Helper()
				if cost == nil || cost.Requests != requests || cost.PricedRequests != priced || cost.UnpricedRequests != requests-priced || math.Abs(cost.TotalUSD-float64(priced)) > 1e-12 {
					t.Fatalf("coverage or known amount changed: %+v, want requests=%d priced=%d", cost, requests, priced)
				}
				want := "complete"
				if priced == 0 {
					want = "unpriced"
				} else if priced < requests {
					want = "partial"
				}
				if cost.Coverage != want || slices.Contains(cost.MissingReasons, "missing_request_details") != (priced < requests) {
					t.Fatalf("coverage = %+v, want %s", cost, want)
				}
			}
			groups, err := s.QueryGroupsWithCosts(Range{Name: "retention"}, Filter{}, allGroupFields(), QueryOptions{})
			if err != nil || len(groups.Items) != 2 {
				t.Fatalf("groups: %+v, %v", groups, err)
			}
			for _, g := range groups.Items {
				requests, priced := uint64(2), uint64(min(retained, 2))
				if g.Alias == "A" {
					requests, priced = 1, uint64(retained/3)
				}
				check(g.EstimatedCost, requests, priced)
			}
			merged, err := s.QueryGroupsWithCosts(Range{Name: "retention"}, Filter{}, GroupSpec{}, QueryOptions{})
			if err != nil || len(merged.Items) != 1 {
				t.Fatalf("merged groups: %+v, %v", merged, err)
			}
			check(merged.Items[0].EstimatedCost, 3, uint64(retained))
			costs, err := s.QueryCosts("retention")
			if err != nil || len(costs.Models) != 1 || len(costs.Series) != 1 {
				t.Fatalf("costs: %+v, %v", costs, err)
			}
			check(&costs.Summary, 3, uint64(retained))
			check(&costs.Models[0].CostAmounts, 3, uint64(retained))
			check(&costs.Series[0].CostAmounts, 3, uint64(retained))
			for _, scope := range []string{ScopeNonGenerate, ScopeAll} {
				scoped, err := s.QueryCostsWithOptions(Range{Name: "retention"}, Filter{}, QueryOptions{Scope: scope})
				if err != nil {
					t.Fatal(err)
				}
				requests, priced := uint64(1), uint64(1)
				if scope == ScopeAll {
					requests, priced = 4, uint64(retained+1)
				}
				check(&scoped.Summary, requests, priced)
			}
			filtered, err := s.QueryCostsByFilter(Range{Name: "retention"}, Filter{Source: "B"})
			if err != nil {
				t.Fatal(err)
			}
			check(&filtered.Summary, 2, uint64(min(retained, 2)))
			aligned, err := s.QueryCostsByFilter(Range{Name: "custom", Start: at, End: at.Add(time.Minute)}, Filter{})
			if err != nil {
				t.Fatal(err)
			}
			check(&aligned.Summary, 3, uint64(retained))
			exportCases := []struct {
				name       string
				queryRange Range
				filter     Filter
				opts       QueryOptions
				tables     ExportFilters
				details    int
				aliases    []string
			}{
				{name: "retention", queryRange: Range{Name: "retention"}, details: retained, aliases: []string{"A", "B"}},
				{name: "aligned minute", queryRange: Range{Name: "custom", Start: at, End: at.Add(time.Minute)}, details: retained, aliases: []string{"A", "B"}},
				{name: "source filter", queryRange: Range{Name: "retention"}, filter: Filter{Source: "B"}, details: min(retained, 2), aliases: []string{"B"}},
				{name: "non-generation", queryRange: Range{Name: "retention"}, opts: QueryOptions{Scope: ScopeNonGenerate}, details: 1, aliases: []string{""}},
				{name: "all scopes", queryRange: Range{Name: "retention"}, opts: QueryOptions{Scope: ScopeAll}, details: retained + 1, aliases: []string{"", "A", "B"}},
				{name: "excluded group model", queryRange: Range{Name: "retention"}, tables: ExportFilters{ExcludedModels: []string{"m"}}, details: retained},
				{name: "group model filter", queryRange: Range{Name: "retention"}, tables: ExportFilters{Model: "other"}, details: retained},
				{name: "request source filter", queryRange: Range{Name: "retention"}, tables: ExportFilters{RequestSource: "B"}, details: min(retained, 2), aliases: []string{"A", "B"}},
				{name: "request result filter", queryRange: Range{Name: "retention"}, tables: ExportFilters{RequestResult: "failed"}, aliases: []string{"A", "B"}},
				{name: "empty exact seconds", queryRange: Range{Name: "custom", Start: at.Add(10 * time.Second), End: at.Add(20 * time.Second)}},
			}
			for _, tc := range exportCases {
				t.Run("export/"+tc.name, func(t *testing.T) {
					page, err := s.QueryGroupsWithCosts(tc.queryRange, tc.filter, allGroupFields(), tc.opts)
					if err != nil {
						t.Fatal(err)
					}
					exported, err := s.QueryExportWithOptions(tc.queryRange, tc.filter, tc.opts, tc.tables)
					if err != nil {
						t.Fatal(err)
					}
					if len(exported.Requests) != tc.details || len(exported.Groups) != len(tc.aliases) {
						t.Fatalf("export has %d details and %d groups, want %d and %d", len(exported.Requests), len(exported.Groups), tc.details, len(tc.aliases))
					}
					for _, alias := range tc.aliases {
						actual := slices.IndexFunc(exported.Groups, func(g GroupStats) bool { return g.Alias == alias })
						expected := slices.IndexFunc(page.Items, func(g GroupStats) bool { return g.Alias == alias })
						if actual < 0 || expected < 0 || !reflect.DeepEqual(exported.Groups[actual], page.Items[expected]) {
							t.Fatalf("export group %q differs from the page: export=%+v page=%+v", alias, exported.Groups, page.Items)
						}
					}
				})
			}
			// Exact-second queries must not count requests outside their time range.
			exact, err := s.QueryCostsByFilter(Range{Name: "custom", Start: at.Add(10 * time.Second), End: at.Add(20 * time.Second)}, Filter{})
			if err != nil || exact.Summary.Requests != 0 || len(exact.Models) != 0 {
				t.Fatalf("partial minute counted unrelated requests: %+v, %v", exact, err)
			}
		})
	}
}
