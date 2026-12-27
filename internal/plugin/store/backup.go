package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/config"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	bolt "go.etcd.io/bbolt"
)

const MaxDatabaseBackupBytes = 64 << 20

type backupCommand struct{ resp chan backupResult }
type backupResult struct {
	data []byte
	err  error
}

type restoreCommand struct {
	backup        []byte
	expectedEpoch string
	resp          chan restoreResult
}
type restoreResult struct {
	db          *bolt.DB
	generation  uint64
	generations map[uint64]apikey.APIKeyCryptoGeneration
	// epoch is the instance identifier in effect once the command finished:
	// a new one after a successful restore, the unchanged one after a failure
	// that fell back to the still-valid original database.
	epoch string
	err   error
}

// limitedBuffer rejects WriteTo output once it exceeds MaxDatabaseBackupBytes.
type limitedBuffer struct {
	buf []byte
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.max > 0 && len(b.buf)+len(p) > b.max {
		return 0, fmt.Errorf("database backup exceeds %d bytes", b.max)
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (s *Store) Backup() ([]byte, error) {
	result, err := requestStore(s, func(resp chan backupResult) any {
		return backupCommand{resp: resp}
	})
	if err != nil {
		return nil, err
	}
	return result.data, result.err
}

// RestoreBackup replaces the live database with a previously exported backup while
// keeping the store actor and handover lease alive. stateMu serializes handle
// replacement; pinned readers finish before the replaced database can close.
// expectedEpoch must be the epoch the caller read before choosing to restore:
// it retires restores confirmed on a page that predates another restore,
// reset, or reopen. A successful restore installs a new epoch.
func (s *Store) RestoreBackup(backup []byte, expectedEpoch string) error {
	if len(backup) == 0 {
		return errs.WithStatus(400, "backup body must not be empty")
	}
	if len(backup) > MaxDatabaseBackupBytes {
		return errs.WithStatus(413, "backup body exceeds %d bytes", MaxDatabaseBackupBytes)
	}

	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.closed {
		return ErrStoreClosed
	}

	resp := make(chan restoreResult, 1)
	cmd := restoreCommand{backup: append([]byte(nil), backup...), expectedEpoch: expectedEpoch, resp: resp}
	select {
	case <-s.done:
		return s.terminalFailure()
	case s.commands <- cmd:
	}
	result, err := waitResponse(s, resp)
	if err != nil {
		return err
	}
	// Only a restore that replaced the database, or that failed late and fell
	// back to a reopened handle, changed what the store holds. A restore that
	// was refused before anything was touched leaves the handle, the instance,
	// and the cached costs of the unchanged database alone.
	if result.db != nil && (result.err == nil || result.db != s.db) {
		s.db = result.db
		s.cryptoMu.Lock()
		s.activeGeneration = result.generation
		s.generations = cloneAPIKeyGenerations(result.generations)
		s.cryptoMu.Unlock()
		s.setEpoch(result.epoch)
		s.costMu.Lock()
		s.costCache = make(map[costCacheKey]CostResponse)
		s.costOrder = nil
		s.costFlights = make(map[costCacheKey]*costFlight)
		s.costMu.Unlock()
	}
	return result.err
}

func isDatabaseLockContention(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, bolt.ErrTimeout) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		// ERROR_SHARING_VIOLATION (32) / ERROR_LOCK_VIOLATION (33) on Windows,
		// plus common Unix lock errors when probing a live bbolt handle.
		return errno == 32 || errno == 33 || errno == syscall.EAGAIN || errno == syscall.EACCES
	}
	return false
}

