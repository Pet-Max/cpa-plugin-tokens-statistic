// Real-time Throughput (RPM / TPM) browser regression:
// - Verifies panel placement between Metric cards and Service Health
// - Verifies active vs idle rendering, 1m <-> 5m toggle with stable 24h ceiling
// - Verifies Token display unit toggle linkage (compact SVG scale preserved)
// - Verifies 60-minute sparkline hover readouts & info-tip singleton icon
// - Verifies Display settings hide/show persistence across reload
// - Verifies desktop (1260px warm/dark) & mobile (390px) layout without horizontal overflow
import { chromium } from 'playwright-core';
import { mkdirSync } from 'node:fs';
import { readFile } from 'node:fs/promises';
import { fileURLToPath } from 'url';
import { dirname, join } from 'node:path';
import { startDashboardServer, defaultFixtures } from './helpers.mjs';

const [htmlPath, chromePath, outDir] = process.argv.slice(2);
if (!htmlPath || !chromePath) {
  throw new Error('usage: node test/dashboard_throughput.mjs <dashboard-html-path> <google-chrome-path> [screenshot-dir]');
}

const repoRoot = join(dirname(fileURLToPath(import.meta.url)), '..');
const localeData = {};
for (const code of ['en', 'zh-CN', 'zh-TW', 'ru', 'vi', 'ko', 'tr']) {
  localeData[code] = JSON.parse(await readFile(join(repoRoot, 'internal', 'plugin', 'web', 'locales', code + '.json'), 'utf-8'));
}
const rawTemplate = await readFile(htmlPath, 'utf-8');
const dashboardHTML = rawTemplate
  .replace('/*LOCALE_PLACEHOLDER*/', JSON.stringify(localeData))
  .replaceAll('__CARD_LOGO_DATA_URI__', 'data:image/gif;base64,R0lGODlhAQABAIAAAP///wAAACH5BAEAAAAALAAAAAABAAEAAAICRAEAOw==');

const GOOD_KEY = 'throughput-browser-key';
const nowMs = Date.now();
const baseMin = Math.floor(nowMs / 60000) * 60000;
const minutes60 = Array.from({ length: 60 }, (_, i) => {
  const req = i === 25 ? 34 : (i % 7 === 0 ? 0 : 8 + ((i * 5) % 18));
  return {
    bucket_start: new Date(baseMin - (59 - i) * 60000).toISOString(),
    partial: i === 59,
    requests: req,
    failed_requests: i === 59 ? 1 : 0,
    total_tokens: req * 14000,
  };
});

const fixtures = defaultFixtures();
fixtures.health.throughput = {
  window_1m: {
    window_seconds: 60,
    rpm: 18,
    tpm: 248500,
    requests: 18,
    failed_requests: 1,
    input_tokens: 224000,
    output_tokens: 24500,
    cache_read_tokens: 82000,
    total_tokens: 248500,
    cache_rate_numerator: 82000,
    cache_rate_denominator: 224000,
  },
  window_5m: {
    window_seconds: 300,
    rpm: 14.4,
    tpm: 196200,
    requests: 72,
    failed_requests: 2,
    input_tokens: 880000,
    output_tokens: 101000,
    cache_read_tokens: 320000,
    total_tokens: 981000,
    cache_rate_numerator: 320000,
    cache_rate_denominator: 880000,
  },
  avg_1h_rpm: 13.9,
  avg_1h_tpm: 207200,
  peak_24h: {
    rpm: 34,
    rpm_time: new Date(baseMin - 34 * 60000).toISOString(),
    tpm: 477200,
    tpm_time: new Date(baseMin - 34 * 60000).toISOString(),
  },
  minutes_60: minutes60,
};

fixtures.preferences = {
  request_page_size: 100,
  dimension_page_size: 100,
  hidden_request_columns: [],
  hidden_dimension_columns: [],
  hidden_sections: [],
  time_range_mode: 'today',
  token_display_mode: 'auto',
};
fixtures.preferencesPost = (posted) => {
  Object.assign(fixtures.preferences, posted);
  return fixtures.preferences;
};

