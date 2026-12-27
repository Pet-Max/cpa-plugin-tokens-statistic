import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';
import { readDashboardFile, startDashboardServer, authenticate, defaultFixtures, installExportCapture, waitForExports, readCapturedExports } from './helpers.mjs';

const [htmlPath, chromePath] = process.argv.slice(2);
const model = 'linked-test-model';
const fixtures = defaultFixtures({ model });
fixtures.statsInitial.sources = ['old-source', 'new-source'];
fixtures.priceBook.prices[model] = { input: 1, output: 2, cache_read: 0.1, cache_creation: 1.25, cache_creation_5m: 1.25, cache_creation_1h: 2 };
const capture = { putPrices: [], postPreferences: [], postSync: [] };
let holdCosts = false, holdGroups = false, holdExport = false, holdInitial = false, amount = 12;
let costQueue = [], groupQueue = [], exportQueue = [], initialQueue = [], groupReads = 0, exportReads = 0;
const cost = (value) => ({ requests: 1, priced_requests: 1, unpriced_requests: 0, input_usd: value, output_usd: 0, cache_read_usd: 0, cache_creation_usd: 0, total_usd: value, coverage: 'complete' });
const groups = (value) => [{ ...fixtures.statsGroups.items[0], estimated_cost: cost(value), price_sources: ['manual'] }];
const costs = (value) => ({ summary: cost(value), models: [{ model, ...cost(value) }] });
const send = (response, value, status = 200) => {
  response.writeHead(status, { 'content-type': 'application/json' });
  response.end(JSON.stringify(value));
};
const until = async (condition) => {
  const deadline = Date.now() + 5000;
  while (!condition()) {
    if (Date.now() >= deadline) throw new Error('mock request did not arrive');
    await new Promise((resolve) => setTimeout(resolve, 10));
  }
};