func recoverInterruptedRestore(dataPath string) (bool, error) {
	rollbackPath := dataPath + ".rollback"
	rollbackInfo, err := os.Stat(rollbackPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat restore rollback database: %w", err)
	}
	if rollbackInfo.IsDir() {
		return false, fmt.Errorf("restore rollback path is a directory: %s", rollbackPath)
	}

	liveInfo, err := os.Stat(dataPath)
	switch {
	case errors.Is(err, os.ErrNotExist), err == nil && !liveInfo.IsDir() && liveInfo.Size() == 0:
		if validateErr := validateDatabaseFile(rollbackPath, true); validateErr != nil {
			return false, fmt.Errorf("validate restore rollback database: %w", validateErr)
		}
		if err == nil {
			if removeErr := os.Remove(dataPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				return false, fmt.Errorf("remove empty live database before rollback recovery: %w", removeErr)
			}
		}
		if renameErr := os.Rename(rollbackPath, dataPath); renameErr != nil {
			return false, fmt.Errorf("recover restore rollback database: %w", renameErr)
		}
		_ = syncDir(filepath.Dir(dataPath))
		fmt.Fprintln(os.Stderr, "tokens-statistic: recovered database from interrupted restore rollback")
		return false, nil
	case err != nil:
		return false, fmt.Errorf("stat live database during restore recovery: %w", err)
	default:
		// Never drop the rollback file merely because a non-empty live file
		// exists: verify the live database is actually valid first. If another
		// instance holds the flock right now, defer cleanup until Open acquires
		// and initializes the database cleanly.
		liveErr := validateDatabaseFile(dataPath, true)
		if liveErr == nil {
			if removeErr := os.Remove(rollbackPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				return false, fmt.Errorf("remove stale restore rollback database: %w", removeErr)
			}
			return false, nil
		}
		if isDatabaseLockContention(liveErr) {
			return true, nil
		}
		if rollbackErr := validateDatabaseFile(rollbackPath, true); rollbackErr != nil {
			return false, fmt.Errorf("live database is invalid (%w) and rollback database is unusable (%v)", liveErr, rollbackErr)
		}
		corruptPath := dataPath + ".corrupt"
		_ = os.Remove(corruptPath)
		if renameErr := os.Rename(dataPath, corruptPath); renameErr != nil {
			return false, fmt.Errorf("quarantine corrupt live database (%w): %v", liveErr, renameErr)
		}
		if renameErr := os.Rename(rollbackPath, dataPath); renameErr != nil {
			_ = os.Rename(corruptPath, dataPath)
			return false, fmt.Errorf("promote rollback database over corrupt live database: %w", renameErr)
		}
		_ = syncDir(filepath.Dir(dataPath))
		fmt.Fprintln(os.Stderr, "tokens-statistic: recovered rollback database over corrupt live file")
		return false, nil
	}
}

func ValidateRestoreDatabase(path string) error {
	return validateDatabaseFile(path, false)
}

