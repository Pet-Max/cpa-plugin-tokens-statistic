import assert from 'node:assert/strict';
import { existsSync } from 'node:fs';
import { mkdir, readdir, readFile, writeFile } from 'node:fs/promises';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium } from 'playwright-core';
import { authenticate, startDashboardServer } from '../test/helpers.mjs';

const root = fileURLToPath(new URL('../', import.meta.url));
const output = resolve(process.argv[2] ?? join(root, 'images'));
const chrome = [process.env.CHROME_PATH, chromium.executablePath(),
  ...[process.env.ProgramFiles, process.env['ProgramFiles(x86)'], process.env.LOCALAPPDATA].filter(Boolean).flatMap((dir) => [
    join(dir, 'Google/Chrome/Application/chrome.exe'), join(dir, 'Microsoft/Edge/Application/msedge.exe'),
  ]), '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome', '/usr/bin/google-chrome', '/usr/bin/chromium',
].find((path) => path && existsSync(path));
assert(chrome, 'Set CHROME_PATH to an already installed Chrome, Edge or Chromium. Nothing is downloaded.');

// Use this checkout's dashboard and the same two substitutions as dashboard.go.
const web = join(root, 'internal/plugin/web');
const locales = Object.fromEntries(await Promise.all((await readdir(join(web, 'locales')))
  .filter((file) => file.endsWith('.json')).map(async (file) => [file.slice(0, -5), JSON.parse(await readFile(join(web, 'locales', file), 'utf8'))])));
