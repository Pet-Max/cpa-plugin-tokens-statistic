package plugin

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// modelKindFixture holds one request each for a model without a name, a model
// that really is called "__untitled__", and "gpt-5", recorded at start plus
// 0, 1, and 2 seconds. The explicit model kind has to tell the first two
// apart where the older sentinel value cannot.
func modelKindFixture(t *testing.T) (*pluginRuntime, *store.Store, time.Time) {
	t.Helper()
	runtime, st := epochTestRuntime(t, testConfig(t))
	start := nowUTC().Truncate(time.Minute).Add(-2 * time.Minute)
	for index, model := range []string{"", "__untitled__", "gpt-5"} {
		usage := store.Usage{Dimensions: store.Dimensions{Provider: "openai", Model: model}, RequestedAt: start.Add(time.Duration(index) * time.Second), Counters: store.Counters{Requests: 1, TotalTokens: 100}}
		if err := st.Record(usage); err != nil {
			t.Fatal(err)
		}
	}
	return runtime, st, start
}

func jsonBody(t *testing.T, response pluginapi.ManagementResponse) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(response.Body, &body); err != nil {
		t.Fatalf("response is not a JSON object: %v; body=%s", err, response.Body)
	}
	return body
}

func dig(body map[string]any, path ...string) any {
	var current any = body
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = object[key]
	}
	return current
}

func numberValue(value any) uint64 {
	number, _ := value.(float64)
	return uint64(number)
}

// listModels returns the sorted model names of a response list, so a set of
// rows can be compared without depending on its order.
func listModels(body map[string]any, list string) []string {
	items, _ := body[list].([]any)
	models := make([]string, 0, len(items))
	for _, item := range items {
		model, _ := dig(item.(map[string]any), "model").(string)
		models = append(models, model)
	}
	sort.Strings(models)
	return models
}

func mergedQuery(parts ...url.Values) url.Values {
	merged := url.Values{}
	for _, part := range parts {
		for key, values := range part {
			merged[key] = append([]string(nil), values...)
		}
	}
	return merged
}

var (
	unnamedOnly    = []string{""}
	lookalikeOnly  = []string{"__untitled__"}
	gptOnly        = []string{"gpt-5"}
	unnamedAndLook = []string{"", "__untitled__"}
	allThree       = []string{"", "__untitled__", "gpt-5"}
	lookAndGpt     = []string{"__untitled__", "gpt-5"}
	unnamedAndGpt  = []string{"", "gpt-5"}
)

// The dashboard-wide model filter accepts an explicit kind on every endpoint
// that applies it, while a request without a kind keeps its older meaning.
func TestScopeModelKindSeparatesUnnamedFromLookalike(t *testing.T) {
	runtime, _, _ := modelKindFixture(t)
	endpoints := []struct {
		name  string
		path  func(*pluginRuntime) string
		query url.Values
		count func(body map[string]any) uint64
	}{
		{"stats", func(r *pluginRuntime) string { return r.routes.statsPath }, nil, func(body map[string]any) uint64 { return numberValue(dig(body, "summary", "requests")) }},
		{"initial", func(r *pluginRuntime) string { return r.routes.statsInitialPath }, nil, func(body map[string]any) uint64 { return numberValue(dig(body, "summary", "requests")) }},
		{"trends", func(r *pluginRuntime) string { return r.routes.statsTrendPath }, nil, func(body map[string]any) uint64 {
			points, _ := body["model_series"].([]any)
			var total uint64
			for _, point := range points {
				total += numberValue(dig(point.(map[string]any), "requests"))
			}
			return total
		}},
		{"groups", func(r *pluginRuntime) string { return r.routes.statsGroupsPath }, url.Values{"limit": {"500"}}, func(body map[string]any) uint64 { return numberValue(body["total"]) }},
		{"costs", func(r *pluginRuntime) string { return r.routes.costsPath }, nil, func(body map[string]any) uint64 { return numberValue(dig(body, "summary", "requests")) }},
		{"requests", func(r *pluginRuntime) string { return r.routes.requestsPath }, url.Values{"limit": {"500"}}, func(body map[string]any) uint64 { return numberValue(body["total"]) }},
		{"export requests", func(r *pluginRuntime) string { return r.routes.exportPath }, nil, func(body map[string]any) uint64 { return uint64(len(listModels(body, "requests"))) }},
		{"export groups", func(r *pluginRuntime) string { return r.routes.exportPath }, nil, func(body map[string]any) uint64 { return uint64(len(listModels(body, "groups"))) }},
		{"health calls", func(r *pluginRuntime) string { return r.routes.statsHealthPath }, nil, func(body map[string]any) uint64 { return uint64(len(body["calls"].([]any))) }},
	}
	for _, tc := range []struct {
		name  string
		query url.Values
		want  uint64
	}{
		{"no filter", url.Values{}, 3},
		{"older sentinel", url.Values{"scope_model": {"__untitled__"}}, 2},
		// The older localized value names the unnamed requests only: no model
		// in the fixture carries that text as its name.
		{"older localized value", url.Values{"scope_model": {"未标记模型"}}, 1},
		{"untitled kind", url.Values{"scope_model_kind": {"untitled"}}, 1},
		{"named kind on the lookalike", url.Values{"scope_model": {"__untitled__"}, "scope_model_kind": {"named"}}, 1},
		{"named kind", url.Values{"scope_model": {"gpt-5"}, "scope_model_kind": {"named"}}, 1},
	} {
		for _, endpoint := range endpoints {
			t.Run(tc.name+"/"+endpoint.name, func(t *testing.T) {
				response := managementCall(t, runtime, http.MethodGet, endpoint.path(runtime), mergedQuery(url.Values{"range": {"retention"}}, endpoint.query, tc.query), nil, "", nil)
				expectManagementStatus(t, endpoint.name, response, http.StatusOK)
				if got := endpoint.count(jsonBody(t, response)); got != tc.want {
					t.Fatalf("%s counted %d requests, want %d; body=%s", endpoint.name, got, tc.want, response.Body)
				}
			})
		}
	}
	// Which request the kind selects is visible in the request rows.
	for name, tc := range map[string]struct {
		query url.Values
		want  []string
	}{
		"untitled kind":              {url.Values{"scope_model_kind": {"untitled"}}, unnamedOnly},
		"named kind on the sentinel": {url.Values{"scope_model": {"__untitled__"}, "scope_model_kind": {"named"}}, lookalikeOnly},
	} {
		response := managementCall(t, runtime, http.MethodGet, runtime.routes.requestsPath, mergedQuery(url.Values{"range": {"retention"}}, tc.query), nil, "", nil)
		expectManagementStatus(t, name, response, http.StatusOK)
		if got := listModels(jsonBody(t, response), "items"); !slices.Equal(got, tc.want) {
			t.Fatalf("%s selected %q, want %q", name, got, tc.want)
		}
	}
}

