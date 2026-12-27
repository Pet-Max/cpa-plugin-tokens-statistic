package plugin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/config"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// epochTestRuntime opens a store and registers the management routes exactly
// as the host does for the plugin id "test".
func epochTestRuntime(t *testing.T, config config.Config) (*pluginRuntime, *store.Store) {
	t.Helper()
	crypto, err := apikey.DeriveCryptoContext(config.APIKeySecret)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenWithCrypto(config, crypto)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pluginRuntime{store: st, config: config, crypto: crypto}
	registration, err := json.Marshal(pluginapi.ManagementRegistrationRequest{ResourceBasePath: "/v0/resource/plugins/test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.registerManagement(registration); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.shutdown() })
	return runtime, st
}

// managementCall sends one request through the entry point the host uses.
// epoch == nil leaves X-Store-Epoch out; any other value is sent as-is.
func managementCall(t *testing.T, runtime *pluginRuntime, method, path string, query url.Values, epoch *string, contentType string, body []byte) pluginapi.ManagementResponse {
	t.Helper()
	headers := http.Header{}
	if contentType != "" {
		headers.Set("Content-Type", contentType)
	}
	if epoch != nil {
		headers.Set(StoreEpochHeader, *epoch)
	}
	if path == runtime.routes.restorePath {
		headers.Set("X-Confirm-Restore", "replace")
	}
	raw, err := json.Marshal(pluginapi.ManagementRequest{Method: method, Path: path, Query: query, Headers: headers, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	response, err := runtime.handleManagement(raw)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return response
}

type managementErrorBody struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

func expectManagementError(t *testing.T, response pluginapi.ManagementResponse, status int, code string) managementErrorBody {
	t.Helper()
	if response.StatusCode != status {
		t.Fatalf("status = %d, want %d; body=%s", response.StatusCode, status, response.Body)
	}
	var payload managementErrorBody
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		t.Fatalf("error body is not JSON: %v; body=%s", err, response.Body)
	}
	if payload.Code != code || payload.Error == "" {
		t.Fatalf("code = %q, want %q; body=%s", payload.Code, code, response.Body)
	}
	return payload
}

func expectManagementStatus(t *testing.T, name string, response pluginapi.ManagementResponse, status int) {
	t.Helper()
	if response.StatusCode != status {
		t.Fatalf("%s: status = %d, want %d; body=%s", name, response.StatusCode, status, response.Body)
	}
}

func currentPriceBook(t *testing.T, runtime *pluginRuntime) store.ModelPricesResponse {
	t.Helper()
	response := managementCall(t, runtime, http.MethodGet, runtime.routes.pricesPath, nil, nil, "", nil)
	expectManagementStatus(t, "GET prices", response, http.StatusOK)
	var book store.ModelPricesResponse
	if err := json.Unmarshal(response.Body, &book); err != nil {
		t.Fatalf("price book is not JSON: %v; body=%s", err, response.Body)
	}
	return book
}

func backupBody(t *testing.T, runtime *pluginRuntime) []byte {
	t.Helper()
	response := managementCall(t, runtime, http.MethodGet, runtime.routes.backupPath, nil, nil, "", nil)
	expectManagementStatus(t, "GET backup", response, http.StatusOK)
	return append([]byte(nil), response.Body...)
}

// priceCatalogServer serves a fixed models.dev catalog and routes the
// runtime's catalog fetches to it.
func priceCatalogServer(t *testing.T, runtime *pluginRuntime, catalog string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(catalog))
	}))
	t.Cleanup(server.Close)
	runtime.modelsDevFetcher = &modelsDevFetcher{client: server.Client(), url: server.URL}
	return server
}

const testPriceCatalog = `{"openai":{"models":{"m":{"cost":{"input":1,"output":2}}}}}`

