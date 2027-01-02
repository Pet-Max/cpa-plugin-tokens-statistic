import { chromium } from 'playwright-core';
import { readDashboardFile, startDashboardServer, authenticate, defaultFixtures } from './helpers.mjs';

const [htmlPath, chromePath] = process.argv.slice(2);
if (!htmlPath || !chromePath) {
  throw new Error('usage: node test/dashboard_pricing.mjs <dashboard-html-path> <google-chrome-path>');
}

const dashboardHTML = await readDashboardFile(htmlPath);
const managementBase = '/v0/management/plugins/pricing-browser-test';
const GOOD_KEY = 'pricing-browser-key';
const MANUAL_MODEL = 'openai/gpt-test';
const REFERENCE_MODEL = 'anthropic/claude-ref';
// What models.dev holds for the manual model: a restore replaces the stored price with it.
const REFERENCE_PRICE = { input: 2, output: 8, cache_read: 0.5, cache_creation: 2 };

const capturedPut = [];
const capturedSync = [];
let failNextSync = false;
let holdNextGetPricesGate = null;
let holdGetPricesRequested = false;

const host = startDashboardServer({
  dashboardHTML,
  pluginId: 'pricing-browser-test',
  fixtures: {
    ...defaultFixtures({ model: 'pricing-browser-model' }),
    priceBook: {
      prices: {
        [MANUAL_MODEL]: { input: 0.5, output: 1.5, cache_read: 0.25, cache_creation: 1.25, source: 'manual' },
        [REFERENCE_MODEL]: { input: 1, output: 2, cache_read: 0.5, cache_creation: 2, source: 'models.dev', catalog_provider: 'anthropic', catalog_model: 'claude-ref' },
        '未标记模型': {
          input: 1.2,
          output: 2.4,
          context_tiers: [{ threshold: 200000, input: 3, output: 6, cache_read: 0.3, cache_creation: 3 }],
          source: 'manual',
        },
      },
      revision: 3,
      sync_settings: { provider_priority: [], ignored_suffixes: [], mappings: [] },
      last_sync: { completed_at: '2026-08-23T15:20:44.000Z', observed: 3, matched: 3, unmatched: 0, created: 1, updated: 2 },
    },
    exchangeRate: { schema_version: 1, base: 'USD', quote: 'CNY', rate: 7.5, effective_at: '2026-08-23T12:00:00.000Z', fetched_at: '2026-08-23T12:00:00.000Z', source: 'test', stale: false },
    modelsCatalog: { object: 'list', data: [{ id: MANUAL_MODEL }, { id: REFERENCE_MODEL }, { id: 'pricing-browser-model' }] },
    referencePrices: { [MANUAL_MODEL]: REFERENCE_PRICE },
  },
  capture: { putPrices: capturedPut, postSync: capturedSync, postPreferences: [] },
  rawHandler: (request, response, url) => {
    if (url.pathname === `${managementBase}/prices/sync` && request.method === 'POST' && failNextSync) {
      failNextSync = false;
      response.writeHead(500, { 'content-type': 'application/json' });
      response.end(JSON.stringify({ error: 'sync failed' }));
      return true;
    }
    if (url.pathname === `${managementBase}/prices` && request.method === 'GET' && holdNextGetPricesGate) {
      const gate = holdNextGetPricesGate;
      holdNextGetPricesGate = null;
      holdGetPricesRequested = true;
      const latestPut = capturedPut[capturedPut.length - 1];
      gate.promise.then(() => {
        response.writeHead(200, { 'content-type': 'application/json' });
        response.end(JSON.stringify({
          ...host.book(),
          last_sync: null,
        }));
      });
      return true;
    }
    if (url.pathname === `${managementBase}/requests` && url.searchParams.get('limit') === '1') {
      const base = defaultFixtures({ model: 'pricing-browser-model' }).requests;
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify({ ...base, total: 3, items: base.items.slice(0, 1), limit: 1 }));
      return true;
    }
    if (url.pathname === `${managementBase}/stats/groups`) {
      const priced = capturedPut.some((p) => p.op === 'set' && p.model === 'pricing-browser-model');
      const groups = defaultFixtures({ model: 'pricing-browser-model' }).statsGroups;
      const estimatedCost = priced
        ? { requests: 2, priced_requests: 2, unpriced_requests: 0, coverage: 'complete', input_usd: 0.5, output_usd: 0.73, cache_read_usd: 0, cache_creation_usd: 0, total_usd: 1.23 }
        : { requests: 2, priced_requests: 0, unpriced_requests: 2, coverage: 'unpriced', input_usd: 0, output_usd: 0, cache_read_usd: 0, cache_creation_usd: 0, total_usd: 0 };
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify({
        ...groups,
        items: groups.items.map((group) => ({ ...group, estimated_cost: estimatedCost, price_sources: priced ? ['manual'] : [] })),
      }));
      return true;
    }
    if (url.pathname === `${managementBase}/costs`) {
      const priced = capturedPut.some((p) => p.op === 'set' && p.model === 'pricing-browser-model');
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify(priced
        ? {
            summary: { requests: 2, priced_requests: 2, unpriced_requests: 0, total_usd: 1.23 },
            models: [{ model: 'pricing-browser-model', provider: 'openai', requests: 2, priced_requests: 2, unpriced_requests: 0, input_usd: 0.5, output_usd: 0.73, cache_read_usd: 0, cache_creation_usd: 0, total_usd: 1.23 }],
            missing_prices: [],
            price_book_revision: 8,
          }
        : {
            summary: { requests: 2, priced_requests: 0, unpriced_requests: 2 },
            models: [],
            missing_prices: [{ model: 'pricing-browser-model', provider: 'openai', requests: 2 }],
            price_book_revision: 3,
          }));
      return true;
    }
    return false;
  },
});
const dashboardURL = await host.ready;
const browser = await chromium.launch({ executablePath: chromePath, headless: true });