func validateDatabaseFile(path string, allowOlderSchema bool) error {
	db, err := bolt.Open(path, 0o600, &bolt.Options{ReadOnly: true, Timeout: storeOpenProbeTimeout})
	if err != nil {
		return fmt.Errorf("open staged restore database: %w", err)
	}
	defer db.Close()

	return db.View(func(tx *bolt.Tx) error {
		var firstErr error
		for checkErr := range tx.Check() {
			if checkErr != nil && firstErr == nil {
				firstErr = checkErr
			}
		}
		if firstErr != nil {
			return fmt.Errorf("database integrity check failed: %w", firstErr)
		}
		meta := tx.Bucket(metaBucket)
		hours := tx.Bucket(hoursBucket)
		requests := tx.Bucket(requestsBucket)
		if meta == nil || hours == nil || requests == nil {
			return errors.New("database buckets are missing")
		}
		version := decodeUint64(meta.Get(schemaKey))
		if allowOlderSchema {
			if version > persistenceSchemaVersion {
				return fmt.Errorf("unsupported restore schema version %d", version)
			}
		} else if version != persistenceSchemaVersion {
			return fmt.Errorf("unsupported restore schema version %d", version)
		}
		generations, err := loadAPIKeyGenerations(meta)
		if err != nil {
			return err
		}
		if raw := meta.Get(sinceKey); len(raw) != 0 && len(raw) != 8 {
			return errors.New("invalid since metadata")
		}
		if raw := meta.Get(lastUsedKey); len(raw) != 0 && len(raw) != 8 {
			return errors.New("invalid last_used metadata")
		}
		if raw := meta.Get(requestSequenceKey); len(raw) != 0 && len(raw) != 8 {
			return errors.New("invalid request sequence metadata")
		}
		if raw := meta.Get(modelPriceRevisionKey); len(raw) != 0 && len(raw) != 8 {
			return errors.New("invalid model price revision metadata")
		}
		if raw := meta.Get(modelPricesKey); len(raw) > 0 {
			var stored map[string]ModelPrice
			if err := json.Unmarshal(raw, &stored); err != nil {
				return fmt.Errorf("decode model prices: %w", err)
			}
			// A legacy over-limit book must remain restorable; entry validity is
			// still enforced entry by entry.
			if _, err := normalizeModelPricesUnbounded(stored); err != nil {
				return fmt.Errorf("validate model prices: %w", err)
			}
		}
		if raw := meta.Get(modelPriceSettingsKey); len(raw) > 0 {
			var stored PriceSyncSettings
			if err := json.Unmarshal(raw, &stored); err != nil {
				return fmt.Errorf("decode model price sync settings: %w", err)
			}
			if _, err := NormalizePriceSyncSettings(stored); err != nil {
				return fmt.Errorf("validate model price sync settings: %w", err)
			}
		}
		if raw := meta.Get(modelPriceLastSyncKey); len(raw) > 0 {
			var stored PriceSyncMetadata
			if err := json.Unmarshal(raw, &stored); err != nil {
				return fmt.Errorf("decode model price last sync: %w", err)
			}
		}
		if raw := meta.Get(dashboardPreferencesKey); len(raw) > 0 {
			var stored DashboardPreferences
			if err := json.Unmarshal(raw, &stored); err != nil {
				return fmt.Errorf("decode dashboard preferences: %w", err)
			}
			if _, err := NormalizeDashboardPreferences(stored); err != nil {
				return fmt.Errorf("validate dashboard preferences: %w", err)
			}
		}
		var labels map[string]string
		if raw := meta.Get(apiKeyLabelsKey); len(raw) > 0 {
			if err := json.Unmarshal(raw, &labels); err != nil {
				return fmt.Errorf("decode API key labels: %w", err)
			}
			if err := validateAPIKeyLabels(labels); err != nil {
				return fmt.Errorf("validate API key labels: %w", err)
			}
		}
		var retained map[string]struct{}
		if len(labels) > 0 {
			retained = make(map[string]struct{})
		}
		if err := hours.ForEach(func(hourKey, value []byte) error {
			if value != nil {
				return nil
			}
			hour := hours.Bucket(hourKey)
			if hour == nil {
				return nil
			}
			return hour.ForEach(func(key, value []byte) error {
				if value == nil {
					return nil
				}
				var dimensions Dimensions
				if err := json.Unmarshal(key, &dimensions); err != nil {
					return fmt.Errorf("decode dimensions while validating API key generation: %w", err)
				}
				if err := validateAPIKeyReferenceFields(dimensions.APIKey, dimensions.APIKeyHash, dimensions.APIKeyGeneration, generations); err != nil {
					return err
				}
				if retained != nil {
					if ref := apikey.Ref(dimensions.APIKeyGeneration, dimensions.APIKeyHash); ref != "" {
						retained[ref] = struct{}{}
					}
				}
				return nil
			})
		}); err != nil {
			return err
		}
		if err := requests.ForEach(func(key, value []byte) error {
			if len(key) != 16 {
				return fmt.Errorf("invalid request key length %d", len(key))
			}
			if value == nil {
				return errors.New("request bucket contains nested bucket")
			}
			var detail RequestDetail
			if err := json.Unmarshal(value, &detail); err != nil {
				return fmt.Errorf("decode request detail: %w", err)
			}
			if err := validateAPIKeyReferenceFields(detail.APIKey, detail.APIKeyHash, detail.APIKeyGeneration, generations); err != nil {
				return err
			}
			if retained != nil {
				if ref := apikey.Ref(detail.APIKeyGeneration, detail.APIKeyHash); ref != "" {
					retained[ref] = struct{}{}
				}
			}
			return nil
		}); err != nil {
			return err
		}
		for hash := range labels {
			if _, ok := retained[hash]; !ok {
				return fmt.Errorf("API key label references data outside retention: %s", hash)
			}
		}
		return nil
	})
}

