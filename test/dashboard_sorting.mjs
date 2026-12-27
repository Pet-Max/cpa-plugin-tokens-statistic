// Sorting of both tables: the request table sorts by alias and upstream model,
// no table stays sorted by a column it hides, a changed sort or grouping field
// starts again on the first page, and preferences that hide the sorted or the
// fixed model column are corrected when they are applied.
import { chromium } from 'playwright-core';
import { readDashboardFile, startDashboardServer, defaultFixtures } from './helpers.mjs';

const [htmlPath, chromePath] = process.argv.slice(2);
if (!htmlPath || !chromePath) {
  throw new Error('usage: node test/dashboard_sorting.mjs <dashboard-html-path> <google-chrome-path>');
}
const original = (await readDashboardFile(htmlPath)).toString();
// Exposes the poll timer without replacing any data-loading function, so that the requests of this scenario are only its own.
const marker = "if(!pluginID){text('error',t('error.missingPluginID'));return;}";
if (!original.includes(marker)) throw new Error('dashboard start marker missing');
const dashboardHTML = original.replace(marker, `window.__sortingTest={stop:function(){clearInterval(refreshTimer);}};${marker}`);

const model = 'sorting-model';
const groupRow = (name, provider, requests) => ({
  model: name, provider, source: 'cli', executor_type: 'openai', auth_type: 'api_key', service_tier: '', reasoning_effort: '',
  requests, failed_requests: 0, input_tokens: requests, output_tokens: 0, reasoning_tokens: 0, cache_read_tokens: 0,
  cache_creation_tokens: 0, total_tokens: requests, average_ttft_ns: 200000, average_latency_ns: 1000000,
  api_key_ref: '', api_key: '', api_key_status: 'available', price_source: 'unpriced',
});
const requestRow = (sequence, model, alias, response_model) => ({
  sequence, time: `2026-08-23T11:59:${String(59 - sequence).padStart(2, '0')}.000Z`, model, alias, response_model, provider: 'openai',
  source: 'cli', result: 'success', input_tokens: 10, output_tokens: 20, reasoning_tokens: 0, cache_read_tokens: 0,
  cache_creation_tokens: 0, total_tokens: 30, latency_ns: 1000000, ttft_ns: 200000, generation_ns: 800000, tps: 25, cache_hit: false,
});
const fixtures = defaultFixtures({ model });
fixtures.preferences = { dimension_page_size: 2 };
fixtures.statsInitial = {
  generated_at: '2026-08-23T12:00:00.000Z', last_used: '2026-08-23T11:59:00.000Z',
  models: [{ model, provider: 'openai', requests: 18, input_tokens: 18, output_tokens: 0, total_tokens: 18 }],
  all_models: [model], sources: [], api_keys: [], bucket_seconds: 86400,
};
fixtures.statsGroups = {
  items: [groupRow('c-model', 'provider-b', 5), groupRow('a-model', 'provider-b', 7), groupRow('b-model', 'provider-a', 2), groupRow('d-model', 'provider-c', 1), groupRow('e-model', 'provider-a', 3)],
  total: 5,
};
fixtures.requests = {
  generated_at: '2026-08-23T12:00:00.000Z', range: '24h', total: 5, offset: 0, limit: 100,
  items: [
    requestRow(1, 'c-model', 'zeta', 'm-9'),
    requestRow(2, 'a-model', 'alpha', 'm-10'),
    requestRow(3, '', '', ''),
    requestRow(4, 'b-model', 'Beta', 'm-2'),
    requestRow(5, 'a-model', 'alpha', 'm-2'),
  ],
};

const host = startDashboardServer({ dashboardHTML, pluginId: 'sorting-browser-test', fixtures });
const managementBase = host.managementBase;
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
const queryText = (params) => [...params].map(([key, value]) => `${key}=${value}`).join('&');

