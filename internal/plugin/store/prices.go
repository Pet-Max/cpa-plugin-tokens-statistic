package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"

	bolt "go.etcd.io/bbolt"
)

func (s *Store) QueryModelPrices() (map[string]ModelPrice, error) {
	response, err := s.QueryPriceBook()
	return response.Prices, err
}

func (s *Store) QueryPriceBook() (ModelPricesResponse, error) {
	result, err := requestStore(s, func(resp chan priceQueryResult) any {
		return priceQueryCommand{resp: resp}
	})
	if err != nil {
		return ModelPricesResponse{}, err
	}
	return result.response, result.err
}

// SaveModelPrices and SavePriceBook are in-process helpers that replace the
// whole book on behalf of the caller itself. Such a caller holds no state that
// was read from an earlier database instance, so the current epoch is used.
func (s *Store) SaveModelPrices(prices map[string]ModelPrice) (map[string]ModelPrice, error) {
	response, err := s.SavePriceBook(prices, nil)
	return response.Prices, err
}

func (s *Store) SavePriceBook(prices map[string]ModelPrice, settings *PriceSyncSettings) (ModelPricesResponse, error) {
	return s.SavePriceBookWithRevision(prices, settings, nil, s.StoreEpoch())
}

// SavePriceBookWithRevision replaces the whole price book. expectedEpoch must
// be the epoch the caller read the book under and expectedRevision, when set,
// the revision it read.
func (s *Store) SavePriceBookWithRevision(prices map[string]ModelPrice, settings *PriceSyncSettings, expectedRevision *uint64, expectedEpoch string) (ModelPricesResponse, error) {
	// The submitted book may be as large as the stored one when a persisted
	// over-limit book is re-saved or reduced; the actor checks the final size.
	normalized, err := normalizeModelPricesUnbounded(CloneModelPrices(prices))
	if err != nil {
		return ModelPricesResponse{}, errs.WithStatus(400, "%v", err)
	}
	if settings != nil {
		normalizedSettings, err := NormalizePriceSyncSettings(*settings)
		if err != nil {
			return ModelPricesResponse{}, errs.WithStatus(400, "%v", err)
		}
		settings = &normalizedSettings
	}
	var expectedCopy *uint64
	if expectedRevision != nil {
		value := *expectedRevision
		expectedCopy = &value
	}
	result, err := requestStore(s, func(resp chan priceQueryResult) any {
		return savePricesCommand{prices: normalized, settings: settings, expectedRevision: expectedCopy, expectedEpoch: expectedEpoch, resp: resp}
	})
	if err != nil {
		return ModelPricesResponse{}, err
	}
	return result.response, result.err
}

// SetModelPrice stores (price != nil) or deletes (price == nil) one model's
// price. expectedVersion is the entry version the caller edited; "" means the
// caller saw no entry, so the model must still be absent. Changes to other
// models never conflict with it.
func (s *Store) SetModelPrice(model string, price *ModelPrice, expectedVersion, expectedEpoch string) (ModelPricesResponse, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return ModelPricesResponse{}, errs.WithStatus(400, "model price name must not be empty")
	}
	var entry *ModelPrice
	if price != nil {
		entries, err := NormalizeModelPrices(map[string]ModelPrice{model: *price})
		if err != nil {
			return ModelPricesResponse{}, errs.WithStatus(400, "%v", err)
		}
		stored := entries[model]
		entry = &stored
	}
	result, err := requestStore(s, func(resp chan priceQueryResult) any {
		return priceEntryCommand{model: model, price: entry, expectedVersion: expectedVersion, expectedEpoch: expectedEpoch, resp: resp}
	})
	if err != nil {
		return ModelPricesResponse{}, err
	}
	return result.response, result.err
}

// SavePriceSyncSettings replaces only the price matching settings.
// expectedVersion is the settings version the caller edited.
func (s *Store) SavePriceSyncSettings(settings PriceSyncSettings, expectedVersion, expectedEpoch string) (ModelPricesResponse, error) {
	normalized, err := NormalizePriceSyncSettings(settings)
	if err != nil {
		return ModelPricesResponse{}, errs.WithStatus(400, "%v", err)
	}
	result, err := requestStore(s, func(resp chan priceQueryResult) any {
		return priceSettingsCommand{settings: normalized, expectedVersion: expectedVersion, expectedEpoch: expectedEpoch, resp: resp}
	})
	if err != nil {
		return ModelPricesResponse{}, err
	}
	return result.response, result.err
}

