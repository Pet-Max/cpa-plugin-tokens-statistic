package plugin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// priceWrite sends one body to PUT /prices with the store's current epoch.
func priceWrite(t *testing.T, runtime *pluginRuntime, st *store.Store, body string) pluginapi.ManagementResponse {
	t.Helper()
	epoch := st.StoreEpoch()
	return managementCall(t, runtime, http.MethodPut, runtime.routes.pricesPath, nil, &epoch, "application/json", []byte(body))
}

func expectConflict(t *testing.T, name, code string, response pluginapi.ManagementResponse) {
	t.Helper()
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("%s: status = %d, want 409; body=%s", name, response.StatusCode, response.Body)
	}
	expectManagementError(t, response, http.StatusConflict, code)
}

// A page saves one price, one deletion, or the matching settings, checked
// against the version of exactly that entry: pages editing different models
// never conflict, pages editing the same one do.
func TestSingleEntryPriceOperations(t *testing.T) {
	config := testConfig(t)
	runtime, st := epochTestRuntime(t, config)

	book := currentPriceBook(t, runtime)
	if len(book.EntryVersions) != 0 || book.SettingsVersion == "" || book.EntryLimit != store.MaxModelPriceEntries || book.OverEntryLimit {
		t.Fatalf("empty book: %+v", book)
	}

	// Both pages saw the book without any entry.
	expectManagementStatus(t, "page A adds a", priceWrite(t, runtime, st, `{"op":"set","model":"a","price":{"input":1,"output":2},"expected_entry_version":""}`), http.StatusOK)
	expectManagementStatus(t, "page B adds b", priceWrite(t, runtime, st, `{"op":"set","model":"b","price":{"input":3,"output":4},"expected_entry_version":""}`), http.StatusOK)
	book = currentPriceBook(t, runtime)
	versionA, versionB := book.EntryVersions["a"], book.EntryVersions["b"]
	if versionA == "" || versionB == "" || versionA == versionB {
		t.Fatalf("entry versions: %+v", book.EntryVersions)
	}
	if a, b := book.Prices["a"], book.Prices["b"]; a.Input != 1 || a.Source != store.PriceSourceManual || b.Input != 3 {
		t.Fatalf("stored entries: a=%+v b=%+v", a, b)
	}

	// The page that still sees no entry for a is refused now that one exists.
	expectConflict(t, "second add of a", "price_entry_conflict", priceWrite(t, runtime, st, `{"op":"set","model":"a","price":{"input":9,"output":9},"expected_entry_version":""}`))
	expectManagementStatus(t, "edit a", priceWrite(t, runtime, st, `{"op":"set","model":"a","price":{"input":7,"output":8},"expected_entry_version":"`+versionA+`"}`), http.StatusOK)
	book = currentPriceBook(t, runtime)
	editedA := book.EntryVersions["a"]
	if editedA == versionA || book.EntryVersions["b"] != versionB || book.Prices["a"].Input != 7 {
		t.Fatalf("after editing a: %+v", book.EntryVersions)
	}
	// A second page holding the version from before the edit is refused, for
	// saving and for deleting alike.
	expectConflict(t, "edit a from a stale page", "price_entry_conflict", priceWrite(t, runtime, st, `{"op":"set","model":"a","price":{"input":5,"output":5},"expected_entry_version":"`+versionA+`"}`))
	expectConflict(t, "delete a from a stale page", "price_entry_conflict", priceWrite(t, runtime, st, `{"op":"delete","model":"a","expected_entry_version":"`+versionA+`"}`))
	if book = currentPriceBook(t, runtime); book.Prices["a"].Input != 7 {
		t.Fatalf("a was changed by a refused write: %+v", book.Prices["a"])
	}
	// Deleting with the current version removes only that entry.
	expectManagementStatus(t, "delete a", priceWrite(t, runtime, st, `{"op":"delete","model":"a","expected_entry_version":"`+editedA+`"}`), http.StatusOK)
	book = currentPriceBook(t, runtime)
	if _, exists := book.Prices["a"]; exists || book.EntryVersions["b"] != versionB || book.Prices["b"].Input != 3 {
		t.Fatalf("after deleting a: prices=%+v versions=%+v", book.Prices, book.EntryVersions)
	}
	// Deleting a model that has no entry is a no-op, not an error.
	revision := book.Revision
	expectManagementStatus(t, "delete an absent model", priceWrite(t, runtime, st, `{"op":"delete","model":"never-existed","expected_entry_version":""}`), http.StatusOK)
	if book = currentPriceBook(t, runtime); book.Revision != revision || len(book.Prices) != 1 {
		t.Fatalf("deleting an absent model changed the book: revision=%d prices=%+v", book.Revision, book.Prices)
	}

	// Settings have their own version: saving prices leaves it alone, saving
	// them leaves the entry versions alone.
	settingsVersion := book.SettingsVersion
	expectManagementStatus(t, "save settings", priceWrite(t, runtime, st, `{"op":"settings","sync_settings":{"provider_priority":["anthropic","openai","google"]},"expected_settings_version":"`+settingsVersion+`"}`), http.StatusOK)
	book = currentPriceBook(t, runtime)
	if book.SettingsVersion == settingsVersion || len(book.SyncSettings.ProviderPriority) != 3 || book.SyncSettings.ProviderPriority[0] != "anthropic" || book.EntryVersions["b"] != versionB || book.Revision != revision+1 {
		t.Fatalf("after saving settings: settings=%+v version=%q entries=%+v revision=%d", book.SyncSettings, book.SettingsVersion, book.EntryVersions, book.Revision)
	}
	expectConflict(t, "save settings from a stale page", "sync_settings_conflict", priceWrite(t, runtime, st, `{"op":"settings","sync_settings":{},"expected_settings_version":"`+settingsVersion+`"}`))
	// Saving b with its unchanged numbers keeps its version: the version
	// follows the content, not the time of saving.
	expectManagementStatus(t, "save b unchanged after the settings change", priceWrite(t, runtime, st, `{"op":"set","model":"b","price":{"input":3,"output":4},"expected_entry_version":"`+versionB+`"}`), http.StatusOK)
	book = currentPriceBook(t, runtime)
	if book.EntryVersions["b"] != versionB {
		t.Fatalf("saving unchanged numbers moved the version: %q -> %q", versionB, book.EntryVersions["b"])
	}

	for name, body := range map[string]string{
		"set without the expected version":      `{"op":"set","model":"c","price":{"input":1,"output":2}}`,
		"set together with a whole book":        `{"op":"set","model":"c","price":{"input":1,"output":2},"expected_entry_version":"","prices":{}}`,
		"set together with a revision":          `{"op":"set","model":"c","price":{"input":1,"output":2},"expected_entry_version":"","expected_revision":5}`,
		"delete together with a price":          `{"op":"delete","model":"c","expected_entry_version":"","price":{"input":1,"output":2}}`,
		"settings without the expected version": `{"op":"settings","sync_settings":{}}`,
		"unknown operation":                     `{"op":"replace","model":"c","price":{"input":1,"output":2}}`,
		"entry fields without an operation":     `{"model":"c","price":{"input":1,"output":2},"prices":{}}`,
		"set with a negative price":             `{"op":"set","model":"c","price":{"input":-1,"output":2},"expected_entry_version":""}`,
		"set with an unknown price field":       `{"op":"set","model":"c","price":{"input":1,"output":2,"surcharge":1},"expected_entry_version":""}`,
		"trailing JSON":                         `{"op":"set","model":"c","price":{"input":1,"output":2},"expected_entry_version":""}{}`,
	} {
		expectManagementStatus(t, name, priceWrite(t, runtime, st, body), http.StatusBadRequest)
	}
	if book = currentPriceBook(t, runtime); book.Prices["c"].Input != 0 {
		t.Fatalf("a refused shape stored a price: %+v", book.Prices)
	}

	// The whole-book shape keeps its revision check next to the single-entry
	// operations.
	expectConflict(t, "whole book without the revision", "price_revision_conflict", priceWrite(t, runtime, st, `{"prices":{"b":{"input":3,"output":4}}}`))
	expectManagementStatus(t, "whole book with the revision", priceWrite(t, runtime, st, `{"prices":{"b":{"input":3,"output":4},"whole":{"input":1,"output":1}},"expected_revision":`+strconv.FormatUint(book.Revision, 10)+`}`), http.StatusOK)

	// The content part of every version survives a reopen. The revision of the
	// entry's last change lived only in the previous process and starts over
	// at 0, which no page can be misled by: the reopen is a new database
	// instance, so the epoch every page of the old one holds is retired.
	before := currentPriceBook(t, runtime)
	oldEpoch := st.StoreEpoch()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	after, err := reopened.QueryPriceBook()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.Prices, before.Prices) || after.Revision != before.Revision || !reflect.DeepEqual(entryContents(after.EntryVersions), entryContents(before.EntryVersions)) || after.SettingsVersion != before.SettingsVersion {
		t.Fatalf("reopened book differs: before=%+v after=%+v", before, after)
	}
	for model, version := range after.EntryVersions {
		if !strings.HasSuffix(version, ":0") || version == before.EntryVersions[model] {
			t.Fatalf("after the reopen %s has version %q (before: %q); the change history must start over with the new instance", model, version, before.EntryVersions[model])
		}
	}
	if reopened.StoreEpoch() == oldEpoch {
		t.Fatalf("reopen kept the epoch %q", oldEpoch)
	}
}

