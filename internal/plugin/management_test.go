package plugin

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

func TestPluginIDFromResourceBase(t *testing.T) {
	got, err := pluginIDFromResourceBase("/v0/resource/plugins/tokens-statistic")
	if err != nil || got != "tokens-statistic" {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, invalid := range []string{"/wrong/id", "/v0/resource/plugins/a/b", "/v0/resource/plugins/bad id"} {
		if _, err := pluginIDFromResourceBase(invalid); err == nil {
			t.Fatalf("accepted invalid base %q", invalid)
		}
	}
}

func TestManagementRegistrationUsesDynamicPluginID(t *testing.T) {
	runtime := &pluginRuntime{}
	raw, _ := json.Marshal(pluginapi.ManagementRegistrationRequest{ResourceBasePath: "/v0/resource/plugins/custom-id"})
	registration, err := runtime.registerManagement(raw)
	if err != nil {
		t.Fatal(err)
	}
	type routeKey struct{ method, path string }
	want := []routeKey{
		{http.MethodGet, "/plugins/custom-id/stats"},
		{http.MethodGet, "/plugins/custom-id/stats/initial"},
		{http.MethodGet, "/plugins/custom-id/stats/trends"},
		{http.MethodGet, "/plugins/custom-id/stats/groups"},
		{http.MethodGet, "/plugins/custom-id/stats/health"},
		{http.MethodGet, "/plugins/custom-id/requests"},
		{http.MethodGet, "/plugins/custom-id/export"},
		{http.MethodGet, "/plugins/custom-id/costs"},
		{http.MethodGet, "/plugins/custom-id/exchange-rate"},
		{http.MethodGet, "/plugins/custom-id/prices"},
		{http.MethodPut, "/plugins/custom-id/prices"},
		{http.MethodPost, "/plugins/custom-id/prices/sync"},
		{http.MethodGet, "/plugins/custom-id/preferences"},
		{http.MethodPost, "/plugins/custom-id/preferences"},
		{http.MethodGet, "/plugins/custom-id/api-key-info"},
		{http.MethodPut, "/plugins/custom-id/api-key-labels"},
		{http.MethodPost, "/plugins/custom-id/reset"},
		{http.MethodGet, "/plugins/custom-id/backup"},
		{http.MethodPost, "/plugins/custom-id/restore"},
	}
	if len(registration.Routes) != len(want) {
		t.Fatalf("route count = %d, want %d: %+v", len(registration.Routes), len(want), registration.Routes)
	}
	for index, route := range registration.Routes {
		if route.Method != want[index].method || route.Path != want[index].path {
			t.Fatalf("route %d = %s %s, want %s %s", index, route.Method, route.Path, want[index].method, want[index].path)
		}
		if route.Menu != "" {
			t.Fatalf("management route %s %s must not declare a legacy menu", route.Method, route.Path)
		}
	}
	if len(registration.Resources) != 1 {
		t.Fatalf("resources must only contain the static dashboard page: %+v", registration.Resources)
	}
	dashboard := registration.Resources[0]
	if dashboard.Path != "/dashboard" || dashboard.Menu != "Tokens Statistic" {
		t.Fatalf("unexpected dashboard resource: %+v", dashboard)
	}
	if strings.TrimSpace(dashboard.Description) == "" || strings.ContainsAny(dashboard.Description, `<>&'"`) || !strings.Contains(dashboard.Description, "成功率") {
		t.Fatalf("unexpected dashboard resource description: %q", dashboard.Description)
	}
}

func TestCompactStatsResourcesShapePagingAndMethods(t *testing.T) {
	config := testConfig(t)
	config.SyncOnRecord = true
	st, err := store.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: config}
	defer runtime.shutdown()
	registration, err := json.Marshal(pluginapi.ManagementRegistrationRequest{ResourceBasePath: "/v0/resource/plugins/test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.registerManagement(registration); err != nil {
		t.Fatal(err)
	}
	now := nowUTC().Truncate(5 * time.Minute)
	for _, usage := range []store.Usage{
		{Dimensions: store.Dimensions{Provider: "openai", Model: "alpha", Source: "cli", ResponseModel: "alpha-002"}, RequestedAt: now.Add(-4 * time.Minute), Counters: store.Counters{Requests: 2, TotalTokens: 20}},
		{Dimensions: store.Dimensions{Provider: "anthropic", Model: "beta", Source: "cli"}, RequestedAt: now.Add(-3 * time.Minute), Counters: store.Counters{Requests: 1, TotalTokens: 10}},
		{Dimensions: store.Dimensions{Provider: "openai", Model: "alpha", Source: "web", ResponseModel: "alpha"}, RequestedAt: now.Add(-2 * time.Minute), Counters: store.Counters{Requests: 3, TotalTokens: 30}},
	} {
		if err := st.Record(usage); err != nil {
			t.Fatal(err)
		}
	}
	call := func(method, path string, query url.Values) pluginapi.ManagementResponse {
		t.Helper()
		raw, err := json.Marshal(pluginapi.ManagementRequest{Method: method, Path: path, Query: query})
		if err != nil {
			t.Fatal(err)
		}
		response, err := runtime.handleManagement(raw)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	query := url.Values{"range": {"24h"}}
	initialResponse := call(http.MethodGet, runtime.routes.statsInitialPath, query)
	if initialResponse.StatusCode != http.StatusOK || strings.Contains(string(initialResponse.Body), `"groups"`) || strings.Contains(string(initialResponse.Body), `"model_series"`) {
		t.Fatalf("initial response = %+v", initialResponse)
	}
	var initial store.InitialStatsResponse
	if err := json.Unmarshal(initialResponse.Body, &initial); err != nil || initial.SchemaVersion != 2 || initial.BucketSeconds != 300 || initial.Summary.TotalTokens != 60 || len(initial.Models) != 2 || len(initial.Series) != 1 || len(initial.AllModels) != 2 {
		t.Fatalf("initial payload = %+v, %v", initial, err)
	}
	trendResponse := call(http.MethodGet, runtime.routes.statsTrendPath, query)
	var trend store.StatsTrendResponse
	if trendResponse.StatusCode != http.StatusOK || json.Unmarshal(trendResponse.Body, &trend) != nil || trend.BucketSeconds != 300 || len(trend.ModelSeries) != 2 {
		t.Fatalf("trend response = %+v, payload=%+v", trendResponse, trend)
	}
	groupQuery := url.Values{"range": {"24h"}, "offset": {"0"}, "limit": {"1"}, "sort": {"model"}, "direction": {"asc"}}
	groupsResponse := call(http.MethodGet, runtime.routes.statsGroupsPath, groupQuery)
	var groups store.GroupStatsPage
	if groupsResponse.StatusCode != http.StatusOK || json.Unmarshal(groupsResponse.Body, &groups) != nil || groups.Total != 3 || len(groups.Items) != 1 || groups.Items[0].Model != "alpha" {
		t.Fatalf("groups response = %+v, payload=%+v", groupsResponse, groups)
	}
	groupQuery.Set("model", "alpha")
	groupQuery.Set("exclude_model", "alpha")
	groupsResponse = call(http.MethodGet, runtime.routes.statsGroupsPath, groupQuery)
	if groupsResponse.StatusCode != http.StatusOK || json.Unmarshal(groupsResponse.Body, &groups) != nil || groups.Total != 0 || len(groups.Items) != 0 {
		t.Fatalf("filtered groups response = %+v, payload=%+v", groupsResponse, groups)
	}
	groupQuery.Del("model")
	groupQuery.Del("exclude_model")
	groupQuery.Set("limit", "10")
	groupQuery.Set("group_by", "bogus_field")
	groupsResponse = call(http.MethodGet, runtime.routes.statsGroupsPath, groupQuery)
	if groupsResponse.StatusCode != http.StatusBadRequest {
		t.Fatalf("bogus group_by status = %d body=%s", groupsResponse.StatusCode, groupsResponse.Body)
	}
	groupQuery.Set("group_by", "provider")
	groupsResponse = call(http.MethodGet, runtime.routes.statsGroupsPath, groupQuery)
	if groupsResponse.StatusCode != http.StatusOK || json.Unmarshal(groupsResponse.Body, &groups) != nil || groups.Total != 2 || len(groups.Items) != 2 || groups.Items[0].Requests != 5 || groups.Items[0].TotalTokens != 50 {
		t.Fatalf("merged group_by response = %+v, payload=%+v", groupsResponse, groups)
	}
	groupQuery.Set("group_by", "provider,response_model")
	groupsResponse = call(http.MethodGet, runtime.routes.statsGroupsPath, groupQuery)
	if groupsResponse.StatusCode != http.StatusOK || json.Unmarshal(groupsResponse.Body, &groups) != nil || groups.Total != 3 || len(groups.Items) != 3 {
		t.Fatalf("split group_by response = %+v, payload=%+v", groupsResponse, groups)
	}
	groupQuery.Del("group_by")
	exported := call(http.MethodGet, runtime.routes.exportPath, url.Values{"range": {"24h"}, "source": {"cli"}, "sort": {"model"}, "direction": {"asc"}})
	var snapshot store.ExportSnapshot
	if exported.StatusCode != http.StatusOK || json.Unmarshal(exported.Body, &snapshot) != nil || len(snapshot.Requests) != 2 || len(snapshot.Groups) != 2 || snapshot.Groups[0].Model != "alpha" || exported.Headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("export response = %+v, payload=%+v", exported, snapshot)
	}
	for _, invalid := range []url.Values{{"scope": {"bogus"}}, {"range": {"custom"}}, {"sort": {"bogus"}}, {"direction": {"bogus"}}} {
		response := call(http.MethodGet, runtime.routes.exportPath, invalid)
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid export options %v = %+v", invalid, response)
		}
	}
	for _, path := range []string{runtime.routes.statsInitialPath, runtime.routes.statsTrendPath, runtime.routes.statsGroupsPath, runtime.routes.exportPath} {
		response := call(http.MethodPost, path, nil)
		if response.StatusCode != http.StatusMethodNotAllowed || response.Headers.Get("Allow") != http.MethodGet {
			t.Fatalf("method restriction for %s = %+v", path, response)
		}
	}
}