// RestoreModelReferencePrice replaces one model's price with its models.dev
// reference price in a single commit. The catalog lookup happens before this
// call and outside the store; expectedVersion and expectedSettingsVersion
// prove that neither the entry nor the matching rules changed in the meantime,
// and expectedEpoch that the database instance is still the same one. Changes
// to other models do not block the restore. The last synchronization summary
// is left untouched because this is not a catalog synchronization.
func (s *Store) RestoreModelReferencePrice(model string, price ModelPrice, expectedVersion, expectedSettingsVersion, expectedEpoch string) (ModelPricesResponse, error) {
	model = strings.TrimSpace(model)
	entries, err := NormalizeModelPrices(map[string]ModelPrice{model: price})
	if err != nil {
		return ModelPricesResponse{}, errs.WithStatus(400, "%v", err)
	}
	result, err := requestStore(s, func(resp chan priceQueryResult) any {
		return priceRestoreCommand{model: model, price: entries[model], expectedVersion: expectedVersion, expectedSettingsVersion: expectedSettingsVersion, expectedEpoch: expectedEpoch, resp: resp}
	})
	if err != nil {
		return ModelPricesResponse{}, err
	}
	return result.response, result.err
}

// ApplyModelPriceSync merges a models.dev synchronization into the live book.
// Manual prices are kept, and expectedRevision must be the revision the
// synchronizer read before fetching the catalog.
func (s *Store) ApplyModelPriceSync(prices map[string]ModelPrice, settings PriceSyncSettings, metadata PriceSyncMetadata, expectedRevision uint64, expectedEpoch string) (ModelPricesResponse, error) {
	// Only the merged book's size is meaningful here: submitted entries may
	// replace existing models or be skipped as manual prices.
	normalized, err := normalizeModelPricesUnbounded(prices)
	if err != nil {
		return ModelPricesResponse{}, errs.WithStatus(400, "%v", err)
	}
	normalizedSettings, err := NormalizePriceSyncSettings(settings)
	if err != nil {
		return ModelPricesResponse{}, errs.WithStatus(400, "%v", err)
	}
	result, err := requestStore(s, func(resp chan priceQueryResult) any {
		return syncPricesCommand{prices: normalized, settings: normalizedSettings, metadata: metadata, expectedRevision: expectedRevision, expectedEpoch: expectedEpoch, resp: resp}
	})
	if err != nil {
		return ModelPricesResponse{}, err
	}
	return result.response, result.err
}

func (s *Store) ObservedModels() ([]string, error) {
	result, err := requestStore(s, func(resp chan observedModelsResult) any {
		return observedModelsCommand{now: time.Now().UTC(), resp: resp}
	})
	if err != nil {
		return nil, err
	}
	return result.models, result.err
}

func (a *storeActor) priceBookResponse() ModelPricesResponse {
	return ModelPricesResponse{
		SchemaVersion:   2,
		Revision:        a.priceRevision,
		Prices:          CloneModelPrices(a.modelPrices),
		SyncSettings:    clonePriceSyncSettings(a.priceSyncSettings),
		LastSync:        clonePriceSyncMetadata(a.lastPriceSync),
		SavedAt:         cloneTimePtr(a.priceSavedAt),
		StoreEpoch:      a.storeEpoch,
		EntryVersions:   a.entryVersions(),
		SettingsVersion: a.settingsVersion(),
		EntryLimit:      MaxModelPriceEntries,
		OverEntryLimit:  len(a.modelPrices) > MaxModelPriceEntries,
	}
}