// entryContents strips the change revision from every entry version and keeps
// the part that hashes the entry's content.
func entryContents(versions map[string]string) map[string]string {
	contents := make(map[string]string, len(versions))
	for model, version := range versions {
		contents[model] = version[:strings.LastIndex(version, ":")]
	}
	return contents
}

// Saving a reference price with unchanged numbers keeps it a reference price,
// exactly like a whole-book save does.
func TestSingleEntrySaveKeepsUnchangedReferencePrice(t *testing.T) {
	runtime, st := epochTestRuntime(t, testConfig(t))
	priceCatalogServer(t, runtime, testPriceCatalog)
	epoch := st.StoreEpoch()
	expectManagementStatus(t, "batch sync", managementCall(t, runtime, http.MethodPost, runtime.routes.priceSyncPath, nil, &epoch, "application/json", []byte(`{"source":"models.dev","models":["m"]}`)), http.StatusOK)
	book := currentPriceBook(t, runtime)
	reference := book.Prices["m"]
	if reference.Source != store.PriceSourceModelsDev || reference.CatalogProvider != "openai" {
		t.Fatalf("m is not a reference price: %+v", reference)
	}

	expectManagementStatus(t, "save m with unchanged numbers", priceWrite(t, runtime, st, `{"op":"set","model":"m","price":{"input":1,"output":2},"expected_entry_version":"`+book.EntryVersions["m"]+`"}`), http.StatusOK)
	kept := currentPriceBook(t, runtime)
	if !reflect.DeepEqual(kept.Prices["m"], reference) || kept.EntryVersions["m"] != book.EntryVersions["m"] {
		t.Fatalf("unchanged reference price was rewritten: before=%+v after=%+v", reference, kept.Prices["m"])
	}
	expectManagementStatus(t, "save m with other numbers", priceWrite(t, runtime, st, `{"op":"set","model":"m","price":{"input":6,"output":6},"expected_entry_version":"`+book.EntryVersions["m"]+`"}`), http.StatusOK)
	changed := currentPriceBook(t, runtime)
	if manual := changed.Prices["m"]; manual.Source != store.PriceSourceManual || manual.CatalogProvider != "" || manual.CatalogModel != "" || manual.Input != 6 {
		t.Fatalf("edited price still carries reference provenance: %+v", manual)
	}
}

