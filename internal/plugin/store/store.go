package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/config"
	"os"
	"path/filepath"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

var ErrStoreClosed = errors.New("store is closed")

type Store struct {
	db               *bolt.DB
	lease            *storeLease
	commands         chan any
	done             chan struct{}
	closeOnce        sync.Once
	stateMu          sync.RWMutex
	terminalMu       sync.Mutex
	terminalCause    error
	costMu           sync.Mutex
	costCache        map[costCacheKey]CostResponse
	costOrder        []costCacheKey
	costFlights      map[costCacheKey]*costFlight
	costScanHook     func()
	closed           bool
	closeErr         error
	cryptoMu         sync.RWMutex
	activeGeneration uint64
	generations      map[uint64]apikey.APIKeyCryptoGeneration
	// epoch mirrors the actor's database instance identifier for lock-free
	// reads by management handlers, which hold the runtime lock while they
	// read data and the epoch together.
	epochMu sync.RWMutex
	epoch   string
}

func (s *Store) IsClosed() bool {
	if s == nil {
		return true
	}
	s.stateMu.RLock()
	closed := s.closed
	s.stateMu.RUnlock()
	if closed {
		return true
	}
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *Store) terminalFailure() error {
	if s == nil {
		return ErrStoreClosed
	}
	s.terminalMu.Lock()
	err := s.terminalCause
	s.terminalMu.Unlock()
	if err != nil {
		return err
	}
	return ErrStoreClosed
}

func (s *Store) setTerminalFailure(err error) {
	if s == nil || err == nil {
		return
	}
	s.terminalMu.Lock()
	if s.terminalCause == nil {
		s.terminalCause = err
	}
	s.terminalMu.Unlock()
}

type storeActor struct {
	db     *bolt.DB
	config config.Config
	crypto apikey.CryptoContext
	// terminalErr, when set, means a failed restore left the actor without a
	// usable database handle. The run loop then refuses every command instead
	// of dereferencing a nil handle and crashing the host process.
	terminalErr       error
	data              map[aggregateKey]Counters
	dirty             map[aggregateKey]struct{}
	since             time.Time
	lastUsed          time.Time
	pending           int
	lastPruneAt       time.Time
	lastFlushErr      error
	pendingRequests   []RequestDetail
	nextRequestSeq    uint64
	modelPrices       map[string]ModelPrice
	priceRevision     uint64
	priceSyncSettings PriceSyncSettings
	lastPriceSync     *PriceSyncMetadata
	priceSavedAt      *time.Time
	costGeneration    uint64
	// storeEpoch identifies the live database instance. It is replaced when
	// the database is (re)opened, successfully restored, reset, or switched,
	// never by retention pruning or ordinary writes and reads.
	storeEpoch string
	// entryVersionsCache memoizes per-model price versions for one book
	// revision on one database instance (see entryVersions).
	entryVersionsCache    map[string]string
	entryVersionsRevision uint64
	entryVersionsEpoch    string
	// entryChangeRev records for each model the book revision that last added
	// or changed its entry. With the content hash it makes up the entry
	// version (see entryVersion), which therefore never recurs while the
	// database instance lives. It exists only in memory and starts over with
	// every new instance (see rotateStoreEpoch).
	entryChangeRev map[string]uint64
	// panicHook, when set, runs at command intake and is test-only: it lets
	// tests inject a panic into the actor loop to exercise the recovery path.
	panicHook func()
	// resetGenerationHook, when set, runs where reset re-initializes the API
	// key crypto generation and is test-only: it lets tests prove that a
	// failure there leaves the reset database untouched.
	resetGenerationHook  func() error
	dashboardPreferences DashboardPreferences
	apiKeyCiphertexts    map[string]string
	apiKeyLabels         map[string]string
	activeGeneration     uint64
	generations          map[uint64]apikey.APIKeyCryptoGeneration
	// recentThroughput holds compact request projections covering
	// [recentThroughputSince, +inf) so 1m/5m rolling windows can be queried in
	// memory; recentThroughputPrunedAt throttles pruning cadence to O(1) amortized.
	recentThroughput         []throughputSample
	recentThroughputSince    time.Time
	recentThroughputPrunedAt time.Time
}

