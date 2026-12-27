// Reset, restore, and API-key label ordering of the dashboard, driven against
// the mock host: the page state after the statistics were emptied or the
// database instance was replaced (post-reset and post-restore UI states), the
// store epoch every write names, and the label save/read races.
import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';
import {
  readDashboardFile, startDashboardServer, defaultFixtures, healthFixtures,
  loadLocaleCatalogs, STORE_EPOCH_HEADER,
} from './helpers.mjs';

const [htmlPath, chromePath, localesDir] = process.argv.slice(2);
if (!htmlPath || !chromePath || !localesDir) {
  throw new Error('usage: node test/dashboard_lifecycle.mjs <dashboard-html-path> <google-chrome-path> <locales-dir>');
}
const original = (await readDashboardFile(htmlPath)).toString();
// Exposes the poll timer without replacing any data-loading function.
const marker = "if(!pluginID){text('error',t('error.missingPluginID'));return;}";
assert.ok(original.includes(marker));
const dashboardHTML = original.replace(marker, `window.__lifecycle={stop:function(){clearInterval(refreshTimer);},fastPoll:function(ms){clearInterval(refreshTimer);refreshTimer=setInterval(pollTick,ms);}};${marker}`);
const en = (await loadLocaleCatalogs(localesDir, [{ code: 'en', file: 'en.json' }])).en;
const text = (key, values = {}) => en[key].replace(/\{([^}]+)\}/g, (_, name) => String(values[name]));

const REF_A = 'g1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';
const REF_B = 'g2:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb';
const REF_C = 'g3:cccccccccccccccccccccccccccccccc';
const KEY_NAME = { [REF_A]: 'sk-aaa…', [REF_B]: 'sk-bbb…', [REF_C]: 'sk-ccc…' };
const keys = (...refs) => refs.map((ref) => ({ ref, key: KEY_NAME[ref], status: 'available' }));
const group = (model, source, ref, requests, tokens) => ({
  model, provider: 'openai', source, executor_type: 'openai', auth_type: 'api_key', service_tier: '', reasoning_effort: '',
  requests, failed_requests: 0, input_tokens: tokens / 2, output_tokens: tokens / 2, reasoning_tokens: 0,
  cache_read_tokens: 0, cache_creation_tokens: 0, total_tokens: tokens,
  average_ttft_ns: 200000, average_latency_ns: 1000000,
  api_key_ref: ref, api_key: KEY_NAME[ref], api_key_status: 'available', price_source: 'manual',
});
const request = (sequence, model, result) => ({
  sequence, time: `2026-08-23T11:5${sequence}:00.000Z`, model, provider: 'openai', source: 'cli', result,
  input_tokens: 10, output_tokens: 20, reasoning_tokens: 0, cache_read_tokens: 0, cache_creation_tokens: 0,
  total_tokens: 30, latency_ns: 1000000, ttft_ns: 200000, generation_ns: 800000, tps: 25, cache_hit: false,
});
const requestPage = (items) => ({ generated_at: '2026-08-23T12:00:00.000Z', range: '24h', total: items.length, offset: 0, limit: 100, items });
const cost = (requests, total) => ({
  requests, priced_requests: requests, unpriced_requests: 0, input_usd: total / 2, output_usd: total / 2,
  reasoning_usd: 0, cache_read_usd: 0, cache_creation_usd: 0, cache_creation_1h_usd: 0, total_usd: total, coverage: 'complete',
});
const point = (hour, model, requests, tokens) => ({ hour, model, requests, input_tokens: tokens / 2, output_tokens: tokens / 2, total_tokens: tokens });
const emptyHealth = () => {
  const health = healthFixtures({ model: 'm-a' });
  const blank = (bucket) => ({ ...bucket, requests: 0, failed_requests: 0, latency_samples: 0, ttft_samples: 0 });
  return { ...health, day: health.day.map(blank), days: health.days.map(blank), calls: [] };
};

