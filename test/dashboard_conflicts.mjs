// Price editing against changes made elsewhere, driven against the mock host:
// the conflict lock and the in-place reload of the latest price, the snapshot
// a deletion or a reference-price restore confirms, the price book that never
// moves backwards, the answer of a write that never arrives, and the matching
// settings with their own conflict and their effect on the costs.
import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';
import {
  readDashboardFile, startDashboardServer, defaultFixtures, loadLocaleCatalogs,
} from './helpers.mjs';

const [htmlPath, chromePath, localesDir] = process.argv.slice(2);
if (!htmlPath || !chromePath || !localesDir) {
  throw new Error('usage: node test/dashboard_conflicts.mjs <dashboard-html-path> <google-chrome-path> <locales-dir>');
}
const original = (await readDashboardFile(htmlPath)).toString();
// Exposes one background statistics round and the poll timer without replacing any data-loading function.
const marker = "if(!pluginID){text('error',t('error.missingPluginID'));return;}";
assert.ok(original.includes(marker));
const dashboardHTML = original.replace(marker, `window.__hook={poll:function(){backgroundLoad=true;return load();},stop:function(){clearInterval(refreshTimer);refreshTimer=null;}};${marker}`);
const en = (await loadLocaleCatalogs(localesDir, [{ code: 'en', file: 'en.json' }])).en;
const text = (key, values = {}) => String(en[key]).replace(/\{([^}]+)\}/g, (_, name) => String(values[name]));

const A = 'm-a', B = 'm-b', C = 'm-c', NEW = 'm-new', SYNC = 'm-sync';
const price = (input, output = input * 2) => ({ input, output, cache_read: input / 10, cache_creation: input, source: 'manual' });
const START = {
  prices: { [A]: price(1), [B]: price(2), [C]: price(3) },
  revision: 4,
  sync_settings: { provider_priority: ['openai'], ignored_suffixes: [], mappings: [] },
};
const KEY = 'conflicts-browser-key';

const capture = { putPrices: [], postSync: [], postPreferences: [], putLabels: [] };
// The next GET /prices is answered only when the scenario releases it, with the book as it was when it was asked for.
let holdNextPrices = false;
const heldPrices = [];
const host = startDashboardServer({
  dashboardHTML,
  pluginId: 'conflicts-browser-test',
  fixtures: {
    ...defaultFixtures({ model: A }),
    priceBook: START,
    referencePrices: { [A]: { input: 20, output: 40, cache_read: 2, cache_creation: 20 }, [SYNC]: { input: 7, output: 14 } },
    modelsCatalog: { object: 'list', data: [{ id: SYNC }] },
  },
  capture,
  rawHandler(request, response, url) {
    if (request.method === 'GET' && url.pathname === `${host.managementBase}/prices` && holdNextPrices) {
      holdNextPrices = false;
      const snapshot = JSON.parse(JSON.stringify(host.book()));
      if (process.env.TS_TRACE) console.log('[hold] GET /prices, book revision', snapshot.revision, Date.now());
      heldPrices.push(() => host.reply(response, snapshot));
      return true;
    }
    return false;
  },
});
const base = host.managementBase;
const serveStart = () => host.setBook(START);
// Changes another page makes to the stored book while this page shows the previous one.
const elsewhere = {
  set(model, entry) { const book = host.book(); host.setBook({ ...book, prices: { ...book.prices, [model]: entry }, revision: book.revision + 1 }); },
  remove(model) { const book = host.book(); const prices = { ...book.prices }; delete prices[model]; host.setBook({ ...book, prices, revision: book.revision + 1 }); },
  settings(sync_settings) { const book = host.book(); host.setBook({ ...book, sync_settings, revision: book.revision + 1 }); },
};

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
// TS_ONLY runs just the sections whose name contains the given text.
async function section(name, run) {
  if (process.env.TS_ONLY && !name.includes(process.env.TS_ONLY)) return;
  try {
    await run();
  } catch (error) {
    check(name, false, String(error && error.stack ? error.stack : error).split('\n').slice(0, 4).join(' | '));
  }
}

