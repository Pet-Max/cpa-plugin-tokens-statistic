package store

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
	bolt "go.etcd.io/bbolt"
)

func readBoltTxID(t *testing.T, db *bolt.DB) int {
	t.Helper()
	var id int
	if err := db.View(func(tx *bolt.Tx) error {
		id = tx.ID()
		return nil
	}); err != nil {
		t.Fatalf("read tx id: %v", err)
	}
	return id
}

func TestIdleQueriesDoNotTriggerEmptyWriteTransactions(t *testing.T) {
	cfg := testConfig(t)
	cfg.RetentionDays = 30
	cfg.SyncOnRecord = true
	st, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC().Add(-time.Minute)
	if err := st.Record(Usage{
		Dimensions:  Dimensions{Provider: "openai", Model: "gpt-5.2", Source: "cli"},
		RequestedAt: now,
		LatencyNS:   uint64(time.Second),
		Counters:    Counters{Requests: 1, InputTokens: 100, OutputTokens: 50, TotalTokens: 150},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveModelPrices(map[string]ModelPrice{"gpt-5.2": {Input: 2, Output: 10}}); err != nil {
		t.Fatal(err)
	}

	// Reopen so a.lastPruneAt starts zero, exercising both the initial O(1)
	// prune probe and subsequent idle queries.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	before := readBoltTxID(t, st.db)
	for range 3 {
		if _, err := st.QueryRequests("24h", 0, 10, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := st.QueryCosts("24h"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.QueryHealthByFilter(Filter{}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := st.ObservedModels(); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Backup(); err != nil {
			t.Fatal(err)
		}
	}
	after := readBoltTxID(t, st.db)
	if after != before {
		t.Fatalf("idle queries triggered %d write transactions (txid %d -> %d)", after-before, before, after)
	}
}

func TestOpenRejectsDanglingGenerationBeforeActivatingNewSecret(t *testing.T) {
	for _, target := range []string{"hours", "requests"} {
		t.Run(target, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.APIKeySecret = strings.Repeat("k", 32)
			ctx, err := apikey.DeriveCryptoContext(cfg.APIKeySecret)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Add(-time.Minute).Truncate(time.Minute)
			fakeHash := strings.Repeat("a", 32)

			db, err := bolt.Open(cfg.DataPath, 0o600, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Update(func(tx *bolt.Tx) error {
				meta, err := tx.CreateBucket(metaBucket)
				if err != nil {
					return err
				}
				if err := meta.Put(schemaKey, encodeUint64(persistenceSchemaVersion)); err != nil {
					return err
				}
				if err := meta.Put(sinceKey, encodeInt64(now.UnixNano())); err != nil {
					return err
				}
				hours, err := tx.CreateBucket(hoursBucket)
				if err != nil {
					return err
				}
				requests, err := tx.CreateBucket(requestsBucket)
				if err != nil {
					return err
				}
				if target == "hours" {
					hb, err := hours.CreateBucket(encodeInt64(now.Unix()))
					if err != nil {
						return err
					}
					dim, _ := json.Marshal(Dimensions{Model: "m", APIKeyHash: fakeHash, APIKeyGeneration: 1})
					cnt, _ := json.Marshal(Counters{Requests: 1})
					return hb.Put(dim, cnt)
				}
				reqVal, _ := json.Marshal(RequestDetail{
					Sequence:   1,
					Time:       now,
					Dimensions: Dimensions{Model: "m", APIKeyHash: fakeHash, APIKeyGeneration: 1},
					Counters:   Counters{Requests: 1},
				})
				return requests.Put(encodeRequestKey(now.UnixNano(), 1), reqVal)
			}); err != nil {
				_ = db.Close()
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			if st, err := OpenWithCrypto(cfg, ctx); err == nil {
				_ = st.Close()
				t.Fatal("expected OpenWithCrypto to reject dangling generation 1 before activating new secret")
			} else if !strings.Contains(err.Error(), "unknown crypto generation 1") {
				t.Fatalf("unexpected error: %v", err)
			}

			// Verify initialize rolled back completely and did not persist generation 1.
			db, err = bolt.Open(cfg.DataPath, 0o600, &bolt.Options{ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := db.View(func(tx *bolt.Tx) error {
				if raw := tx.Bucket(metaBucket).Get(apiKeyGenerationsKey); len(raw) != 0 {
					t.Fatalf("failed initialize persisted generations metadata: %s", string(raw))
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestInitializePrunesOrphanLabelsForExpiredDataButRejectsCorruptOrphanLabels(t *testing.T) {
	t.Run("expired labeled key prunes cleanly on restart", func(t *testing.T) {
		cfg := testConfig(t)
		cfg.RetentionDays = 30
		cfg.SyncOnRecord = true
		cfg.APIKeySecret = strings.Repeat("p", 32)
		ctx, err := apikey.DeriveCryptoContext(cfg.APIKeySecret)
		if err != nil {
			t.Fatal(err)
		}
		st, err := OpenWithCrypto(cfg, ctx)
		if err != nil {
			t.Fatal(err)
		}
		gen, _ := st.APIKeyCryptoState()
		expiredHash := apikey.Fingerprint("sk-expired-key", ctx.IndexKey)
		expiredCipher, err := apikey.EncryptForGeneration(ctx, "sk-expired-key", expiredHash, gen)
		if err != nil {
			t.Fatal(err)
		}
		expiredRef := apikey.Ref(gen, expiredHash)

		if err := st.Record(Usage{
			RequestedAt: time.Now().UTC().Add(-48 * time.Hour),
			Dimensions: Dimensions{
				Model:            "m",
				APIKey:           expiredCipher,
				APIKeyHash:       expiredHash,
				APIKeyGeneration: gen,
			},
			Counters: Counters{Requests: 1, TotalTokens: 10},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.SetAPIKeyLabel(expiredRef, "old key", st.StoreEpoch()); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}

		// Reopen with shorter retention so startup pruning removes all data for expiredRef.
		cfg.RetentionDays = 1
		st, err = OpenWithCrypto(cfg, ctx)
		if err != nil {
			t.Fatalf("reopen after labeled key expired failed: %v", err)
		}
		labels, err := st.APIKeyLabels()
		if err != nil {
			t.Fatal(err)
		}
		if len(labels) != 0 {
			t.Fatalf("expected expired key label to be pruned on startup, got %+v", labels)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}

		// Second restart must also succeed cleanly.
		st, err = OpenWithCrypto(cfg, ctx)
		if err != nil {
			t.Fatalf("second reopen failed: %v", err)
		}
		_ = st.Close()
	})

	t.Run("corrupt orphan label without expired pruning is still rejected", func(t *testing.T) {
		cfg := testConfig(t)
		cfg.RetentionDays = 30
		cfg.SyncOnRecord = true
		cfg.APIKeySecret = strings.Repeat("q", 32)
		ctx, err := apikey.DeriveCryptoContext(cfg.APIKeySecret)
		if err != nil {
			t.Fatal(err)
		}
		st, err := OpenWithCrypto(cfg, ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}

		db, err := bolt.Open(cfg.DataPath, 0o600, nil)
		if err != nil {
			t.Fatal(err)
		}
		bogusRef := apikey.Ref(1, strings.Repeat("b", 32))
		encoded, _ := json.Marshal(map[string]string{bogusRef: "ghost"})
		if err := db.Update(func(tx *bolt.Tx) error {
			return tx.Bucket(metaBucket).Put(apiKeyLabelsKey, encoded)
		}); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}

		if st, err := OpenWithCrypto(cfg, ctx); err == nil {
			_ = st.Close()
			t.Fatal("expected OpenWithCrypto to reject corrupt orphan label")
		} else if !strings.Contains(err.Error(), "outside retention") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("expired pruning still rejects unrelated corrupt orphan label", func(t *testing.T) {
		cfg := testConfig(t)
		cfg.RetentionDays = 30
		cfg.SyncOnRecord = true
		cfg.APIKeySecret = strings.Repeat("t", 32)
		ctx, err := apikey.DeriveCryptoContext(cfg.APIKeySecret)
		if err != nil {
			t.Fatal(err)
		}
		st, err := OpenWithCrypto(cfg, ctx)
		if err != nil {
			t.Fatal(err)
		}
		gen, _ := st.APIKeyCryptoState()
		expiredHash := apikey.Fingerprint("sk-expired-mixed", ctx.IndexKey)
		expiredCipher, err := apikey.EncryptForGeneration(ctx, "sk-expired-mixed", expiredHash, gen)
		if err != nil {
			t.Fatal(err)
		}
		expiredRef := apikey.Ref(gen, expiredHash)
		if err := st.Record(Usage{
			RequestedAt: time.Now().UTC().Add(-48 * time.Hour),
			Dimensions: Dimensions{
				Model:            "m",
				APIKey:           expiredCipher,
				APIKeyHash:       expiredHash,
				APIKeyGeneration: gen,
			},
			Counters: Counters{Requests: 1, TotalTokens: 10},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.SetAPIKeyLabel(expiredRef, "expired key", st.StoreEpoch()); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}

		// Inject an unrelated bogus orphan label alongside the legitimately expired label.
		bogusRef := apikey.Ref(gen, strings.Repeat("c", 32))
		db, err := bolt.Open(cfg.DataPath, 0o600, nil)
		if err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(map[string]string{
			expiredRef: "expired key",
			bogusRef:   "corrupt ghost",
		})
		if err := db.Update(func(tx *bolt.Tx) error {
			return tx.Bucket(metaBucket).Put(apiKeyLabelsKey, encoded)
		}); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}

		cfg.RetentionDays = 1
		if st, err := OpenWithCrypto(cfg, ctx); err == nil {
			_ = st.Close()
			t.Fatal("expected OpenWithCrypto to reject unrelated corrupt orphan label even when expired data is pruned")
		} else if !strings.Contains(err.Error(), bogusRef) {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestOpenRejectsInvalidRequestKeyLength(t *testing.T) {
	cfg := testConfig(t)
	st, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := bolt.Open(cfg.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(requestsBucket).Put([]byte("short"), []byte(`{}`))
	}); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if st, err := Open(cfg); err == nil {
		_ = st.Close()
		t.Fatal("expected Open to reject invalid request key length")
	} else if !strings.Contains(err.Error(), "invalid request key length") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestHourlyPruneReconcilesActiveAndExpiredAPIKeysAndInvalidatesCostGeneration(t *testing.T) {
	cfg := testConfig(t)
	cfg.RetentionDays = 30
	cfg.SyncOnRecord = true
	cfg.APIKeySecret = strings.Repeat("r", 32)
	ctx, err := apikey.DeriveCryptoContext(cfg.APIKeySecret)
	if err != nil {
		t.Fatal(err)
	}
	st, err := OpenWithCrypto(cfg, ctx)
	if err != nil {
		t.Fatal(err)
	}
	gen, _ := st.APIKeyCryptoState()

	activeHash := apikey.Fingerprint("sk-active-key", ctx.IndexKey)
	activeCipherOld, _ := apikey.EncryptForGeneration(ctx, "sk-active-key", activeHash, gen)
	activeCipherNew, _ := apikey.EncryptForGeneration(ctx, "sk-active-key", activeHash, gen)
	activeRef := apikey.Ref(gen, activeHash)

	expiredHash := apikey.Fingerprint("sk-retired-key", ctx.IndexKey)
	expiredCipher, _ := apikey.EncryptForGeneration(ctx, "sk-retired-key", expiredHash, gen)
	expiredRef := apikey.Ref(gen, expiredHash)

	now := time.Now().UTC()
	for _, u := range []Usage{
		{
			RequestedAt: now.Add(-48 * time.Hour),
			Dimensions:  Dimensions{Model: "m", APIKey: activeCipherOld, APIKeyHash: activeHash, APIKeyGeneration: gen},
			Counters:    Counters{Requests: 1, InputTokens: 100, TotalTokens: 100},
		},
		{
			RequestedAt: now.Add(-48 * time.Hour).Add(time.Second),
			Dimensions:  Dimensions{Model: "m", APIKey: expiredCipher, APIKeyHash: expiredHash, APIKeyGeneration: gen},
			Counters:    Counters{Requests: 1, InputTokens: 200, TotalTokens: 200},
		},
		{
			RequestedAt: now.Add(-time.Hour),
			Dimensions:  Dimensions{Model: "m", APIKey: activeCipherNew, APIKeyHash: activeHash, APIKeyGeneration: gen},
			Counters:    Counters{Requests: 1, InputTokens: 300, TotalTokens: 300},
		},
	} {
		if err := st.Record(u); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetAPIKeyLabel(activeRef, "Active", st.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAPIKeyLabel(expiredRef, "Retired", st.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveModelPrices(map[string]ModelPrice{"m": {Input: 1000}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Open with storeActor directly to verify hourly prune reconciles both keys
	// and bumps costGeneration when expired requests are removed.
	db, err := bolt.Open(cfg.DataPath, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	actor := &storeActor{db: db, config: cfg, crypto: ctx}
	if err := actor.initialize(); err != nil {
		t.Fatal(err)
	}
	// First flush with RetentionDays=30 deletes nothing -> costGeneration stays unchanged.
	genBefore := actor.costGeneration
	if err := actor.flush(now); err != nil {
		t.Fatal(err)
	}
	if actor.costGeneration != genBefore {
		t.Fatalf("costGeneration advanced without pruned requests: %d -> %d", genBefore, actor.costGeneration)
	}

	// Shorten retention and trigger hourly prune.
	actor.config.RetentionDays = 1
	actor.lastPruneAt = now.Add(-2 * time.Hour)
	if err := actor.flush(now); err != nil {
		t.Fatal(err)
	}
	if actor.costGeneration != genBefore+1 {
		t.Fatalf("costGeneration = %d, want %d after pruning expired requests", actor.costGeneration, genBefore+1)
	}
	if actor.apiKeyLabels[activeRef] != "Active" {
		t.Fatalf("active key label lost: %+v", actor.apiKeyLabels)
	}
	if _, exists := actor.apiKeyLabels[expiredRef]; exists {
		t.Fatalf("expired key label not pruned: %+v", actor.apiKeyLabels)
	}
	if actor.apiKeyCiphertexts[activeRef] != activeCipherNew {
		t.Fatalf("active key ciphertext = %q, want %q", actor.apiKeyCiphertexts[activeRef], activeCipherNew)
	}
	if _, exists := actor.apiKeyCiphertexts[expiredRef]; exists {
		t.Fatalf("expired key ciphertext not pruned: %+v", actor.apiKeyCiphertexts)
	}
}

func TestSeekRequestEndAndUnfilteredFastPathMatchReferenceScan(t *testing.T) {
	cfg := testConfig(t)
	cfg.RetentionDays = 30
	cfg.FlushBatchSize = 500
	cfg.SyncOnRecord = false
	cfg.APIKeySecret = strings.Repeat("s", 32)
	ctx, err := apikey.DeriveCryptoContext(cfg.APIKeySecret)
	if err != nil {
		t.Fatal(err)
	}
	st, err := OpenWithCrypto(cfg, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	gen, _ := st.APIKeyCryptoState()

	if _, err := st.SaveModelPrices(map[string]ModelPrice{
		"alpha": {Input: 2, Output: 8},
		"beta":  {Input: 5, Output: 15},
	}); err != nil {
		t.Fatal(err)
	}

	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	models := []string{"alpha", "beta", "gamma"}
	sources := []string{"cli", "web"}
	keyHashes := []string{
		apikey.Fingerprint("sk-k1", ctx.IndexKey),
		apikey.Fingerprint("sk-k2", ctx.IndexKey),
	}
	keyCiphers := []string{
		func() string { c, _ := apikey.EncryptForGeneration(ctx, "sk-k1", keyHashes[0], gen); return c }(),
		func() string { c, _ := apikey.EncryptForGeneration(ctx, "sk-k2", keyHashes[1], gen); return c }(),
	}

	const totalRecords = 120
	for i := 0; i < totalRecords; i++ {
		// Deliberately include duplicate timestamps (two records per timestamp).
		ts := base.Add(time.Duration(i/2) * 10 * time.Second)
		failed := i%5 == 0
		status := 0
		if failed {
			status = 429
		}
		ki := i % 2
		if err := st.Record(Usage{
			RequestedAt: ts,
			LatencyNS:   uint64(2 * time.Second),
			TTFTNS:      uint64(500 * time.Millisecond),
			Dimensions: Dimensions{
				Provider:         "openai",
				Model:            models[i%len(models)],
				Source:           sources[i%len(sources)],
				APIKey:           keyCiphers[ki],
				APIKeyHash:       keyHashes[ki],
				APIKeyGeneration: gen,
				Failed:           failed,
				FailureStatus:    status,
			},
			Counters: Counters{
				Requests:     1,
				InputTokens:  uint64(100 + i),
				OutputTokens: uint64(40 + i),
				TotalTokens:  uint64(140 + 2*i),
			},
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Flush and build a brute-force reference reader directly over requestsBucket.
	if _, err := st.QueryRequests("retention", 0, 1, ""); err != nil {
		t.Fatal(err)
	}
	referenceQuery := func(qr Range, offset, limit int, model string, filter Filter, resultFilter string) (int, []uint64) {
		var seqs []uint64
		total := 0
		if err := st.db.View(func(tx *bolt.Tx) error {
			c := tx.Bucket(requestsBucket).Cursor()
			for k, v := c.Last(); k != nil; k, v = c.Prev() {
				if len(k) != 16 || v == nil {
					continue
				}
				at := time.Unix(0, decodeInt64(k[:8])).UTC()
				if !qr.End.IsZero() && !at.Before(qr.End) {
					continue
				}
				if !qr.Start.IsZero() && at.Before(qr.Start) {
					break
				}
				var item RequestDetail
				if err := json.Unmarshal(v, &item); err != nil {
					return err
				}
				item.Dimensions = SanitizeDimensionsSource(item.Dimensions)
				if model != "" && !ModelFilterMatches(model, item.Model) {
					continue
				}
				if !filter.matches(item.Dimensions) {
					continue
				}
				if (resultFilter == "success" && item.Failed) || (resultFilter == "failed" && !item.Failed) {
					continue
				}
				total++
				if total <= offset || len(seqs) >= limit {
					continue
				}
				seqs = append(seqs, item.Sequence)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return total, seqs
	}

	cases := []struct {
		name         string
		qr           Range
		offset       int
		limit        int
		model        string
		filter       Filter
		resultFilter string
	}{
		{"all_first_page", Range{Name: "retention"}, 0, 10, "", Filter{}, ""},
		{"all_middle_page", Range{Name: "retention"}, 35, 15, "", Filter{}, ""},
		{"all_tail_page", Range{Name: "retention"}, 115, 10, "", Filter{}, ""},
		{"all_past_end", Range{Name: "retention"}, 200, 10, "", Filter{}, ""},
		{"exact_end_boundary", Range{Name: "custom", Start: base.Add(50 * time.Second), End: base.Add(200 * time.Second)}, 0, 20, "", Filter{}, ""},
		{"end_before_first", Range{Name: "custom", Start: base.Add(-time.Hour), End: base}, 0, 10, "", Filter{}, ""},
		{"extreme_future_end", Range{Name: "custom", Start: base, End: time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)}, 0, 10, "", Filter{}, ""},
		{"extreme_past_end", Range{Name: "custom", Start: time.Date(1000, 1, 1, 0, 0, 0, 0, time.UTC), End: time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC)}, 0, 10, "", Filter{}, ""},
		{"scope_model_filter_not_fast_path", Range{Name: "retention"}, 0, 20, "", Filter{Model: "alpha"}, ""},
		{"table_model_filter", Range{Name: "retention"}, 5, 10, "beta", Filter{}, ""},
		{"source_and_failed_filter", Range{Name: "custom", Start: base.Add(20 * time.Second), End: base.Add(400 * time.Second)}, 0, 20, "", Filter{Source: "cli"}, "failed"},
		{"apikey_ref_filter", Range{Name: "retention"}, 0, 20, "", NewFilterFromIdentities("", []string{apikey.Ref(gen, keyHashes[0])}), "success"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := st.QueryRequestPageByFilter(tc.qr, tc.offset, tc.limit, tc.model, tc.filter, tc.resultFilter)
			if err != nil {
				t.Fatalf("QueryRequestPageByFilter failed: %v", err)
			}
			wantTotal, wantSeqs := referenceQuery(tc.qr, tc.offset, tc.limit, tc.model, tc.filter, tc.resultFilter)
			if got.Total != wantTotal {
				t.Fatalf("total = %d, want %d", got.Total, wantTotal)
			}
			if len(got.Items) != len(wantSeqs) {
				t.Fatalf("items = %d, want %d", len(got.Items), len(wantSeqs))
			}
			for i, item := range got.Items {
				if item.Sequence != wantSeqs[i] {
					t.Fatalf("item[%d].Sequence = %d, want %d", i, item.Sequence, wantSeqs[i])
				}
				if item.EstimatedCost == nil {
					t.Fatalf("item[%d].EstimatedCost is nil", i)
				}
				if item.OutputTokens > 0 && math.Abs(item.TPS-float64(item.OutputTokens)/2.0) > 1e-9 {
					t.Fatalf("item[%d].TPS = %v, want %v", i, item.TPS, float64(item.OutputTokens)/2.0)
				}
			}
		})
	}

	// Verify exact request scans with non-zero seconds and an extreme end boundary.
	exactRange := Range{Name: "custom", Start: base.Add(10 * time.Second), End: base.Add(105 * time.Second)}
	exactStats, err := st.QueryStatsByFilter(exactRange, Filter{})
	if err != nil {
		t.Fatalf("exact stats failed: %v", err)
	}
	wantExactTotal, _ := referenceQuery(exactRange, 0, 1, "", Filter{}, "")
	if int(exactStats.Summary.Requests) != wantExactTotal {
		t.Fatalf("exact stats requests = %d, want %d", exactStats.Summary.Requests, wantExactTotal)
	}

	// Verify QueryCostsByFilter handles extreme Start/End bounds without UnixNano overflow.
	wideCosts, err := st.QueryCostsByFilter(Range{
		Name:  "custom",
		Start: time.Date(1000, 1, 1, 0, 0, 0, 0, time.UTC),
		End:   time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
	}, Filter{})
	if err != nil {
		t.Fatalf("wide cost scan failed: %v", err)
	}
	if int(wideCosts.Summary.Requests) != totalRecords {
		t.Fatalf("wide cost scan requests = %d, want %d", wideCosts.Summary.Requests, totalRecords)
	}
	futureCosts, err := st.QueryCostsByFilter(Range{
		Name:  "custom",
		Start: time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC),
		End:   time.Date(2600, 1, 1, 0, 0, 0, 0, time.UTC),
	}, Filter{})
	if err != nil {
		t.Fatalf("future cost scan failed: %v", err)
	}
	if futureCosts.Summary.Requests != 0 {
		t.Fatalf("future cost scan requests = %d, want 0", futureCosts.Summary.Requests)
	}
}