const restoreTestCatalog = `{"openai":{"models":{"m":{"cost":{"input":1,"output":2}},"other":{"cost":{"input":8,"output":9}},"extra":{"cost":{"input":4,"output":5}}}}}`

// restoreReference asks the reference price for model on behalf of a page that
// shows the given book.
func restoreReference(t *testing.T, runtime *pluginRuntime, epoch *string, model string, page store.ModelPricesResponse) pluginapi.ManagementResponse {
	t.Helper()
	body, err := json.Marshal(map[string]any{"op": "restore", "model": model, "expected_entry_version": page.EntryVersions[model], "expected_settings_version": page.SettingsVersion})
	if err != nil {
		t.Fatal(err)
	}
	return managementCall(t, runtime, http.MethodPost, runtime.routes.priceSyncPath, nil, epoch, "application/json", body)
}

// expectReferencePrice checks that price is the catalog's reference price for
// model.
func expectReferencePrice(t *testing.T, name, model string, price store.ModelPrice, input, output float64) {
	t.Helper()
	if price.Input != input || price.Output != output || price.Source != store.PriceSourceModelsDev || price.CatalogProvider != "openai" || price.CatalogModel != model {
		t.Fatalf("%s: %s = %+v, want the openai reference price %v/%v", name, model, price, input, output)
	}
}