func Open(config config.Config) (*Store, error) {
	crypto, err := apikey.DeriveCryptoContext(config.APIKeySecret)
	if err != nil {
		return nil, err
	}
	return OpenWithCrypto(config, crypto)
}

func OpenWithCrypto(config config.Config, crypto apikey.CryptoContext) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(config.DataPath), 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	pendingRollbackCleanup, err := recoverInterruptedRestore(config.DataPath)
	if err != nil {
		return nil, err
	}
	db, lease, err := openStoreDatabase(config.DataPath)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	actor := &storeActor{
		db:                   db,
		config:               config,
		crypto:               crypto,
		data:                 make(map[aggregateKey]Counters),
		dirty:                make(map[aggregateKey]struct{}),
		dashboardPreferences: defaultDashboardPreferences(),
		apiKeyCiphertexts:    make(map[string]string),
		apiKeyLabels:         make(map[string]string),
	}
	if err := actor.initialize(); err != nil {
		_ = db.Close()
		lease.release()
		return nil, err
	}
	epoch := newStoreEpoch()
	actor.storeEpoch = epoch
	if pendingRollbackCleanup {
		_ = os.Remove(config.DataPath + ".rollback")
	}

	store := &Store{
		db:               db,
		lease:            lease,
		commands:         make(chan any, 256),
		done:             make(chan struct{}),
		costCache:        make(map[costCacheKey]CostResponse),
		costFlights:      make(map[costCacheKey]*costFlight),
		activeGeneration: actor.activeGeneration,
		generations:      cloneAPIKeyGenerations(actor.generations),
		epoch:            epoch,
	}
	go store.run(actor)
	go lease.monitor(store)
	return store, nil
}

// Reset clears all statistics. expectedEpoch must be the epoch the caller read
// with the data it confirmed for this reset, so a reset confirmed on a page
// that predates a restore cannot clear the restored database unnoticed.
func (s *Store) Reset(expectedEpoch string) error {
	result, err := requestStore(s, func(resp chan resetResult) any {
		return resetCommand{expectedEpoch: expectedEpoch, resp: resp}
	})
	if err != nil {
		return err
	}
	if result.err != nil {
		return result.err
	}
	s.cryptoMu.Lock()
	s.activeGeneration = result.generation
	s.generations = cloneAPIKeyGenerations(result.generations)
	s.cryptoMu.Unlock()
	s.setEpoch(result.epoch)
	// Cached cost scans belong to the cleared statistics; drop them instead of
	// waiting for the generation counter to make them unreachable.
	s.costMu.Lock()
	s.costCache = make(map[costCacheKey]CostResponse)
	s.costOrder = nil
	s.costFlights = make(map[costCacheKey]*costFlight)
	s.costMu.Unlock()
	return nil
}

func (s *Store) Reconfigure(config config.Config) error {
	crypto, err := apikey.DeriveCryptoContext(config.APIKeySecret)
	if err != nil {
		return err
	}
	return s.ReconfigureWithCrypto(config, crypto)
}

func (s *Store) ReconfigureWithCrypto(config config.Config, crypto apikey.CryptoContext) error {
	result, err := requestStore(s, func(resp chan configResult) any {
		return configCommand{config: config, crypto: crypto, resp: resp}
	})
	if err != nil {
		return err
	}
	if result.err != nil {
		return result.err
	}
	s.cryptoMu.Lock()
	s.activeGeneration = result.generation
	s.generations = cloneAPIKeyGenerations(result.generations)
	s.cryptoMu.Unlock()
	return nil
}

