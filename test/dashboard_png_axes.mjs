// PNG export: for every combination of the three axes (count, latency, percent)
// and in each of the seven languages, the axis titles and tick labels stay
// inside the analysis panel and do not overlap each other, and no text of the
// image is cut off at the canvas edge. Both time-label layouts are exported:
// rotated (many buckets) and level (few buckets).
import { chromium } from 'playwright-core';
import { readDashboardFile, startDashboardServer, defaultFixtures, installExportCapture, waitForExports } from './helpers.mjs';

const [htmlPath, chromePath] = process.argv.slice(2);
if (!htmlPath || !chromePath) {
  throw new Error('usage: node test/dashboard_png_axes.mjs <dashboard-html-path> <google-chrome-path>');
}
const original = (await readDashboardFile(htmlPath)).toString();
// Exposes the set of shown trend series and stops the poll timer; nothing that draws the image is replaced.
const marker = "if(!pluginID){text('error',t('error.missingPluginID'));return;}";
if (!original.includes(marker)) throw new Error('dashboard start marker missing');
const dashboardHTML = original.replace(marker, `window.__pngAxes={stop:function(){clearInterval(refreshTimer);},setVisible:function(keys){hiddenTrendSeries=new Set(analysisMetrics.map(function(metric){return metric.key;}).filter(function(key){return keys.indexOf(key)<0;}));}};${marker}`);

const LOCALES = ['en', 'zh-CN', 'zh-TW', 'ru', 'vi', 'ko', 'tr'];
// One series per axis kind; every non-empty combination of the three kinds is exported.
const COUNT = 'totalTokens', LATENCY = 'ttft', PERCENT = 'successRate';
const COMBINATIONS = [[COUNT], [LATENCY], [PERCENT], [COUNT, LATENCY], [COUNT, PERCENT], [LATENCY, PERCENT], [COUNT, LATENCY, PERCENT]];
const model = 'png-axes-model';
// Wide labels on every axis: a seven-digit token count and a latency with three decimals.
const buildPoints = (count, bucketSeconds) => Array.from({ length: count }, (_, index) => ({
  hour: new Date(Date.UTC(2026, 7, 23, 0, (index * bucketSeconds) / 60, 0)).toISOString(),
  model, requests: 12345, failed_requests: 0, input_tokens: 11111111, output_tokens: 12345678, total_tokens: 23456789,
  total_latency_ns: 12345000000, latency_samples: 1, total_ttft_ns: 2345000000, ttft_samples: 1,
  cache_rate_numerator: 1000, cache_rate_denominator: 1000,
}));
const VARIANTS = [
  { name: 'rotated time labels', rotated: true, count: 48, bucketSeconds: 900 },
  { name: 'level time labels', rotated: false, count: 8, bucketSeconds: 10800 },
];
const fixturesFor = (variant) => {
  const fixtures = defaultFixtures({ model });
  fixtures.statsTrends = { model_series: buildPoints(variant.count, variant.bucketSeconds), bucket_seconds: variant.bucketSeconds };
  fixtures.statsInitial = { ...fixtures.statsInitial, bucket_seconds: variant.bucketSeconds };
  return fixtures;
};

// Panel that holds the chart in the exported image, from the export's own layout.
const PANEL = { left: 60, top: 576, right: 60 + 1480, bottom: 576 + 492 };
const CANVAS = { width: 1600, height: 1132 };

const results = [];
const check = (name, ok, detail = '') => {
  results.push({ name, ok });
  if (!ok) console.log(`FAIL ${name} — ${detail}`);
};
const intersects = (a, b) => a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom;
const round = (box) => Object.fromEntries(Object.entries(box).map(([key, value]) => [key, Math.round(value * 10) / 10]));

const browser = await chromium.launch({ executablePath: chromePath, headless: true });