// Restoring the reference price of one model is a single commit: it replaces
// the stored price only when the catalog has the model, and leaves every other
// entry, the synchronization record, and a page that shows the same model
// exactly as protected as a save does.
func TestReferencePriceRestoreIsSingleCommit(t *testing.T) {
	runtime, st := epochTestRuntime(t, testConfig(t))
	catalog := priceCatalogServer(t, runtime, restoreTestCatalog)
	epoch := st.StoreEpoch()
	expectManagementStatus(t, "batch sync", managementCall(t, runtime, http.MethodPost, runtime.routes.priceSyncPath, nil, &epoch, "application/json", []byte(`{"source":"models.dev","models":["m","other"]}`)), http.StatusOK)
	book := currentPriceBook(t, runtime)
	expectManagementStatus(t, "manual edit of m", priceWrite(t, runtime, st, `{"op":"set","model":"m","price":{"input":9,"output":9},"expected_entry_version":"`+book.EntryVersions["m"]+`"}`), http.StatusOK)
	page := currentPriceBook(t, runtime)
	if page.Prices["m"].Source != store.PriceSourceManual || page.Prices["m"].Input != 9 {
		t.Fatalf("m is not a manual price: %+v", page.Prices["m"])
	}

	// The catalog has the model: the stored price becomes the reference price.
	expectManagementStatus(t, "restore m", restoreReference(t, runtime, &epoch, "m", page), http.StatusOK)
	after := currentPriceBook(t, runtime)
	if m := after.Prices["m"]; m.Input != 1 || m.Output != 2 || m.Source != store.PriceSourceModelsDev || m.CatalogProvider != "openai" || m.CatalogModel != "m" {
		t.Fatalf("m after the restore: %+v", m)
	}
	if !reflect.DeepEqual(after.Prices["other"], page.Prices["other"]) || after.EntryVersions["other"] != page.EntryVersions["other"] || len(after.Prices) != len(page.Prices) {
		t.Fatalf("the restore touched other entries: before=%+v after=%+v", page.Prices, after.Prices)
	}
	if !reflect.DeepEqual(after.LastSync, page.LastSync) || !reflect.DeepEqual(after.SyncSettings, page.SyncSettings) || after.SettingsVersion != page.SettingsVersion {
		t.Fatalf("the restore changed the synchronization record or settings: before=%+v after=%+v", page, after)
	}
	if after.Revision != page.Revision+1 {
		t.Fatalf("restore made revision %d -> %d", page.Revision, after.Revision)
	}
	// The page's version of m is stale now: a second restore from it is
	// refused, while a page that shows the current book can repeat it.
	expectConflict(t, "restore m again from the stale page", "price_entry_conflict", restoreReference(t, runtime, &epoch, "m", page))
	fresh := currentPriceBook(t, runtime)
	expectManagementStatus(t, "restore m from a fresh page", restoreReference(t, runtime, &epoch, "m", fresh), http.StatusOK)
	// Repeating only refreshes the timestamp of the entry; its version, which
	// follows the content, stays the same.
	if repeated := currentPriceBook(t, runtime); repeated.EntryVersions["m"] != after.EntryVersions["m"] || !reflect.DeepEqual(repeated.EntryVersions, after.EntryVersions) || repeated.Revision != after.Revision+1 {
		t.Fatalf("repeating the restore changed the book: versions=%+v revision=%d (was %d)", repeated.EntryVersions, repeated.Revision, after.Revision)
	}

	// A model the catalog does not know keeps its stored price.
	book = currentPriceBook(t, runtime)
	expectManagementStatus(t, "manual price for a model outside the catalog", priceWrite(t, runtime, st, `{"op":"set","model":"unknown","price":{"input":7,"output":7},"expected_entry_version":""}`), http.StatusOK)
	unknown := currentPriceBook(t, runtime)
	expectManagementError(t, restoreReference(t, runtime, &epoch, "unknown", unknown), http.StatusUnprocessableEntity, "reference_price_unmatched")
	if kept := currentPriceBook(t, runtime); !reflect.DeepEqual(kept.Prices["unknown"], unknown.Prices["unknown"]) || kept.Revision != unknown.Revision {
		t.Fatalf("an unmatched restore changed the book: before=%+v after=%+v", unknown, kept)
	}

	// A failed catalog fetch leaves the stored price untouched.
	book = currentPriceBook(t, runtime)
	failing := httptest.NewServer(http.NotFoundHandler())
	failingURL, failingClient := failing.URL, failing.Client()
	failing.Close()
	runtime.modelsDevFetcher = &modelsDevFetcher{client: failingClient, url: failingURL}
	expectManagementError(t, restoreReference(t, runtime, &epoch, "m", book), http.StatusBadGateway, "")
	if kept := currentPriceBook(t, runtime); !reflect.DeepEqual(kept.Prices, book.Prices) || kept.Revision != book.Revision {
		t.Fatalf("a failed fetch changed the book: before=%+v after=%+v", book, kept)
	}
	runtime.modelsDevFetcher = &modelsDevFetcher{client: catalog.Client(), url: catalog.URL}

	// Two pages show the same price of m. Once the first restore landed, the
	// second page's restore is refused and the first result stays.
	book = currentPriceBook(t, runtime)
	expectManagementStatus(t, "manual edit of m again", priceWrite(t, runtime, st, `{"op":"set","model":"m","price":{"input":9,"output":9},"expected_entry_version":"`+book.EntryVersions["m"]+`"}`), http.StatusOK)
	pageA := currentPriceBook(t, runtime)
	pageB := pageA
	expectManagementStatus(t, "restore m from page A", restoreReference(t, runtime, &epoch, "m", pageA), http.StatusOK)
	expectConflict(t, "restore m from page B", "price_entry_conflict", restoreReference(t, runtime, &epoch, "m", pageB))
	expectReferencePrice(t, "m after page B was refused", "m", currentPriceBook(t, runtime).Prices["m"], 1, 2)

	// A change to another model between loading and restoring does not block.
	book = currentPriceBook(t, runtime)
	expectManagementStatus(t, "manual edit of m a third time", priceWrite(t, runtime, st, `{"op":"set","model":"m","price":{"input":9,"output":9},"expected_entry_version":"`+book.EntryVersions["m"]+`"}`), http.StatusOK)
	page = currentPriceBook(t, runtime)
	expectManagementStatus(t, "edit other meanwhile", priceWrite(t, runtime, st, `{"op":"set","model":"other","price":{"input":6,"output":6},"expected_entry_version":"`+page.EntryVersions["other"]+`"}`), http.StatusOK)
	expectManagementStatus(t, "restore m although other changed", restoreReference(t, runtime, &epoch, "m", page), http.StatusOK)

	// A change to the matching settings does block: the reference price was
	// looked up under the settings the page shows.
	book = currentPriceBook(t, runtime)
	expectManagementStatus(t, "manual edit of m a fourth time", priceWrite(t, runtime, st, `{"op":"set","model":"m","price":{"input":9,"output":9},"expected_entry_version":"`+book.EntryVersions["m"]+`"}`), http.StatusOK)
	page = currentPriceBook(t, runtime)
	expectManagementStatus(t, "settings changed meanwhile", priceWrite(t, runtime, st, `{"op":"settings","sync_settings":{"provider_priority":["google","openai","anthropic"]},"expected_settings_version":"`+page.SettingsVersion+`"}`), http.StatusOK)
	expectConflict(t, "restore m after the settings changed", "sync_settings_conflict", restoreReference(t, runtime, &epoch, "m", page))

	// A page from before a restore of the database is refused.
	staleEpoch := epoch + "-before"
	expectConflict(t, "restore m from a replaced database", "store_epoch_mismatch", restoreReference(t, runtime, &staleEpoch, "m", currentPriceBook(t, runtime)))

	// A model without a stored entry gets the reference price added.
	page = currentPriceBook(t, runtime)
	if _, exists := page.Prices["extra"]; exists {
		t.Fatalf("extra is already stored: %+v", page.Prices)
	}
	expectManagementStatus(t, "restore a model without an entry", restoreReference(t, runtime, &epoch, "extra", page), http.StatusOK)
	expectReferencePrice(t, "extra after the restore", "extra", currentPriceBook(t, runtime).Prices["extra"], 4, 5)

	// The restore has to state what it saw.
	expectManagementStatus(t, "restore without the entry version", managementCall(t, runtime, http.MethodPost, runtime.routes.priceSyncPath, nil, &epoch, "application/json", []byte(`{"op":"restore","model":"m","expected_settings_version":"any"}`)), http.StatusBadRequest)
	expectManagementStatus(t, "restore with models", managementCall(t, runtime, http.MethodPost, runtime.routes.priceSyncPath, nil, &epoch, "application/json", []byte(`{"op":"restore","model":"m","models":["m"],"expected_entry_version":"","expected_settings_version":"any"}`)), http.StatusBadRequest)
}