// Every write is refused unless it names the database instance it read. The
// refusal is uniform: 409 with code store_epoch_mismatch, and nothing changes.
func TestWritesRequireCurrentStoreEpoch(t *testing.T) {
	config := testConfig(t)
	config.APIKeySecret = apikey.DefaultSecret
	runtime, st := epochTestRuntime(t, config)
	const key = "epoch-guard-key"
	if err := st.Record(encryptedUsageForTest(t, runtime.crypto, key, "m", 7)); err != nil {
		t.Fatal(err)
	}
	ref := apikey.Ref(1, apikey.Fingerprint(key, runtime.crypto.IndexKey))
	labelBody, err := json.Marshal(map[string]string{"ref": ref, "label": "Primary client"})
	if err != nil {
		t.Fatal(err)
	}
	backup := backupBody(t, runtime)

	current := st.StoreEpoch()
	stale := "page-opened-before-" + current
	empty := ""
	type write struct {
		name, method, path, contentType string
		body                            []byte
	}
	writes := []write{
		{"preferences", http.MethodPost, runtime.routes.preferencesPath, "application/json", []byte(`{"request_page_size":50,"dimension_page_size":100}`)},
		{"whole price book", http.MethodPut, runtime.routes.pricesPath, "application/json", []byte(`{"prices":{"m":{"input":1,"output":2}}}`)},
		{"single price entry", http.MethodPut, runtime.routes.pricesPath, "application/json", []byte(`{"op":"set","model":"solo","price":{"input":1,"output":2},"expected_entry_version":""}`)},
		{"price settings", http.MethodPut, runtime.routes.pricesPath, "application/json", []byte(`{"op":"settings","sync_settings":{},"expected_settings_version":"any"}`)},
		{"batch price sync", http.MethodPost, runtime.routes.priceSyncPath, "application/json", []byte(`{"source":"models.dev","models":["m"]}`)},
		{"reference price restore", http.MethodPost, runtime.routes.priceSyncPath, "application/json", []byte(`{"op":"restore","model":"m","expected_entry_version":"","expected_settings_version":"any"}`)},
		{"api key label", http.MethodPut, runtime.routes.apiKeyLabelsPath, "application/json", labelBody},
		{"reset", http.MethodPost, runtime.routes.resetPath, "application/json", []byte(`{"confirm":"reset"}`)},
		{"restore", http.MethodPost, runtime.routes.restorePath, "application/octet-stream", backup},
	}
	assertUntouched := func(step string) {
		t.Helper()
		if got := st.StoreEpoch(); got != current {
			t.Fatalf("%s: store epoch moved from %q to %q", step, current, got)
		}
		if book := currentPriceBook(t, runtime); len(book.Prices) != 0 || book.Revision != 0 {
			t.Fatalf("%s: price book changed: %+v", step, book)
		}
		preferences := managementCall(t, runtime, http.MethodGet, runtime.routes.preferencesPath, nil, nil, "", nil)
		expectManagementStatus(t, step+" GET preferences", preferences, http.StatusOK)
		if !strings.Contains(string(preferences.Body), `"request_page_size":100`) {
			t.Fatalf("%s: preferences changed: %s", step, preferences.Body)
		}
		stats, err := st.Query("retention")
		if err != nil {
			t.Fatal(err)
		}
		if stats.Summary.TotalTokens != 7 {
			t.Fatalf("%s: statistics changed: %+v", step, stats.Summary)
		}
		labels, err := st.APIKeyLabels()
		if err != nil || len(labels) != 0 {
			t.Fatalf("%s: labels changed: %v %v", step, labels, err)
		}
	}
	for _, item := range writes {
		for name, epoch := range map[string]*string{"missing": nil, "empty": &empty, "stale": &stale} {
			response := managementCall(t, runtime, item.method, item.path, nil, epoch, item.contentType, item.body)
			expectManagementError(t, response, http.StatusConflict, "store_epoch_mismatch")
			assertUntouched(item.name + " with " + name + " epoch")
		}
	}

	// The same writes succeed once they name the instance they read.
	priceCatalogServer(t, runtime, testPriceCatalog)
	epoch := current
	// send performs one write with the current epoch. Reset and restore answer
	// with the instance they created (rotates), every other write with the
	// instance it was sent.
	send := func(item write, body []byte, rotates bool) pluginapi.ManagementResponse {
		t.Helper()
		response := managementCall(t, runtime, item.method, item.path, nil, &epoch, item.contentType, body)
		expectManagementStatus(t, item.name, response, http.StatusOK)
		want := epoch
		if rotates {
			want = st.StoreEpoch()
		}
		if got := response.Headers.Get(StoreEpochHeader); got != want {
			t.Fatalf("%s: response epoch = %q, want %q", item.name, got, want)
		}
		return response
	}
	send(writes[0], writes[0].body, false)
	send(writes[1], writes[1].body, false)
	book := currentPriceBook(t, runtime)
	if book.Prices["m"].Input != 1 || len(book.EntryVersions) != 1 || book.EntryVersions["m"] == "" {
		t.Fatalf("book after the whole-book save: %+v", book)
	}
	send(writes[2], writes[2].body, false)
	book = currentPriceBook(t, runtime)
	if _, ok := book.Prices["solo"]; !ok || len(book.EntryVersions) != 2 {
		t.Fatalf("book after the single-entry save: %+v", book)
	}
	settingsBody, _ := json.Marshal(map[string]any{"op": "settings", "sync_settings": store.PriceSyncSettings{}, "expected_settings_version": book.SettingsVersion})
	send(writes[3], settingsBody, false)
	send(writes[4], writes[4].body, false)
	book = currentPriceBook(t, runtime)
	restoreBody, _ := json.Marshal(map[string]any{"op": "restore", "model": "m", "expected_entry_version": book.EntryVersions["m"], "expected_settings_version": book.SettingsVersion})
	send(writes[5], restoreBody, false)
	book = currentPriceBook(t, runtime)
	if price := book.Prices["m"]; price.Input != 1 || price.Output != 2 || price.Source != store.PriceSourceModelsDev {
		t.Fatalf("model m after the reference restore: %+v", price)
	}
	send(writes[6], writes[6].body, false)
	labels, err := st.APIKeyLabels()
	if err != nil || labels[ref] != "Primary client" {
		t.Fatalf("labels after the save: %v %v", labels, err)
	}

	// Reset and restore hand out a new instance and name it in the response.
	send(writes[7], writes[7].body, true)
	afterReset := st.StoreEpoch()
	if afterReset == current || st.StoreEpoch() != afterReset {
		t.Fatalf("reset kept the epoch: %q", afterReset)
	}
	stats, err := st.Query("retention")
	if err != nil || stats.Summary.TotalTokens != 0 {
		t.Fatalf("statistics after reset: %+v %v", stats.Summary, err)
	}
	epoch = afterReset
	send(writes[8], writes[8].body, true)
	afterRestore := st.StoreEpoch()
	if afterRestore == afterReset || st.StoreEpoch() != afterRestore {
		t.Fatalf("restore kept the epoch: %q", afterRestore)
	}
	stats, err = st.Query("retention")
	if err != nil || stats.Summary.TotalTokens != 7 {
		t.Fatalf("statistics after restore: %+v %v", stats.Summary, err)
	}

	// A page that went through either operation is stale for every write.
	for _, item := range writes {
		response := managementCall(t, runtime, item.method, item.path, nil, &afterReset, item.contentType, item.body)
		expectManagementError(t, response, http.StatusConflict, "store_epoch_mismatch")
	}
	epoch = afterRestore
	send(writes[0], writes[0].body, false)
}

