package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/config"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"

	bolt "go.etcd.io/bbolt"
)

func (s *Store) Record(usage Usage) error {
	err, sendErr := requestStore(s, func(resp chan error) any {
		return recordCommand{usage: usage, resp: resp}
	})
	if sendErr != nil {
		return sendErr
	}
	return err
}

func (s *Store) send(command any) error {
	s.stateMu.RLock()
	closed := s.closed
	s.stateMu.RUnlock()
	if closed {
		return ErrStoreClosed
	}
	select {
	case <-s.done:
		return s.terminalFailure()
	case s.commands <- command:
		return nil
	}
}

func waitResponse[T any](s *Store, resp <-chan T) (T, error) {
	var zero T
	select {
	case value := <-resp:
		return value, nil
	case <-s.done:
		select {
		case value := <-resp:
			return value, nil
		default:
		}
		return zero, s.terminalFailure()
	}
}

func requestStore[T any](s *Store, makeCmd func(chan T) any) (T, error) {
	var zero T
	resp := make(chan T, 1)
	if err := s.send(makeCmd(resp)); err != nil {
		return zero, err
	}
	return waitResponse(s, resp)
}

func (s *Store) run(actor *storeActor) {
	ticker := time.NewTicker(actor.config.FlushInterval)
	defer ticker.Stop()
	defer close(s.done)
	stop := func() (exit bool) {
		var pending any
		defer func() {
			if recovered := recover(); recovered != nil {
				panicErr := fmt.Errorf("store actor panic: %v", recovered)
				fmt.Fprintf(os.Stderr, "tokens-statistic: %v\n%s", panicErr, debug.Stack())
				s.setTerminalFailure(panicErr)
				if pending != nil {
					// The interrupted command's work may have partially run; answer
					// it so the caller does not block forever. Non-blocking: when the
					// command already produced its own answer, drop this one.
					actor.respondWith(pending, panicErr)
				}
				// Drain buffered commands so queued callers fail fast instead of
				// hanging until they notice s.done closed.
				for {
					select {
					case queued := <-s.commands:
						actor.respondWith(queued, panicErr)
					default:
						goto drained
					}
				}
			drained:
				// The loop is about to exit with no one left to run the close
				// command's flush+db.Close. Best-effort release of the bbolt file
				// lock so a same-process handover can still reopen the database.
				// Guarded and time-capped: a panic mid-transaction may have left
				// bolt's internal mutex poisoned.
				releaseDone := make(chan struct{})
				go func() {
					defer close(releaseDone)
					defer func() { _ = recover() }()
					_ = actor.db.Close()
				}()
				select {
				case <-releaseDone:
				case <-time.After(2 * time.Second):
					fmt.Fprintf(os.Stderr, "tokens-statistic: store db.Close timed out after actor panic\n")
				}
				exit = true // unknown panic site: loop state is no longer trustworthy
			}
		}()
		select {
		case command := <-s.commands:
			pending = command
			if hook := actor.panicHook; hook != nil {
				hook()
			}
			if actor.terminalErr != nil {
				if _, isClose := command.(closeCommand); isClose {
					// A dead store must still answer Close: the nil response releases
					// the waiter and the true return below fires the deferred done
					// close, so Close stops waiting.
					actor.respondTerminal(command)
					return true
				}
				actor.respondTerminal(command)
				return false
			}
			switch item := command.(type) {
			case recordCommand:
				// Always accept the new usage into the dirty in-memory aggregate. A
				// previous transient flush failure must not make subsequent usage vanish.
				item.resp <- actor.record(item.usage)
			case queryCommand:
				now := time.Now().UTC()
				opts := QueryOptions{
					Scope:     item.scope,
					TZName:    item.tzName,
					TZMinutes: item.tzMinutes,
					Location:  item.location,
				}
				opts.Scope = opts.normalizedScope()
				if opts.Location == nil {
					opts.Location = opts.resolvedLocation()
				}
				if item.includeCosts {
					if err := actor.flush(now); err != nil {
						actor.lastFlushErr = err
						item.resp <- queryResult{err: err}
						return false
					}
				}
				if item.emptyResult && item.mode == statsQueryGroups {
					if err := item.queryRange.validate(); err != nil {
						item.resp <- queryResult{err: errs.WithStatus(400, "%v", err)}
						return false
					}
					item.resp <- actor.groupQueryResult(GroupStatsPage{
						SchemaVersion:     2,
						GeneratedAt:       now,
						Range:             item.queryRange.Name,
						Scope:             opts.Scope,
						PriceBookRevision: actor.priceRevision,
						HighWater:         actor.nextRequestSeq,
						DataGeneration:    actor.costGeneration,
						Items:             []GroupStats{},
						Total:             0,
					}, item, now)
					return false
				}
				if requiresExactStats(item.queryRange) {
					if err := actor.flush(now); err != nil {
						actor.lastFlushErr = err
						item.resp <- queryResult{err: err}
						return false
					}
					spec := item.spec
					switch item.mode {
					case statsQueryFull, statsQueryInitial:
						// Mirror the bucket path, which builds full stats with
						// allGroupFields: provider and executor_type must stay
						// populated, and initialStatsFromFullWithGranularity merges the group
						// rows back per model. A zero spec would blank them.
						spec = allGroupFields()
					}
					stats, err := actor.queryExactStatsWithOptions(item.queryRange, item.filter, spec, now, opts)
					if err != nil {
						item.resp <- queryResult{err: err}
						return false
					}
					stats.PriceBookRevision = actor.priceRevision
					stats.HighWater = actor.nextRequestSeq
					stats.DataGeneration = actor.costGeneration
					stats.Scope = opts.Scope
					switch item.mode {
					case statsQueryInitial:
						initResp := initialStatsFromFullWithGranularityAndLocation(stats, item.queryRange, item.granularity, opts.Location)
						initResp.PriceBookRevision = actor.priceRevision
						initResp.HighWater = actor.nextRequestSeq
						initResp.DataGeneration = actor.costGeneration
						initResp.Scope = opts.Scope
						item.resp <- queryResult{initial: initResp}
					case statsQueryTrend:
						trendResp := trendStatsFromFullWithGranularityAndLocation(stats, item.queryRange, item.granularity, opts.Location)
						trendResp.Scope = opts.Scope
						trendResp.HighWater = actor.nextRequestSeq
						item.resp <- queryResult{trend: trendResp}
					case statsQueryGroups:
						item.resp <- actor.groupQueryResult(GroupStatsPage{
							SchemaVersion:     2,
							GeneratedAt:       stats.GeneratedAt,
							Range:             stats.Range,
							Scope:             opts.Scope,
							PriceBookRevision: actor.priceRevision,
							HighWater:         actor.nextRequestSeq,
							DataGeneration:    actor.costGeneration,
							Items:             stats.Groups,
							Total:             len(stats.Groups),
						}, item, now)
					default:
						item.resp <- queryResult{stats: stats}
					}
					return false
				}
				if err := actor.retryFailedFlush(now); err != nil {
					item.resp <- queryResult{err: err}
					return false
				}
				if item.mode == statsQueryHealth {
					// The health panel needs no time range: its windows are
					// fixed rolling buckets anchored at the current minute.
					// A flush first makes the newest request details queryable.
					if err := actor.flush(now); err != nil {
						actor.lastFlushErr = err
						item.resp <- queryResult{err: err}
						return false
					}
					health, err := actor.queryHealthWithOptions(item.filter, now, opts)
					if err != nil {
						item.resp <- queryResult{err: err}
						return false
					}
					health.Scope = opts.Scope
					item.resp <- queryResult{health: health}
					return false
				}
				if err := item.queryRange.validate(); err != nil {
					item.resp <- queryResult{err: errs.WithStatus(400, "%v", err)}
					return false
				}
				switch item.mode {
				case statsQueryInitial:
					initResp := buildInitialStatsWithOptions(actor.data, actor.since, actor.lastUsed, item.queryRange, item.filter, now, actor.apiKeyCiphertexts, item.granularity, opts)
					initResp.PriceBookRevision = actor.priceRevision
					initResp.HighWater = actor.nextRequestSeq
					initResp.DataGeneration = actor.costGeneration
					item.resp <- queryResult{initial: initResp}
				case statsQueryTrend:
					trendResp := buildStatsTrendWithOptions(actor.data, actor.since, item.queryRange, item.filter, now, item.granularity, opts)
					trendResp.HighWater = actor.nextRequestSeq
					item.resp <- queryResult{trend: trendResp}
				case statsQueryGroups:
					groupsResp := buildGroupsWithOptions(actor.data, item.queryRange, item.filter, now, actor.apiKeyCiphertexts, item.spec, opts)
					groupsResp.PriceBookRevision = actor.priceRevision
					groupsResp.HighWater = actor.nextRequestSeq
					groupsResp.DataGeneration = actor.costGeneration
					item.resp <- actor.groupQueryResult(groupsResp, item, now)
				default:
					stats := buildStatsWithOptions(actor.data, actor.since, actor.lastUsed, item.queryRange, item.filter, now, actor.apiKeyCiphertexts, allGroupFields(), opts)
					stats.PriceBookRevision = actor.priceRevision
					stats.HighWater = actor.nextRequestSeq
					stats.DataGeneration = actor.costGeneration
					item.resp <- queryResult{stats: stats}
				}
			case requestQueryCommand:
				now := time.Now().UTC()
				if err := actor.flush(now); err != nil {
					actor.lastFlushErr = err
					item.resp <- requestQueryResult{err: err}
					return false
				}
				page, err := actor.queryRequestsWithScope(item.queryRange, item.offset, item.limit, item.model, item.modelKind, item.filter, item.result, item.scope, now)
				item.resp <- requestQueryResult{page: page, err: err}
			case preferencesQueryCommand:
				item.resp <- preferencesResult{preferences: cloneDashboardPreferences(actor.dashboardPreferences)}
			case savePreferencesCommand:
				if err := actor.checkStoreEpoch(item.expectedEpoch); err != nil {
					item.resp <- preferencesResult{err: err}
					return false
				}
				preferences, err := actor.saveDashboardPreferences(item.preferences)
				item.resp <- preferencesResult{preferences: preferences, err: err}
			case labelQueryCommand:
				item.resp <- labelQueryResult{labels: cloneStringMap(actor.apiKeyLabels)}
			case labelSetCommand:
				if err := actor.checkStoreEpoch(item.expectedEpoch); err != nil {
					item.resp <- err
					return false
				}
				item.resp <- actor.setAPIKeyLabel(item.hash, item.label)
			case apiKeyResolveCommand:
				ref, err := actor.resolveAPIKeyHash(item.hash)
				item.resp <- apiKeyResolveResult{ref: ref, err: err}
			case priceQueryCommand:
				item.resp <- priceQueryResult{response: actor.priceBookResponse()}
			case savePricesCommand:
				response, err := actor.saveModelPrices(item.prices, item.settings, item.expectedRevision, item.expectedEpoch)
				item.resp <- priceQueryResult{response: response, err: err}
			case syncPricesCommand:
				response, err := actor.applyModelPriceSync(item.prices, item.settings, item.metadata, item.expectedRevision, item.expectedEpoch)
				item.resp <- priceQueryResult{response: response, err: err}
			case priceEntryCommand:
				response, err := actor.setModelPrice(item.model, item.price, item.expectedVersion, item.expectedEpoch)
				item.resp <- priceQueryResult{response: response, err: err}
			case priceSettingsCommand:
				response, err := actor.savePriceSyncSettings(item.settings, item.expectedVersion, item.expectedEpoch)
				item.resp <- priceQueryResult{response: response, err: err}
			case priceRestoreCommand:
				response, err := actor.restoreModelReferencePrice(item.model, item.price, item.expectedVersion, item.expectedSettingsVersion, item.expectedEpoch)
				item.resp <- priceQueryResult{response: response, err: err}
			case observedModelsCommand:
				if err := actor.flush(item.now); err != nil {
					actor.lastFlushErr = err
					item.resp <- observedModelsResult{err: err}
					return false
				}
				item.resp <- observedModelsResult{models: actor.observedModels(item.now)}
			case costSnapshotCommand:
				now := time.Now().UTC()
				if err := actor.flush(now); err != nil {
					actor.lastFlushErr = err
					item.resp <- costSnapshotResult{err: err}
					return false
				}
				if err := item.queryRange.validate(); err != nil {
					item.resp <- costSnapshotResult{err: errs.WithStatus(400, "%v", err)}
					return false
				}
				tx, err := actor.db.Begin(false)
				if err != nil {
					item.resp <- costSnapshotResult{err: err}
					return false
				}
				item.resp <- costSnapshotResult{snapshot: costQuerySnapshot{
					readTx:        tx,
					Range:         item.queryRange.Name,
					Start:         item.queryRange.Start,
					End:           item.queryRange.End,
					GeneratedAt:   now,
					Prices:        CloneModelPrices(actor.modelPrices),
					PriceSettings: clonePriceSyncSettings(actor.priceSyncSettings),
					PriceRevision: actor.priceRevision,
					HighWater:     actor.nextRequestSeq,
					Generation:    actor.costGeneration,
					Filter:        item.filter,
					Scope:         item.scope,
				}}
			case resetCommand:
				if err := actor.checkStoreEpoch(item.expectedEpoch); err != nil {
					item.resp <- resetResult{err: err}
					return false
				}
				if err := actor.retryFailedFlush(time.Now().UTC()); err != nil {
					item.resp <- resetResult{err: err}
					return false
				}
				err := actor.reset()
				// A new instance identifier retires every page, queue, and
				// in-flight write that was prepared against the cleared data.
				if err == nil {
					actor.rotateStoreEpoch()
				}
				item.resp <- resetResult{generation: actor.activeGeneration, generations: cloneAPIKeyGenerations(actor.generations), epoch: actor.storeEpoch, err: err}
			case configCommand:
				if err := actor.retryFailedFlush(time.Now().UTC()); err != nil {
					item.resp <- configResult{err: err}
					return false
				}
				err := actor.reconfigure(item.config, item.crypto)
				if err == nil {
					ticker.Reset(item.config.FlushInterval)
				}
				item.resp <- configResult{generation: actor.activeGeneration, generations: cloneAPIKeyGenerations(actor.generations), err: err}
			case backupCommand:
				now := time.Now().UTC()
				if err := actor.flush(now); err != nil {
					actor.lastFlushErr = err
					item.resp <- backupResult{err: err}
					return false
				}
				buffer := &limitedBuffer{max: MaxDatabaseBackupBytes}
				err := actor.db.View(func(tx *bolt.Tx) error {
					_, writeErr := tx.WriteTo(buffer)
					return writeErr
				})
				if err != nil {
					item.resp <- backupResult{err: fmt.Errorf("backup database: %w", err)}
					return false
				}
				item.resp <- backupResult{data: buffer.buf}
			case restoreCommand:
				db, err := actor.restoreBackup(item.backup, item.expectedEpoch)
				item.resp <- restoreResult{db: db, generation: actor.activeGeneration, generations: cloneAPIKeyGenerations(actor.generations), epoch: actor.storeEpoch, err: err}
			case closeCommand:
				flushErr := actor.flush(time.Now().UTC())
				closeErr := actor.db.Close()
				item.resp <- errors.Join(flushErr, closeErr)
				return true
			}
		case now := <-ticker.C:
			if actor.terminalErr != nil {
				return false
			}
			func() {
				defer func() {
					if recovered := recover(); recovered != nil {
						fmt.Fprintf(os.Stderr, "tokens-statistic: store flush panic: %v\n%s", recovered, debug.Stack())
						actor.lastFlushErr = fmt.Errorf("flush panic: %v", recovered)
					}
				}()
				actor.lastFlushErr = actor.flush(now.UTC())
			}()
		}
		return exit
	}
	for {
		if stop() {
			return
		}
	}
}

