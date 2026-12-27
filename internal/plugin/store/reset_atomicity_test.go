package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/config"
)

// openTestActor builds the actor exactly like OpenWithCrypto does and hands it
// to the test directly, so actor-level operations can be exercised
// synchronously with fault injection.
func openTestActor(t *testing.T, cfg config.Config) *storeActor {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(cfg.DataPath), 0o700); err != nil {
		t.Fatal(err)
	}
	crypto, err := apikey.DeriveCryptoContext(cfg.APIKeySecret)
	if err != nil {
		t.Fatal(err)
	}
	db, lease, err := openStoreDatabase(cfg.DataPath)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	actor := &storeActor{
		db:                   db,
		config:               cfg,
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
		t.Fatalf("initialize database: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		lease.release()
	})
	return actor
}

// resetFixture records two keyed requests plus a label and flushes them, so a
// reset attempt has statistics, request sequence, ciphertexts, a label, and a
// crypto generation at stake.
func resetFixture(t *testing.T, actor *storeActor) (generation uint64, ref string) {
	t.Helper()
	generation = actor.activeGeneration
	ref = apikey.Ref(generation, apikey.Fingerprint("identity-test-key", actor.crypto.IndexKey))
	for _, model := range []string{"original", "second"} {
		usage := encryptedUsageForGeneration(t, actor.crypto, generation, "identity-test-key", model, 7)
		if err := actor.record(usage); err != nil {
			t.Fatalf("record %s: %v", model, err)
		}
	}
	if err := actor.setAPIKeyLabel(ref, "team-a"); err != nil {
		t.Fatalf("set label: %v", err)
	}
	if err := actor.flush(time.Now().UTC()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if len(actor.data) != 2 || actor.nextRequestSeq != 2 || len(actor.apiKeyLabels) != 1 || len(actor.apiKeyCiphertexts) != 1 {
		t.Fatalf("fixture state: data=%d seq=%d labels=%d ciphertexts=%d", len(actor.data), actor.nextRequestSeq, len(actor.apiKeyLabels), len(actor.apiKeyCiphertexts))
	}
	return generation, ref
}

// A reset that fails while re-initializing the crypto generation must not
// leave the database cleared: statistics, request sequence, key state, and
// generation all have to survive together with the reported failure.
func TestResetKeepsStatisticsWhenGenerationActivationFails(t *testing.T) {
	cfg := testConfig(t)
	cfg.APIKeySecret = strings.Repeat("a", 32)
	actor := openTestActor(t, cfg)
	generation, ref := resetFixture(t, actor)

	actor.resetGenerationHook = func() error { return errors.New("injected crypto generation failure") }
	err := actor.reset()
	if err == nil || !strings.Contains(err.Error(), "injected crypto generation failure") {
		t.Fatalf("reset must report the injected failure, got %v", err)
	}
	if len(actor.data) != 2 {
		t.Fatalf("reset reported failure but %d statistics aggregates remain in memory", len(actor.data))
	}
	if actor.nextRequestSeq != 2 || actor.activeGeneration != generation || len(actor.apiKeyLabels) != 1 || actor.apiKeyLabels[ref] != "team-a" || len(actor.apiKeyCiphertexts) != 1 {
		t.Fatalf("in-memory state changed after a failed reset: seq=%d generation=%d labels=%v ciphertexts=%d", actor.nextRequestSeq, actor.activeGeneration, actor.apiKeyLabels, len(actor.apiKeyCiphertexts))
	}
	if _, exists := actor.generations[generation]; !exists {
		t.Fatalf("crypto generation %d was dropped by a failed reset", generation)
	}
	// The same holds for what is actually stored on disk.
	if err := actor.reload(); err != nil {
		t.Fatalf("reload after failed reset: %v", err)
	}
	if len(actor.data) != 2 || actor.nextRequestSeq != 2 || len(actor.apiKeyLabels) != 1 || len(actor.apiKeyCiphertexts) != 1 {
		t.Fatalf("failed reset changed the stored state: data=%d seq=%d labels=%d ciphertexts=%d", len(actor.data), actor.nextRequestSeq, len(actor.apiKeyLabels), len(actor.apiKeyCiphertexts))
	}
	if _, exists := actor.generations[generation]; !exists || actor.activeGeneration != generation {
		t.Fatalf("stored generation state changed after a failed reset: active=%d generations=%v", actor.activeGeneration, actor.generations)
	}

	// Without the fault the same reset completes and clears everything at once.
	actor.resetGenerationHook = nil
	if err := actor.reset(); err != nil {
		t.Fatalf("reset after the fault was removed: %v", err)
	}
	if len(actor.data) != 0 || actor.nextRequestSeq != 0 || len(actor.apiKeyLabels) != 0 || len(actor.apiKeyCiphertexts) != 0 {
		t.Fatalf("successful reset left state behind: data=%d seq=%d labels=%d ciphertexts=%d", len(actor.data), actor.nextRequestSeq, len(actor.apiKeyLabels), len(actor.apiKeyCiphertexts))
	}
	if actor.activeGeneration == 0 || len(actor.generations) != 1 {
		t.Fatalf("successful reset must activate exactly one fresh generation: active=%d generations=%v", actor.activeGeneration, actor.generations)
	}
	if err := actor.reload(); err != nil {
		t.Fatalf("reload after successful reset: %v", err)
	}
	if len(actor.data) != 0 || len(actor.apiKeyLabels) != 0 || actor.activeGeneration == 0 {
		t.Fatalf("successful reset was not persisted: data=%d labels=%d active=%d", len(actor.data), len(actor.apiKeyLabels), actor.activeGeneration)
	}
}

// A reset whose database transaction itself fails must report the error and
// keep the live state, exactly like a failed generation initialization.
func TestResetKeepsStatisticsWhenTransactionFails(t *testing.T) {
	cfg := testConfig(t)
	cfg.APIKeySecret = strings.Repeat("a", 32)
	actor := openTestActor(t, cfg)
	resetFixture(t, actor)
	if err := actor.db.Close(); err != nil {
		t.Fatalf("close database handle to force a transaction failure: %v", err)
	}
	if err := actor.reset(); err == nil {
		t.Fatal("reset must fail when its database transaction cannot run")
	}
	if len(actor.data) != 2 || actor.nextRequestSeq != 2 || len(actor.apiKeyLabels) != 1 {
		t.Fatalf("failed transaction changed the live state: data=%d seq=%d labels=%d", len(actor.data), actor.nextRequestSeq, len(actor.apiKeyLabels))
	}
}