func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		resp := make(chan error, 1)
		s.stateMu.Lock()
		if s.closed {
			s.stateMu.Unlock()
			return
		}
		s.closed = true
		s.stateMu.Unlock()

		// Send closeCommand after releasing stateMu so full command queues or
		// concurrent dispatches never deadlock Close(), and bail out if the
		// actor exits before answering.
		select {
		case s.commands <- closeCommand{resp: resp}:
			select {
			case err := <-resp:
				s.closeErr = err
			case <-s.done:
				s.closeErr = nil
			}
		case <-s.done:
			s.closeErr = nil
		}
		if s.lease != nil {
			s.lease.release()
		}
	})
	return s.closeErr
}

type loadedActorState struct {
	data                     map[aggregateKey]Counters
	since                    time.Time
	lastUsed                 time.Time
	nextRequestSeq           uint64
	modelPrices              map[string]ModelPrice
	priceRevision            uint64
	priceSyncSettings        PriceSyncSettings
	lastPriceSync            *PriceSyncMetadata
	priceSavedAt             *time.Time
	dashboardPreferences     DashboardPreferences
	apiKeyCiphertexts        map[string]string
	apiKeyLabels             map[string]string
	generations              map[uint64]apikey.APIKeyCryptoGeneration
	activeGeneration         uint64
	recentThroughput         []throughputSample
	recentThroughputSince    time.Time
	recentThroughputPrunedAt time.Time
}

func (a *storeActor) initialize() error {
	now := time.Now().UTC()
	var loaded loadedActorState
	if err := a.db.Update(func(tx *bolt.Tx) error {
		meta, err := tx.CreateBucketIfNotExists(metaBucket)
		if err != nil {
			return err
		}
		hours, err := tx.CreateBucketIfNotExists(hoursBucket)
		if err != nil {
			return err
		}
		requests, err := tx.CreateBucketIfNotExists(requestsBucket)
		if err != nil {
			return err
		}
		version := decodeUint64(meta.Get(schemaKey))
		if version > persistenceSchemaVersion {
			return fmt.Errorf("unsupported database schema version %d", version)
		}
		if err := migratePriceMetadata(meta, version); err != nil {
			return err
		}
		var since time.Time
		if raw := meta.Get(sinceKey); len(raw) == 8 {
			since = time.Unix(0, decodeInt64(raw)).UTC()
		} else {
			since = now
		}
		cutoff := retentionCutoff(a.config, now)
		cutoffTime := time.Unix(cutoff, 0).UTC()
		if cutoffTime.After(since) {
			since = cutoffTime
		}
		if err := meta.Put(sinceKey, encodeInt64(since.UnixNano())); err != nil {
			return err
		}
		collectPrunedRefs := len(meta.Get(apiKeyLabelsKey)) > 0
		var fallbackGeneration uint64
		if version < 8 {
			fallbackGeneration = 1
		}
		_, prunedHourRefs, err := pruneHoursBucket(hours, cutoff, collectPrunedRefs, fallbackGeneration)
		if err != nil {
			return err
		}
		_, prunedRequestRefs, err := pruneRequestsBucket(requests, time.Unix(cutoff, 0).UTC().UnixNano(), collectPrunedRefs, fallbackGeneration)
		if err != nil {
			return err
		}
		prunedRefs := mergeStringSets(prunedHourRefs, prunedRequestRefs)
		if err := migrateUsageSources(hours, requests, version); err != nil {
			return err
		}
		if err := migrateAPIKeyCryptoSchema(meta, hours, requests, version, now); err != nil {
			return err
		}
		if err := migrateCanonicalV10(hours, requests, version); err != nil {
			return err
		}
		loadedGenerations, loadErr := loadAPIKeyGenerations(meta)
		if loadErr != nil {
			return loadErr
		}
		if _, _, activateErr := activateAPIKeyGeneration(meta, loadedGenerations, a.crypto, now); activateErr != nil {
			return activateErr
		}
		if err := meta.Put(schemaKey, encodeUint64(persistenceSchemaVersion)); err != nil {
			return err
		}
		// Validate persisted records against pre-activation generations so a
		// newly created generation cannot adopt dangling references already on
		// disk, and drop orphan labels only for references actually removed by
		// startup retention pruning.
		state, err := loadActorStateFromTx(tx, a.crypto, loadedGenerations, prunedRefs)
		if err != nil {
			return err
		}
		loaded = state
		return nil
	}); err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}
	a.applyLoadedState(loaded)
	return nil
}