// respondTerminal answers every command with the terminal error after a
// failed restore left the actor without a usable database handle. It must
// handle every command type the run loop accepts — update both together.
func (a *storeActor) respondTerminal(command any) {
	a.respondWith(command, a.terminalErr)
}

// respondWith answers any command with err. Response channels are freshly
// created and buffered by the callers, so the non-blocking send never skips
// on the normal path; it only keeps a panic recovery from answering twice
// and blocking forever on a full channel. It must handle every command type
// the run loop accepts — update both together.
func (a *storeActor) respondWith(command any, err error) {
	switch item := command.(type) {
	case recordCommand:
		select {
		case item.resp <- err:
		default:
		}
	case queryCommand:
		select {
		case item.resp <- queryResult{err: err}:
		default:
		}
	case requestQueryCommand:
		select {
		case item.resp <- requestQueryResult{err: err}:
		default:
		}
	case preferencesQueryCommand:
		select {
		case item.resp <- preferencesResult{err: err}:
		default:
		}
	case savePreferencesCommand:
		select {
		case item.resp <- preferencesResult{err: err}:
		default:
		}
	case labelQueryCommand:
		select {
		case item.resp <- labelQueryResult{err: err}:
		default:
		}
	case labelSetCommand:
		select {
		case item.resp <- err:
		default:
		}
	case apiKeyResolveCommand:
		select {
		case item.resp <- apiKeyResolveResult{err: err}:
		default:
		}
	case priceQueryCommand:
		select {
		case item.resp <- priceQueryResult{err: err}:
		default:
		}
	case savePricesCommand:
		select {
		case item.resp <- priceQueryResult{err: err}:
		default:
		}
	case syncPricesCommand:
		select {
		case item.resp <- priceQueryResult{err: err}:
		default:
		}
	case priceEntryCommand:
		select {
		case item.resp <- priceQueryResult{err: err}:
		default:
		}
	case priceSettingsCommand:
		select {
		case item.resp <- priceQueryResult{err: err}:
		default:
		}
	case priceRestoreCommand:
		select {
		case item.resp <- priceQueryResult{err: err}:
		default:
		}
	case observedModelsCommand:
		select {
		case item.resp <- observedModelsResult{err: err}:
		default:
		}
	case costSnapshotCommand:
		select {
		case item.resp <- costSnapshotResult{err: err}:
		default:
		}
	case resetCommand:
		select {
		case item.resp <- resetResult{err: err}:
		default:
		}
	case configCommand:
		select {
		case item.resp <- configResult{err: err}:
		default:
		}
	case backupCommand:
		select {
		case item.resp <- backupResult{err: err}:
		default:
		}
	case restoreCommand:
		select {
		case item.resp <- restoreResult{err: err}:
		default:
		}
	case closeCommand:
		// Nothing to flush and no handle to close: release the waiter.
		select {
		case item.resp <- nil:
		default:
		}
	}
}

