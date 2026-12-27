// Shared browser-test infrastructure. Every dashboard scenario file drives the
// same assembled page against this mock host instead of re-implementing the
// management API surface, so a change to an endpoint shape lands in one place.
import { createServer } from 'node:http';
import { createHash } from 'node:crypto';
import { readFile } from 'node:fs/promises';

export async function readDashboardFile(htmlPath) {
  return readFile(htmlPath);
}

// Name of the header and body field through which the plugin tells which
// database instance produced a response; every write has to name it back.
export const STORE_EPOCH_HEADER = 'x-store-epoch';
export const DEFAULT_PRICE_ENTRY_LIMIT = 10000;
// The headers of every JSON answer of the plugin: nothing it answers is cached, so two reads of the same
// address never wait for each other in the browser.
const JSON_HEADERS = { 'content-type': 'application/json; charset=utf-8', 'cache-control': 'no-store', 'x-content-type-options': 'nosniff' };

// Mirrors the plugin's price book contract: entry_versions carries one opaque
// version per model (a digest of the entry's content; updated_at is excluded)
// and settings_version one version of the matching settings. A digest only has
// to change when the content changes; its exact value is never asserted.
function canonical(value) {
  if (Array.isArray(value)) return value.map(canonical);
  if (value && typeof value === 'object') {
    const out = {};
    for (const key of Object.keys(value).sort()) out[key] = canonical(value[key]);
    return out;
  }
  return value;
}

function digest(value) {
  return createHash('sha256').update(JSON.stringify(canonical(value))).digest('hex').slice(0, 16);
}

function entryVersion(price) {
  const { updated_at, ...content } = price || {};
  return digest(content);
}

function settingsVersion(settings) {
  const value = settings || {};
  return digest({
    provider_priority: value.provider_priority || [],
    ignored_suffixes: value.ignored_suffixes || [],
    mappings: value.mappings || [],
  });
}

function stampBook(book, epoch) {
  book.store_epoch = epoch;
  book.entry_versions = Object.fromEntries(Object.entries(book.prices).map(([model, price]) => [model, entryVersion(price)]));
  book.settings_version = settingsVersion(book.sync_settings);
  book.over_entry_limit = Object.keys(book.prices).length > Number(book.entry_limit);
  return book;
}

function normalizeBook(raw, epoch, entryLimit) {
  const value = raw && typeof raw === 'object' ? raw : {};
  const book = {
    prices: value.prices && typeof value.prices === 'object' ? { ...value.prices } : {},
    revision: Number(value.revision || 0),
    sync_settings: value.sync_settings || { provider_priority: [], ignored_suffixes: [], mappings: [] },
    last_sync: value.last_sync || null,
    saved_at: value.saved_at || null,
    entry_limit: Number(entryLimit || value.entry_limit || DEFAULT_PRICE_ENTRY_LIMIT),
    over_entry_limit: false,
    store_epoch: '',
    entry_versions: {},
    settings_version: '',
  };
  return stampBook(book, epoch);
}

const EXTENDED_RATE_KEYS = ['cache_creation_5m', 'cache_creation_30m', 'cache_creation_1h', 'cache_creation_12h', 'input_audio', 'output_audio', 'reasoning', 'image_output', 'image_count'];
const DEFAULT_SYNC_SETTINGS = {
  provider_priority: ['openai', 'google', 'anthropic'],
  ignored_suffixes: ['-thinking', '-preview', '-high', '-low', '(thinking)', '(xhigh)', '(high)', '(low)'],
};
const positiveRate = (value) => (Number(value) > 0 ? Number(value) : 0);
// ratesOf keeps the four base rates and the specialized rates that are set; the plugin omits the rest.
const ratesOf = (source) => {
  const value = source && typeof source === 'object' ? source : {};
  const out = { input: Number(value.input || 0), output: Number(value.output || 0), cache_read: Number(value.cache_read || 0), cache_creation: Number(value.cache_creation || 0) };
  for (const key of EXTENDED_RATE_KEYS) {
    const rate = positiveRate(value[key]);
    if (rate) out[key] = rate;
  }
  return out;
};
const byThreshold = (a, b) => a.threshold - b.threshold;