// writeHeaders returns JSON headers carrying the store's current epoch, which
// every write sent through handleManagement has to present.
func writeHeaders(st *store.Store) http.Header {
	headers := http.Header{"Content-Type": []string{"application/json"}}
	headers.Set(StoreEpochHeader, st.StoreEpoch())
	return headers
}

func TestManagementStatsAndReset(t *testing.T) {
	config := testConfig(t)
	st, err := store.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: config, routes: registeredRoutes{
		pluginID:         "test",
		statsPath:        "/v0/management/plugins/test/stats",
		resetPath:        "/v0/management/plugins/test/reset",
		dashboardPath:    "/v0/resource/plugins/test/dashboard",
		requestsPath:     "/v0/management/plugins/test/requests",
		costsPath:        "/v0/management/plugins/test/costs",
		exchangeRatePath: "/v0/management/plugins/test/exchange-rate",
		pricesPath:       "/v0/management/plugins/test/prices",
		priceSyncPath:    "/v0/management/plugins/test/prices/sync",
		preferencesPath:  "/v0/management/plugins/test/preferences",
	}}
	defer runtime.shutdown()
	if err := st.Record(store.Usage{Dimensions: store.Dimensions{Model: "m"}, RequestedAt: nowUTC(), Counters: store.Counters{Requests: 1, InputTokens: 3, TotalTokens: 3}}); err != nil {
		t.Fatal(err)
	}

	statsRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.statsPath, Query: url.Values{"range": []string{"24h"}}})
	response, err := runtime.handleManagement(statsRequest)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("stats response: %+v, %v", response, err)
	}
	if strings.Contains(string(response.Body), `"ok"`) {
		t.Fatal("HTTP response body was incorrectly wrapped in RPC envelope")
	}
	if response.Headers.Get("Cache-Control") != "no-store" {
		t.Fatal("missing no-store header")
	}

	resourceStatsRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.statsPath, Query: url.Values{"range": []string{"24h"}}})
	response, err = runtime.handleManagement(resourceStatsRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"total_tokens":3`) {
		t.Fatalf("resource stats response: %+v, %v", response, err)
	}
	customQuery := url.Values{
		"range": []string{"custom"},
		"start": []string{time.Now().Add(-time.Hour).Format(time.RFC3339)},
		"end":   []string{time.Now().Add(time.Hour).Format(time.RFC3339)},
	}
	customStatsRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.statsPath, Query: customQuery})
	response, err = runtime.handleManagement(customStatsRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"range":"custom"`) || !strings.Contains(string(response.Body), `"total_tokens":3`) {
		t.Fatalf("custom stats response: %+v, %v", response, err)
	}
	invalidRangeRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.statsPath, Query: url.Values{"range": []string{"custom"}, "start": []string{time.Now().Format(time.RFC3339)}}})
	response, err = runtime.handleManagement(invalidRangeRequest)
	if err != nil || response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid custom range response: %+v, %v", response, err)
	}

	requestsRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.requestsPath, Query: url.Values{"range": []string{"24h"}, "offset": []string{"0"}, "limit": []string{"20"}, "model": []string{"m"}}})
	response, err = runtime.handleManagement(requestsRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"total":1`) || !strings.Contains(string(response.Body), `"model":"m"`) {
		t.Fatalf("resource requests response: %+v, %v", response, err)
	}
	requestsResultQuery := url.Values{"range": []string{"24h"}, "result": []string{"failed"}}
	requestsResultRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.requestsPath, Query: requestsResultQuery})
	response, err = runtime.handleManagement(requestsResultRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"total":0`) {
		t.Fatalf("filtered resource requests response: %+v, %v", response, err)
	}
	requestsResultQuery.Set("result", "unknown")
	requestsResultRequest, _ = json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.requestsPath, Query: requestsResultQuery})
	response, err = runtime.handleManagement(requestsResultRequest)
	if err != nil || response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid request result response: %+v, %v", response, err)
	}
	customRequestsQuery := url.Values{}
	for key, values := range customQuery {
		customRequestsQuery[key] = append([]string(nil), values...)
	}
	customRequestsQuery.Set("offset", "0")
	customRequestsQuery.Set("limit", "20")
	customRequestsQuery.Set("model", "m")
	customRequestsRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.requestsPath, Query: customRequestsQuery})
	response, err = runtime.handleManagement(customRequestsRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"range":"custom"`) || !strings.Contains(string(response.Body), `"total":1`) {
		t.Fatalf("custom requests response: %+v, %v", response, err)
	}

	pricesRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.pricesPath})
	response, err = runtime.handleManagement(pricesRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"prices":{}`) {
		t.Fatalf("empty prices response: %+v, %v", response, err)
	}
	preferencesRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.preferencesPath})
	response, err = runtime.handleManagement(preferencesRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"request_page_size":100`) || !strings.Contains(string(response.Body), `"hidden_request_columns":[]`) || !strings.Contains(string(response.Body), `"time_range_mode":"today"`) {
		t.Fatalf("default preferences response: %+v, %v", response, err)
	}
	savePreferencesRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodPost, Path: runtime.routes.preferencesPath, Headers: writeHeaders(st), Body: []byte(`{"request_page_size":50,"dimension_page_size":200,"hidden_request_columns":["source"],"hidden_dimension_columns":["provider"],"time_range_mode":"last_7_days"}`)})
	response, err = runtime.handleManagement(savePreferencesRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"request_page_size":50`) || !strings.Contains(string(response.Body), `"hidden_dimension_columns":["provider"]`) {
		t.Fatalf("save preferences response: %+v, %v", response, err)
	}
	response, err = runtime.handleManagement(preferencesRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"dimension_page_size":200`) || !strings.Contains(string(response.Body), `"hidden_request_columns":["source"]`) || !strings.Contains(string(response.Body), `"time_range_mode":"last_7_days"`) {
		t.Fatalf("persisted preferences response: %+v, %v", response, err)
	}

	savePricesRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodPut, Path: runtime.routes.pricesPath, Headers: writeHeaders(st), Body: []byte(`{"prices":{"m":{"input":2.5,"output":10}}}`)})
	response, err = runtime.handleManagement(savePricesRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"input":2.5`) || !strings.Contains(string(response.Body), `"saved_at":"`) {
		t.Fatalf("save prices response: %+v, %v", response, err)
	}
	response, err = runtime.handleManagement(pricesRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"output":10`) || !strings.Contains(string(response.Body), `"saved_at":"`) {
		t.Fatalf("persisted prices response: %+v, %v", response, err)
	}
	costsRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.costsPath, Query: url.Values{"range": []string{"24h"}}})
	response, err = runtime.handleManagement(costsRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"priced_requests":1`) || !strings.Contains(string(response.Body), `"estimate_basis":"current_price_book"`) {
		t.Fatalf("resource costs response: %+v, %v", response, err)
	}
	customCostsRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.costsPath, Query: customQuery})
	response, err = runtime.handleManagement(customCostsRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"range":"custom"`) || !strings.Contains(string(response.Body), `"priced_requests":1`) {
		t.Fatalf("custom costs response: %+v, %v", response, err)
	}
	catalogServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"openai":{"models":{"m":{"cost":{"input":1,"output":2,"cache_read":0.1,"cache_write":1}}}}}`))
	}))
	defer catalogServer.Close()
	runtime.modelsDevFetcher = &modelsDevFetcher{client: catalogServer.Client(), url: catalogServer.URL}
	syncRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodPost, Path: runtime.routes.priceSyncPath, Headers: writeHeaders(st), Body: []byte(`{"source":"models.dev","models":["m"]}`)})
	response, err = runtime.handleManagement(syncRequest)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"skipped_manual":1`) || !strings.Contains(string(response.Body), `"saved_at":"`) {
		t.Fatalf("price sync response: %+v, %v", response, err)
	}
	invalidPricesRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodPut, Path: runtime.routes.pricesPath, Headers: writeHeaders(st), Body: []byte(`{"prices":{"m":{"input":-1,"output":10}}}`)})
	response, _ = runtime.handleManagement(invalidPricesRequest)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid prices status = %d body=%s", response.StatusCode, response.Body)
	}
	for _, body := range []string{
		`{"prices":{},"unknown":true}`,
		`{"prices":{"m":{"input":1,"unknown":true}}}`,
		`{"prices":{}} {"prices":{}}`,
		``,
	} {
		requestRaw, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodPut, Path: runtime.routes.pricesPath, Headers: writeHeaders(st), Body: []byte(body)})
		response, _ = runtime.handleManagement(requestRaw)
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("strict prices body %q status = %d body=%s", body, response.StatusCode, response.Body)
		}
	}
	unknownSyncRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodPost, Path: runtime.routes.priceSyncPath, Headers: writeHeaders(st), Body: []byte(`{"source":"models.dev","url":"https://example.com"}`)})
	response, _ = runtime.handleManagement(unknownSyncRequest)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown sync field status = %d body=%s", response.StatusCode, response.Body)
	}

	emptyModelsSyncRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodPost, Path: runtime.routes.priceSyncPath, Headers: writeHeaders(st), Body: []byte(`{"source":"models.dev","models":[]}`)})
	response, _ = runtime.handleManagement(emptyModelsSyncRequest)
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(response.Body), "at least one CLIProxyAPI model") {
		t.Fatalf("empty sync models status = %d body=%s", response.StatusCode, response.Body)
	}

	badRequestsRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.requestsPath, Query: url.Values{"offset": []string{"bad"}}})
	response, _ = runtime.handleManagement(badRequestsRequest)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad requests query status = %d", response.StatusCode)
	}

	looseContentType, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodPost, Path: runtime.routes.resetPath, Headers: http.Header{"Content-Type": []string{"application/jsonp"}}, Body: []byte(`{"confirm":"reset"}`)})
	response, _ = runtime.handleManagement(looseContentType)
	if response.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("loose content type status = %d", response.StatusCode)
	}

	badReset, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodPost, Path: runtime.routes.resetPath, Headers: writeHeaders(st), Body: []byte(`{"confirm":"no"}`)})
	response, _ = runtime.handleManagement(badReset)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad reset status = %d", response.StatusCode)
	}
	goodReset, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodPost, Path: runtime.routes.resetPath, Headers: writeHeaders(st), Body: []byte(`{"confirm":"reset"}`)})
	response, _ = runtime.handleManagement(goodReset)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("good reset status = %d body=%s", response.StatusCode, response.Body)
	}
}