func (a *storeActor) record(usage Usage) error {
	usage.Dimensions = SanitizeDimensionsSource(usage.Dimensions)
	if usage.Dimensions.APIKey != "" || usage.Dimensions.APIKeyHash != "" || usage.Dimensions.APIKeyGeneration != 0 {
		if usage.Dimensions.APIKey == "" || !apikey.ValidHash(usage.Dimensions.APIKeyHash) || usage.Dimensions.APIKeyGeneration == 0 {
			return errors.New("API key ciphertext, fingerprint, and generation must be recorded together")
		}
		if _, ok := a.generations[usage.Dimensions.APIKeyGeneration]; !ok {
			return fmt.Errorf("API key references unregistered crypto generation %d", usage.Dimensions.APIKeyGeneration)
		}
	}
	aggregateDimensions := usage.Dimensions
	ciphertext := aggregateDimensions.APIKey
	aggregateDimensions.APIKey = ""
	key := aggregateKey{
		Hour:       usage.RequestedAt.UTC().Truncate(time.Minute).Unix(),
		Dimensions: aggregateDimensions,
	}
	counters := a.data[key]
	counters.add(countersForUsage(usage))
	a.data[key] = counters
	a.dirty[key] = struct{}{}
	a.nextRequestSeq++
	if a.nextRequestSeq == 0 {
		a.nextRequestSeq = 1
	}
	a.pendingRequests = append(a.pendingRequests, requestDetailForUsage(usage, a.nextRequestSeq))
	a.appendThroughputSample(usage)
	if ref := apikey.Ref(aggregateDimensions.APIKeyGeneration, aggregateDimensions.APIKeyHash); ciphertext != "" && ref != "" {
		a.apiKeyCiphertexts[ref] = ciphertext
	}
	a.pending++
	if a.lastUsed.IsZero() || usage.RequestedAt.After(a.lastUsed) {
		a.lastUsed = usage.RequestedAt
	}

	if a.lastFlushErr != nil || a.config.SyncOnRecord || a.pending >= a.config.FlushBatchSize {
		a.lastFlushErr = a.flush(time.Now().UTC())
		return a.lastFlushErr
	}
	return nil
}

