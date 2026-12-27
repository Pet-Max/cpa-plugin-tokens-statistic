package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"

	bolt "go.etcd.io/bbolt"
)

// limitTestPrices builds a models.dev reference price book whose entries are
// named "<prefix><index>".
func limitTestPrices(count int, prefix string) map[string]ModelPrice {
	prices := make(map[string]ModelPrice, count)
	for index := 0; index < count; index++ {
		prices[fmt.Sprintf("%s%05d", prefix, index)] = ModelPrice{Input: 1, Output: 2, Source: PriceSourceModelsDev}
	}
	return prices
}

func closeStore(t *testing.T, s *Store) {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
}

// seedPriceBook fills a fresh store through the real write paths: every entry
// arrives as a reference price via synchronization, then "m00000" is turned
// into a manual price by saving the book with only that entry changed.
func seedPriceBook(t *testing.T, s *Store, count int) ModelPricesResponse {
	t.Helper()
	book, err := s.ApplyModelPriceSync(limitTestPrices(count, "m"), DefaultPriceSyncSettings(), PriceSyncMetadata{Source: PriceSourceModelsDev}, 0, s.StoreEpoch())
	if err != nil {
		t.Fatalf("seed %d reference prices: %v", count, err)
	}
	prices := CloneModelPrices(book.Prices)
	prices["m00000"] = ModelPrice{Input: 3, Output: 4}
	book, err = s.SavePriceBookWithRevision(prices, nil, &book.Revision, s.StoreEpoch())
	if err != nil {
		t.Fatalf("mark a manual price: %v", err)
	}
	if got := book.Prices["m00000"]; got.Source != PriceSourceManual {
		t.Fatalf("m00000 source = %q, want manual", got.Source)
	}
	if got := book.Prices["m00001"]; got.Source != PriceSourceModelsDev {
		t.Fatalf("m00001 source = %q, want models.dev", got.Source)
	}
	return book
}

// writeLegacyPriceBook plants a price book straight into the database file so
// tests can reproduce persisted books that exceed the current entry limit.
func writeLegacyPriceBook(t *testing.T, path string, prices map[string]ModelPrice, revision uint64) {
	t.Helper()
	encoded, err := json.Marshal(prices)
	if err != nil {
		t.Fatalf("encode legacy price book: %v", err)
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: storeOpenProbeTimeout})
	if err != nil {
		t.Fatalf("open legacy database: %v", err)
	}
	defer db.Close()
	if err := db.Update(func(tx *bolt.Tx) error {
		meta := tx.Bucket(metaBucket)
		if meta == nil {
			return fmt.Errorf("metadata bucket is missing")
		}
		if err := meta.Put(modelPricesKey, encoded); err != nil {
			return err
		}
		return meta.Put(modelPriceRevisionKey, encodeUint64(revision))
	}); err != nil {
		t.Fatalf("write legacy price book: %v", err)
	}
}

func TestPriceSyncRejectsGrowthBeyondEntryLimit(t *testing.T) {
	config := testConfig(t)
	s, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, s)
	book := seedPriceBook(t, s, MaxModelPriceEntries)
	next, err := s.ApplyModelPriceSync(map[string]ModelPrice{"extra": {Input: 2, Source: PriceSourceModelsDev}}, book.SyncSettings, PriceSyncMetadata{Source: PriceSourceModelsDev}, book.Revision, s.StoreEpoch())
	if err == nil {
		t.Fatalf("sync that grows a full book was accepted: %d prices, revision %d", len(next.Prices), next.Revision)
	}
	after, err := s.QueryPriceBook()
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Prices) != MaxModelPriceEntries {
		t.Fatalf("rejected sync changed the price count: %d", len(after.Prices))
	}
	if after.Revision != book.Revision {
		t.Fatalf("rejected sync changed the revision: %d, want %d", after.Revision, book.Revision)
	}
	if after.LastSync == nil || *after.LastSync != *book.LastSync {
		t.Fatalf("rejected sync changed synchronization metadata: %+v", after.LastSync)
	}
	closeStore(t, s)
	s, err = Open(config)
	if err != nil {
		t.Fatalf("reopen after rejected sync: %v", err)
	}
	closeStore(t, s)
}