// The table-level model filters (model drill-down and the request table's
// request_model) take the same kind.
func TestTableModelKindSeparatesUnnamedFromLookalike(t *testing.T) {
	runtime, _, _ := modelKindFixture(t)
	surfaces := []struct {
		name      string
		path      func(*pluginRuntime) string
		query     url.Values
		parameter string
		list      string
	}{
		{"groups", func(r *pluginRuntime) string { return r.routes.statsGroupsPath }, url.Values{"limit": {"500"}}, "model", "items"},
		{"requests", func(r *pluginRuntime) string { return r.routes.requestsPath }, url.Values{"limit": {"500"}}, "model", "items"},
		{"export groups", func(r *pluginRuntime) string { return r.routes.exportPath }, nil, "model", "groups"},
		{"export requests", func(r *pluginRuntime) string { return r.routes.exportPath }, nil, "request_model", "requests"},
	}
	for _, tc := range []struct {
		name, parameter, kind string
		want                  []string
	}{
		{"no filter", "", "", allThree},
		{"older sentinel", "__untitled__", "", unnamedAndLook},
		{"untitled kind", "", "untitled", unnamedOnly},
		{"named kind on the lookalike", "__untitled__", "named", lookalikeOnly},
		{"named kind", "gpt-5", "named", gptOnly},
	} {
		for _, surface := range surfaces {
			t.Run(tc.name+"/"+surface.name, func(t *testing.T) {
				query := mergedQuery(url.Values{"range": {"retention"}}, surface.query)
				if tc.parameter != "" {
					query.Set(surface.parameter, tc.parameter)
				}
				if tc.kind != "" {
					query.Set(surface.parameter+"_kind", tc.kind)
				}
				response := managementCall(t, runtime, http.MethodGet, surface.path(runtime), query, nil, "", nil)
				expectManagementStatus(t, surface.name, response, http.StatusOK)
				if got := listModels(jsonBody(t, response), surface.list); !slices.Equal(got, tc.want) {
					t.Fatalf("%s %s selected %q, want %q", surface.name, tc.name, got, tc.want)
				}
			})
		}
	}
}

