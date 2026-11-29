import { chromium } from 'playwright-core';
import { readDashboardFile, startDashboardServer, authenticate, defaultFixtures, loadLocaleCatalogs } from './helpers.mjs';

const [htmlPath, chromePath, localesDir] = process.argv.slice(2);
if (!htmlPath || !chromePath || !localesDir) {
  throw new Error('usage: node test/dashboard_embedded.mjs <dashboard-html-path> <google-chrome-path> <locales-dir>');
}

const dashboardHTML = await readDashboardFile(htmlPath);
const GOOD_KEY = 'embedded-browser-key';
const PARENT_BACKGROUND = '#abcdef';

const catalogs = await loadLocaleCatalogs(localesDir, [
  { code: 'zh-TW', file: 'zh-TW.json' },
  { code: 'zh-CN', file: 'zh-CN.json' },
  { code: 'vi', file: 'vi.json' },
  { code: 'ko', file: 'ko.json' },
  { code: 'tr', file: 'tr.json' },
  { code: 'ru', file: 'ru.json' },
  { code: 'en', file: 'en.json' },
]);

// Dynamic follow order: the parent page cycles through every supported locale
// after login, and the embedded dashboard must re-localise filters, tables,
// buttons and the status line in real time (never falling back to the loading
// placeholder).
const switchOrder = ['zh-CN', 'vi', 'ko', 'tr', 'ru', 'en'];

const host = startDashboardServer({
  dashboardHTML,
  pluginId: 'embedded-browser-test',
  fixtures: defaultFixtures({ model: 'embedded-browser-model' }),
  rawHandler: (request, response, url) => {
    // Embedded host parent page: same origin, locale and theme set on
    // the root element, with the dashboard mounted in an iframe.
    if (url.pathname === '/parent') {
      const embed = url.searchParams.get('embed') ?? '';
      response.writeHead(200, { 'content-type': 'text/html; charset=utf-8' });
      response.end(`<!doctype html>
<html lang="zh-TW" data-theme="white">
<head><meta charset="utf-8"><style>:root{--bg-secondary:${PARENT_BACKGROUND}}</style></head>
<body><iframe id="dash" src="${embed}" style="width:1200px;height:800px;border:0"></iframe></body>
</html>`);
      return true;
    }
    return false;
  },
});
const dashboardURL = await host.ready;
const origin = new URL(dashboardURL).origin;
const parentURL = `${origin}/parent?embed=${encodeURIComponent(dashboardURL)}`;
const browser = await chromium.launch({ executablePath: chromePath, headless: true });