func TestPriceSyncAllowsLastSlotUpdateAndManualSkipAtEntryLimit(t *testing.T) {
	s, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, s)
	// 9,999 entries: the last free slot is taken by one new model while an
	// existing reference price is updated and a manual price is skipped.
	book := seedPriceBook(t, s, MaxModelPriceEntries-1)
	synced := map[string]ModelPrice{
		"m00000": {Input: 9, Output: 9, Source: PriceSourceModelsDev}, // manual: skipped
		"m00001": {Input: 7, Output: 7, Source: PriceSourceModelsDev}, // existing reference: updated
		"extra":  {Input: 5, Output: 5, Source: PriceSourceModelsDev}, // new: fills the last slot
	}
	metadata := PriceSyncMetadata{Source: PriceSourceModelsDev}
	next, err := s.ApplyModelPriceSync(synced, book.SyncSettings, metadata, book.Revision, s.StoreEpoch())
	if err != nil {
		t.Fatalf("sync that fills the last slot was rejected: %v", err)
	}
	if len(next.Prices) != MaxModelPriceEntries {
		t.Fatalf("price count = %d, want %d", len(next.Prices), MaxModelPriceEntries)
	}
	if got := next.Prices["m00000"]; got.Input != 3 || got.Source != PriceSourceManual {
		t.Fatalf("manual price was overwritten by sync: %+v", got)
	}
	if got := next.Prices["m00001"]; got.Input != 7 || got.Source != PriceSourceModelsDev {
		t.Fatalf("existing reference price was not updated: %+v", got)
	}
	if next.LastSync == nil || next.LastSync.Updated != 1 || next.LastSync.Created != 1 || next.LastSync.SkippedManual != 1 {
		t.Fatalf("unexpected sync metadata: %+v", next.LastSync)
	}
	// The book is now full: the same shape of sync no longer fits because it adds a new model.
	if _, err := s.ApplyModelPriceSync(map[string]ModelPrice{"m00001": {Input: 8}, "another": {Input: 8}}, next.SyncSettings, metadata, next.Revision, s.StoreEpoch()); err == nil {
		t.Fatal("sync that grows a full book was accepted")
	}
}

func TestPriceSyncJudgesFinalMergedCount(t *testing.T) {
	s, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, s)
	book := seedPriceBook(t, s, MaxModelPriceEntries-2)
	metadata := PriceSyncMetadata{Source: PriceSourceModelsDev}
	// Two new models plus one update and one skipped manual price reach exactly the limit.
	fitting := map[string]ModelPrice{
		"m00000": {Input: 9}, "m00001": {Input: 9}, "new-a": {Input: 9}, "new-b": {Input: 9},
	}
	next, err := s.ApplyModelPriceSync(fitting, book.SyncSettings, metadata, book.Revision, s.StoreEpoch())
	if err != nil {
		t.Fatalf("sync reaching exactly the limit was rejected: %v", err)
	}
	if len(next.Prices) != MaxModelPriceEntries {
		t.Fatalf("price count = %d, want %d", len(next.Prices), MaxModelPriceEntries)
	}
	// Three new models with the same number of submitted entries exceed it by one.
	overflow := map[string]ModelPrice{
		"m00001": {Input: 9}, "new-c": {Input: 9}, "new-d": {Input: 9}, "new-e": {Input: 9},
	}
	if _, err := s.ApplyModelPriceSync(overflow, next.SyncSettings, metadata, next.Revision, s.StoreEpoch()); err == nil {
		t.Fatal("sync exceeding the limit by one entry was accepted")
	}
	after, _ := s.QueryPriceBook()
	if len(after.Prices) != MaxModelPriceEntries || after.Revision != next.Revision || after.LastSync == nil || *after.LastSync != *next.LastSync {
		t.Fatalf("rejected sync mutated state: count=%d revision=%d metadata=%+v", len(after.Prices), after.Revision, after.LastSync)
	}
}

func TestWholeBookSaveRejectsGrowthBeyondEntryLimit(t *testing.T) {
	s, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, s)
	book := seedPriceBook(t, s, MaxModelPriceEntries)
	// Updating an existing model in a full book is fine.
	updated := CloneModelPrices(book.Prices)
	updated["m00001"] = ModelPrice{Input: 6, Output: 6}
	updatedBook, err := s.SavePriceBookWithRevision(updated, nil, &book.Revision, s.StoreEpoch())
	if err != nil {
		t.Fatalf("updating an existing model in a full book was rejected: %v", err)
	}
	if len(updatedBook.Prices) != MaxModelPriceEntries || updatedBook.Prices["m00001"].Input != 6 {
		t.Fatalf("update was not persisted: count=%d entry=%+v", len(updatedBook.Prices), updatedBook.Prices["m00001"])
	}
	// Adding one more model is not.
	grown := CloneModelPrices(updated)
	grown["extra"] = ModelPrice{Input: 6, Output: 6}
	if _, err := s.SavePriceBookWithRevision(grown, nil, &updatedBook.Revision, s.StoreEpoch()); err == nil {
		t.Fatal("whole-book save that grows a full book was accepted")
	}
	after, _ := s.QueryPriceBook()
	if len(after.Prices) != MaxModelPriceEntries || after.Revision != updatedBook.Revision {
		t.Fatalf("rejected save mutated state: count=%d revision=%d", len(after.Prices), after.Revision)
	}
}