func (a *storeActor) retryFailedFlush(now time.Time) error {
	if a.lastFlushErr == nil {
		return nil
	}
	a.lastFlushErr = a.flush(now)
	return a.lastFlushErr
}

// flush persists pending aggregates and request details and runs periodic
// retention pruning. When there are no pending writes and no prior flush error,
// it skips opening a write transaction until pruning is due and either `since`
// advances or an O(1) read-only probe detects expired records.
func (a *storeActor) flush(now time.Time) error {
	shouldPrune := a.lastPruneAt.IsZero() || now.Sub(a.lastPruneAt) >= time.Hour
	hasPending := len(a.dirty) > 0 || len(a.pendingRequests) > 0
	if !hasPending && !shouldPrune && a.lastFlushErr == nil {
		return nil
	}
	cutoff := retentionCutoff(a.config, now)
	cutoffNano := time.Unix(cutoff, 0).UTC().UnixNano()
	nextSince := a.since
	if shouldPrune {
		cutoffTime := time.Unix(cutoff, 0).UTC()
		if cutoffTime.After(nextSince) {
			nextSince = cutoffTime
		}
	}
	sinceAdvances := nextSince.After(a.since)
	if shouldPrune && !hasPending && a.lastFlushErr == nil && !sinceAdvances {
		hasExpired, err := a.hasExpiredRecords(cutoff, cutoffNano)
		if err != nil {
			return fmt.Errorf("flush database: %w", err)
		}
		if !hasExpired {
			a.lastPruneAt = now
			return nil
		}
	}

	var nextCiphertexts map[string]string
	var nextLabels map[string]string
	var apiKeyStateUpdated bool
	var prunedRequests int
	err := a.db.Update(func(tx *bolt.Tx) error {
		meta := tx.Bucket(metaBucket)
		hours := tx.Bucket(hoursBucket)
		requests := tx.Bucket(requestsBucket)
		if meta == nil || hours == nil || requests == nil {
			return errors.New("database buckets are missing")
		}
		for key := range a.dirty {
			hourBucket, err := hours.CreateBucketIfNotExists(encodeInt64(key.Hour))
			if err != nil {
				return err
			}
			dimensions, err := json.Marshal(key.Dimensions)
			if err != nil {
				return err
			}
			counters, err := json.Marshal(a.data[key])
			if err != nil {
				return err
			}
			if err := hourBucket.Put(dimensions, counters); err != nil {
				return err
			}
		}
		for _, request := range a.pendingRequests {
			encoded, err := json.Marshal(request)
			if err != nil {
				return err
			}
			if err := requests.Put(encodeRequestKey(request.Time.UnixNano(), request.Sequence), encoded); err != nil {
				return err
			}
		}
		if err := meta.Put(sinceKey, encodeInt64(nextSince.UnixNano())); err != nil {
			return err
		}
		if !a.lastUsed.IsZero() {
			if err := meta.Put(lastUsedKey, encodeInt64(a.lastUsed.UnixNano())); err != nil {
				return err
			}
		}
		if err := meta.Put(requestSequenceKey, encodeUint64(a.nextRequestSeq)); err != nil {
			return err
		}
		if shouldPrune {
			trackAPIKeys := len(a.apiKeyLabels) > 0 || len(a.apiKeyCiphertexts) > 0
			_, deletedHourRefs, err := pruneHoursBucket(hours, cutoff, trackAPIKeys, 0)
			if err != nil {
				return err
			}
			var deletedRequestRefs map[string]struct{}
			prunedRequests, deletedRequestRefs, err = pruneRequestsBucket(requests, cutoffNano, trackAPIKeys, 0)
			if err != nil {
				return err
			}
			deletedRefs := mergeStringSets(deletedHourRefs, deletedRequestRefs)
			if len(deletedRefs) > 0 {
				// Reconcile only API key refs actually touched by pruning so
				// unaffected labels and ciphertexts avoid a full-bucket rescan.
				retainedInHours := make(map[string]struct{}, len(deletedRefs))
				for key := range a.data {
					if key.Hour < cutoff {
						continue
					}
					if ref := apikey.Ref(key.Dimensions.APIKeyGeneration, key.Dimensions.APIKeyHash); ref != "" {
						if _, affected := deletedRefs[ref]; affected {
							retainedInHours[ref] = struct{}{}
							if len(retainedInHours) == len(deletedRefs) {
								break
							}
						}
					}
				}
				needRequestRef := make(map[string]struct{})
				needCiphertext := make(map[string]struct{})
				for ref := range deletedRefs {
					if _, labeled := a.apiKeyLabels[ref]; labeled {
						if _, keptInHours := retainedInHours[ref]; !keptInHours {
							needRequestRef[ref] = struct{}{}
						}
					}
					if _, hasCiphertext := a.apiKeyCiphertexts[ref]; hasCiphertext {
						needCiphertext[ref] = struct{}{}
					}
				}
				foundRefs, foundCiphertexts, err := reconcilePrunedAPIKeyRefs(requests, needRequestRef, needCiphertext)
				if err != nil {
					return err
				}
				labels := cloneStringMap(a.apiKeyLabels)
				labelsChanged := false
				for ref := range needRequestRef {
					if _, ok := foundRefs[ref]; !ok {
						delete(labels, ref)
						labelsChanged = true
					}
				}
				if labelsChanged {
					if len(labels) == 0 {
						if err := meta.Delete(apiKeyLabelsKey); err != nil {
							return err
						}
					} else {
						encoded, err := json.Marshal(labels)
						if err != nil {
							return err
						}
						if err := meta.Put(apiKeyLabelsKey, encoded); err != nil {
							return err
						}
					}
				}
				ciphertexts := cloneStringMap(a.apiKeyCiphertexts)
				for ref := range needCiphertext {
					if ciphertext, ok := foundCiphertexts[ref]; ok {
						ciphertexts[ref] = ciphertext
					} else {
						delete(ciphertexts, ref)
					}
				}
				nextCiphertexts = ciphertexts
				nextLabels = labels
				apiKeyStateUpdated = true
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("flush database: %w", err)
	}

	clear(a.dirty)
	a.pendingRequests = a.pendingRequests[:0]
	a.pending = 0
	a.lastFlushErr = nil
	if shouldPrune {
		a.since = nextSince
		for key := range a.data {
			if key.Hour < cutoff {
				delete(a.data, key)
			}
		}
		a.lastPruneAt = now
		if apiKeyStateUpdated {
			a.apiKeyCiphertexts = nextCiphertexts
			a.apiKeyLabels = nextLabels
		}
		// Invalidate cached cost scans whenever expired request records were removed.
		if prunedRequests > 0 {
			a.costGeneration++
		}
	}
	return nil
}

// hasExpiredRecords performs an O(1) read-only cursor check on the oldest
// entries in hours and requests to determine whether retention pruning needs a
// write transaction.
func (a *storeActor) hasExpiredRecords(cutoff, cutoffNano int64) (bool, error) {
	var expired bool
	err := a.db.View(func(tx *bolt.Tx) error {
		if tx.Bucket(metaBucket) == nil {
			return errors.New("database buckets are missing")
		}
		hours := tx.Bucket(hoursBucket)
		requests := tx.Bucket(requestsBucket)
		if hours == nil || requests == nil {
			return errors.New("database buckets are missing")
		}
		hourCursor := hours.Cursor()
		for key, value := hourCursor.First(); key != nil; key, value = hourCursor.Next() {
			if value != nil {
				continue
			}
			if len(key) != 8 || decodeInt64(key) < cutoff {
				expired = true
				return nil
			}
			break
		}
		reqCursor := requests.Cursor()
		for key, _ := reqCursor.First(); key != nil; key, _ = reqCursor.Next() {
			if len(key) != 16 {
				continue
			}
			if decodeInt64(key[:8]) < cutoffNano {
				expired = true
			}
			break
		}
		return nil
	})
	return expired, err
}

func retentionCutoff(config config.Config, now time.Time) int64 {
	return now.UTC().Add(-time.Duration(config.RetentionDays) * 24 * time.Hour).Truncate(time.Minute).Unix()
}

// pruneHoursBucket deletes minute sub-buckets older than cutoff. When
// collectDeletedRefs is true, it records API key refs present in the deleted
// buckets (using fallbackGeneration for pre-v8 records that lack a generation).
func pruneHoursBucket(hours *bolt.Bucket, cutoff int64, collectDeletedRefs bool, fallbackGeneration uint64) (int, map[string]struct{}, error) {
	var expired [][]byte
	var deletedRefs map[string]struct{}
	cursor := hours.Cursor()
	for key, value := cursor.First(); key != nil; key, value = cursor.Next() {
		if value != nil {
			continue
		}
		if len(key) == 8 && decodeInt64(key) >= cutoff {
			break
		}
		if decodeInt64(key) < cutoff {
			if collectDeletedRefs {
				if hour := hours.Bucket(key); hour != nil {
					if err := hour.ForEach(func(dimKey, dimVal []byte) error {
						if dimVal == nil {
							return nil
						}
						var fields requestAPIKeyFields
						if err := json.Unmarshal(dimKey, &fields); err != nil {
							return fmt.Errorf("decode dimensions while pruning API key state: %w", err)
						}
						if ref := prunedAPIKeyRef(fields.APIKeyGeneration, fields.APIKeyHash, fallbackGeneration); ref != "" {
							if deletedRefs == nil {
								deletedRefs = make(map[string]struct{})
							}
							deletedRefs[ref] = struct{}{}
						}
						return nil
					}); err != nil {
						return 0, nil, err
					}
				}
			}
			expired = append(expired, append([]byte(nil), key...))
		}
	}
	for _, key := range expired {
		if err := hours.DeleteBucket(key); err != nil {
			return 0, nil, err
		}
	}
	return len(expired), deletedRefs, nil
}

func prunedAPIKeyRef(generation uint64, hash string, fallbackGeneration uint64) string {
	if generation == 0 && fallbackGeneration != 0 && hash != "" {
		generation = fallbackGeneration
	}
	return apikey.Ref(generation, hash)
}

func mergeStringSets(first, second map[string]struct{}) map[string]struct{} {
	if len(first) == 0 {
		return second
	}
	if len(second) == 0 {
		return first
	}
	merged := make(map[string]struct{}, len(first)+len(second))
	for k := range first {
		merged[k] = struct{}{}
	}
	for k := range second {
		merged[k] = struct{}{}
	}
	return merged
}