// Expose closure operations without replacing renderers or data-loading functions.
const original = (await readDashboardFile(htmlPath)).toString();
const marker = "if(!pluginID){text('error',t('error.missingPluginID'));return;}";
assert.ok(original.includes(marker));
const dashboardHTML = original.replace(marker, `window.__linked={
  stop:function(){clearInterval(refreshTimer);},
  state:function(){return {pending:costPending,error:costLoadError,amount:currentCosts&&currentCosts.summary.total_usd,groupAmount:currentDimensionGroups[0]&&currentDimensionGroups[0].estimated_cost.total_usd};},
  sort:function(key){dimensionSortKey=key;return loadGroups(statsLoadSequence,dateRangeQuery());},
  refreshPrices:function(){return reloadPricesAndCosts();},
  hide:function(){hiddenModels.add('${model}');}
};${marker}`);
const host = startDashboardServer({ dashboardHTML, pluginId: 'linked-regressions', fixtures, capture,
  rawHandler(request, response, url) {
    if (!request.headers.authorization) return false;
    if (holdInitial && url.pathname.endsWith('/stats/initial')) {
      initialQueue.push(response);
      return true;
    }
    if (url.pathname.endsWith('/costs')) {
      if (holdCosts) costQueue.push(response); else send(response, costs(amount));
      return true;
    }
    if (url.pathname.endsWith('/stats/groups')) {
      groupReads++;
      if (holdGroups) groupQueue.push(response); else send(response, { items: groups(amount), total: 1 });
      return true;
    }
    if (url.pathname.endsWith('/export')) {
      exportReads++;
      if (holdExport) exportQueue.push(response); else send(response, { requests: fixtures.requests.items, groups: groups(amount) });
      return true;
    }
    return false;
  },
});
const browser = await chromium.launch({ executablePath: chromePath, headless: true });
try {
  const context = await browser.newContext({ locale: 'en-US', timezoneId: 'UTC' });
  installExportCapture(context);
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', (error) => errors.push(String(error)));
  await page.goto(await host.ready);
  await authenticate(page, { managementBase: host.managementBase, key: 'linked-key' });
  await page.evaluate(() => window.__linked.stop());
  await page.waitForFunction(() => document.getElementById('estimatedCost').textContent === '$12.00');

  holdCosts = true;
  await page.locator('#sourceFilter').selectOption('new-source');
  await until(() => costQueue.length === 1);
  await page.waitForFunction(() => document.getElementById('estimatedCost').textContent === '—');
  assert.equal((await page.evaluate(() => window.__linked.state())).amount, null);
  amount = 2;
  send(costQueue.shift(), costs(amount));
  await page.waitForFunction(() => document.getElementById('estimatedCost').textContent === '$2.00');

  await page.locator('#refreshButton').click();
  await until(() => costQueue.length === 1);
  // Same scope, valid previous costs: the text stays as it is while the newer snapshot loads (no stale marker).
  await page.waitForFunction(() => document.getElementById('estimatedCost').textContent === '$2.00');
  assert.equal((await page.evaluate(() => window.__linked.state())).pending, true);
  send(costQueue.shift(), { error: 'cost-offline' }, 503);
  await page.waitForFunction(() => window.__linked.state().error.includes('cost-offline'));
  assert.equal((await page.evaluate(() => window.__linked.state())).pending, false);
  assert.equal(await page.locator('#estimatedCost').textContent(), '~$2.00');
  holdCosts = false;
  await page.locator('#refreshButton').click();
  await page.waitForFunction(() => !window.__linked.state().error && !window.__linked.state().pending);
  await page.waitForLoadState('networkidle');

  holdGroups = true;
  await page.evaluate(() => { window.__linked.sort('requests'); window.__linked.sort('total_tokens'); });
  await until(() => groupQueue.length === 2);
  const older = groupQueue.shift(), newer = groupQueue.shift();
  send(newer, { items: groups(22), total: 1 });
  await page.waitForFunction(() => window.__linked.state().groupAmount === 22);
  const oldResponse = page.waitForResponse((response) => response.url().includes('/stats/groups') && new URL(response.url()).searchParams.get('sort') === 'requests');
  send(older, { items: groups(11), total: 1 });
  await oldResponse;
  await page.waitForLoadState('networkidle');
  assert.equal((await page.evaluate(() => window.__linked.state())).groupAmount, 22);
  holdGroups = false;

  // A price refresh that finishes before the initial stats response stays current.
  holdInitial = true;
  await page.locator('#sourceFilter').selectOption('old-source');
  await until(() => initialQueue.length === 1);
  amount = 9;
  await page.evaluate(() => window.__linked.refreshPrices());
  await page.waitForFunction(() => window.__linked.state().amount === 9);
  send(initialQueue.shift(), fixtures.statsInitial);
  holdInitial = false;
  await page.waitForLoadState('networkidle');
  assert.equal((await page.evaluate(() => window.__linked.state())).amount, 9);
  assert.equal((await page.evaluate(() => window.__linked.state())).pending, false);

  await page.locator('#pricingButton').click();
  await page.locator('#priceList .price-edit-link').first().click();
  await page.locator('.price-advanced summary').click();
  const advanced = page.locator('#priceEditAdvanced');
  const special = JSON.parse(await advanced.inputValue());
  assert.equal(special.cache_creation_5m, 1.25);
  special.cache_creation_5m = -1;
  await advanced.fill(JSON.stringify(special));
  await page.locator('#priceEditSave').click();
  await page.waitForFunction(() => Boolean(document.getElementById('priceEditError').textContent));
  assert.equal(capture.putPrices.length, 0);
  special.cache_creation_5m = 4;
  special.cache_creation_1h = 8;
  await advanced.fill(JSON.stringify(special));
  await page.locator('#priceEditCacheWrite').fill('3');
  await page.setViewportSize({ width: 390, height: 844 });
  const editorBounds = await advanced.boundingBox();
  assert.ok(editorBounds.x >= 0 && editorBounds.x + editorBounds.width <= 390);
  const beforeReads = groupReads;
  amount = 7;
  await page.locator('#priceEditSave').click();
  await page.waitForFunction(() => !document.getElementById('priceEditDialog').open);
  await until(() => groupReads > beforeReads);
  await page.waitForFunction(() => window.__linked.state().amount === 7 && window.__linked.state().groupAmount === 7);
  // One model per write: the entry is sent with the version of the entry the form was opened on.
  assert.equal(capture.putPrices.length, 1);
  assert.equal(capture.putPrices[0].op, 'set');
  assert.equal(capture.putPrices[0].model, model);
  assert.equal(typeof capture.putPrices[0].expected_entry_version, 'string');
  assert.equal(capture.putPrices[0].prices, undefined);
  assert.equal(capture.putPrices[0].price.cache_creation, 3);
  assert.equal(capture.putPrices[0].price.cache_creation_5m, 4);
  assert.equal(capture.putPrices[0].price.cache_creation_1h, 8);
  await page.locator('#cancelPricing').click();

  holdExport = true;
  await page.locator('#exportButton').click();
  await page.locator('#exportCSV').click();
  await until(() => exportQueue.length === 1);
  await page.evaluate(() => window.__linked.hide());
  send(exportQueue.shift(), { requests: fixtures.requests.items, groups: groups(amount) });
  await waitForExports(page, 2);
  const exports = await readCapturedExports(page);
  assert.equal(exportReads, 1);
  // One snapshot, two files: the request details keep their 28 columns, the model details end with the anonymous key code.
  assert.deepEqual(exports.map((item) => item.name.replace(/-.*$/, '')), ['request', 'model']);
  assert.deepEqual(exports.map((item) => item.text.split(/\r?\n/)[0].split(',').length), [28, 29]);
  for (const item of exports) {
    assert.ok(item.text.includes(model), 'in-flight export must retain its original model filter');
  }
  assert.deepEqual(errors, []);
} finally {
  for (const response of [...costQueue, ...groupQueue, ...exportQueue, ...initialQueue]) response.destroy();
  await browser.close();
  host.close();
}
