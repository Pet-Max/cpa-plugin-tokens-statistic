import { chromium } from 'playwright-core';
import { readDashboardFile, startDashboardServer, authenticate, defaultFixtures, loadLocaleCatalogs, installExportCapture, waitForExports, readCapturedExports } from './helpers.mjs';

const [htmlPath, chromePath, localesDir] = process.argv.slice(2);
if (!htmlPath || !chromePath || !localesDir) {
  throw new Error('usage: node test/dashboard_language.mjs <dashboard-html-path> <google-chrome-path> <locales-dir>');
}

const dashboardHTML = await readDashboardFile(htmlPath);
const GOOD_KEY = 'language-browser-key';

// Expected UI strings come straight from the shipped locale catalogs, so the
// assertions track the real translations instead of duplicated literals.
const localeSpecs = [
  { contextLocale: 'en-US', code: 'en', file: 'en.json' },
  { contextLocale: 'zh-CN', code: 'zh-CN', file: 'zh-CN.json' },
  { contextLocale: 'zh-TW', code: 'zh-TW', file: 'zh-TW.json' },
  { contextLocale: 'ru-RU', code: 'ru', file: 'ru.json' },
  { contextLocale: 'vi-VN', code: 'vi', file: 'vi.json' },
  { contextLocale: 'ko-KR', code: 'ko', file: 'ko.json' },
  { contextLocale: 'tr-TR', code: 'tr', file: 'tr.json' },
];
const catalogs = await loadLocaleCatalogs(localesDir, localeSpecs);

const host = startDashboardServer({
  dashboardHTML,
  pluginId: 'language-browser-test',
  fixtures: defaultFixtures({ model: 'language-browser-model' }),
});
const dashboardURL = await host.ready;
const browser = await chromium.launch({ executablePath: chromePath, headless: true });

// Expected localized aria labels for the tier-pricing rows (mirrors
// tierFieldAriaLabel in dashboard.html for an unnamed model).
const tierAria = (catalog, fieldKey) => catalog['pricing.tierFieldAria'].replace('{field}', catalog[fieldKey]);
const tierFieldKeys = ['pricing.tierColThreshold', 'pricing.tierColInput', 'pricing.tierColOutput', 'pricing.tierColCacheRead', 'pricing.tierColCacheWrite'];

// CSV exports carry a UTF-8 BOM before the header row, and every cell is
// quote-wrapped by csvCell(); unwrap the header cells before comparing.
const firstCsvLine = (text) => text.replace(/^\uFEFF/, '').split(/\r\n|\n/)[0];
const parseCsvHeader = (line) => line.replace(/^"|"$/g, '').split('","').join(',');

