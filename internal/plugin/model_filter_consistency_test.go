package plugin

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
)

// modelFilterValues is every shape a model filter can take: none, the older
// spellings of the unnamed-model filter, an explicit kind alone, and a kind
// with a name.
var modelFilterValues = []struct{ value, kind string }{
	{"", ""},
	{"__untitled__", ""},
	{"未标记模型", ""},
	{"", "untitled"},
	{"__untitled__", "named"},
	{"gpt-5", "named"},
}

// The model table, the request table, and the export apply the dashboard-wide
// model filter and the table's own one together, and all three agree on which
// requests that is: a request has to satisfy both.
func TestGroupsRequestsAndExportAgreeOnCombinedModelFilters(t *testing.T) {
	runtime, _, _ := modelKindFixture(t)
	for _, scope := range modelFilterValues {
		for _, local := range modelFilterValues {
			name := "scope=" + scope.value + "/" + scope.kind + " table=" + local.value + "/" + local.kind
			query := url.Values{"range": {"retention"}, "limit": {"500"}}
			if scope.value != "" {
				query.Set("scope_model", scope.value)
			}
			if scope.kind != "" {
				query.Set("scope_model_kind", scope.kind)
			}
			if local.value != "" {
				query.Set("model", local.value)
			}
			if local.kind != "" {
				query.Set("model_kind", local.kind)
			}
			groups := managementCall(t, runtime, http.MethodGet, runtime.routes.statsGroupsPath, query, nil, "", nil)
			requests := managementCall(t, runtime, http.MethodGet, runtime.routes.requestsPath, query, nil, "", nil)
			export := managementCall(t, runtime, http.MethodGet, runtime.routes.exportPath, query, nil, "", nil)
			expectManagementStatus(t, "groups "+name, groups, http.StatusOK)
			expectManagementStatus(t, "requests "+name, requests, http.StatusOK)
			expectManagementStatus(t, "export "+name, export, http.StatusOK)
			table := listModels(jsonBody(t, groups), "items")
			rows := listModels(jsonBody(t, requests), "items")
			file := listModels(jsonBody(t, export), "groups")
			if !slices.Equal(table, rows) || !slices.Equal(table, file) {
				t.Fatalf("%s: the model table selects %q, the request table %q, the export %q", name, table, rows, file)
			}
			// The total of the model table counts exactly its rows.
			if total := numberValue(jsonBody(t, groups)["total"]); total != uint64(len(table)) {
				t.Fatalf("%s: the model table reports %d rows but holds %q", name, total, table)
			}
		}
	}
}

// A scope filter and a table filter that share nothing select nothing, on
// every surface, without an error.
func TestDisjointModelFiltersSelectNothingEverywhere(t *testing.T) {
	runtime, st, _ := modelKindFixture(t)
	book, err := st.SavePriceBookWithRevision(map[string]store.ModelPrice{"gpt-5": {Input: 1, Output: 2}}, nil, nil, st.StoreEpoch())
	if err != nil {
		t.Fatal(err)
	}
	if book.Revision == 0 {
		t.Fatal("expected non-zero price book revision")
	}
	query := url.Values{
		"range": {"retention"}, "limit": {"500"},
		"scope_model": {"__untitled__"}, "scope_model_kind": {"named"},
		"model": {""}, "model_kind": {"untitled"},
	}
	for _, surface := range []struct {
		name string
		path func(*pluginRuntime) string
		list string
	}{
		{"groups", func(r *pluginRuntime) string { return r.routes.statsGroupsPath }, "items"},
		{"requests", func(r *pluginRuntime) string { return r.routes.requestsPath }, "items"},
		{"export", func(r *pluginRuntime) string { return r.routes.exportPath }, "groups"},
	} {
		response := managementCall(t, runtime, http.MethodGet, surface.path(runtime), query, nil, "", nil)
		expectManagementStatus(t, surface.name, response, http.StatusOK)
		payload := jsonBody(t, response)
		if got := listModels(payload, surface.list); len(got) != 0 {
			t.Fatalf("%s selected %q from filters that share nothing", surface.name, got)
		}
		if gotRev := numberValue(payload["price_book_revision"]); gotRev != book.Revision {
			t.Fatalf("%s disjoint filter price_book_revision = %d, want %d", surface.name, gotRev, book.Revision)
		}
	}
}