// The statistics before the operation: two models, two sources, two keys, one labelled.
const BEFORE = {
  apiKeyInfo: { api_key_tracking_enabled: true, api_key_uses_default_secret: false, api_key_labels: { [REF_A]: 'Team A' } },
  health: healthFixtures({ model: 'm-a' }),
  preferences: { request_page_size: 1, dimension_page_size: 1, token_display_mode: 'B' },
  statsInitial: {
    generated_at: '2026-08-23T12:00:00.000Z', last_used: '2026-08-23T11:59:00.000Z',
    models: [
      { model: 'm-a', provider: 'openai', requests: 5, input_tokens: 250, output_tokens: 250, total_tokens: 500 },
      { model: 'm-b', provider: 'openai', requests: 4, input_tokens: 200, output_tokens: 200, total_tokens: 400 },
    ],
    all_models: ['m-a', 'm-b'], sources: ['cli', 'ide'], api_keys: keys(REF_A, REF_B), has_untitled_model: false, bucket_seconds: 86400,
  },
  statsTrends: {
    model_series: [point('2026-08-23T10:00:00Z', 'm-a', 3, 300), point('2026-08-23T11:00:00Z', 'm-a', 2, 200), point('2026-08-23T10:00:00Z', 'm-b', 4, 400)],
    bucket_seconds: 86400,
  },
  statsGroups: { items: [group('m-a', 'cli', REF_A, 3, 300), group('m-a', 'ide', REF_A, 2, 200), group('m-b', 'cli', REF_B, 4, 400)], total: 3 },
  requests: requestPage([request(1, 'm-a', 'success'), request(2, 'm-a', 'success'), request(3, 'm-a', 'failed')]),
  costs: { summary: cost(9, 0.5), models: [{ model: 'm-a', ...cost(5, 0.3) }, { model: 'm-b', ...cost(4, 0.2) }], price_book_revision: 0 },
  priceBook: { prices: { 'm-a': { input: 1, output: 2, cache_read: 0.1, cache_creation: 1.25, source: 'manual' } }, revision: 3, sync_settings: { provider_priority: ['openai'], ignored_suffixes: [], mappings: [] } },
};
// After a reset: no statistics, keys, or labels; prices and preferences are untouched by the server.
const AFTER_RESET = {
  apiKeyInfo: { api_key_tracking_enabled: true, api_key_uses_default_secret: false, api_key_labels: {} },
  health: emptyHealth(),
  preferences: BEFORE.preferences,
  statsInitial: { generated_at: '2026-08-23T12:00:00.000Z', last_used: '0001-01-01T00:00:00.000Z', models: [], sources: [], api_keys: [], has_untitled_model: false, bucket_seconds: 86400 },
  statsTrends: { model_series: [], bucket_seconds: 86400 },
  statsGroups: { items: [], total: 0 },
  requests: requestPage([]),
  costs: { summary: cost(0, 0), models: [], price_book_revision: 0 },
  priceBook: BEFORE.priceBook,
};
// The restored backup: another model, another key, its own preferences and prices, two pages.
const RESTORED = {
  apiKeyInfo: { api_key_tracking_enabled: true, api_key_uses_default_secret: false, api_key_labels: { [REF_C]: 'Restored key' } },
  health: healthFixtures({ model: 'm-restored' }),
  preferences: { request_page_size: 1, dimension_page_size: 1, token_display_mode: 'm' },
  statsInitial: {
    generated_at: '2026-08-23T12:00:00.000Z', last_used: '2026-08-23T11:59:00.000Z',
    models: [{ model: 'm-restored', provider: 'anthropic', requests: 5, input_tokens: 250, output_tokens: 250, total_tokens: 500 }],
    all_models: ['m-restored'], sources: ['cli'], api_keys: keys(REF_C), has_untitled_model: false, bucket_seconds: 86400,
  },
  statsTrends: { model_series: [point('2026-08-23T10:00:00Z', 'm-restored', 3, 300), point('2026-08-23T11:00:00Z', 'm-restored', 2, 200)], bucket_seconds: 86400 },
  statsGroups: { items: [group('m-restored', 'cli', REF_C, 3, 300), group('m-restored', 'cli', REF_C, 2, 200)], total: 2 },
  requests: requestPage([request(1, 'm-restored', 'success'), request(2, 'm-restored', 'success'), request(3, 'm-restored', 'failed')]),
  costs: { summary: cost(5, 0.9), models: [{ model: 'm-restored', ...cost(5, 0.9) }], price_book_revision: 0 },
  priceBook: { prices: { 'm-restored': { input: 3, output: 6, cache_read: 0.3, cache_creation: 3.75, source: 'models.dev' } }, revision: 7, sync_settings: { provider_priority: [], ignored_suffixes: [], mappings: [] } },
};

const capture = { putPrices: [], postSync: [], postPreferences: [], putLabels: [] };
const state = { reset: 'ok', restore: 'ok', hold: '', failNextInitial: false, holdFor401: false, labelDelayMs: 0 };
const held = [];
const writes = { reset: [], restore: [] };
const held401 = [];
const FAKE_DB = Buffer.from('BOLTDB-FAKE-BACKUP-FOR-LIFECYCLE-TEST');
const host = startDashboardServer({
  dashboardHTML,
  pluginId: 'lifecycle-browser-test',
  fixtures: BEFORE,
  capture,
  rawHandler(request, response, url) {
    const path = url.pathname;
    const base = host.managementBase;
    if (!path.startsWith(`${base}/`)) return false;
    if (request.method === 'POST' && (path === `${base}/reset` || path === `${base}/restore`)) {
      const isReset = path === `${base}/reset`;
      const chunks = [];
      request.on('data', (chunk) => chunks.push(chunk));
      request.on('end', () => {
        const finish = () => completeOperation(response, isReset, { epoch: request.headers[STORE_EPOCH_HEADER] ?? null, body: Buffer.concat(chunks).toString('utf8') });
        if (state.hold === (isReset ? 'reset' : 'restore')) { held.push(finish); return; }
        finish();
      });
      return true;
    }
    if (state.failNextInitial && path === `${base}/stats/initial`) {
      state.failNextInitial = false;
      host.reply(response, { error: 'statistics unavailable' }, 500);
      return true;
    }
    if (state.holdFor401 && (path === `${base}/requests` || path === `${base}/costs`)) {
      held401.push(response);
      return true;
    }
    if (state.labelDelayMs && request.method === 'PUT' && path === `${base}/api-key-labels`) {
      let body = '';
      request.on('data', (chunk) => { body += chunk; });
      request.on('end', () => {
        const posted = JSON.parse(body);
        capture.putLabels.push(posted);
        setTimeout(() => {
          host.updateFixtures({ apiKeyInfo: { ...BEFORE.apiKeyInfo, api_key_labels: posted.label ? { [posted.ref]: posted.label } : {} } });
          host.reply(response, { saved: true, ref: posted.ref, label: posted.label || '' });
        }, state.labelDelayMs);
      });
      return true;
    }
    return false;
  },
});
// Stands in for the server side of both operations: the request is recorded, refused, or completed by replacing the database instance.
const completeOperation = (response, isReset, entry) => {
  writes[isReset ? 'reset' : 'restore'].push(entry);
  if ((isReset ? state.reset : state.restore) === 'fail') {
    host.reply(response, { error: isReset ? 'reset failed: disk full' : 'restore backup failed' }, 500);
    return;
  }
  if (entry.epoch !== host.storeEpoch()) {
    host.reply(response, { error: 'the statistics store was replaced; reload the page', code: 'store_epoch_mismatch' }, 409);
    return;
  }
  // Both operations replace the database instance: the epoch rotates and the served data changes with it.
  host.rotateEpoch();
  host.updateFixtures(isReset ? AFTER_RESET : RESTORED);
  host.setBook((isReset ? AFTER_RESET : RESTORED).priceBook);
  host.reply(response, isReset ? { reset: true, reset_at: '2026-08-23T12:00:00.000Z' } : { restored: true, restored_at: '2026-08-23T12:00:00.000Z' });
};
const serveBefore = () => {
  host.updateFixtures(BEFORE);
  host.setBook(BEFORE.priceBook);
};
const base = host.managementBase;

