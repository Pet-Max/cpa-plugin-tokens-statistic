package plugin

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

func TestDashboardReviewRegressionsExecution(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available")
	}
	var cases []map[string]any
	for _, d := range []store.Dimensions{
		{Provider: "copilot", Model: "claude-sonnet"},
		{Provider: "copilot", Model: "gpt-5"},
		{Provider: "copilot", ExecutorType: "ClaudeExecutor", Model: "gpt-5"},
		{Provider: "copilot", Model: "claude-sonnet", ResponseModel: "gpt-5"},
		{Provider: "openai-compatibility", ExecutorType: "claude"},
		{Provider: "openai-compatible-relay", Model: "claude-sonnet"},
		{Provider: "anthropic"}, {Provider: "google"}, {Provider: "meta"},
		{Provider: "devin"}, {Provider: "unknown"}, {},
	} {
		kind, _, known := store.ClassifyProtocol(d)
		var expected any
		if known {
			expected = "subset"
			if int(kind) == 1 {
				expected = "independent"
			}
		}
		cases = append(cases, map[string]any{"point": d, "expected": expected})
	}
	dir := t.TempDir()
	htmlPath, casesPath := filepath.Join(dir, "dashboard.html"), filepath.Join(dir, "cases.json")
	if err := os.WriteFile(htmlPath, []byte(dashboardHTML), 0600); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(casesPath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(node, filepath.Join("..", "..", "test", "dashboard_review_regressions.mjs"), htmlPath, casesPath)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("dashboard review regression: %v\n%s", err, output)
	}
}

func TestExportMatchesIndependentTableFiltersAndPriceSources(t *testing.T) {
	cfg := testConfig(t)
	s, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := &pluginRuntime{store: s, config: cfg}
	defer r.shutdown()
	if _, err := s.SavePriceBook(map[string]store.ModelPrice{"zz-known": {Input: 1, Output: 2, Source: store.PriceSourceManual}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyModelPriceSync(map[string]store.ModelPrice{"aa-parent": {Input: 1, Output: 2, Source: store.PriceSourceModelsDev}}, store.DefaultPriceSyncSettings(), store.PriceSyncMetadata{}, 1, s.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	one := uint64(100)
	for _, name := range []string{"aa-parent", "zz-known"} {
		u := store.Usage{Dimensions: store.Dimensions{Provider: "anthropic", Model: name, Source: name}, RequestedAt: time.Now().UTC().Add(-time.Minute), Counters: store.Counters{Requests: 1, InputTokens: 100, OutputTokens: 100, TotalTokens: 200}}
		if name == "aa-parent" {
			u.Extended = &store.UsageExtended{Iterations: []store.UsageIterationRecord{{Model: "missing-leg", InputTokens: &one, OutputTokens: &one}}}
		}
		if err := s.Record(u); err != nil {
			t.Fatal(err)
		}
	}
	query := url.Values{"range": {"retention"}, "sort": {"price_source"}, "direction": {"asc"}, "group_by": {"model"}}
	page, err := r.groupsStatsResponse(pluginapi.ManagementRequest{Query: query})
	if err != nil || page.StatusCode != 200 {
		t.Fatalf("page: %+v %v", page, err)
	}
	var groups struct {
		Items []store.GroupStats `json:"items"`
	}
	if err := json.Unmarshal(page.Body, &groups); err != nil {
		t.Fatal(err)
	}
	decode := func() store.ExportSnapshot {
		t.Helper()
		response, err := r.exportResponse(pluginapi.ManagementRequest{Query: query})
		if err != nil || response.StatusCode != 200 {
			t.Fatalf("export: %+v %v", response, err)
		}
		var snapshot store.ExportSnapshot
		if err := json.Unmarshal(response.Body, &snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	exported := decode()
	if len(groups.Items) != 2 || len(exported.Groups) != 2 || groups.Items[0].Model != "aa-parent" || !reflect.DeepEqual(groups.Items[0].PriceSources, exported.Groups[0].PriceSources) || groups.Items[0].Model != exported.Groups[0].Model {
		t.Fatalf("page/export provenance differs: %+v %+v", groups.Items, exported.Groups)
	}
	var requestUSD, groupUSD float64
	for _, item := range exported.Requests {
		requestUSD += item.EstimatedCost.TotalUSD
	}
	for _, item := range exported.Groups {
		groupUSD += item.EstimatedCost.TotalUSD
	}
	if requestUSD != groupUSD || requestUSD == 0 {
		t.Fatalf("same-filter export costs disagree: requests=%v groups=%v", requestUSD, groupUSD)
	}
	query.Set("model", "zz-known")
	query.Add("exclude_model", "aa-parent")
	query.Set("request_model", "aa-parent")
	query.Set("source", "zz-known")
	query.Set("request_source", "aa-parent")
	exported = decode()
	if len(exported.Groups) != 1 || exported.Groups[0].Model != "zz-known" || len(exported.Requests) != 1 || exported.Requests[0].Model != "aa-parent" {
		t.Fatalf("table filters leaked: %+v", exported)
	}
	query.Set("request_result", "failed")
	if filtered := decode(); len(filtered.Requests) != 0 || len(filtered.Groups) != 1 {
		t.Fatalf("result filter leaked: %+v", filtered)
	}
	query.Set("request_result", "invalid")
	response, err := r.exportResponse(pluginapi.ManagementRequest{Query: query})
	if err != nil || response.StatusCode != 400 {
		t.Fatalf("invalid result: %+v %v", response, err)
	}
	query.Set("request_result", "success")
	query.Set("scope_model", "zz-known")
	if filtered := decode(); len(filtered.Requests) != 0 || len(filtered.Groups) != 1 {
		t.Fatalf("common model filter was overridden: %+v", filtered)
	}
	query.Del("scope_model")
	query.Set("request_model", " aa-parent ")
	if filtered := decode(); len(filtered.Requests) != 0 {
		t.Fatalf("request model normalization differs from request endpoint: %+v", filtered)
	}
	query.Set("request_model", "aa-parent")
	query.Set("exclude_model", " zz-known ")
	if filtered := decode(); len(filtered.Groups) != 0 || len(filtered.Requests) != 1 {
		t.Fatalf("group exclusions differ from group endpoint: %+v", filtered)
	}
}