// Excluding models tells the unnamed requests apart from a model that carries
// the sentinel as its name too.
func TestExcludeModelKindSeparatesUnnamedFromLookalike(t *testing.T) {
	runtime, _, _ := modelKindFixture(t)
	for _, tc := range []struct {
		name  string
		query url.Values
		want  []string
	}{
		{"older sentinel excludes both", url.Values{"exclude_model": {"__untitled__"}}, gptOnly},
		{"named kind excludes the lookalike only", url.Values{"exclude_model": {"__untitled__"}, "exclude_model_kind": {"named"}}, unnamedAndGpt},
		{"exclude_untitled excludes the unnamed only", url.Values{"exclude_untitled": {"1"}}, lookAndGpt},
		{"both exact exclusions", url.Values{"exclude_untitled": {"1"}, "exclude_model": {"__untitled__"}, "exclude_model_kind": {"named"}}, gptOnly},
		{"untitled and a named model excluded", url.Values{"exclude_untitled": {"1"}, "exclude_model": {"gpt-5"}, "exclude_model_kind": {"named"}}, lookalikeOnly},
	} {
		for _, surface := range []struct {
			name string
			path func(*pluginRuntime) string
			list string
		}{
			{"groups", func(r *pluginRuntime) string { return r.routes.statsGroupsPath }, "items"},
			{"export groups", func(r *pluginRuntime) string { return r.routes.exportPath }, "groups"},
		} {
			t.Run(tc.name+"/"+surface.name, func(t *testing.T) {
				query := mergedQuery(url.Values{"range": {"retention"}, "limit": {"500"}}, tc.query)
				response := managementCall(t, runtime, http.MethodGet, surface.path(runtime), query, nil, "", nil)
				expectManagementStatus(t, surface.name, response, http.StatusOK)
				if got := listModels(jsonBody(t, response), surface.list); !slices.Equal(got, tc.want) {
					t.Fatalf("%s %s left %q, want %q", surface.name, tc.name, got, tc.want)
				}
			})
		}
	}
}

// A wrong or incomplete kind is a parameter error, never a silently different
// filter.
func TestModelKindParameterErrors(t *testing.T) {
	runtime, _, _ := modelKindFixture(t)
	for name, query := range map[string]url.Values{
		"unknown scope kind":            {"scope_model_kind": {"bogus"}},
		"scope kind needs a name":       {"scope_model_kind": {"named"}},
		"untitled scope has no name":    {"scope_model": {"gpt-5"}, "scope_model_kind": {"untitled"}},
		"scope kind is case sensitive":  {"scope_model_kind": {"Untitled"}},
		"scope kind is not repeated":    {"scope_model_kind": {"named", "untitled"}},
		"unknown table kind":            {"model_kind": {"bogus"}},
		"table kind needs a name":       {"model_kind": {"named"}},
		"untitled table has no name":    {"model": {"gpt-5"}, "model_kind": {"untitled"}},
		"unknown exclude kind":          {"exclude_model_kind": {"bogus"}},
		"exclude_untitled only takes 1": {"exclude_untitled": {"true"}},
	} {
		query.Set("range", "retention")
		response := managementCall(t, runtime, http.MethodGet, runtime.routes.statsGroupsPath, query, nil, "", nil)
		expectManagementStatus(t, name, response, http.StatusBadRequest)
		if !strings.Contains(strings.ToLower(string(response.Body)), "model") && !strings.Contains(strings.ToLower(string(response.Body)), "exclude_untitled") {
			t.Fatalf("%s: %s", name, response.Body)
		}
	}
	for name, query := range map[string]url.Values{
		"unknown request kind":         {"request_model_kind": {"bogus"}},
		"request kind needs a name":    {"request_model_kind": {"named"}},
		"untitled request has no name": {"request_model": {"gpt-5"}, "request_model_kind": {"untitled"}},
	} {
		query.Set("range", "retention")
		response := managementCall(t, runtime, http.MethodGet, runtime.routes.exportPath, query, nil, "", nil)
		expectManagementStatus(t, name, response, http.StatusBadRequest)
	}
}

// The model candidate list names models only; whether requests without a
// model name exist is reported separately, so the dashboard needs no
// localized text to offer them.
func TestModelCandidatesReportUnnamedRequestsSeparately(t *testing.T) {
	runtime, _, start := modelKindFixture(t)
	for name, path := range map[string]func(*pluginRuntime) string{
		"initial": func(r *pluginRuntime) string { return r.routes.statsInitialPath },
		"stats":   func(r *pluginRuntime) string { return r.routes.statsPath },
	} {
		body := jsonBody(t, managementCall(t, runtime, http.MethodGet, path(runtime), url.Values{"range": {"retention"}}, nil, "", nil))
		if models, _ := dig(body, "all_models").([]any); len(models) != 2 {
			t.Fatalf("%s: all_models = %v, want the two named models only", name, models)
		}
		if flagged, ok := dig(body, "has_untitled_model").(bool); !ok || !flagged {
			t.Fatalf("%s: has_untitled_model = %v, want true while unnamed requests are in range", name, dig(body, "has_untitled_model"))
		}
		// A window that holds no unnamed request does not flag one.
		window := url.Values{
			"range": {"custom"},
			"start": {start.Add(1500 * time.Millisecond).Format(time.RFC3339Nano)},
			"end":   {start.Add(3 * time.Second).Format(time.RFC3339Nano)},
		}
		body = jsonBody(t, managementCall(t, runtime, http.MethodGet, path(runtime), window, nil, "", nil))
		if flagged, ok := dig(body, "has_untitled_model").(bool); !ok || flagged {
			t.Fatalf("%s: has_untitled_model = %v, want false for a window without unnamed requests", name, dig(body, "has_untitled_model"))
		}
	}
}