// serverStoredPrice is what the plugin keeps of a submitted price: the entry normalized and encoded the way the
// server does it (trimmed, lower-cased tier keys, context tiers sorted by threshold, zero rates and empty
// schedules left out, as the JSON encoding omits them).
function serverStoredPrice(raw) {
  const value = raw && typeof raw === 'object' ? raw : {};
  const out = ratesOf(value);
  const tiers = (Array.isArray(value.context_tiers) ? value.context_tiers : []).map((tier) => ({ threshold: Number(tier.threshold), ...ratesOf(tier) })).sort(byThreshold);
  if (tiers.length) out.context_tiers = tiers;
  for (const kind of ['service_tiers', 'speed_tiers']) {
    const schedules = value[kind] && typeof value[kind] === 'object' ? value[kind] : {};
    const map = {};
    for (const [rawTier, schedule] of Object.entries(schedules)) {
      const tier = String(rawTier).trim().toLowerCase();
      if (!tier) continue;
      const entry = ratesOf(schedule);
      const nested = (Array.isArray(schedule.context_tiers) ? schedule.context_tiers : []).map((item) => ({ threshold: Number(item.threshold), ...ratesOf(item) })).sort(byThreshold);
      if (nested.length) entry.context_tiers = nested;
      map[tier] = entry;
    }
    if (Object.keys(map).length) out[kind] = map;
  }
  const mode = String(value.accounting_mode || '').trim();
  if (mode) out.accounting_mode = mode;
  return out;
}

// A reference price that is saved with unchanged numbers keeps its models.dev provenance and its timestamp, as
// the plugin keeps them; anything else becomes a manual price stamped with the time of the save.
function storedPrice(previous, submitted) {
  const entry = serverStoredPrice(submitted);
  if (previous && previous.source === 'models.dev' && JSON.stringify(serverStoredPrice(previous)) === JSON.stringify(entry)) return { ...previous };
  return { ...entry, source: 'manual', updated_at: new Date().toISOString() };
}

const catalogName = (text) => {
  const parts = String(text).toLowerCase().trim().split('/');
  return parts[parts.length - 1].trim();
};
const unique = (values) => values.filter((value, index) => value && values.indexOf(value) === index);

// serverStoredSettings is what the plugin keeps of submitted matching settings: catalog names trimmed, in lower
// case, and reduced to the part after the last slash; duplicates dropped; an empty list replaced by the defaults.
function serverStoredSettings(raw) {
  const value = raw && typeof raw === 'object' ? raw : {};
  let priority = (Array.isArray(value.provider_priority) && value.provider_priority.length ? value.provider_priority : DEFAULT_SYNC_SETTINGS.provider_priority).map(catalogName);
  priority = unique(priority).length ? unique(priority) : DEFAULT_SYNC_SETTINGS.provider_priority.slice();
  let suffixes = Array.isArray(value.ignored_suffixes) && value.ignored_suffixes.length ? value.ignored_suffixes.map((text) => String(text).toLowerCase().trim()) : DEFAULT_SYNC_SETTINGS.ignored_suffixes.slice();
  suffixes = unique(suffixes).length ? unique(suffixes) : DEFAULT_SYNC_SETTINGS.ignored_suffixes.slice();
  const mappings = [], seen = new Set();
  for (const mapping of Array.isArray(value.mappings) ? value.mappings : []) {
    const source = catalogName(mapping.source), target = catalogName(mapping.target);
    if (!source || !target || seen.has(`${source}=${target}`)) continue;
    seen.add(`${source}=${target}`);
    mappings.push({ source, target });
  }
  return { provider_priority: priority, ignored_suffixes: suffixes, mappings };
}