func migrateRestoreDatabase(path string, config config.Config, crypto apikey.CryptoContext) error {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: storeOpenProbeTimeout})
	if err != nil {
		return fmt.Errorf("open staged restore database for migration: %w", err)
	}
	actor := &storeActor{
		db:                   db,
		config:               config,
		crypto:               crypto,
		data:                 make(map[aggregateKey]Counters),
		dirty:                make(map[aggregateKey]struct{}),
		dashboardPreferences: defaultDashboardPreferences(),
		apiKeyCiphertexts:    make(map[string]string),
	}
	initializeErr := actor.initialize()
	syncErr := db.Sync()
	closeErr := db.Close()
	return errors.Join(initializeErr, syncErr, closeErr)
}

// syncDir fsyncs a directory so directory entries (creates/renames) become durable.
func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (a *storeActor) restoreBackup(backup []byte, expectedEpoch string) (*bolt.DB, error) {
	// Verified on the actor goroutine, serialized with every other write,
	// before anything is flushed, staged, or swapped.
	if err := a.checkStoreEpoch(expectedEpoch); err != nil {
		return a.db, err
	}
	if len(backup) == 0 {
		return a.db, errs.WithStatus(400, "backup body must not be empty")
	}
	if len(backup) > MaxDatabaseBackupBytes {
		return a.db, errs.WithStatus(413, "backup body exceeds %d bytes", MaxDatabaseBackupBytes)
	}
	if err := a.flush(time.Now().UTC()); err != nil {
		a.lastFlushErr = err
		return a.db, err
	}

	dir := filepath.Dir(a.config.DataPath)
	staged, err := os.CreateTemp(dir, "usage-restore-*.db")
	if err != nil {
		return a.db, fmt.Errorf("create staged restore database: %w", err)
	}
	stagedPath := staged.Name()
	cleanupStaged := true
	defer func() {
		if cleanupStaged {
			_ = os.Remove(stagedPath)
		}
	}()
	if _, err := staged.Write(backup); err != nil {
		_ = staged.Close()
		return a.db, fmt.Errorf("write staged restore database: %w", err)
	}
	// Persist the staged payload before validation/rename so a crash cannot leave a
	// half-written restore candidate that later renames would promote.
	if err := staged.Sync(); err != nil {
		_ = staged.Close()
		return a.db, fmt.Errorf("sync staged restore database: %w", err)
	}
	if err := staged.Close(); err != nil {
		return a.db, fmt.Errorf("close staged restore database: %w", err)
	}
	if err := migrateRestoreDatabase(stagedPath, a.config, a.crypto); err != nil {
		return a.db, errs.WithStatus(400, "invalid backup database: %v", err)
	}
	if err := ValidateRestoreDatabase(stagedPath); err != nil {
		return a.db, errs.WithStatus(400, "invalid backup database: %v", err)
	}

	livePath := a.config.DataPath
	rollbackPath := livePath + ".rollback"
	_ = os.Remove(rollbackPath)

	if err := a.db.Close(); err != nil {
		// Close failed, so the old handle is still in place: keep serving
		// from it and surface the failure to the caller.
		return a.db, fmt.Errorf("close database for restore: %w", err)
	}
	a.db = nil

	if err := os.Rename(livePath, rollbackPath); err != nil {
		return a.finishRestore(fmt.Errorf("rename live database aside: %w", err), livePath, rollbackPath)
	}

	if err := os.Rename(stagedPath, livePath); err != nil {
		cleanupStaged = false
		_ = os.Remove(stagedPath)
		restoreErr := fmt.Errorf("promote staged restore database: %w", err)
		if renameErr := os.Rename(rollbackPath, livePath); renameErr != nil {
			return a.finishRestore(errors.Join(restoreErr, renameErr), rollbackPath, livePath)
		}
		return a.finishRestore(restoreErr, livePath, rollbackPath)
	}
	cleanupStaged = false
	// Directory fsync makes the staged→live rename durable across power loss.
	// The rename already succeeded, so treat a directory sync failure as best-effort:
	// continue opening the restored database rather than leaving the actor without a handle.
	_ = syncDir(dir)

	db, err := bolt.Open(livePath, 0o600, &bolt.Options{Timeout: storeOpenProbeTimeout})
	if err != nil {
		_ = os.Remove(livePath)
		restoreErr := fmt.Errorf("open restored database: %w", err)
		if renameErr := os.Rename(rollbackPath, livePath); renameErr != nil {
			return a.finishRestore(errors.Join(restoreErr, renameErr), rollbackPath, livePath)
		}
		return a.finishRestore(restoreErr, livePath, rollbackPath)
	}

	a.db = db
	if err := a.reload(); err != nil {
		_ = db.Close()
		a.db = nil
		_ = os.Remove(livePath)
		restoreErr := fmt.Errorf("reload restored database: %w", err)
		if renameErr := os.Rename(rollbackPath, livePath); renameErr != nil {
			return a.finishRestore(errors.Join(restoreErr, renameErr), rollbackPath, livePath)
		}
		return a.finishRestore(restoreErr, livePath, rollbackPath)
	}

	a.costGeneration++
	// The restored file is a different database instance even when it holds
	// the same revision numbers: pages and in-flight writes prepared against
	// the previous instance must not be able to write into it.
	a.rotateStoreEpoch()
	_ = os.Remove(rollbackPath)
	return db, nil
}