// Every management request is logged and counted while in flight; a request whose answer the scenario holds is
// not counted, so the page can settle around it.
const heldRequests = new WeakSet();
const trackers = new WeakMap();
let holdArmed = false;
const openManagement = (page) => {
  const tracker = { inFlight: 0, held: 0, log: [] };
  trackers.set(page, tracker);
  const isManagement = (request) => new URL(request.url()).pathname.startsWith(`${base}/`);
  page.on('request', (request) => {
    if (!isManagement(request)) return;
    tracker.inFlight++;
    const url = new URL(request.url());
    tracker.log.push({ method: request.method(), path: url.pathname.slice(base.length), search: url.search });
    if (holdArmed && request.method() === 'GET' && url.pathname === `${base}/prices`) {
      holdArmed = false;
      heldRequests.add(request);
      tracker.held++;
    }
  });
  const done = (request) => {
    if (!isManagement(request)) return;
    tracker.inFlight--;
    if (heldRequests.has(request)) {
      heldRequests.delete(request);
      tracker.held--;
    }
  };
  page.on('requestfinished', done);
  page.on('requestfailed', done);
  return tracker;
};
// Waits until no management request other than a held one has been in flight for 300 ms.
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
// Opens the dashboard on the current server data, waits for the first data wave, and stops the poll timer.
const openPage = async (context, { waitForPrices = true } = {}) => {
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  const tracker = openManagement(page);
  page.on('pageerror', (error) => errors.push(String(error)));
  if (process.env.TS_TRACE) page.on('response', (response) => {
    const path = new URL(response.url()).pathname;
    if (!path.endsWith('/prices')) return;
    void response.json().then((body) => console.log('[page response]', response.request().method(), 'revision', body.revision, response.status(), Date.now()), () => console.log('[page response]', response.request().method(), response.status(), 'no json'));
  });
  if (process.env.TS_TRACE) page.on('requestfailed', (request) => { if (new URL(request.url()).pathname.endsWith('/prices')) console.log('[page request failed]', request.method(), request.failure()?.errorText, Date.now()); });
  await page.goto(await host.ready, { waitUntil: 'domcontentloaded' });
  await page.waitForFunction(() => document.getElementById('totalCalls').textContent === '2' && document.getElementById('refreshButton').disabled === false, null, { timeout: 10000 });
  await settle(page);
  if (waitForPrices) await page.evaluate(() => window.__hook.stop());
  return { page, log: tracker.log, errors };
};
const openPricing = async (page) => {
  await page.locator('#pricingButton').click();
  await page.locator('#pricingDialog').waitFor({ state: 'visible' });
  await page.waitForFunction(() => document.getElementById('pricingDialog').classList.contains('is-open'));
};
const editRow = async (page, model) => {
  await page.locator(`#priceList tr[data-model="${model}"] .price-edit-link`).click();
  await page.locator('#priceEditDialog').waitFor({ state: 'visible' });
};
const editState = (page) => page.evaluate(() => {
  const dialog = document.getElementById('priceEditDialog'), reload = document.getElementById('priceEditReloadLatest');
  return {
    open: dialog.open,
    saveDisabled: document.getElementById('priceEditSave').disabled,
    reloadHidden: reload.hidden,
    reloadDisabled: reload.disabled,
    error: document.getElementById('priceEditError').textContent.trim(),
    model: document.getElementById('priceEditModel').value,
    modelReadOnly: document.getElementById('priceEditModel').readOnly,
    input: document.getElementById('priceEditInput').value,
    output: document.getElementById('priceEditOutput').value,
    cacheRead: document.getElementById('priceEditCacheRead').value,
    cacheWrite: document.getElementById('priceEditCacheWrite').value,
    tiers: document.getElementById('priceEditTiersEnabled').checked,
    advanced: document.getElementById('priceEditAdvanced').value,
  };
});
const rowInput = async (page, model) => (await page.locator(`#priceList tr[data-model="${model}"] td.num`).first().innerText()).trim();
const rowExists = (page, model) => page.locator(`#priceList tr[data-model="${model}"]`).count();
const revision = async (page) => (await page.locator('#priceRevision').innerText()).trim();
// Waits for one answer and resolves to null when it does not come, so that an abandoned wait never ends the run.
const answer = (page, method, path) => page.waitForResponse((response) => new URL(response.url()).pathname === `${base}${path}` && response.request().method() === method, { timeout: 8000 }).catch(() => null);
const putDone = (page) => answer(page, 'PUT', '/prices');
const readDone = (page) => answer(page, 'GET', '/prices');
const code = (response) => (response ? String(response.status()) : 'no answer');
const settingsState = (page) => page.evaluate(() => ({
  saveDisabled: document.getElementById('saveSyncSettings').disabled,
  reload: (() => { const node = document.getElementById('syncSettingsReloadLatest'); return node ? { hidden: node.hidden, disabled: node.disabled, text: node.textContent.trim() } : null; })(),
  error: document.getElementById('priceError').textContent.trim(),
  priority: document.getElementById('providerPriority').value,
  toast: document.getElementById('syncSettingsToast').classList.contains('is-visible'),
  toastText: document.getElementById('syncSettingsToast').textContent.trim(),
}));
// One background round, then wait for everything it started.
const poll = async (page) => { await page.evaluate(() => window.__hook.poll()); await settle(page); };