// Every read names the database instance its data came from, before and after
// the instance was replaced.
func TestReadResponsesNameTheirStoreEpoch(t *testing.T) {
	config := testConfig(t)
	config.APIKeySecret = apikey.DefaultSecret
	runtime, st := epochTestRuntime(t, config)
	if err := st.Record(encryptedUsageForTest(t, runtime.crypto, "read-epoch-key", "m", 3)); err != nil {
		t.Fatal(err)
	}
	day := url.Values{"range": {"24h"}}
	reads := []struct {
		name  string
		path  string
		query url.Values
	}{
		{"stats", runtime.routes.statsPath, day},
		{"initial stats", runtime.routes.statsInitialPath, day},
		{"trends", runtime.routes.statsTrendPath, day},
		{"groups", runtime.routes.statsGroupsPath, day},
		{"health", runtime.routes.statsHealthPath, nil},
		{"requests", runtime.routes.requestsPath, url.Values{"range": {"24h"}, "offset": {"0"}, "limit": {"20"}}},
		{"export", runtime.routes.exportPath, day},
		{"costs", runtime.routes.costsPath, day},
		{"prices", runtime.routes.pricesPath, nil},
		{"preferences", runtime.routes.preferencesPath, nil},
		{"api key info", runtime.routes.apiKeyInfoPath, nil},
		{"backup", runtime.routes.backupPath, nil},
	}
	assertEpoch := func(step string) {
		t.Helper()
		epoch := st.StoreEpoch()
		if epoch == "" {
			t.Fatalf("%s: store has no epoch", step)
		}
		for _, read := range reads {
			response := managementCall(t, runtime, http.MethodGet, read.path, read.query, nil, "", nil)
			expectManagementStatus(t, step+" GET "+read.name, response, http.StatusOK)
			if got := response.Headers.Get(StoreEpochHeader); got != epoch {
				t.Fatalf("%s: GET %s names epoch %q, want %q", step, read.name, got, epoch)
			}
		}
		if book := currentPriceBook(t, runtime); book.StoreEpoch != epoch {
			t.Fatalf("%s: price book names epoch %q, want %q", step, book.StoreEpoch, epoch)
		}
	}
	assertEpoch("before")
	backup := backupBody(t, runtime)

	before := st.StoreEpoch()
	restore := managementCall(t, runtime, http.MethodPost, runtime.routes.restorePath, nil, &before, "application/octet-stream", backup)
	expectManagementStatus(t, "restore", restore, http.StatusOK)
	if after := st.StoreEpoch(); after == before || restore.Headers.Get(StoreEpochHeader) != after || !strings.Contains(string(restore.Body), `"store_epoch":"`+after+`"`) {
		t.Fatalf("restore response names %q, body=%s, store is %q (was %q)", restore.Headers.Get(StoreEpochHeader), restore.Body, after, before)
	}
	assertEpoch("after restore")

	before = st.StoreEpoch()
	reset := managementCall(t, runtime, http.MethodPost, runtime.routes.resetPath, nil, &before, "application/json", []byte(`{"confirm":"reset"}`))
	expectManagementStatus(t, "reset", reset, http.StatusOK)
	if after := st.StoreEpoch(); after == before || reset.Headers.Get(StoreEpochHeader) != after || !strings.Contains(string(reset.Body), `"store_epoch":"`+after+`"`) {
		t.Fatalf("reset response names %q, body=%s, store is %q (was %q)", reset.Headers.Get(StoreEpochHeader), reset.Body, after, before)
	}
	assertEpoch("after reset")
}