// entryVersions returns the per-model versions of the current book. The
// versions are hashed only after the book or the database instance changed,
// so polling readers of a large book do not rehash it on every read. The map
// is copied out because responses leave the actor goroutine.
func (a *storeActor) entryVersions() map[string]string {
	if a.entryVersionsCache == nil || a.entryVersionsRevision != a.priceRevision || a.entryVersionsEpoch != a.storeEpoch {
		versions := make(map[string]string, len(a.modelPrices))
		for model := range a.modelPrices {
			versions[model] = a.entryVersion(model)
		}
		a.entryVersionsCache = versions
		a.entryVersionsRevision = a.priceRevision
		a.entryVersionsEpoch = a.storeEpoch
	}
	versions := make(map[string]string, len(a.entryVersionsCache))
	for model, version := range a.entryVersionsCache {
		versions[model] = version
	}
	return versions
}

// entryVersion names the content of one entry and the book revision that last
// added or changed it. The content hash alone would let a version recur: an
// entry changed and then changed back has the content a page loaded before,
// although that page has not seen either change. The revision of the last
// change tells those apart, while an entry saved with unchanged numbers keeps
// its version. An absent model has version "".
func (a *storeActor) entryVersion(model string) string {
	if price, exists := a.modelPrices[model]; exists {
		return PriceEntryVersion(price) + ":" + strconv.FormatUint(a.entryChangeRev[model], 10)
	}
	return ""
}

func (a *storeActor) settingsVersion() string {
	return PriceSyncSettingsVersion(a.priceSyncSettings)
}

// PriceEntryConflictError reports a per-model optimistic concurrency conflict.
func PriceEntryConflictError(model string) error {
	return errs.WithCode(http.StatusConflict, "price_entry_conflict", "the price of model %q was changed by someone else after it was loaded; review the latest price, then apply the change again", model)
}

// ErrSyncSettingsConflict reports a price synchronization settings concurrency conflict.
var ErrSyncSettingsConflict = errs.WithCode(http.StatusConflict, "sync_settings_conflict", "price synchronization settings were changed by someone else after they were loaded; review them, then save again")

// commitPriceBook persists the merged book with a new revision in one
// transaction and only then swaps in the actor state, so a failed write leaves
// prices, revision, synchronization record, and settings untouched.
func (a *storeActor) commitPriceBook(next map[string]ModelPrice, settings PriceSyncSettings, lastSync *PriceSyncMetadata, now time.Time) (ModelPricesResponse, error) {
	nextRevision := a.priceRevision + 1
	if nextRevision == 0 {
		nextRevision = 1
	}
	if err := a.persistPriceBook(next, settings, lastSync, nextRevision, now); err != nil {
		return ModelPricesResponse{}, err
	}
	a.trackEntryChanges(next, nextRevision)
	a.modelPrices = CloneModelPrices(next)
	a.priceSyncSettings = clonePriceSyncSettings(settings)
	a.lastPriceSync = clonePriceSyncMetadata(lastSync)
	a.priceRevision = nextRevision
	a.priceSavedAt = cloneTimePtr(&now)
	return a.priceBookResponse(), nil
}

// trackEntryChanges records nextRevision as the last change of every entry
// this commit added or really changed and forgets the entries it removed. An
// entry whose content stayed the same keeps the revision of its last change.
// It runs after the transaction succeeded and before the new book is swapped
// in, so it compares the new book with the one the actor still holds. The map
// is not bounded by the entry limit: a pre-limit persisted book has an entry
// in it for each of its models.
func (a *storeActor) trackEntryChanges(next map[string]ModelPrice, nextRevision uint64) {
	for model, price := range next {
		if previous, exists := a.modelPrices[model]; exists && PriceEntryVersion(previous) == PriceEntryVersion(price) {
			continue
		}
		if a.entryChangeRev == nil {
			a.entryChangeRev = make(map[string]uint64, len(next))
		}
		a.entryChangeRev[model] = nextRevision
	}
	for model := range a.modelPrices {
		if _, kept := next[model]; !kept {
			delete(a.entryChangeRev, model)
		}
	}
}

// checkPriceBookCapacity rejects a merged price book that would grow beyond the
// entry limit. Every write path funnels its final book through here, after
// name normalization, replacement of existing models, and the manual-price
// skip, so the limit is judged on what would actually be stored. A persisted
// book that already exceeds the limit keeps its size and can shrink, but
// cannot grow until it is back under the limit.
func checkPriceBookCapacity(current, next map[string]ModelPrice) error {
	if len(next) > MaxModelPriceEntries && len(next) > len(current) {
		return errs.WithCode(http.StatusConflict, "price_book_capacity", "model prices must contain at most %d entries (the merged book would have %d); remove entries before adding more", MaxModelPriceEntries, len(next))
	}
	return nil
}