// UTC-only health fixture for presentation tests. Local calendar boundaries
// and DST transitions are covered by the backend timezone contract tests.
export function healthFixtures({ model = 'browser-test-model' } = {}) {
  const nowSeconds = Math.floor(Date.now() / 1000);
  const build = (width, count, degradedIndex) => Array.from({ length: count }, (_, i) => {
    const start = Math.floor(nowSeconds / width) * width - (count - 1 - i) * width;
    const requests = i === degradedIndex ? 86 : 20 + (i % 5);
    const failed = i === degradedIndex ? 6 : 0;
    return {
      bucket_start: new Date(start * 1000).toISOString(),
      bucket_end: new Date((start + width) * 1000).toISOString(),
      partial: i === count - 1,
      requests,
      failed_requests: failed,
      // Accounting-aware cache-rate sums as the real store emits them
      // (classified per aggregate row at query time).
      cache_rate_numerator: 0,
      cache_rate_denominator: 1000,
      input_tokens: 1000,
      output_tokens: 500,
      cached_tokens: 0,
      cache_read_tokens: 0,
      cache_creation_tokens: 0,
      total_tokens: 1500,
      total_latency_ns: 2_000_000_000,
      latency_samples: requests,
      total_ttft_ns: 900_000_000,
      ttft_samples: requests,
    };
  });
  return {
    schema_version: 1,
    generated_at: new Date(nowSeconds * 1000).toISOString(),
    warn_percent: 95,
    crit_percent: 80,
    day: build(3600, 24, 8),
    days: build(86400, 24, -1),
    calls: Array.from({ length: 24 }, (_, i) => ({
      time: new Date((nowSeconds - (23 - i) * 150) * 1000).toISOString(),
      failed: i === 6,
      latency_ns: 400_000_000 + (i % 6) * 120_000_000,
      ttft_ns: 150_000_000 + (i % 5) * 90_000_000,
      total_tokens: 1_200 + (i % 7) * 150,
      input_tokens: 1_000 + (i % 7) * 150,
      cache_read_tokens: i % 3 === 0 ? 400 : 0,
      // CLIProxyAPI dual-fills CachedTokens and CacheReadTokens with the same
      // value; mirror that so cache-rate scenarios see production-shaped data.
      cached_tokens: i % 3 === 0 ? 400 : 0,
      cache_creation_tokens: 0,
      provider: 'openai-compatibility',
      executor_type: 'openaicompatexecutor',
      model,
    })),
  };
}

