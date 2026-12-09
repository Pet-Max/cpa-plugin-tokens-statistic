package plugin

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/config"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
)

func testConfig(t *testing.T) config.Config {
	t.Helper()
	return config.Config{
		DataPath:       filepath.Join(t.TempDir(), "usage.db"),
		RetentionDays:  30,
		FlushInterval:  time.Hour,
		FlushBatchSize: 100,
	}
}

func TestRuntimeSerializesConcurrentReconfigure(t *testing.T) {
	base := testConfig(t)
	runtime := &pluginRuntime{}
	request := func(retention int) []byte {
		config := []byte("db: " + filepath.ToSlash(base.DataPath) + "\nretention: " + fmt.Sprint(retention) + "\n")
		raw, _ := json.Marshal(lifecycleRequest{ConfigYAML: config, SchemaVersion: 1})
		return raw
	}
	if _, err := runtime.register(request(30)); err != nil {
		t.Fatal(err)
	}
	defer runtime.shutdown()

	var wg sync.WaitGroup
	for _, retention := range []int{7, 14, 21, 30} {
		wg.Add(1)
		go func(value int) {
			defer wg.Done()
			if _, err := runtime.reconfigure(request(value)); err != nil {
				t.Errorf("reconfigure %d: %v", value, err)
			}
		}(retention)
	}
	wg.Wait()
	runtime.mu.RLock()
	active := runtime.config.RetentionDays
	runtime.mu.RUnlock()
	if active != 7 && active != 14 && active != 21 && active != 30 {
		t.Fatalf("unexpected active retention: %d", active)
	}
}

func TestRuntimeReopensClosedStoreOnSamePathRollback(t *testing.T) {
	base := testConfig(t)
	runtime := &pluginRuntime{}
	raw, _ := json.Marshal(lifecycleRequest{
		ConfigYAML:    []byte("db: " + filepath.ToSlash(base.DataPath) + "\n"),
		SchemaVersion: 6,
	})
	if _, err := runtime.register(raw); err != nil {
		t.Fatal(err)
	}
	defer runtime.shutdown()

	runtime.mu.RLock()
	oldStore := runtime.store
	runtime.mu.RUnlock()
	if err := oldStore.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.register(raw); err != nil {
		t.Fatalf("re-register after closed store rollback failed: %v", err)
	}
	runtime.mu.RLock()
	newStore := runtime.store
	runtime.mu.RUnlock()
	if newStore == nil || newStore == oldStore || newStore.IsClosed() {
		t.Fatalf("expected fresh open store after rollback")
	}
}

func TestRuntimeDistinctLongAPIKeysProduceDistinctFingerprints(t *testing.T) {
	base := testConfig(t)
	runtime := &pluginRuntime{}
	raw, _ := json.Marshal(lifecycleRequest{
		ConfigYAML:    []byte("db: " + filepath.ToSlash(base.DataPath) + "\nsecret: test-long-secret-0123456789abcdef0123456789\n"),
		SchemaVersion: 6,
	})
	if _, err := runtime.register(raw); err != nil {
		t.Fatal(err)
	}
	defer runtime.shutdown()

	prefix := strings.Repeat("k", store.MaxDimensionRunes+20)
	keyA := prefix + "tail-A"
	keyB := prefix + "tail-B"
	for _, key := range []string{keyA, keyB} {
		payload := []byte(`{"provider":"openai","model":"gpt-5","api_key":"` + key + `","detail":{"input_tokens":10,"output_tokens":5}}`)
		if _, err := runtime.handleUsage(payload); err != nil {
			t.Fatalf("handleUsage(%q): %v", key, err)
		}
	}

	page, err := runtime.store.QueryRequests("retention", 0, 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(page.Items))
	}
	if page.Items[0].APIKeyHash == "" || page.Items[1].APIKeyHash == "" || page.Items[0].APIKeyHash == page.Items[1].APIKeyHash {
		t.Fatalf("distinct long API keys collapsed to same hash: %q vs %q", page.Items[0].APIKeyHash, page.Items[1].APIKeyHash)
	}

	oversized := []byte(`{"provider":"openai","model":"gpt-5","api_key":"` + strings.Repeat("z", store.MaxRawAPIKeyRunes+1) + `"}`)
	if _, err := runtime.handleUsage(oversized); err != nil {
		t.Fatalf("oversized identity discarded usage: %v", err)
	}
	page, err = runtime.store.QueryRequests("retention", 0, 10, "")
	if err != nil || len(page.Items) != 3 {
		t.Fatalf("oversized identity usage missing: %+v, %v", page, err)
	}
	if page.Items[0].APIKeyHash != "" || page.Items[0].APIKeyStatus != "identity_missing" {
		t.Fatalf("oversized identity must be unavailable, without a truncated fingerprint: %+v", page.Items[0])
	}
}

func TestRuntimeReconfigureClosedStoreAfterInitialCheck(t *testing.T) {
	cfg := testConfig(t)
	st, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pr := &pluginRuntime{store: st, config: cfg}
	// The read lock lets applyConfig inspect the store, then holds its write lock
	// pending while the store closes. TryRLock observes that pending writer.
	pr.mu.RLock()
	locked := true
	defer func() {
		if locked {
			pr.mu.RUnlock()
		}
		_ = st.Close()
	}()
	done := make(chan error, 1)
	go func() { done <- pr.applyConfig(cfg) }()
	deadline := time.Now().Add(3 * time.Second)
	for pr.mu.TryRLock() {
		pr.mu.RUnlock()
		if time.Now().After(deadline) {
			t.Fatal("reconfiguration did not reach the write lock")
		}
		runtime.Gosched()
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	pr.mu.RUnlock()
	locked = false
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reconfiguration retained the runtime lock on the closed-store fallback")
	}
	if pr.store == st || pr.store.IsClosed() {
		t.Fatal("closed store was not replaced")
	}
	if err := pr.shutdown(); err != nil {
		t.Fatal(err)
	}
}