// reopenDatabase swaps the actor onto the database file at path, loading all
// in-memory state from it. On failure the actor is left without a handle.
func (a *storeActor) reopenDatabase(path string) (*bolt.DB, error) {
	db, openErr := bolt.Open(path, 0o600, &bolt.Options{Timeout: storeOpenProbeTimeout})
	if openErr != nil {
		return nil, openErr
	}
	a.db = db
	if reloadErr := a.reload(); reloadErr != nil {
		_ = db.Close()
		a.db = nil
		return nil, reloadErr
	}
	return db, nil
}

// finishRestore salvages a failed restore sequence: it reopens the first
// candidate file that still holds a valid database. When no candidate can be
// reopened, the actor enters a terminal state — the run loop then refuses
// every command instead of dereferencing a nil handle and crashing the host
// process.
func (a *storeActor) finishRestore(restoreErr error, candidates ...string) (*bolt.DB, error) {
	var firstErr error
	for _, path := range candidates {
		if path == "" {
			continue
		}
		// bolt.Open would happily create an empty file for a missing path;
		// only candidates that actually exist are worth reopening.
		if _, statErr := os.Stat(path); statErr != nil {
			continue
		}
		db, openErr := a.reopenDatabase(path)
		if openErr == nil {
			return db, restoreErr
		}
		if firstErr == nil {
			firstErr = openErr
		}
	}
	a.terminalErr = errs.WithStatus(http.StatusServiceUnavailable, "storage is unavailable because the previous restore failed")
	return nil, errors.Join(restoreErr, firstErr)
}
