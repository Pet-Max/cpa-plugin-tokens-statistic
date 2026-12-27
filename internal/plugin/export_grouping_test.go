package plugin

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// /export groups the model rows exactly like the paged group endpoint does for
// the same group_by: a hidden dimension column merges its rows. Without the
// parameter every group field stays on, as before.
func TestExportFollowsGroupBy(t *testing.T) {
	config := testConfig(t)
	config.APIKeySecret = apikey.DefaultSecret
	runtime, st := epochTestRuntime(t, config)
	rows := []struct {
		key, provider, alias, source string
		requests                     int
	}{
		{"export-key-a", "openai", "a1", "cli", 2},
		{"export-key-a", "openai", "a2", "cli", 1},
		{"export-key-b", "azure", "b1", "cli", 4},
		{"export-key-b", "azure", "b1", "sdk", 3},
	}
	start := nowUTC().Truncate(time.Minute).Add(-2 * time.Minute)
	hashOf := map[string]string{}
	for _, row := range rows {
		for n := 0; n < row.requests; n++ {
			usage := encryptedUsageForTest(t, runtime.crypto, row.key, "m", 1000)
			usage.Dimensions.Provider, usage.Dimensions.Alias, usage.Dimensions.Source = row.provider, row.alias, row.source
			usage.RequestedAt = start
			if err := st.Record(usage); err != nil {
				t.Fatal(err)
			}
			hashOf[row.key] = usage.Dimensions.APIKeyHash
		}
	}
	refA, refB := apikey.Ref(1, hashOf["export-key-a"]), apikey.Ref(1, hashOf["export-key-b"])

	groups := func(groupBy string) []store.GroupStats {
		t.Helper()
		query := url.Values{"range": {"retention"}, "limit": {"500"}}
		if groupBy != "" {
			query.Set("group_by", groupBy)
		}
		response := managementCall(t, runtime, http.MethodGet, runtime.routes.statsGroupsPath, query, nil, "", nil)
		expectManagementStatus(t, "GET groups group_by="+groupBy, response, http.StatusOK)
		var page store.GroupStatsPage
		if err := json.Unmarshal(response.Body, &page); err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	exported := func(groupBy string) (store.ExportSnapshot, pluginapi.ManagementResponse) {
		t.Helper()
		query := url.Values{"range": {"retention"}}
		if groupBy != "" {
			query.Set("group_by", groupBy)
		}
		response := managementCall(t, runtime, http.MethodGet, runtime.routes.exportPath, query, nil, "", nil)
		var snapshot store.ExportSnapshot
		if response.StatusCode == http.StatusOK {
			if err := json.Unmarshal(response.Body, &snapshot); err != nil {
				t.Fatal(err)
			}
		}
		return snapshot, response
	}
	// one row per (label → requests), labels taken from the field that group_by keeps apart.
	counts := func(items []store.GroupStats, label func(store.GroupStats) string) map[string]uint64 {
		out := map[string]uint64{}
		for _, item := range items {
			out[label(item)] += item.Requests
		}
		return out
	}
	check := func(name, groupBy string, label func(store.GroupStats) string, want map[string]uint64, rows int) {
		t.Helper()
		snapshot, response := exported(groupBy)
		expectManagementStatus(t, "export "+name, response, http.StatusOK)
		if len(snapshot.Requests) != 10 {
			t.Fatalf("%s: the request rows depend on the grouping: %d rows", name, len(snapshot.Requests))
		}
		if got := counts(snapshot.Groups, label); len(snapshot.Groups) != rows || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: export groups = %+v (counts %v), want %d rows %v", name, snapshot.Groups, got, rows, want)
		}
		// The page shows the same rows it would export.
		if page := groups(groupBy); !reflect.DeepEqual(page, snapshot.Groups) {
			t.Fatalf("%s: page groups differ from the exported groups: page=%+v export=%+v", name, page, snapshot.Groups)
		}
	}
	byRef := func(item store.GroupStats) string { return item.APIKeyRef }
	bySource := func(item store.GroupStats) string { return item.Source }
	byProvider := func(item store.GroupStats) string { return item.Provider }
	byAlias := func(item store.GroupStats) string { return item.Alias }
	byEverything := func(item store.GroupStats) string {
		return strings.Join([]string{item.APIKeyRef, item.Provider, item.Alias, item.Source}, "/")
	}

	// Old callers that send no grouping keep every dimension column.
	check("without group_by", "", byEverything, map[string]uint64{
		refA + "/openai/a1/cli": 2, refA + "/openai/a2/cli": 1, refB + "/azure/b1/cli": 4, refB + "/azure/b1/sdk": 3,
	}, 4)
	check("by model and key", "model,api_key", byRef, map[string]uint64{refA: 3, refB: 7}, 2)
	check("by model only", "model", func(store.GroupStats) string { return "m" }, map[string]uint64{"m": 10}, 1)
	check("by model and source", "model,source", bySource, map[string]uint64{"cli": 7, "sdk": 3}, 2)
	check("by model and provider", "model,provider", byProvider, map[string]uint64{"openai": 3, "azure": 7}, 2)
	check("by model and alias", "model,alias", byAlias, map[string]uint64{"a1": 2, "a2": 1, "b1": 7}, 3)

	// Hiding the key column merges the keys and leaves no key reference in the row.
	snapshot, _ := exported("model")
	if merged := snapshot.Groups[0]; merged.APIKeyRef != "" || merged.APIKeyHash != "" || merged.APIKey != "" || merged.TotalTokens != 10000 || merged.Requests != 10 {
		t.Fatalf("merged row still names a key or lost requests: %+v", merged)
	}
	split, _ := exported("model,api_key")
	refs := map[string]bool{}
	for _, item := range split.Groups {
		if item.APIKeyRef == "" {
			t.Fatalf("split row without key reference: %+v", item)
		}
		refs[item.APIKeyRef] = true
	}
	if len(refs) != 2 || !refs[refA] || !refs[refB] {
		t.Fatalf("key references in the export = %v, want %q and %q", refs, refA, refB)
	}

	for _, groupBy := range []string{"bogus", "model,bogus", "api-key"} {
		_, response := exported(groupBy)
		expectManagementError(t, response, http.StatusBadRequest, "")
		if !strings.Contains(string(response.Body), "unsupported group_by field") {
			t.Fatalf("group_by=%q: %s", groupBy, response.Body)
		}
	}
}