const host = startDashboardServer({
  dashboardHTML,
  pluginId: 'throughput-browser-test',
  fixtures,
});
const dashboardURL = await host.ready;
const browser = await chromium.launch({ executablePath: chromePath, headless: true });

const results = [];
const check = (name, ok, detail = '') => results.push((ok ? 'PASS ' : 'FAIL ') + name + (ok ? '' : ' — ' + detail));

try {
  const context = await browser.newContext({ viewport: { width: 1260, height: 1100 }, deviceScaleFactor: 2, locale: 'zh-CN', timezoneId: 'UTC' });
  await context.addInitScript((key) => { sessionStorage.setItem('tokens-statistic-key', key); }, GOOD_KEY);
  const page = await context.newPage();
  const pageErrors = [];
  page.on('pageerror', (error) => pageErrors.push(String(error.stack || error).slice(0, 500)));

  const waitWave = async (trigger) => {
    const waits = ['/stats/initial', '/stats/trends', '/stats/groups', '/requests', '/stats/health', '/costs', '/prices', '/api-key-info']
      .map((path) => page.waitForResponse((response) => new URL(response.url()).pathname.endsWith(path)));
    await Promise.all([...waits, trigger()]);
    await page.waitForTimeout(20);
  };
  await page.clock.install({ time: new Date(baseMin + 10000) });
  await waitWave(() => page.goto(dashboardURL, { waitUntil: 'domcontentloaded' }));
  await page.waitForFunction(() => document.getElementById('rpmReadout')?.textContent === '18');

  // 1. Placement: between section.cards and #healthPanel.
  const placement = await page.evaluate(() => {
    const cards = document.querySelector('section.cards');
    const tp = document.getElementById('throughputPanel');
    const health = document.getElementById('healthPanel');
    return {
      afterCards: Boolean(cards && tp && (cards.compareDocumentPosition(tp) & Node.DOCUMENT_POSITION_FOLLOWING)),
      beforeHealth: Boolean(tp && health && (tp.compareDocumentPosition(health) & Node.DOCUMENT_POSITION_FOLLOWING)),
      infoSvgCount: document.querySelectorAll('#throughputInfoTip svg').length,
      rpmBars: document.querySelectorAll('#rpmSpark .spark-bar').length,
      tpmBars: document.querySelectorAll('#tpmSpark .spark-bar').length,
      mixParts: document.querySelectorAll('#tpmMix span').length,
    };
  });
  check('panel placed between cards and health', placement.afterCards && placement.beforeHealth, JSON.stringify(placement));
  check('single info-tip svg icon', placement.infoSvgCount === 1, `got ${placement.infoSvgCount}`);
  await page.click('#throughputInfoTip');
  await page.waitForSelector('.info-tip-bubble', { state: 'visible' });
  const tipText = await page.evaluate(() => document.querySelector('.info-tip-bubble')?.textContent?.trim() || '');
  check('throughput info-tip opens with localized text', tipText.includes('RPM') && tipText.includes('TPM'), `got ${tipText}`);
  await page.keyboard.press('Escape');
  await page.waitForFunction(() => document.querySelectorAll('.info-tip-bubble').length === 0, undefined, { timeout: 2000 });
  check('60 sparkline bars for RPM and TPM', placement.rpmBars === 60 && placement.tpmBars === 60, JSON.stringify(placement));
  check('3-part TPM mix bar rendered', placement.mixParts === 3, `got ${placement.mixParts}`);

  // 2. 1m -> 5m toggle updates readout while keeping 24h-driven gauge ceiling steady.
  const before5m = await page.evaluate(() => ({
    rpm: document.getElementById('rpmReadout')?.textContent,
    tpm: document.getElementById('tpmReadout')?.textContent,
    rpmMax: document.getElementById('rpmMaxLbl')?.textContent,
    tpmMax: document.getElementById('tpmMaxLbl')?.textContent,
    ok: document.getElementById('rpmOkVal')?.textContent,
  }));
  await page.click('#throughputWindowSeg [data-tp-window="5m"]');
  const after5m = await page.evaluate(() => ({
    rpm: document.getElementById('rpmReadout')?.textContent,
    tpm: document.getElementById('tpmReadout')?.textContent,
    rpmMax: document.getElementById('rpmMaxLbl')?.textContent,
    tpmMax: document.getElementById('tpmMaxLbl')?.textContent,
    ok: document.getElementById('rpmOkVal')?.textContent,
  }));
  check('1m initial values', before5m.rpm === '18' && before5m.ok === '17 / 18' && before5m.rpmMax === '50', JSON.stringify(before5m));
  check('5m toggle updates readout and keeps ceiling stable', after5m.rpm === '14.4' && after5m.ok === '70 / 72' && after5m.rpmMax === before5m.rpmMax && after5m.tpmMax === before5m.tpmMax, JSON.stringify({ before5m, after5m }));
  await page.click('#throughputWindowSeg [data-tp-window="1m"]');

  // 3. Token unit toggle (# full mode) updates TPM readout while keeping SVG scale compact.
  await page.click('#tokenUnitButton');
  const fullMode = await page.evaluate(() => ({
    tpm: document.getElementById('tpmReadout')?.textContent,
    tpmMax: document.getElementById('tpmMaxLbl')?.textContent,
  }));
  check('token unit full mode updates readout and keeps compact scale', fullMode.tpm === '248,500' && fullMode.tpmMax === '1M', JSON.stringify(fullMode));
  // Cycle back to auto (full -> k -> m -> B -> auto).
  for (let i = 0; i < 4; i++) await page.click('#tokenUnitButton');

  // 4. Sparkline hover readout, mouseleave reset, click toggle, outside clear, and cross-minute stability.
  await page.hover('#rpmSpark .spark-bar:nth-child(26)');
  const hoveredRpm = await page.evaluate(() => document.getElementById('rpmSparkMeta')?.textContent);
  check('sparkline hover shows minute value', hoveredRpm.includes('34'), `got ${hoveredRpm}`);
  await page.mouse.move(10, 10);
  const restoredRpm = await page.evaluate(() => document.getElementById('rpmSparkMeta')?.textContent);
  check('sparkline mouseleave restores default meta', restoredRpm.includes('50'), `got ${restoredRpm}`);

  const origThroughput = JSON.parse(JSON.stringify(fixtures.health.throughput));
  const targetBucketStart = minutes60[25].bucket_start;
  // Click/tap bar 26 to pin, verify moving mouse outside preserves pinned readout until toggled or outside clicked.
  await page.click('#rpmSpark .spark-bar:nth-child(26)');
  await page.mouse.move(10, 10);
  const pinnedText = await page.evaluate(() => document.getElementById('rpmSparkMeta')?.textContent);
  check('sparkline click pins minute value', pinnedText.includes('34'), `got ${pinnedText}`);

  // Shift minutes_60 by +1m so targetBucketStart moves from index 25 -> 24 while trailing now bar is peak;
  // also verify low avg_1h_rpm (<0.05) precision and mix bar 100% normalization on degenerate totals.
  const shiftedMinutes = minutes60.slice(1).map((pt) => ({ ...pt, partial: false }));
  shiftedMinutes.push({
    bucket_start: new Date(baseMin + 60000).toISOString(),
    partial: true,
    requests: 50,
    failed_requests: 0,
    total_tokens: 700000,
  });
  fixtures.health.throughput = {
    ...origThroughput,
    avg_1h_rpm: 1 / 60,
    peak_24h: {
      rpm: 50,
      rpm_time: shiftedMinutes[59].bucket_start,
      tpm: 700000,
      tpm_time: shiftedMinutes[59].bucket_start,
    },
    window_1m: {
      ...origThroughput.window_1m,
      total_tokens: 100,
      output_tokens: 70,
      cache_read_tokens: 60,
    },
    minutes_60: shiftedMinutes,
  };
  await waitWave(() => page.clock.fastForward(15500));
  const shiftedCheck = await page.evaluate(() => {
    const meta = document.getElementById('rpmSparkMeta')?.textContent || '';
    const avg = document.getElementById('rpmAvgVal')?.textContent || '';
    const mixWidths = Array.from(document.querySelectorAll('#tpmMix span')).map((el) => parseFloat(el.style.width) || 0);
    const mixSum = mixWidths.reduce((a, b) => a + b, 0);
    const lastBar = document.querySelector('#rpmSpark .spark-bar:last-child');
    const peakColorProbe = document.querySelector('#rpmPanelProbe') || (() => {
      const el = document.createElement('span');
      el.style.color = 'var(--metric-cache-read)';
      el.hidden = true;
      document.body.appendChild(el);
      return el;
    })();
    const wantPeakBg = getComputedStyle(peakColorProbe).color;
    peakColorProbe.remove();
    const lastBarBg = lastBar ? getComputedStyle(lastBar).backgroundColor : '';
    return {
      meta,
      avg,
      mixSum,
      lastHasBoth: Boolean(lastBar && lastBar.classList.contains('is-peak') && lastBar.classList.contains('is-now')),
      peakWinsNow: lastBarBg === wantPeakBg,
      lastBarBg,
      wantPeakBg,
    };
  });
  check('sparkline pin follows bucket_start across 1m poll shift', shiftedCheck.meta.includes('34'), JSON.stringify(shiftedCheck));
  check('low avg_1h_rpm (<0.05) keeps 2 decimals instead of 0', shiftedCheck.avg === '0.02', JSON.stringify(shiftedCheck));
  check('degenerate mix bar normalizes to 100%', Math.abs(shiftedCheck.mixSum - 100) < 0.2, JSON.stringify(shiftedCheck));
  check('sparkline is-peak overrides is-now color when trailing minute is peak', shiftedCheck.lastHasBoth && shiftedCheck.peakWinsNow, JSON.stringify(shiftedCheck));

  // Click same pinned bar (now at index 24 -> nth-child(25)) toggles it off cleanly.
  await page.click('#rpmSpark .spark-bar:nth-child(25)');
  const toggledOff = await page.evaluate(() => document.getElementById('rpmSparkMeta')?.textContent || '');
  check('sparkline second click on same bar clears pin', !toggledOff.includes(String(shiftedMinutes[24].requests)) && toggledOff.includes('100'), `got ${toggledOff}`);

  // Re-pin bar 25 then click outside to clear pin.
  await page.click('#rpmSpark .spark-bar:nth-child(25)');
  const repinned = await page.evaluate(() => document.getElementById('rpmSparkMeta')?.textContent || '');
  check('sparkline click re-pins before outside clear', repinned.includes('34'), `got ${repinned}`);
  await page.click('#rpmPeakVal');
  const clearedOutside = await page.evaluate(() => document.getElementById('rpmSparkMeta')?.textContent || '');
  check('clicking outside sparkline clears pin', !clearedOutside.includes('34') && clearedOutside.includes('100'), `got ${clearedOutside}`);

  // Pin bar 25 then move pointer away (as on touch) and scroll it out of the 60m window via background poll.
  await page.click('#rpmSpark .spark-bar:nth-child(25)');
  await page.mouse.move(10, 10);
  fixtures.health.throughput = {
    ...origThroughput,
    minutes_60: origThroughput.minutes_60.map((pt, i) => ({
      ...pt,
      bucket_start: new Date(baseMin + (40 - (59 - i)) * 60000).toISOString(),
    })),
  };
  await waitWave(() => page.clock.fastForward(15500));
  const expiredCleared = await page.evaluate((oldIso) => ({
    meta: document.getElementById('rpmSparkMeta')?.textContent || '',
    stillPresent: Boolean(oldIso && document.getElementById('rpmSparkMeta')?.textContent?.includes('34')),
  }), targetBucketStart);
  check('pin auto-clears when bucket_start scrolls out of 60m window', !expiredCleared.stillPresent && expiredCleared.meta.includes('50'), JSON.stringify(expiredCleared));

  // Restore original throughput fixture before screenshots and remaining checks.
  fixtures.health.throughput = origThroughput;
  await waitWave(() => page.clock.fastForward(15500));
  await page.waitForFunction(() => document.getElementById('rpmReadout')?.textContent === '18');

  // Optional visual screenshots for desktop warm / dark / mobile 390.
  const shoot = async (name) => {
    if (!outDir) return;
    mkdirSync(outDir, { recursive: true });
    await page.screenshot({ path: join(outDir, name) });
  };
  await page.evaluate(() => document.documentElement.removeAttribute('data-theme'));
  await page.waitForTimeout(100);
  await shoot('real-desktop-warm.png');

  await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'dark'));
  await page.waitForTimeout(100);
  await shoot('real-desktop-dark.png');
  await page.evaluate(() => document.documentElement.removeAttribute('data-theme'));

  // 5. Display settings hide/show persistence across reload.
  await page.click('#displaySettingsButton');
  const saveHidePromise = page.waitForResponse(async (r) => {
    if (r.request().method() !== 'POST' || !new URL(r.url()).pathname.endsWith('/preferences')) return false;
    const body = await r.json().catch(() => null);
    return Array.isArray(body?.hidden_sections) && body.hidden_sections.includes('throughput');
  });
  await page.click('#displaySectionThroughput');
  await saveHidePromise;
  await page.waitForFunction(() => document.getElementById('throughputPanel')?.hidden === true);
  await Promise.all([
    page.waitForResponse((response) => new URL(response.url()).pathname.endsWith('/stats/health')),
    page.waitForResponse((response) => new URL(response.url()).pathname.endsWith('/stats/initial')),
    page.reload({ waitUntil: 'domcontentloaded' }),
  ]);
  await page.waitForFunction(() => document.getElementById('throughputPanel')?.hidden === true);
  const hiddenAfterReload = await page.evaluate(() => document.getElementById('throughputPanel')?.hidden === true);
  check('display settings hides throughput across reload', hiddenAfterReload, `saved=${JSON.stringify(fixtures.preferences.hidden_sections)}`);

  await page.click('#displaySettingsButton');
  await page.waitForSelector('#displaySectionThroughput', { state: 'visible' });
  const saveShowPromise = page.waitForResponse(async (r) => {
    if (r.request().method() !== 'POST' || !new URL(r.url()).pathname.endsWith('/preferences')) return false;
    const body = await r.json().catch(() => null);
    return Array.isArray(body?.hidden_sections) && !body.hidden_sections.includes('throughput');
  });
  await page.click('#displaySectionThroughput');
  await saveShowPromise;
  await page.waitForFunction(() => document.getElementById('throughputPanel')?.hidden === false);

  // 6. Mobile 390px layout check: no horizontal overflow and stacked gauges.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForTimeout(150);
  const mobileLayout = await page.evaluate(() => {
    const tp = document.getElementById('throughputPanel');
    const units = tp.querySelectorAll('.gauge-unit');
    const r0 = units[0].getBoundingClientRect();
    const r1 = units[1].getBoundingClientRect();
    return {
      overflow: document.documentElement.scrollWidth > window.innerWidth + 1,
      stacked: r1.top >= r0.bottom - 1,
    };
  });
  check('mobile 390px layout stacked without horizontal overflow', !mobileLayout.overflow && mobileLayout.stacked, JSON.stringify(mobileLayout));
  await shoot('real-mobile-warm.png');

  check('zero page errors', pageErrors.length === 0, pageErrors.join('; '));
  console.log(results.join('\n'));
  if (results.some((line) => line.startsWith('FAIL '))) process.exitCode = 1;
} finally {
  await browser.close();
  await host.close();
}
