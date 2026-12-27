// CSV export follows the page: the grouping, the filters, and the sort of the
// model table; an anonymous API key code as last column of the model details
// and nothing else that identifies a key; and everything that shapes the files
// is fixed when the export starts.
import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';
import {
  readDashboardFile, startDashboardServer, defaultFixtures, installExportCapture,
  waitForExports, readCapturedExports, loadLocaleCatalogs,
} from './helpers.mjs';

const [htmlPath, chromePath, localesDir] = process.argv.slice(2);
if (!htmlPath || !chromePath || !localesDir) {
  throw new Error('usage: node test/dashboard_export_grouping.mjs <dashboard-html-path> <google-chrome-path> <locales-dir>');
}
const original = (await readDashboardFile(htmlPath)).toString();
// Exposes the poll timer and the language switch without replacing any data-loading function, so that the requests of this scenario are only its own.
const marker = "if(!pluginID){text('error',t('error.missingPluginID'));return;}";
assert.ok(original.includes(marker));
const dashboardHTML = original.replace(marker, `window.__exportTest={stop:function(){clearInterval(refreshTimer);},language:function(code){return applyLocaleChange(code);}};${marker}`);
const en = (await loadLocaleCatalogs(localesDir, [{ code: 'en', file: 'en.json' }])).en;

const REF_A = `g1:${'a'.repeat(32)}`;
const REF_B = `g2:${'b'.repeat(32)}`;
const REF_C = `g10:${'c'.repeat(32)}`;
const SECRET = { [REF_A]: 'sk-secret-AAAA', [REF_B]: 'sk-secret-BBBB', [REF_C]: 'sk-secret-CCCC' };
const LABEL = 'Team Alpha private label';
const cost = (requests, total) => ({
  requests, priced_requests: requests, unpriced_requests: 0, input_usd: total / 2, output_usd: total / 2,
  reasoning_usd: 0, cache_read_usd: 0, cache_creation_usd: 0, cache_creation_1h_usd: 0, total_usd: total, coverage: 'complete',
});
const groupRow = (model, provider, source, ref, requests, total) => ({
  model, provider, source, executor_type: 'openai', auth_type: 'api_key', service_tier: '', reasoning_effort: '',
  requests, failed_requests: 0, input_tokens: total / 2, output_tokens: total / 2, reasoning_tokens: 0, cache_read_tokens: 0,
  cache_creation_tokens: 0, total_tokens: total, average_ttft_ns: 200000, average_latency_ns: 1000000,
  api_key_ref: ref, api_key: SECRET[ref] || '', api_key_status: 'available', price_source: 'manual',
  estimated_cost: cost(requests, total / 1000), price_sources: ['manual'],
});
const requestRow = (sequence, model, alias, upstream, extra = {}) => ({
  sequence, time: `2026-08-23T11:59:${String(59 - sequence).padStart(2, '0')}.000Z`, model, alias, response_model: upstream,
  provider: 'p1', source: 'cli', result: 'success', input_tokens: 10, output_tokens: 20, reasoning_tokens: 0, cache_read_tokens: 0,
  cache_creation_tokens: 0, total_tokens: 30, latency_ns: 1000000, ttft_ns: 200000, generation_ns: 800000, tps: 25, cache_hit: false, ...extra,
});
// The full set of the database; the page shows the same rows.
const ALL_GROUPS = [
  groupRow('m-a', 'p1', 'cli', REF_A, 5, 500),
  groupRow('m-a', 'p1', 'ide', REF_B, 2, 200),
  groupRow('m-b', 'p2', 'cli', REF_C, 3, 300),
  groupRow('', 'p2', 'cli', '', 1, 100),
];
const ALL_REQUESTS = [
  requestRow(1, 'm-a', 'alias-a', 'up-1', { cache_hit: true, estimated_cost: { ...cost(1, 0.25), source: 'manual', accounting_mode: 'standard', tier_threshold: '', coverage: 'complete', missing_reasons: [] } }),
  requestRow(2, 'm-b', 'alias-b', 'up-2', { result: '失败 (HTTP 500)', failed: true }),
  requestRow(3, '', '', '', { cache_hit: true }),
];
const fixtures = defaultFixtures({ model: 'm-a' });
fixtures.apiKeyInfo = { api_key_tracking_enabled: true, api_key_uses_default_secret: false, api_key_labels: { [REF_A]: LABEL } };
fixtures.preferences = { dimension_page_size: 2 };
fixtures.exchangeRate = { schema_version: 1, base: 'USD', quote: 'CNY', rate: 7.5, effective_at: '2026-08-23T12:00:00.000Z', fetched_at: '2026-08-23T12:00:00.000Z' };
fixtures.statsInitial = {
  generated_at: '2026-08-23T12:00:00.000Z', last_used: '2026-08-23T11:59:00.000Z',
  models: [{ model: 'm-a', provider: 'p1', requests: 7, input_tokens: 350, output_tokens: 350, total_tokens: 700 }, { model: 'm-b', provider: 'p2', requests: 3, input_tokens: 150, output_tokens: 150, total_tokens: 300 }, { model: '', provider: 'p2', requests: 1, input_tokens: 50, output_tokens: 50, total_tokens: 100 }],
  all_models: ['m-a', 'm-b'], sources: ['cli', 'ide'], api_keys: [REF_A, REF_B, REF_C].map((ref) => ({ ref, key: SECRET[ref], status: 'available' })),
  has_untitled_model: true, bucket_seconds: 86400,
};
fixtures.statsGroups = { items: ALL_GROUPS, total: ALL_GROUPS.length };
fixtures.requests = { generated_at: '2026-08-23T12:00:00.000Z', range: '24h', total: ALL_REQUESTS.length, offset: 0, limit: 100, items: ALL_REQUESTS };
fixtures.exportSnapshot = { requests: ALL_REQUESTS, groups: ALL_GROUPS, price_book_revision: 0 };