func (a *storeActor) saveModelPrices(prices map[string]ModelPrice, settings *PriceSyncSettings, expectedRevision *uint64, expectedEpoch string) (ModelPricesResponse, error) {
	if err := a.checkStoreEpoch(expectedEpoch); err != nil {
		return ModelPricesResponse{}, err
	}
	if expectedRevision != nil && *expectedRevision != a.priceRevision {
		return ModelPricesResponse{}, errs.WithCode(409, "price_revision_conflict", "model prices changed before save (expected revision %d, current %d)", *expectedRevision, a.priceRevision)
	}
	next := make(map[string]ModelPrice, len(prices))
	now := time.Now().UTC()
	for model, price := range prices {
		current, exists := a.modelPrices[model]
		if exists && current.Source == PriceSourceModelsDev && sameEditableModelPrice(current, price) {
			next[model] = current
			continue
		}
		price.Source = PriceSourceManual
		price.CatalogProvider = ""
		price.CatalogModel = ""
		price.UpdatedAt = now
		next[model] = price
	}
	if err := checkPriceBookCapacity(a.modelPrices, next); err != nil {
		return ModelPricesResponse{}, err
	}
	nextSettings := a.priceSyncSettings
	if settings != nil {
		nextSettings = clonePriceSyncSettings(*settings)
	}
	return a.commitPriceBook(next, nextSettings, a.lastPriceSync, now)
}

func (a *storeActor) applyModelPriceSync(prices map[string]ModelPrice, settings PriceSyncSettings, metadata PriceSyncMetadata, expectedRevision uint64, expectedEpoch string) (ModelPricesResponse, error) {
	if err := a.checkStoreEpoch(expectedEpoch); err != nil {
		return ModelPricesResponse{}, err
	}
	if a.priceRevision != expectedRevision {
		return ModelPricesResponse{}, errs.WithCode(409, "price_revision_conflict", "model prices changed while synchronization was running")
	}
	next := CloneModelPrices(a.modelPrices)
	metadata.Created = 0
	metadata.Updated = 0
	metadata.SkippedManual = 0
	for model, price := range prices {
		current, exists := next[model]
		if exists && current.Source != PriceSourceModelsDev {
			metadata.SkippedManual++
			continue
		}
		if exists {
			metadata.Updated++
		} else {
			metadata.Created++
		}
		next[model] = price
	}
	if err := checkPriceBookCapacity(a.modelPrices, next); err != nil {
		return ModelPricesResponse{}, err
	}
	metadata.Source = PriceSourceModelsDev
	metadata.CompletedAt = metadata.CompletedAt.UTC()
	if metadata.CompletedAt.IsZero() {
		metadata.CompletedAt = time.Now().UTC()
	}
	return a.commitPriceBook(next, settings, &metadata, metadata.CompletedAt)
}

func (a *storeActor) setModelPrice(model string, price *ModelPrice, expectedVersion, expectedEpoch string) (ModelPricesResponse, error) {
	if err := a.checkStoreEpoch(expectedEpoch); err != nil {
		return ModelPricesResponse{}, err
	}
	current, exists := a.modelPrices[model]
	if a.entryVersion(model) != expectedVersion {
		return ModelPricesResponse{}, PriceEntryConflictError(model)
	}
	now := time.Now().UTC()
	next := CloneModelPrices(a.modelPrices)
	if price == nil {
		if !exists {
			return a.priceBookResponse(), nil
		}
		delete(next, model)
		return a.commitPriceBook(next, a.priceSyncSettings, a.lastPriceSync, now)
	}
	entry := *price
	// Saving an untouched reference entry keeps its models.dev provenance,
	// exactly like a whole-book save does.
	if exists && current.Source == PriceSourceModelsDev && sameEditableModelPrice(current, entry) {
		entry = current
	} else {
		entry.Source = PriceSourceManual
		entry.CatalogProvider = ""
		entry.CatalogModel = ""
		entry.UpdatedAt = now
	}
	next[model] = entry
	if err := checkPriceBookCapacity(a.modelPrices, next); err != nil {
		return ModelPricesResponse{}, err
	}
	return a.commitPriceBook(next, a.priceSyncSettings, a.lastPriceSync, now)
}