func TestSyncModelsDevUsesProvidedCLIModels(t *testing.T) {
	config := testConfig(t)
	st, err := store.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: config}
	defer runtime.shutdown()
	if err := st.Record(store.Usage{Dimensions: store.Dimensions{Model: "usage-only"}, RequestedAt: time.Now().UTC(), Counters: store.Counters{Requests: 1}}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"openai":{"models":{"cli-only":{"cost":{"input":1,"output":2}},"usage-only":{"cost":{"input":9,"output":9}}}}}`))
	}))
	defer server.Close()
	runtime.modelsDevFetcher = &modelsDevFetcher{client: server.Client(), url: server.URL}
	response, err := runtime.syncModelsDev(st.StoreEpoch(), []string{"cli-only"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := response.Prices["cli-only"]; !ok {
		t.Fatalf("CLIProxyAPI model was not synchronized: %+v", response.Prices)
	}
	if _, ok := response.Prices["usage-only"]; ok {
		t.Fatalf("usage-only model was synchronized: %+v", response.Prices)
	}
}

func TestDashboardPreferencesManagementValidation(t *testing.T) {
	config := testConfig(t)
	st, err := store.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: config, routes: registeredRoutes{
		pluginID:        "test",
		preferencesPath: "/v0/management/plugins/test/preferences",
	}}
	defer runtime.shutdown()

	request := func(method string, headers http.Header, body []byte) pluginapi.ManagementResponse {
		raw, _ := json.Marshal(pluginapi.ManagementRequest{Method: method, Path: runtime.routes.preferencesPath, Headers: headers, Body: body})
		response, handleErr := runtime.handleManagement(raw)
		if handleErr != nil {
			t.Fatal(handleErr)
		}
		return response
	}
	jsonHeaders := writeHeaders(st)
	if response := request(http.MethodPost, http.Header{"Content-Type": []string{"text/plain"}}, []byte(`{}`)); response.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("wrong content type status = %d body=%s", response.StatusCode, response.Body)
	}
	invalidBodies := map[string]string{
		"malformed json":     `{`,
		"unknown field":      `{"request_page_size":100,"dimension_page_size":100,"unknown":"value"}`,
		"invalid page size":  `{"request_page_size":0,"dimension_page_size":100}`,
		"invalid column":     `{"request_page_size":100,"dimension_page_size":100,"hidden_request_columns":["nonexistent"]}`,
		"invalid range mode": `{"request_page_size":100,"dimension_page_size":100,"time_range_mode":"yesterday"}`,
		"invalid display":    `{"request_page_size":100,"dimension_page_size":100,"token_display_mode":"billion"}`,
		"incomplete range":   `{"request_page_size":100,"dimension_page_size":100,"time_range_mode":"custom","time_range_start":"2026-08-05"}`,
	}
	for name, body := range invalidBodies {
		if response := request(http.MethodPost, jsonHeaders, []byte(body)); response.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s status = %d body=%s", name, response.StatusCode, response.Body)
		}
	}
	valid := []byte(`{"request_page_size":50,"dimension_page_size":200,"hidden_request_columns":["api_key","latency_ns","alias","response_model"],"hidden_dimension_columns":["api_key","response_model"],"time_range_mode":"last_7_days"}`)
	if response := request(http.MethodPost, jsonHeaders, valid); response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"request_page_size":50`) {
		t.Fatalf("valid save status = %d body=%s", response.StatusCode, response.Body)
	}
	if response := request(http.MethodGet, nil, nil); response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"hidden_request_columns":["alias","response_model","api_key","latency_ns"]`) || !strings.Contains(string(response.Body), `"hidden_dimension_columns":["response_model","api_key"]`) {
		t.Fatalf("read back status = %d body=%s", response.StatusCode, response.Body)
	}
	if response := request(http.MethodPut, jsonHeaders, valid); response.StatusCode != http.StatusMethodNotAllowed || response.Headers.Get("Allow") != http.MethodGet+", "+http.MethodPost {
		t.Fatalf("wrong method response = %+v", response)
	}
}

func TestConcurrentPriceSyncReturnsConflict(t *testing.T) {
	config := testConfig(t)
	config.SyncOnRecord = true
	st, err := store.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: config, routes: registeredRoutes{
		pluginID:      "test",
		priceSyncPath: "/v0/management/plugins/test/prices/sync",
	}}
	defer runtime.shutdown()
	if err := st.Record(store.Usage{Dimensions: store.Dimensions{Model: "m"}, RequestedAt: time.Now().UTC(), Counters: store.Counters{Requests: 1}}); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		once.Do(func() { close(started) })
		<-release
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"openai":{"models":{"m":{"cost":{"input":1,"output":2}}}}}`))
	}))
	defer server.Close()
	runtime.modelsDevFetcher = &modelsDevFetcher{client: server.Client(), url: server.URL}
	raw, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodPost, Path: runtime.routes.priceSyncPath, Headers: writeHeaders(st), Body: []byte(`{"source":"models.dev","models":["m"]}`)})
	firstDone := make(chan pluginapi.ManagementResponse, 1)
	go func() {
		response, _ := runtime.handleManagement(raw)
		firstDone <- response
	}()
	<-started
	response, _ := runtime.handleManagement(raw)
	if response.StatusCode != http.StatusConflict {
		close(release)
		t.Fatalf("concurrent sync status = %d body=%s", response.StatusCode, response.Body)
	}
	close(release)
	if response = <-firstDone; response.StatusCode != http.StatusOK {
		t.Fatalf("first sync status = %d body=%s", response.StatusCode, response.Body)
	}
	response, _ = runtime.handleManagement(raw)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("later sync status = %d body=%s", response.StatusCode, response.Body)
	}
}