try {
  // ── A save that conflicts with a change made elsewhere locks the form: nothing is overwritten and nothing is
  //    re-submitted until the latest price was loaded and compared.
  await section('edit conflict: lock', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    await editRow(page, A);
    const seen = host.book().entry_versions[A];
    await page.locator('#priceEditInput').fill('5');
    elsewhere.set(A, price(9));
    const saving = putDone(page);
    await page.locator('#priceEditSave').click();
    const response = await saving;
    await settle(page);
    const state = await editState(page);
    check('conflict: answered 409 price_entry_conflict', Boolean(response) && response.status() === 409 && (await response.json()).code === 'price_entry_conflict', code(response));
    check('conflict: the entry the page loaded is what the save named', capture.putPrices.at(-1).expected_entry_version === seen, JSON.stringify(capture.putPrices.at(-1)));
    check('conflict: saving is locked and the latest price can be loaded', state.open && state.saveDisabled === true && state.reloadHidden === false, JSON.stringify(state));
    check('conflict: one message, without the repeated hint', state.error === text('pricing.conflictEntry', { model: A }), JSON.stringify(state.error));
    check('conflict: the input is kept', state.input === '5', JSON.stringify(state));
    const sent = capture.putPrices.length;
    await page.evaluate(() => document.getElementById('priceEditSave').click());
    await page.waitForTimeout(400);
    check('conflict: the locked form sends nothing', capture.putPrices.length === sent, String(capture.putPrices.length - sent));
    check('conflict: the stored price is the other change', (await rowInput(page, A)) === '$9', await rowInput(page, A));
    check('conflict: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── "Reload latest price" fills the open form in place; saving afterwards works.
  await section('edit conflict: reload then save', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    await editRow(page, A);
    await page.locator('#priceEditInput').fill('5');
    elsewhere.set(A, price(9));
    let saving = putDone(page);
    await page.locator('#priceEditSave').click();
    await saving;
    await settle(page);
    const readAgain = readDone(page);
    await page.locator('#priceEditReloadLatest').click();
    if (!(await readAgain)) throw new Error('the latest price was not read');
    await settle(page);
    const reloaded = await editState(page);
    check('reload: the same dialog stays open and shows the latest price', reloaded.open && reloaded.input === '9' && reloaded.output === '18' && reloaded.modelReadOnly && reloaded.model === A, JSON.stringify(reloaded));
    check('reload: says that the latest stored price is shown', reloaded.error === text('pricing.latestLoaded'), JSON.stringify(reloaded.error));
    check('reload: saving is unlocked', reloaded.saveDisabled === false && reloaded.reloadHidden === false, JSON.stringify(reloaded));
    const reloadedVersion = host.book().entry_versions[A];
    await page.locator('#priceEditInput').fill('12');
    saving = putDone(page);
    await page.locator('#priceEditSave').click();
    const response = await saving;
    await settle(page);
    const sent = capture.putPrices.at(-1);
    check('reload: the save names the version of the loaded price', Boolean(response) && response.status() === 200 && sent.expected_entry_version === reloadedVersion && sent.price.input === 12, `${code(response)} ${JSON.stringify(sent)}`);
    check('reload: the dialog closes and the row shows the saved price', (await editState(page)).open === false && (await rowInput(page, A)) === '$12', JSON.stringify(await editState(page)));
    check('reload: no error is left', (await settingsState(page)).error === '', (await settingsState(page)).error);
    check('reload: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── The entry was removed elsewhere: the reloaded form says so, and only an explicit save creates it again.
  await section('edit conflict: entry removed elsewhere', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    await editRow(page, B);
    await page.locator('#priceEditInput').fill('8');
    elsewhere.remove(B);
    const saving = putDone(page);
    await page.locator('#priceEditSave').click();
    await saving;
    await settle(page);
    const readAgain = readDone(page);
    await page.locator('#priceEditReloadLatest').click();
    if (!(await readAgain)) throw new Error('the latest price was not read');
    await settle(page);
    const reloaded = await editState(page);
    check('removed: the form is emptied and names the removed model read-only', reloaded.open && reloaded.model === B && reloaded.modelReadOnly && reloaded.input === '0' && reloaded.output === '0' && reloaded.cacheRead === '0' && reloaded.cacheWrite === '0' && reloaded.tiers === false && reloaded.advanced === '{}', JSON.stringify(reloaded));
    check('removed: the form says the price was removed and that saving creates it', reloaded.error === text('pricing.entryDeleted', { model: B }), JSON.stringify(reloaded.error));
    check('removed: nothing was created by the reload', (await rowExists(page, B)) === 0 && host.book().prices[B] === undefined);
    const creating = putDone(page);
    await page.locator('#priceEditInput').fill('6');
    await page.locator('#priceEditSave').click();
    const response = await creating;
    await settle(page);
    const sent = capture.putPrices.at(-1);
    check('removed: an explicit save creates the price again, stating that the page saw none', Boolean(response) && response.status() === 200 && sent.op === 'set' && sent.model === B && sent.expected_entry_version === '' && sent.price.input === 6, `${code(response)} ${JSON.stringify(sent)}`);
    check('removed: the new price is listed', (await rowExists(page, B)) === 1 && (await rowInput(page, B)) === '$6');
    check('removed: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Adding a price for a model that got one elsewhere in the meantime: locked as well, released by another
  //    name or by loading the entry that now exists.
  await section('edit conflict: adding', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    await page.locator('#addPriceEntry').click();
    await page.locator('#priceEditDialog').waitFor({ state: 'visible' });
    await page.locator('#priceEditModel').fill(NEW);
    await page.locator('#priceEditInput').fill('3');
    elsewhere.set(NEW, price(7));
    const saving = putDone(page);
    await page.locator('#priceEditSave').click();
    const response = await saving;
    await settle(page);
    let state = await editState(page);
    check('adding: answered 409 and locked with a way to load the entry', Boolean(response) && response.status() === 409 && state.saveDisabled === true && state.reloadHidden === false && state.modelReadOnly === false, JSON.stringify(state));
    check('adding: one message', state.error === text('pricing.conflictEntry', { model: NEW }), JSON.stringify(state.error));
    await page.locator('#priceEditModel').fill('m-other');
    state = await editState(page);
    check('adding: another name releases the form', state.saveDisabled === false && state.error === '', JSON.stringify(state));
    await page.locator('#priceEditModel').fill(NEW);
    state = await editState(page);
    check('adding: the conflicting name locks it again', state.saveDisabled === true, JSON.stringify(state));
    const readAgain = readDone(page);
    await page.locator('#priceEditReloadLatest').click();
    if (!(await readAgain)) throw new Error('the latest price was not read');
    await settle(page);
    state = await editState(page);
    check('adding: the reload shows the entry that exists now', state.open && state.model === NEW && state.modelReadOnly && state.input === '7' && state.saveDisabled === false, JSON.stringify(state));
    await page.locator('#priceEditInput').fill('8');
    const savingAgain = putDone(page);
    await page.locator('#priceEditSave').click();
    await savingAgain;
    await settle(page);
    check('adding: saving afterwards edits that entry', capture.putPrices.at(-1).expected_entry_version !== '' && (await rowInput(page, NEW)) === '$8', JSON.stringify(capture.putPrices.at(-1)));
    check('adding: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── A removal confirms the entry the user saw: its version is fixed when the button was clicked, not when the
  //    confirmation comes, so a change the page picked up in between still conflicts.
  await section('remove: snapshot', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    const seen = host.book().entry_versions[A];
    await page.locator(`#priceList tr[data-model="${A}"] .remove-model-price`).click();
    await page.locator('#priceConfirmDialog').waitFor({ state: 'visible' });
    elsewhere.set(A, price(99));
    await poll(page);
    check('remove: the page picked up the other change meanwhile', (await rowInput(page, A)) === '$99' && host.book().entry_versions[A] !== seen, await rowInput(page, A));
    const removing = putDone(page);
    await page.locator('#priceConfirmOk').click();
    const response = await removing;
    await settle(page);
    const sent = capture.putPrices.at(-1);
    check('remove: the request names the version the user saw', sent.op === 'delete' && sent.model === A && sent.expected_entry_version === seen, JSON.stringify(sent));
    check('remove: refused with 409, the changed entry stays', Boolean(response) && response.status() === 409 && (await rowExists(page, A)) === 1 && host.book().prices[A].input === 99, code(response));
    check('remove: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── A reference-price restore confirms the entry and the matching settings the user saw.
  await section('restore: snapshot', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    const seen = host.book().entry_versions[A], seenSettings = host.book().settings_version;
    await page.locator(`#priceList tr[data-model="${A}"] .restore-price`).click();
    await page.locator('#priceConfirmDialog').waitFor({ state: 'visible' });
    elsewhere.set(A, price(99));
    elsewhere.settings({ provider_priority: ['google', 'openai'], ignored_suffixes: [], mappings: [] });
    await poll(page);
    check('restore: the page picked up the other changes meanwhile', host.book().entry_versions[A] !== seen && host.book().settings_version !== seenSettings);
    const restoring = answer(page, 'POST', '/prices/sync');
    await page.locator('#priceConfirmOk').click();
    const response = await restoring;
    await settle(page);
    const sent = capture.postSync.at(-1);
    check('restore: the request names the versions the user saw', sent.op === 'restore' && sent.model === A && sent.expected_entry_version === seen && sent.expected_settings_version === seenSettings, JSON.stringify(sent));
    check('restore: refused with 409, the changed price stays', Boolean(response) && response.status() === 409 && (await response.json()).code === 'price_entry_conflict' && host.book().prices[A].input === 99 && host.book().prices[A].source === 'manual', code(response));
    check('restore: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Mobile pricing cards freeze the same delete and restore snapshots when the button is tapped.
  await section('mobile cards: delete and restore snapshots', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await page.setViewportSize({ width: 390, height: 844 });
    await openPricing(page);
    const seenDelete = host.book().entry_versions[A];
    await page.locator(`#priceCardList .price-card[data-model="${A}"] .remove-model-price`).click();
    await page.locator('#priceConfirmDialog').waitFor({ state: 'visible' });
    elsewhere.set(A, price(88));
    await poll(page);
    const removing = putDone(page);
    await page.locator('#priceConfirmOk').click();
    const removeResp = await removing;
    await settle(page);
    check('mobile remove: names the tapped version and refuses with 409', Boolean(removeResp) && removeResp.status() === 409 && capture.putPrices.at(-1).expected_entry_version === seenDelete && host.book().prices[A].input === 88, code(removeResp));
    const seenRestore = host.book().entry_versions[A], seenSettings = host.book().settings_version;
    await page.locator(`#priceCardList .price-card[data-model="${A}"] .restore-price`).click();
    await page.locator('#priceConfirmDialog').waitFor({ state: 'visible' });
    elsewhere.set(A, price(77));
    await poll(page);
    const restoring = answer(page, 'POST', '/prices/sync');
    await page.locator('#priceConfirmOk').click();
    const restoreResp = await restoring;
    await settle(page);
    check('mobile restore: names the tapped entry and settings versions and refuses with 409', Boolean(restoreResp) && restoreResp.status() === 409 && capture.postSync.at(-1).expected_entry_version === seenRestore && capture.postSync.at(-1).expected_settings_version === seenSettings && host.book().prices[A].input === 77, code(restoreResp));
    check('mobile cards: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── A read that a newer book overtook never moves the page back: not from the conflict path either.
  await section('price book: no step backwards', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    await editRow(page, A);
    await page.locator('#priceEditInput').fill('5');
    elsewhere.set(A, price(9));
    holdNextPrices = true;
    holdArmed = true;
    const saving = putDone(page);
    await page.locator('#priceEditSave').click();
    await saving;
    await until(() => heldPrices.length === 1, 'the conflict path did not read the book');
    elsewhere.set(A, price(11));
    await poll(page);
    check('backwards: a newer round applied the newest book', (await revision(page)).endsWith('#6') && (await rowInput(page, A)) === '$11', `${await revision(page)} ${await rowInput(page, A)}`);
    if (process.env.TS_TRACE) console.log('[backwards] before release', await revision(page), await rowInput(page, A), 'server revision', host.book().revision);
    if (process.env.TS_TRACE) console.log('[backwards] releasing', Date.now());
    heldPrices.shift()();
    await settle(page);
    if (process.env.TS_TRACE) console.log('[backwards] after release', await revision(page), await rowInput(page, A));
    check('backwards: the older answer of the conflict path changes nothing', (await revision(page)).endsWith('#6') && (await rowInput(page, A)) === '$11', `${await revision(page)} ${await rowInput(page, A)}`);
    check('backwards: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── The answer of a save never arrives although the server applied it: the page reads the book back, recognizes
  //    its entry, and reports the save; nothing is sent a second time.
  const loseAnswerAfterServer = async (route) => {
    if (route.request().method() !== 'PUT') { await route.continue(); return; }
    await route.fetch();
    await route.abort('connectionreset');
  };
  const pricesUrl = (url) => url.pathname === `${base}/prices`;
  const lostWrites = async (page, prepare, submit) => {
    await page.route(pricesUrl, loseAnswerAfterServer);
    await prepare();
    const sent = capture.putPrices.length;
    await submit();
    await settle(page);
    await page.unroute(pricesUrl, loseAnswerAfterServer);
    return capture.putPrices.length - sent;
  };
  await section('lost answer: a plain save', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    await editRow(page, C);
    const writes = await lostWrites(page, () => page.locator('#priceEditInput').fill('4'), () => page.locator('#priceEditSave').click());
    await page.waitForFunction(() => !document.getElementById('cancelPricing').disabled);
    await settle(page);
    check('lost plain save: one write reached the server, none was repeated', writes === 1 && host.book().prices[C].input === 4, String(writes));
    check('lost plain save: recognized as saved', (await editState(page)).open === false && (await settingsState(page)).error === '', JSON.stringify(await editState(page)) + ' / ' + (await settingsState(page)).error);
    check('lost plain save: the row shows the saved price', (await rowInput(page, C)) === '$4', await rowInput(page, C));
    check('lost plain save: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  await section('lost answer: a save with a tier name the server normalizes', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    await editRow(page, C);
    await page.locator('details.price-advanced summary').click();
    await page.locator('#priceEditAdvanced').fill('{"service_tiers":{" Flex ":{"input":3,"output":3,"context_tiers":[{"threshold":200000,"input":5,"output":5}]}}}');
    const writes = await lostWrites(page, () => {}, () => page.locator('#priceEditSave').click());
    await page.waitForFunction(() => !document.getElementById('cancelPricing').disabled);
    await settle(page);
    check('lost tier save: stored under the normalized tier name', writes === 1 && Object.keys(host.book().prices[C].service_tiers || {}).join() === 'flex', JSON.stringify(host.book().prices[C]));
    check('lost tier save: recognized as saved', (await editState(page)).open === false && (await settingsState(page)).error === '', JSON.stringify(await editState(page)) + ' / ' + (await settingsState(page)).error);
    check('lost tier save: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  await section('lost answer: a write that never reached the server', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    const cut = async (route) => { if (route.request().method() === 'PUT') await route.abort('connectionreset'); else await route.continue(); };
    await page.route(pricesUrl, cut);
    await page.locator(`#priceList tr[data-model="${C}"] .remove-model-price`).click();
    await page.locator('#priceConfirmOk').click();
    await page.waitForFunction((model) => document.getElementById('priceError').textContent.includes(model) && !document.getElementById('cancelPricing').disabled, C, { timeout: 8000 });
    await settle(page);
    await page.unroute(pricesUrl, cut);
    check('lost unanswered write: reported as unverified, the entry stays', (await settingsState(page)).error === text('pricing.writeUnverified', { model: C }) && (await rowExists(page, C)) === 1, (await settingsState(page)).error);
    check('lost unanswered write: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Saving the matching settings refreshes the costs, the model table, and the request table, which all depend on them.
  await section('settings: saved settings refresh the statistics', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, log, errors } = await openPage(context);
    await openPricing(page);
    await page.locator('[data-pricing-tab="sync"]').click();
    await page.locator('#providerPriority').fill('anthropic, openai');
    const saving = putDone(page);
    const start = log.length;
    await page.locator('#saveSyncSettings').click();
    const response = await saving;
    await page.waitForFunction(() => !document.getElementById('saveSyncSettings').disabled);
    await settle(page);
    const after = log.slice(start).filter((entry) => entry.method === 'GET').map((entry) => entry.path);
    check('settings refresh: saved', Boolean(response) && response.status() === 200 && (await settingsState(page)).error === '', code(response));
    check('settings refresh: costs, model table, and request table were read again', ['/costs', '/stats/groups', '/requests', '/prices'].every((path) => after.includes(path)), after.join(' '));
    check('settings refresh: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── The settings were changed elsewhere: the save is refused once, the form is locked until the latest settings
  //    were loaded, and the user's edit can then be applied on top of them.
  await section('settings: conflict', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    await page.locator('[data-pricing-tab="sync"]').click();
    await page.locator('#providerPriority').fill('anthropic');
    check('settings conflict: no reload button before a conflict', (await settingsState(page)).reload?.hidden === true, JSON.stringify((await settingsState(page)).reload));
    elsewhere.settings({ provider_priority: ['google'], ignored_suffixes: [], mappings: [] });
    const saving = putDone(page);
    await page.locator('#saveSyncSettings').click();
    const response = await saving;
    await settle(page);
    let state = await settingsState(page);
    check('settings conflict: answered 409 sync_settings_conflict', Boolean(response) && response.status() === 409 && (await response.json()).code === 'sync_settings_conflict', code(response));
    check('settings conflict: saving is locked and the latest settings can be loaded', state.saveDisabled === true && state.reload && state.reload.hidden === false && state.reload.text.length > 0, JSON.stringify(state));
    check('settings conflict: reported in the settings', state.error === text('pricing.conflictSettings'), JSON.stringify(state.error));
    check('settings conflict: the user\'s input is kept', state.priority === 'anthropic', state.priority);
    const sent = capture.putPrices.length;
    await page.evaluate(() => document.getElementById('saveSyncSettings').click());
    await page.waitForTimeout(300);
    check('settings conflict: the locked form sends nothing', capture.putPrices.length === sent);
    await page.locator('#syncSettingsReloadLatest').click();
    await page.waitForFunction(() => !document.getElementById('saveSyncSettings').disabled);
    await settle(page);
    state = await settingsState(page);
    check('settings conflict: the reload shows the stored settings and unlocks saving', state.priority === 'google' && state.saveDisabled === false && state.error === text('pricing.latestSettingsLoaded'), JSON.stringify(state));
    await page.locator('#providerPriority').fill('anthropic, google');
    const savingAgain = putDone(page);
    await page.locator('#saveSyncSettings').click();
    await savingAgain;
    await settle(page);
    state = await settingsState(page);
    check('settings conflict: the edit is saved on top of the latest settings', host.book().sync_settings.provider_priority.join() === 'anthropic,google' && state.toast === true && state.saveDisabled === false, JSON.stringify(host.book().sync_settings));
    check('settings conflict: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── The answer of a settings save never arrives although the server applied it.
  await section('lost answer: settings', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    await page.locator('[data-pricing-tab="sync"]').click();
    await page.route(pricesUrl, loseAnswerAfterServer);
    await page.locator('#providerPriority').fill('OpenAI, openai');
    const start = capture.putPrices.length;
    await page.locator('#saveSyncSettings').click();
    await page.waitForFunction(() => !document.getElementById('saveSyncSettings').disabled, null, { timeout: 8000 });
    await settle(page);
    await page.unroute(pricesUrl, loseAnswerAfterServer);
    const state = await settingsState(page);
    check('lost settings: stored normalized by the server', capture.putPrices.length - start === 1 && host.book().sync_settings.provider_priority.join() === 'openai', JSON.stringify(host.book().sync_settings));
    check('lost settings: recognized as saved', state.error === '' && state.priority === 'openai' && state.saveDisabled === false, JSON.stringify(state));
    check('lost settings: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── A synchronization adopts the book the server answers with before the statistics are refreshed.
  await section('sync: the answered book is adopted at once', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    await page.locator('[data-pricing-tab="sync"]').click();
    await page.locator('#cliModelsKeyInput').fill('catalog-key');
    const catalog = page.waitForResponse((response) => new URL(response.url()).pathname === '/v1/models');
    await page.locator('#loadCLIModels').click();
    await catalog;
    await page.waitForFunction(() => !document.getElementById('syncPrices').disabled);
    holdNextPrices = true;
    holdArmed = true;
    const syncing = answer(page, 'POST', '/prices/sync');
    await page.locator('#syncPrices').click();
    const response = await syncing;
    await until(() => heldPrices.length === 1, 'the refresh after the synchronization did not read the book');
    check('sync: the synchronization succeeded', Boolean(response) && response.status() === 200 && host.book().prices[SYNC]?.input === 7, code(response));
    check('sync: the synced entry is listed while the refresh is still waiting', (await rowExists(page, SYNC)) === 1 && (await revision(page)).endsWith(`#${host.book().revision}`), `${await rowExists(page, SYNC)} ${await revision(page)}`);
    heldPrices.shift()();
    await settle(page);
    check('sync: the page settled on the synchronized book', (await revision(page)).endsWith(`#${host.book().revision}`) && (await rowInput(page, SYNC)) === '$7', `${await revision(page)} ${await rowInput(page, SYNC)}`);
    check('sync: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Pre-load sync settings gating: saving is disabled until initial GET /prices arrives, and edits typed before
  //    load either adopt the baseline version (if server matches defaults) or engage conflict lock (if server differs).
  await section('settings: pre-load gating and dirty default adoption', async () => {
    host.setBook({
      ...START,
      sync_settings: {
        provider_priority: ['openai', 'google', 'anthropic'],
        ignored_suffixes: ['-thinking', '-preview', '-high', '-low', '(thinking)', '(xhigh)', '(high)', '(low)'],
        mappings: [],
      },
    });
    holdNextPrices = true;
    holdArmed = true;
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context, { waitForPrices: false });
    await openPricing(page);
    await page.locator('[data-pricing-tab="sync"]').click();
    check('pre-load default: save disabled before initial GET /prices', (await settingsState(page)).saveDisabled === true);
    await page.locator('#providerPriority').fill('anthropic');
    check('pre-load default: save still disabled while dirty before load', (await settingsState(page)).saveDisabled === true);
    await until(() => heldPrices.length === 1, 'initial GET /prices was not held');
    heldPrices.shift()();
    await settle(page);
    await page.evaluate(() => window.__hook.stop());
    const afterLoad = await settingsState(page);
    check('pre-load default: unlocks cleanly and preserves typed draft', afterLoad.saveDisabled === false && afterLoad.priority === 'anthropic' && afterLoad.reload.hidden === true, JSON.stringify(afterLoad));
    const saving = putDone(page);
    await page.locator('#saveSyncSettings').click();
    const response = await saving;
    await settle(page);
    check('pre-load default: save succeeds with 200 and server settings version', Boolean(response) && response.status() === 200 && host.book().sync_settings.provider_priority.join() === 'anthropic', code(response));
    check('pre-load default: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  await section('settings: pre-load dirty locks when server holds non-default settings', async () => {
    serveStart();
    holdNextPrices = true;
    holdArmed = true;
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context, { waitForPrices: false });
    await openPricing(page);
    await page.locator('[data-pricing-tab="sync"]').click();
    await page.locator('#providerPriority').fill('google');
    await until(() => heldPrices.length === 1, 'initial GET /prices was not held');
    heldPrices.shift()();
    await settle(page);
    await page.evaluate(() => window.__hook.stop());
    const afterLoad = await settingsState(page);
    check('pre-load non-default: save locked, reload shown, draft kept', afterLoad.saveDisabled === true && afterLoad.reload.hidden === false && afterLoad.priority === 'google', JSON.stringify(afterLoad));
    await page.locator('#syncSettingsReloadLatest').click();
    await settle(page);
    check('pre-load non-default: reloading shows persisted non-default value', (await settingsState(page)).priority === 'openai' && (await settingsState(page)).saveDisabled === false);
    check('pre-load non-default: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Store stale inside open #pricingDialog locks mutating controls across re-renders while leaving inspectable edits.
  await section('stale store locks pricing dialog across table filters', async () => {
    serveStart();
    const context = await contextFor(KEY);
    const { page, errors } = await openPage(context);
    await openPricing(page);
    host.rotateEpoch();
    await poll(page);
    await page.waitForFunction(() => !document.getElementById('storeNotice').hidden);
    await page.locator('#priceSearch').fill('m-');
    const staleUI = await page.evaluate(() => ({
      addDisabled: document.getElementById('addPriceEntry').disabled,
      syncDisabled: document.getElementById('syncPrices').disabled,
      saveSyncDisabled: document.getElementById('saveSyncSettings').disabled,
      removeDisabled: Array.from(document.querySelectorAll('#priceList .remove-model-price')).every((b) => b.disabled),
      restoreDisabled: Array.from(document.querySelectorAll('#priceList .restore-price')).every((b) => b.disabled),
      editEnabled: Array.from(document.querySelectorAll('#priceList .price-edit-link')).every((b) => !b.disabled),
    }));
    check('stale dialog: mutating controls disabled and kept disabled after filter', staleUI.addDisabled && staleUI.syncDisabled && staleUI.saveSyncDisabled && staleUI.removeDisabled && staleUI.restoreDisabled && staleUI.editEnabled, JSON.stringify(staleUI));
    await page.locator('#priceList tr[data-model="m-a"] .price-edit-link').click();
    await page.locator('#priceEditDialog').waitFor({ state: 'visible' });
    check('stale dialog: inspectable editor locks save', (await editState(page)).saveDisabled === true);
    check('stale dialog: no page errors', errors.length === 0, errors.join(' | '));
    await context.close();
  });

  // ── Conflict footers keep Cancel+Save grouped right without isolating Cancel or squeezing Reload on narrow ru viewport.
  await section('conflict footers: ru desktop and mobile alignment', async () => {
    for (const vp of [
      { label: 'desktop-1280', width: 1280, height: 800 },
      { label: 'mobile-390', width: 390, height: 844 },
    ]) {
      serveStart();
      const ctx = await browser.newContext({ viewport: { width: vp.width, height: vp.height }, locale: 'ru-RU', timezoneId: 'UTC' });
      await ctx.addInitScript((value) => { sessionStorage.setItem('tokens-statistic-key', value); }, KEY);
      const { page, errors } = await openPage(ctx);
      await openPricing(page);
      await page.locator('[data-pricing-tab="sync"]').click();
      elsewhere.settings({ provider_priority: ['google'], ignored_suffixes: [], mappings: [] });
      await page.locator('#saveSyncSettings').click();
      await settle(page);
      const syncFooter = await page.evaluate(() => {
        const r = (id) => document.getElementById(id).getBoundingClientRect();
        const body = document.querySelector('#pricingDialog .dialog-body');
        const bodyRect = body.getBoundingClientRect();
        return { reload: r('syncSettingsReloadLatest'), cancel: r('cancelPricing'), save: r('saveSyncSettings'), bodyRect, overflowX: body.scrollWidth - body.clientWidth };
      });
      check(`${vp.label} sync footer: Cancel+Save same row & right-aligned`, Math.abs(syncFooter.cancel.top - syncFooter.save.top) <= 2 && syncFooter.cancel.right <= syncFooter.save.left && Math.abs(syncFooter.save.right - (syncFooter.bodyRect.right - (vp.width <= 768 ? 12 : 22))) <= 2 && (vp.width >= 768 ? syncFooter.cancel.left >= syncFooter.reload.right + 16 : syncFooter.cancel.left >= 100) && syncFooter.overflowX <= 1, JSON.stringify(syncFooter));

      await page.locator('[data-pricing-tab="list"]').click();
      if (vp.width <= 768) await page.locator('#priceCardList .price-edit-link').first().click();
      else await page.locator('#priceList .price-edit-link').first().click();
      await page.locator('#priceEditDialog').waitFor({ state: 'visible' });
      const targetModel = await page.locator('#priceEditModel').inputValue();
      elsewhere.set(targetModel, price(11));
      await page.locator('#priceEditSave').click();
      await settle(page);
      const editFooter = await page.evaluate(() => {
        const r = (id) => document.getElementById(id).getBoundingClientRect();
        const dlg = document.getElementById('priceEditDialog');
        return { reload: r('priceEditReloadLatest'), cancel: r('priceEditCancel'), save: r('priceEditSave'), overflowX: dlg.scrollWidth - dlg.clientWidth };
      });
      check(`${vp.label} edit footer: Cancel+Save grouped right and reload unsqueezed`, Math.abs(editFooter.cancel.top - editFooter.save.top) <= 2 && editFooter.cancel.right <= editFooter.save.left && editFooter.reload.height <= 30 && editFooter.overflowX <= 1, JSON.stringify(editFooter));
      check(`${vp.label} footer: no page errors`, errors.length === 0, errors.join(' | '));
      await ctx.close();
    }
  });
} finally {
  await browser.close();
  host.close();
}

const failed = results.filter((item) => !item.ok);
console.log(`conflict checks: ${results.length - failed.length}/${results.length} passed`);
if (failed.length) {
  throw new Error(`conflict browser regression failed: ${failed.map((item) => item.name).join('; ')}`);
}
