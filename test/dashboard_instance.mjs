// The database instance of the page, driven against the mock host: the page's
// own restore and reset while a read of the previous database is still in
// flight or another page replaced the database again, a page that finds its
// database replaced, and a new sign-in on such a page.
import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';
import {
  readDashboardFile, startDashboardServer, healthFixtures, loadLocaleCatalogs, STORE_EPOCH_HEADER,
} from './helpers.mjs';

const [htmlPath, chromePath, localesDir] = process.argv.slice(2);
if (!htmlPath || !chromePath || !localesDir) {
  throw new Error('usage: node test/dashboard_instance.mjs <dashboard-html-path> <google-chrome-path> <locales-dir>');
}
const original = (await readDashboardFile(htmlPath)).toString();
// Exposes the poll timer without replacing any data-loading function.
const marker = "if(!pluginID){text('error',t('error.missingPluginID'));return;}";
assert.ok(original.includes(marker));
const dashboardHTML = original.replace(marker, `window.__hook={stop:function(){clearInterval(refreshTimer);refreshTimer=null;},fastPoll:function(ms){clearInterval(refreshTimer);refreshTimer=setInterval(pollTick,ms);}};${marker}`);
const en = (await loadLocaleCatalogs(localesDir, [{ code: 'en', file: 'en.json' }])).en;

const REF = 'g1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';
const KEY_A = 'instance-browser-key', KEY_BAD = 'instance-wrong-key', KEY_B = 'instance-second-key';
const FAKE_DB = Buffer.from('BOLTDB-FAKE-BACKUP-FOR-INSTANCE-TEST');

const group = (model, requests) => ({
  model, provider: 'openai', source: 'cli', executor_type: 'openai', auth_type: 'api_key', service_tier: '', reasoning_effort: '',
  requests, failed_requests: 0, input_tokens: requests * 50, output_tokens: requests * 50, reasoning_tokens: 0,
  cache_read_tokens: 0, cache_creation_tokens: 0, total_tokens: requests * 100,
  average_ttft_ns: 200000, average_latency_ns: 1000000,
  api_key_ref: REF, api_key: '', api_key_status: 'available', price_source: 'manual',
});
const request = (sequence, model) => ({
  sequence, time: `2026-08-23T11:5${sequence}:00.000Z`, model, provider: 'openai', source: 'cli', result: 'success',
  input_tokens: 10, output_tokens: 20, reasoning_tokens: 0, cache_read_tokens: 0, cache_creation_tokens: 0,
  total_tokens: 30, latency_ns: 1000000, ttft_ns: 200000, generation_ns: 800000, tps: 25, cache_hit: false,
});
// One consistent data set: models with [name, requests].
const dataSet = (models, keys) => ({
  apiKeyInfo: { api_key_tracking_enabled: true, api_key_uses_default_secret: false, api_key_labels: {} },
  health: healthFixtures({ model: models[0][0] }),
  preferences: {},
  statsInitial: {
    generated_at: '2026-08-23T12:00:00.000Z', last_used: '2026-08-23T11:59:00.000Z',
    models: models.map(([model, requests]) => ({ model, provider: 'openai', requests, input_tokens: requests * 50, output_tokens: requests * 50, total_tokens: requests * 100 })),
    all_models: models.map(([model]) => model), sources: ['cli'], api_keys: keys, has_untitled_model: false, bucket_seconds: 86400,
  },
  statsTrends: { model_series: [], bucket_seconds: 86400 },
  statsGroups: { items: models.map(([model, requests]) => group(model, requests)), total: models.length },
  requests: { generated_at: '2026-08-23T12:00:00.000Z', range: '24h', total: models.length, offset: 0, limit: 100, items: models.map(([model], index) => request(index + 1, model)) },
  costs: { summary: { requests: models.reduce((sum, [, requests]) => sum + requests, 0), priced_requests: 0, unpriced_requests: 0, total_usd: 0 }, models: [], price_book_revision: 0 },
  priceBook: { prices: { [models[0][0]]: { input: 1, output: 2, cache_read: 0.1, cache_creation: 1, source: 'manual' } }, revision: 3, sync_settings: { provider_priority: [], ignored_suffixes: [], mappings: [] } },
});
const BEFORE = dataSet([['m-a', 5], ['m-b', 4]], [{ ref: REF, key: 'sk-aaa…', status: 'available' }]);
const RESTORED = dataSet([['m-restored', 5]], []);
const THIRD = dataSet([['m-third', 7]], []);