// One consistent usage record per scenario; override rows via the fixtures
// argument rather than editing these literals.
export function defaultFixtures({ model = 'browser-test-model' } = {}) {
  return {
    apiKeyInfo: { api_key_tracking_enabled: true, api_key_uses_default_secret: false, api_key_labels: {} },
    health: healthFixtures({ model }),
    preferences: {},
    preferencesPost: null,
    statsInitial: {
      generated_at: '2026-08-23T12:00:00.000Z',
      last_used: '2026-08-23T12:00:00.000Z',
      models: [{ model, provider: 'openai', requests: 2, input_tokens: 10, output_tokens: 20, total_tokens: 30 }],
      all_models: [model],
      sources: [],
      api_keys: [],
      has_untitled_model: false,
      bucket_seconds: 86400,
    },
    statsTrends: {
      model_series: [{ hour: '2026-08-23T11:00:00Z', model, requests: 1, input_tokens: 10, output_tokens: 20, total_tokens: 30 }],
      bucket_seconds: 86400,
    },
    statsGroups: {
      items: [{
        model,
        provider: 'openai',
        source: 'cli',
        executor_type: 'openai',
        auth_type: 'api_key',
        service_tier: '',
        reasoning_effort: '',
        requests: 2,
        failed_requests: 0,
        input_tokens: 10,
        output_tokens: 20,
        reasoning_tokens: 0,
        cache_read_tokens: 0,
        cache_creation_tokens: 0,
        total_tokens: 30,
        average_ttft_ns: 200000,
        average_latency_ns: 1000000,
        api_key_ref: 'g1:ab',
        api_key: '',
        api_key_status: 'available',
        price_source: 'unpriced',
      }],
      total: 1,
    },
    requests: {
      generated_at: '2026-08-23T12:00:00.000Z',
      range: '24h',
      total: 1,
      offset: 0,
      limit: 100,
      items: [{
        sequence: 1,
        time: '2026-08-23T11:59:00.000Z',
        model,
        provider: 'openai',
        source: 'cli',
        result: 'success',
        input_tokens: 10,
        output_tokens: 20,
        reasoning_tokens: 0,
        cache_read_tokens: 0,
        cache_creation_tokens: 0,
        total_tokens: 30,
        latency_ns: 1000000,
        ttft_ns: 200000,
        generation_ns: 800000,
        tps: 25,
        cache_hit: false,
      }],
    },
    costs: { summary: { requests: 1, priced_requests: 0, unpriced_requests: 1 }, models: [], price_book_revision: 0 },
    priceBook: { prices: {}, revision: 0, sync_settings: { provider_priority: [], ignored_suffixes: [], mappings: [] } },
    // models.dev reference prices by model, for POST /prices/sync (batch and op:"restore").
    referencePrices: {},
    exchangeRate: null,
    modelsCatalog: null,
  };
}