// Exports every axis combination in one language and checks the texts of the images.
const runLocale = async (host, variant, code) => {
  const context = await browser.newContext({ locale: code, timezoneId: 'UTC' });
  installExportCapture(context);
  // Every text the image draws, with the box it occupies on the canvas.
  await context.addInitScript(() => {
    window.__pngTexts = [];
    const originalFillText = CanvasRenderingContext2D.prototype.fillText;
    CanvasRenderingContext2D.prototype.fillText = function (text, x, y) {
      const size = Number((/(\d+(?:\.\d+)?)px/.exec(this.font) || [0, 0])[1]);
      const width = this.measureText(String(text)).width;
      const matrix = this.getTransform();
      const left = x - (this.textAlign === 'right' ? width : this.textAlign === 'center' ? width / 2 : 0);
      const corners = [[left, y - size * 0.8], [left + width, y - size * 0.8], [left, y + size * 0.22], [left + width, y + size * 0.22]]
        .map(([px, py]) => [matrix.a * px + matrix.c * py + matrix.e, matrix.b * px + matrix.d * py + matrix.f]);
      window.__pngTexts.push({
        text: String(text), size, rotated: Math.abs(matrix.b) > 1e-6,
        left: Math.min(...corners.map((corner) => corner[0])), right: Math.max(...corners.map((corner) => corner[0])),
        top: Math.min(...corners.map((corner) => corner[1])), bottom: Math.max(...corners.map((corner) => corner[1])),
      });
      return originalFillText.call(this, text, x, y);
    };
  });
  await context.addInitScript((key) => { sessionStorage.setItem('tokens-statistic-key', key); }, 'png-axes-key');
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', (error) => errors.push(String(error)));
  // "Today" is the day of the fixture, so the chart shows the wide series and not empty buckets of the real date.
  await page.clock.install({ time: new Date('2026-08-23T12:00:00.000Z') });
  await page.goto(await host.ready, { waitUntil: 'domcontentloaded' });
  await page.waitForFunction(() => document.querySelectorAll('#requestRows tr').length > 0 && document.getElementById('refreshButton').disabled === false, undefined, { timeout: 10000 });
  await page.waitForLoadState('networkidle');
  await page.evaluate(() => window.__pngAxes.stop());

  let exported = 0;
  for (const visible of COMBINATIONS) {
    await page.evaluate((keys) => { window.__pngTexts = []; window.__pngAxes.setVisible(keys); }, visible);
    await page.evaluate(() => document.getElementById('exportPNG').click());
    await waitForExports(page, exported + 1);
    exported++;
    const texts = await page.evaluate(() => window.__pngTexts);
    const label = `${variant.name} ${code} [${visible.join('+')}]`;
    // Axis titles and tick labels are the 11px texts of the chart area; the time labels are 10px.
    const axis = texts.filter((item) => item.size <= 12 && item.top >= 600 && item.bottom <= PANEL.bottom);
    const kinds = [visible.includes(COUNT) && 'count', visible.includes(LATENCY) && 'latency', visible.includes(PERCENT) && 'percent'].filter(Boolean);
    // Each shown axis contributes a title and five tick labels.
    const ticks = axis.filter((item) => item.size === 11 && item.top > 655);
    check(`${label}: five tick labels per axis`, ticks.length === 5 * kinds.length, `${ticks.length} tick labels for ${kinds.join(', ')}: ${JSON.stringify(ticks.map((item) => item.text))}`);
    // The probe only means something with wide labels: a compacted token count and a latency with three decimals.
    if (kinds.length === 3) {
      check(`${label}: wide tick labels were exercised`, ticks.some((item) => /M$/.test(item.text)) && ticks.some((item) => /^\d[.,]\d{3} s$/.test(item.text)) && ticks.some((item) => item.text === '100%'), JSON.stringify(ticks.map((item) => item.text)));
    }
    const timeLabels = axis.filter((item) => item.size === 10);
    check(`${label}: time labels are ${variant.name}`, timeLabels.length > 0 && timeLabels.every((item) => item.rotated === variant.rotated), JSON.stringify(timeLabels.map((item) => item.text)));
    const cut = texts.filter((item) => item.left < 0 || item.top < 0 || item.right > CANVAS.width || item.bottom > CANVAS.height);
    check(`${label}: no text is cut off at the canvas edge`, cut.length === 0, JSON.stringify(cut.map((item) => ({ text: item.text, ...round(item) }))));
    const outside = axis.filter((item) => item.left < PANEL.left || item.right > PANEL.right || item.top < PANEL.top || item.bottom > PANEL.bottom);
    check(`${label}: axis and time labels stay inside the analysis panel`, outside.length === 0, JSON.stringify(outside.map((item) => ({ text: item.text, ...round(item) }))));
    const overlaps = [];
    for (let i = 0; i < axis.length; i++) for (let j = i + 1; j < axis.length; j++) if (intersects(axis[i], axis[j])) overlaps.push([axis[i].text, axis[j].text]);
    check(`${label}: axis and time labels do not overlap`, overlaps.length === 0, JSON.stringify(overlaps.slice(0, 6)));
  }
  check(`${variant.name} ${code}: no page errors`, errors.length === 0, errors.join(' | '));
  await context.close();
};

try {
  for (const variant of VARIANTS) {
    const host = startDashboardServer({ dashboardHTML, pluginId: 'png-axes-browser-test', fixtures: fixturesFor(variant) });
    try {
      for (const code of LOCALES) await runLocale(host, variant, code);
    } finally {
      host.close();
    }
  }
} finally {
  await browser.close();
}

const failed = results.filter((item) => !item.ok);
console.log(`png axes checks: ${results.length - failed.length}/${results.length} passed`);
if (failed.length) {
  throw new Error(`png axes browser regression failed: ${failed.map((item) => item.name).join('; ')}`);
}