// The next read of one panel is answered only when the scenario releases it, with the data and the instance of
// that moment, the way a server answers a request it processes late.
let holdNextPath = '';
let holdNextPrefPost = false;
const heldReads = [];
const heldPrefWrites = [];
// What the server does with the next restore or reset: switch (the database is replaced), hold (the answer is
// released by the scenario), status (200, 409, or 500), and epoch (the instance the answer names, when it differs
// from the current one). A lost answer is produced in the page instead (see lostAnswer).
const plan = { restore: null, reset: null };
const heldReplies = { restore: [], reset: [] };
const writes = { restore: [], reset: [] };
// Requests that reached the server without a plan (a request the browser sent twice).
const unplanned = [];
let current = BEFORE;
const serve = (data) => { current = data; host.updateFixtures(data); host.setBook(data.priceBook); };
const replyWithEpoch = (response, value, status, epoch) => {
  response.writeHead(status, { 'content-type': 'application/json', [STORE_EPOCH_HEADER]: epoch });
  response.end(JSON.stringify(value));
};
const onLifecycle = (request, response, op) => {
  const chunks = [];
  request.on('data', (chunk) => chunks.push(chunk));
  request.on('end', () => {
    writes[op].push({ epoch: request.headers[STORE_EPOCH_HEADER] ?? null, body: Buffer.concat(chunks).toString('utf8') });
    const steps = plan[op];
    plan[op] = null;
    if (!steps) {
      unplanned.push(op);
      host.reply(response, { error: 'unexpected request' }, 500);
      return;
    }
    let appliedEpoch = null;
    if (steps.switch) {
      host.rotateEpoch();
      serve(steps.data);
      appliedEpoch = host.storeEpoch();
    }
    const reply = () => {
      if (steps.status === 200) {
        replyWithEpoch(response, op === 'reset' ? { reset: true, reset_at: '2026-08-23T12:00:00.000Z' } : { restored: true, restored_at: '2026-08-23T12:00:00.000Z' }, 200, steps.epoch || appliedEpoch);
        return;
      }
      host.reply(response, steps.status === 409
        ? { error: 'the statistics store was replaced; reload the page', code: 'store_epoch_mismatch' }
        : { error: op === 'reset' ? 'reset failed: disk full' : 'restore backup failed' }, steps.status);
    };
    if (steps.hold) heldReplies[op].push(reply);
    else reply();
  });
  return true;
};
const denyKeys = [];
const host = startDashboardServer({
  dashboardHTML,
  pluginId: 'instance-browser-test',
  fixtures: BEFORE,
  denyKeys,
  rawHandler(request, response, url) {
    const path = url.pathname, base = host.managementBase;
    if (!path.startsWith(`${base}/`)) return false;
    if (request.method === 'POST' && (path === `${base}/reset` || path === `${base}/restore`)) return onLifecycle(request, response, path === `${base}/reset` ? 'reset' : 'restore');
    if (request.method === 'POST' && path === `${base}/preferences` && holdNextPrefPost) {
      holdNextPrefPost = false;
      const seenEpoch = request.headers[STORE_EPOCH_HEADER] ?? null;
      const chunks = [];
      request.on('data', (chunk) => chunks.push(chunk));
      request.on('end', () => {
        heldPrefWrites.push(() => {
          if (!seenEpoch || seenEpoch !== host.storeEpoch()) {
            host.reply(response, { error: 'the statistics store was replaced; reload the page', code: 'store_epoch_mismatch' }, 409);
          } else {
            host.reply(response, { ok: true }, 200);
          }
        });
      });
      return true;
    }
    if (request.method === 'GET' && holdNextPath && path === `${base}${holdNextPath}`) {
      holdNextPath = '';
      heldReads.push(() => host.reply(response, { ...current[path.slice(base.length + 1)], price_book_revision: host.book().revision }));
      return true;
    }
    return false;
  },
});
const base = host.managementBase;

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
    tracker.log.push({ method: request.method(), path: url.pathname.slice(base.length), epoch: request.headers()[STORE_EPOCH_HEADER] ?? null });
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
  if (process.env.TS_TRACE) page.on('response', (response) => { const path = new URL(response.url()).pathname; if (/\/(restore|reset)$/.test(path)) console.log('[page response]', response.request().method(), path.slice(base.length), response.status(), Date.now()); });
  page.on('dialog', (dialog) => { void (dialog.type() === 'prompt' ? dialog.accept('reset') : dialog.accept()); });
  await page.goto(await host.ready, { waitUntil: 'domcontentloaded' });
  await page.waitForFunction(() => document.getElementById('totalCalls').textContent === '9' && document.getElementById('refreshButton').disabled === false, null, { timeout: 10000 });
  await settle(page);
  await page.evaluate(() => window.__hook.stop());
  return { page, log: tracker.log, errors };
};
const read = (page) => page.evaluate(() => ({
  calls: document.getElementById('totalCalls').textContent,
  noticeHidden: document.getElementById('storeNotice').hidden,
  error: document.getElementById('error').textContent,
  authHidden: document.getElementById('authView').hidden,
  authMessage: document.getElementById('authMessage').textContent,
  refreshDisabled: document.getElementById('refreshButton').disabled,
  groups: document.getElementById('groups').textContent,
}));
// Why an expected answer did not arrive is kept for the report instead of being swallowed.
const unanswered = [];
const answer = (page, method, path) => page.waitForResponse((response) => new URL(response.url()).pathname === `${base}${path}` && response.request().method() === method, { timeout: 8000 }).then((response) => { if (process.env.TS_TRACE) console.log('[answer] resolved', method, path, response.status(), Date.now()); return response; }, (error) => { if (process.env.TS_TRACE) console.log('[answer] rejected', method, path, String(error && error.message).split(String.fromCharCode(10))[0], Date.now()); unanswered.push(`${method} ${path}: ${String(error && error.message).split('\n')[0]}`); return null; });
const triggerRestore = async (page) => {
  if (process.env.TS_TRACE) console.log('[answer] waiting for POST /restore', Date.now());
  const answered = answer(page, 'POST', '/restore');
  const trace = (step) => { if (process.env.TS_TRACE) console.log('[restore]', step, Date.now()); };
  trace('start');
  await page.locator('#exportButton').click();
  trace('export button clicked');
  await page.locator('#exportMenu').waitFor({ state: 'visible' });
  trace('menu visible');
  const choosing = page.waitForEvent('filechooser');
  await page.locator('#restoreBackup').click();
  trace('restore item clicked');
  const chooser = await choosing;
  trace('chooser opened');
  await chooser.setFiles({ name: 'instance-backup.db', mimeType: 'application/octet-stream', buffer: FAKE_DB });
  trace('files set');
  return { answered };
};
const triggerReset = async (page) => {
  const answered = answer(page, 'POST', '/reset');
  await page.locator('#resetButton').click();
  return { answered };
};
// A connection that closes after the server answered lets the browser send the request again by itself, so a
// lost answer is produced in the page: the request is forwarded, its answer is dropped.
const loseAnswer = async (route) => {
  await route.fetch();
  await route.abort('connectionreset');
};
const lostAnswer = async (page, op) => {
  const matches = (url) => url.pathname === `${base}/${op}`;
  await page.route(matches, loseAnswer);
  return () => page.unroute(matches, loseAnswer);
};
// Holds the next read of one panel and makes the page ask for it with a refresh.
const holdRead = async (page, path) => {
  holdNextPath = path;
  await page.locator('#refreshButton').click();
  await until(() => heldReads.length === 1, `the read of ${path} did not arrive`);
  return heldReads.shift();
};
// Changes a page size, which the page saves as a preference; returns how many such saves left the page.
const preferenceWrites = async (page, log, start) => {
  await page.locator('#requestPageSize').fill(String(20 + (start % 7)));
  await page.locator('#requestPageSize').press('Tab');
  await page.waitForTimeout(700);
  return log.slice(start).filter((entry) => entry.method === 'POST' && entry.path === '/preferences');
};