func (a *storeActor) savePriceSyncSettings(settings PriceSyncSettings, expectedVersion, expectedEpoch string) (ModelPricesResponse, error) {
	if err := a.checkStoreEpoch(expectedEpoch); err != nil {
		return ModelPricesResponse{}, err
	}
	if a.settingsVersion() != expectedVersion {
		return ModelPricesResponse{}, ErrSyncSettingsConflict
	}
	return a.commitPriceBook(a.modelPrices, settings, a.lastPriceSync, time.Now().UTC())
}

func (a *storeActor) restoreModelReferencePrice(model string, price ModelPrice, expectedVersion, expectedSettingsVersion, expectedEpoch string) (ModelPricesResponse, error) {
	if err := a.checkStoreEpoch(expectedEpoch); err != nil {
		return ModelPricesResponse{}, err
	}
	if a.entryVersion(model) != expectedVersion {
		return ModelPricesResponse{}, PriceEntryConflictError(model)
	}
	if a.settingsVersion() != expectedSettingsVersion {
		return ModelPricesResponse{}, ErrSyncSettingsConflict
	}
	next := CloneModelPrices(a.modelPrices)
	next[model] = price
	if err := checkPriceBookCapacity(a.modelPrices, next); err != nil {
		return ModelPricesResponse{}, err
	}
	return a.commitPriceBook(next, a.priceSyncSettings, a.lastPriceSync, time.Now().UTC())
}

func (a *storeActor) persistPriceBook(prices map[string]ModelPrice, settings PriceSyncSettings, lastSync *PriceSyncMetadata, revision uint64, savedAt time.Time) error {
	encodedPrices, err := json.Marshal(prices)
	if err != nil {
		return fmt.Errorf("encode model prices: %w", err)
	}
	encodedSettings, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("encode model price sync settings: %w", err)
	}
	var encodedLastSync []byte
	if lastSync != nil {
		encodedLastSync, err = json.Marshal(lastSync)
		if err != nil {
			return fmt.Errorf("encode model price last sync: %w", err)
		}
	}
	encodedSavedAt, err := json.Marshal(savedAt.UTC())
	if err != nil {
		return fmt.Errorf("encode model price saved at: %w", err)
	}
	if err := a.db.Update(func(tx *bolt.Tx) error {
		meta := tx.Bucket(metaBucket)
		if meta == nil {
			return errors.New("metadata bucket is missing")
		}
		if len(prices) == 0 {
			if err := meta.Delete(modelPricesKey); err != nil {
				return err
			}
		} else if err := meta.Put(modelPricesKey, encodedPrices); err != nil {
			return err
		}
		if err := meta.Put(modelPriceSettingsKey, encodedSettings); err != nil {
			return err
		}
		if lastSync == nil {
			if err := meta.Delete(modelPriceLastSyncKey); err != nil {
				return err
			}
		} else if err := meta.Put(modelPriceLastSyncKey, encodedLastSync); err != nil {
			return err
		}
		if err := meta.Put(modelPriceSavedAtKey, encodedSavedAt); err != nil {
			return err
		}
		return meta.Put(modelPriceRevisionKey, encodeUint64(revision))
	}); err != nil {
		return fmt.Errorf("save model prices: %w", err)
	}
	return nil
}

func (a *storeActor) observedModels(now time.Time) []string {
	seen := make(map[string]struct{})
	cutoff := retentionCutoff(a.config, now)
	for key := range a.data {
		if key.Hour < cutoff {
			continue
		}
		model := strings.TrimSpace(key.Dimensions.Model)
		if model != "" {
			seen[model] = struct{}{}
		}
	}
	models := make([]string, 0, len(seen))
	for model := range seen {
		models = append(models, model)
	}
	sort.Strings(models)
	return models
}