func TestStalePriceSyncDoesNotOverwriteNewSettings(t *testing.T) {
	config := testConfig(t)
	config.SyncOnRecord = true
	st, err := store.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: config}
	defer runtime.shutdown()
	if err := st.Record(store.Usage{Dimensions: store.Dimensions{Model: "m"}, RequestedAt: time.Now().UTC(), Counters: store.Counters{Requests: 1}}); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		close(started)
		<-release
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"openai":{"models":{"m":{"cost":{"input":1}}}}}`))
	}))
	defer server.Close()
	runtime.modelsDevFetcher = &modelsDevFetcher{client: server.Client(), url: server.URL}
	done := make(chan error, 1)
	go func() {
		_, err := runtime.syncModelsDev(st.StoreEpoch(), []string{"m"})
		done <- err
	}()
	<-started
	newSettings := store.PriceSyncSettings{ProviderPriority: []string{"anthropic"}, IgnoredSuffixes: []string{"-custom"}}
	if _, err := st.SavePriceBook(map[string]store.ModelPrice{}, &newSettings); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err == nil || errs.HTTPStatus(err) != http.StatusConflict {
		t.Fatalf("stale sync error = %v", err)
	}
	book, err := st.QueryPriceBook()
	if err != nil {
		t.Fatal(err)
	}
	if len(book.SyncSettings.ProviderPriority) != 1 || book.SyncSettings.ProviderPriority[0] != "anthropic" || book.Revision != 1 {
		t.Fatalf("new settings were overwritten: %+v", book)
	}
}

func TestManagementSourceFilterAppliesToStatsRequestsAndCosts(t *testing.T) {
	config := testConfig(t)
	st, err := store.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: config, routes: registeredRoutes{
		pluginID:     "test",
		statsPath:    "/v0/management/plugins/test/stats",
		requestsPath: "/v0/management/plugins/test/requests",
		costsPath:    "/v0/management/plugins/test/costs",
	}}
	defer runtime.shutdown()
	for _, usage := range []store.Usage{
		{Dimensions: store.Dimensions{Model: "alpha", Source: "cli"}, RequestedAt: nowUTC(), Counters: store.Counters{Requests: 1, TotalTokens: 3}},
		{Dimensions: store.Dimensions{Model: "beta", Source: "web"}, RequestedAt: nowUTC(), Counters: store.Counters{Requests: 1, TotalTokens: 5}},
	} {
		if err := st.Record(usage); err != nil {
			t.Fatal(err)
		}
	}
	query := url.Values{"range": []string{"24h"}, "source": []string{"cli"}}
	for _, path := range []string{runtime.routes.statsPath, runtime.routes.requestsPath, runtime.routes.costsPath} {
		if path == runtime.routes.requestsPath {
			query.Set("offset", "0")
			query.Set("limit", "100")
		}
		request, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: path, Query: query})
		response, err := runtime.handleManagement(request)
		if err != nil || response.StatusCode != http.StatusOK || strings.Contains(string(response.Body), `"source":"web"`) {
			t.Fatalf("source-filtered %s response: %+v, %v", path, response, err)
		}
		if path == runtime.routes.statsPath && (!strings.Contains(string(response.Body), `"total_tokens":3`) || !strings.Contains(string(response.Body), `"sources":["cli","web"]`)) {
			t.Fatalf("source-filtered stats response: %+v", response)
		}
		if path == runtime.routes.requestsPath && !strings.Contains(string(response.Body), `"total":1`) {
			t.Fatalf("source-filtered request response: %+v", response)
		}
		if path == runtime.routes.costsPath && !strings.Contains(string(response.Body), `"requests":1`) {
			t.Fatalf("source-filtered cost response: %+v", response)
		}
	}

	allCosts, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.costsPath, Query: url.Values{"range": []string{"24h"}}})
	response, err := runtime.handleManagement(allCosts)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"requests":2`) {
		t.Fatalf("unfiltered costs response: %+v, %v", response, err)
	}
}

func TestManagementIgnoresLegacyAuthenticationIdentityParameters(t *testing.T) {
	config := testConfig(t)
	st, err := store.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: config, routes: registeredRoutes{
		pluginID:     "test",
		statsPath:    "/v0/management/plugins/test/stats",
		requestsPath: "/v0/management/plugins/test/requests",
		costsPath:    "/v0/management/plugins/test/costs",
	}}
	defer runtime.shutdown()
	for _, usage := range []store.Usage{
		{Dimensions: store.Dimensions{Model: "alpha", Source: "Codex-user@example.com"}, RequestedAt: nowUTC(), Counters: store.Counters{Requests: 1, TotalTokens: 3}},
		{Dimensions: store.Dimensions{Model: "beta", Source: "Antigravity-user@example.com"}, RequestedAt: nowUTC(), Counters: store.Counters{Requests: 1, TotalTokens: 5}},
	} {
		if err := st.Record(usage); err != nil {
			t.Fatal(err)
		}
	}
	query := url.Values{"range": []string{"24h"}, "source": []string{"Codex-user@example.com"}, "auth_provider": []string{"ignored"}, "auth_account": []string{"ignored"}}
	for _, path := range []string{runtime.routes.statsPath, runtime.routes.requestsPath, runtime.routes.costsPath} {
		if path == runtime.routes.requestsPath {
			query.Set("offset", "0")
			query.Set("limit", "100")
		}
		request, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: path, Query: query})
		response, err := runtime.handleManagement(request)
		if err != nil || response.StatusCode != http.StatusOK || strings.Contains(string(response.Body), "\"auth_provider\"") || strings.Contains(string(response.Body), "\"auth_account\"") {
			t.Fatalf("identity-filtered %s response: %+v, %v", path, response, err)
		}
	}
}

func TestDashboardSecurityContract(t *testing.T) {
	response := dashboardResponse()
	html := string(response.Body)
	for _, required := range []string{"/v0/resource/plugins/", "/v0/management/plugins/", "Authorization", "type=\"password\"", "textContent", "replaceChildren", "load().catch"} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing %q", required)
		}
	}
	// Storage policy: browser storage writes are limited to the obfuscated
	// remembered-key entry and the remember-preference flag, both namespaced,
	// always removed by name. No wholesale wipes, nothing else is ever written.
	if strings.Count(html, "localStorage.setItem") != 2 || !strings.Contains(html, "localStorage.setItem('tokens-statistic-remembered-key',encodeStorageValue(JSON.stringify({key:key})))") || !strings.Contains(html, "localStorage.setItem('tokens-statistic-remember-pref',remember?'1':'0')") {
		t.Fatal("dashboard must limit localStorage writes to the obfuscated remembered-key entry and the remember-preference flag")
	}
	if !strings.Contains(html, "localStorage.removeItem('tokens-statistic-remembered-key')") {
		t.Fatal("dashboard must remove the remembered-key localStorage entry by name")
	}
	if strings.Count(html, "sessionStorage.removeItem") != 1 || !strings.Contains(html, "sessionStorage.removeItem('tokens-statistic-key')") {
		t.Fatal("dashboard must limit sessionStorage removals to its own per-tab key entry")
	}
	for _, forbidden := range []string{"sessionStorage.clear", "connectButton", "logoutButton", "fetch('stats')", `fetch("stats")`} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("dashboard contains forbidden pattern %q", forbidden)
		}
	}
	if response.Headers.Get("Content-Security-Policy") == "" {
		t.Fatal("missing content security policy")
	}
}

