package plugin

import (
	"net/http"
	"testing"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
)

// A model name made of blanks only names no model. Saving, deleting, or
// restoring a price for it is a bad request on every path, before anything is
// looked up or written; blanks around a real name are not part of it.
func TestBlankModelNameIsRejected(t *testing.T) {
	runtime, st := epochTestRuntime(t, testConfig(t))
	epoch := st.StoreEpoch()
	priceCatalogServer(t, runtime, restoreTestCatalog)
	page := currentPriceBook(t, runtime)
	for name, body := range map[string]string{
		"set for blanks":        `{"op":"set","model":"   ","price":{"input":1,"output":2},"expected_entry_version":""}`,
		"set for tabs":          `{"op":"set","model":"\t ","price":{"input":1,"output":2},"expected_entry_version":""}`,
		"delete for blanks":     `{"op":"delete","model":"   ","expected_entry_version":""}`,
		"restore for blanks":    `{"op":"restore","model":"  ","expected_entry_version":"","expected_settings_version":"` + page.SettingsVersion + `"}`,
		"restore for tabs only": `{"op":"restore","model":"\t","expected_entry_version":"","expected_settings_version":"` + page.SettingsVersion + `"}`,
	} {
		path, method := runtime.routes.pricesPath, http.MethodPut
		if len(name) > 8 && name[:7] == "restore" {
			path, method = runtime.routes.priceSyncPath, http.MethodPost
		}
		expectManagementStatus(t, name, managementCall(t, runtime, method, path, nil, &epoch, "application/json", []byte(body)), http.StatusBadRequest)
	}
	if book := currentPriceBook(t, runtime); len(book.Prices) != 0 || book.Revision != 0 {
		t.Fatalf("a blank model name changed the book: %+v", book)
	}

	// The store refuses the same names whichever caller reaches it.
	for name, price := range map[string]*store.ModelPrice{"delete": nil, "set": {Input: 1, Output: 2}} {
		if _, err := st.SetModelPrice(" \t", price, "", st.StoreEpoch()); errs.HTTPStatus(err) != http.StatusBadRequest {
			t.Fatalf("store %s for a blank model name: %v", name, err)
		}
	}
	if _, err := st.RestoreModelReferencePrice(" ", store.ModelPrice{Input: 1, Output: 2}, "", page.SettingsVersion, st.StoreEpoch()); errs.HTTPStatus(err) != http.StatusBadRequest {
		t.Fatalf("store restore for a blank model name: %v", err)
	}

	// Blanks around a name are trimmed, as before.
	expectManagementStatus(t, "set with blanks around the name", priceWrite(t, runtime, st, `{"op":"set","model":"  m  ","price":{"input":1,"output":2},"expected_entry_version":""}`), http.StatusOK)
	if book := currentPriceBook(t, runtime); book.Prices["m"].Input != 1 || len(book.Prices) != 1 {
		t.Fatalf("the trimmed name was not stored: %+v", book.Prices)
	}
	// A model the catalog knows can still have its reference price restored.
	page = currentPriceBook(t, runtime)
	expectManagementStatus(t, "restore with blanks around the name", managementCall(t, runtime, http.MethodPost, runtime.routes.priceSyncPath, nil, &epoch, "application/json",
		[]byte(`{"op":"restore","model":" other ","expected_entry_version":"","expected_settings_version":"`+page.SettingsVersion+`"}`)), http.StatusOK)
}
