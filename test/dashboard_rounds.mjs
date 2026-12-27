// The load rounds of the dashboard, driven against the mock host: what a
// round does when the price book changes while it runs, what a late answer of
// a replaced database may still change, how a user's page change is treated
// after a background round, that polling leaves a price write alone, and
// that a label changed elsewhere reaches both tables.
import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';
import {
  readDashboardFile, startDashboardServer, healthFixtures, loadLocaleCatalogs,
} from './helpers.mjs';

const [htmlPath, chromePath, localesDir] = process.argv.slice(2);
if (!htmlPath || !chromePath || !localesDir) {
  throw new Error('usage: node test/dashboard_rounds.mjs <dashboard-html-path> <google-chrome-path> <locales-dir>');
}
const original = (await readDashboardFile(htmlPath)).toString();
// Exposes the poll timer and one background round without replacing any data-loading function.
const marker = "if(!pluginID){text('error',t('error.missingPluginID'));return;}";
assert.ok(original.includes(marker));
const dashboardHTML = original.replace(marker, `window.__hook={poll:function(){backgroundLoad=true;return load();},stop:function(){clearInterval(refreshTimer);refreshTimer=null;},fastPoll:function(ms){clearInterval(refreshTimer);refreshTimer=setInterval(pollTick,ms);}};${marker}`);
const en = (await loadLocaleCatalogs(localesDir, [{ code: 'en', file: 'en.json' }])).en;
const KEY = 'rounds-browser-key';
const REF = 'g1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';

const group = (model, requests) => ({
  model, provider: 'openai', source: 'cli', executor_type: 'openai', auth_type: 'api_key', service_tier: '', reasoning_effort: '',
  requests, failed_requests: 0, input_tokens: requests * 50, output_tokens: requests * 50, reasoning_tokens: 0,
  cache_read_tokens: 0, cache_creation_tokens: 0, total_tokens: requests * 100,
  average_ttft_ns: 200000, average_latency_ns: 1000000,
  api_key_ref: REF, api_key: 'sk-aaa…', api_key_status: 'available', price_source: 'manual',
});
const request = (sequence, model) => ({
  sequence, time: `2026-08-23T11:5${sequence}:00.000Z`, model, provider: 'openai', source: 'cli', result: 'success',
  input_tokens: 10, output_tokens: 20, reasoning_tokens: 0, cache_read_tokens: 0, cache_creation_tokens: 0,
  total_tokens: 30, latency_ns: 1000000, ttft_ns: 200000, generation_ns: 800000, tps: 25, cache_hit: false,
  api_key_ref: REF, api_key: 'sk-aaa…', api_key_status: 'available',
});
// One consistent data set: models with [name, requests, input price], the stored cost of the set, and a key label.
const dataSet = (models, totalUsd, label) => ({
  apiKeyInfo: { api_key_tracking_enabled: true, api_key_uses_default_secret: false, api_key_labels: label ? { [REF]: label } : {} },
  health: healthFixtures({ model: models[0][0] }),
  preferences: { request_page_size: 1 },
  statsInitial: {
    generated_at: '2026-08-23T12:00:00.000Z', last_used: '2026-08-23T11:59:00.000Z',
    models: models.map(([model, requests]) => ({ model, provider: 'openai', requests, input_tokens: requests * 50, output_tokens: requests * 50, total_tokens: requests * 100 })),
    all_models: models.map(([model]) => model), sources: ['cli'], api_keys: [{ ref: REF, key: 'sk-aaa…', status: 'available' }], has_untitled_model: false, bucket_seconds: 86400,
  },
  statsTrends: { model_series: [], bucket_seconds: 86400 },
  statsGroups: { items: models.map(([model, requests]) => group(model, requests)), total: models.length },
  requests: { generated_at: '2026-08-23T12:00:00.000Z', range: '24h', total: models.length, offset: 0, limit: 1, items: models.map(([model], index) => request(index + 1, model)) },
  costs: { summary: { requests: models.reduce((sum, [, requests]) => sum + requests, 0), priced_requests: models.reduce((sum, [, requests]) => sum + requests, 0), unpriced_requests: 0, total_usd: totalUsd, coverage: 'complete' }, models: [{ model: models[0][0], requests: models.reduce((sum, [, requests]) => sum + requests, 0), priced_requests: models.reduce((sum, [, requests]) => sum + requests, 0), unpriced_requests: 0, total_usd: totalUsd, coverage: 'complete' }], missing_prices: [], price_book_revision: 0 },
  priceBook: { prices: Object.fromEntries(models.map(([model, , input]) => [model, { input, output: input * 2, cache_read: 0.1, cache_creation: 1, source: 'manual' }])), revision: 5, sync_settings: { provider_priority: ['openai'], ignored_suffixes: [], mappings: [] } },
});
const BEFORE = dataSet([['m-a', 5, 1], ['m-b', 4, 2]], 0.9, 'Team A');
const ELSEWHERE = dataSet([['m-elsewhere', 7, 3]], 5.5, 'Elsewhere');