try {
  // The emulated navigator locale is en-US on purpose: without the parent
  // integration the page would resolve to 'en'; the parent page must win.
  const context = await browser.newContext({ locale: 'en-US', timezoneId: 'UTC' });
  const page = await context.newPage();
  const pageErrors = [];
  page.on('pageerror', (error) => pageErrors.push(String(error.stack || error).slice(0, 500)));
    page.on('console', (msg) => { if (msg.type() === 'error') pageErrors.push('console@' + (msg.location()?.url || '') + ':' + (msg.location()?.lineNumber ?? 0) + ' ' + msg.text().slice(0, 300)); });

  await page.clock.install({ time: new Date('2026-08-23T12:00:00.000Z') });
  await page.goto(parentURL, { waitUntil: 'domcontentloaded' });

  const dashFrame = () => page.frames().find((frame) => frame !== page.mainFrame());
  const frameEl = page.frameLocator('#dash');
  if (!dashFrame()) {
    throw new Error('dashboard iframe did not mount inside the parent page');
  }

  // Initial sync: the parent's lang/theme/background must override the
  // emulated navigator locale and the built-in dark theme.
  await frameEl.locator('#authView').waitFor({ state: 'visible' });
  const initial = await dashFrame().evaluate(() => ({
    lang: document.documentElement.lang,
    theme: document.documentElement.getAttribute('data-theme'),
    background: document.documentElement.style.backgroundColor,
    verify: document.getElementById('authSubmit').textContent,
  }));
  if (initial.lang !== 'zh-TW') {
    throw new Error(`iframe lang = ${initial.lang}, want the parent's zh-TW`);
  }
  if (initial.theme !== 'white') {
    throw new Error(`iframe theme = ${initial.theme}, want the parent's white`);
  }
  if (initial.background !== 'rgb(171, 205, 239)') {
    throw new Error(`iframe background = ${initial.background}, want the parent's --bg-secondary (rgb(171, 205, 239))`);
  }
  if (initial.verify !== catalogs['zh-TW']['gate.verify']) {
    throw new Error(`iframe auth submit = ${JSON.stringify(initial.verify)}, want the zh-TW translation`);
  }

  // Pre-auth (!currentData): switching the parent locale must also refresh
  // source/model header filters and request-table headers, then restore zh-TW.
  await page.evaluate(() => { document.documentElement.lang = 'tr'; });
  await dashFrame().waitForFunction(() => document.documentElement.lang === 'tr', undefined, { timeout: 5000 });
  await dashFrame().waitForFunction(
    (want) => document.querySelector('#sourceFilter option[value=""]')?.textContent === want,
    catalogs['tr']['sourceFilter.all'], { timeout: 5000 },
  );
  const preAuthSwitch = await dashFrame().evaluate(() => ({
    heading: document.querySelector('#authView h2')?.textContent,
    verify: document.getElementById('authSubmit')?.textContent,
    sourceAll: document.querySelector('#sourceFilter option[value=""]')?.textContent,
    sourceLabel: document.getElementById('sourceFilter')?.closest('.enhanced-select')?.querySelector('.enhanced-select-value')?.textContent,
    modelAll: document.querySelector('#modelFilter option[value=""]')?.textContent,
    modelLabel: document.getElementById('modelFilter')?.closest('.enhanced-select')?.querySelector('.enhanced-select-value')?.textContent,
    reqHeaders: Array.from(document.querySelectorAll('#requestHeaders th')).map((node) => node.textContent),
  }));
  // The auth card's own copy must follow the switch too — the gate is the only
  // visible page while unauthenticated.
  if (preAuthSwitch.heading !== catalogs['tr']['gate.heading'] || preAuthSwitch.verify !== catalogs['tr']['gate.verify']) {
    throw new Error(`pre-auth auth card did not follow tr switch: ${JSON.stringify({ heading: preAuthSwitch.heading, verify: preAuthSwitch.verify })}`);
  }
  if (preAuthSwitch.sourceAll !== catalogs['tr']['sourceFilter.all'] || preAuthSwitch.sourceLabel !== catalogs['tr']['sourceFilter.all']) {
    throw new Error(`pre-auth source filter did not follow tr switch: ${JSON.stringify(preAuthSwitch)}`);
  }
  if (preAuthSwitch.modelAll !== catalogs['tr']['modelFilter.all'] || preAuthSwitch.modelLabel !== catalogs['tr']['modelFilter.all']) {
    throw new Error(`pre-auth model filter did not follow tr switch: ${JSON.stringify(preAuthSwitch)}`);
  }
  if (!preAuthSwitch.reqHeaders.includes(catalogs['tr']['table.model'])) {
    throw new Error(`pre-auth request headers did not follow tr switch: ${JSON.stringify(preAuthSwitch.reqHeaders)}`);
  }
  await page.evaluate(() => { document.documentElement.lang = 'zh-TW'; });
  await dashFrame().waitForFunction(() => document.documentElement.lang === 'zh-TW', undefined, { timeout: 5000 });
  await dashFrame().waitForFunction(
    (want) => document.querySelector('#sourceFilter option[value=""]')?.textContent === want,
    catalogs['zh-TW']['sourceFilter.all'], { timeout: 5000 },
  );
  const preAuthRestore = await dashFrame().evaluate(() => ({
    heading: document.querySelector('#authView h2')?.textContent,
    verify: document.getElementById('authSubmit')?.textContent,
  }));
  if (preAuthRestore.heading !== catalogs['zh-TW']['gate.heading'] || preAuthRestore.verify !== catalogs['zh-TW']['gate.verify']) {
    throw new Error(`auth card did not restore zh-TW after pre-auth switch: ${JSON.stringify(preAuthRestore)}`);
  }

  // Authenticate inside the iframe.
  await authenticate(page, { managementBase: host.managementBase, key: GOOD_KEY, frame: dashFrame() });

  // Dynamic follow: mutating the parent's locale and theme at runtime must be
  // picked up by the dashboard's MutationObserver.
  await page.evaluate(() => {
    document.documentElement.lang = 'zh-CN';
    document.documentElement.setAttribute('data-theme', 'dark');
  });
  await dashFrame().waitForFunction(
    () => document.documentElement.lang === 'zh-CN' && document.documentElement.getAttribute('data-theme') === 'dark',
    undefined, { timeout: 5000 },
  );
  await frameEl.locator('#pricingButton').waitFor({ state: 'visible' });
  const after = await frameEl.locator('#appView').evaluate((app) => ({
    title: app.querySelector('h1').textContent,
    pricing: app.querySelector('#pricingButton .button-label').textContent,
    theme: document.documentElement.getAttribute('data-theme'),
    lang: document.documentElement.lang,
  }));
  if (after.lang !== 'zh-CN' || after.theme !== 'dark') {
    throw new Error(`iframe did not follow the parent mutation: ${JSON.stringify(after)}`);
  }
  if (after.title !== catalogs['zh-CN']['app.title']) {
    throw new Error(`iframe title = ${JSON.stringify(after.title)}, want the zh-CN translation`);
  }
  if (after.pricing !== catalogs['zh-CN']['button.pricing']) {
    throw new Error(`iframe pricing label = ${JSON.stringify(after.pricing)}, want the zh-CN translation`);
  }

  // Full locale cycle: API-key filter, dimension table, currency button and
  // the live status line must follow every parent switch and stay rendered.
  const escapeRegExp = (value) => value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const assertLocale = async (code) => {
    const catalog = catalogs[code];
    await page.evaluate((next) => { document.documentElement.lang = next; }, code);
    await dashFrame().waitForFunction((next) => document.documentElement.lang === next, code, { timeout: 5000 });
    await dashFrame().waitForFunction(
      (want) => document.getElementById('apiKeyFilterValue')?.textContent === want,
      catalog['apiKey.all'], { timeout: 5000 },
    );
    const snapshot = await dashFrame().evaluate(() => ({
      filterValue: document.getElementById('apiKeyFilterValue')?.textContent,
      filterTitle: document.getElementById('apiKeyFilterButton')?.getAttribute('title'),
      headers: Array.from(document.querySelectorAll('#dimensionHeaders th')).map((node) => node.textContent),
      groupCount: document.getElementById('groupCount')?.textContent,
      tableSubtitle: document.getElementById('tableSubtitle')?.textContent,
      costTitle: document.getElementById('costCurrencyButton')?.getAttribute('title'),
      costAria: document.getElementById('costCurrencyButton')?.getAttribute('aria-label'),
      status: document.getElementById('status')?.textContent,
    }));
    if (snapshot.filterTitle !== catalog['apiKey.filterHint']) {
      throw new Error(`[${code}] api key filter title = ${JSON.stringify(snapshot.filterTitle)}, want ${JSON.stringify(catalog['apiKey.filterHint'])}`);
    }
    if (!snapshot.headers.includes(catalog['table.model'])) {
      throw new Error(`[${code}] dimension headers ${JSON.stringify(snapshot.headers)} must include ${JSON.stringify(catalog['table.model'])}`);
    }
    const wantGroupCount = catalog['model.groups'].replace('{count}', '1');
    if (snapshot.groupCount !== wantGroupCount) {
      throw new Error(`[${code}] group count = ${JSON.stringify(snapshot.groupCount)}, want ${JSON.stringify(wantGroupCount)}`);
    }
    // After groups load, the subtitle renders the pivot status: match the
    // localized template with the split dimension list wildcarded and the
    // fixture's row/request counts pinned (1 row · 2 requests).
    const [pivotPrefix, pivotRest] = catalog['table.dimensions.pivotStatus'].split('{dims}');
    const pivotPattern = '^' + escapeRegExp(pivotPrefix) + '[\\s\\S]*' + escapeRegExp(pivotRest.replace('{rows}', '1').replace('{requests}', '2')) + '$';
    if (!new RegExp(pivotPattern).test(snapshot.tableSubtitle || '')) {
      throw new Error(`[${code}] table subtitle = ${JSON.stringify(snapshot.tableSubtitle)}, want the localized pivot status matching /${pivotPattern}/`);
    }
    const wantCostTitle = catalog['currency.switch'].replace('{value}', '￥');
    if (snapshot.costTitle !== wantCostTitle) {
      throw new Error(`[${code}] cost currency title = ${JSON.stringify(snapshot.costTitle)}, want ${JSON.stringify(wantCostTitle)}`);
    }
    const wantCostAria = catalog['currency.aria'].replace('{value}', 'USD');
    if (snapshot.costAria !== wantCostAria) {
      throw new Error(`[${code}] cost currency aria-label = ${JSON.stringify(snapshot.costAria)}, want ${JSON.stringify(wantCostAria)}`);
    }
    const statusPrefix = catalog['status.range'].split('{range}')[0];
    if (!snapshot.status?.startsWith(statusPrefix)) {
      throw new Error(`[${code}] status line = ${JSON.stringify(snapshot.status)}, want it to keep live stats starting with ${JSON.stringify(statusPrefix)}`);
    }
    if (snapshot.status === catalog['status.loading']) {
      throw new Error(`[${code}] status line regressed to the loading placeholder after a locale switch`);
    }
    console.log(`locale follow ok: ${code}`);
  };
  for (const code of switchOrder) {
    await assertLocale(code);
  }

  if (pageErrors.length) {
    throw new Error(`page errors: ${pageErrors.join(' | ')}`);
  }
} finally {
  await browser.close();
  host.close();
}