const [, icon] = (await readFile(join(web, '../logo.go'), 'utf8')).match(/const pluginIconSVG = `([^`]+)`/);
const dashboardHTML = (await readFile(join(web, 'dashboard.html'), 'utf8'))
  .replace('/*LOCALE_PLACEHOLDER*/', () => JSON.stringify(locales).replaceAll('<', '\\u003c'))
  .replace('__CARD_LOGO_DATA_URI__', `data:image/svg+xml;base64,${Buffer.from(icon).toString('base64')}`);
const expectedFiles = [...(await readFile(join(root, 'preview.md'), 'utf8'))
  .matchAll(/\]\(images\/((?:desktop|mobile)\/(?:cn|en)\/dashboard-[\w-]+\.png)\)/g)].map((match) => match[1]).sort();

// Fixed demo session: no production keys, request logs or price lookups.
const hour = 3_600_000;
const end = Date.parse('2026-12-02T12:35:00Z');
const iso = (time) => new Date(time).toISOString();
const providers = [
  ['claude-sonnet-4-5', 'anthropic', 3, 14, 0.3, 3.6], ['claude-haiku-4-5', 'anthropic', 0.8, 4, 0.08, 1],
  ['gpt-5.2', 'openai', 1.6, 12, 0.16, 0], ['gpt-5-mini', 'openai', 0.3, 2, 0.03, 0],
  ['gemini-2.5-pro', 'google', 1.1, 9, 0.25, 0], ['gemini-2.5-flash', 'google', 0.25, 2, 0.06, 0],
];
const models = providers.map(([model, provider], index) => ({
  model, provider, source: `https://${provider}.example/v1`, executor_type: provider,
  auth_type: 'api_key', api_key_ref: `demo:${index % 3}`, api_key_status: 'available',
}));
const hourlyVolume = [2, 0, 0, 0, 2, 3, 6, 10, 21, 15, 23, 12, 17, 25, 16, 26, 29, 19, 23, 26, 11];
const firstHour = Math.floor(end / hour) * hour - (hourlyVolume.length - 1) * hour;
const modelSeries = hourlyVolume.flatMap((volume, i) => volume ? models.map((identity, j) => {
  const requests = volume + (i + j * 3) % 7;
  const input = requests * (3900 + 850 * ((i + j * 2) % 8));
  const output = requests * (460 + 95 * ((i * 3 + j) % 6));
  const read = Math.round(input * (0.37 + 0.022 * ((i * 3 + j) % 11) + 0.065 * Math.sin(i)));
  const creation = identity.provider === 'anthropic' ? Math.round(input * 0.08) : 0;
  return { ...identity, hour: iso(firstHour + i * hour), requests,
    failed_requests: (i === 11 && j < 4) || (i === 16 && j === 3) ? 2 : 0,
    input_tokens: input, output_tokens: output, cache_read_tokens: read, cache_creation_tokens: creation,
    total_tokens: input + output + creation, cache_rate_numerator: read, cache_rate_denominator: input + creation,
    total_latency_ns: requests * (1_520_000_000 + j * 340_000_000), latency_samples: requests,
    total_ttft_ns: requests * (620_000_000 + j * 120_000_000), ttft_samples: requests };
}) : []);
const totals = (rows) => {
  const result = {};
  for (const row of rows) for (const [key, value] of Object.entries(row)) {
    if (typeof value === 'number') result[key] = (result[key] ?? 0) + value;
  }
  return result;
};
const groups = models.map((identity) => {
  const usage = totals(modelSeries.filter((point) => point.model === identity.model));
  return { ...identity, ...usage, average_ttft_ns: usage.total_ttft_ns / usage.ttft_samples,
    average_latency_ns: usage.total_latency_ns / usage.latency_samples, price_source: 'models.dev' };
});
const prices = Object.fromEntries(providers.map(([model, provider, input, output, cache_read, cache_creation], i) => [model, {
  input, output, cache_read, cache_creation, source: i === 3 ? 'manual' : 'models.dev', catalog_provider: provider, catalog_model: model,
  ...(i === 4 ? { context_tiers: [{ threshold: 200000, input: 2.2, output: 13, cache_read: 0.5, cache_creation: 0 }] } : {}),
}]));
const costs = groups.map(({ model, provider, requests, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens }) => {
  const price = prices[model];
  const input_usd = (input_tokens - cache_read_tokens) * price.input / 1e6;
  const output_usd = output_tokens * price.output / 1e6;
  const cache_read_usd = cache_read_tokens * price.cache_read / 1e6;
  const cache_creation_usd = cache_creation_tokens * price.cache_creation / 1e6;
  return { model, provider, requests, priced_requests: requests, unpriced_requests: 0, input_usd, output_usd, cache_read_usd, cache_creation_usd,
    total_usd: input_usd + output_usd + cache_read_usd + cache_creation_usd };
});
const calls = Array.from({ length: 24 }, (_, i) => {
  const identity = models[(i * 5 + Math.floor(i / 4)) % models.length];
  const failed = i === 13;
  const input = 2400 + i * 187, output = failed ? 0 : 180 + i * 17;
  const ttft = failed ? 0 : 460_000_000 + (i % 5) * 136_000_000;
  const generation = failed ? 0 : (7 + i % 3) * 100_000_000;
  return { ...identity, sequence: i + 1, time: iso(end - (23 - i) * 61_000), failed, result: failed ? 'failed' : 'success',
    input_tokens: input, output_tokens: output, total_tokens: input + output, cache_read_tokens: Math.floor(input * 0.41), cache_creation_tokens: 0,
    ttft_ns: ttft, generation_ns: generation, latency_ns: failed ? 780_000_000 : ttft + generation, tps: generation ? output * 1e9 / generation : 0 };
});
const bucket = (time, width, partial, usage) => ({ bucket_start: iso(time), bucket_end: iso(time + width), partial, ...usage });
const minute = 60_000;
const currentMinute = Math.floor(end / minute) * minute;
const throughputMinutes = Array.from({ length: 60 }, (_, i) => {
  const start = currentMinute - (59 - i) * minute;
  const requests = i === 38 ? 11 : i === 24 ? 9 : i % 11 === 4 ? 0 : 2 + ((i * 3 + 1) % 6);
  const failed_requests = i === 48 ? 1 : 0;
  const total_tokens = requests ? requests * (4800 + ((i * 7) % 5) * 650) : 0;
  return { bucket_start: iso(start), ...(i === 59 ? { partial: true } : {}), requests, failed_requests, total_tokens };
});
const throughputTotals = totals(throughputMinutes);
const health = { schema_version: 1, generated_at: iso(end), warn_percent: 95, crit_percent: 80, calls,
  throughput: {
    window_1m: { window_seconds: 60, rpm: 4, tpm: 23840, requests: 4, failed_requests: 0, input_tokens: 12960, output_tokens: 2640, cache_read_tokens: 8240, total_tokens: 23840, cache_rate_numerator: 8240, cache_rate_denominator: 21200 },
    window_5m: { window_seconds: 300, rpm: 3.4, tpm: 19680, requests: 17, failed_requests: 1, input_tokens: 53800, output_tokens: 10900, cache_read_tokens: 33700, total_tokens: 98400, cache_rate_numerator: 33700, cache_rate_denominator: 87500 },
    avg_1h_rpm: +(throughputTotals.requests / 60).toFixed(2),
    avg_1h_tpm: Math.round(throughputTotals.total_tokens / 60),
    peak_24h: { rpm: 15, rpm_time: iso(end - 3 * hour - 12 * minute), tpm: 82400, tpm_time: iso(end - 2 * hour - 28 * minute) },
    minutes_60: throughputMinutes,
  },
  day: Array.from({ length: 24 }, (_, i) => {
    const time = firstHour + (i - 3) * hour;
    return bucket(time, hour, i === 23, totals(modelSeries.filter((point) => point.hour === iso(time))));
  }),
  days: Array.from({ length: 24 }, (_, i) => {
    const width = 24 * hour;
    const time = firstHour - (23 - i) * width;
    return bucket(time, width, i === 23, i === 23 ? totals(groups) : { requests: 370 + i * 13, failed_requests: i === 14 ? 34 : i % 5 });
  }),
};
const fixtures = {
  preferences: { request_page_size: 11 }, health,
  apiKeyInfo: { api_key_tracking_enabled: true, api_key_uses_default_secret: false,
    api_key_labels: { 'demo:0': 'Dev tools', 'demo:1': 'Automation', 'demo:2': 'Playground' } },
  statsInitial: { generated_at: iso(end), last_used: iso(end), models: groups, summary: totals(groups),
    all_models: models.map(({ model }) => model), sources: [...new Set(models.map(({ source }) => source))], bucket_seconds: 3600 },
  statsTrends: { model_series: modelSeries, bucket_seconds: 3600 },
  statsGroups: { items: groups, total: groups.length },
  requests: { generated_at: iso(end), total: totals(groups).requests, offset: 0, limit: 11, items: calls.slice(-11).reverse() },
  costs: { summary: totals(costs), models: costs, price_book_revision: 7 },
  priceBook: { prices, revision: 7, saved_at: iso(end - hour),
    last_sync: { completed_at: iso(end - 2 * hour), observed: 6, matched: 6, updated: 5, skipped_manual: 1 },
    sync_settings: { provider_priority: [], ignored_suffixes: [], mappings: [] } },
};