let current = BEFORE;
let holdNextPath = '';
const heldReads = [];
// The next answer of one panel names the stored revision it is told to (a panel computed before a later write).
let pinnedRevision = null;
// A price is saved elsewhere right after the next statistics answer left the server.
let bumpAfterStatistics = false;
const host = startDashboardServer({
  dashboardHTML,
  pluginId: 'rounds-browser-test',
  fixtures: BEFORE,
  rawHandler(request, response, url) {
    const path = url.pathname, base = host.managementBase;
    if (!path.startsWith(`${base}/`)) return false;
    if (request.method === 'GET' && path === `${base}/stats/initial` && bumpAfterStatistics) {
      bumpAfterStatistics = false;
      host.reply(response, { ...current.statsInitial, price_book_revision: host.book().revision });
      bumpBook();
      return true;
    }
    if (request.method === 'GET' && path === `${base}/costs` && pinnedRevision !== null) {
      const value = { ...current.costs, price_book_revision: pinnedRevision };
      pinnedRevision = null;
      host.reply(response, value);
      return true;
    }
    if (request.method === 'GET' && holdNextPath && path === `${base}${holdNextPath}`) {
      holdNextPath = '';
      const panelMap = { 'stats/initial': 'statsInitial', 'stats/groups': 'statsGroups', 'stats/trends': 'statsTrends' };
      const rawPanel = path.slice(base.length + 1);
      const panel = panelMap[rawPanel] || rawPanel;
      heldReads.push(() => host.reply(response, { ...current[panel], price_book_revision: host.book().revision }));
      return true;
    }
    return false;
  },
});
const base = host.managementBase;
const serve = (data) => { current = data; host.updateFixtures(data); host.setBook(data.priceBook); };
const bumpBook = () => { const book = host.book(); host.setBook({ ...book, revision: book.revision + 1 }); };