func TestManagementBackupAndRestore(t *testing.T) {
	config := testConfig(t)
	st, err := store.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: config, routes: registeredRoutes{
		pluginID:    "test",
		backupPath:  "/v0/management/plugins/test/backup",
		restorePath: "/v0/management/plugins/test/restore",
	}}
	defer runtime.shutdown()
	if err := st.Record(store.Usage{
		Dimensions:  store.Dimensions{Model: "backup-endpoint", Source: "cli"},
		RequestedAt: nowUTC(),
		Counters:    store.Counters{Requests: 1, InputTokens: 4, OutputTokens: 5, TotalTokens: 9},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveDashboardPreferences(store.DashboardPreferences{
		RequestPageSize:   25,
		DimensionPageSize: 50,
	}, st.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveModelPrices(map[string]store.ModelPrice{
		"backup-endpoint": {Input: 1.5, Output: 6},
	}); err != nil {
		t.Fatal(err)
	}

	backupRequest, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.backupPath})
	response, err := runtime.handleManagement(backupRequest)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("backup response: %+v, %v", response, err)
	}
	if response.Headers.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("backup content type = %q", response.Headers.Get("Content-Type"))
	}
	if !strings.Contains(response.Headers.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("backup disposition = %q", response.Headers.Get("Content-Disposition"))
	}
	if response.Headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("backup cache control = %q", response.Headers.Get("Cache-Control"))
	}
	if response.Headers.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("backup nosniff header = %q", response.Headers.Get("X-Content-Type-Options"))
	}
	if len(response.Body) == 0 {
		t.Fatal("expected non-empty backup body")
	}

	backupPath := filepath.Join(t.TempDir(), "endpoint-backup.db")
	if err := os.WriteFile(backupPath, response.Body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.ValidateRestoreDatabase(backupPath); err != nil {
		t.Fatalf("backup body is not a valid bolt database: %v", err)
	}
	backupBody := append([]byte(nil), response.Body...)

	emptyRestore, _ := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   runtime.routes.restorePath,
		Headers: http.Header{
			"Content-Type":      []string{"application/octet-stream"},
			"X-Confirm-Restore": []string{"replace"},
			StoreEpochHeader:    []string{st.StoreEpoch()},
		},
	})
	response, err = runtime.handleManagement(emptyRestore)
	if err != nil || response.StatusCode != http.StatusBadRequest || !strings.Contains(string(response.Body), "backup body must not be empty") {
		t.Fatalf("empty restore response: %+v, %v", response, err)
	}

	invalidTypeRestore, _ := json.Marshal(pluginapi.ManagementRequest{
		Method:  http.MethodPost,
		Path:    runtime.routes.restorePath,
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte("not-a-database"),
	})
	response, err = runtime.handleManagement(invalidTypeRestore)
	if err != nil || response.StatusCode != http.StatusUnsupportedMediaType || !strings.Contains(string(response.Body), "application/octet-stream") {
		t.Fatalf("invalid content type restore response: %+v, %v", response, err)
	}

	missingConfirmRestore, _ := json.Marshal(pluginapi.ManagementRequest{
		Method:  http.MethodPost,
		Path:    runtime.routes.restorePath,
		Headers: http.Header{"Content-Type": []string{"application/octet-stream"}},
		Body:    backupBody,
	})
	response, err = runtime.handleManagement(missingConfirmRestore)
	if err != nil || response.StatusCode != http.StatusBadRequest || !strings.Contains(string(response.Body), "missing X-Confirm-Restore: replace header") {
		t.Fatalf("missing confirm restore response: %+v, %v", response, err)
	}

	invalidBodyRestore, _ := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   runtime.routes.restorePath,
		Headers: http.Header{
			"Content-Type":      []string{"application/octet-stream"},
			"X-Confirm-Restore": []string{"replace"},
			StoreEpochHeader:    []string{st.StoreEpoch()},
		},
		Body: []byte("not-a-database"),
	})
	response, err = runtime.handleManagement(invalidBodyRestore)
	if err != nil || response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid body restore response: %+v, %v", response, err)
	}

	// Oversized restore body is rejected at the management layer before touching storage.
	// Call restoreResponse directly to avoid base64-encoding a 64 MiB payload through JSON.
	oversizedBody := make([]byte, store.MaxDatabaseBackupBytes+1)
	response, err = runtime.restoreResponse(pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   runtime.routes.restorePath,
		Headers: http.Header{
			"Content-Type":      []string{"application/octet-stream"},
			"X-Confirm-Restore": []string{"replace"},
			StoreEpochHeader:    []string{st.StoreEpoch()},
		},
		Body: oversizedBody,
	})
	if err != nil || response.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(response.Body), "backup body is too large") {
		t.Fatalf("oversized restore response: %+v, %v", response, err)
	}

	if err := st.Reset(st.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	// Mutate preferences/prices after backup so restore must reintroduce the originals.
	// Reset only clears usage counters, not preferences or prices.
	if _, err := st.SaveDashboardPreferences(store.DashboardPreferences{
		RequestPageSize:   100,
		DimensionPageSize: 100,
	}, st.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveModelPrices(map[string]store.ModelPrice{
		"mutated-model": {Input: 9, Output: 9},
	}); err != nil {
		t.Fatal(err)
	}
	stats, err := st.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.TotalTokens != 0 {
		t.Fatalf("expected empty stats after reset, got %+v", stats.Summary)
	}

	roundTripRestore, _ := json.Marshal(pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   runtime.routes.restorePath,
		Headers: http.Header{
			"Content-Type":      []string{"application/octet-stream"},
			"X-Confirm-Restore": []string{"replace"},
			StoreEpochHeader:    []string{st.StoreEpoch()},
		},
		Body: backupBody,
	})
	response, err = runtime.handleManagement(roundTripRestore)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(response.Body), `"restored":true`) {
		t.Fatalf("round-trip restore response: %+v, %v", response, err)
	}
	stats, err = st.Query("retention")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.TotalTokens != 9 {
		t.Fatalf("restored total tokens = %d, want 9", stats.Summary.TotalTokens)
	}
	preferences, err := st.QueryDashboardPreferences()
	if err != nil {
		t.Fatal(err)
	}
	if preferences.RequestPageSize != 25 || preferences.DimensionPageSize != 50 {
		t.Fatalf("restored preferences = %+v, want request=25 dimension=50", preferences)
	}
	prices, err := st.QueryModelPrices()
	if err != nil {
		t.Fatal(err)
	}
	if len(prices) != 1 || prices["backup-endpoint"].Input != 1.5 || prices["backup-endpoint"].Output != 6 {
		t.Fatalf("restored model prices = %+v", prices)
	}
}

func TestAPIKeyIdentitiesFromRequestUnionsRepeatedRefs(t *testing.T) {
	hashA := strings.Repeat("a", 32)
	hashB := strings.Repeat("b", 32)
	refA := apikey.Ref(1, hashA)
	refB := apikey.Ref(2, hashB)
	request := pluginapi.ManagementRequest{Query: url.Values{"api_key_ref": {refA, "", refB, refA}}}
	got, err := apiKeyIdentitiesFromRequest(request, nil)
	if err != nil {
		t.Fatalf("parse repeated refs: %v", err)
	}
	if len(got) != 2 || got[0] != refA || got[1] != refB {
		t.Fatalf("identities = %#v, want first-seen unique [%q %q]", got, refA, refB)
	}
}

func TestAPIKeyIdentitiesFromRequestRejectsRefAndHashTogether(t *testing.T) {
	refA := apikey.Ref(1, strings.Repeat("a", 32))
	hashB := strings.Repeat("b", 32)
	_, err := apiKeyIdentitiesFromRequest(pluginapi.ManagementRequest{Query: url.Values{"api_key_ref": {refA}, "api_key_hash": {hashB}}}, nil)
	if err == nil || errs.HTTPStatus(err) != http.StatusBadRequest || err.Error() != "api_key_ref and api_key_hash cannot be used together" {
		t.Fatalf("mixed filter error = %v", err)
	}
}

func TestAPIKeyIdentitiesFromRequestRejectsRepeatedHashes(t *testing.T) {
	hashA := strings.Repeat("a", 32)
	hashB := strings.Repeat("b", 32)
	_, err := apiKeyIdentitiesFromRequest(pluginapi.ManagementRequest{Query: url.Values{"api_key_hash": {hashA, hashB}}}, nil)
	if err == nil || errs.HTTPStatus(err) != http.StatusBadRequest || err.Error() != "api_key_hash cannot be repeated; use api_key_ref" {
		t.Fatalf("repeated hash error = %v", err)
	}
}