func TestOverLimitLegacyDatabaseLoadsBacksUpAndRecovers(t *testing.T) {
	config := testConfig(t)
	s, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	closeStore(t, s)
	const over = MaxModelPriceEntries + 5
	writeLegacyPriceBook(t, config.DataPath, limitTestPrices(over, "legacy"), 7)

	s, err = Open(config)
	if err != nil {
		t.Fatalf("open legacy over-limit database: %v", err)
	}
	book, err := s.QueryPriceBook()
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Prices) != over || book.Revision != 7 {
		t.Fatalf("legacy book loaded as count=%d revision=%d, want %d and 7", len(book.Prices), book.Revision, over)
	}
	metadata := PriceSyncMetadata{Source: PriceSourceModelsDev}
	// Growth stays blocked while the book is over the limit.
	if _, err := s.ApplyModelPriceSync(map[string]ModelPrice{"extra": {Input: 2}}, book.SyncSettings, metadata, book.Revision, s.StoreEpoch()); err == nil {
		t.Fatal("sync grew an already over-limit book")
	}
	// Updates that do not add entries remain possible.
	updated, err := s.ApplyModelPriceSync(map[string]ModelPrice{"legacy00001": {Input: 8, Source: PriceSourceModelsDev}}, book.SyncSettings, metadata, book.Revision, s.StoreEpoch())
	if err != nil {
		t.Fatalf("non-growing sync on an over-limit book was rejected: %v", err)
	}
	if len(updated.Prices) != over {
		t.Fatalf("non-growing sync changed the price count: %d", len(updated.Prices))
	}
	// Re-saving the same over-limit book is allowed; growing it is not.
	resaved, err := s.SavePriceBookWithRevision(updated.Prices, nil, &updated.Revision, s.StoreEpoch())
	if err != nil {
		t.Fatalf("re-saving an over-limit book was rejected: %v", err)
	}
	grown := CloneModelPrices(resaved.Prices)
	grown["extra"] = ModelPrice{Input: 6, Output: 6}
	if _, err := s.SavePriceBookWithRevision(grown, nil, &resaved.Revision, s.StoreEpoch()); err == nil {
		t.Fatal("whole-book save grew an already over-limit book")
	}
	backup, err := s.Backup()
	if err != nil {
		t.Fatalf("back up an over-limit database: %v", err)
	}
	if err := s.RestoreBackup(backup, s.StoreEpoch()); err != nil {
		t.Fatalf("restore an over-limit backup: %v", err)
	}
	restored, err := s.QueryPriceBook()
	if err != nil {
		t.Fatal(err)
	}
	if len(restored.Prices) != over || restored.Prices["legacy00001"].Input != 8 {
		t.Fatalf("restored over-limit book differs: count=%d entry=%+v", len(restored.Prices), restored.Prices["legacy00001"])
	}
	// Deleting entries through the existing save path brings the book back under the limit.
	reduced := CloneModelPrices(restored.Prices)
	for index := 0; index < 5; index++ {
		delete(reduced, fmt.Sprintf("legacy%05d", index))
	}
	shrunk, err := s.SavePriceBookWithRevision(reduced, nil, &restored.Revision, s.StoreEpoch())
	if err != nil {
		t.Fatalf("shrinking an over-limit book was rejected: %v", err)
	}
	if len(shrunk.Prices) != MaxModelPriceEntries {
		t.Fatalf("price count after deletions = %d, want %d", len(shrunk.Prices), MaxModelPriceEntries)
	}
	// The regular limit applies again once the book is back under it.
	if _, err := s.SavePriceBookWithRevision(limitTestPrices(MaxModelPriceEntries+1, "again"), nil, &shrunk.Revision, s.StoreEpoch()); err == nil {
		t.Fatal("regular limit was not restored after shrinking")
	}
	closeStore(t, s)
	s, err = Open(config)
	if err != nil {
		t.Fatalf("reopen after recovery: %v", err)
	}
	closeStore(t, s)
}

func TestOverLimitLegacyDatabaseStillRejectsInvalidPrices(t *testing.T) {
	config := testConfig(t)
	s, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	closeStore(t, s)
	prices := limitTestPrices(MaxModelPriceEntries+1, "legacy")
	prices["legacy00003"] = ModelPrice{Input: -1, Source: PriceSourceManual}
	writeLegacyPriceBook(t, config.DataPath, prices, 3)
	if _, err := Open(config); err == nil || !strings.Contains(err.Error(), "validate model prices") {
		t.Fatalf("over-limit database with an invalid price was accepted or failed differently: %v", err)
	}
}