// reload loads actor state from the current database handle without creating
// buckets, migrating schema, or mutating on-disk data.
func (a *storeActor) reload() error {
	var loaded loadedActorState
	err := a.db.View(func(tx *bolt.Tx) error {
		state, err := loadActorStateFromTx(tx, a.crypto, nil, nil)
		if err != nil {
			return err
		}
		loaded = state
		return nil
	})
	if err != nil {
		return err
	}
	a.applyLoadedState(loaded)
	return nil
}

func (a *storeActor) applyLoadedState(state loadedActorState) {
	a.data = state.data
	a.dirty = make(map[aggregateKey]struct{})
	a.pending = 0
	a.pendingRequests = nil
	a.lastFlushErr = nil
	a.lastPruneAt = time.Time{}
	a.since = state.since
	a.lastUsed = state.lastUsed
	a.nextRequestSeq = state.nextRequestSeq
	a.modelPrices = state.modelPrices
	a.priceRevision = state.priceRevision
	a.priceSyncSettings = state.priceSyncSettings
	a.lastPriceSync = state.lastPriceSync
	a.priceSavedAt = state.priceSavedAt
	a.dashboardPreferences = state.dashboardPreferences
	a.apiKeyCiphertexts = state.apiKeyCiphertexts
	a.apiKeyLabels = state.apiKeyLabels
	a.generations = state.generations
	a.activeGeneration = state.activeGeneration
	a.recentThroughput = state.recentThroughput
	a.recentThroughputSince = state.recentThroughputSince
	a.recentThroughputPrunedAt = state.recentThroughputPrunedAt
	// A reloaded book is a different book even when its revision number
	// happens to match the previous one.
	a.entryVersionsCache = nil
}