func TestDashboardPreferencesManagementSaveRoute(t *testing.T) {
	config := testConfig(t)
	st, err := store.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{
		store:  st,
		config: config,
		routes: registeredRoutes{
			pluginID:        "test",
			preferencesPath: "/v0/management/plugins/test/preferences",
		},
	}
	defer runtime.shutdown()

	call := func(method, path string, query url.Values, headers http.Header, body []byte) pluginapi.ManagementResponse {
		if headers == nil {
			headers = http.Header{}
		}
		raw, err := json.Marshal(pluginapi.ManagementRequest{Method: method, Path: path, Query: query, Headers: headers, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		response, err := runtime.handleManagement(raw)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}

	wrongMethod := call(http.MethodPut, runtime.routes.preferencesPath, nil, nil, nil)
	if wrongMethod.StatusCode != http.StatusMethodNotAllowed || wrongMethod.Headers.Get("Allow") != http.MethodGet+", "+http.MethodPost {
		t.Fatalf("wrong management save method response = %+v", wrongMethod)
	}

	body, err := json.Marshal(store.DashboardPreferences{
		RequestPageSize:      25,
		DimensionPageSize:    50,
		HiddenRequestColumns: []string{"model", "source"},
		TimeRangeMode:        "last_7_days",
		TokenDisplayMode:     "B",
	})
	if err != nil {
		t.Fatal(err)
	}
	response := call(http.MethodPost, runtime.routes.preferencesPath, nil, writeHeaders(st), body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("management preferences save response = %+v body=%s", response, response.Body)
	}
	var saved store.DashboardPreferences
	if err := json.Unmarshal(response.Body, &saved); err != nil || saved.RequestPageSize != 25 || saved.DimensionPageSize != 50 || len(saved.HiddenRequestColumns) != 2 || saved.TimeRangeMode != "last_7_days" || saved.TokenDisplayMode != "B" {
		t.Fatalf("saved preferences payload = %s, err = %v", response.Body, err)
	}

	invalidBody := []byte(`{"request_page_size":0,"dimension_page_size":50}`)
	response = call(http.MethodPost, runtime.routes.preferencesPath, nil, writeHeaders(st), invalidBody)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid management preferences save response = %+v body=%s", response, response.Body)
	}

	response = call(http.MethodGet, runtime.routes.preferencesPath, nil, nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("resource preferences read response = %+v body=%s", response, response.Body)
	}
	saved = store.DashboardPreferences{}
	if err := json.Unmarshal(response.Body, &saved); err != nil || saved.RequestPageSize != 25 || saved.DimensionPageSize != 50 || saved.TokenDisplayMode != "B" {
		t.Fatalf("stored preferences payload = %s, err = %v", response.Body, err)
	}

	legacyQuery := url.Values{"save": {"1"}, "request_page_size": {"75"}, "dimension_page_size": {"100"}, "token_display_mode": {"m"}}
	response = call(http.MethodGet, runtime.routes.preferencesPath, legacyQuery, nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("legacy query parameters must be ignored on GET = %+v body=%s", response, response.Body)
	}
	saved = store.DashboardPreferences{}
	if err := json.Unmarshal(response.Body, &saved); err != nil || saved.RequestPageSize != 25 || saved.DimensionPageSize != 50 || saved.TokenDisplayMode != "B" {
		t.Fatalf("legacy query must not change stored preferences = %s, err = %v", response.Body, err)
	}
}

func TestSortGroupStatsEstimatedCostAndPriceSource(t *testing.T) {
	models := func(items []store.GroupStats) []string {
		out := make([]string, 0, len(items))
		for _, item := range items {
			out = append(out, item.Model)
		}
		return out
	}
	newItems := func() []store.GroupStats {
		return []store.GroupStats{
			{Dimensions: store.Dimensions{Model: "m-a"}, PriceSources: []string{"models.dev"}, EstimatedCost: &store.CostAmounts{PricedRequests: 1, TotalUSD: 5}},
			{Dimensions: store.Dimensions{Model: "m-b"}, PriceSources: []string{"manual"}, EstimatedCost: &store.CostAmounts{PricedRequests: 1, TotalUSD: 1}},
			{Dimensions: store.Dimensions{Model: "m-c"}},
			{Dimensions: store.Dimensions{Model: "m-d"}, EstimatedCost: &store.CostAmounts{PricedRequests: 1, TotalUSD: 5}},
		}
	}
	items := newItems()
	if err := sortGroupStats(items, "estimated_cost", "desc"); err != nil {
		t.Fatalf("estimated_cost desc: %v", err)
	}
	if got, want := models(items), []string{"m-a", "m-d", "m-b", "m-c"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("estimated_cost desc order = %v, want %v", got, want)
	}
	items = newItems()
	if err := sortGroupStats(items, "estimated_cost", "asc"); err != nil {
		t.Fatalf("estimated_cost asc: %v", err)
	}
	if got, want := models(items), []string{"m-b", "m-a", "m-d", "m-c"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("estimated_cost asc order = %v, want %v", got, want)
	}
	items = newItems()
	if err := sortGroupStats(items, "estimated_cost", "desc"); err != nil {
		t.Fatalf("estimated_cost must handle unpriced rows: %v", err)
	}
	items = newItems()
	if err := sortGroupStats(items, "price_source", "asc"); err != nil {
		t.Fatalf("price_source asc: %v", err)
	}
	if got, want := models(items), []string{"m-c", "m-d", "m-b", "m-a"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("price_source asc order = %v, want %v", got, want)
	}
	items = newItems()
	if err := sortGroupStats(items, "price_source", "desc"); err != nil {
		t.Fatalf("price_source desc: %v", err)
	}
	if got, want := models(items), []string{"m-a", "m-b", "m-c", "m-d"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("price_source desc order = %v, want %v", got, want)
	}
	items = newItems()
	if err := sortGroupStats(items, "not_a_column", "desc"); err == nil {
		t.Fatal("unknown sort key must be rejected")
	}
}

// The request-model column of the model table sorts on the server for both
// the page and the export, like every other text column.
func TestSortGroupStatsResponseModel(t *testing.T) {
	models := func(items []store.GroupStats) []string {
		out := make([]string, 0, len(items))
		for _, item := range items {
			out = append(out, item.Model)
		}
		return out
	}
	newItems := func() []store.GroupStats {
		return []store.GroupStats{
			{Dimensions: store.Dimensions{Model: "m-a", ResponseModel: "zulu"}},
			{Dimensions: store.Dimensions{Model: "m-b"}},
			{Dimensions: store.Dimensions{Model: "m-c", ResponseModel: "alpha"}},
			{Dimensions: store.Dimensions{Model: "m-d", ResponseModel: "mike"}},
		}
	}
	for _, tc := range []struct {
		direction string
		want      []string
	}{
		{"asc", []string{"m-b", "m-c", "m-d", "m-a"}},
		{"desc", []string{"m-a", "m-d", "m-c", "m-b"}},
	} {
		items := newItems()
		if err := sortGroupStats(items, "response_model", tc.direction); err != nil {
			t.Fatalf("response_model %s: %v", tc.direction, err)
		}
		if got := models(items); strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Fatalf("response_model %s order = %v, want %v", tc.direction, got, tc.want)
		}
	}
}

func TestManagementHealthEndpointIgnoresTimeRangeAndAppliesObjectFilters(t *testing.T) {
	config := testConfig(t)
	config.HealthWarn = 95
	config.HealthCrit = 80
	st, err := store.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: config, routes: registeredRoutes{
		pluginID:        "test",
		statsHealthPath: "/v0/management/plugins/test/stats/health",
	}}
	defer runtime.shutdown()
	if err := st.Record(store.Usage{Dimensions: store.Dimensions{Model: "m", Source: "s1"}, RequestedAt: time.Now().UTC(), Counters: store.Counters{Requests: 2, FailedRequests: 1, TotalTokens: 9}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Record(store.Usage{Dimensions: store.Dimensions{Model: "m", Source: "s2"}, RequestedAt: time.Now().UTC(), Counters: store.Counters{Requests: 5, TotalTokens: 50}}); err != nil {
		t.Fatal(err)
	}

	type healthPayload struct {
		SchemaVersion uint32 `json:"schema_version"`
		WarnPercent   int    `json:"warn_percent"`
		CritPercent   int    `json:"crit_percent"`
		Day           []struct {
			Requests    uint64 `json:"requests"`
			BucketStart string `json:"bucket_start"`
		} `json:"day"`
		Days []struct {
			Requests uint64 `json:"requests"`
		} `json:"days"`
		Throughput *struct {
			Window1m struct {
				Requests       uint64 `json:"requests"`
				FailedRequests uint64 `json:"failed_requests"`
				TotalTokens    uint64 `json:"total_tokens"`
			} `json:"window_1m"`
			Window5m struct {
				Requests uint64 `json:"requests"`
			} `json:"window_5m"`
			Peak24h struct {
				RPM uint64 `json:"rpm"`
				TPM uint64 `json:"tpm"`
			} `json:"peak_24h"`
			Minutes60 []struct {
				Requests    uint64 `json:"requests"`
				TotalTokens uint64 `json:"total_tokens"`
			} `json:"minutes_60"`
		} `json:"throughput"`
	}

	// Garbage time parameters must be ignored: the health panel has no time filter.
	request, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.statsHealthPath, Query: url.Values{
		"range":  []string{"custom"},
		"start":  []string{"not-a-timestamp"},
		"end":    []string{"also-not"},
		"source": []string{"s1"},
	}})
	response, err := runtime.handleManagement(request)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("health response: %+v, %v", response, err)
	}
	var payload healthPayload
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		t.Fatalf("decode health payload: %v / %s", err, response.Body)
	}
	if payload.SchemaVersion != 1 || payload.WarnPercent != 95 || payload.CritPercent != 80 {
		t.Fatalf("health header fields: %+v", payload)
	}
	if len(payload.Day) != 24 || len(payload.Days) != 24 {
		t.Fatalf("health window sizes: day=%d days=%d", len(payload.Day), len(payload.Days))
	}
	if payload.Day[23].Requests != 2 {
		t.Fatalf("health day newest bucket: %+v", payload.Day[23])
	}
	if payload.Day[0].BucketStart == "" {
		t.Fatal("missing bucket_start")
	}
	if payload.Throughput == nil || len(payload.Throughput.Minutes60) != 60 {
		t.Fatalf("health throughput shape: %+v", payload.Throughput)
	}
	if payload.Throughput.Window1m.Requests != 2 || payload.Throughput.Window1m.FailedRequests != 1 || payload.Throughput.Window1m.TotalTokens != 9 || payload.Throughput.Window5m.Requests != 2 {
		t.Fatalf("health throughput rolling windows: %+v", payload.Throughput)
	}
	if payload.Throughput.Peak24h.RPM != 2 || payload.Throughput.Peak24h.TPM != 9 {
		t.Fatalf("health throughput peak_24h: %+v", payload.Throughput.Peak24h)
	}

	// An out-of-range or malformed tz must be rejected; a valid one is accepted.
	invalidTz, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.statsHealthPath, Query: url.Values{"tz": []string{"abc"}}})
	response, err = runtime.handleManagement(invalidTz)
	if err != nil || response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid tz response: %+v, %v", response, err)
	}
	invalidTz, _ = json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.statsHealthPath, Query: url.Values{"tz": []string{"9999"}}})
	response, err = runtime.handleManagement(invalidTz)
	if err != nil || response.StatusCode != http.StatusBadRequest {
		t.Fatalf("out-of-range tz response: %+v, %v", response, err)
	}
	validTz, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.statsHealthPath, Query: url.Values{"tz": []string{"480"}}})
	response, err = runtime.handleManagement(validTz)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("valid tz response: %+v, %v", response, err)
	}

	// A scope_model that matches nothing empties the buckets but keeps the shape.
	request, _ = json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.statsHealthPath, Query: url.Values{
		"scope_model": []string{"no-such-model"},
	}})
	response, err = runtime.handleManagement(request)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("scoped health response: %+v, %v", response, err)
	}
	payload = healthPayload{}
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		t.Fatalf("decode scoped health payload: %v / %s", err, response.Body)
	}
	if payload.Day[23].Requests != 0 {
		t.Fatalf("scope_model filter leaked usage: %+v", payload.Day[23])
	}
	if payload.Throughput == nil || len(payload.Throughput.Minutes60) != 60 || payload.Throughput.Window1m.Requests != 0 || payload.Throughput.Peak24h.RPM != 0 {
		t.Fatalf("scope_model filter leaked throughput: %+v", payload.Throughput)
	}
}