const state = { holdExport: false };
const exportHeld = [];
const host = startDashboardServer({
  dashboardHTML, pluginId: 'export-grouping-browser-test', fixtures,
  rawHandler(request, response, url) {
    if (state.holdExport && url.pathname === `${host.managementBase}/export`) {
      exportHeld.push(response);
      return true;
    }
    return false;
  },
});
const managementBase = host.managementBase;

// Minimal RFC 4180 reader for the files the dashboard writes.
const parseCsv = (text) => {
  const rows = [];
  let row = [], cell = '', quoted = false;
  const body = text.replace(/^\uFEFF/, '');
  for (let i = 0; i < body.length; i++) {
    const ch = body[i];
    if (quoted) {
      if (ch === '"' && body[i + 1] === '"') { cell += '"'; i++; }
      else if (ch === '"') quoted = false;
      else cell += ch;
    } else if (ch === '"') quoted = true;
    else if (ch === ',') { row.push(cell); cell = ''; }
    else if (ch === '\n') { row.push(cell); rows.push(row); row = []; cell = ''; }
    else if (ch !== '\r') cell += ch;
  }
  if (cell.length || row.length) { row.push(cell); rows.push(row); }
  return rows;
};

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
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
};
let inFlight = 0;
const exportsOf = [];
const requests = [];
const tracked = (url) => url.pathname.startsWith(`${managementBase}/`);