const browser = await chromium.launch({ executablePath: chromePath, headless: true });
const results = [];
const check = (name, ok, detail = '') => {
  results.push({ name, ok });
  console.log(`${ok ? 'PASS' : 'FAIL'} ${name}${ok ? '' : ` — ${detail}`}`);
};
const until = async (condition, message, ms = 8000) => {
  const deadline = Date.now() + ms;
  while (!condition()) {
    if (Date.now() >= deadline) throw new Error(message);
    await new Promise((resolve) => setTimeout(resolve, 15));
  }
};
async function section(name, run) {
  try {
    await run();
  } catch (error) {
    check(name, false, String(error && error.stack ? error.stack : error).split('\n').slice(0, 4).join(' | '));
  }
}
const trackers = new WeakMap();
const openManagement = (page) => {
  const tracker = { inFlight: 0, held: 0, log: [] };
  trackers.set(page, tracker);
  const isManagement = (request) => new URL(request.url()).pathname.startsWith(`${base}/`);
  const held = new WeakSet();
  page.on('request', (request) => {
    if (!isManagement(request)) return;
    tracker.inFlight++;
    const url = new URL(request.url());
    tracker.log.push({ method: request.method(), path: url.pathname.slice(base.length) });
    if (holdNextPath && url.pathname === `${base}${holdNextPath}`) {
      held.add(request);
      tracker.held++;
    }
  });
  const done = (request) => {
    if (!isManagement(request)) return;
    tracker.inFlight--;
    if (held.has(request)) {
      held.delete(request);
      tracker.held--;
    }
  };
  page.on('requestfinished', done);
  page.on('requestfailed', done);
  return tracker;
};
const settle = async (page) => {
  const tracker = trackers.get(page);
  const deadline = Date.now() + 15000;
  let idleSince = null;
  while (Date.now() < deadline) {
    if (tracker.inFlight - tracker.held > 0) idleSince = null;
    else {
      if (idleSince === null) idleSince = Date.now();
      if (Date.now() - idleSince >= 300) return;
    }
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
  throw new Error('the page did not settle');
};
const contextFor = async (key) => {
  const context = await browser.newContext({ locale: 'en-US', timezoneId: 'UTC' });
  await context.addInitScript((value) => { sessionStorage.setItem('tokens-statistic-key', value); }, key);
  return context;
};
const openPage = async (context) => {
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  const tracker = openManagement(page);
  page.on('pageerror', (error) => errors.push(String(error)));
  page.on('dialog', (dialog) => { void dialog.accept(); });
  await page.goto(await host.ready, { waitUntil: 'domcontentloaded' });
  await page.waitForFunction(() => document.getElementById('totalCalls').textContent === '9' && document.getElementById('refreshButton').disabled === false, null, { timeout: 10000 });
  await settle(page);
  await page.evaluate(() => window.__hook.stop());
  return { page, log: tracker.log, errors };
};
const read = (page) => page.evaluate(() => ({
  calls: document.getElementById('totalCalls').textContent,
  cost: document.getElementById('estimatedCost').textContent,
  error: document.getElementById('error').textContent,
  noticeHidden: document.getElementById('storeNotice').hidden,
  groups: document.getElementById('groups').textContent,
  rows: document.getElementById('requestRows').textContent,
  pager: ['requestPrev', 'requestNext'].map((id) => document.getElementById(id).disabled),
  refreshDisabled: document.getElementById('refreshButton').disabled,
}));
const count = (log, path, start = 0) => log.slice(start).filter((entry) => entry.path === path).length;
const poll = async (page) => { await page.evaluate(() => window.__hook.poll()); await settle(page); };

try {
  // ── A label changed elsewhere reaches the model table and the request table with the next round.
  await section('labels: changed elsewhere', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    let dom = await read(page);
    check('labels: shown at first', dom.groups.includes('Team A') && dom.rows.includes('Team A'), JSON.stringify({ groups: dom.groups.slice(0, 80), rows: dom.rows.slice(0, 80) }));
    host.updateFixtures({ apiKeyInfo: { ...BEFORE.apiKeyInfo, api_key_labels: { [REF]: 'Renamed' } } });
    await poll(page);
    dom = await read(page);
    check('labels: both tables show the label from elsewhere', dom.groups.includes('Renamed') && !dom.groups.includes('Team A') && dom.rows.includes('Renamed') && !dom.rows.includes('Team A'), JSON.stringify({ groups: dom.groups.slice(0, 120), rows: dom.rows.slice(0, 120) }));
    check('labels: nothing else changed', dom.calls === '9' && dom.cost === '$0.90' && dom.error === '', JSON.stringify(dom));
    check('labels: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── The statistics are read, then a price is saved elsewhere, then the rest of the round is read: the round
  //    catches up with the new book instead of reporting a lasting mismatch.
  await section('round: a price saved while the round runs', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    bumpAfterStatistics = true;
    await page.locator('#refreshButton').click();
    await page.waitForFunction(() => !document.getElementById('refreshButton').disabled, null, { timeout: 8000 });
    await settle(page);
    const dom = await read(page);
    check('round: no lasting mismatch is reported', !dom.error.includes(en['error.priceRevisionSkew']) && dom.error === '', JSON.stringify(dom.error));
    check('round: the round completed on the new book', dom.calls === '9' && dom.cost === '$0.90', JSON.stringify(dom));
    check('round: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── One panel answers with a book older than the others: exactly that panel is read again, once.
  await section('round: a lagging panel is read again once', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY);
    const { page, log, errors } = await openPage(context);
    bumpBook();
    pinnedRevision = host.book().revision - 1;
    const start = log.length;
    await page.locator('#refreshButton').click();
    await page.waitForFunction(() => !document.getElementById('refreshButton').disabled, null, { timeout: 8000 });
    await settle(page);
    const dom = await read(page);
    const readAgain = log.slice(start).filter((entry) => entry.path === '/costs').length;
    check('lagging panel: the costs were read again, once', readAgain === 2, String(readAgain));
    check('lagging panel: no mismatch is reported', dom.error === '', JSON.stringify(dom.error));
    check('lagging panel: the other panels were not read again for it', ['stats/initial', 'stats/trends', 'stats/health'].every((path) => count(log, `/${path}`, start) === 1), JSON.stringify(log.slice(start).map((entry) => entry.path)));
    check('lagging panel: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── After a background round, a page change by the user is a foreground action: its table shows that it loads.
  await section('paging: a user action after a background round', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await poll(page);
    check('paging: page 1 of 2 with the next button enabled', (await read(page)).pager[1] === false, JSON.stringify((await read(page)).pager));
    holdNextPath = '/requests';
    await page.locator('#requestNext').click();
    await until(() => heldReads.length === 1, 'the page change did not reach the server');
    await page.waitForTimeout(150);
    const loading = await read(page);
    check('paging: the table shows that the page change is loading', loading.pager[0] === true && loading.pager[1] === true, JSON.stringify(loading.pager));
    heldReads.shift()();
    await settle(page);
    const done = await read(page);
    check('paging: page 2 is shown', done.pager[0] === false && done.pager[1] === true && done.rows.includes('m-b'), JSON.stringify(done));
    check('paging: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── The statistics are reloaded after a price was saved, and the database is replaced while that reload is in
  //    flight: the late answers of the new database change nothing on the page that was retired.
  await section('price save: replaced while the statistics reload', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY);
    const { page, log, errors } = await openPage(context);
    await page.locator('#pricingButton').click();
    await page.locator('#pricingDialog').waitFor({ state: 'visible' });
    await page.waitForFunction(() => document.getElementById('pricingDialog').classList.contains('is-open'));
    await page.locator('#priceList tr[data-model="m-a"] .price-edit-link').click();
    await page.locator('#priceEditDialog').waitFor({ state: 'visible' });
    await page.locator('#priceEditInput').fill('4');
    holdNextPath = '/costs';
    await page.locator('#priceEditSave').click();
    await until(() => heldReads.length === 1, 'the statistics were not reloaded after the save');
    // The database is replaced by someone else while the costs are still being read.
    host.rotateEpoch();
    serve(ELSEWHERE);
    const start = log.length;
    heldReads.shift()();
    await page.waitForFunction(() => document.getElementById('storeNotice').hidden === false, null, { timeout: 5000 });
    await settle(page);
    const dom = await read(page);
    check('price save: the page says the database was replaced', dom.noticeHidden === false, JSON.stringify(dom));
    check('price save: the late answer of the new database changed no card and no table', dom.cost === '$0.90' && dom.calls === '9' && dom.groups.includes('m-a') && !dom.groups.includes('m-elsewhere') && !dom.rows.includes('m-elsewhere'), JSON.stringify(dom));
    check('price save: nothing of the new database was asked for', count(log, '/stats/groups', start) === 0 && count(log, '/requests', start) === 0 && count(log, '/stats/initial', start) === 0, JSON.stringify(log.slice(start).map((entry) => entry.path)));
    check('price save: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── While a background round waits for the costs, the card keeps the last figure without marking it pending.
  await section('cost card: a background refresh in flight', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    holdNextPath = '/costs';
    await page.evaluate(() => window.__hook.poll());
    await until(() => heldReads.length === 1, 'the background round did not read the costs');
    await page.waitForTimeout(200);
    const pending = await read(page);
    check('cost card: the last figure is shown as it is while the refresh waits', pending.cost === '$0.90', pending.cost);
    heldReads.shift()();
    await settle(page);
    check('cost card: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── A late /requests response from an earlier round must be discarded once a newer scope starts, even before the new /stats/initial has returned.
  await section('round: late requests response ignored after scope change', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    holdNextPath = '/requests';
    await page.locator('#requestNext').click();
    await until(() => heldReads.length === 1, 'the page-2 requests read did not arrive');
    const releaseOldRequests = heldReads.shift();
    // Start a fresh round whose /stats/initial is still in flight when the earlier /requests returns.
    holdNextPath = '/stats/initial';
    await page.locator('#refreshButton').click();
    await until(() => heldReads.length === 1, 'the new stats/initial read did not arrive');
    const releaseNewInitial = heldReads.shift();
    const oldRowsBefore = (await read(page)).rows;
    releaseOldRequests();
    await page.waitForTimeout(300);
    const duringNewInitial = await read(page);
    check('late requests: ignored while a newer round is awaiting stats/initial', duringNewInitial.rows === oldRowsBefore && duringNewInitial.rows.includes('m-a'), JSON.stringify(duringNewInitial.rows));
    releaseNewInitial();
    await settle(page);
    check('late requests: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Polling leaves a price write alone: no background round starts while the write is on its way.
  await section('poll: leaves a price write alone', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY);
    const { page, log, errors } = await openPage(context);
    await page.evaluate(() => window.__hook.fastPoll(150));
    const start = log.length;
    await until(() => count(log, '/stats/initial', start) >= 2, 'background polls did not start');
    await page.locator('#pricingButton').click();
    await page.locator('#pricingDialog').waitFor({ state: 'visible' });
    await page.waitForFunction(() => document.getElementById('pricingDialog').classList.contains('is-open'));
    await settle(page);
    // The write is held on its way to the server for a while.
    const pricesUrl = (url) => url.pathname === `${base}/prices`;
    const delay = async (route) => {
      if (route.request().method() === 'PUT') await new Promise((resolve) => setTimeout(resolve, 1500));
      await route.continue();
    };
    await page.route(pricesUrl, delay);
    const from = log.length;
    await page.locator('#priceList tr[data-model="m-b"] .remove-model-price').click();
    await page.locator('#priceConfirmOk').click();
    await until(() => log.slice(from).some((entry) => entry.method === 'PUT' && entry.path === '/prices'), 'the write did not leave the page');
    const inFlight = log.length;
    await page.waitForTimeout(1300);
    check('poll: no background round while the write is in flight', count(log, '/stats/initial', inFlight) === 0, JSON.stringify(log.slice(inFlight).map((entry) => entry.path)));
    await page.waitForFunction(() => !document.getElementById('cancelPricing').disabled, null, { timeout: 8000 });
    await page.unroute(pricesUrl, delay);
    await settle(page);
    check('poll: the write was stored', host.book().prices['m-b'] === undefined);
    const afterWrite = log.length;
    await until(() => count(log, '/stats/initial', afterWrite) >= 1, 'polling did not resume after the write');
    check('poll: polling resumes after the write', true);
    check('poll: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });
} finally {
  await browser.close();
  host.close();
}

const failed = results.filter((item) => !item.ok);
console.log(`round checks: ${results.length - failed.length}/${results.length} passed`);
if (failed.length) {
  throw new Error(`round browser regression failed: ${failed.map((item) => item.name).join('; ')}`);
}