func TestManagementStatsGranularityQueryParam(t *testing.T) {
	cfg := testConfig(t)
	cfg.SyncOnRecord = true
	st, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: cfg}
	defer runtime.shutdown()
	registration, err := json.Marshal(pluginapi.ManagementRegistrationRequest{ResourceBasePath: "/v0/resource/plugins/test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.registerManagement(registration); err != nil {
		t.Fatal(err)
	}

	now := nowUTC().Truncate(5 * time.Minute)
	for _, usage := range []store.Usage{
		{Dimensions: store.Dimensions{Provider: "openai", Model: "alpha"}, RequestedAt: now.Add(-4 * time.Minute), Counters: store.Counters{Requests: 1, TotalTokens: 10}},
		{Dimensions: store.Dimensions{Provider: "openai", Model: "alpha"}, RequestedAt: now.Add(-3 * time.Minute), Counters: store.Counters{Requests: 1, TotalTokens: 20}},
	} {
		if err := st.Record(usage); err != nil {
			t.Fatal(err)
		}
	}

	call := func(path string, query url.Values) pluginapi.ManagementResponse {
		t.Helper()
		raw, err := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: path, Query: query})
		if err != nil {
			t.Fatal(err)
		}
		response, err := runtime.handleManagement(raw)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}

	var initial store.InitialStatsResponse
	res := call(runtime.routes.statsInitialPath, url.Values{"range": {"24h"}, "granularity": {"minute"}})
	if res.StatusCode != http.StatusOK || json.Unmarshal(res.Body, &initial) != nil || initial.BucketSeconds != 60 || len(initial.Series) != 2 {
		t.Fatalf("24h minute initial = %+v, body=%s", initial, res.Body)
	}

	var trend store.StatsTrendResponse
	res = call(runtime.routes.statsTrendPath, url.Values{"range": {"24h"}, "granularity": {"minute"}})
	if res.StatusCode != http.StatusOK || json.Unmarshal(res.Body, &trend) != nil || trend.BucketSeconds != 60 || len(trend.ModelSeries) != 2 {
		t.Fatalf("24h minute trend = %+v, body=%s", trend, res.Body)
	}

	res = call(runtime.routes.statsTrendPath, url.Values{"range": {"30d"}, "granularity": {"hour"}})
	trend = store.StatsTrendResponse{}
	if res.StatusCode != http.StatusOK || json.Unmarshal(res.Body, &trend) != nil || trend.BucketSeconds != 3600 {
		t.Fatalf("30d hour trend = %+v, body=%s", trend, res.Body)
	}

	res = call(runtime.routes.statsTrendPath, url.Values{"range": {"30d"}, "granularity": {"minute"}})
	trend = store.StatsTrendResponse{}
	if res.StatusCode != http.StatusOK || json.Unmarshal(res.Body, &trend) != nil || trend.BucketSeconds != 21600 {
		t.Fatalf("30d capped minute trend = %+v, body=%s", trend, res.Body)
	}

	for _, path := range []string{runtime.routes.statsInitialPath, runtime.routes.statsTrendPath} {
		bad := call(path, url.Values{"range": {"24h"}, "granularity": {"bogus"}})
		if bad.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s bogus granularity status = %d body=%s", path, bad.StatusCode, bad.Body)
		}
	}
}

func TestManagementGroupsRespectsScopeModelFilter(t *testing.T) {
	cfg := testConfig(t)
	cfg.SyncOnRecord = true
	st, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: cfg}
	defer runtime.shutdown()
	registration, err := json.Marshal(pluginapi.ManagementRegistrationRequest{ResourceBasePath: "/v0/resource/plugins/test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.registerManagement(registration); err != nil {
		t.Fatal(err)
	}

	now := nowUTC().Truncate(time.Minute)
	for _, usage := range []store.Usage{
		{Dimensions: store.Dimensions{Provider: "openai", Model: "alpha"}, RequestedAt: now.Add(-2 * time.Minute), Counters: store.Counters{Requests: 1, TotalTokens: 100}},
		{Dimensions: store.Dimensions{Provider: "openai", Model: "beta"}, RequestedAt: now.Add(-time.Minute), Counters: store.Counters{Requests: 2, TotalTokens: 200}},
	} {
		if err := st.Record(usage); err != nil {
			t.Fatal(err)
		}
	}

	callGroups := func(query url.Values) store.GroupStatsPage {
		t.Helper()
		raw, err := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: runtime.routes.statsGroupsPath, Query: query})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runtime.handleManagement(raw)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("groups query %v failed: status=%d err=%v body=%s", query, res.StatusCode, err, res.Body)
		}
		var page store.GroupStatsPage
		if err := json.Unmarshal(res.Body, &page); err != nil {
			t.Fatal(err)
		}
		return page
	}

	scoped := callGroups(url.Values{"range": {"24h"}, "scope_model": {"alpha"}})
	if scoped.Total != 1 || len(scoped.Items) != 1 || scoped.Items[0].Model != "alpha" {
		t.Fatalf("scope_model alone did not filter groups: %+v", scoped)
	}

	localOnly := callGroups(url.Values{"range": {"24h"}, "model": {"beta"}})
	if localOnly.Total != 1 || len(localOnly.Items) != 1 || localOnly.Items[0].Model != "beta" {
		t.Fatalf("model alone did not filter groups: %+v", localOnly)
	}

	matched := callGroups(url.Values{"range": {"24h"}, "scope_model": {"alpha"}, "model": {"alpha"}})
	if matched.Total != 1 || len(matched.Items) != 1 || matched.Items[0].Model != "alpha" {
		t.Fatalf("matching scope_model+model failed: %+v", matched)
	}

	disjoint := callGroups(url.Values{"range": {"24h"}, "scope_model": {"alpha"}, "model": {"beta"}})
	if disjoint.Total != 0 || len(disjoint.Items) != 0 {
		t.Fatalf("disjoint scope_model+model must return empty page: %+v", disjoint)
	}
}

func TestManagementSavePricesRevisionCASAndSpecialModelNames(t *testing.T) {
	cfg := testConfig(t)
	st, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: cfg, routes: registeredRoutes{
		pluginID:   "test",
		pricesPath: "/v0/management/plugins/test/prices",
	}}
	defer runtime.shutdown()

	put := func(body string) pluginapi.ManagementResponse {
		t.Helper()
		raw, _ := json.Marshal(pluginapi.ManagementRequest{
			Method:  http.MethodPut,
			Path:    runtime.routes.pricesPath,
			Headers: writeHeaders(st),
			Body:    []byte(body),
		})
		res, handleErr := runtime.handleManagement(raw)
		if handleErr != nil {
			t.Fatal(handleErr)
		}
		return res
	}

	first := put(`{"prices":{"m":{"input":1,"output":2}}}`)
	if first.StatusCode != http.StatusOK {
		t.Fatalf("initial save status=%d body=%s", first.StatusCode, first.Body)
	}
	second := put(`{"prices":{"m":{"input":1,"output":2},"added":{"input":3,"output":6}},"expected_revision":1}`)
	if second.StatusCode != http.StatusOK {
		t.Fatalf("second save status=%d body=%s", second.StatusCode, second.Body)
	}
	stale := put(`{"prices":{"m":{"input":9,"output":9}},"expected_revision":1}`)
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("stale save status=%d, want 409 body=%s", stale.StatusCode, stale.Body)
	}
	missingRev := put(`{"prices":{"m":{"input":9,"output":9}}}`)
	if missingRev.StatusCode != http.StatusConflict {
		t.Fatalf("missing expected_revision after edits status=%d, want 409 body=%s", missingRev.StatusCode, missingRev.Body)
	}
	protoSave := put(`{"prices":{"__proto__":{"input":5,"output":10},"added":{"input":3,"output":6}},"expected_revision":2}`)
	if protoSave.StatusCode != http.StatusOK || !strings.Contains(string(protoSave.Body), `"__proto__":{`) {
		t.Fatalf("proto model save status=%d body=%s", protoSave.StatusCode, protoSave.Body)
	}
}

