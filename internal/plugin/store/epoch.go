package store

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
)

// errStoreEpochMismatch answers writes that were prepared against a database
// instance that is no longer the live one (it was reopened, restored, reset,
// or switched after the caller read the data the write is based on) and
// writes that do not name an instance at all.
var errStoreEpochMismatch = errs.WithCode(409, "store_epoch_mismatch", "the database was reopened, restored, or reset after this page was loaded; reload the page and retry")

// epochFallbackSeq makes the fallback epoch unique even when the system
// random source is unavailable.
var epochFallbackSeq atomic.Uint64

// newStoreEpoch returns a fresh, unpredictable identifier for the live
// database instance. It exists only in memory: backups never carry it, so
// restoring the same backup twice still yields two distinct instances and a
// page opened before the first restore can never write into the second.
func newStoreEpoch() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// Uniqueness is what protects data; keep it even without randomness.
		return fmt.Sprintf("fallback-%x-%d", time.Now().UnixNano(), epochFallbackSeq.Add(1))
	}
	return hex.EncodeToString(raw[:])
}

// StoreEpoch identifies the live database instance. Management writes must
// echo the epoch their caller read, and reads return the epoch that was
// current for the data they returned.
func (s *Store) StoreEpoch() string {
	if s == nil {
		return ""
	}
	s.epochMu.RLock()
	defer s.epochMu.RUnlock()
	return s.epoch
}

func (s *Store) setEpoch(epoch string) {
	s.epochMu.Lock()
	s.epoch = epoch
	s.epochMu.Unlock()
}

// checkStoreEpoch rejects writes prepared against another database instance.
// It runs on the actor goroutine, serialized with restore and reset, so an
// in-flight write can never land in a database that was swapped in after its
// caller read the data it is based on.
func (a *storeActor) checkStoreEpoch(expected string) error {
	if expected == "" || expected != a.storeEpoch {
		return errStoreEpochMismatch
	}
	return nil
}

// rotateStoreEpoch installs a new instance identifier. It runs after a
// successful restore, reset, or database switch and never on failure, so a
// restore that falls back to the still-valid original database keeps the
// epoch its readers hold. The change history of the entries starts over with
// the instance; a failure that falls back keeps it, because the database the
// revisions were recorded for is still the live one.
func (a *storeActor) rotateStoreEpoch() {
	a.storeEpoch = newStoreEpoch()
	a.entryChangeRev = nil
}