const browser = await chromium.launch({ executablePath: chromePath, headless: true });
const results = [];
const check = (name, ok, detail = '') => {
  results.push({ name, ok });
  console.log(`${ok ? 'PASS' : 'FAIL'} ${name}${ok ? '' : ` — ${detail}`}`);
};
const until = async (condition, message) => {
  const deadline = Date.now() + 5000;
  while (!condition()) {
    if (Date.now() >= deadline) throw new Error(message);
    await new Promise((resolve) => setTimeout(resolve, 10));
  }
};
// Every management request is logged with the store epoch it names and counted while in flight.
const trackers = new WeakMap();
const openManagement = (page, log, managementBase = base) => {
  const tracker = { inFlight: 0 };
  trackers.set(page, tracker);
  const isManagement = (request) => new URL(request.url()).pathname.startsWith(`${managementBase}/`);
  page.on('request', (request) => {
    if (!isManagement(request)) return;
    tracker.inFlight++;
    const url = new URL(request.url());
    log.push({ method: request.method(), path: url.pathname.slice(managementBase.length), search: url.search, epoch: request.headers()[STORE_EPOCH_HEADER] ?? null });
  });
  const done = (request) => { if (isManagement(request)) tracker.inFlight--; };
  page.on('requestfinished', done);
  page.on('requestfailed', done);
};
// Waits until no management request has been in flight for 350 ms.
const settle = async (page) => {
  const tracker = trackers.get(page);
  const deadline = Date.now() + 15000;
  let idleSince = null;
  while (Date.now() < deadline) {
    if (tracker.inFlight > 0) idleSince = null;
    else {
      if (idleSince === null) idleSince = Date.now();
      if (Date.now() - idleSince >= 350) return;
    }
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
  throw new Error('the page did not settle');
};
const read = (page) => page.evaluate(() => ({
  calls: document.getElementById('totalCalls').textContent,
  cost: document.getElementById('estimatedCost').textContent,
  resetModelHidden: document.getElementById('resetModelButton').hidden,
  subtitleHidden: document.getElementById('analysisSubtitle').hidden,
  groupCount: document.getElementById('groupCountValue').textContent,
  requestCount: document.getElementById('requestCountValue').textContent,
  emptyRows: Array.from(document.querySelectorAll('#groups tr td.empty, #requestRows tr td.empty')).map((node) => node.textContent),
  pager: ['dimensionPrev', 'dimensionNext', 'requestPrev', 'requestNext'].map((id) => document.getElementById(id).disabled),
  resultFilter: document.getElementById('requestResultFilter').value,
  keyFilter: document.getElementById('apiKeyFilterValue').textContent,
  keyOptions: Array.from(document.querySelectorAll('#apiKeyFilterMenu input[type=checkbox][data-api-key-ref]')).map((node) => ({ ref: node.dataset.apiKeyRef, label: node.parentElement.textContent.trim() })),
  groupsText: document.getElementById('groups').textContent,
  healthRate: document.getElementById('healthHeroRate').textContent,
  zoomInDisabled: document.getElementById('analysisZoomInButton').disabled,
  tokenUnit: document.getElementById('tokenUnitButton').textContent,
  storeNoticeHidden: document.getElementById('storeNotice')?.hidden,
  error: document.getElementById('error').textContent,
  authHidden: document.getElementById('authView').hidden,
}));
const queryOf = (entries) => new URLSearchParams(entries.at(-1).search);
const posts = (entries, path) => entries.filter((entry) => entry.method === 'POST' && entry.path === path);
const contextFor = async (key) => {
  const context = await browser.newContext({ locale: 'en-US', timezoneId: 'UTC' });
  await context.addInitScript((value) => {
    sessionStorage.setItem('tokens-statistic-key', value);
  }, key);
  return context;
};
// Opens the dashboard on the current server data and waits for the first data wave.
const openPage = async (context, { origin = null, calls = '9' } = {}) => {
  const page = await context.newPage();
  const log = [];
  const errors = [];
  openManagement(page, log);
  page.on('pageerror', (error) => errors.push(String(error)));
  page.on('dialog', (dialog) => {
    void (dialog.type() === 'prompt' ? dialog.accept('reset') : dialog.accept());
  });
  await page.goto(origin ?? await host.ready, { waitUntil: 'domcontentloaded' });
  await page.waitForFunction((want) => document.getElementById('totalCalls').textContent === want && document.getElementById('refreshButton').disabled === false, calls, { timeout: 10000 });
  await settle(page);
  await page.evaluate(() => window.__lifecycle.stop());
  return { page, log, errors };
};
// Brings the page into a state that a reset or restore has to clear: drill-down, key and result filters, page 2 of both tables.
// Requests are observed through the page's request log: a filter change may legitimately skip a panel when its data is current.
const reachBusyState = async (page, log) => {
  const sentSince = (start, path, predicate) => log.slice(start).some((entry) => entry.path === path && predicate(new URLSearchParams(entry.search)));
  let start = log.length;
  await page.locator('.dimension-table .model-cell').first().click();
  await until(() => sentSince(start, '/stats/groups', (query) => query.get('model') === 'm-a') && sentSince(start, '/requests', (query) => query.get('model') === 'm-a'), 'the drill-down did not reload the tables');
  await settle(page);
  start = log.length;
  await page.locator('#apiKeyFilterButton').click();
  await page.locator(`#apiKeyFilterMenu input[type=checkbox][data-api-key-ref="${REF_A}"]`).check();
  await until(() => sentSince(start, '/stats/groups', (query) => query.get('api_key_ref') === REF_A), 'the key filter did not reach the model table');
  await page.locator('#apiKeyFilterButton').click();
  await settle(page);
  start = log.length;
  await page.locator('#requestResultFilter').selectOption('success');
  await until(() => sentSince(start, '/requests', (query) => query.get('result') === 'success'), 'the result filter did not reach the request table');
  await settle(page);
  await page.locator('#dimensionNext').click();
  await page.waitForFunction(() => document.getElementById('dimensionPrev').disabled === false);
  await page.locator('#requestNext').click();
  await page.waitForFunction(() => document.getElementById('requestPrev').disabled === false);
  await settle(page);
};
const triggerRestore = async (page) => {
  const answered = page.waitForResponse((response) => new URL(response.url()).pathname === `${base}/restore`);
  await page.locator('#exportButton').click();
  await page.locator('#exportMenu').waitFor({ state: 'visible' });
  const choosing = page.waitForEvent('filechooser');
  await page.locator('#restoreBackup').click();
  const chooser = await choosing;
  await chooser.setFiles({ name: 'lifecycle-backup.db', mimeType: 'application/octet-stream', buffer: FAKE_DB });
  return answered;
};
const closePricing = async (page) => {
  await page.locator('#cancelPricing').click();
  await page.locator('#pricingDialog').waitFor({ state: 'hidden' });
};
async function section(name, run) {
  try {
    await run();
  } catch (error) {
    check(name, false, String(error && error.stack ? error.stack : error).split('\n').slice(0, 4).join(' | '));
  }
}

try {
  const KEY_A = 'lifecycle-browser-key';
  const KEY_B = 'lifecycle-second-key';

  // ── Reset: everything the page showed from the emptied database goes.
  await section('reset: page state', async () => {
    serveBefore();
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    await reachBusyState(page, log);
    const epoch = host.storeEpoch();
    const start = log.length;
    check('reset: the page starts on page 2 with filters set', (await read(page)).pager[0] === false);
    const answered = page.waitForResponse((response) => new URL(response.url()).pathname === `${base}/reset`);
    await page.locator('#resetButton').click();
    await answered;
    await page.waitForFunction(() => document.getElementById('totalCalls').textContent === '0' && document.getElementById('refreshButton').disabled === false);
    await settle(page);
    const after = log.slice(start);
    const groups = queryOf(after.filter((entry) => entry.path === '/stats/groups'));
    const requests = queryOf(after.filter((entry) => entry.path === '/requests'));
    const dom = await read(page);
    const write = writes.reset.at(-1);
    check('reset: names the store epoch the page read', Boolean(write) && write.epoch === epoch, JSON.stringify(write));
    check('reset: body and single submission', writes.reset.length === 1 && JSON.parse(write.body).confirm === 'reset');
    check('reset: cards and tables reloaded from the emptied store', dom.calls === '0' && dom.groupCount === '0' && dom.requestCount === '0' && dom.emptyRows.length === 2, JSON.stringify(dom));
    check('reset: old cost and cost cache cleared', dom.cost === '$0.00', dom.cost);
    check('reset: drill-down and model filter cleared', dom.resetModelHidden && dom.subtitleHidden && !groups.has('model') && !groups.has('scope_model') && !groups.has('source'), JSON.stringify(dom) + groups);
    check('reset: key filter, candidates, and labels cleared', dom.keyFilter === en['apiKey.all'] && dom.keyOptions.length === 0 && !groups.has('api_key_ref'), JSON.stringify(dom.keyOptions) + groups);
    check('reset: both tables back on page 1', dom.pager.every(Boolean) && groups.get('offset') === '0' && requests.get('offset') === '0', JSON.stringify(dom.pager));
    check('reset: request result filter kept', dom.resultFilter === 'success' && requests.get('result') === 'success');
    check('reset: health panel cleared', dom.healthRate === '—', dom.healthRate);
    check('reset: trends cleared', dom.zoomInDisabled);
    check('reset: no preference written around the operation', posts(after, '/preferences').length === 0, JSON.stringify(posts(after, '/preferences')));
    check('reset: preferences kept', dom.tokenUnit === 'B', dom.tokenUnit);
    check('reset: no stale notice, no error', dom.storeNoticeHidden === true && dom.error === '', JSON.stringify(dom));
    await page.locator('#pricingButton').click();
    await page.locator('#pricingDialog').waitFor({ state: 'visible' });
    check('reset: prices kept', await page.locator('#priceList tr[data-model="m-a"]').count() === 1);
    await closePricing(page);
    check('reset: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Reset refused by the server: the page keeps its data and stays usable.
  await section('reset: failure keeps the page', async () => {
    serveBefore();
    state.reset = 'fail';
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    const epoch = host.storeEpoch();
    const answered = page.waitForResponse((response) => new URL(response.url()).pathname === `${base}/reset`);
    await page.locator('#resetButton').click();
    await answered;
    await page.waitForFunction(() => document.getElementById('error').textContent.includes('reset failed: disk full'));
    const refused = await read(page);
    check('reset failure: statistics intact', refused.calls === '9' && refused.cost === '$0.50', JSON.stringify(refused));
    check('reset failure: reported, page not marked stale', refused.storeNoticeHidden === true && refused.error.includes('reset failed: disk full'), refused.error);
    check('reset failure: request carried the epoch', writes.reset.at(-1).epoch === epoch);
    state.reset = 'ok';
    const start = log.length;
    const reloaded = page.waitForResponse((response) => new URL(response.url()).pathname === `${base}/stats/initial`);
    await page.locator('#refreshButton').click();
    await reloaded;
    await page.waitForFunction(() => document.getElementById('refreshButton').disabled === false);
    await settle(page);
    const again = await read(page);
    check('reset failure: normal operation afterwards', again.calls === '9' && again.error === '' && log.slice(start).some((entry) => entry.path === '/stats/groups'), JSON.stringify(again));
    check('reset failure: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Restore: the page shows the restored database only, on its own preferences and prices.
  await section('restore: page state', async () => {
    serveBefore();
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    await reachBusyState(page, log);
    const epoch = host.storeEpoch();
    const start = log.length;
    await triggerRestore(page);
    await page.waitForFunction(() => document.getElementById('totalCalls').textContent === '5' && document.getElementById('refreshButton').disabled === false, null, { timeout: 10000 });
    await settle(page);
    const after = log.slice(start);
    const groups = queryOf(after.filter((entry) => entry.path === '/stats/groups'));
    const requests = queryOf(after.filter((entry) => entry.path === '/requests'));
    const dom = await read(page);
    const write = writes.restore.at(-1);
    check('restore: names the store epoch the page read', Boolean(write) && write.epoch === epoch && write.body === FAKE_DB.toString('utf8'), JSON.stringify(write));
    check('restore: epoch rotated by the server', host.storeEpoch() !== epoch);
    check('restore: cards show the restored totals', dom.calls === '5' && dom.cost === '$0.90', JSON.stringify(dom));
    check('restore: tables show the restored rows on page 1', dom.groupsText.includes('m-restored') && dom.pager[0] === true && dom.pager[1] === false && groups.get('offset') === '0' && requests.get('offset') === '0', JSON.stringify(dom) + groups);
    check('restore: drill-down and model filter cleared', dom.resetModelHidden && dom.subtitleHidden && !groups.has('model') && !groups.has('scope_model') && !groups.has('source'), JSON.stringify(dom) + groups);
    check('restore: key filter cleared, candidates and labels re-read', dom.keyFilter === en['apiKey.all'] && dom.keyOptions.length === 1 && dom.keyOptions[0].ref === REF_C && dom.keyOptions[0].label === 'Restored key' && !groups.has('api_key_ref'), JSON.stringify(dom.keyOptions) + groups);
    check('restore: request result filter kept', dom.resultFilter === 'success' && requests.get('result') === 'success');
    check('restore: preferences re-read from the backup', dom.tokenUnit === 'M', dom.tokenUnit);
    check('restore: no stale notice, no error', dom.storeNoticeHidden === true && dom.error === '', JSON.stringify(dom));
    await page.locator('#pricingButton').click();
    await page.locator('#pricingDialog').waitFor({ state: 'visible' });
    check('restore: prices re-read from the backup', await page.locator('#priceList tr[data-model="m-restored"]').count() === 1 && await page.locator('#priceList tr[data-model="m-a"]').count() === 0);
    await closePricing(page);
    const saves = log.length;
    await page.locator('#tokenUnitButton').click();
    await until(() => posts(log.slice(saves), '/preferences').length === 1, 'the preference save did not arrive');
    const save = posts(log.slice(saves), '/preferences')[0];
    check('restore: later writes name the new store epoch', save.epoch === host.storeEpoch() && capture.postPreferences.at(-1).token_display_mode === 'B' && (await read(page)).tokenUnit === 'B', JSON.stringify(save));
    check('restore: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Restore refused: the page keeps its data and stays usable.
  await section('restore: failure keeps the page', async () => {
    serveBefore();
    state.restore = 'fail';
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    const answered = await triggerRestore(page);
    await answered;
    await page.waitForFunction(() => document.getElementById('error').textContent.includes('restore backup failed'));
    const refused = await read(page);
    check('restore failure: statistics intact', refused.calls === '9' && refused.cost === '$0.50', JSON.stringify(refused));
    check('restore failure: reported, page not marked stale', refused.storeNoticeHidden === true && refused.authHidden, refused.error);
    state.restore = 'ok';
    const start = log.length;
    const reloaded = page.waitForResponse((response) => new URL(response.url()).pathname === `${base}/stats/initial`);
    await page.locator('#refreshButton').click();
    await reloaded;
    await page.waitForFunction(() => document.getElementById('refreshButton').disabled === false);
    await settle(page);
    const again = await read(page);
    check('restore failure: normal operation afterwards', again.calls === '9' && again.error === '' && log.slice(start).some((entry) => entry.path === '/stats/groups'), JSON.stringify(again));
    check('restore failure: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Restore succeeded but the statistics cannot be loaded: an empty page and a clear notice, never the previous data.
  await section('restore: reload failure', async () => {
    serveBefore();
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    await reachBusyState(page, log);
    state.failNextInitial = true;
    await triggerRestore(page);
    await page.waitForFunction(() => document.getElementById('error').textContent.length > 0);
    await settle(page);
    const blank = await read(page);
    check('restore reload failure: says the backup is restored but the page did not reload', blank.error === text('backup.restoredReloadFailed', { message: 'statistics unavailable' }), JSON.stringify(blank.error));
    check('restore reload failure: cards carry no number of the previous database', blank.calls === '—' && blank.cost === '—' && blank.healthRate === '—', JSON.stringify(blank));
    check('restore reload failure: tables emptied', blank.groupCount === '0' && blank.requestCount === '0' && blank.emptyRows.length === 2, JSON.stringify(blank));
    // The statistics themselves could not be read, so the page holds no key candidate of either database.
    check('restore reload failure: filters cleared except the result filter', blank.resetModelHidden && blank.subtitleHidden && blank.resultFilter === 'success' && blank.keyOptions.length === 0, JSON.stringify(blank));
    check('restore reload failure: preferences of the backup applied', blank.tokenUnit === 'M', blank.tokenUnit);
    // Old database prices must never stay in memory after a restore whose statistics reload failed.
    await page.locator('#pricingButton').click();
    await page.locator('#pricingDialog').waitFor({ state: 'visible' });
    await page.waitForFunction(() => document.querySelectorAll('#priceList tr[data-model="m-restored"]').length === 1, null, { timeout: 5000 });
    check('restore reload failure: previous database prices cleared and restored prices loaded on demand', await page.locator('#priceList tr[data-model="m-restored"]').count() === 1 && await page.locator('#priceList tr[data-model="m-a"]').count() === 0);
    await closePricing(page);
    const reloaded = page.waitForResponse((response) => new URL(response.url()).pathname === `${base}/stats/initial`);
    await page.locator('#refreshButton').click();
    await reloaded;
    await page.waitForFunction(() => document.getElementById('totalCalls').textContent === '5' && document.getElementById('refreshButton').disabled === false);
    await settle(page);
    const again = await read(page);
    check('restore reload failure: the next load shows the restored data', again.calls === '5' && again.cost === '$0.90' && again.error === '', JSON.stringify(again));
    check('restore reload failure: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Restore for a database instance that was already replaced: refused, the page asks for a reload and writes nothing.
  await section('restore: replaced store', async () => {
    serveBefore();
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    host.rotateEpoch();
    const answered = await triggerRestore(page);
    await answered;
    await page.waitForFunction(() => document.getElementById('storeNotice') && document.getElementById('storeNotice').hidden === false, null, { timeout: 5000 });
    await settle(page);
    const stale = await read(page);
    check('replaced store: restore refused with 409', writes.restore.at(-1) !== undefined && (await answered).status() === 409, String((await answered).status()));
    check('replaced store: page says the store was replaced', stale.error.includes(en['store.stale']) && stale.storeNoticeHidden === false, JSON.stringify(stale));
    check('replaced store: last data still shown, session kept', stale.calls === '9' && stale.authHidden, JSON.stringify(stale));
    const start = log.length;
    await page.locator('#tokenUnitButton').click();
    await page.waitForTimeout(600);
    check('replaced store: no write leaves the stale page', posts(log.slice(start), '/preferences').length === 0, JSON.stringify(log.slice(start)));
    check('replaced store: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Background polling pauses while the database is being restored or emptied, a repeated submission is ignored, and polling resumes afterwards.
  await section('poll: paused during the operation', async () => {
    serveBefore();
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    await page.evaluate(() => window.__lifecycle.fastPoll(200));
    const polls = (entries) => entries.filter((entry) => entry.path === '/stats/initial');
    await until(() => polls(log).length >= 3, 'background polls did not start');
    for (const operation of ['reset', 'restore']) {
      const before = writes[operation].length, start = log.length;
      state.hold = operation;
      const answered = operation === 'reset'
        ? page.waitForResponse((response) => new URL(response.url()).pathname === `${base}/reset`)
        : triggerRestore(page);
      if (operation === 'reset') await page.locator('#resetButton').click();
      await until(() => held.length > 0, `the ${operation} request did not arrive`);
      // From the moment the request is with the server, nothing else may leave the page.
      const inFlight = log.length;
      await new Promise((resolve) => setTimeout(resolve, 1000));
      if (operation === 'reset') { await page.locator('#resetButton').click(); await page.waitForTimeout(400); }
      const during = log.slice(inFlight).filter((entry) => entry.path === '/stats/initial' || entry.path === '/preferences');
      check(`${operation}: no background poll and no preference save while the request is in flight`, during.length === 0, JSON.stringify(during));
      check(`${operation}: a repeated submission is ignored`, held.length === 1, String(held.length));
      state.hold = '';
      held.shift()();
      await answered;
      check(`${operation}: one request reached the server`, writes[operation].length === before + 1 && held.length === 0, JSON.stringify(writes[operation].slice(before)));
      await page.waitForFunction((want) => document.getElementById('totalCalls').textContent === want && document.getElementById('refreshButton').disabled === false, operation === 'reset' ? '0' : '5', { timeout: 10000 });
      await until(() => polls(log.slice(start)).length >= 2, `polling did not resume after the ${operation}`);
      check(`${operation}: polling resumes afterwards`, true);
      const after = await read(page);
      check(`${operation}: no error after the operation`, after.error === '', after.error);
    }
    check('poll: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── API key labels: the save is bound to the key the dialog was opened for.
  await section('labels: pinned ref', async () => {
    serveBefore();
    state.labelDelayMs = 600;
    const context = await contextFor(KEY_A);
    const { page, errors } = await openPage(context);
    await page.locator(`.label-edit-button[data-api-key-label-ref="${REF_A}"]`).first().click();
    await page.locator('#apiKeyLabelDialog').waitFor({ state: 'visible' });
    await page.locator('#apiKeyLabelInput').fill('Pinned label');
    const saved = page.waitForResponse((response) => new URL(response.url()).pathname === `${base}/api-key-labels`);
    await page.locator('#saveAPIKeyLabel').click();
    // The dialog closes while the save is still on its way, as it does when the user presses Escape.
    await page.keyboard.press('Escape');
    await saved;
    await page.waitForTimeout(400);
    await settle(page);
    const dom = await read(page);
    check('label save: bound to the key the dialog was opened for', dom.groupsText.includes('Pinned label') && capture.putLabels.at(-1).ref === REF_A, JSON.stringify(dom.keyOptions) + dom.groupsText.slice(0, 120));
    await page.locator('#apiKeyFilterButton').click();
    const option = await page.locator(`#apiKeyFilterMenu input[type=checkbox][data-api-key-ref="${REF_A}"]`).evaluate((node) => node.parentElement.textContent.trim());
    check('label save: filter option shows the new label', option === 'Pinned label', option);
    check('label save: no page errors', errors.length === 0, errors.join(' | '));
    state.labelDelayMs = 0;
    await context.close();
  });

  // ── API key labels: a label read that started before the save must not bring the old labels back.
  await section('labels: late read', async () => {
    const lateHost = startDashboardServer({ dashboardHTML, pluginId: 'lifecycle-late-label-read', fixtures: BEFORE, apiKeyInfoDelayMs: 1200 });
    const context = await contextFor(KEY_A);
    const page = await context.newPage();
    const errors = [];
    page.on('pageerror', (error) => errors.push(String(error)));
    openManagement(page, [], lateHost.managementBase);
    await page.goto(await lateHost.ready, { waitUntil: 'domcontentloaded' });
    await page.locator('#apiKeyFilterButton').waitFor({ state: 'visible', timeout: 10000 });
    await settle(page);
    // This round's label read is answered 1.2 s later with the labels as they are now.
    await page.locator('#refreshButton').click();
    await page.locator(`.label-edit-button[data-api-key-label-ref="${REF_A}"]`).first().click();
    await page.locator('#apiKeyLabelDialog').waitFor({ state: 'visible' });
    await page.locator('#apiKeyLabelInput').fill('New label');
    const saved = page.waitForResponse((response) => new URL(response.url()).pathname === `${lateHost.managementBase}/api-key-labels`);
    await page.locator('#saveAPIKeyLabel').click();
    await saved;
    await page.waitForTimeout(2600);
    await page.locator('#apiKeyFilterButton').click();
    const option = await page.locator(`#apiKeyFilterMenu input[type=checkbox][data-api-key-ref="${REF_A}"]`).evaluate((node) => node.parentElement.textContent.trim());
    check('late label read: the saved label stays', option === 'New label', option);
    check('late label read: the page settled', (await page.locator('#refreshButton').isDisabled()) === false);
    check('late label read: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
    lateHost.close();
  });

  // ── API key labels: a label for a key the statistics no longer retain is a business answer, not a logout.
  await section('labels: key gone', async () => {
    serveBefore();
    const context = await contextFor(KEY_A);
    const { page, errors } = await openPage(context);
    host.updateFixtures({ statsInitial: { ...BEFORE.statsInitial, api_keys: keys(REF_B) } });
    await page.locator(`.label-edit-button[data-api-key-label-ref="${REF_A}"]`).first().click();
    await page.locator('#apiKeyLabelDialog').waitFor({ state: 'visible' });
    await page.locator('#apiKeyLabelInput').fill('Orphan label');
    const saved = page.waitForResponse((response) => new URL(response.url()).pathname === `${base}/api-key-labels`);
    await page.locator('#saveAPIKeyLabel').click();
    const response = await saved;
    await page.waitForFunction(() => document.getElementById('apiKeyLabelError').textContent.length > 0);
    const dom = await read(page);
    check('label for a gone key: answered 404 with the plugin code', response.status() === 404 && (await response.json()).code === 'api_key_label_not_found', String(response.status()));
    check('label for a gone key: reported in the dialog, session kept', dom.authHidden && (await page.locator('#apiKeyLabelDialog').evaluate((node) => node.open)), JSON.stringify(dom));
    await page.keyboard.press('Escape');
    check('label for a gone key: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── API key filter: keys the statistics no longer retain leave the filter before any dependent request goes out,
  //    together with stale model and source filters, in one new round.
  await section('key filter: dead selection', async () => {
    serveBefore();
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    const answered = page.waitForResponse((response) => {
      const url = new URL(response.url());
      return url.pathname === `${base}/stats/groups` && url.searchParams.get('api_key_ref') === REF_A;
    });
    await page.locator('#apiKeyFilterButton').click();
    await page.locator(`#apiKeyFilterMenu input[type=checkbox][data-api-key-ref="${REF_A}"]`).check();
    await answered;
    await page.locator('#apiKeyFilterButton').click();
    await settle(page);
    host.updateFixtures({ statsInitial: { ...BEFORE.statsInitial, all_models: ['m-a'], api_keys: keys(REF_B) } });
    const start = log.length;
    const initial = page.waitForResponse((response) => new URL(response.url()).pathname === `${base}/stats/initial`);
    await page.locator('#refreshButton').click();
    await initial;
    await page.waitForFunction(() => document.getElementById('refreshButton').disabled === false);
    await settle(page);
    const groups = log.slice(start).filter((entry) => entry.path === '/stats/groups' && entry.method === 'GET');
    const query = groups.length ? queryOf(groups) : new URLSearchParams();
    const dom = await read(page);
    check('dead key: one groups request, without the dead key', groups.length === 1 && !query.has('api_key_ref'), JSON.stringify(groups));
    check('dead key: filter shows all keys', dom.keyFilter === en['apiKey.all'] && dom.keyOptions.length === 1 && dom.keyOptions[0].ref === REF_B, JSON.stringify(dom.keyOptions));
    check('dead key: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Session: a late 401 for a key the page has already replaced must not end the new session.
  await section('session: late 401', async () => {
    serveBefore();
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    state.holdFor401 = true;
    const start = log.length;
    await page.locator('#refreshButton').click();
    await until(() => held401.length >= 2, 'the two held requests did not arrive');
    state.holdFor401 = false;
    const reject = (response) => {
      response.writeHead(401, { 'content-type': 'application/json' });
      response.end(JSON.stringify({ error: 'invalid management key' }));
    };
    // The first key is rejected: the page asks for a key again.
    reject(held401.shift());
    await page.locator('#authView').waitFor({ state: 'visible' });
    const reloaded = page.waitForResponse((response) => new URL(response.url()).pathname === `${base}/stats/initial` && response.status() === 200);
    await page.locator('#authKeyInput').fill(KEY_B);
    await page.locator('#authSubmit').click();
    await reloaded;
    await page.waitForFunction(() => document.getElementById('authView').hidden && document.getElementById('refreshButton').disabled === false, null, { timeout: 10000 });
    // The second rejection was prepared for the first key and arrives now.
    reject(held401.shift());
    await page.waitForTimeout(600);
    const session = await read(page);
    check('late 401: the new session survives', session.authHidden && session.calls === '9' && (await page.evaluate(() => sessionStorage.getItem('tokens-statistic-key'))) === KEY_B, JSON.stringify(session));
    const fresh = page.waitForResponse((response) => new URL(response.url()).pathname === `${base}/stats/initial`);
    await page.locator('#refreshButton').click();
    await fresh;
    check('late 401: requests keep using the new key', host.lastAuthHeader() === `Bearer ${KEY_B}` && (await read(page)).authHidden, host.lastAuthHeader());
    check('late 401: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });
} finally {
  await browser.close();
  host.close();
}

const failed = results.filter((item) => !item.ok);
console.log(`lifecycle checks: ${results.length - failed.length}/${results.length} passed`);
if (failed.length) {
  throw new Error(`lifecycle browser regression failed: ${failed.map((item) => item.name).join('; ')}`);
}