// Opens the dashboard, stops the poll timer, and returns what the page requested from the groups endpoint.
const openPage = async (context) => {
  const page = await context.newPage();
  const errors = [];
  const groupQueries = [];
  page.on('pageerror', (error) => errors.push(String(error)));
  page.on('request', (request) => {
    const url = new URL(request.url());
    if (url.pathname === `${managementBase}/stats/groups`) groupQueries.push(url.searchParams);
  });
  await page.goto(await host.ready, { waitUntil: 'domcontentloaded' });
  await page.waitForFunction(() => document.querySelectorAll('#requestRows tr').length === 5 && document.querySelectorAll('#groups tr').length === 5
    && document.getElementById('refreshButton').disabled === false, undefined, { timeout: 10000 });
  await page.waitForLoadState('networkidle');
  await page.evaluate(() => window.__sortingTest.stop());
  return { page, errors, groupQueries };
};
const columnTexts = (page, table, key) => page.locator(`#${table} tr td[data-column="${key}"]`).evaluateAll((cells) => cells.map((cell) => cell.textContent.trim()));
const ariaSort = (page, headers, key) => page.locator(`#${headers} th[data-column="${key}"]`).evaluate((cell) => cell.getAttribute('aria-sort'));
const aliasOrder = ['—', 'alpha', 'alpha', 'Beta', 'zeta'];
const upstreamOrder = ['—', 'm-2', 'm-2', 'm-9', 'm-10'];