// Starts the mock host for one scenario. Behaviour knobs:
//   denyKeys            Bearer keys rejected with 401 (auth-gate scenarios).
//   apiKeyInfoDelayMs   Delays /api-key-info to reproduce late tracking state.
//   priceEntryLimit     Entry limit the price book enforces for op:"set".
//   capture             Optional object; the helper pushes parsed bodies into
//                       capture.putPrices / capture.postSync / capture.postPreferences
//                       / capture.putLabels.
//   rawHandler          Optional (request, response, url) => bool; runs before
//                       the standard endpoints and returns true when handled —
//                       for binary or destructive-operation endpoints (backup,
//                       restore, reset). Combine with the returned
//                       updateFixtures(patch) to swap served data mid-scenario.
// Database instance contract: every management response names the current
// X-Store-Epoch, and every write (PUT /prices, POST /prices/sync, POST
// /preferences, PUT /api-key-labels) must send it back; a missing or stale
// value is refused with 409 {code:"store_epoch_mismatch"}. rotateEpoch()
// stands in for a restore, reset, or reconfiguration elsewhere.
// Price writes follow the plugin's single-entry contract: op:"set"/"delete"
// carry expected_entry_version, op:"settings" carries expected_settings_version,
// POST /prices/sync with op:"restore" carries both; a mismatch answers 409
// with the plugin's code, an unknown reference price 422
// reference_price_unmatched. A whole-book PUT (prices + expected_revision)
// is still accepted. PUT /prices and POST /prices/sync answer with the stored
// book and bump its revision by +1. A saved entry or settings are stored the
// way the plugin stores them: normalized as the server normalizes them, an
// untouched reference price keeping its provenance (storedPrice,
// serverStoredSettings).
// Panel fixtures whose price_book_revision is 0 or absent report the live
// revision; a scenario pins a non-zero value to describe skew.
// Returns { ready, resourceBase, managementBase, close, lastAuthHeader,
// resetLastAuthHeader, exchangeRateRequested, updateFixtures, rotateEpoch,
// storeEpoch, book, writeEpochs, reply }.
export function startDashboardServer({ dashboardHTML, pluginId, fixtures = defaultFixtures(), denyKeys = [], apiKeyInfoDelayMs = 0, priceEntryLimit = 0, capture = null, rawHandler = null }) {
  const fx = { ...defaultFixtures(), ...fixtures };
  const resourceBase = `/v0/resource/plugins/${pluginId}`;
  const managementBase = `/v0/management/plugins/${pluginId}`;
  let epochSequence = 1;
  let storeEpoch = `store-epoch-${epochSequence}`;
  let liveBook = normalizeBook(fx.priceBook, storeEpoch, priceEntryLimit || fx.priceEntryLimit);
  let liveLabels = labelsOf(fx.apiKeyInfo);
  let exchangeRateRequested = false;
  let lastAuthHeader = '';
  const writeEpochs = [];

  const commitBook = () => {
    liveBook.revision = Number(liveBook.revision || 0) + 1;
    liveBook = stampBook(liveBook, storeEpoch);
  };

  const server = createServer((request, response) => {
    const url = new URL(request.url, 'http://127.0.0.1');
    const sendJSON = (value, status = 200) => {
      response.writeHead(status, { ...JSON_HEADERS, [STORE_EPOCH_HEADER]: storeEpoch });
      response.end(JSON.stringify(value));
    };
    const rejectCode = (status, code, message) => sendJSON({ error: message, code }, status);
    const rejectUnauthorized = () => {
      response.writeHead(401, JSON_HEADERS);
      response.end(JSON.stringify({ error: 'invalid management key' }));
    };
    const readBody = async () => {
      let body = '';
      request.setEncoding('utf8');
      for await (const chunk of request) body += chunk;
      try {
        return JSON.parse(body || '{}');
      } catch {
        return {};
      }
    };
    // A write names the database instance it was prepared for.
    const epochAccepted = (path) => {
      writeEpochs.push({ path, epoch: request.headers[STORE_EPOCH_HEADER] ?? null });
      if (request.headers[STORE_EPOCH_HEADER] === storeEpoch) return true;
      rejectCode(409, 'store_epoch_mismatch', 'the statistics store was replaced; reload the page');
      return false;
    };
    const panel = (value) => (value && typeof value === 'object' && !Number(value.price_book_revision) && Number(liveBook.revision)
      ? { ...value, price_book_revision: Number(liveBook.revision) }
      : value);

    if (rawHandler && rawHandler(request, response, url) === true) {
      return;
    }
    if (url.pathname === `${resourceBase}/dashboard`) {
      response.writeHead(200, { 'content-type': 'text/html; charset=utf-8' });
      response.end(dashboardHTML);
      return;
    }
    if (url.pathname.startsWith(`${managementBase}/`)) {
      lastAuthHeader = request.headers.authorization || '';
      const key = lastAuthHeader.startsWith('Bearer ') ? lastAuthHeader.slice(7) : '';
      if (!key || denyKeys.includes(key)) {
        rejectUnauthorized();
        return;
      }
    }
    if (url.pathname === `${managementBase}/api-key-info`) {
      if (fx.apiKeyInfo === 'no-response') return;
      const payload = fx.apiKeyInfo && typeof fx.apiKeyInfo === 'object' ? { ...fx.apiKeyInfo, api_key_labels: { ...liveLabels } } : fx.apiKeyInfo;
      if (apiKeyInfoDelayMs > 0) {
        setTimeout(() => sendJSON(payload), apiKeyInfoDelayMs);
      } else {
        sendJSON(payload);
      }
      return;
    }
    if (url.pathname === `${managementBase}/api-key-labels` && request.method === 'PUT') {
      readBody().then((posted) => {
        if (capture) capture.putLabels.push(posted);
        if (!epochAccepted(url.pathname)) return;
        // A label can only be stored for a key the statistics still retain.
        const known = new Set(((fx.statsInitial && fx.statsInitial.api_keys) || []).map((item) => item && item.ref).filter(Boolean));
        const ref = known.has(posted.ref) ? posted.ref : null;
        if (!ref) {
          rejectCode(404, 'api_key_label_not_found', 'api key ref is not present in retained data');
          return;
        }
        if (posted.label) liveLabels[ref] = posted.label;
        else delete liveLabels[ref];
        sendJSON({ saved: true, ref, label: posted.label || '' });
      });
      return;
    }
    if (url.pathname === `${managementBase}/preferences`) {
      if (request.method === 'POST') {
        readBody().then((posted) => {
          if (capture) capture.postPreferences.push(posted);
          if (!epochAccepted(url.pathname)) return;
          if (typeof fx.preferencesPost === 'function') {
            sendJSON(fx.preferencesPost(posted));
            return;
          }
          sendJSON(posted);
        });
        return;
      }
      sendJSON(fx.preferences);
      return;
    }
    if (url.pathname === `${managementBase}/stats/health`) {
      if (fx.health === 'no-response') return;
      sendJSON(fx.health);
      return;
    }
    if (url.pathname === `${managementBase}/stats/initial`) {
      if (fx.statsInitial === 'no-response') return;
      sendJSON(panel(fx.statsInitial));
      return;
    }
    if (url.pathname === `${managementBase}/stats/trends`) {
      if (fx.statsTrends === 'no-response') return;
      sendJSON(panel(fx.statsTrends));
      return;
    }
    if (url.pathname === `${managementBase}/stats/groups`) {
      if (fx.statsGroups === 'no-response') return;
      sendJSON(panel(fx.statsGroups));
      return;
    }
    if (url.pathname === `${managementBase}/export`) {
      if (fx.exportSnapshot === 'no-response') return;
      sendJSON(fx.exportSnapshot || { requests: fx.requests.items || [], groups: fx.statsGroups.items || [], price_book_revision: liveBook.revision || 0 });
      return;
    }
    if (url.pathname === `${managementBase}/requests`) {
      if (fx.requests === 'no-response') return;
      sendJSON(panel(fx.requests));
      return;
    }
    if (url.pathname === `${managementBase}/costs`) {
      if (fx.costs === 'no-response') return;
      sendJSON(panel(fx.costs));
      return;
    }
    if (url.pathname === `${managementBase}/prices` && request.method === 'PUT') {
      readBody().then((posted) => {
        if (capture) capture.putPrices.push(posted);
        if (!epochAccepted(url.pathname)) return;
        if (posted.op === 'set' || posted.op === 'delete') {
          const known = Object.prototype.hasOwnProperty.call(liveBook.prices, posted.model);
          if ((posted.expected_entry_version ?? '') !== (known ? liveBook.entry_versions[posted.model] : '')) {
            rejectCode(409, 'price_entry_conflict', `the price of ${posted.model} changed before save`);
            return;
          }
          if (posted.op === 'set') {
            if (!known && Object.keys(liveBook.prices).length >= Number(liveBook.entry_limit)) {
              rejectCode(409, 'price_book_capacity', `the price book holds at most ${liveBook.entry_limit} entries`);
              return;
            }
            liveBook.prices = { ...liveBook.prices, [posted.model]: storedPrice(known ? liveBook.prices[posted.model] : null, posted.price) };
          } else {
            const { [posted.model]: removed, ...rest } = liveBook.prices;
            void removed;
            liveBook.prices = rest;
          }
          commitBook();
          sendJSON(liveBook);
          return;
        }
        if (posted.op === 'settings') {
          if (posted.expected_settings_version !== liveBook.settings_version) {
            rejectCode(409, 'sync_settings_conflict', 'the matching settings changed before save');
            return;
          }
          liveBook.sync_settings = serverStoredSettings(posted.sync_settings);
          commitBook();
          sendJSON(liveBook);
          return;
        }
        if (posted.op !== undefined) {
          sendJSON({ error: 'invalid model prices JSON' }, 400);
          return;
        }
        if (posted.expected_revision !== undefined && Number(posted.expected_revision) !== Number(liveBook.revision || 0)) {
          rejectCode(409, 'price_revision_conflict', `model prices changed before save (expected revision ${posted.expected_revision}, current ${liveBook.revision || 0})`);
          return;
        }
        liveBook = normalizeBook({ ...liveBook, prices: posted.prices ?? {}, sync_settings: posted.sync_settings ?? liveBook.sync_settings, revision: Number(liveBook.revision || 0) + 1 }, storeEpoch, priceEntryLimit || fx.priceEntryLimit);
        sendJSON(liveBook);
      });
      return;
    }
    if (url.pathname === `${managementBase}/prices/sync` && request.method === 'POST') {
      readBody().then((posted) => {
        if (capture) capture.postSync.push(posted);
        if (!epochAccepted(url.pathname)) return;
        if (posted.op === 'restore') {
          if ((posted.expected_entry_version ?? '') !== (liveBook.entry_versions[posted.model] || '')) {
            rejectCode(409, 'price_entry_conflict', `the price of ${posted.model} changed before the restore`);
            return;
          }
          if (posted.expected_settings_version !== liveBook.settings_version) {
            rejectCode(409, 'sync_settings_conflict', 'the matching settings changed before the restore');
            return;
          }
          const reference = (fx.referencePrices || {})[posted.model];
          if (!reference) {
            rejectCode(422, 'reference_price_unmatched', `models.dev has no price for ${posted.model}`);
            return;
          }
          liveBook.prices = { ...liveBook.prices, [posted.model]: { ...serverStoredPrice(reference), source: 'models.dev', catalog_provider: reference.catalog_provider || '', catalog_model: reference.catalog_model || '', updated_at: new Date().toISOString() } };
          commitBook();
          sendJSON(liveBook);
          return;
        }
        if (posted.op !== undefined) {
          sendJSON({ error: 'invalid model price synchronization JSON' }, 400);
          return;
        }
        if (posted.expected_revision !== undefined && Number(posted.expected_revision) !== Number(liveBook.revision || 0)) {
          rejectCode(409, 'price_revision_conflict', `model prices changed before synchronization (expected revision ${posted.expected_revision}, current ${liveBook.revision || 0})`);
          return;
        }
        // Batch synchronization keeps prices that were edited by hand: only a missing or models.dev entry takes the reference price.
        for (const model of posted.models || []) {
          const reference = (fx.referencePrices || {})[model];
          if (!reference || (liveBook.prices[model] && liveBook.prices[model].source !== 'models.dev')) continue;
          liveBook.prices = { ...liveBook.prices, [model]: { ...serverStoredPrice(reference), source: 'models.dev', catalog_provider: reference.catalog_provider || '', catalog_model: reference.catalog_model || '', updated_at: new Date().toISOString() } };
        }
        commitBook();
        sendJSON(liveBook);
      });
      return;
    }
    if (url.pathname === `${managementBase}/prices`) {
      if (fx.priceBook === 'no-response') return;
      sendJSON(liveBook);
      return;
    }
    if (url.pathname === `${managementBase}/exchange-rate`) {
      exchangeRateRequested = true;
      sendJSON(fx.exchangeRate ?? {});
      return;
    }
    if (url.pathname === '/v1/models') {
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify(fx.modelsCatalog ?? {}));
      return;
    }
    sendJSON({});
  });

  const listening = new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(0, '127.0.0.1', resolve);
  });

  const ready = listening.then(() => {
    const address = server.address();
    return `http://127.0.0.1:${address.port}${resourceBase}/dashboard`;
  });

  return {
    ready,
    resourceBase,
    managementBase,
    close: () => server.close(),
    lastAuthHeader: () => lastAuthHeader,
    resetLastAuthHeader: () => { lastAuthHeader = ''; },
    exchangeRateRequested: () => exchangeRateRequested,
    updateFixtures: (patch) => {
      Object.assign(fx, patch);
      if (patch.apiKeyInfo && typeof patch.apiKeyInfo === 'object') liveLabels = labelsOf(patch.apiKeyInfo);
    },
    // Stands in for a database instance that was restored, reset, or reconfigured elsewhere.
    rotateEpoch: () => {
      epochSequence += 1;
      storeEpoch = `store-epoch-${epochSequence}`;
      liveBook = stampBook(liveBook, storeEpoch);
      return storeEpoch;
    },
    storeEpoch: () => storeEpoch,
    book: () => liveBook,
    // Replaces the served price book wholesale (a restored database) without touching its revision.
    setBook: (raw) => { liveBook = normalizeBook(raw, storeEpoch, priceEntryLimit || fx.priceEntryLimit); },
    writeEpochs: () => writeEpochs.slice(),
    // For raw handlers: answers a management request the way the standard endpoints do (JSON body, current X-Store-Epoch).
    reply: (response, value, status = 200) => {
      response.writeHead(status, { ...JSON_HEADERS, [STORE_EPOCH_HEADER]: storeEpoch });
      response.end(JSON.stringify(value));
    },
  };
}