try {
  for (const spec of localeSpecs) {
    const catalog = catalogs[spec.code];
    const context = await browser.newContext({ locale: spec.contextLocale, timezoneId: 'UTC', viewport: { width: 1280, height: 900 } });
    installExportCapture(context);
    const page = await context.newPage();
    const pageErrors = [];
    page.on('pageerror', (error) => pageErrors.push(String(error)));

    await page.clock.install({ time: new Date('2026-08-23T12:00:00.000Z') });
    await page.goto(dashboardURL, { waitUntil: 'domcontentloaded' });

    // Pre-auth: the locale picked from the emulated browser languages must
    // translate the auth card (including the new aria hooks), and
    // document.lang must name the locale.
    const preAuth = await page.evaluate(() => ({
      lang: document.documentElement.lang,
      cardAria: document.querySelector('#authView .auth-card')?.getAttribute('aria-label'),
      keyInputAria: document.getElementById('authKeyInput')?.getAttribute('aria-label'),
      keyToggleAria: document.getElementById('authKeyToggle')?.getAttribute('aria-label'),
      verify: document.getElementById('authSubmit').textContent,
      heading: document.querySelector('#authView h2').textContent,
    }));
    if (preAuth.lang !== spec.code) {
      throw new Error(`[${spec.code}] document.lang = ${preAuth.lang}, want ${spec.code}`);
    }
    if (preAuth.cardAria !== catalog['gate.authAria']) {
      throw new Error(`[${spec.code}] auth card aria-label = ${JSON.stringify(preAuth.cardAria)}, want ${JSON.stringify(catalog['gate.authAria'])}`);
    }
    if (preAuth.keyInputAria !== catalog['gate.placeholder']) {
      throw new Error(`[${spec.code}] auth key input aria-label = ${JSON.stringify(preAuth.keyInputAria)}, want ${JSON.stringify(catalog['gate.placeholder'])}`);
    }
    if (preAuth.keyToggleAria !== catalog['gate.showKey']) {
      throw new Error(`[${spec.code}] auth key toggle aria-label = ${JSON.stringify(preAuth.keyToggleAria)}, want ${JSON.stringify(catalog['gate.showKey'])}`);
    }
    if (preAuth.verify !== catalog['gate.verify']) {
      throw new Error(`[${spec.code}] auth submit = ${JSON.stringify(preAuth.verify)}, want ${JSON.stringify(catalog['gate.verify'])}`);
    }
    if (preAuth.heading !== catalog['gate.heading']) {
      throw new Error(`[${spec.code}] auth heading = ${JSON.stringify(preAuth.heading)}, want ${JSON.stringify(catalog['gate.heading'])}`);
    }

    // Toggling visibility must flip the aria label between the show/hide keys
    // (and a re-translation must restore it according to the current state).
    await page.click('#authKeyToggle');
    const revealed = await page.evaluate(() => ({
      type: document.getElementById('authKeyInput').type,
      aria: document.getElementById('authKeyToggle').getAttribute('aria-label'),
    }));
    if (revealed.type !== 'text' || revealed.aria !== catalog['gate.hideKey']) {
      throw new Error(`[${spec.code}] revealed key toggle = ${JSON.stringify(revealed)}, want type text + aria ${JSON.stringify(catalog['gate.hideKey'])}`);
    }
    await page.click('#authKeyToggle');
    const concealed = await page.evaluate(() => ({
      type: document.getElementById('authKeyInput').type,
      aria: document.getElementById('authKeyToggle').getAttribute('aria-label'),
    }));
    if (concealed.type !== 'password' || concealed.aria !== catalog['gate.showKey']) {
      throw new Error(`[${spec.code}] concealed key toggle = ${JSON.stringify(concealed)}, want type password + aria ${JSON.stringify(catalog['gate.showKey'])}`);
    }

    await authenticate(page, { managementBase: host.managementBase, key: GOOD_KEY });

    // Post-auth: static controls, cards, and dimension table headers must
    // stay aligned with the active locale after initial render.
    await page.waitForFunction(() => {
      const button = document.getElementById('pricingButton');
      return button && button.querySelector('.button-label') && button.querySelector('.button-label').textContent.trim() !== '';
    });
    const postAuth = await page.evaluate(() => {
      const headers = Array.from(document.querySelectorAll('#dimensionHeaders th')).map((node) => node.textContent);
      return {
        title: document.querySelector('#appView h1').textContent,
        pricing: document.querySelector('#pricingButton .button-label').textContent,
        apiKeyAll: document.getElementById('apiKeyFilterValue').textContent,
        totalCalls: document.querySelector('[data-i18n="card.totalCalls"]').textContent,
        headers,
        overflowWide: document.documentElement.scrollWidth > window.innerWidth,
      };
    });
    if (postAuth.title !== catalog['app.title']) {
      throw new Error(`[${spec.code}] app title = ${JSON.stringify(postAuth.title)}, want ${JSON.stringify(catalog['app.title'])}`);
    }
    if (postAuth.pricing !== catalog['button.pricing']) {
      throw new Error(`[${spec.code}] pricing label = ${JSON.stringify(postAuth.pricing)}, want ${JSON.stringify(catalog['button.pricing'])}`);
    }
    if (postAuth.apiKeyAll !== catalog['apiKey.all']) {
      throw new Error(`[${spec.code}] api key filter = ${JSON.stringify(postAuth.apiKeyAll)}, want ${JSON.stringify(catalog['apiKey.all'])}`);
    }
    if (postAuth.totalCalls !== catalog['card.totalCalls']) {
      throw new Error(`[${spec.code}] total calls label = ${JSON.stringify(postAuth.totalCalls)}, want ${JSON.stringify(catalog['card.totalCalls'])}`);
    }
    const wantModelHeader = catalog['table.model'];
    if (!postAuth.headers.includes(wantModelHeader)) {
      throw new Error(`[${spec.code}] dimension headers ${JSON.stringify(postAuth.headers)} must include ${JSON.stringify(wantModelHeader)}`);
    }
    if (postAuth.overflowWide) {
      throw new Error(`[${spec.code}] horizontal overflow at 1280px: scrollWidth > innerWidth`);
    }

    // Key dialogs: the API-key input and both management-key inputs must carry
    // localized placeholders and aria labels after translateStatic().
    const dialogStrings = await page.evaluate(() => ({
      cliModelsPlaceholder: document.getElementById('cliModelsKeyInput')?.placeholder,
      cliModelsAria: document.getElementById('cliModelsKeyInput')?.getAttribute('aria-label'),
      resetPlaceholder: document.getElementById('resetKeyInput')?.placeholder,
      backupPlaceholder: document.getElementById('backupKeyInput')?.placeholder,
    }));
    if (dialogStrings.cliModelsPlaceholder !== catalog['pricing.apiKeyPlaceholder']) {
      throw new Error(`[${spec.code}] cli models key placeholder = ${JSON.stringify(dialogStrings.cliModelsPlaceholder)}, want ${JSON.stringify(catalog['pricing.apiKeyPlaceholder'])}`);
    }
    if (dialogStrings.cliModelsAria !== catalog['pricing.apiKeyPlaceholder']) {
      throw new Error(`[${spec.code}] cli models key aria-label = ${JSON.stringify(dialogStrings.cliModelsAria)}, want ${JSON.stringify(catalog['pricing.apiKeyPlaceholder'])}`);
    }
    if (dialogStrings.resetPlaceholder !== catalog['gate.placeholder']) {
      throw new Error(`[${spec.code}] reset key placeholder = ${JSON.stringify(dialogStrings.resetPlaceholder)}, want ${JSON.stringify(catalog['gate.placeholder'])}`);
    }
    if (dialogStrings.backupPlaceholder !== catalog['gate.placeholder']) {
      throw new Error(`[${spec.code}] backup key placeholder = ${JSON.stringify(dialogStrings.backupPlaceholder)}, want ${JSON.stringify(catalog['gate.placeholder'])}`);
    }

    // Tier pricing rows must use localized aria labels instead of the old
    // "… Context Tier threshold" hardcode (allowed only for en's new wording).
    await page.click('#pricingButton');
    await page.waitForFunction(() => document.getElementById('pricingDialog')?.open);
    await page.click('#addPriceEntry');
    await page.waitForFunction(() => document.getElementById('priceEditDialog')?.open);
    await page.check('#priceEditTiersEnabled');
    await page.click('#priceEditAddTier');
    await page.waitForFunction(() => document.querySelectorAll('#priceEditTierRows input').length >= 5);
    const tierLabels = await page.evaluate(() => Array.from(document.querySelectorAll('#priceEditTierRows input')).map((input) => input.getAttribute('aria-label')));
    const wantTierLabels = tierFieldKeys.map((key) => tierAria(catalog, key));
    for (let index = 0; index < tierFieldKeys.length; index++) {
      if (tierLabels[index] !== wantTierLabels[index]) {
        throw new Error(`[${spec.code}] tier input aria-label ${index} = ${JSON.stringify(tierLabels[index])}, want ${JSON.stringify(wantTierLabels[index])}`);
      }
    }
    if (spec.code !== 'en' && tierLabels.some((label) => label.includes('Context Tier'))) {
      throw new Error(`[${spec.code}] tier aria labels still contain the English hardcode: ${JSON.stringify(tierLabels)}`);
    }
    await page.click('#priceEditCancel');
    await page.click('#cancelPricing');

    // CSV exports must open with the exact localized 26-column header rows.
    await page.click('#exportButton');
    await page.click('#exportCSV');
    await waitForExports(page, 2);
    const exports = await readCapturedExports(page);
    const requestCsv = exports.find((item) => /^request-details-.*\.csv$/.test(item.name || ''));
    const modelCsv = exports.find((item) => /^model-details-.*\.csv$/.test(item.name || ''));
    if (!requestCsv || !modelCsv) {
      throw new Error(`[${spec.code}] expected request-details-*.csv and model-details-*.csv, got ${JSON.stringify(exports.map((item) => item.name))}`);
    }
    const wantRequestHeader = catalog['export.csvHeaders'];
    const wantModelCsvHeader = catalog['export.modelCsvHeaders'];
    const gotRequestHeader = parseCsvHeader(firstCsvLine(requestCsv.text));
    const gotModelHeader = parseCsvHeader(firstCsvLine(modelCsv.text));
    if (gotRequestHeader !== wantRequestHeader) {
      throw new Error(`[${spec.code}] request CSV header = ${JSON.stringify(gotRequestHeader)}, want ${JSON.stringify(wantRequestHeader)}`);
    }
    if (gotModelHeader !== wantModelCsvHeader) {
      throw new Error(`[${spec.code}] model CSV header = ${JSON.stringify(gotModelHeader)}, want ${JSON.stringify(wantModelCsvHeader)}`);
    }

    // Mobile viewport must not overflow horizontally either.
    await page.setViewportSize({ width: 390, height: 844 });
    await page.waitForTimeout(300);
    const overflowNarrow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
    if (overflowNarrow) {
      throw new Error(`[${spec.code}] horizontal overflow at 390px: scrollWidth > innerWidth`);
    }

    if (pageErrors.length) {
      throw new Error(`[${spec.code}] page errors: ${pageErrors.join(' | ')}`);
    }

    await context.close();
  }
} finally {
  await browser.close();
  host.close();
}