const host = startDashboardServer({ dashboardHTML, pluginId: 'tokens-statistic', fixtures });
const shots = new Map();
let browser;
try {
  const url = await host.ready;
  browser = await chromium.launch({ executablePath: chrome, headless: true, args: ['--disable-component-update'] });
  for (const [device, viewport] of Object.entries({ desktop: { width: 1260, height: 1000 }, mobile: { width: 390, height: 844 } })) {
    for (const [language, locale] of Object.entries({ cn: 'zh-CN', en: 'en-US' })) {
      const mobile = device === 'mobile';
      const context = await browser.newContext({ viewport, locale, timezoneId: 'Asia/Shanghai', colorScheme: 'light',
        deviceScaleFactor: 2, isMobile: mobile, hasTouch: mobile, reducedMotion: 'no-preference', acceptDownloads: false, serviceWorkers: 'block' });
      try {
        await context.route('**/*', (route) => new URL(route.request().url()).origin === new URL(url).origin ? route.continue() : route.abort());
        const page = await context.newPage();
        const errors = [];
        page.on('pageerror', (error) => errors.push(error.message));
        await page.clock.setFixedTime(end);
        await page.goto(url);
        await authenticate(page, { key: 'preview-demo-only', managementBase: host.managementBase,
          waitFor: ['stats/initial', 'stats/trends', 'stats/health', 'stats/groups', 'requests', 'prices', 'costs'] });
        const { requests, failed_requests } = fixtures.statsInitial.summary;
        const localeCatalog = locales[language === 'cn' ? 'zh-CN' : 'en'];
        await page.waitForFunction(({ requests, failed_requests, title }) =>
          document.getElementById('totalCalls').textContent.replace(/\D/g, '') === String(requests) &&
          document.getElementById('failedCalls').textContent === String(failed_requests) &&
          document.querySelector('.analysis-section h2').textContent === title &&
          document.querySelectorAll('#analysisPlot rect, #analysisPlot path').length > 4 &&
          document.querySelectorAll('#rpmSpark .spark-bar').length === 60 &&
          document.querySelector('#healthRows').children.length >= 3 &&
          document.querySelectorAll('#requestRows tr').length === 11 && document.querySelectorAll('#groups tr').length === 6,
        { requests, failed_requests, title: localeCatalog['analysis.title'] });
        // Park the pointer before scrolling sections into view, so the chart does not pick up a hover tooltip.
        await page.mouse.move(0, 0);
        await page.evaluate(() => document.fonts.ready.then(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))));
        const options = { animations: 'disabled', caret: 'hide' };
        const shot = (name, png) => shots.set(`${device}/${language}/dashboard-${name}.png`, png);
        if (mobile) {
          shot('cards', await page.locator('.cards').screenshot(options));
        } else {
          const cards = await page.locator('.cards').boundingBox();
          shot('cards', await page.screenshot({ ...options, clip: { x: 0, y: 0, width: viewport.width, height: Math.ceil(cards.y + cards.height + 12) } }));
        }
        const healthPanel = page.locator('#healthPanel');
        // Freeze the actual indicator animation at one frame instead of wiping out its particles.
        const particleCount = await healthPanel.locator('#healthFill').evaluate((fill) => {
          const particles = fill.getAnimations({ subtree: true }).filter((animation) => animation.animationName?.startsWith('hp-flow'));
          for (const particle of particles) {
            particle.pause();
            particle.currentTime = 3200;
          }
          return particles.length;
        });
        assert(particleCount > 0, 'Health animation is missing');
        shot('health', await healthPanel.screenshot({ ...options, animations: 'allow' }));
        for (const [name, selector] of Object.entries({ throughput: '#throughputPanel', analysis: '.analysis-section',
          requests: '.request-panel', dimensions: '.dimension-panel' })) {
          shot(name, await page.locator(selector).screenshot(options));
        }
        await page.locator('#pricingButton').click();
        const dialog = page.locator('#pricingDialog[open]');
        await dialog.waitFor();
        await page.waitForFunction(({ mobile, model }) => (document.querySelector(mobile ? '#priceCardList' : '#priceList').textContent.includes(model)),
          { mobile, model: models[0].model });
        await dialog.locator('#priceSearch').blur();
        shot('pricing', await dialog.screenshot(options));
        assert.deepEqual(errors, [], `${device}/${language}: dashboard JavaScript errors`);
      } finally {
        await context.close();
      }
    }
  }
} finally {
  await browser?.close();
  host.close();
}

// Keep the old images untouched if any view failed or the docs list changed.
assert.deepEqual([...shots.keys()].sort(), expectedFiles, 'Screenshot paths must agree with preview.md');
for (const [name, png] of shots) {
  const destination = join(output, name);
  await mkdir(dirname(destination), { recursive: true });
  await writeFile(destination, png);
  console.log(`${name}: ${png.readUInt32BE(16)} × ${png.readUInt32BE(20)}`);
}