try {
  const context = await browser.newContext({ locale: 'en-US', timezoneId: 'UTC' });
  await context.addInitScript((key) => { sessionStorage.setItem('tokens-statistic-key', key); }, 'sorting-browser-key');

  // ── Request table: alias and upstream model sort, both directions, with empty and equal values.
  const { page, errors, groupQueries } = await openPage(context);
  for (const [key, ascending] of [['alias', aliasOrder], ['response_model', upstreamOrder]]) {
    const descending = ascending.slice().reverse();
    await page.locator(`#requestHeaders [data-request-sort="${key}"]`).click();
    check(`requests: ${key} sorts ascending`, JSON.stringify(await columnTexts(page, 'requestRows', key)) === JSON.stringify(ascending)
      && await ariaSort(page, 'requestHeaders', key) === 'ascending', JSON.stringify(await columnTexts(page, 'requestRows', key)));
    await page.locator(`#requestHeaders [data-request-sort="${key}"]`).click();
    check(`requests: ${key} sorts descending`, JSON.stringify(await columnTexts(page, 'requestRows', key)) === JSON.stringify(descending)
      && await ariaSort(page, 'requestHeaders', key) === 'descending', JSON.stringify(await columnTexts(page, 'requestRows', key)));
  }

  // ── Model table (sorted by the server): hiding the sorted column moves the sort to the first visible
  //    sortable column and starts again on page 1.
  await page.locator('#dimensionHeaders [data-dimension-sort="provider"]').click();
  await until(() => groupQueries.length >= 2, 'sorting by provider did not reach the server');
  check('models: sorting by provider reaches the server', queryText(groupQueries.at(-1)).includes('sort=provider&direction=asc') && await ariaSort(page, 'dimensionHeaders', 'provider') === 'ascending', queryText(groupQueries.at(-1)));
  await page.locator('#dimensionNext').click();
  await until(() => groupQueries.at(-1)?.get('offset') === '2', 'page 2 of the model table was not requested');
  await page.waitForFunction(() => !document.getElementById('dimensionPrev').disabled, undefined, { timeout: 5000 });
  check('models: page 2 requested', await page.locator('#dimensionPrev').isEnabled());
  await page.locator('#dimensionColumnsButton').click();
  await page.locator('#dimensionColumnsMenu').waitFor({ state: 'visible' });
  await page.locator('#dimensionColumnsMenu').getByLabel('Provider').uncheck();
  await until(() => groupQueries.at(-1)?.get('sort') === 'model', 'hiding the sorted column did not re-sort by the first visible column');
  const afterHide = groupQueries.at(-1);
  await page.waitForFunction(() => document.querySelector('#dimensionHeaders th[data-column="model"]')?.getAttribute('aria-sort') === 'ascending', undefined, { timeout: 5000 });
  check('models: hiding the sorted column sorts by the first visible one', afterHide.get('sort') === 'model' && afterHide.get('direction') === 'asc' && await ariaSort(page, 'dimensionHeaders', 'model') === 'ascending', queryText(afterHide));
  check('models: a changed grouping starts again on page 1', afterHide.get('offset') === '0' && !(await page.locator('#dimensionPrev').isEnabled()), queryText(afterHide));
  check('models: the hidden grouping field leaves group_by', !afterHide.get('group_by').split(',').includes('provider') && await page.locator('#groups td[data-column="provider"]').count() === 0, afterHide.get('group_by'));

  // ── The same for a measure column that carries the sort.
  await page.locator('#dimensionColumnsMenu').getByLabel('Provider').check();
  await until(() => groupQueries.at(-1)?.get('group_by')?.split(',').includes('provider'), 'showing provider did not restore the grouping');
  await page.locator('#dimensionColumnsButton').click();
  await page.locator('#dimensionHeaders [data-dimension-sort="failed_requests"]').click();
  await until(() => groupQueries.at(-1)?.get('sort') === 'failed_requests', 'sorting by failed requests did not reach the server');
  await page.locator('#dimensionColumnsButton').click();
  await page.locator('#dimensionColumnsMenu').waitFor({ state: 'visible' });
  await page.locator('#dimensionColumnsMenu').getByLabel('Failed').uncheck();
  await until(() => groupQueries.at(-1)?.get('sort') === 'model' && groupQueries.at(-1)?.get('offset') === '0', 'hiding the sorted measure column did not re-sort');
  await page.waitForFunction(() => document.querySelector('#dimensionHeaders th[data-column="model"]')?.getAttribute('aria-sort') === 'ascending', undefined, { timeout: 5000 });
  check('models: hiding a sorted measure column re-sorts by the first visible one', await ariaSort(page, 'dimensionHeaders', 'model') === 'ascending'
    && await page.locator('#dimensionHeaders th[data-column="failed_requests"]').count() === 0, queryText(groupQueries.at(-1)));
  await page.locator('#dimensionColumnsShowAll').click();
  await until(() => groupQueries.at(-1)?.get('group_by')?.split(',').includes('provider'), 'show all did not restore the columns');
  check('models: show all keeps a visible sort column', await ariaSort(page, 'dimensionHeaders', 'model') === 'ascending');
  check('sorting: no page errors', errors.length === 0, errors.join(' | '));
  await context.close();

  // ── Preferences that hide the fixed model column or the sorted one are corrected when they are applied.
  host.updateFixtures({ preferences: { hidden_dimension_columns: ['model', 'total_tokens', 'not-a-column'], hidden_request_columns: ['time', 'not-a-column'] } });
  const badContext = await browser.newContext({ locale: 'en-US', timezoneId: 'UTC' });
  await badContext.addInitScript((key) => { sessionStorage.setItem('tokens-statistic-key', key); }, 'sorting-browser-key');
  const bad = await openPage(badContext);
  check('preferences: the fixed model column stays visible', await bad.page.locator('#dimensionHeaders th[data-column="model"]').count() === 1 && await bad.page.locator('#groups td[data-column="model"]').count() === 5);
  check('preferences: other hidden columns stay hidden', await bad.page.locator('#dimensionHeaders th[data-column="total_tokens"]').count() === 0);
  check('preferences: the model table is not sorted by a hidden column', bad.groupQueries[0]?.get('sort') === 'model' && bad.groupQueries[0]?.get('direction') === 'asc'
    && await ariaSort(bad.page, 'dimensionHeaders', 'model') === 'ascending', queryText(bad.groupQueries[0]));
  const firstRequestRow = await bad.page.locator('#requestRows tr').first().evaluate((row) => row.querySelector('td[data-column="alias"]').textContent.trim());
  check('preferences: the request table is not sorted by a hidden column', await bad.page.locator('#requestHeaders th[data-column="time"]').count() === 0
    && await ariaSort(bad.page, 'requestHeaders', 'model') === 'ascending' && firstRequestRow === 'alpha', `${firstRequestRow} / ${await ariaSort(bad.page, 'requestHeaders', 'model')}`);
  check('preferences: no page errors', bad.errors.length === 0, bad.errors.join(' | '));
  await badContext.close();
} finally {
  await browser.close();
  host.close();
}

const failed = results.filter((item) => !item.ok);
console.log(`sorting checks: ${results.length - failed.length}/${results.length} passed`);
if (failed.length) {
  throw new Error(`sorting browser regression failed: ${failed.map((item) => item.name).join('; ')}`);
}