try {
  const context = await browser.newContext({ locale: 'zh-CN', timezoneId: 'UTC' });
  const page = await context.newPage();
  const pageErrors = [];
  page.on('pageerror', (error) => pageErrors.push(String(error)));

  await page.clock.install({ time: new Date('2026-08-23T12:00:00.000Z') });
  await page.goto(dashboardURL, { waitUntil: 'domcontentloaded' });

  await authenticate(page, { managementBase: host.managementBase, key: GOOD_KEY });

  // Main status line must show Range -> Last call (with HH:mm:ss) -> Last refreshed without duplicate price-coverage or price-book fields, and info-tip icons must not use help cursor.
  const mainStatusAndTips = await page.evaluate(() => {
    const statusText = document.getElementById('status')?.textContent || '';
    const cursors = Array.from(document.querySelectorAll('.info-tip')).map((el) => ({ id: el.id, cursor: getComputedStyle(el).cursor }));
    return { statusText, cursors };
  });
  const sText = mainStatusAndTips.statusText;
  const idxRange = sText.indexOf('范围：');
  const idxLastCall = sText.indexOf('最近调用：');
  const idxRefreshed = sText.indexOf('上次刷新：');
  if (idxRange < 0 || idxLastCall <= idxRange || idxRefreshed <= idxLastCall || !/最近调用：\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}/.test(sText) || /价格覆盖|未定价|价格簿/.test(sText)) {
    throw new Error(`main status line format regression: ${JSON.stringify(sText)}`);
  }
  const helpTips = mainStatusAndTips.cursors.filter((item) => item.cursor === 'help');
  if (mainStatusAndTips.cursors.length < 11 || helpTips.length > 0) {
    throw new Error(`info-tip buttons must not use help cursor: ${JSON.stringify(mainStatusAndTips.cursors)}`);
  }

  // Open the pricing dialog straight from the toolbar button.
  await page.locator('#pricingButton').click();
  await page.waitForFunction(() => document.getElementById('pricingDialog') && document.getElementById('pricingDialog').open);
  const pricingOpen = await page.evaluate(() => document.getElementById('pricingDialog').open);
  if (!pricingOpen) {
    throw new Error('pricing dialog must open from the toolbar button');
  }

  // Desktop pricing dialog reserves top safe clearance (>= 80px), keeps dialog#pricingDialog transparent and transform-free while .dialog-body carries the rounded card shell (overflow-x hidden, overflow-y auto without scrollbars at normal height), and rounds the price table box.
  const desktopGeometry = await page.evaluate(() => {
    const dlgEl = document.getElementById('pricingDialog');
    const bodyEl = dlgEl.querySelector('.dialog-body');
    const dlg = dlgEl.getBoundingClientRect();
    const dlgStyle = getComputedStyle(dlgEl);
    const bodyStyle = getComputedStyle(bodyEl);
    const actionsStyle = getComputedStyle(document.querySelector('#pricingDialog .pricing-toolbar-actions'));
    const tableScrollStyle = getComputedStyle(document.querySelector('#pricingDialog .price-table-scroll'));
    const bodyFont = getComputedStyle(document.body).fontFamily;
    const syncTextareaFont = getComputedStyle(document.getElementById('providerPriority')).fontFamily;
    return {
      top: dlg.top,
      dialogBg: dlgStyle.backgroundColor,
      dialogTransform: dlgStyle.transform,
      bodyOverflowX: bodyStyle.overflowX,
      bodyOverflowY: bodyStyle.overflowY,
      bodyScrollH: bodyEl.scrollHeight,
      bodyClientH: bodyEl.clientHeight,
      bodyRadius: bodyStyle.borderRadius,
      marginRight: actionsStyle.marginRight,
      tableRadius: tableScrollStyle.borderRadius,
      bodyFont,
      syncTextareaFont,
      providerPriority: document.getElementById('providerPriority').value,
      ignoredSuffixes: document.getElementById('ignoredSuffixes').value,
    };
  });
  if (desktopGeometry.top < 80) {
    throw new Error(`desktop pricing dialog must reserve top safe offset (>= 80px), got ${JSON.stringify(desktopGeometry)}`);
  }
  if (desktopGeometry.dialogBg !== 'rgba(0, 0, 0, 0)' || desktopGeometry.dialogTransform !== 'none' || desktopGeometry.bodyOverflowX !== 'hidden' || desktopGeometry.bodyOverflowY !== 'auto' || desktopGeometry.bodyScrollH > desktopGeometry.bodyClientH || desktopGeometry.bodyRadius !== '13px') {
    throw new Error(`desktop pricing dialog must keep transparent transform-free shell with rounded .dialog-body and no normal-height scrollbar, got ${JSON.stringify(desktopGeometry)}`);
  }
  if (desktopGeometry.tableRadius !== '10px') {
    throw new Error(`price table scroll box must have 10px border-radius, got ${desktopGeometry.tableRadius}`);
  }
  if (desktopGeometry.syncTextareaFont !== desktopGeometry.bodyFont) {
    throw new Error(`sync textarea must inherit body font-family: textarea=${desktopGeometry.syncTextareaFont} body=${desktopGeometry.bodyFont}`);
  }
  if (!desktopGeometry.providerPriority.includes('openai') || !desktopGeometry.ignoredSuffixes.includes('-thinking')) {
    throw new Error(`sync settings defaults must populate on open even when server returns empty arrays: ${JSON.stringify(desktopGeometry)}`);
  }

  // Desktop pricing tags must use two explicit rows: [revision, coverage, syncStats] on row 1, [lastSync, lastSave, missingPrice] on row 2.
  const desktopTags = await page.evaluate(() => {
    const ids = ['priceRevision', 'priceCoverageStatus', 'lastSyncSummaryStatus', 'lastSyncStatus', 'lastSaveStatus', 'missingPriceStatus'];
    const rects = {};
    const texts = {};
    const hidden = {};
    for (const id of ids) {
      const el = document.getElementById(id);
      rects[id] = el.getBoundingClientRect();
      texts[id] = el.textContent;
      hidden[id] = el.hidden || getComputedStyle(el).display === 'none';
    }
    return { rects, texts, hidden };
  });
  if (desktopTags.hidden.lastSyncSummaryStatus || desktopTags.hidden.missingPriceStatus) {
    throw new Error(`synced book with missing prices must show both sync summary and missing price chips: ${JSON.stringify(desktopTags.hidden)}`);
  }
  if (Math.abs(desktopTags.rects.priceRevision.top - desktopTags.rects.priceCoverageStatus.top) > 2 || Math.abs(desktopTags.rects.priceRevision.top - desktopTags.rects.lastSyncSummaryStatus.top) > 2) {
    throw new Error(`desktop pricing tags row 1 misaligned: ${JSON.stringify(desktopTags.rects)}`);
  }
  if (desktopTags.rects.lastSyncStatus.top <= desktopTags.rects.priceRevision.bottom - 1 || Math.abs(desktopTags.rects.lastSyncStatus.top - desktopTags.rects.lastSaveStatus.top) > 2 || Math.abs(desktopTags.rects.lastSyncStatus.top - desktopTags.rects.missingPriceStatus.top) > 2) {
    throw new Error(`desktop pricing tags row 2 misaligned: ${JSON.stringify(desktopTags.rects)}`);
  }
  if (!(desktopTags.rects.priceRevision.left < desktopTags.rects.priceCoverageStatus.left && desktopTags.rects.priceCoverageStatus.left < desktopTags.rects.lastSyncSummaryStatus.left) || !(desktopTags.rects.lastSyncStatus.left < desktopTags.rects.lastSaveStatus.left && desktopTags.rects.lastSaveStatus.left < desktopTags.rects.missingPriceStatus.left)) {
    throw new Error(`desktop pricing tags horizontal order mismatch: ${JSON.stringify(desktopTags.rects)}`);
  }
  if (!desktopTags.texts.lastSyncSummaryStatus.includes('来源模型') || !desktopTags.texts.lastSyncSummaryStatus.includes('匹配') || !desktopTags.texts.lastSyncSummaryStatus.includes('未匹配') || desktopTags.texts.lastSyncSummaryStatus.includes('待处理') || desktopTags.texts.lastSyncSummaryStatus.includes('错误/')) {
    throw new Error(`sync stats chip copy regression: ${JSON.stringify(desktopTags.texts.lastSyncSummaryStatus)}`);
  }
  if (!/^上次同步 \d{4}\/\d{1,2}\/\d{1,2} \d{2}:\d{2}:\d{2}$/.test(desktopTags.texts.lastSyncStatus)) {
    throw new Error(`lastSyncStatus must show concise timestamp chip, got ${JSON.stringify(desktopTags.texts.lastSyncStatus)}`);
  }
  if (desktopGeometry.marginRight !== '0px') {
    throw new Error(`pricing toolbar actions must not retain dead right margin, got ${desktopGeometry.marginRight}`);
  }

  // Default tab is Price list; switching to Sync settings and back works.
  if (!(await page.locator('#pricingTabList').isVisible()) || (await page.locator('#pricingTabSync').isVisible())) {
    throw new Error('pricing dialog must default to the Price list tab');
  }
  await page.locator('#pricingTabSyncBtn').click();
  if ((await page.locator('#pricingTabList').isVisible()) || !(await page.locator('#pricingTabSync').isVisible())) {
    throw new Error('clicking Sync settings tab must reveal sync panel and hide price list');
  }
  // Desktop #pricingTabSync must reserve generous horizontal clearance (left >= 8px, right >= 12px)
  // inside its scroll box for the 3px focus ring and scrollbar breathing room while keeping inputs
  // aligned with .pricing-tabs and avoiding horizontal overflow.
  const syncFocusClearance = await page.evaluate(() => {
    const body = document.querySelector('#pricingDialog .dialog-body');
    const tab = document.getElementById('pricingTabSync');
    const tabSt = getComputedStyle(tab);
    const tabsRect = document.querySelector('#pricingDialog .pricing-tabs').getBoundingClientRect();
    const toolbarRect = document.querySelector('#pricingDialog .pricing-toolbar').getBoundingClientRect();
    const tabRect = tab.getBoundingClientRect();
    const fields = ['cliModelsKeyInput', 'providerPriority', 'ignoredSuffixes', 'syncMappings'].map((id) => {
      const r = document.getElementById(id).getBoundingClientRect();
      return {
        id,
        left: r.left,
        right: r.right,
        distL: r.left - tabRect.left,
        distR: tabRect.left + tab.clientWidth - r.right,
      };
    });
    return {
      tabsLeft: tabsRect.left,
      toolbarRight: toolbarRect.right,
      tabOverflowX: tab.scrollWidth - tab.clientWidth,
      bodyOverflowX: body.scrollWidth - body.clientWidth,
      scrollbarGutter: tabSt.scrollbarGutter,
      scrollPaddingTop: tabSt.scrollPaddingTop,
      fields,
    };
  });
  if (
    syncFocusClearance.tabOverflowX > 0 ||
    syncFocusClearance.bodyOverflowX > 0 ||
    syncFocusClearance.scrollbarGutter !== 'stable' ||
    syncFocusClearance.scrollPaddingTop !== '10px' ||
    syncFocusClearance.fields.some((f) => f.distL < 7.5 || f.distR < 11.5) ||
    syncFocusClearance.fields.filter((f) => f.id !== 'ignoredSuffixes').some((f) => Math.abs(f.left - syncFocusClearance.tabsLeft) > 0.5) ||
    Math.abs(syncFocusClearance.fields.find((f) => f.id === 'syncMappings').right - syncFocusClearance.toolbarRight) > 0.5
  ) {
    throw new Error(`desktop #pricingTabSync must keep >= 8px/12px focus-ring clearance without shifting alignment or overflowing horizontally: ${JSON.stringify(syncFocusClearance)}`);
  }
  // Focus-ring contracts: inset focus rings on compact controls (pricing tabs, model table cells),
  // outward non-overlapping focus ring on table header sort buttons, no unreachable option rule,
  // and single-layer focus ring on .page-size-input / #authKeyInput.
  await page.keyboard.press('Tab');
  const focusRingStyles = await page.evaluate(() => {
    const tabBtn = document.getElementById('pricingTabListBtn');
    tabBtn.focus({ preventScroll: true });
    const tabStyle = getComputedStyle(tabBtn);
    const activeTabBtn = document.getElementById('pricingTabSyncBtn');
    activeTabBtn.focus({ preventScroll: true });
    const activeTabStyle = getComputedStyle(activeTabBtn);
    const rules = Array.from(document.styleSheets).flatMap((sheet) => {
      try {
        return Array.from(sheet.cssRules).map((rule) => rule.cssText);
      } catch (_e) {
        return [];
      }
    });
    const hasModelCellInset = rules.some((css) => css.includes('td.model-cell:focus-visible') && css.includes('inset'));
    const hasSortOutward = rules.some((css) => css.includes('.request-sort-button:focus-visible') && css.includes('box-shadow:') && !css.includes('inset'));
    const hasDeadOptionRule = rules.some((css) => css.includes('.enhanced-select-option:focus-visible'));
    const hasPageSizeSingle = rules.some((css) => css.includes('.page-size-input:focus') && css.includes('outline: none') && css.includes('box-shadow:'));
    const hasAuthSingle = rules.some((css) => css.includes('.auth-field input:focus') && css.includes('outline: none') && css.includes('box-shadow:'));
    return {
      tabInset: tabStyle.boxShadow.includes('inset') && tabStyle.outlineStyle === 'none',
      activeTabInset: activeTabStyle.boxShadow.includes('inset') && activeTabStyle.outlineStyle === 'none',
      hasModelCellInset,
      hasSortOutward,
      hasDeadOptionRule,
      hasPageSizeSingle,
      hasAuthSingle,
      hasAuthInput: Boolean(document.getElementById('authKeyInput')),
    };
  });
  if (
    !focusRingStyles.tabInset ||
    !focusRingStyles.activeTabInset ||
    !focusRingStyles.hasModelCellInset ||
    !focusRingStyles.hasSortOutward ||
    focusRingStyles.hasDeadOptionRule ||
    !focusRingStyles.hasPageSizeSingle ||
    !focusRingStyles.hasAuthSingle ||
    !focusRingStyles.hasAuthInput
  ) {
    throw new Error(`focus-ring contract failed: ${JSON.stringify(focusRingStyles)}`);
  }
  await page.locator('#pricingTabListBtn').click();
  if (!(await page.locator('#pricingTabList').isVisible()) || (await page.locator('#pricingTabSync').isVisible())) {
    throw new Error('clicking Price list tab must restore price list panel');
  }
  // Arrow keys navigate across tabs and move focus to the activated tab button.
  await page.locator('#pricingTabListBtn').focus();
  await page.keyboard.press('ArrowRight');
  const tabKeyForward = await page.evaluate(() => ({
    activeId: document.activeElement?.id,
    syncSelected: document.getElementById('pricingTabSyncBtn').getAttribute('aria-selected'),
  }));
  if (tabKeyForward.activeId !== 'pricingTabSyncBtn' || tabKeyForward.syncSelected !== 'true') {
    throw new Error(`ArrowRight on pricing tablist must focus and activate Sync settings tab: ${JSON.stringify(tabKeyForward)}`);
  }
  await page.keyboard.press('ArrowLeft');
  const tabKeyBack = await page.evaluate(() => ({
    activeId: document.activeElement?.id,
    listSelected: document.getElementById('pricingTabListBtn').getAttribute('aria-selected'),
  }));
  if (tabKeyBack.activeId !== 'pricingTabListBtn' || tabKeyBack.listSelected !== 'true') {
    throw new Error(`ArrowLeft on pricing tablist must focus and restore Price list tab: ${JSON.stringify(tabKeyBack)}`);
  }

  // Both price rows render with the correct provenance tags.
  await page.waitForFunction(() => document.querySelectorAll('#priceList tr[data-model]').length >= 2);
  const tags = await page.evaluate(() => {
    const read = (model) => {
      const row = document.querySelector(`#priceList tr[data-model="${model}"]`);
      return row ? row.querySelector('.tag').textContent : null;
    };
    return { manual: read('openai/gpt-test'), reference: read('anthropic/claude-ref') };
  });
  if (tags.manual === null || tags.reference === null) {
    throw new Error(`price rows missing: ${JSON.stringify(tags)}`);
  }
  if (tags.manual === tags.reference) {
    throw new Error(`manual and models.dev entries must show different provenance tags: ${JSON.stringify(tags)}`);
  }

  // The models.dev reference row must lock removal and restore; the manual row stays editable and restorable.
  const lockState = await page.evaluate(() => ({
    manualRemoveDisabled: document.querySelector('#priceList tr[data-model="openai/gpt-test"] .remove-model-price').disabled,
    referenceRemoveDisabled: document.querySelector('#priceList tr[data-model="anthropic/claude-ref"] .remove-model-price').disabled,
    manualRestoreDisabled: document.querySelector('#priceList tr[data-model="openai/gpt-test"] .restore-price').disabled,
    referenceRestoreDisabled: document.querySelector('#priceList tr[data-model="anthropic/claude-ref"] .restore-price').disabled,
  }));
  if (lockState.manualRemoveDisabled || !lockState.referenceRemoveDisabled || lockState.manualRestoreDisabled || !lockState.referenceRestoreDisabled) {
    throw new Error(`reference rows must lock removal/restore, manual rows must allow both: ${JSON.stringify(lockState)}`);
  }

  // Hovering an enabled desktop inline .link.danger delete button must keep transparent background and red text (never inherit solid button.control.danger fill).
  await page.locator('#priceList tr[data-model="openai/gpt-test"] .remove-model-price').hover();
  await page.waitForTimeout(220);
  const desktopDangerHover = await page.evaluate(() => {
    const st = getComputedStyle(document.querySelector('#priceList tr[data-model="openai/gpt-test"] .remove-model-price'));
    return { color: st.color, bg: st.backgroundColor };
  });
  await page.mouse.move(5, 5);
  if (desktopDangerHover.bg !== 'rgba(0, 0, 0, 0)' || desktopDangerHover.color === 'rgb(255, 255, 255)') {
    throw new Error(`desktop .link.danger hover must remain a transparent red link: ${JSON.stringify(desktopDangerHover)}`);
  }

  // Inline validation errors must show inside #priceEditDialog (not behind it in #pricingDialog).
  // Adding a new price must NOT inherit context_tiers from "未标记模型".
  await page.locator('#addPriceEntry').click();
  await page.waitForFunction(() => document.getElementById('priceEditDialog') && document.getElementById('priceEditDialog').open);
  const addTierLeak = await page.evaluate(() => ({
    checked: document.getElementById('priceEditTiersEnabled').checked,
    tierRows: document.querySelectorAll('#priceEditTierRows .context-tier-row').length,
  }));
  if (addTierLeak.checked || addTierLeak.tierRows !== 0) {
    throw new Error(`adding a new price must not inherit context_tiers from untitled model: ${JSON.stringify(addTierLeak)}`);
  }
  await page.locator('#priceEditSave').click();
  const editErrorText = (await page.locator('#priceEditError').textContent()).trim();
  if (!editErrorText) {
    throw new Error('priceEditSave with empty model ID must surface validation error inside #priceEditDialog');
  }
  await page.locator('#priceEditCancel').click();
  await page.waitForFunction(() => !document.getElementById('priceEditDialog').open);

  // Search narrows the table to the matching model only.
  await page.locator('#priceSearch').fill('claude');
  const searchState = await page.evaluate(() => ({
    visible: Array.from(document.querySelectorAll('#priceList tr[data-model]'))
      .filter((row) => row.style.display !== 'none')
      .map((row) => row.dataset.model),
  }));
  if (searchState.visible.length !== 1 || searchState.visible[0] !== REFERENCE_MODEL) {
    throw new Error(`search "claude" must leave only the reference row: ${JSON.stringify(searchState)}`);
  }
  await page.locator('#priceSearch').fill('');

  // Edit the manual entry: the dialog pre-fills persisted values; saving writes
  // this one entry, checked against the version it was opened on, and keeps
  // the untouched cache prices. Nothing else of the book is sent.
  await page.locator('#priceList tr[data-model="openai/gpt-test"] .price-edit-link').click();
  await page.waitForFunction(() => document.getElementById('priceEditDialog') && document.getElementById('priceEditDialog').open);
  const prefill = await page.evaluate(() => ({
    model: document.getElementById('priceEditModel').value,
    input: document.getElementById('priceEditInput').value,
    output: document.getElementById('priceEditOutput').value,
    cacheRead: document.getElementById('priceEditCacheRead').value,
    cacheWrite: document.getElementById('priceEditCacheWrite').value,
  }));
  if (prefill.model !== MANUAL_MODEL || prefill.input !== '0.5' || prefill.output !== '1.5' || prefill.cacheRead !== '0.25' || prefill.cacheWrite !== '1.25') {
    throw new Error(`price edit dialog prefill mismatch: ${JSON.stringify(prefill)}`);
  }

  await page.locator('#priceEditInput').fill('0.9');
  await page.locator('#priceEditOutput').fill('2.5');
  await page.locator('#priceEditSave').click();
  await page.waitForFunction(() => document.getElementById('priceRevision').textContent.indexOf('4') >= 0, undefined, { timeout: 5000 });

  const put = capturedPut[0];
  if (!put || put.op !== 'set' || put.model !== MANUAL_MODEL || typeof put.expected_entry_version !== 'string' || put.prices || put.sync_settings) {
    throw new Error(`save must PUT the edited entry alone with its expected version, got ${JSON.stringify(capturedPut)}`);
  }
  const savedEntry = put.price;
  if (savedEntry.input !== 0.9 || savedEntry.output !== 2.5) {
    throw new Error(`edited prices missing from PUT body: ${JSON.stringify(savedEntry)}`);
  }
  if (savedEntry.cache_read !== 0.25 || savedEntry.cache_creation !== 1.25) {
    throw new Error(`untouched cache prices must be preserved: ${JSON.stringify(savedEntry)}`);
  }
  if (host.book().prices[REFERENCE_MODEL].source !== 'models.dev') {
    throw new Error(`sibling entries must survive the save: ${JSON.stringify(Object.keys(host.book().prices))}`);
  }

  // After the save the edit dialog closes, the book reloads at the new
  // revision, and the row shows the new unit price.
  await page.waitForFunction(() => !document.getElementById('priceEditDialog').open);
  await page.waitForFunction(() => document.getElementById('priceRevision').textContent.indexOf('4') >= 0, undefined, { timeout: 5000 });
  await page.waitForFunction(() => {
    const row = document.querySelector('#priceList tr[data-model="openai/gpt-test"]');
    return row && row.textContent.indexOf('$0.9') >= 0;
  }, undefined, { timeout: 5000 });

  // Clicking Sync without an API key must switch to Sync settings, focus the key input, and preserve guidance without stamping sync failure.
  await page.locator('#syncPrices').click();
  const emptyKeyState = await page.evaluate(() => ({
    syncVisible: !document.getElementById('pricingTabSync').hidden,
    activeId: document.activeElement?.id,
    priceError: document.getElementById('priceError').textContent.trim(),
    lastSync: document.getElementById('lastSyncStatus').textContent,
  }));
  if (!emptyKeyState.syncVisible || emptyKeyState.activeId !== 'cliModelsKeyInput' || !emptyKeyState.priceError || emptyKeyState.lastSync.includes('同步失败')) {
    throw new Error(`sync without API key must focus key input and show prompt: ${JSON.stringify(emptyKeyState)}`);
  }

  // Sync button must POST a models.dev request and bump the revision again.
  await page.locator('#cliModelsKeyInput').fill('catalog-browser-key');
  await page.locator('#syncPrices').click();
  await page.waitForFunction(() => document.getElementById('priceRevision').textContent.indexOf('5') >= 0, undefined, { timeout: 5000 });
  // The batch uses the saved matching settings: the request carries neither settings nor an operation.
  if (!capturedSync.length || capturedSync[0].source !== 'models.dev' || capturedSync[0].op !== undefined || capturedSync[0].sync_settings !== undefined) {
    throw new Error(`sync must POST a models.dev request without form settings, got ${JSON.stringify(capturedSync)}`);
  }
  const syncTimestampCheck = await page.evaluate(() => ({
    lastSync: document.getElementById('lastSyncStatus').textContent,
    providerPriority: document.getElementById('providerPriority').value,
    ignoredSuffixes: document.getElementById('ignoredSuffixes').value,
  }));
  if (!/\d{2}:\d{2}:\d{2}/.test(syncTimestampCheck.lastSync)) {
    throw new Error(`lastSyncStatus must include HH:mm:ss time precision, got ${JSON.stringify(syncTimestampCheck.lastSync)}`);
  }
  if (!syncTimestampCheck.providerPriority.includes('openai') || !syncTimestampCheck.ignoredSuffixes.includes('-thinking')) {
    throw new Error(`sync settings inputs must retain populated defaults after sync: ${JSON.stringify(syncTimestampCheck)}`);
  }

  // Switch back to Price list and verify custom confirm modal on Restore (both cancel and confirm).
  await page.locator('#pricingTabListBtn').click();
  await page.locator('#priceList tr[data-model="openai/gpt-test"] .restore-price').click();
  await page.waitForFunction(() => document.getElementById('priceConfirmDialog') && document.getElementById('priceConfirmDialog').open);
  await page.locator('#priceConfirmCancel').click();
  await page.waitForFunction(() => !document.getElementById('priceConfirmDialog').open);

  // A restore uses the saved matching settings in one request: unsaved edits in
  // the settings form — valid or not — neither block it nor travel with it.
  await page.locator('#pricingTabSyncBtn').click();
  await page.locator('#syncMappings').fill('bad-mapping-line');
  await page.locator('#pricingTabListBtn').click();
  const putCountBeforeDraft = capturedPut.length;
  const syncCountBeforeDraft = capturedSync.length;
  await page.locator('#priceList tr[data-model="openai/gpt-test"] .restore-price').click();
  await page.waitForFunction(() => document.getElementById('priceConfirmDialog') && document.getElementById('priceConfirmDialog').open);
  const restoreAnswered = page.waitForResponse((response) => new URL(response.url()).pathname === `${managementBase}/prices/sync`);
  await page.locator('#priceConfirmOk').click();
  await restoreAnswered;
  await page.waitForFunction(() => !document.getElementById('priceConfirmDialog').open);
  await page.waitForFunction(() => document.getElementById('priceRevision').textContent.indexOf('6') >= 0, undefined, { timeout: 5000 });
  const restoreRequest = capturedSync[capturedSync.length - 1];
  if (capturedPut.length !== putCountBeforeDraft || capturedSync.length !== syncCountBeforeDraft + 1 || !restoreRequest || restoreRequest.op !== 'restore' || restoreRequest.model !== MANUAL_MODEL
      || typeof restoreRequest.expected_entry_version !== 'string' || typeof restoreRequest.expected_settings_version !== 'string'
      || restoreRequest.source !== undefined || restoreRequest.models !== undefined || restoreRequest.sync_settings !== undefined) {
    throw new Error(`restore must be one request for the model, checked against its entry and the saved settings: ${JSON.stringify({ putDiff: capturedPut.length - putCountBeforeDraft, sync: capturedSync.slice(syncCountBeforeDraft) })}`);
  }
  // The reference price replaced the stored one in that single commit; no deletion went ahead of it.
  const restoredEntry = host.book().prices[MANUAL_MODEL];
  if (restoredEntry.source !== 'models.dev' || restoredEntry.input !== REFERENCE_PRICE.input || restoredEntry.output !== REFERENCE_PRICE.output) {
    throw new Error(`restore must store the reference price: ${JSON.stringify(restoredEntry)}`);
  }
  // The unsaved draft is still in the form, and saving it fails before any write.
  await page.locator('#pricingTabSyncBtn').click();
  const draftAfterRestore = await page.locator('#syncMappings').inputValue();
  if (draftAfterRestore !== 'bad-mapping-line') {
    throw new Error(`restore must leave the unsaved settings draft alone, got ${JSON.stringify(draftAfterRestore)}`);
  }
  const putCountBeforeInvalid = capturedPut.length;
  const syncCountBeforeInvalid = capturedSync.length;
  await page.locator('#saveSyncSettings').click();
  await page.waitForFunction(() => document.getElementById('priceError').textContent.trim().length > 0, undefined, { timeout: 5000 });
  const invalidSettingsState = await page.evaluate(() => ({
    syncVisible: !document.getElementById('pricingTabSync').hidden,
    priceError: document.getElementById('priceError').textContent.trim(),
  }));
  if (capturedPut.length !== putCountBeforeInvalid || capturedSync.length !== syncCountBeforeInvalid || !invalidSettingsState.syncVisible || !invalidSettingsState.priceError) {
    throw new Error(`saving invalid sync mappings must fail before any write and stay on the Sync tab: ${JSON.stringify({ putDiff: capturedPut.length - putCountBeforeInvalid, syncDiff: capturedSync.length - syncCountBeforeInvalid, ...invalidSettingsState })}`);
  }
  await page.locator('#syncMappings').fill('');
  await page.locator('#pricingTabListBtn').click();

  // Adding a price while on Sync settings tab must auto-switch back to Price list on save.
  await page.locator('#pricingTabSyncBtn').click();
  await page.locator('#addPriceEntry').click();
  await page.waitForFunction(() => document.getElementById('priceEditDialog') && document.getElementById('priceEditDialog').open);
  await page.locator('#priceEditModel').fill('openai/gpt-added');
  await page.locator('#priceEditInput').fill('1');
  await page.locator('#priceEditOutput').fill('2');
  await page.locator('#priceEditCacheRead').fill('0');
  await page.locator('#priceEditCacheWrite').fill('0');
  await page.locator('#priceEditSave').click();
  await page.waitForFunction(() => !document.getElementById('priceEditDialog').open, undefined, { timeout: 5000 });
  await page.waitForFunction(() => !document.getElementById('pricingTabList').hidden && document.getElementById('pricingTabSync').hidden, undefined, { timeout: 5000 });

  // Unpriced catalog rows must disable remove/restore without claiming reference-price tooltips.
  const unpricedHints = await page.evaluate(() => {
    const row = document.querySelector('#priceList tr[data-model="pricing-browser-model"]');
    return row
      ? {
          removeDisabled: row.querySelector('.remove-model-price')?.disabled,
          removeTitle: row.querySelector('.remove-model-price')?.title,
          restoreDisabled: row.querySelector('.restore-price')?.disabled,
          restoreTitle: row.querySelector('.restore-price')?.title,
        }
      : null;
  });
  if (!unpricedHints || !unpricedHints.removeDisabled || !unpricedHints.restoreDisabled || unpricedHints.removeTitle !== '' || unpricedHints.restoreTitle !== '') {
    throw new Error(`unpriced row buttons must be disabled with empty titles: ${JSON.stringify(unpricedHints)}`);
  }

  // Saving a price for a model shown in #groups must refresh its cost cell immediately without waiting for the 15s tick.
  await page.locator('#priceList tr[data-model="pricing-browser-model"] .price-edit-link').click();
  await page.waitForFunction(() => document.getElementById('priceEditDialog') && document.getElementById('priceEditDialog').open);
  await page.locator('#priceEditInput').fill('2');
  await page.locator('#priceEditOutput').fill('4');
  await page.locator('#priceEditSave').click();
  await page.waitForFunction(() => !document.getElementById('priceEditDialog').open, undefined, { timeout: 5000 });
  // The saved entry is adopted at once; the statistics follow in a separate refresh without waiting for the 15s tick.
  const groupCostCell = () => page.evaluate(() => {
    const row = Array.from(document.querySelectorAll('#groups tr')).find((tr) => tr.querySelector('td[data-column="model"]')?.textContent === 'pricing-browser-model');
    return row ? row.querySelector('td[data-column="estimated_cost"]')?.textContent : null;
  });
  await page.waitForFunction(() => {
    const row = Array.from(document.querySelectorAll('#groups tr')).find((tr) => tr.querySelector('td[data-column="model"]')?.textContent === 'pricing-browser-model');
    return row && (row.querySelector('td[data-column="estimated_cost"]')?.textContent || '').includes('1.23');
  }, undefined, { timeout: 5000 });
  const groupCostAfterSave = await groupCostCell();
  if (!groupCostAfterSave || groupCostAfterSave.indexOf('1.23') < 0) {
    throw new Error(`saving price edit must refresh #groups cost cell immediately, got ${JSON.stringify(groupCostAfterSave)}`);
  }

  // A restore the server refuses leaves the stored price as it is: nothing was deleted ahead of it, the
  // entry is still there, and the dialog is usable again.
  const putCountBeforeRefused = capturedPut.length;
  failNextSync = true;
  await page.locator('#priceList tr[data-model="openai/gpt-added"] .restore-price').click();
  await page.waitForFunction(() => document.getElementById('priceConfirmDialog') && document.getElementById('priceConfirmDialog').open);
  await page.locator('#priceConfirmOk').click();
  await page.waitForFunction(() => !document.getElementById('priceConfirmDialog').open);
  await page.waitForFunction(() => document.getElementById('priceError').textContent.includes('sync failed'), undefined, { timeout: 5000 });
  const refusedRestoreState = await page.evaluate(() => ({
    cancelDisabled: document.getElementById('cancelPricing').disabled,
    priceError: document.getElementById('priceError').textContent.trim(),
    rowKept: Boolean(document.querySelector('#priceList tr[data-model="openai/gpt-added"] .price-edit-link:not(:disabled)')),
  }));
  if (capturedPut.length !== putCountBeforeRefused || refusedRestoreState.cancelDisabled || !refusedRestoreState.rowKept || host.book().prices['openai/gpt-added']?.input !== 1) {
    throw new Error(`a refused restore must keep the stored price and the dialog usable: ${JSON.stringify({ putDiff: capturedPut.length - putCountBeforeRefused, ...refusedRestoreState })}`);
  }

  // A write whose answer never arrives: #pricingDialog stays busy (and blocks Escape) until the book was
  // read back, the stored price is not assumed gone, and nothing is submitted a second time.
  let resolveRecoveryPrices;
  holdNextGetPricesGate = { promise: new Promise((resolve) => { resolveRecoveryPrices = resolve; }), resolve: resolveRecoveryPrices };
  holdGetPricesRequested = false;
  const syncCountBeforeLost = capturedSync.length;
  const putCountBeforeLost = capturedPut.length;
  // The next PUT /prices is cut before it reaches the server; its answer never arrives. (A server that closes the
  // connection would let the browser retry the idempotent PUT on its own, which is not a lost answer.)
  const cutPriceWrite = async (route) => {
    if (route.request().method() !== 'PUT') { await route.continue(); return; }
    capturedPut.push(route.request().postDataJSON());
    await route.abort('connectionreset');
  };
  // One and the same matcher goes into route() and unroute(): the handler is removed by reference.
  const priceWriteUrl = (url) => url.pathname === `${managementBase}/prices`;
  await page.route(priceWriteUrl, cutPriceWrite);
  await page.locator('#priceList tr[data-model="openai/gpt-added"] .remove-model-price').click();
  await page.waitForFunction(() => document.getElementById('priceConfirmDialog') && document.getElementById('priceConfirmDialog').open);
  await page.locator('#priceConfirmOk').click();
  await page.waitForFunction(() => !document.getElementById('priceConfirmDialog').open);
  while (!holdGetPricesRequested) {
    await new Promise((r) => setTimeout(r, 15));
  }
  await page.waitForTimeout(30);
  await page.keyboard.press('Escape');
  await page.waitForTimeout(40);
  const busyRecoveryState = await page.evaluate(() => ({
    cancelDisabled: document.getElementById('cancelPricing').disabled,
    dialogOpen: document.getElementById('pricingDialog').open,
    dialogClosing: document.getElementById('pricingDialog').classList.contains('is-closing'),
    priceError: document.getElementById('priceError').textContent.trim(),
  }));
  if (!busyRecoveryState.cancelDisabled || !busyRecoveryState.dialogOpen || busyRecoveryState.dialogClosing) {
    resolveRecoveryPrices();
    throw new Error(`a lost save answer must keep the dialog busy and block Escape until the book was read back: ${JSON.stringify(busyRecoveryState)}`);
  }
  resolveRecoveryPrices();
  await page.waitForFunction(() => !document.getElementById('cancelPricing').disabled && document.getElementById('priceError').textContent.includes('openai/gpt-added'), undefined, { timeout: 5000 });
  await page.unroute(priceWriteUrl, cutPriceWrite);
  await page.waitForTimeout(300);
  // The read-back shows the entry as still stored (the request never reached the server), so the row stays.
  const rowAfterLostAnswer = await page.locator('#priceList tr[data-model="openai/gpt-added"]').count();
  if (capturedPut.length !== putCountBeforeLost + 1 || capturedSync.length !== syncCountBeforeLost || rowAfterLostAnswer !== 1) {
    throw new Error(`a lost answer must be verified by reading the book, never by submitting again: ${JSON.stringify({ putDiff: capturedPut.length - putCountBeforeLost, syncDiff: capturedSync.length - syncCountBeforeLost, rowAfterLostAnswer })}`);
  }

  // A single-entry restore whose answer never arrives keeps #pricingDialog busy until recovery GET /prices finishes.
  let resolveLostRestoreRead;
  holdNextGetPricesGate = { promise: new Promise((resolve) => { resolveLostRestoreRead = resolve; }), resolve: resolveLostRestoreRead };
  holdGetPricesRequested = false;
  const abortRestoreSync = async (route) => {
    if (route.request().method() === 'POST') {
      await route.abort('connectionreset');
      return;
    }
    await route.continue();
  };
  const syncRouteMatcher = (url) => url.pathname === `${managementBase}/prices/sync`;
  await page.route(syncRouteMatcher, abortRestoreSync);
  await page.locator('#priceList tr[data-model="openai/gpt-added"] .restore-price').click();
  await page.waitForFunction(() => document.getElementById('priceConfirmDialog') && document.getElementById('priceConfirmDialog').open);
  await page.locator('#priceConfirmOk').click();
  await page.waitForFunction(() => !document.getElementById('priceConfirmDialog').open);
  while (!holdGetPricesRequested) {
    await new Promise((r) => setTimeout(r, 15));
  }
  await page.keyboard.press('Escape');
  await page.waitForTimeout(40);
  const busyRestoreState = await page.evaluate(() => ({
    cancelDisabled: document.getElementById('cancelPricing').disabled,
    dialogOpen: document.getElementById('pricingDialog').open,
  }));
  if (!busyRestoreState.cancelDisabled || !busyRestoreState.dialogOpen) {
    resolveLostRestoreRead();
    throw new Error(`lost restore must keep #pricingDialog busy and block Escape until GET /prices settles: ${JSON.stringify(busyRestoreState)}`);
  }
  resolveLostRestoreRead();
  await page.waitForFunction(() => !document.getElementById('cancelPricing').disabled && document.getElementById('priceError').textContent.includes('openai/gpt-added'), undefined, { timeout: 5000 });
  await page.unroute(syncRouteMatcher, abortRestoreSync);

  // Hot locale switch while #priceEditDialog is open re-translates #priceEditTitle without discarding unsaved draft values.
  await page.locator('#priceList tr[data-model="openai/gpt-test"] .price-edit-link').click();
  await page.locator('#priceEditDialog').waitFor({ state: 'visible' });
  await page.locator('#priceEditInput').fill('99');
  const titleSwitchCheck = await page.evaluate(() => {
    const before = document.getElementById('priceEditTitle').textContent.trim();
    Object.defineProperty(navigator, 'languages', { configurable: true, get: () => ['en'] });
    window.dispatchEvent(new Event('languagechange'));
    const inEn = document.getElementById('priceEditTitle').textContent.trim();
    const draftKept = document.getElementById('priceEditInput').value;
    Object.defineProperty(navigator, 'languages', { configurable: true, get: () => ['zh-CN'] });
    window.dispatchEvent(new Event('languagechange'));
    const backZh = document.getElementById('priceEditTitle').textContent.trim();
    return { before, inEn, draftKept, backZh };
  });
  if (titleSwitchCheck.before !== '编辑模型定价' || titleSwitchCheck.inEn !== 'Edit model pricing' || titleSwitchCheck.backZh !== '编辑模型定价' || titleSwitchCheck.draftKept !== '99') {
    throw new Error(`hot locale change must update open #priceEditTitle while preserving drafts: ${JSON.stringify(titleSwitchCheck)}`);
  }
  await page.locator('#priceEditCancel').click();

  // Pre-sync /v1/models failure must not stamp lastSyncStatus with "Sync failed".
  await page.locator('#pricingTabSyncBtn').click();
  const modelsRouteMatcher = (url) => url.pathname === '/v1/models';
  const failModelsOnce = async (route) => {
    await route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ error: 'catalog unavailable' }) });
  };
  await page.route(modelsRouteMatcher, failModelsOnce);
  await page.locator('#cliModelsKeyInput').fill('catalog-browser-key');
  await page.locator('#syncPrices').click();
  await page.waitForFunction(() => !document.getElementById('cancelPricing').disabled && document.getElementById('priceError').textContent.trim().length > 0, undefined, { timeout: 5000 });
  const preSyncFailState = await page.evaluate(() => ({
    priceError: document.getElementById('priceError').textContent.trim(),
    lastSync: document.getElementById('lastSyncStatus').textContent.trim(),
    catalog: document.getElementById('modelCatalogStatus').textContent.trim(),
  }));
  if (!preSyncFailState.priceError || preSyncFailState.lastSync.includes('同步失败') || !preSyncFailState.catalog.includes('加载失败')) {
    throw new Error(`/v1/models failure before sync must not mark lastSyncStatus as syncFailed: ${JSON.stringify(preSyncFailState)}`);
  }
  await page.unroute(modelsRouteMatcher, failModelsOnce);

  // Batch sync lost answer must hold pricingBusy during recovery readback and align lastSyncStatus with writeUnverifiedSync.
  let resolveLostBatchRead;
  holdNextGetPricesGate = { promise: new Promise((resolve) => { resolveLostBatchRead = resolve; }), resolve: resolveLostBatchRead };
  holdGetPricesRequested = false;
  await page.route(syncRouteMatcher, abortRestoreSync);
  await page.locator('#syncPrices').click();
  while (!holdGetPricesRequested) {
    await new Promise((r) => setTimeout(r, 15));
  }
  await page.keyboard.press('Escape');
  await page.waitForTimeout(40);
  const busyBatchState = await page.evaluate(() => ({
    cancelDisabled: document.getElementById('cancelPricing').disabled,
    dialogOpen: document.getElementById('pricingDialog').open,
  }));
  if (!busyBatchState.cancelDisabled || !busyBatchState.dialogOpen) {
    resolveLostBatchRead();
    throw new Error(`lost batch sync must keep #pricingDialog busy until GET /prices settles: ${JSON.stringify(busyBatchState)}`);
  }
  resolveLostBatchRead();
  await page.waitForFunction(() => !document.getElementById('cancelPricing').disabled && document.getElementById('priceError').textContent.includes('未收到同步结果'), undefined, { timeout: 5000 });
  await page.unroute(syncRouteMatcher, abortRestoreSync);
  const lostBatchState = await page.evaluate(() => ({
    priceError: document.getElementById('priceError').textContent.trim(),
    lastSync: document.getElementById('lastSyncStatus').textContent.trim(),
  }));
  if (!lostBatchState.priceError.includes('未收到同步结果') || lostBatchState.lastSync !== lostBatchState.priceError) {
    throw new Error(`lost batch sync must align lastSyncStatus with writeUnverifiedSync: ${JSON.stringify(lostBatchState)}`);
  }
  await page.locator('#pricingTabListBtn').click();

  // Info-tips inside modal <dialog> must mount inside the dialog (Top Layer), keep the modal open when dismissed via Escape, and close on tab switch.
  // #pricingLockInfoTip explicitly opens below the trigger to stay clear of host top floating controls, and the desktop pricing table fits all 8 columns without horizontal overflow while keeping overflow-x:auto.
  await page.locator('#pricingLockInfoTip').click();
  await page.waitForSelector('.info-tip-bubble', { state: 'visible' });
  const dialogTipState = await page.evaluate(() => {
    const bubble = document.querySelector('.info-tip-bubble');
    const trigger = document.getElementById('pricingLockInfoTip');
    const dlg = document.getElementById('pricingDialog');
    const tableScroll = document.querySelector('#pricingDialog .price-table-scroll');
    const rect = bubble ? bubble.getBoundingClientRect() : null;
    const tRect = trigger ? trigger.getBoundingClientRect() : null;
    return {
      insideDialog: Boolean(bubble && dlg && dlg.contains(bubble)),
      withinViewport: Boolean(rect && rect.left >= 7 && rect.right <= window.innerWidth - 7),
      placement: bubble ? bubble.dataset.placement : '',
      belowTrigger: Boolean(rect && tRect && rect.top >= tRect.bottom),
      textLen: bubble ? bubble.textContent.trim().length : 0,
      tableOverflowX: tableScroll ? getComputedStyle(tableScroll).overflowX : '',
      tableScrollOverflow: tableScroll ? (tableScroll.scrollWidth - tableScroll.clientWidth) : -1,
    };
  });
  if (!dialogTipState.insideDialog || !dialogTipState.withinViewport || dialogTipState.placement !== 'bottom' || !dialogTipState.belowTrigger || dialogTipState.textLen < 10) {
    throw new Error(`dialog #pricingLockInfoTip must mount inside Top Layer below trigger and clamp to viewport: ${JSON.stringify(dialogTipState)}`);
  }
  if (dialogTipState.tableOverflowX !== 'auto' || dialogTipState.tableScrollOverflow > 1) {
    throw new Error(`desktop pricing table must fit all 8 columns without horizontal overflow while keeping overflow-x:auto: ${JSON.stringify(dialogTipState)}`);
  }
  await page.keyboard.press('Escape');
  await page.waitForTimeout(80);
  const afterTipEscape = await page.evaluate(() => ({
    bubbleCount: document.querySelectorAll('.info-tip-bubble').length,
    dialogOpen: document.getElementById('pricingDialog').open,
  }));
  if (afterTipEscape.bubbleCount !== 0 || !afterTipEscape.dialogOpen) {
    throw new Error(`first Escape must dismiss only the info-tip and keep #pricingDialog open: ${JSON.stringify(afterTipEscape)}`);
  }
  await page.locator('#pricingTabSyncBtn').click();
  // Hovering from one info-tip directly onto a sibling must switch immediately and still close when the pointer leaves.
  const priBox = await page.locator('#providerPriorityInfoTip').boundingBox();
  const sufBox = await page.locator('#ignoredSuffixesInfoTip').boundingBox();
  await page.mouse.move(priBox.x + priBox.width / 2, priBox.y + priBox.height / 2);
  await page.waitForSelector('.info-tip-bubble', { state: 'visible', timeout: 2000 });
  await page.mouse.move(sufBox.x + sufBox.width / 2, sufBox.y + sufBox.height / 2);
  await page.waitForFunction(() => document.getElementById('ignoredSuffixesInfoTip')?.getAttribute('data-state') === 'open' && !document.getElementById('providerPriorityInfoTip')?.hasAttribute('data-state'), undefined, { timeout: 2000 });
  await page.mouse.move(5, 5);
  await page.waitForFunction(() => document.querySelectorAll('.info-tip-bubble').length === 0, undefined, { timeout: 2000 });

  await page.locator('#providerPriorityInfoTip').click();
  await page.waitForSelector('.info-tip-bubble', { state: 'visible' });
  await page.locator('#pricingTabListBtn').click();
  if ((await page.locator('.info-tip-bubble').count()) !== 0) {
    throw new Error('switching pricing tabs must close open sync-tab info-tip');
  }

  // Opening a nested modal via keyboard while an info-tip is pinned must dismiss the old bubble so Escape closes the nested modal.
  await page.locator('#pricingLockInfoTip').click();
  await page.waitForSelector('.info-tip-bubble', { state: 'visible' });
  await page.locator('#addPriceEntry').focus();
  await page.keyboard.press('Enter');
  await page.waitForFunction(() => document.getElementById('priceEditDialog').open && document.querySelectorAll('.info-tip-bubble').length === 0);
  await page.keyboard.press('Escape');
  await page.waitForFunction(() => !document.getElementById('priceEditDialog').open);

  // Rapid double-Escape (20ms apart) must dismiss the info-tip on the first press and close #pricingDialog on the second.
  await page.locator('#pricingLockInfoTip').click();
  await page.waitForSelector('.info-tip-bubble', { state: 'visible' });
  await page.keyboard.press('Escape');
  await page.waitForTimeout(20);
  await page.keyboard.press('Escape');
  await page.waitForFunction(() => !document.getElementById('pricingDialog').open && document.querySelectorAll('.info-tip-bubble').length === 0, undefined, { timeout: 5000 });

  // Clicking an info-tip while an unrelated dropdown menu is open must dismiss the menu so overlays do not stack.
  await page.locator('#exportButton').click();
  await page.locator('#exportMenu').waitFor({ state: 'visible' });
  await page.locator('#healthInfoTip').click();
  await page.waitForSelector('.info-tip-bubble', { state: 'visible' });
  await page.waitForFunction(() => document.getElementById('exportMenu').hidden, undefined, { timeout: 2000 });
  // Opening a dropdown or date popover via keyboard while an info-tip is pinned must dismiss the info-tip so Escape closes the new overlay.
  await page.locator('#exportButton').focus();
  await page.keyboard.press('Enter');
  await page.locator('#exportMenu').waitFor({ state: 'visible' });
  await page.waitForFunction(() => document.querySelectorAll('.info-tip-bubble').length === 0, undefined, { timeout: 2000 });
  await page.keyboard.press('Escape');
  await page.waitForFunction(() => document.getElementById('exportMenu').hidden, undefined, { timeout: 2000 });
  await page.locator('#healthInfoTip').click();
  await page.waitForSelector('.info-tip-bubble', { state: 'visible' });
  await page.locator('#rangeButton').focus();
  await page.keyboard.press('Enter');
  await page.locator('#dateRangePopover').waitFor({ state: 'visible' });
  await page.waitForFunction(() => document.querySelectorAll('.info-tip-bubble').length === 0, undefined, { timeout: 2000 });
  await page.keyboard.press('Escape');
  await page.waitForFunction(() => document.getElementById('dateRangePopover').hidden, undefined, { timeout: 2000 });

  // A keyboard-focused info-tip must close once its trigger scrolls out of the viewport.
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.locator('#resetButton').focus();
  for (let i = 0; i < 15; i++) {
    await page.keyboard.press('Tab');
    if (await page.evaluate(() => document.activeElement?.id === 'healthInfoTip')) break;
  }
  await page.waitForSelector('.info-tip-bubble', { state: 'visible' });
  await page.evaluate(() => window.scrollTo(0, 1200));
  await page.waitForFunction(() => document.querySelectorAll('.info-tip-bubble').length === 0, undefined, { timeout: 2000 });
  await page.evaluate(() => window.scrollTo(0, 0));

  const desktopAnalysis = await page.evaluate(() => {
    const svg = document.getElementById('analysisChart');
    const bars = Array.from(svg.querySelectorAll('.analysis-bar')).map((el) => Number(el.getAttribute('height') || 0));
    const units = Array.from(svg.querySelectorAll('.axis-unit')).map((el) => el.textContent);
    const svgRect = svg.getBoundingClientRect();
    return { barCount: bars.length, maxBar: bars.length ? Math.max(...bars) : 0, units, svgHeight: svgRect.height };
  });
  if (desktopAnalysis.barCount < 1 || desktopAnalysis.maxBar <= desktopAnalysis.svgHeight * 0.5) {
    throw new Error(`desktop analysis bars must scale against full plot height, got ${JSON.stringify(desktopAnalysis)}`);
  }
  if (!desktopAnalysis.units.includes('次') || !desktopAnalysis.units.includes('%')) {
    throw new Error(`desktop analysis missing axis unit labels, got ${JSON.stringify(desktopAnalysis)}`);
  }

  // Combining requests with token series scales bars down as secondary backdrop and paints them before lines.
  await page.locator('.series-key-button[data-series="totalTokens"]').click();
  const dualScaleCheck = await page.evaluate(() => {
    const plot = document.getElementById('analysisPlot');
    const clipped = plot.querySelector('g[clip-path]');
    const children = clipped ? Array.from(clipped.children) : [];
    const barIndexes = children.map((el, i) => el.classList.contains('analysis-bar') ? i : -1).filter((i) => i >= 0);
    const lineIndexes = children.map((el, i) => (el.tagName === 'path' && el.classList.contains('analysis-line')) ? i : -1).filter((i) => i >= 0);
    const bars = Array.from(plot.querySelectorAll('.analysis-bar'));
    const maxH = bars.length ? Math.max(...bars.map((el) => Number(el.getAttribute('height') || 0))) : 0;
    const svgH = document.getElementById('analysisChart').getBoundingClientRect().height;
    return {
      secondaryClass: bars.every((el) => el.classList.contains('is-secondary')),
      barsBeforeLines: barIndexes.length > 0 && lineIndexes.length > 0 && Math.max(...barIndexes) < Math.min(...lineIndexes),
      maxH,
      svgH,
      units: Array.from(plot.querySelectorAll('.axis-unit')).map((el) => el.textContent),
    };
  });
  if (!dualScaleCheck.secondaryClass || !dualScaleCheck.barsBeforeLines || dualScaleCheck.maxH >= dualScaleCheck.svgH * 0.5 || !dualScaleCheck.units.includes('Tokens')) {
    throw new Error(`dual-scale analysis chart must scale secondary bars below lines: ${JSON.stringify(dualScaleCheck)}`);
  }
  await page.locator('.series-key-button[data-series="totalTokens"]').click();

  // Verify desktop table toolbars (order, spacing, label + read-only count boxes), export button without trailing caret, unified top-filter heights, and aligned service-health rows.
  const desktopToolbars = await page.evaluate(() => {
    const xOf = (sel) => {
      const el = document.querySelector(sel);
      if (!el) return null;
      const target = el.tagName === 'SELECT' ? (el.closest('.enhanced-select')?.querySelector('.enhanced-select-button') || el) : el;
      return Math.round(target.getBoundingClientRect().left);
    };
    return {
      reqFilterLabels: document.querySelectorAll('.request-panel .request-filters label').length,
      reqSourceAria: document.getElementById('requestSourceFilter')?.getAttribute('aria-label') || '',
      reqOrder: [
        xOf('#requestSourceFilter'),
        xOf('#requestModelFilter'),
        xOf('#requestResultFilter'),
        xOf('#requestColumnsButton'),
        xOf('#requestPrev'),
        xOf('#requestNext'),
        xOf('.request-panel .page-size-control'),
        xOf('#requestCount'),
      ],
      reqGapBetweenColumnsAndPrev: Math.round(
        document.getElementById('requestPrev').getBoundingClientRect().left -
        document.getElementById('requestColumnsButton').getBoundingClientRect().right
      ),
      dimOrder: [
        xOf('#dimensionColumnsButton'),
        xOf('#dimensionPrev'),
        xOf('#dimensionNext'),
        xOf('.dimension-panel .page-size-control'),
        xOf('#groupCount'),
      ],
      reqCountLabel: document.querySelector('#requestCount .page-count-label')?.textContent || '',
      reqCountValue: document.getElementById('requestCountValue')?.textContent || '',
      dimCountLabel: document.querySelector('#groupCount .page-count-label')?.textContent || '',
      dimCountValue: document.getElementById('groupCountValue')?.textContent || '',
      reqPageSizeH: Math.round(document.getElementById('requestPageSize').getBoundingClientRect().height),
      reqCountBoxH: Math.round(document.getElementById('requestCountValue').getBoundingClientRect().height),
      exportHasCaret: Boolean(document.querySelector('#exportButton .export-caret')),
      rangeH: Math.round(document.getElementById('rangeButton').getBoundingClientRect().height),
      sourceH: Math.round(document.getElementById('sourceFilter').closest('.enhanced-select').getBoundingClientRect().height),
      modelH: Math.round(document.getElementById('modelFilter').closest('.enhanced-select').getBoundingClientRect().height),
      apiKeyH: Math.round(document.getElementById('apiKeyFilterButton').getBoundingClientRect().height),
      healthAligned: (() => {
        const track = document.querySelector('#healthPanel .health-track-wrap').getBoundingClientRect();
        const dots = document.querySelector('#healthRows .health-dots').getBoundingClientRect();
        return Math.abs(track.left - dots.left) <= 0.5 && Math.abs(track.right - dots.right) <= 0.5;
      })(),
    };
  });
  const isAscending = (arr) => arr.every((v, i) => v !== null && (i === 0 || arr[i - 1] < v));
  if (desktopToolbars.reqFilterLabels !== 0 || !desktopToolbars.reqSourceAria) {
    throw new Error(`request filters must drop visible prefix labels while preserving aria-label: ${JSON.stringify(desktopToolbars)}`);
  }
  if (!isAscending(desktopToolbars.reqOrder) || desktopToolbars.reqGapBetweenColumnsAndPrev > 40) {
    throw new Error(`desktop request toolbar order or spacing regression: ${JSON.stringify(desktopToolbars)}`);
  }
  if (!isAscending(desktopToolbars.dimOrder)) {
    throw new Error(`desktop dimension toolbar order regression: ${JSON.stringify(desktopToolbars)}`);
  }
  if (desktopToolbars.reqCountLabel !== '请求总数' || !/^\d+$/.test(desktopToolbars.reqCountValue) || Math.abs(desktopToolbars.reqPageSizeH - desktopToolbars.reqCountBoxH) > 1) {
    throw new Error(`single-page request count must render label + read-only box matching page-size height: ${JSON.stringify(desktopToolbars)}`);
  }
  if (desktopToolbars.dimCountLabel !== '分组总数' || !/^\d+$/.test(desktopToolbars.dimCountValue)) {
    throw new Error(`single-page dimension count must render label + read-only box: ${JSON.stringify(desktopToolbars)}`);
  }
  if (desktopToolbars.exportHasCaret) {
    throw new Error('export button must not render trailing caret icon');
  }
  if (Math.abs(desktopToolbars.apiKeyH - desktopToolbars.rangeH) > 1 || Math.abs(desktopToolbars.apiKeyH - desktopToolbars.sourceH) > 1 || Math.abs(desktopToolbars.apiKeyH - desktopToolbars.modelH) > 1) {
    throw new Error(`top filters must share unified height: ${JSON.stringify(desktopToolbars)}`);
  }
  if (!desktopToolbars.healthAligned) {
    throw new Error('desktop service health rows must share aligned track/dots left and right edges');
  }
  // Multi-page transition: setting rows-per-page to 1 when total > 1 must render the start-end / total range inside the same read-only box.
  await page.locator('#requestPageSize').fill('1');
  await page.locator('#requestPageSize').dispatchEvent('change');
  await page.waitForFunction(() => (document.getElementById('requestCountValue')?.textContent || '').includes(' / '), undefined, { timeout: 5000 });
  const multiPageRequestCount = await page.locator('#requestCountValue').textContent();
  if (!/^1–1 \/ \d+$/.test(multiPageRequestCount)) {
    throw new Error(`multi-page request count must render start–end / total inside read-only box: ${JSON.stringify(multiPageRequestCount)}`);
  }
  await page.locator('#requestPageSize').fill('100');
  await page.locator('#requestPageSize').dispatchEvent('change');
  await page.waitForFunction(() => !(document.getElementById('requestCountValue')?.textContent || '').includes(' / '), undefined, { timeout: 5000 });

  // Switch to mobile viewport (390x844): verify mobile analysis legend fade, full-scale bars, tooltip,
  // and mobile pricing card sheet with top safe offset and single-row buttons.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForTimeout(150);

  // Mobile request filters occupy one 3-column row and meta counts drop cleanly to the bottom line without overflow.
  const mobileToolbars = await page.evaluate(() => {
    const btnRect = (id) => document.getElementById(id).closest('.enhanced-select').querySelector('.enhanced-select-button').getBoundingClientRect();
    const s = btnRect('requestSourceFilter'), m = btnRect('requestModelFilter'), r = btnRect('requestResultFilter');
    const col = document.getElementById('requestColumnsButton').getBoundingClientRect();
    const count = document.getElementById('requestCount').getBoundingClientRect();
    const dCol = document.getElementById('dimensionColumnsButton').getBoundingClientRect();
    const dCount = document.getElementById('groupCount').getBoundingClientRect();
    return {
      filtersSameRow: Math.abs(s.top - m.top) <= 2 && Math.abs(m.top - r.top) <= 2,
      filtersOrdered: s.left < m.left && m.left < r.left && r.right <= 390,
      controlsBelowFilters: col.top > s.bottom,
      countBelowControls: count.top > col.bottom,
      dimCountBelowControls: dCount.top > dCol.bottom,
    };
  });
  if (!mobileToolbars.filtersSameRow || !mobileToolbars.filtersOrdered || !mobileToolbars.controlsBelowFilters || !mobileToolbars.countBelowControls || !mobileToolbars.dimCountBelowControls) {
    throw new Error(`mobile table toolbar layout regression: ${JSON.stringify(mobileToolbars)}`);
  }

  const mobileAnalysis = await page.evaluate(() => {
    const fade = document.querySelector('.series-key-fade');
    const svg = document.getElementById('analysisChart');
    const bars = Array.from(svg.querySelectorAll('.analysis-bar')).map((el) => Number(el.getAttribute('height') || 0));
    const svgRect = svg.getBoundingClientRect();
    return {
      fadeDisplay: fade ? getComputedStyle(fade).display : 'missing',
      barCount: bars.length,
      maxBar: bars.length ? Math.max(...bars) : 0,
      svgHeight: svgRect.height,
    };
  });
  if (mobileAnalysis.fadeDisplay === 'none' || mobileAnalysis.fadeDisplay === 'missing') {
    throw new Error(`mobile legend fade indicator must be rendered, got ${JSON.stringify(mobileAnalysis)}`);
  }
  if (mobileAnalysis.barCount < 1 || mobileAnalysis.maxBar <= mobileAnalysis.svgHeight * 0.5) {
    throw new Error(`mobile analysis bars must use 1:1 full scale, got ${JSON.stringify(mobileAnalysis)}`);
  }

  // Toggling Display Settings off/on (with a resize while hidden) must restore mobile legend fade.
  await page.locator('#displaySettingsButton').click();
  await page.locator('#displaySettingsMenu').waitFor({ state: 'visible' });
  await page.locator('#displaySectionAnalysis').uncheck();
  await page.evaluate(() => window.dispatchEvent(new Event('resize')));
  await page.locator('#displaySectionAnalysis').check();
  await page.locator('#displaySettingsButton').click();
  await page.waitForFunction(() => document.getElementById('displaySettingsMenu').hidden);
  await page.waitForTimeout(150);
  const fadeAfterToggle = await page.evaluate(() => {
    const wrap = document.querySelector('.series-key-wrap');
    const fade = wrap.querySelector('.series-key-fade');
    return {
      isScrolledEnd: wrap.classList.contains('is-scrolled-end'),
      opacity: getComputedStyle(fade).opacity,
    };
  });
  if (fadeAfterToggle.isScrolledEnd || fadeAfterToggle.opacity !== '1') {
    throw new Error(`mobile legend fade must recover after re-enabling Tokens analysis: ${JSON.stringify(fadeAfterToggle)}`);
  }

  await page.locator('#analysisHitLayer .bar-hit').first().focus();
  await page.waitForFunction(() => document.getElementById('tooltip').classList.contains('visible'));

  // Verify dashboard info-tips (throughput, health, analysis, zoom, request table, dimension table, date range) stay visible and clamped on 390px viewports.
  for (const id of ['throughputInfoTip', 'healthInfoTip', 'analysisInfoTip', 'analysisZoomTip', 'requestTableInfoTip', 'dimensionTableInfoTip']) {
    await page.locator('#' + id).scrollIntoViewIfNeeded();
    await page.locator('#' + id).click();
    await page.waitForSelector('.info-tip-bubble', { state: 'visible' });
    const box = await page.evaluate(() => {
      const b = document.querySelector('.info-tip-bubble');
      const r = b ? b.getBoundingClientRect() : null;
      return r ? { left: r.left, right: r.right, text: b.textContent } : null;
    });
    if (!box || box.left < 7 || box.right > 383 || !box.text.trim()) {
      throw new Error(`390px info-tip ${id} out of bounds or empty: ${JSON.stringify(box)}`);
    }
    await page.keyboard.press('Escape');
  }
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.locator('#rangeButton').click();
  await page.waitForFunction(() => document.getElementById('dateRangePopover').classList.contains('is-open'));
  await page.locator('#rangeEndInfoTip').click();
  await page.waitForSelector('.info-tip-bubble', { state: 'visible' });
  // A deferred scroll event on #dateRangePopover after clicking #rangeEndInfoTip must keep the pinned bubble open while the trigger remains visible, so Escape closes only the bubble.
  await page.evaluate(() => {
    const pop = document.getElementById('dateRangePopover');
    if (pop) pop.dispatchEvent(new Event('scroll'));
  });
  if ((await page.locator('.info-tip-bubble').count()) !== 1) {
    throw new Error('pinned #rangeEndInfoTip bubble closed prematurely on in-bounds popover scroll');
  }
  await page.keyboard.press('Escape');
  await page.waitForFunction(() => document.querySelectorAll('.info-tip-bubble').length === 0 && !document.getElementById('dateRangePopover').hidden, undefined, { timeout: 2000 });
  await page.locator('#cancelDateRange').click();

  const mobileShellBefore = await page.evaluate(() => {
    const r = document.querySelector('.shell').getBoundingClientRect();
    return { left: r.left, width: r.width };
  });
  await page.locator('#pricingButton').click();
  await page.waitForFunction(() => document.getElementById('pricingDialog') && document.getElementById('pricingDialog').open);
  const mobilePricing = await page.evaluate(() => {
    const dlg = document.getElementById('pricingDialog').getBoundingClientRect();
    const shell = document.querySelector('.shell').getBoundingClientRect();
    const tableScroll = document.querySelector('#pricingDialog .price-table-scroll');
    const syncBtn = document.getElementById('syncPrices').getBoundingClientRect();
    const addBtn = document.getElementById('addPriceEntry').getBoundingClientRect();
    const cards = Array.from(document.querySelectorAll('#priceCardList .price-card'));
    return {
      dialogTop: dlg.top,
      shellLeft: shell.left,
      shellWidth: shell.width,
      searchFontSize: getComputedStyle(document.getElementById('priceSearch')).fontSize,
      tableVisible: tableScroll ? getComputedStyle(tableScroll).display !== 'none' : true,
      cardCount: cards.length,
      cardActionsPresent: cards.every((c) => c.querySelector('.price-edit-link') && c.querySelector('.restore-price') && c.querySelector('.remove-model-price')),
      buttonsSameRow: Math.abs(syncBtn.top - addBtn.top) <= 2,
      addRight: addBtn.right,
    };
  });
  if (Math.abs(mobilePricing.shellLeft - mobileShellBefore.left) > 0.01 || Math.abs(mobilePricing.shellWidth - mobileShellBefore.width) > 0.01) {
    throw new Error(`mobile pricing modal shifted shell layout: before=${JSON.stringify(mobileShellBefore)} open=${JSON.stringify(mobilePricing)}`);
  }
  if (mobilePricing.searchFontSize !== '16px') {
    throw new Error(`mobile #priceSearch must use 16px font-size to prevent mobile auto-zoom, got ${mobilePricing.searchFontSize}`);
  }
  if (mobilePricing.dialogTop < 72 || mobilePricing.tableVisible || mobilePricing.cardCount < 1 || !mobilePricing.cardActionsPresent) {
    throw new Error(`mobile pricing card sheet regression: ${JSON.stringify(mobilePricing)}`);
  }
  if (!mobilePricing.buttonsSameRow || mobilePricing.addRight > 390) {
    throw new Error(`mobile pricing toolbar actions wrapped or overflowed: ${JSON.stringify(mobilePricing)}`);
  }
  // Verify mobile service-health rows keep aligned track and dot-grid edges via subgrid.
  const mobileHealthAligned = await page.evaluate(() => {
    const track = document.querySelector('#healthPanel .health-track-wrap').getBoundingClientRect();
    const dots = document.querySelector('#healthRows .health-dots').getBoundingClientRect();
    return Math.abs(track.left - dots.left) <= 0.5 && Math.abs(track.right - dots.right) <= 0.5;
  });
  if (!mobileHealthAligned) {
    throw new Error('mobile service health rows must align track and dots edges');
  }
  // Verify #pricingLockInfoTip opens below its trigger on mobile so it stays clear of top host floating controls.
  await page.locator('#pricingLockInfoTip').click();
  await page.waitForSelector('.info-tip-bubble', { state: 'visible' });
  const mobileLockTip = await page.evaluate(() => {
    const dlg = document.getElementById('pricingDialog').getBoundingClientRect();
    const trigger = document.getElementById('pricingLockInfoTip').getBoundingClientRect();
    const bubble = document.querySelector('.info-tip-bubble');
    const bRect = bubble.getBoundingClientRect();
    return {
      placement: bubble.dataset.placement,
      belowTrigger: bRect.top >= trigger.bottom,
      belowDialogTop: bRect.top >= dlg.top,
    };
  });
  if (mobileLockTip.placement !== 'bottom' || !mobileLockTip.belowTrigger || !mobileLockTip.belowDialogTop) {
    throw new Error(`mobile #pricingLockInfoTip must open below trigger and stay clear of top offset: ${JSON.stringify(mobileLockTip)}`);
  }
  await page.keyboard.press('Escape');
  await page.waitForFunction(() => document.querySelectorAll('.info-tip-bubble').length === 0, undefined, { timeout: 2000 });

  // Mobile pricing tags must collapse into a single nowrap scrollable row in exact order, hiding #missingPriceStatus when no prices are missing and #lastSyncSummaryStatus when last_sync is null.
  const readMobileTags = () => page.evaluate(() => {
    const strip = document.querySelector('#pricingDialog .pricing-tags');
    const stripStyle = getComputedStyle(strip);
    const ids = ['priceRevision', 'priceCoverageStatus', 'lastSyncStatus', 'lastSaveStatus'];
    const rects = ids.map((id) => ({ id, rect: document.getElementById(id).getBoundingClientRect() }));
    const missingEl = document.getElementById('missingPriceStatus');
    const syncSummaryEl = document.getElementById('lastSyncSummaryStatus');
    return {
      overflowX: stripStyle.overflowX,
      flexWrap: stripStyle.flexWrap,
      scrollWidth: strip.scrollWidth,
      clientWidth: strip.clientWidth,
      rects,
      missingHidden: missingEl.hidden && getComputedStyle(missingEl).display === 'none',
      syncSummaryHidden: syncSummaryEl.hidden && getComputedStyle(syncSummaryEl).display === 'none',
    };
  });
  const mobileTags = await readMobileTags();
  if (!mobileTags.missingHidden || !mobileTags.syncSummaryHidden) {
    throw new Error(`#missingPriceStatus and #lastSyncSummaryStatus must be hidden when absent: ${JSON.stringify(mobileTags)}`);
  }
  const baseTop = mobileTags.rects[0].rect.top;
  for (let i = 0; i < mobileTags.rects.length; i++) {
    if (Math.abs(mobileTags.rects[i].rect.top - baseTop) > 2) {
      throw new Error(`mobile pricing tags must stay on a single row: ${JSON.stringify(mobileTags.rects)}`);
    }
    if (i > 0 && mobileTags.rects[i].rect.left <= mobileTags.rects[i - 1].rect.left) {
      throw new Error(`mobile pricing tags order mismatch: ${JSON.stringify(mobileTags.rects)}`);
    }
  }
  if (mobileTags.overflowX !== 'auto' || mobileTags.flexWrap !== 'nowrap') {
    throw new Error(`mobile pricing tags row must stay nowrap with overflow-x auto: ${JSON.stringify(mobileTags)}`);
  }
  // At 300px, the 4 chips overflow even narrower Linux fonts, letting us assert horizontal scroll regardless of host font metrics.
  let narrowScrollTags;
  try {
    await page.setViewportSize({ width: 300, height: 844 });
    narrowScrollTags = await page.evaluate(() => {
      const strip = document.querySelector('#pricingDialog .pricing-tags');
      strip.scrollLeft = 40;
      const ids = ['priceRevision', 'priceCoverageStatus', 'lastSyncStatus', 'lastSaveStatus'];
      const rects = ids.map((id) => ({ id, top: document.getElementById(id).getBoundingClientRect().top }));
      return {
        scrollWidth: strip.scrollWidth,
        clientWidth: strip.clientWidth,
        scrollLeft: strip.scrollLeft,
        rects,
      };
    });
  } finally {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.waitForTimeout(80);
  }
  const narrowBaseTop = narrowScrollTags.rects[0].top;
  if (
    narrowScrollTags.scrollWidth <= narrowScrollTags.clientWidth ||
    narrowScrollTags.scrollLeft <= 0 ||
    narrowScrollTags.rects.some((r) => Math.abs(r.top - narrowBaseTop) > 2)
  ) {
    throw new Error(`mobile pricing tags row must scroll horizontally without wrapping when constrained: ${JSON.stringify(narrowScrollTags)}`);
  }

  // Verify mobile .price-card-btn.danger (enabled custom card & disabled reference card) and modal button.control.danger hover contrast across light, white, and dark themes.
  const checkContrastInPage = async (selector, doHover) => {
    if (doHover) {
      await page.locator(selector).hover({ force: true });
      await page.waitForTimeout(220);
    }
    return page.evaluate((sel) => {
      const el = document.querySelector(sel);
      if (!el) return null;
      const s = getComputedStyle(el);
      const canvas = document.createElement('canvas');
      canvas.width = 1;
      canvas.height = 1;
      const ctx2d = canvas.getContext('2d', { willReadFrequently: true });
      const parse = (str) => {
        ctx2d.clearRect(0, 0, 1, 1);
        ctx2d.fillStyle = '#000000';
        ctx2d.fillStyle = String(str || '');
        ctx2d.fillRect(0, 0, 1, 1);
        const [r, g, b, a] = ctx2d.getImageData(0, 0, 1, 1).data;
        return { r, g, b, a: a / 255 };
      };
      const comp = (fg, bg) => {
        const a = fg.a + bg.a * (1 - fg.a);
        return a === 0 ? { r: 0, g: 0, b: 0, a: 0 } : { r: (fg.r * fg.a + bg.r * bg.a * (1 - fg.a)) / a, g: (fg.g * fg.a + bg.g * bg.a * (1 - fg.a)) / a, b: (fg.b * fg.a + bg.b * bg.a * (1 - fg.a)) / a, a };
      };
      const lum = ({ r, g, b }) => {
        const f = (c) => { const v = c / 255; return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4); };
        return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b);
      };
      const chain = [];
      for (let cur = el; cur && cur.nodeType === 1; cur = cur.parentElement) chain.push(getComputedStyle(cur).backgroundColor);
      let effBg = { r: 255, g: 255, b: 255, a: 1 };
      for (let i = chain.length - 1; i >= 0; i--) effBg = comp(parse(chain[i]), effBg);
      const fg = parse(s.color);
      const effFg = comp({ ...fg, a: fg.a * parseFloat(s.opacity) }, effBg);
      const l1 = lum(effFg), l2 = lum(effBg);
      return { color: s.color, bg: s.backgroundColor, ratio: +((Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05)).toFixed(2) };
    }, selector);
  };
  for (const theme of ['light', 'white', 'dark']) {
    await page.evaluate((th) => {
      if (th === 'light') document.documentElement.removeAttribute('data-theme');
      else document.documentElement.setAttribute('data-theme', th);
    }, theme);
    await page.waitForTimeout(220);
    const enabledCardDanger = await checkContrastInPage('#priceCardList .price-card[data-model="pricing-browser-model"] .remove-model-price', false);
    const disabledCardPair = await page.evaluate(() => {
      const card = document.querySelector('#priceCardList .price-card[data-model="anthropic/claude-ref"]');
      if (!card) return null;
      return {
        restoreBg: getComputedStyle(card.querySelector('.restore-price')).backgroundColor,
        removeBg: getComputedStyle(card.querySelector('.remove-model-price')).backgroundColor,
      };
    });
    if (!enabledCardDanger || enabledCardDanger.ratio < 3.4) {
      throw new Error(`mobile enabled .price-card-btn.danger low contrast in ${theme}: ${JSON.stringify(enabledCardDanger)}`);
    }
    if (!disabledCardPair || disabledCardPair.removeBg !== disabledCardPair.restoreBg) {
      throw new Error(`mobile disabled .price-card-btn.danger must match neutral disabled background in ${theme}: ${JSON.stringify(disabledCardPair)}`);
    }
    // Open delete confirm dialog to verify button.control.danger contrast on normal & hover.
    await page.locator('#priceCardList .price-card[data-model="pricing-browser-model"] .remove-model-price').click();
    await page.waitForFunction(() => document.getElementById('priceConfirmDialog') && document.getElementById('priceConfirmDialog').open);
    const confirmNorm = await checkContrastInPage('#priceConfirmOk', false);
    const confirmHover = await checkContrastInPage('#priceConfirmOk', true);
    await page.locator('#priceConfirmCancel').click();
    await page.waitForFunction(() => !document.getElementById('priceConfirmDialog').open);
    if (!confirmNorm || confirmNorm.ratio < 3.3 || !confirmHover || confirmHover.ratio < 4.0) {
      throw new Error(`button.control.danger contrast regression in ${theme}: norm=${JSON.stringify(confirmNorm)} hover=${JSON.stringify(confirmHover)}`);
    }
  }
  await page.evaluate(() => document.documentElement.removeAttribute('data-theme'));
  await page.waitForTimeout(220);

  // Mobile tiered pricing fields in #priceEditDialog must scroll horizontally without expanding the dialog.
  await page.locator('#addPriceEntry').click();
  await page.waitForFunction(() => document.getElementById('priceEditDialog') && document.getElementById('priceEditDialog').open);
  await page.locator('#priceEditTiersEnabled').check();
  await page.locator('#priceEditAddTier').click();
  const mobileTierScroll = await page.evaluate(() => {
    const dlg = document.getElementById('priceEditDialog');
    const fields = document.getElementById('priceEditTierFields');
    const tierBox = document.getElementById('priceEditTiersEnabled');
    const tierBoxRect = tierBox.getBoundingClientRect();
    const tierBoxStyle = getComputedStyle(tierBox);
    return {
      dlgScrollW: dlg.scrollWidth,
      dlgClientW: dlg.clientWidth,
      modelFontSize: getComputedStyle(document.getElementById('priceEditModel')).fontSize,
      overflowX: getComputedStyle(fields).overflowX,
      fieldsScrollW: fields.scrollWidth,
      fieldsClientW: fields.clientWidth,
      tierBoxWidth: tierBoxRect.width,
      tierBoxHeight: tierBoxRect.height,
      tierBoxMarginLeft: tierBoxStyle.marginLeft,
    };
  });
  if (Math.abs(mobileTierScroll.tierBoxWidth - 14) > 0.5 || Math.abs(mobileTierScroll.tierBoxHeight - 14) > 0.5 || mobileTierScroll.tierBoxMarginLeft !== '0px') {
    throw new Error(`mobile #priceEditTiersEnabled checkbox must stay compact 14x14 with zero margin: ${JSON.stringify(mobileTierScroll)}`);
  }
  if (mobileTierScroll.modelFontSize !== '16px') {
    throw new Error(`mobile #priceEditModel must use 16px font-size to prevent mobile auto-zoom, got ${mobileTierScroll.modelFontSize}`);
  }
  if (mobileTierScroll.dlgScrollW > mobileTierScroll.dlgClientW + 1 || mobileTierScroll.overflowX !== 'auto' || mobileTierScroll.fieldsScrollW <= mobileTierScroll.fieldsClientW) {
    throw new Error(`mobile tiered pricing fields must scroll horizontally inside #priceEditDialog: ${JSON.stringify(mobileTierScroll)}`);
  }
  await page.locator('#priceEditCancel').click();
  await page.waitForFunction(() => !document.getElementById('priceEditDialog').open);
  await page.locator('#cancelPricing').click();
  await page.waitForFunction(() => !document.getElementById('pricingDialog').open);
  const mobileShellAfter = await page.evaluate(() => {
    const r = document.querySelector('.shell').getBoundingClientRect();
    return {
      left: r.left,
      width: r.width,
      gapVar: document.documentElement.style.getPropertyValue('--modal-scrollbar-gap'),
    };
  });
  if (Math.abs(mobileShellAfter.left - mobileShellBefore.left) > 0.01 || Math.abs(mobileShellAfter.width - mobileShellBefore.width) > 0.01 || mobileShellAfter.gapVar) {
    throw new Error(`closing mobile pricing modal must restore shell layout without residual gap: ${JSON.stringify(mobileShellAfter)}`);
  }

  // Short-height wide viewport (mobile landscape 844x390): .dialog-body must scroll vertically so footer actions remain reachable,
  // and re-opening #pricingDialog mid-close must cancel the pending close timer cleanly.
  await page.setViewportSize({ width: 844, height: 390 });
  await page.waitForTimeout(80);
  await page.locator('#pricingButton').click();
  await page.waitForFunction(() => document.getElementById('pricingDialog').open && document.getElementById('pricingDialog').classList.contains('is-open'));
  const landscapeScroll = await page.evaluate(() => ({
    bodyOverflowY: getComputedStyle(document.querySelector('#pricingDialog .dialog-body')).overflowY,
    bodyRadius: getComputedStyle(document.querySelector('#pricingDialog .dialog-body')).borderRadius,
    dialogTransform: getComputedStyle(document.getElementById('pricingDialog')).transform,
  }));
  if (landscapeScroll.bodyOverflowY !== 'auto' || landscapeScroll.bodyRadius !== '13px' || landscapeScroll.dialogTransform !== 'none') {
    throw new Error(`short-height wide pricing dialog must scroll inside rounded .dialog-body with transform-free outer dialog: ${JSON.stringify(landscapeScroll)}`);
  }
  await page.locator('#pricingTabSyncBtn').click();
  const landscapeSyncOverflow = await page.evaluate(() => {
    const body = document.querySelector('#pricingDialog .dialog-body');
    const tab = document.getElementById('pricingTabSync');
    const st = getComputedStyle(tab);
    return {
      overflowX: st.overflowX,
      overflowY: st.overflowY,
      bodyOverflowX: body.scrollWidth - body.clientWidth,
    };
  });
  if (landscapeSyncOverflow.overflowX !== 'visible' || landscapeSyncOverflow.overflowY !== 'visible' || landscapeSyncOverflow.bodyOverflowX > 0) {
    throw new Error(`short-height wide #pricingTabSync must un-constrain overflow to visible without horizontal overflow: ${JSON.stringify(landscapeSyncOverflow)}`);
  }
  await page.locator('#pricingTabListBtn').click();
  await page.evaluate(() => { document.getElementById('cancelPricing').click(); });
  await page.waitForTimeout(20);
  await page.evaluate(() => { document.getElementById('pricingButton').click(); });
  await page.waitForTimeout(300);
  const reopenDuringClose = await page.evaluate(() => {
    const dlg = document.getElementById('pricingDialog');
    return { open: dlg.open, isOpen: dlg.classList.contains('is-open'), isClosing: dlg.classList.contains('is-closing') };
  });
  if (!reopenDuringClose.open || !reopenDuringClose.isOpen || reopenDuringClose.isClosing) {
    throw new Error(`re-opening #pricingDialog during closing animation must stay open cleanly: ${JSON.stringify(reopenDuringClose)}`);
  }
  await page.locator('#cancelPricing').click();
  await page.waitForFunction(() => !document.getElementById('pricingDialog').open);

  // Stale background GET /prices from fetchLatestPriceBook must not overwrite a newer price book loaded by reloadPricesAndCosts.
  await page.setViewportSize({ width: 1280, height: 900 });
  let releaseStalePrices = null;
  let staleHeld = null;
  let staleFulfilled = null;
  const staleHeldPromise = new Promise((resolve) => { staleHeld = resolve; });
  const staleFulfilledPromise = new Promise((resolve) => { staleFulfilled = resolve; });
  let holdFirstGet = true;
  await page.route('**/prices', async (route) => {
    if (route.request().method() === 'GET' && holdFirstGet) {
      holdFirstGet = false;
      staleHeld();
      await new Promise((resolve) => { releaseStalePrices = resolve; });
      try {
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({ prices: {}, revision: 2, sync_settings: { provider_priority: ['openai'], ignored_suffixes: ['-thinking'], mappings: [] }, last_sync: null }),
        });
      } finally {
        staleFulfilled();
      }
      return;
    }
    await route.continue();
  });
  try {
    await page.locator('#refreshButton').click();
    await staleHeldPromise;
    await page.locator('#pricingButton').click();
    await page.waitForFunction(() => document.getElementById('pricingDialog').open && document.getElementById('pricingDialog').classList.contains('is-open'));
    const savePutDone = page.waitForResponse((res) => new URL(res.url()).pathname === `${managementBase}/prices` && res.request().method() === 'PUT');
    await page.locator('#saveSyncSettings').click();
    await savePutDone;
    await page.waitForFunction(() => !document.getElementById('saveSyncSettings').disabled, undefined, { timeout: 5000 });
    const revAfterSave = await page.locator('#priceRevision').textContent();
    releaseStalePrices();
    await staleFulfilledPromise;
    await page.waitForTimeout(250);
    const revAfterStale = await page.locator('#priceRevision').textContent();
    if (revAfterStale !== revAfterSave || /#2\b/.test(revAfterStale)) {
      throw new Error(`stale GET /prices overwrote saved revision: afterSave=${revAfterSave} afterStale=${revAfterStale}`);
    }
    await page.locator('#cancelPricing').click();
    await page.waitForFunction(() => !document.getElementById('pricingDialog').open);
  } finally {
    if (releaseStalePrices) {
      releaseStalePrices();
      await staleFulfilledPromise;
    }
    await page.unroute('**/prices');
  }

  // Editing an existing tiered model must prefill tier threshold inputs and save cleanly; background refreshes with an unchanged price book must preserve #priceList focus/DOM.
  await page.locator('#pricingButton').click();
  await page.waitForFunction(() => document.getElementById('pricingDialog').open && document.getElementById('pricingDialog').classList.contains('is-open'));
  const unchangedPricesGet = page.waitForResponse((res) => new URL(res.url()).pathname === `${managementBase}/prices` && res.request().method() === 'GET');
  await page.evaluate(() => {
    const btn = document.querySelector('#priceList tr[data-model="未标记模型"] .price-edit-link');
    if (!btn) throw new Error('missing tiered model edit button');
    window.__focusedPriceBtn = btn;
    btn.focus();
  });
  await page.evaluate(() => document.getElementById('refreshButton').click());
  await unchangedPricesGet;
  await page.waitForTimeout(120);
  const keptFocus = await page.evaluate(() => document.activeElement === window.__focusedPriceBtn && window.__focusedPriceBtn.isConnected);
  if (!keptFocus) {
    throw new Error('unchanged background price book poll must not rebuild #priceList DOM or steal button focus');
  }
  await page.locator('#priceList tr[data-model="未标记模型"] .price-edit-link').click();
  await page.waitForFunction(() => document.getElementById('priceEditDialog').open);
  const prefilledThreshold = await page.locator('#priceEditTierRows .tier-threshold').first().inputValue();
  if (prefilledThreshold !== '200000') {
    throw new Error(`tiered price editor must prefill threshold=200000, got ${JSON.stringify(prefilledThreshold)}`);
  }
  const tierPutDone = page.waitForResponse((res) => new URL(res.url()).pathname === `${managementBase}/prices` && res.request().method() === 'PUT');
  await page.locator('#priceEditSave').click();
  await tierPutDone;
  await page.waitForFunction(() => !document.getElementById('priceEditDialog').open);
  const tierError = await page.locator('#priceEditError').textContent();
  if (tierError) {
    throw new Error(`saving tiered model with prefilled threshold should succeed cleanly, got error ${JSON.stringify(tierError)}`);
  }
  await page.locator('#cancelPricing').click();
  await page.waitForFunction(() => !document.getElementById('pricingDialog').open);

  // Verify live computed focus styles outside the modal: single-layer ring on #requestPageSize
  // and non-inset outward focus ring on header sort buttons.
  await page.locator('#requestPageSize').click();
  await page.waitForTimeout(260);
  const liveFocusStyles = await page.evaluate(() => {
    const pageSize = document.getElementById('requestPageSize');
    const psSt = getComputedStyle(pageSize);
    return {
      activeId: document.activeElement?.id,
      pageSizeOutline: psSt.outlineStyle,
      pageSizeShadow: psSt.boxShadow,
    };
  });
  await page.locator('#requestHeaders .request-sort-button').first().focus();
  await page.keyboard.press('Tab');
  await page.keyboard.press('Shift+Tab');
  await page.waitForTimeout(260);
  const liveSortFocus = await page.evaluate(() => {
    const sortBtn = document.querySelector('#requestHeaders .request-sort-button');
    const st = getComputedStyle(sortBtn);
    return {
      matchesFocusVisible: sortBtn.matches(':focus-visible'),
      outlineStyle: st.outlineStyle,
      boxShadow: st.boxShadow,
    };
  });
  if (
    liveFocusStyles.activeId !== 'requestPageSize' ||
    liveFocusStyles.pageSizeOutline !== 'none' ||
    liveFocusStyles.pageSizeShadow === 'none' ||
    !liveSortFocus.matchesFocusVisible ||
    liveSortFocus.outlineStyle !== 'none' ||
    liveSortFocus.boxShadow === 'none' ||
    liveSortFocus.boxShadow.includes('inset')
  ) {
    throw new Error(`live focus-ring verification failed: ${JSON.stringify({ liveFocusStyles, liveSortFocus })}`);
  }

  // Malformed timestamp strings must render fallback placeholder without throwing RangeError from Intl.DateTimeFormat.
  await page.route('**/stats/initial**', async (route) => {
    const res = await route.fetch();
    const json = await res.json();
    json.last_used = 'not-a-timestamp';
    await route.fulfill({ response: res, json });
  });
  try {
    const badDateInitial = page.waitForResponse((res) => new URL(res.url()).pathname === `${managementBase}/stats/initial`);
    await page.locator('#refreshButton').click();
    await badDateInitial;
    await page.waitForTimeout(100);
    const statusWithBadDate = await page.locator('#status').textContent();
    if (!statusWithBadDate.includes('最近调用：—')) {
      throw new Error(`malformed last_used timestamp should fall back to placeholder cleanly, got ${JSON.stringify(statusWithBadDate)}`);
    }
  } finally {
    await page.unroute('**/stats/initial**');
  }

  if (pageErrors.length) {
    throw new Error(`page errors: ${pageErrors.join(' | ')}`);
  }
} finally {
  if (holdNextGetPricesGate) {
    holdNextGetPricesGate.resolve();
    holdNextGetPricesGate = null;
  }
  await browser.close();
  host.close();
}