// The single-entry save and the single-entry restore are judged on the book
// they would leave behind, exactly like the batch and whole-book writes.
func TestSingleEntryWritesJudgeTheFinalBook(t *testing.T) {
	s, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, s)
	book := seedPriceBook(t, s, MaxModelPriceEntries)
	// Updating an existing model in a full book is fine.
	updated, err := s.SetModelPrice("m00001", &ModelPrice{Input: 6, Output: 6}, book.EntryVersions["m00001"], s.StoreEpoch())
	if err != nil {
		t.Fatalf("updating an existing model in a full book was rejected: %v", err)
	}
	if len(updated.Prices) != MaxModelPriceEntries || updated.Prices["m00001"].Input != 6 {
		t.Fatalf("single-entry update was not persisted: count=%d entry=%+v", len(updated.Prices), updated.Prices["m00001"])
	}
	// Adding one more model is not, by the save and by the restore alike.
	writes := map[string]func() (ModelPricesResponse, error){
		"save": func() (ModelPricesResponse, error) {
			return s.SetModelPrice("extra", &ModelPrice{Input: 6, Output: 6}, "", s.StoreEpoch())
		},
		"reference restore": func() (ModelPricesResponse, error) {
			return s.RestoreModelReferencePrice("extra", ModelPrice{Input: 1, Output: 2, Source: PriceSourceModelsDev}, "", updated.SettingsVersion, s.StoreEpoch())
		},
	}
	for _, name := range []string{"save", "reference restore"} {
		if _, err := writes[name](); errs.Code(err) != "price_book_capacity" {
			t.Fatalf("single-entry %s that grows a full book returned %v, want 409 price_book_capacity", name, err)
		}
	}
	after, err := s.QueryPriceBook()
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Prices) != MaxModelPriceEntries || after.Revision != updated.Revision {
		t.Fatalf("rejected single-entry writes mutated state: count=%d revision=%d", len(after.Prices), after.Revision)
	}
	// Deleting one entry frees its slot for the next one.
	if _, err := s.SetModelPrice("m00002", nil, after.EntryVersions["m00002"], s.StoreEpoch()); err != nil {
		t.Fatalf("deleting from a full book was rejected: %v", err)
	}
	freed, err := s.SetModelPrice("extra", &ModelPrice{Input: 6, Output: 6}, "", s.StoreEpoch())
	if err != nil {
		t.Fatalf("saving into the freed slot was rejected: %v", err)
	}
	if len(freed.Prices) != MaxModelPriceEntries {
		t.Fatalf("saving into the freed slot changed the count: %d", len(freed.Prices))
	}
	closeStore(t, s)

	// A book that is already over the limit shrinks one entry at a time and
	// does not grow until it is back under the limit.
	config := testConfig(t)
	s, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	closeStore(t, s)
	writeLegacyPriceBook(t, config.DataPath, limitTestPrices(MaxModelPriceEntries+2, "legacy"), 3)
	s, err = Open(config)
	if err != nil {
		t.Fatalf("open legacy over-limit database: %v", err)
	}
	defer closeStore(t, s)
	book, err = s.QueryPriceBook()
	if err != nil {
		t.Fatal(err)
	}
	if !book.OverEntryLimit || book.EntryLimit != MaxModelPriceEntries {
		t.Fatalf("over-limit flags: over=%v limit=%d", book.OverEntryLimit, book.EntryLimit)
	}
	if _, err := s.SetModelPrice("extra", &ModelPrice{Input: 6, Output: 6}, "", s.StoreEpoch()); errs.Code(err) != "price_book_capacity" {
		t.Fatalf("single-entry save grew an already over-limit book: %v", err)
	}
	if _, err := s.SetModelPrice("legacy00000", &ModelPrice{Input: 6, Output: 6}, book.EntryVersions["legacy00000"], s.StoreEpoch()); err != nil {
		t.Fatalf("updating an entry of an over-limit book was rejected: %v", err)
	}
	shrunk, err := s.SetModelPrice("legacy00001", nil, book.EntryVersions["legacy00001"], s.StoreEpoch())
	if err != nil || len(shrunk.Prices) != MaxModelPriceEntries+1 || !shrunk.OverEntryLimit {
		t.Fatalf("deleting from an over-limit book: count=%d over=%v err=%v", len(shrunk.Prices), shrunk.OverEntryLimit, err)
	}
	// Two deletions in a row use the versions of the book each one reads.
	last, err := s.SetModelPrice("legacy00002", nil, shrunk.EntryVersions["legacy00002"], s.StoreEpoch())
	if err != nil || len(last.Prices) != MaxModelPriceEntries || last.OverEntryLimit {
		t.Fatalf("shrinking back to the limit: count=%d over=%v err=%v", len(last.Prices), last.OverEntryLimit, err)
	}
	if _, err := s.SetModelPrice("extra", &ModelPrice{Input: 6, Output: 6}, "", s.StoreEpoch()); errs.Code(err) != "price_book_capacity" {
		t.Fatalf("single-entry save grew a book that is exactly at the limit: %v", err)
	}
}