// A restore that does not succeed leaves the live database, and with it the
// epoch, untouched: pages keep working instead of being locked out.
func TestFailedRestoreKeepsStoreEpoch(t *testing.T) {
	runtime, st := epochTestRuntime(t, testConfig(t))
	before := st.StoreEpoch()
	epoch := before
	broken := managementCall(t, runtime, http.MethodPost, runtime.routes.restorePath, nil, &epoch, "application/octet-stream", []byte("not-a-database"))
	expectManagementStatus(t, "restore of a non-database body", broken, http.StatusBadRequest)
	if after := st.StoreEpoch(); after != before {
		t.Fatalf("failed restore moved the epoch from %q to %q", before, after)
	}
	response := managementCall(t, runtime, http.MethodPut, runtime.routes.pricesPath, nil, &epoch, "application/json", []byte(`{"op":"set","model":"m","price":{"input":1,"output":2},"expected_entry_version":""}`))
	expectManagementStatus(t, "single-entry save with the unchanged epoch", response, http.StatusOK)
}

// A batch synchronization reads the book, fetches the catalog, and commits
// under the revision it read. A restore that happens while the fetch is in
// flight can bring back a database with the very same revision, so the
// revision alone would let the stale result land in the restored database.
// The instance check has to stop it.
func TestBatchSyncStartedBeforeRestoreIsRejectedAfterwards(t *testing.T) {
	runtime, st := epochTestRuntime(t, testConfig(t))
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	releaseFetch := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseFetch()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		startOnce.Do(func() { close(started) })
		<-release
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(testPriceCatalog))
	}))
	defer server.Close()
	runtime.modelsDevFetcher = &modelsDevFetcher{client: server.Client(), url: server.URL}

	epoch := st.StoreEpoch()
	seeded := managementCall(t, runtime, http.MethodPut, runtime.routes.pricesPath, nil, &epoch, "application/json", []byte(`{"prices":{"kept":{"input":5,"output":5}}}`))
	expectManagementStatus(t, "seed price book", seeded, http.StatusOK)
	backup := backupBody(t, runtime)
	if before := currentPriceBook(t, runtime); before.Revision != 1 {
		t.Fatalf("seeded revision = %d, want 1", before.Revision)
	}

	syncBody := []byte(`{"source":"models.dev","models":["m"]}`)
	type outcome struct {
		response pluginapi.ManagementResponse
		err      error
	}
	done := make(chan outcome, 1)
	go func() {
		response, err := runtime.syncPricesResponse(pluginapi.ManagementRequest{
			Method:  http.MethodPost,
			Path:    runtime.routes.priceSyncPath,
			Headers: http.Header{"Content-Type": []string{"application/json"}, StoreEpochHeader: []string{epoch}},
			Body:    syncBody,
		})
		done <- outcome{response: response, err: err}
	}()
	<-started

	restore := managementCall(t, runtime, http.MethodPost, runtime.routes.restorePath, nil, &epoch, "application/octet-stream", backup)
	expectManagementStatus(t, "restore while the catalog fetch is in flight", restore, http.StatusOK)
	restoredEpoch := st.StoreEpoch()
	releaseFetch()

	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	expectManagementError(t, result.response, http.StatusConflict, "store_epoch_mismatch")
	book := currentPriceBook(t, runtime)
	if _, ok := book.Prices["m"]; ok || book.Prices["kept"].Input != 5 || book.Revision != 1 {
		t.Fatalf("the stale synchronization landed in the restored database: %+v", book)
	}

	// The same synchronization is accepted once it reads the restored instance.
	again := managementCall(t, runtime, http.MethodPost, runtime.routes.priceSyncPath, nil, &restoredEpoch, "application/json", syncBody)
	expectManagementStatus(t, "synchronization on the restored instance", again, http.StatusOK)
	book = currentPriceBook(t, runtime)
	if price, ok := book.Prices["m"]; !ok || price.Input != 1 || price.Output != 2 {
		t.Fatalf("model m was not synchronized on the restored instance: %+v", book.Prices)
	}
}