try {
  // ── The page's own restore while a read sent earlier comes back late with the new instance: that read must not
  //    retire the page, and the page continues on the instance it created.
  await section('own restore: a late read of the new instance', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    const release = await holdRead(page, '/requests');
    const epoch = host.storeEpoch();
    plan.restore = { switch: true, hold: true, status: 200, data: RESTORED };
    const { answered: restoring } = await triggerRestore(page);
    await until(() => heldReplies.restore.length === 1, 'the restore request did not arrive');
    const restoredInstance = host.storeEpoch();
    check('own restore: the request named the instance the page read', writes.restore.at(-1)?.epoch === epoch && restoredInstance !== epoch, JSON.stringify(writes.restore.at(-1)));
    release();
    await page.waitForTimeout(400);
    heldReplies.restore.shift()();
    const response = await restoring;
    await page.waitForFunction(() => document.getElementById('totalCalls').textContent === '5' && document.getElementById('refreshButton').disabled === false, null, { timeout: 10000 });
    await settle(page);
    const dom = await read(page);
    check('own restore: answered 200', Boolean(response) && response.status() === 200, response ? String(response.status()) : 'no answer');
    check('own restore: the page is current on the instance it created', dom.noticeHidden === true && dom.error === '' && dom.authHidden, JSON.stringify(dom));
    check('own restore: the restored data is shown', dom.calls === '5' && dom.groups.includes('m-restored'), JSON.stringify(dom));
    const start = log.length;
    const saves = await preferenceWrites(page, log, start);
    check('own restore: a preference save names the new instance and is stored', saves.length === 1 && saves[0].epoch === restoredInstance, JSON.stringify(saves));
    check('own restore: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── A pre-restore queued write returning 409 store_epoch_mismatch while confirmAndRestore is in flight
  //    (lifecycleBusy === true) must not mark the restoring page stale before its own new epoch arrives.
  await section('own restore: queued pre-restore write 409 during lifecycleBusy', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    holdNextPrefPost = true;
    await page.locator('#requestPageSize').fill('25');
    await page.locator('#requestPageSize').press('Tab');
    await until(() => heldPrefWrites.length === 1, 'pre-restore POST /preferences did not arrive');
    plan.restore = { switch: true, hold: true, status: 200, data: RESTORED };
    const { answered: restoring } = await triggerRestore(page);
    await until(() => heldReplies.restore.length === 1, 'the restore request did not arrive');
    const restoredInstance = host.storeEpoch();
    // Server already rotated epoch via restore; release pre-restore POST /preferences so it receives 409 during lifecycleBusy.
    heldPrefWrites.shift()();
    await page.waitForTimeout(250);
    check('own restore 409 race: page stays unstale while lifecycleBusy holds transition', (await read(page)).noticeHidden === true);
    heldReplies.restore.shift()();
    await restoring;
    await page.waitForFunction(() => document.getElementById('totalCalls').textContent === '5' && document.getElementById('refreshButton').disabled === false, null, { timeout: 10000 });
    await settle(page);
    const dom = await read(page);
    check('own restore 409 race: settled on restored instance without false stale lock', dom.noticeHidden === true && dom.error === '' && dom.calls === '5', JSON.stringify(dom));
    const saves = await preferenceWrites(page, log, log.length);
    check('own restore 409 race: subsequent preference save succeeds on new epoch', saves.length === 1 && saves[0].epoch === restoredInstance, JSON.stringify(saves));
    check('own restore 409 race: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── A third page replaced the database again before the answer of our own restore arrived: the instance the
  //    answer names is gone, so the page asks for a reload instead of continuing on it.
  await section('own restore: replaced again by a third page', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    const release = await holdRead(page, '/requests');
    plan.restore = { switch: true, hold: true, status: 200, data: RESTORED };
    const { answered: restoring } = await triggerRestore(page);
    await until(() => heldReplies.restore.length === 1, 'the restore request did not arrive');
    const own = host.storeEpoch();
    // The third page replaces the database again; our late read is answered from that instance.
    host.rotateEpoch();
    serve(THIRD);
    release();
    await page.waitForTimeout(400);
    heldReplies.restore.shift()();
    await restoring;
    await page.waitForFunction(() => document.getElementById('storeNotice').hidden === false, null, { timeout: 5000 });
    await settle(page);
    const dom = await read(page);
    check('third page: the page says the database was replaced', dom.noticeHidden === false, JSON.stringify(dom));
    check('third page: the last data is kept', dom.calls === '9' && dom.groups.includes('m-a'), JSON.stringify(dom));
    const saves = await preferenceWrites(page, log, log.length);
    check('third page: nothing is saved', saves.length === 0, JSON.stringify(saves));
    check('third page: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Our restore is refused because another page restored first, and a read sent earlier had already brought
  //    that other instance: the page still has to be retired, not silently moved onto that instance.
  await section('refused restore: a late read brought the other instance first', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    const release = await holdRead(page, '/requests');
    plan.restore = { switch: false, hold: true, status: 409 };
    const { answered: restoring } = await triggerRestore(page);
    await until(() => heldReplies.restore.length === 1, 'the restore request did not arrive');
    host.rotateEpoch();
    serve(RESTORED);
    release();
    await page.waitForTimeout(400);
    heldReplies.restore.shift()();
    const response = await restoring;
    await settle(page);
    const dom = await read(page);
    check('refused restore: answered 409 store_epoch_mismatch', Boolean(response) && response.status() === 409, response ? String(response.status()) : 'no answer');
    check('refused restore: the page says the database was replaced', dom.noticeHidden === false && dom.error.includes(en['store.stale']), JSON.stringify(dom));
    const saves = await preferenceWrites(page, log, log.length);
    check('refused restore: nothing is saved into the other page\'s database', saves.length === 0, JSON.stringify(saves));
    check('refused restore: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── The answer of our own restore never arrives, although the server may have committed it: the outcome is
  //    unknown, so the page is retired.
  await section('restore: lost answer', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    plan.restore = { switch: true, hold: false, status: 200, data: RESTORED };
    const restore = await lostAnswer(page, 'restore');
    const { answered } = await triggerRestore(page);
    const response = await answered;
    await restore();
    await page.waitForFunction(() => document.getElementById('storeNotice').hidden === false, null, { timeout: 5000 });
    await settle(page);
    const dom = await read(page);
    check('lost restore: no answer arrived, the page is retired', response === null && dom.noticeHidden === false, JSON.stringify(dom));
    const saves = await preferenceWrites(page, log, log.length);
    check('lost restore: nothing is saved', saves.length === 0, JSON.stringify(saves));
    check('lost restore: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── A definite failure with nobody else touching the database: the page stays exactly as it was.
  await section('restore: definite failure keeps the page', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    const epoch = host.storeEpoch();
    plan.restore = { switch: false, hold: false, status: 500 };
    const { answered } = await triggerRestore(page);
    const response = await answered;
    await page.waitForFunction(() => document.getElementById('error').textContent.length > 0);
    await settle(page);
    const dom = await read(page);
    check('failure: reported', Boolean(response) && response.status() === 500 && dom.error === 'restore backup failed', JSON.stringify(dom));
    check('failure: the page is not retired', dom.noticeHidden === true && dom.calls === '9' && dom.refreshDisabled === false, JSON.stringify(dom));
    const saves = await preferenceWrites(page, log, log.length);
    check('failure: the page keeps working on its instance', saves.length === 1 && saves[0].epoch === epoch, JSON.stringify(saves));
    check('failure: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── A definite failure, but another page replaced the database meanwhile (a read brought that instance): the
  //    page is retired all the same.
  await section('restore: definite failure after another page replaced the database', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    const release = await holdRead(page, '/requests');
    plan.restore = { switch: false, hold: true, status: 500 };
    const { answered: restoring } = await triggerRestore(page);
    await until(() => heldReplies.restore.length === 1, 'the restore request did not arrive');
    host.rotateEpoch();
    serve(RESTORED);
    release();
    await page.waitForTimeout(400);
    heldReplies.restore.shift()();
    const response = await restoring;
    await settle(page);
    const dom = await read(page);
    check('failure elsewhere: reported and the page retired', Boolean(response) && response.status() === 500 && dom.error === 'restore backup failed' && dom.noticeHidden === false, JSON.stringify(dom));
    const saves = await preferenceWrites(page, log, log.length);
    check('failure elsewhere: nothing is saved', saves.length === 0, JSON.stringify(saves));
    check('failure elsewhere: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── The reset follows the same rules: refused, failed, or unanswered after another page replaced the
  //    database, the page is retired each time.
  for (const [name, steps, lateRead] of [
    ['refused', { switch: false, hold: true, status: 409 }, true],
    ['failed', { switch: false, hold: true, status: 500 }, true],
    ['lost answer', { switch: true, hold: false, status: 200, data: RESTORED }, false],
  ]) {
    await section(`reset: ${name}`, async () => {
      serve(BEFORE);
      const context = await contextFor(KEY_A);
      const { page, log, errors } = await openPage(context);
      const release = lateRead ? await holdRead(page, '/requests') : null;
      plan.reset = steps;
      const answeredBy = name === 'lost answer' ? await lostAnswer(page, 'reset') : null;
      const { answered: resetting } = await triggerReset(page);
      if (lateRead) {
        await until(() => heldReplies.reset.length === 1, 'the reset request did not arrive');
        host.rotateEpoch();
        serve(RESTORED);
        release();
        await page.waitForTimeout(400);
        heldReplies.reset.shift()();
      }
      const response = await resetting;
      if (answeredBy) await answeredBy();
      await page.waitForFunction(() => document.getElementById('storeNotice').hidden === false, null, { timeout: 5000 });
      await settle(page);
      const dom = await read(page);
      check(`reset ${name}: the page is retired`, dom.noticeHidden === false, JSON.stringify(dom));
      check(`reset ${name}: answered as planned`, name === 'lost answer' ? response === null : Boolean(response) && response.status() === steps.status, response ? String(response.status()) : 'no answer');
      check(`reset ${name}: the last data is kept`, dom.calls === '9', dom.calls);
      const saves = await preferenceWrites(page, log, log.length);
      check(`reset ${name}: nothing is saved`, saves.length === 0, JSON.stringify(saves));
      check(`reset ${name}: no page errors`, errors.length === 0, errors.join(' | '));
      await context.close();
    });
  }

  // ── Polling finds the database replaced by someone else: the page keeps what it shows, stops refreshing, saves
  //    nothing, and says so. A sign-in resets the page only once the key was accepted.
  await section('replaced elsewhere', async () => {
    serve(BEFORE);
    const context = await contextFor(KEY_A);
    const { page, log, errors } = await openPage(context);
    await page.evaluate(() => window.__hook.fastPoll(200));
    await until(() => log.filter((entry) => entry.path === '/stats/initial').length >= 2, 'background polls did not start');
    host.rotateEpoch();
    serve(RESTORED);
    await page.waitForFunction(() => document.getElementById('storeNotice').hidden === false, null, { timeout: 5000 });
    const noticed = log.length;
    await page.waitForTimeout(1100);
    const dom = await read(page);
    check('replaced elsewhere: said by the page', dom.noticeHidden === false && dom.error === '', JSON.stringify(dom));
    check('replaced elsewhere: the last data is kept, not replaced by the new database', dom.calls === '9' && dom.groups.includes('m-a'), JSON.stringify(dom));
    check('replaced elsewhere: refreshing stopped', log.slice(noticed).filter((entry) => entry.path === '/stats/initial').length === 0, JSON.stringify(log.slice(noticed).map((entry) => entry.path)));
    const saves = await preferenceWrites(page, log, log.length);
    check('replaced elsewhere: nothing is saved', saves.length === 0, JSON.stringify(saves));
    check('replaced elsewhere: no page errors', errors.length === 0, errors.join(' | '));

    // The key is rejected from now on: the page asks for a key again. A wrong key changes nothing; the right one
    // starts the page over on the current instance.
    denyKeys.push(KEY_A, KEY_BAD);
    await page.locator('#refreshButton').click();
    await page.locator('#authView').waitFor({ state: 'visible' });
    await page.locator('#authKeyInput').fill(KEY_BAD);
    await page.locator('#authSubmit').click();
    await page.waitForFunction(() => document.getElementById('authMessage').textContent.length > 0 && document.getElementById('authMessage').classList.contains('error'));
    const refused = await read(page);
    check('sign-in refused: the page is still marked replaced', refused.authHidden === false && refused.noticeHidden === false, JSON.stringify(refused));
    await page.locator('#authKeyInput').fill(KEY_B);
    await page.locator('#authSubmit').click();
    await page.waitForFunction(() => document.getElementById('authView').hidden && document.getElementById('totalCalls').textContent === '5' && document.getElementById('refreshButton').disabled === false, null, { timeout: 10000 });
    await settle(page);
    const fresh = await read(page);
    check('sign-in accepted: the page starts over on the current instance', fresh.noticeHidden === true && fresh.calls === '5' && fresh.groups.includes('m-restored'), JSON.stringify(fresh));
    const resumed = await preferenceWrites(page, log, log.length);
    check('sign-in accepted: the page saves again, on the current instance', resumed.length === 1 && resumed[0].epoch === host.storeEpoch(), JSON.stringify(resumed));
    check('sign-in: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });
} finally {
  await browser.close();
  host.close();
}

const failed = results.filter((item) => !item.ok);
if (unplanned.length || unanswered.length) console.log(`diagnostics: unexpected requests ${JSON.stringify(unplanned)}; unanswered ${JSON.stringify(unanswered)}`);
console.log(`instance checks: ${results.length - failed.length}/${results.length} passed`);
if (failed.length) {
  throw new Error(`instance browser regression failed: ${failed.map((item) => item.name).join('; ')}`);
}
