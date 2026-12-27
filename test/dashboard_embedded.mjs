import { createServer } from 'node:http';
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
      const mobile = url.searchParams.get('mobile') === '1';
      const frameStyle = mobile
        ? 'width:100vw;height:100dvh;border:0;display:block'
        : 'width:1200px;height:800px;border:0';
      response.writeHead(200, { 'content-type': 'text/html; charset=utf-8' });
      response.end(`<!doctype html>
<html lang="zh-TW" data-theme="white">
<head><meta charset="utf-8">${mobile ? '<meta name="viewport" content="width=device-width,initial-scale=1">' : ''}<style>:root{--bg-secondary:${PARENT_BACKGROUND}}${mobile ? 'body{margin:0}' : ''}</style></head>
<body><iframe id="dash" src="${embed}" style="${frameStyle}"></iframe></body>
</html>`);
      return true;
    }
    return false;
  },
});
const dashboardURL = await host.ready;
const origin = new URL(dashboardURL).origin;
const parentURL = `${origin}/parent?embed=${encodeURIComponent(dashboardURL)}`;
const browser = await chromium.launch({
  executablePath: chromePath,
  headless: true,
  ignoreDefaultArgs: ['--hide-scrollbars'],
});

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
      groupCountLabel: document.querySelector('#groupCount .page-count-label')?.textContent,
      groupCountValue: document.getElementById('groupCountValue')?.textContent,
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
    const wantGroupLabel = catalog['model.totalGroups'];
    if (snapshot.groupCountLabel !== wantGroupLabel || snapshot.groupCountValue !== '1') {
      throw new Error(`[${code}] group count = ${JSON.stringify({ label: snapshot.groupCountLabel, value: snapshot.groupCountValue })}, want label ${JSON.stringify(wantGroupLabel)} and value "1"`);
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

  // An open info-tip bubble must follow live host language switches.
  await dashFrame().locator('#healthInfoTip').click();
  await dashFrame().waitForSelector('.info-tip-bubble', { state: 'visible' });
  await page.evaluate(() => { document.documentElement.lang = 'en'; });
  await dashFrame().waitForFunction((want) => {
    const bubble = document.querySelector('.info-tip-bubble');
    return bubble && bubble.textContent === want;
  }, catalogs.en['health.subtitle'], { timeout: 5000 });
  await dashFrame().locator('#healthInfoTip').click();
  if ((await dashFrame().locator('.info-tip-bubble').count()) !== 0) {
    throw new Error('clicking open info-tip trigger did not toggle it closed');
  }
  await page.evaluate(() => { document.documentElement.lang = 'zh-CN'; });
  await dashFrame().waitForFunction((want) => document.querySelector('#pricingButton .button-label')?.textContent === want, catalogs['zh-CN']['button.pricing'], { timeout: 5000 });

  // Embedded iframe modal layout stability (desktop + nested dialog + Escape close):
  // the iframe owns an 8px custom scrollbar; opening and closing #pricingDialog or a
  // nested modal must keep .shell width/left exact (0px reflow) and clear --modal-scrollbar-gap.
  async function assertIframeModalStability(frame, pageRef, label, expectCoarseTouch) {
    const readMetrics = () => frame.evaluate(() => {
      const shell = document.querySelector('.shell').getBoundingClientRect();
      return {
        innerW: window.innerWidth,
        clientW: document.documentElement.clientWidth,
        scrollH: document.documentElement.scrollHeight,
        shellLeft: shell.left,
        shellWidth: shell.width,
        gapVar: document.documentElement.style.getPropertyValue('--modal-scrollbar-gap'),
        activeId: document.activeElement ? document.activeElement.id : '',
        searchFontSize: getComputedStyle(document.getElementById('priceSearch')).fontSize,
        editModelFontSize: getComputedStyle(document.getElementById('priceEditModel')).fontSize,
      };
    });
    const before = await readMetrics();
    if (before.innerW <= before.clientW) {
      throw new Error(`[${label}] expected iframe to have layout scrollbar before modal test: ${JSON.stringify(before)}`);
    }
    const expectedGap = `${before.innerW - before.clientW}px`;
    await frame.locator('#pricingButton').click();
    await frame.waitForFunction(() => document.getElementById('pricingDialog').open && document.getElementById('pricingDialog').classList.contains('is-open'));
    const open = await readMetrics();
    if (Math.abs(open.shellWidth - before.shellWidth) > 0.01 || Math.abs(open.shellLeft - before.shellLeft) > 0.01 || open.gapVar !== expectedGap) {
      throw new Error(`[${label}] opening pricing modal caused layout shift: before=${JSON.stringify(before)} open=${JSON.stringify(open)}`);
    }
    if (expectCoarseTouch) {
      if (open.activeId === 'priceSearch') {
        throw new Error(`[${label}] coarse touch viewport must not auto-focus #priceSearch on modal open`);
      }
      if (open.searchFontSize !== '16px') {
        throw new Error(`[${label}] mobile iframe #priceSearch fontSize = ${open.searchFontSize}, want 16px`);
      }
    } else if (open.activeId !== 'priceSearch') {
      throw new Error(`[${label}] desktop pricing modal must still auto-focus #priceSearch, got ${open.activeId}`);
    }
    // Open nested #priceEditDialog and close it; parent gap compensation must remain active.
    await frame.locator('#addPriceEntry').click();
    await frame.waitForFunction(() => document.getElementById('priceEditDialog').open);
    const nested = await readMetrics();
    if (Math.abs(nested.shellWidth - before.shellWidth) > 0.01 || Math.abs(nested.shellLeft - before.shellLeft) > 0.01 || nested.gapVar !== expectedGap) {
      throw new Error(`[${label}] nested pricing edit modal changed gap or layout: ${JSON.stringify(nested)}`);
    }
    if (expectCoarseTouch && nested.editModelFontSize !== '16px') {
      throw new Error(`[${label}] mobile iframe #priceEditModel fontSize = ${nested.editModelFontSize}, want 16px`);
    }
    await frame.locator('#priceEditCancel').click();
    await frame.waitForFunction(() => !document.getElementById('priceEditDialog').open);
    const afterNested = await readMetrics();
    if (afterNested.gapVar !== expectedGap || Math.abs(afterNested.shellWidth - before.shellWidth) > 0.01) {
      throw new Error(`[${label}] closing nested modal must preserve outer gap compensation: ${JSON.stringify(afterNested)}`);
    }
    await pageRef.keyboard.press('Escape');
    await frame.waitForFunction(() => !document.getElementById('pricingDialog').open);
    const afterClose = await readMetrics();
    if (Math.abs(afterClose.shellWidth - before.shellWidth) > 0.01 || Math.abs(afterClose.shellLeft - before.shellLeft) > 0.01 || afterClose.gapVar !== '') {
      throw new Error(`[${label}] closing pricing modal caused layout shift or left residual gap: ${JSON.stringify(afterClose)}`);
    }
  }

  await assertIframeModalStability(dashFrame(), page, 'desktop-iframe', false);

  const mobileContext = await browser.newContext({
    locale: 'zh-CN',
    timezoneId: 'UTC',
    viewport: { width: 390, height: 844 },
    deviceScaleFactor: 3,
    isMobile: true,
    hasTouch: true,
  });
  try {
    const mobilePage = await mobileContext.newPage();
    mobilePage.on('pageerror', (error) => pageErrors.push(String(error.stack || error).slice(0, 500)));
    mobilePage.on('console', (msg) => {
      if (msg.type() === 'error') pageErrors.push('mobile-console@' + (msg.location()?.url || '') + ':' + (msg.location()?.lineNumber ?? 0) + ' ' + msg.text().slice(0, 300));
    });
    await mobilePage.clock.install({ time: new Date('2026-08-23T12:00:00.000Z') });
    await mobilePage.goto(`${parentURL}&mobile=1`, { waitUntil: 'domcontentloaded' });
    const mobileFrame = () => mobilePage.frames().find((frame) => frame !== mobilePage.mainFrame());
    await mobilePage.frameLocator('#dash').locator('#authView').waitFor({ state: 'visible' });
    await authenticate(mobilePage, { managementBase: host.managementBase, key: GOOD_KEY, frame: mobileFrame() });
    await assertIframeModalStability(mobileFrame(), mobilePage, 'mobile-touch-iframe', true);

    // Touch mobile info-tip assertions: static #healthPanel and .dimension-panel keep no subtitle nodes,
    // tapping #healthInfoTip and #dimensionTableInfoTip opens viewport-clamped bubbles, and tapping a
    // sync-field info-tip does not focus its textarea.
    const mFrame = mobileFrame();
    const removedSubtitles = await mFrame.evaluate(() => ({
      healthScope: document.getElementById('healthScope'),
      tableSubtitle: document.getElementById('tableSubtitle'),
    }));
    if (removedSubtitles.healthScope !== null || removedSubtitles.tableSubtitle !== null) {
      throw new Error(`static panels must not render #healthScope or #tableSubtitle: ${JSON.stringify(removedSubtitles)}`);
    }
    for (const tipId of ['healthInfoTip', 'dimensionTableInfoTip']) {
      await mFrame.locator('#' + tipId).scrollIntoViewIfNeeded();
      await mFrame.locator('#' + tipId).tap();
      await mFrame.waitForSelector('.info-tip-bubble', { state: 'visible' });
      const mobileTipBox = await mFrame.evaluate(() => {
        const r = document.querySelector('.info-tip-bubble')?.getBoundingClientRect();
        return r ? { left: r.left, right: r.right, vw: window.innerWidth } : null;
      });
      if (!mobileTipBox || mobileTipBox.left < 7 || mobileTipBox.right > mobileTipBox.vw - 7) {
        throw new Error(`mobile touch #${tipId} bubble clipped outside frame: ${JSON.stringify(mobileTipBox)}`);
      }
      await mFrame.locator('#' + tipId).tap();
    }
    await mFrame.locator('#pricingButton').tap();
    await mFrame.waitForFunction(() => document.getElementById('pricingDialog').open && document.getElementById('pricingDialog').classList.contains('is-open'));
    // Simulate host floating mobile capsules and a scrolled outer page: the pricing dialog must dynamically stay clear below the capsules.
    const capsuleClearance = await mobilePage.evaluate(() => {
      const header = document.createElement('header');
      header.className = 'main-header';
      header.style.cssText = 'position:fixed;top:0;left:0;right:0;height:74px;z-index:100;pointer-events:none';
      const rightCap = document.createElement('div');
      rightCap.className = 'header-actions';
      rightCap.style.cssText = 'position:absolute;top:12px;right:12px;width:168px;height:48px';
      header.appendChild(rightCap);
      document.body.appendChild(header);
      const dash = document.getElementById('dash');
      const prevStyle = dash.getAttribute('style') || '';
      dash.style.position = 'relative';
      dash.style.top = '-50px';
      window.dispatchEvent(new Event('scroll'));
      const capBottom = rightCap.getBoundingClientRect().bottom;
      const frameTop = dash.getBoundingClientRect().top;
      const dlgTop = dash.contentDocument.getElementById('pricingDialog').getBoundingClientRect().top;
      const result = { capBottom, frameTop, dlgTop, screenDlgTop: frameTop + dlgTop };
      dash.setAttribute('style', prevStyle);
      header.remove();
      window.dispatchEvent(new Event('resize'));
      return result;
    });
    if (capsuleClearance.screenDlgTop < capsuleClearance.capBottom + 8) {
      throw new Error(`embedded mobile pricing dialog overlapped host capsule: ${JSON.stringify(capsuleClearance)}`);
    }
    await mFrame.locator('#pricingTabSyncBtn').tap();
    await mFrame.locator('#ignoredSuffixesInfoTip').tap();
    await mFrame.waitForSelector('.info-tip-bubble', { state: 'visible' });
    const touchSyncState = await mFrame.evaluate(() => ({
      activeId: document.activeElement?.id || '',
      insideDialog: Boolean(document.getElementById('pricingDialog')?.contains(document.querySelector('.info-tip-bubble'))),
      titleSameRow: (() => {
        const h2 = document.querySelector('#pricingDialog .pricing-title-row h2')?.getBoundingClientRect();
        const tip = document.getElementById('pricingLockInfoTip')?.getBoundingClientRect();
        return Boolean(h2 && tip && Math.abs((h2.top + h2.height / 2) - (tip.top + tip.height / 2)) < 12);
      })(),
    }));
    if (touchSyncState.activeId === 'ignoredSuffixes' || !touchSyncState.insideDialog || !touchSyncState.titleSameRow) {
      throw new Error(`mobile touch sync info-tip regression: ${JSON.stringify(touchSyncState)}`);
    }
    await mobilePage.keyboard.press('Escape');
    await mFrame.waitForFunction(() => document.querySelectorAll('.info-tip-bubble').length === 0 && document.getElementById('pricingDialog').open);
    await mFrame.locator('#cancelPricing').tap();
    await mFrame.waitForFunction(() => !document.getElementById('pricingDialog').open);

    // Embedded mobile export menu with host floating header capsules:
    // - On a typical compact mobile viewport (390x630), prefer opening downward below the trigger.
    // - On an ultra-short viewport (390x480) where space below forces upward fallback, stay clear below the host capsules.
    await mobilePage.evaluate(() => {
      const header = document.createElement('header');
      header.id = 'test-mobile-host-header';
      header.className = 'main-header';
      header.style.cssText = 'position:fixed;top:0;left:0;right:0;height:74px;z-index:100;pointer-events:none';
      const rightCap = document.createElement('div');
      rightCap.className = 'header-actions';
      rightCap.style.cssText = 'position:absolute;top:12px;right:12px;width:168px;height:46px';
      header.appendChild(rightCap);
      document.body.appendChild(header);
      const dash = document.getElementById('dash');
      dash.style.height = '100dvh';
    });
    try {
      for (const tc of [{ height: 630, expectPlacement: 'bottom' }, { height: 480, expectPlacement: 'top' }]) {
        await mobilePage.setViewportSize({ width: 390, height: tc.height });
        await mFrame.evaluate(() => window.scrollTo(0, 0));
        await mFrame.locator('#exportButton').tap();
        await mFrame.locator('#exportMenu').waitFor({ state: 'visible' });
        const exportCheck = await mobilePage.evaluate(() => {
          const capBottom = document.querySelector('#test-mobile-host-header .header-actions').getBoundingClientRect().bottom;
          const dash = document.getElementById('dash');
          const frameTop = dash.getBoundingClientRect().top;
          const menu = dash.contentDocument.getElementById('exportMenu');
          const btn = dash.contentDocument.getElementById('exportButton');
          const mr = menu.getBoundingClientRect();
          const br = btn.getBoundingClientRect();
          return {
            placement: menu.dataset.placement,
            capBottom,
            screenMenuTop: frameTop + mr.top,
            menuTop: mr.top,
            menuBottom: mr.bottom,
            btnTop: br.top,
            btnBottom: br.bottom,
          };
        });
        if (exportCheck.placement !== tc.expectPlacement || exportCheck.screenMenuTop < exportCheck.capBottom + 8) {
          throw new Error(`embedded mobile export menu placement/capsule check failed at 390x${tc.height}: ${JSON.stringify(exportCheck)}`);
        }
        await mFrame.locator('#exportButton').tap();
        await mFrame.waitForFunction(() => document.getElementById('exportMenu').hidden);
      }

      // Wait for dropdown/popover entrance transition to settle so bounding rects reflect steady-state layout.
      const waitSettled = (selector) =>
        mFrame.waitForFunction((sel) => {
          const el = document.querySelector(sel);
          if (!el || el.hidden) return false;
          const t = getComputedStyle(el).transform;
          return t === 'none' || t === 'matrix(1, 0, 0, 1, 0, 0)';
        }, selector);

      // Embedded 390x520 scrolled near top/bottom: dateRangePopover must not overflow bottom when pushed
      // down by topSafe, and enhanced-select / columns menu / info-tip must stay clear below host capsules.
      await mobilePage.setViewportSize({ width: 390, height: 520 });
      await mFrame.evaluate(() => {
        const rb = document.getElementById('rangeButton');
        window.scrollTo(0, Math.max(0, rb.getBoundingClientRect().top + window.scrollY - 5));
      });
      await mFrame.locator('#rangeButton').tap();
      await mFrame.locator('#dateRangePopover.is-open').waitFor({ state: 'visible' });
      await waitSettled('#dateRangePopover');
      const datePopoverCheck = await mobilePage.evaluate(() => {
        const capBottom = document.querySelector('#test-mobile-host-header .header-actions').getBoundingClientRect().bottom;
        const dash = document.getElementById('dash');
        const frameTop = dash.getBoundingClientRect().top;
        const pop = dash.contentDocument.getElementById('dateRangePopover');
        const pr = pop.getBoundingClientRect();
        return { capBottom, screenPopTop: frameTop + pr.top, popBottom: pr.bottom, innerH: dash.contentWindow.innerHeight };
      });
      if (datePopoverCheck.screenPopTop < datePopoverCheck.capBottom + 8 || datePopoverCheck.popBottom > datePopoverCheck.innerH - 10) {
        throw new Error(`embedded mobile dateRangePopover capsule/bottom overflow check failed: ${JSON.stringify(datePopoverCheck)}`);
      }
      await mFrame.locator('#cancelDateRange').tap();
      await mFrame.waitForFunction(() => document.getElementById('dateRangePopover').hidden);

      await mFrame.evaluate(() => {
        const btn = document.getElementById('sourceFilter').nextElementSibling;
        window.scrollTo(0, Math.max(0, btn.getBoundingClientRect().top + window.scrollY - 10));
      });
      await mFrame.locator('#sourceFilter + button').tap();
      await mFrame.locator('.enhanced-select-menu.is-open').waitFor({ state: 'visible' });
      await waitSettled('.enhanced-select-menu.is-open');
      const selectCapsuleCheck = await mobilePage.evaluate(() => {
        const capBottom = document.querySelector('#test-mobile-host-header .header-actions').getBoundingClientRect().bottom;
        const dash = document.getElementById('dash');
        const frameTop = dash.getBoundingClientRect().top;
        const menu = dash.contentDocument.querySelector('.enhanced-select-menu:not([hidden])');
        const mr = menu.getBoundingClientRect();
        return { capBottom, screenMenuTop: frameTop + mr.top, menuBottom: mr.bottom, innerH: dash.contentWindow.innerHeight };
      });
      if (selectCapsuleCheck.screenMenuTop < selectCapsuleCheck.capBottom + 8 || selectCapsuleCheck.menuBottom > selectCapsuleCheck.innerH - 8) {
        throw new Error(`embedded mobile enhanced-select capsule check failed: ${JSON.stringify(selectCapsuleCheck)}`);
      }
      await mobilePage.keyboard.press('Escape');
      await mFrame.waitForFunction(() => !document.querySelector('.enhanced-select-menu:not([hidden])'));

      await mFrame.evaluate(() => {
        const btn = document.getElementById('requestColumnsButton');
        window.scrollTo(0, Math.max(0, btn.getBoundingClientRect().top + window.scrollY - 380));
      });
      await mFrame.locator('#requestColumnsButton').tap();
      await mFrame.locator('#requestColumnsMenu.is-open').waitFor({ state: 'visible' });
      await waitSettled('#requestColumnsMenu');
      const colsCapsuleCheck = await mobilePage.evaluate(() => {
        const capBottom = document.querySelector('#test-mobile-host-header .header-actions').getBoundingClientRect().bottom;
        const dash = document.getElementById('dash');
        const frameTop = dash.getBoundingClientRect().top;
        const menu = dash.contentDocument.getElementById('requestColumnsMenu');
        const btn = dash.contentDocument.getElementById('requestColumnsButton');
        const mr = menu.getBoundingClientRect();
        const br = btn.getBoundingClientRect();
        return { capBottom, screenMenuTop: frameTop + mr.top, menuBottom: mr.bottom, btnTop: br.top, innerH: dash.contentWindow.innerHeight };
      });
      if (colsCapsuleCheck.screenMenuTop < colsCapsuleCheck.capBottom + 8 || colsCapsuleCheck.menuBottom > colsCapsuleCheck.btnTop || colsCapsuleCheck.menuBottom > colsCapsuleCheck.innerH - 10) {
        throw new Error(`embedded mobile columns menu capsule/trigger overlap check failed: ${JSON.stringify(colsCapsuleCheck)}`);
      }
      await mFrame.locator('#requestColumnsButton').tap();
      await mFrame.waitForFunction(() => document.getElementById('requestColumnsMenu').hidden);

      await mFrame.evaluate(() => {
        const tip = document.getElementById('healthInfoTip');
        window.scrollTo(0, Math.max(0, tip.getBoundingClientRect().top + window.scrollY - 30));
      });
      await mFrame.locator('#healthInfoTip').tap();
      await mFrame.waitForSelector('.info-tip-bubble', { state: 'visible' });
      const tipCapsuleCheck = await mobilePage.evaluate(() => {
        const capBottom = document.querySelector('#test-mobile-host-header .header-actions').getBoundingClientRect().bottom;
        const dash = document.getElementById('dash');
        const frameTop = dash.getBoundingClientRect().top;
        const bubble = dash.contentDocument.querySelector('.info-tip-bubble');
        const br = bubble.getBoundingClientRect();
        return { capBottom, screenBubbleTop: frameTop + br.top };
      });
      if (tipCapsuleCheck.screenBubbleTop < tipCapsuleCheck.capBottom + 8) {
        throw new Error(`embedded mobile info-tip capsule check failed: ${JSON.stringify(tipCapsuleCheck)}`);
      }
      await mFrame.locator('#healthInfoTip').tap();
      await mFrame.waitForFunction(() => document.querySelectorAll('.info-tip-bubble').length === 0);

      // Same-origin iframe positioned below the host header (no top overlap): must NOT apply the 74px fallback inset.
      await mobilePage.setViewportSize({ width: 390, height: 554 });
      await mobilePage.evaluate(() => {
        const dash = document.getElementById('dash');
        dash.style.height = 'calc(100dvh - 74px)';
        dash.style.marginTop = '74px';
      });
      await mFrame.evaluate(() => window.scrollTo(0, 0));
      await mFrame.locator('#exportButton').tap();
      await mFrame.locator('#exportMenu.is-open').waitFor({ state: 'visible' });
      await waitSettled('#exportMenu');
      const belowHeaderCheck = await mobilePage.evaluate(() => {
        const menu = document.getElementById('dash').contentDocument.getElementById('exportMenu');
        const mr = menu.getBoundingClientRect();
        return { placement: menu.dataset.placement, menuTop: mr.top };
      });
      if (belowHeaderCheck.placement !== 'top' || belowHeaderCheck.menuTop > 40) {
        throw new Error(`same-origin iframe below host header must not subtract 74px inset: ${JSON.stringify(belowHeaderCheck)}`);
      }
      await mFrame.locator('#exportButton').tap();
      await mFrame.waitForFunction(() => document.getElementById('exportMenu').hidden);
    } finally {
      await mobilePage.evaluate(() => {
        document.getElementById('test-mobile-host-header')?.remove();
        const dash = document.getElementById('dash');
        if (dash) {
          dash.style.height = '100dvh';
          dash.style.marginTop = '';
        }
      });
      await mobilePage.setViewportSize({ width: 390, height: 844 });
    }

    // True cross-origin mobile iframe (distinct localhost port): window.frameElement is null without throwing,
    // so mobile embeddedTopSafeInset must still activate the 74px top safe fallback.
    const crossServer = createServer((req, res) => {
      res.writeHead(200, { 'content-type': 'text/html; charset=utf-8' });
      res.end(`<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><style>html,body{margin:0;height:100%}</style></head><body><iframe id="dash" src="${dashboardURL}" style="width:100vw;height:100dvh;border:0;display:block"></iframe></body></html>`);
    });
    await new Promise((resolve) => crossServer.listen(0, '127.0.0.1', resolve));
    const crossPage = await mobileContext.newPage();
    try {
      await crossPage.setViewportSize({ width: 390, height: 480 });
      await crossPage.goto(`http://127.0.0.1:${crossServer.address().port}/`, { waitUntil: 'domcontentloaded' });
      const crossFrameLocator = crossPage.frameLocator('#dash');
      await crossFrameLocator.locator('#authView').waitFor({ state: 'visible' });
      await authenticate(crossPage, { managementBase: host.managementBase, key: GOOD_KEY, frame: crossFrameLocator });
      const cFrame = crossPage.frames().find((f) => f !== crossPage.mainFrame());
      await cFrame.evaluate(() => window.scrollTo(0, 0));
      await cFrame.locator('#exportButton').tap();
      await cFrame.locator('#exportMenu.is-open').waitFor({ state: 'visible' });
      await cFrame.waitForFunction(() => {
        const el = document.getElementById('exportMenu');
        if (!el || el.hidden) return false;
        const t = getComputedStyle(el).transform;
        return t === 'none' || t === 'matrix(1, 0, 0, 1, 0, 0)';
      });
      const crossCheck = await cFrame.evaluate(() => {
        const menu = document.getElementById('exportMenu');
        const mr = menu.getBoundingClientRect();
        return {
          frameElementIsNull: window.frameElement === null,
          placement: menu.dataset.placement,
          menuTop: mr.top,
        };
      });
      if (!crossCheck.frameElementIsNull || crossCheck.placement !== 'top' || crossCheck.menuTop < 70) {
        throw new Error(`cross-origin mobile iframe must apply 74px top safe inset: ${JSON.stringify(crossCheck)}`);
      }
    } finally {
      await crossPage.close();
      crossServer.close();
    }
  } finally {
    await mobileContext.close();
  }

  if (pageErrors.length) {
    throw new Error(`page errors: ${pageErrors.join(' | ')}`);
  }
} finally {
  await browser.close();
  host.close();
}