// The single-entry restore neither waits for a running batch synchronization
// nor keeps one from starting afterwards.
func TestReferencePriceRestoreIndependentOfBatchSync(t *testing.T) {
	runtime, st := epochTestRuntime(t, testConfig(t))
	// Only the first catalog request (the batch's) is held; the restore's own
	// request is answered at once.
	blocked := make(chan struct{})
	release := make(chan struct{})
	var firstRequest atomic.Bool
	firstRequest.Store(true)
	var releaseOnce sync.Once
	releaseFetch := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseFetch()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if firstRequest.CompareAndSwap(true, false) {
			close(blocked)
			<-release
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(testPriceCatalog))
	}))
	defer server.Close()
	runtime.modelsDevFetcher = &modelsDevFetcher{client: server.Client(), url: server.URL}
	epoch := st.StoreEpoch()

	batchDone := make(chan pluginapi.ManagementResponse, 1)
	go func() {
		raw, _ := json.Marshal(pluginapi.ManagementRequest{
			Method:  http.MethodPost,
			Path:    runtime.routes.priceSyncPath,
			Headers: http.Header{"Content-Type": []string{"application/json"}, StoreEpochHeader: []string{epoch}},
			Body:    []byte(`{"source":"models.dev","models":["m"]}`),
		})
		response, _ := runtime.handleManagement(raw)
		batchDone <- response
	}()
	<-blocked

	// The batch holds the synchronization slot and is stuck in its catalog
	// fetch; the single-entry restore goes through anyway.
	expectConflict(t, "second batch while the first is running", "", managementCall(t, runtime, http.MethodPost, runtime.routes.priceSyncPath, nil, &epoch, "application/json", []byte(`{"source":"models.dev","models":["m"]}`)))
	page := currentPriceBook(t, runtime)
	expectManagementStatus(t, "single-entry restore while a batch is running", restoreReference(t, runtime, &epoch, "m", page), http.StatusOK)
	releaseFetch()
	batch := <-batchDone
	// The restore committed first, so the batch result no longer matches the
	// book it read and is refused by the revision check.
	expectConflict(t, "batch that read the book before the restore", "price_revision_conflict", batch)
	expectReferencePrice(t, "m after both operations", "m", currentPriceBook(t, runtime).Prices["m"], 1, 2)

	// Neither operation left the slot taken.
	page = currentPriceBook(t, runtime)
	expectManagementStatus(t, "single-entry restore afterwards", restoreReference(t, runtime, &epoch, "m", page), http.StatusOK)
	expectManagementStatus(t, "batch sync afterwards", managementCall(t, runtime, http.MethodPost, runtime.routes.priceSyncPath, nil, &epoch, "application/json", []byte(`{"source":"models.dev","models":["m"]}`)), http.StatusOK)
	runtime.priceSyncMu.Lock()
	taken := runtime.priceSyncing
	runtime.priceSyncMu.Unlock()
	if taken {
		t.Fatal("the synchronization slot is still taken")
	}
}