// loadActorStateFromTx loads and validates persisted metadata, minute
// aggregates, and API key references in a single transaction pass.
//
// When allowedGenerations is non-nil (during initialize), persisted records are
// validated against that pre-activation generation map instead of the newly
// persisted map. Requests are decoded into requestAPIKeyFields to validate JSON
// syntax and API key metadata without unmarshaling full payloads across the full
// retention window on startup; full details are decoded for the trailing 6-minute
// tail to warm the real-time throughput window, when a legacy mixed bucket needs
// its display projection reconstructed, during backup restore, and when reading
// request pages.
//
// When an API key label has no remaining data in hours or requests, it is
// pruned from meta only if its reference appears in prunedRefs (a writable
// transaction after retention pruning); otherwise an error is returned.
func loadActorStateFromTx(tx *bolt.Tx, crypto apikey.CryptoContext, allowedGenerations map[uint64]apikey.APIKeyCryptoGeneration, prunedRefs map[string]struct{}) (loadedActorState, error) {
	state := loadedActorState{
		data:                 make(map[aggregateKey]Counters),
		modelPrices:          make(map[string]ModelPrice),
		priceSyncSettings:    DefaultPriceSyncSettings(),
		dashboardPreferences: defaultDashboardPreferences(),
		apiKeyCiphertexts:    make(map[string]string),
		apiKeyLabels:         make(map[string]string),
		generations:          make(map[uint64]apikey.APIKeyCryptoGeneration),
	}
	meta := tx.Bucket(metaBucket)
	hours := tx.Bucket(hoursBucket)
	requests := tx.Bucket(requestsBucket)
	if meta == nil || hours == nil || requests == nil {
		return loadedActorState{}, errors.New("database buckets are missing")
	}
	if decodeUint64(meta.Get(schemaKey)) != persistenceSchemaVersion {
		return loadedActorState{}, errors.New("database schema is not initialized")
	}
	generations, err := loadAPIKeyGenerations(meta)
	if err != nil {
		return loadedActorState{}, err
	}
	if allowedGenerations == nil {
		allowedGenerations = generations
	}
	state.generations = generations
	state.activeGeneration = findAPIKeyGeneration(generations, crypto)
	state.since = time.Unix(0, decodeInt64(meta.Get(sinceKey))).UTC()
	state.nextRequestSeq = decodeUint64(meta.Get(requestSequenceKey))
	if raw := meta.Get(modelPricesKey); len(raw) > 0 {
		var stored map[string]ModelPrice
		if err := json.Unmarshal(raw, &stored); err != nil {
			return loadedActorState{}, fmt.Errorf("decode model prices: %w", err)
		}
		// Books written before the merge result was checked may exceed the entry
		// limit; they stay readable (and can be reduced through the normal save
		// path) while every entry is still validated.
		normalized, err := normalizeModelPricesUnbounded(stored)
		if err != nil {
			return loadedActorState{}, fmt.Errorf("validate model prices: %w", err)
		}
		state.modelPrices = normalized
	}
	if raw := meta.Get(dashboardPreferencesKey); len(raw) > 0 {
		var stored DashboardPreferences
		if err := json.Unmarshal(raw, &stored); err != nil {
			fmt.Fprintf(os.Stderr, "tokens-statistic: stored dashboard preferences are unreadable, using defaults: %v\n", err)
		} else if normalized, err := NormalizeDashboardPreferences(stored); err != nil {
			fmt.Fprintf(os.Stderr, "tokens-statistic: stored dashboard preferences are unsupported, using defaults: %v\n", err)
		} else {
			state.dashboardPreferences = migrateLegacyTokenDisplayMode(normalized)
		}
	}
	if raw := meta.Get(apiKeyLabelsKey); len(raw) > 0 {
		var labels map[string]string
		if err := json.Unmarshal(raw, &labels); err != nil {
			return loadedActorState{}, fmt.Errorf("decode API key labels: %w", err)
		}
		if err := validateAPIKeyLabels(labels); err != nil {
			return loadedActorState{}, fmt.Errorf("validate API key labels: %w", err)
		}
		state.apiKeyLabels = cloneStringMap(labels)
	}
	state.priceRevision = decodeUint64(meta.Get(modelPriceRevisionKey))
	if state.priceRevision == 0 && len(state.modelPrices) > 0 {
		state.priceRevision = 1
	}
	if raw := meta.Get(modelPriceSettingsKey); len(raw) > 0 {
		var stored PriceSyncSettings
		if err := json.Unmarshal(raw, &stored); err != nil {
			return loadedActorState{}, fmt.Errorf("decode model price sync settings: %w", err)
		}
		normalized, err := NormalizePriceSyncSettings(stored)
		if err != nil {
			return loadedActorState{}, fmt.Errorf("validate model price sync settings: %w", err)
		}
		state.priceSyncSettings = normalized
	}
	if raw := meta.Get(modelPriceLastSyncKey); len(raw) > 0 {
		var stored PriceSyncMetadata
		if err := json.Unmarshal(raw, &stored); err != nil {
			return loadedActorState{}, fmt.Errorf("decode model price last sync: %w", err)
		}
		state.lastPriceSync = &stored
	}
	if raw := meta.Get(modelPriceSavedAtKey); len(raw) > 0 {
		var stored time.Time
		if err := json.Unmarshal(raw, &stored); err != nil {
			return loadedActorState{}, fmt.Errorf("decode model price saved at: %w", err)
		}
		state.priceSavedAt = &stored
	}
	if raw := meta.Get(lastUsedKey); len(raw) > 0 {
		state.lastUsed = time.Unix(0, decodeInt64(raw)).UTC()
	}

	retainedHashes := make(map[string]struct{})
	if err := hours.ForEach(func(hourKey, value []byte) error {
		if value != nil {
			return nil
		}
		hourBucket := hours.Bucket(hourKey)
		if hourBucket == nil {
			return nil
		}
		hour := decodeInt64(hourKey)
		return hourBucket.ForEach(func(dimensionKey, counterValue []byte) error {
			var dimensions Dimensions
			if err := json.Unmarshal(dimensionKey, &dimensions); err != nil {
				return fmt.Errorf("decode dimensions: %w", err)
			}
			if err := validateAPIKeyReferenceFields(dimensions.APIKey, dimensions.APIKeyHash, dimensions.APIKeyGeneration, allowedGenerations); err != nil {
				return err
			}
			var counters Counters
			if err := json.Unmarshal(counterValue, &counters); err != nil {
				return fmt.Errorf("decode counters: %w", err)
			}
			state.data[aggregateKey{Hour: hour, Dimensions: dimensions}] = counters
			if ref := apikey.Ref(dimensions.APIKeyGeneration, dimensions.APIKeyHash); ref != "" {
				retainedHashes[ref] = struct{}{}
			}
			return nil
		})
	}); err != nil {
		return loadedActorState{}, err
	}
	if err := requests.ForEach(func(key, value []byte) error {
		if len(key) != 16 {
			return fmt.Errorf("invalid request key length %d", len(key))
		}
		if value == nil {
			return errors.New("request bucket contains nested bucket")
		}
		var request requestAPIKeyFields
		if err := json.Unmarshal(value, &request); err != nil {
			return fmt.Errorf("decode request detail: %w", err)
		}
		if err := validateAPIKeyReferenceFields(request.APIKey, request.APIKeyHash, request.APIKeyGeneration, allowedGenerations); err != nil {
			return err
		}
		ref := apikey.Ref(request.APIKeyGeneration, request.APIKeyHash)
		if ref != "" && request.APIKey != "" {
			state.apiKeyCiphertexts[ref] = request.APIKey
		}
		if ref != "" {
			retainedHashes[ref] = struct{}{}
		}
		return nil
	}); err != nil {
		return loadedActorState{}, err
	}
	prunedLabels := false
	if err := backfillDisplayTokens(tx, state.data); err != nil {
		return loadedActorState{}, fmt.Errorf("restore display token totals: %w", err)
	}
	throughputNow := time.Now().UTC()
	state.recentThroughput, state.recentThroughputSince = loadRecentThroughputFromBucket(requests, throughputNow)
	state.recentThroughputPrunedAt = throughputNow
	for ref := range state.apiKeyLabels {
		if _, retained := retainedHashes[ref]; retained {
			continue
		}
		if _, pruned := prunedRefs[ref]; pruned {
			delete(state.apiKeyLabels, ref)
			prunedLabels = true
			continue
		}
		return loadedActorState{}, fmt.Errorf("API key label references data outside retention: %s", ref)
	}
	if prunedLabels {
		if len(state.apiKeyLabels) == 0 {
			if err := meta.Delete(apiKeyLabelsKey); err != nil {
				return loadedActorState{}, err
			}
		} else {
			encoded, err := json.Marshal(state.apiKeyLabels)
			if err != nil {
				return loadedActorState{}, err
			}
			if err := meta.Put(apiKeyLabelsKey, encoded); err != nil {
				return loadedActorState{}, err
			}
		}
	}
	return state, nil
}