func TestManagementGroupCostsConservationScopeAndDSTTimezones(t *testing.T) {
	cfg := testConfig(t)
	cfg.RetentionDays = 365
	cfg.SyncOnRecord = true
	st, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: cfg, routes: registeredRoutes{
		pluginID:         "test",
		statsInitialPath: "/v0/management/plugins/test/stats/initial",
		statsTrendPath:   "/v0/management/plugins/test/stats/trends",
		statsGroupsPath:  "/v0/management/plugins/test/stats/groups",
		statsHealthPath:  "/v0/management/plugins/test/stats/health",
		costsPath:        "/v0/management/plugins/test/costs",
		requestsPath:     "/v0/management/plugins/test/requests",
	}}
	defer runtime.shutdown()

	if _, err := st.SavePriceBook(map[string]store.ModelPrice{
		"gpt-5": {
			Input: 2, Output: 10, CacheRead: 0.5, Source: store.PriceSourceManual,
			ServiceTiers: map[string]store.ServiceTierPrice{
				"priority": {Input: 4, Output: 20, CacheRead: 1},
			},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}

	// DST fall-back day in America/New_York (2026-11-01):
	// Record 1 at 01:30 EDT (-04:00 -> 05:30Z), Record 2 at 01:30 EST (-05:00 -> 06:30Z) — same wall hour, distinct UTC instants!
	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	tEDT := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC) // 01:30 EDT (first 01:xx)
	tEST := time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC) // 01:30 EST (second 01:xx)
	tPrewarm := time.Date(2026, 11, 1, 7, 0, 0, 0, time.UTC)

	records := []string{
		`{"Provider":"openai","Model":"gpt-5","ServiceTier":"standard","Generate":true,"RequestedAt":"` + tEDT.Format(time.RFC3339) + `","Detail":{"InputTokens":10000,"OutputTokens":1000,"TotalTokens":11000}}`,
		`{"Provider":"azure","Model":"gpt-5","ServiceTier":"priority","Generate":true,"RequestedAt":"` + tEST.Format(time.RFC3339) + `","Detail":{"InputTokens":10000,"OutputTokens":1000,"TotalTokens":11000}}`,
		`{"Provider":"anthropic","ExecutorType":"claude","Model":"gpt-5","Generate":false,"Operation":"prewarm","RequestedAt":"` + tPrewarm.Format(time.RFC3339) + `","Detail":{"InputTokens":50000,"OutputTokens":0,"TotalTokens":50000}}`,
	}
	for _, raw := range records {
		if _, err := runtime.handleUsage([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	}

	call := func(path string, query url.Values) pluginapi.ManagementResponse {
		t.Helper()
		raw, _ := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: path, Query: query})
		res, callErr := runtime.handleManagement(raw)
		if callErr != nil {
			t.Fatal(callErr)
		}
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s -> %d: %s", path, res.StatusCode, res.Body)
		}
		return res
	}

	baseStart := time.Date(2026, 11, 1, 0, 0, 0, 0, nyLoc).UTC().Format(time.RFC3339)
	baseEnd := time.Date(2026, 11, 2, 0, 0, 0, 0, nyLoc).UTC().Format(time.RFC3339)

	// 1. Groups sorted by estimated_cost desc across same model with limit=1 must return the priority group first & conserve sum with /stats/costs.
	topGroupRes := call(runtime.routes.statsGroupsPath, url.Values{
		"range": {"custom"}, "start": {baseStart}, "end": {baseEnd},
		"group_by": {"model,provider,service_tier"}, "sort": {"estimated_cost"}, "direction": {"desc"}, "limit": {"1"}, "scope": {"generate"},
	})
	var topGroup store.GroupStatsPage
	if err := json.Unmarshal(topGroupRes.Body, &topGroup); err != nil {
		t.Fatal(err)
	}
	if topGroup.Total != 2 || len(topGroup.Items) != 1 || topGroup.Items[0].Provider != "azure" || topGroup.Items[0].EstimatedCost == nil {
		t.Fatalf("top estimated_cost group = %+v", topGroup)
	}

	allGroupsRes := call(runtime.routes.statsGroupsPath, url.Values{
		"range": {"custom"}, "start": {baseStart}, "end": {baseEnd},
		"group_by": {"model,provider,service_tier"}, "scope": {"generate"},
	})
	var allGroups store.GroupStatsPage
	_ = json.Unmarshal(allGroupsRes.Body, &allGroups)
	var groupSum float64
	for _, g := range allGroups.Items {
		if g.EstimatedCost != nil {
			groupSum += g.EstimatedCost.TotalUSD
		}
	}

	costsRes := call(runtime.routes.costsPath, url.Values{"range": {"custom"}, "start": {baseStart}, "end": {baseEnd}, "scope": {"generate"}})
	var costs store.CostResponse
	_ = json.Unmarshal(costsRes.Body, &costs)
	if math.Abs(groupSum-costs.Summary.TotalUSD) > 1e-12 || costs.Summary.Requests != 2 {
		t.Fatalf("group cost sum=%v != costs summary=%v (reqs=%d)", groupSum, costs.Summary.TotalUSD, costs.Summary.Requests)
	}

	// 2. scope=non_generate isolates prewarm with non-zero cost (50k * 2/1M = $0.10), while scope=all includes all 3.
	prewarmCostsRes := call(runtime.routes.costsPath, url.Values{"range": {"custom"}, "start": {baseStart}, "end": {baseEnd}, "scope": {"non_generate"}})
	var prewarmCosts store.CostResponse
	_ = json.Unmarshal(prewarmCostsRes.Body, &prewarmCosts)
	if prewarmCosts.Summary.Requests != 1 || math.Abs(prewarmCosts.Summary.TotalUSD-0.10) > 1e-12 {
		t.Fatalf("prewarm cost = %+v, want 1 req and $0.10", prewarmCosts.Summary)
	}

	// 3. IANA DST day + hour bucketing preserves BOTH fall-back hours separately and merges them into 1 local 25h calendar day.
	trendDayRes := call(runtime.routes.statsTrendPath, url.Values{
		"range": {"custom"}, "start": {baseStart}, "end": {baseEnd}, "granularity": {"day"}, "tz_name": {"America/New_York"}, "scope": {"all"},
	})
	var trendDay store.StatsTrendResponse
	_ = json.Unmarshal(trendDayRes.Body, &trendDay)
	if len(trendDay.ModelSeries) != 1 || trendDay.ModelSeries[0].BucketStart != baseStart || trendDay.ModelSeries[0].BucketEnd != baseEnd || trendDay.ModelSeries[0].Requests != 3 {
		t.Fatalf("DST 25h day trend = %+v (want 1 day [%s..%s] with 3 reqs)", trendDay.ModelSeries, baseStart, baseEnd)
	}

	trendHourRes := call(runtime.routes.statsTrendPath, url.Values{
		"range": {"custom"}, "start": {baseStart}, "end": {baseEnd}, "granularity": {"hour"}, "tz_name": {"America/New_York"}, "scope": {"all"},
	})
	var trendHour store.StatsTrendResponse
	_ = json.Unmarshal(trendHourRes.Body, &trendHour)
	if len(trendHour.ModelSeries) != 3 {
		t.Fatalf("DST fall-back repeated 01:xx hours must not collide: %+v", trendHour.ModelSeries)
	}

	// 4. Asia/Kolkata (+05:30) half-hour offset trend alignment
	istRes := call(runtime.routes.statsTrendPath, url.Values{
		"range": {"custom"}, "start": {baseStart}, "end": {baseEnd}, "granularity": {"hour"}, "tz_name": {"Asia/Kolkata"}, "scope": {"generate"},
	})
	var istTrend store.StatsTrendResponse
	_ = json.Unmarshal(istRes.Body, &istTrend)
	if len(istTrend.ModelSeries) != 2 || !strings.HasSuffix(istTrend.ModelSeries[0].BucketStart, ":30:00Z") {
		t.Fatalf("Asia/Kolkata half-hour bucket = %+v", istTrend.ModelSeries)
	}
}