func TestReferencePriceRestorePreflightChecksBeforeCatalogFetch(t *testing.T) {
	runtime, st := epochTestRuntime(t, testConfig(t))
	var catalogHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		catalogHits.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(testPriceCatalog))
	}))
	defer server.Close()
	runtime.modelsDevFetcher = &modelsDevFetcher{client: server.Client(), url: server.URL}
	epoch := st.StoreEpoch()

	expectManagementStatus(t, "seed m", priceWrite(t, runtime, st, `{"op":"set","model":"m","price":{"input":9,"output":9},"expected_entry_version":""}`), http.StatusOK)
	page := currentPriceBook(t, runtime)

	// Stale entry version for an unknown model must return 409 immediately without
	// fetching models.dev or falling through to 422 reference_price_unmatched.
	staleEntry := managementCall(t, runtime, http.MethodPost, runtime.routes.priceSyncPath, nil, &epoch, "application/json", []byte(`{"op":"restore","model":"unknown","expected_entry_version":"stale-ver","expected_settings_version":"`+page.SettingsVersion+`"}`))
	expectConflict(t, "stale entry on unknown model", "price_entry_conflict", staleEntry)
	if hits := catalogHits.Load(); hits != 0 {
		t.Fatalf("stale entry triggered %d catalog fetches, want 0", hits)
	}

	// Whitespace-padded model name normalizes identically to store before preflight.
	staleTrimmed := managementCall(t, runtime, http.MethodPost, runtime.routes.priceSyncPath, nil, &epoch, "application/json", []byte(`{"op":"restore","model":"  m  ","expected_entry_version":"wrong","expected_settings_version":"`+page.SettingsVersion+`"}`))
	expectConflict(t, "stale entry with padded model name", "price_entry_conflict", staleTrimmed)
	if hits := catalogHits.Load(); hits != 0 {
		t.Fatalf("padded stale entry triggered %d catalog fetches, want 0", hits)
	}

	// Stale settings version must return 409 before fetching the catalog.
	expectManagementStatus(t, "update settings", priceWrite(t, runtime, st, `{"op":"settings","sync_settings":{"provider_priority":["anthropic","openai"]},"expected_settings_version":"`+page.SettingsVersion+`"}`), http.StatusOK)
	staleSettings := restoreReference(t, runtime, &epoch, "m", page)
	expectConflict(t, "stale settings preflight", "sync_settings_conflict", staleSettings)
	if hits := catalogHits.Load(); hits != 0 {
		t.Fatalf("stale settings triggered %d catalog fetches, want 0", hits)
	}
}