func (a *storeActor) reconfigure(config config.Config, crypto apikey.CryptoContext) error {
	if config.DataPath != a.config.DataPath {
		return errors.New("data_path changes require opening a new store")
	}
	if err := a.flush(time.Now().UTC()); err != nil {
		a.lastFlushErr = err
		return err
	}
	previous := a.config
	previousCrypto := a.crypto
	previousPrune := a.lastPruneAt
	a.config = config
	a.crypto = crypto
	a.lastPruneAt = time.Time{}
	var generations map[uint64]apikey.APIKeyCryptoGeneration
	var generation uint64
	if err := a.db.Update(func(tx *bolt.Tx) error {
		meta := tx.Bucket(metaBucket)
		if meta == nil {
			return errors.New("metadata bucket is missing")
		}
		var err error
		generation, generations, err = activateAPIKeyGeneration(meta, a.generations, crypto, time.Now().UTC())
		return err
	}); err != nil {
		a.config = previous
		a.crypto = previousCrypto
		a.lastPruneAt = previousPrune
		a.lastFlushErr = err
		return err
	}
	a.generations = generations
	a.activeGeneration = generation
	a.lastFlushErr = nil
	a.costGeneration++
	return nil
}

// reset clears the statistics and re-initializes the API key crypto state in
// one database transaction. The in-memory state is only replaced after that
// transaction committed, so a failure anywhere in it (including the crypto
// generation initialization) leaves the database and the live state untouched
// instead of reporting a failed reset over an already-cleared database.
func (a *storeActor) reset() error {
	now := time.Now().UTC()
	var generation uint64
	var generations map[uint64]apikey.APIKeyCryptoGeneration
	if err := a.db.Update(func(tx *bolt.Tx) error {
		if err := tx.DeleteBucket(hoursBucket); err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
			return err
		}
		if _, err := tx.CreateBucket(hoursBucket); err != nil {
			return err
		}
		if err := tx.DeleteBucket(requestsBucket); err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
			return err
		}
		if _, err := tx.CreateBucket(requestsBucket); err != nil {
			return err
		}
		meta := tx.Bucket(metaBucket)
		if meta == nil {
			return errors.New("metadata bucket is missing")
		}
		if err := meta.Put(sinceKey, encodeInt64(now.UnixNano())); err != nil {
			return err
		}
		if err := meta.Put(requestSequenceKey, encodeUint64(0)); err != nil {
			return err
		}
		if err := meta.Delete(cryptoKeyIDKey); err != nil {
			return err
		}
		if err := meta.Delete(apiKeyHashVersionKey); err != nil {
			return err
		}
		if err := meta.Delete(apiKeyGenerationsKey); err != nil {
			return err
		}
		if err := meta.Delete(apiKeyNextGenerationKey); err != nil {
			return err
		}
		if err := meta.Delete(apiKeyLabelsKey); err != nil {
			return err
		}
		if err := meta.Delete(lastUsedKey); err != nil {
			return err
		}
		if a.resetGenerationHook != nil {
			if err := a.resetGenerationHook(); err != nil {
				return err
			}
		}
		var err error
		// Generation metadata was just removed, so activation initializes a fresh
		// empty generation set within the same transaction.
		generation, generations, err = activateAPIKeyGeneration(meta, make(map[uint64]apikey.APIKeyCryptoGeneration), a.crypto, now)
		return err
	}); err != nil {
		return fmt.Errorf("reset database: %w", err)
	}
	a.data = make(map[aggregateKey]Counters)
	a.dirty = make(map[aggregateKey]struct{})
	a.pending = 0
	a.pendingRequests = nil
	a.nextRequestSeq = 0
	a.lastFlushErr = nil
	a.since = now
	a.lastUsed = time.Time{}
	a.apiKeyCiphertexts = make(map[string]string)
	a.apiKeyLabels = make(map[string]string)
	a.generations = generations
	a.activeGeneration = generation
	a.recentThroughput = nil
	a.recentThroughputSince = now.Add(-throughputMemoryRetention)
	a.recentThroughputPrunedAt = now
	a.costGeneration++
	return nil
}