function labelsOf(apiKeyInfo) {
  return apiKeyInfo && typeof apiKeyInfo === 'object' ? { ...(apiKeyInfo.api_key_labels || {}) } : {};
}

// Standard success-path authentication: fill the key, submit, wait for the
// first data wave, and require the auth page to disappear. Pass `frame` (a
// playwright Frame) when the dashboard runs inside an iframe of a parent page.
export async function authenticate(page, { managementBase, key, waitFor = ['stats/initial', 'requests', 'stats/groups'], frame = null }) {
  const scope = frame ?? page;
  const authView = scope.locator('#authView');
  await authView.waitFor({ state: 'visible' });
  const settled = Promise.all(waitFor.map((endpoint) =>
    page.waitForResponse((response) => new URL(response.url()).pathname === `${managementBase}/${endpoint}`),
  ));
  await scope.locator('#authKeyInput').fill(key);
  await scope.locator('#authSubmit').click();
  await settled;
  if (await authView.evaluate((node) => !node.hidden)) {
    throw new Error('auth page must disappear after successful verification');
  }
}

// Installs the in-page export capture (blob + suggested filename pairs) into a
// browser context and returns a reader. Headless browsers block silent
// multi-file downloads, so observing the blob/anchor pair is the stable seam
// for export assertions.
export function installExportCapture(context) {
  void context.addInitScript(() => {
    window.__exports = [];
    const originalCreateObjectURL = URL.createObjectURL;
    URL.createObjectURL = function (blob) {
      window.__exports.push({ name: null, blob, type: blob.type, size: blob.size });
      return originalCreateObjectURL.call(this, blob);
    };
    const originalAnchorClick = HTMLAnchorElement.prototype.click;
    HTMLAnchorElement.prototype.click = function () {
      if (this.download) {
        const pending = window.__exports.length ? window.__exports[window.__exports.length - 1] : null;
        if (pending && pending.name === null) pending.name = this.download;
      }
      return originalAnchorClick.call(this);
    };
  });
}

// Waits until at least `count` exports have been captured in the page.
export async function waitForExports(page, count, timeout = 10000) {
  await page.waitForFunction((expected) => window.__exports.length >= expected, count, { timeout });
}

// Reads every captured export (name, media type, BOM bytes and text body).
export async function readCapturedExports(page) {
  return page.evaluate(async () => {
    const out = [];
    for (const item of window.__exports) {
      const head = Array.from(new Uint8Array(await item.blob.slice(0, 3).arrayBuffer()));
      out.push({ name: item.name, type: item.type, size: item.size, head, text: await item.blob.text() });
    }
    return out;
  });
}

// Loads the shipped locale catalogs so assertions compare against the real
// translations instead of duplicated literals.
export async function loadLocaleCatalogs(localesDir, specs) {
  const catalogs = {};
  for (const spec of specs) {
    catalogs[spec.code] = JSON.parse(await readFile(`${localesDir}/${spec.file}`, 'utf8'));
  }
  return catalogs;
}