try {
  const context = await browser.newContext({ locale: 'en-US', timezoneId: 'UTC' });
  installExportCapture(context);
  await context.addInitScript((key) => { sessionStorage.setItem('tokens-statistic-key', key); }, 'export-grouping-key');
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', (error) => errors.push(String(error)));
  page.on('request', (request) => {
    if (!tracked(new URL(request.url()))) return;
    inFlight++;
    const url = new URL(request.url());
    requests.push({ path: url.pathname.slice(managementBase.length), params: url.searchParams });
  });
  const done = (request) => { if (tracked(new URL(request.url()))) inFlight--; };
  page.on('requestfinished', done);
  page.on('requestfailed', done);
  const settle = async () => {
    const deadline = Date.now() + 15000;
    let idleSince = null;
    while (Date.now() < deadline) {
      if (inFlight > 0) idleSince = null;
      else {
        if (idleSince === null) idleSince = Date.now();
        if (Date.now() - idleSince >= 350) return;
      }
      await new Promise((resolve) => setTimeout(resolve, 20));
    }
    throw new Error('the page did not settle');
  };
  const last = (path) => [...requests].reverse().find((entry) => entry.path === path);
  const same = (left, right, keys) => keys.every((key) => left.params.get(key) === right.params.get(key));
  const FILTER_KEYS = ['group_by', 'sort', 'direction', 'source', 'scope_model', 'scope_model_kind', 'model', 'model_kind', 'exclude_model', 'exclude_model_kind', 'exclude_untitled', 'request_model', 'request_model_kind', 'request_source', 'request_result', 'start', 'end'];
  // Clicks the CSV export, waits for the two files, and returns them parsed with the request that produced them.
  const exportCsv = async (count) => {
    const before = requests.length;
    const existing = exportsOf.length;
    await page.locator('#exportButton').click();
    await page.locator('#exportMenu').waitFor({ state: 'visible' });
    await page.locator('#exportCSV').click();
    await until(() => last('/export') && requests.indexOf(last('/export')) >= before, 'the export request did not go out');
    if (count !== undefined) { await waitForExports(page, count); }
    const files = (await readCapturedExports(page)).slice(existing);
    // Let the closing animation of the export menu finish before another control is used.
    await page.waitForTimeout(300);
    const names = files.map((file) => file.name);
    exportsOf.push(...files);
    return { files, request: last('/export'), names };
  };
  const modelFile = (files) => files.find((file) => /^model-details-/.test(file.name || ''));
  const requestFile = (files) => files.find((file) => /^request-details-/.test(file.name || ''));
  // Opening the export menu closes the column menu, so open it when it is closed or still closing.
  const openColumnMenu = async () => {
    const menu = page.locator('#dimensionColumnsMenu');
    const isOpen = () => menu.evaluate((node) => !node.hidden && node.classList.contains('is-open'));
    if (!(await isOpen())) {
      await page.locator('#dimensionColumnsButton').click();
      await until(isOpen, 'the column menu did not open');
    }
  };
  const hideColumn = async (label) => {
    await openColumnMenu();
    const before = requests.length;
    await page.locator(`#dimensionColumnsMenu`).getByLabel(label, { exact: true }).uncheck();
    await until(() => requests.slice(before).some((entry) => entry.path === '/stats/groups'), `hiding ${label} did not reload the model table`);
    await settle();
  };

  await page.goto(await host.ready, { waitUntil: 'domcontentloaded' });
  await page.waitForFunction(() => document.querySelectorAll('#groups tr').length === 4 && document.getElementById('refreshButton').disabled === false, undefined, { timeout: 10000 });
  await settle();
  await page.evaluate(() => window.__exportTest.stop());

  // ── Every grouping column visible: the export asks for the page's grouping and sort and carries every row.
  await page.locator('#dimensionColumnsButton').click();
  await page.locator('#dimensionColumnsMenu').waitFor({ state: 'visible' });
  let out = await exportCsv(2);
  const groupsQuery = [...requests].reverse().find((entry) => entry.path === '/stats/groups');
  check('export: asks for the grouping and sort the model table shows', same(out.request, groupsQuery, FILTER_KEYS), `${out.request.params}\n${groupsQuery.params}`);
  let modelCsv = parseCsv(modelFile(out.files).text);
  let requestCsv = parseCsv(requestFile(out.files).text);
  const modelHeaders = en['export.modelCsvHeaders'].split(',');
  const requestHeaders = en['export.csvHeaders'].split(',');
  check('model details: 29 columns with the anonymous key code last', modelHeaders.length === 29 && modelHeaders[28] === 'API key code'
    && JSON.stringify(modelCsv[0]) === JSON.stringify(modelHeaders), JSON.stringify(modelCsv[0]));
  check('request details: the 28 columns as before', JSON.stringify(requestCsv[0]) === JSON.stringify(requestHeaders) && requestCsv.slice(1).every((row) => row.length === 28), JSON.stringify(requestCsv[0]));
  check('model details: every row has 29 cells', modelCsv.slice(1).every((row) => row.length === 29), JSON.stringify(modelCsv.slice(1).map((row) => row.length)));
  // The codes number the full internal references in sorted order; the row without a key gets none.
  const sortedRefs = [REF_A, REF_B, REF_C].sort();
  const codeOf = (ref) => (ref ? `Key-${String(sortedRefs.indexOf(ref) + 1).padStart(3, '0')}` : '');
  const byKeyColumn = modelHeaders.indexOf('API key code');
  const expectedCodes = ALL_GROUPS.map((row) => codeOf(row.api_key_ref));
  const codes = modelCsv.slice(1).map((row) => row[byKeyColumn]);
  check('model details: one anonymous code per API key, numbered by internal reference', JSON.stringify(codes) === JSON.stringify(expectedCodes) && new Set(codes.filter(Boolean)).size === 3, JSON.stringify({ codes, expectedCodes }));
  const unnamed = modelCsv.slice(1).find((row) => row[modelHeaders.indexOf('Model')] === en['model.untitled']);
  check('model details: a request without a model name is exported under the page label with no code', Boolean(unnamed) && unnamed[byKeyColumn] === '', JSON.stringify(unnamed));
  const columnSum = (rows, name) => rows.slice(1).reduce((sum, row) => sum + Number(row[modelHeaders.indexOf(name)]) || 0, 0);
  check('model details: requests and tokens of the whole set', columnSum(modelCsv, 'Requests') === 11 && columnSum(modelCsv, 'Total Tokens') === 1100, JSON.stringify(modelCsv.slice(1).map((row) => row.slice(9, 17))));
  const moneySum = modelCsv.slice(1).reduce((sum, row) => sum + (Number(row[modelHeaders.indexOf('Total USD')]) || 0), 0);
  check('model details: the amounts of the whole set, in USD', Math.abs(moneySum - 1.1) < 1e-9, String(moneySum));
  const texts = out.files.map((file) => file.text);
  check('export: neither file names a key, its reference, or its label', texts.every((text) => !text.includes('sk-secret') && ![REF_A, REF_B, REF_C].some((ref) => text.includes(ref)) && !/[0-9a-f]{32}/.test(text) && !text.includes(LABEL)), texts.join('\n').slice(0, 300));
  const failedRow = requestCsv.slice(1).find((row) => row[requestHeaders.indexOf('Result')] === 'Failed (HTTP 500)');
  check('request details: result, cache hit, and miss are written out', Boolean(failedRow) && requestCsv.slice(1).filter((row) => row[requestHeaders.indexOf('Cache hit')] === en['cache.hit']).length === 2
    && requestCsv.slice(1).filter((row) => row[requestHeaders.indexOf('Cache hit')] === en['cache.miss']).length === 1, JSON.stringify(requestCsv.slice(1).map((row) => row.slice(6, 7).concat(row.slice(17, 18)))));

  // ── The API Key column hidden: the grouping merges the keys and no code is written.
  await hideColumn(en['table.apiKey']);
  out = await exportCsv(4);
  check('export: follows a hidden grouping column', out.request.params.get('group_by') === last('/stats/groups').params.get('group_by') && !out.request.params.get('group_by').split(',').includes('api_key')
    && same(out.request, last('/stats/groups'), FILTER_KEYS), `${out.request.params}\n${last('/stats/groups').params}`);
  modelCsv = parseCsv(modelFile(out.files).text);
  check('model details: no code when the API key grouping is hidden', modelCsv.slice(1).every((row) => row[byKeyColumn] === '') && modelCsv.slice(1).every((row) => row.length === 29), JSON.stringify(modelCsv.slice(1).map((row) => row[byKeyColumn])));
  check('export: still nothing that names a key', out.files.every((file) => !file.text.includes('sk-secret') && !file.text.includes(LABEL)));

  // ── Only the model column left: the export names that grouping explicitly.
  for (const label of [en['table.alias'], en['table.upstreamModel'], en['table.provider'], en['table.source'], en['table.executor'], en['table.authType'], en['table.serviceTier'], en['table.reasoningEffort']]) {
    await hideColumn(label);
  }
  out = await exportCsv(6);
  check('export: only the model column left sends group_by=model', out.request.params.get('group_by') === 'model' && last('/stats/groups').params.get('group_by') === 'model', out.request.params.toString());
  modelCsv = parseCsv(modelFile(out.files).text);
  check('model details: rows keep their model with one grouping column', modelCsv.slice(1).map((row) => row[0]).join('|') === ALL_GROUPS.map((row) => row.model || en['model.untitled']).join('|') && modelCsv.slice(1).every((row) => row[byKeyColumn] === ''), JSON.stringify(modelCsv.slice(1).map((row) => row[0])));

  // ── Filters by requests without a model name reach the export as a kind, never as the translated label.
  await openColumnMenu();
  await page.locator('#dimensionColumnsShowAll').click();
  await settle();
  await page.locator('#modelFilter').selectOption({ label: en['model.untitled'] });
  await until(() => last('/stats/groups')?.params.get('scope_model_kind') === 'untitled', 'the unnamed page-wide model filter did not reach the model table');
  await settle();
  await page.locator('#requestModelFilter').selectOption({ label: en['model.untitled'] });
  await until(() => last('/requests')?.params.get('model_kind') === 'untitled', 'the unnamed request filter did not reach the request table');
  await settle();
  out = await exportCsv(8);
  const exportParams = out.request.params;
  check('export: the unnamed model filters are sent as kinds', exportParams.get('scope_model_kind') === 'untitled' && !exportParams.has('scope_model') && exportParams.get('request_model_kind') === 'untitled' && !exportParams.has('request_model')
    && !exportParams.toString().includes(encodeURIComponent(en['model.untitled'])), exportParams.toString());
  check('export: the page label is never a request value', !requests.some((entry) => entry.params.toString().includes('__untitled__') || entry.params.toString().includes(encodeURIComponent(en['model.untitled']))), '');

  // ── Language, currency, and exchange rate are fixed when the export starts.
  await page.locator('#modelFilter').selectOption('');
  await page.locator('#requestModelFilter').selectOption('');
  await settle();
  state.holdExport = true;
  await page.locator('#exportButton').click();
  await page.locator('#exportMenu').waitFor({ state: 'visible' });
  await page.locator('#exportCSV').click();
  await until(() => exportHeld.length > 0, 'the export request did not arrive');
  await page.evaluate(() => window.__exportTest.language('zh-CN'));
  await page.locator('#costCurrencyButton').click();
  await page.waitForFunction(() => document.getElementById('costCurrencyButton').textContent === '￥', undefined, { timeout: 5000 });
  // The export request is still held, so the page cannot be idle here; give the language and currency switch a moment to land.
  await page.waitForTimeout(600);
  state.holdExport = false;
  host.reply(exportHeld.shift(), fixtures.exportSnapshot);
  await waitForExports(page, 10);
  const frozen = (await readCapturedExports(page)).slice(8);
  check('freeze: the files keep the language of the export start', frozen.every((file) => !file.text.includes('模型') && !file.text.includes('命中')), frozen.map((file) => file.text.slice(0, 60)).join(' / '));
  const frozenModel = parseCsv(frozen.find((file) => /^model-details-/.test(file.name)).text);
  const frozenRequest = parseCsv(frozen.find((file) => /^request-details-/.test(file.name)).text);
  check('freeze: the words inside the files are still English', JSON.stringify(frozenModel[0]) === JSON.stringify(modelHeaders) && frozenRequest.slice(1).filter((row) => row[requestHeaders.indexOf('Cache hit')] === en['cache.hit']).length === 2
    && frozenRequest.slice(1).some((row) => row[requestHeaders.indexOf('Result')] === 'Failed (HTTP 500)') && frozenModel.slice(1).some((row) => row[0] === en['model.untitled']), JSON.stringify(frozenRequest.slice(1).map((row) => row.slice(17, 18).concat(row.slice(6, 7)))));
  const frozenMoney = frozenModel.slice(1).reduce((sum, row) => sum + (Number(row[modelHeaders.indexOf('Total USD')]) || 0), 0);
  check('freeze: currency and exchange rate stay those of the export start', Math.abs(frozenMoney - 1.1) < 1e-9 && !frozenModel[0].some((header) => header.includes('CNY')), `${frozenMoney} / ${frozenModel[0].slice(19, 24)}`);
  check('freeze: the file names keep the time range of the export start', frozen.map((file) => file.name.replace(/^(request|model)-details-/, '')).every((part) => part === out.names[0].replace(/^request-details-/, '')), JSON.stringify(frozen.map((file) => file.name)));
  check('export: the page switched language and currency meanwhile', await page.evaluate(() => document.getElementById('apiKeyFilterValue').textContent) !== en['apiKey.all']);
  check('export: no page errors', errors.length === 0, errors.join(' | '));
  await context.close();
} catch (error) {
  check('export scenario ran to the end', false, String(error && error.stack ? error.stack : error).split('\n').slice(0, 3).join(' | '));
} finally {
  await browser.close();
  host.close();
}

const failed = results.filter((item) => !item.ok);
console.log(`export grouping checks: ${results.length - failed.length}/${results.length} passed`);
if (failed.length) {
  throw new Error(`export grouping browser regression failed: ${failed.map((item) => item.name).join('; ')}`);
}
