import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';
import { readDashboardFile, startDashboardServer, authenticate, installExportCapture, waitForExports, readCapturedExports } from './helpers.mjs';

const [htmlPath, chromePath] = process.argv.slice(2);
if (!htmlPath || !chromePath) {
  throw new Error('usage: node test/dashboard_accounting_e2e.mjs <dashboard-html-path> <google-chrome-path>');
}

const dashboardHTML = await readDashboardFile(htmlPath);
const GOOD_KEY = 'accounting-e2e-key';
const MODEL = 'gpt-5';
const seenRequests = [];
const capture = { putPrices: [], postSync: [], postPreferences: [] };

const dstDaySeries = [
  { hour: '2026-11-01T04:00:00Z', bucket_start: '2026-11-01T04:00:00Z', bucket_end: '2026-11-01T05:00:00Z', model: MODEL, requests: 2, failed_requests: 0, input_tokens: 100, output_tokens: 20, cached_tokens: 50, cache_read_tokens: 50, cache_creation_tokens: 0, total_tokens: 120, cache_rate_numerator: 50, cache_rate_denominator: 100, total_latency_ns: 1_000_000_000, latency_samples: 2, total_ttft_ns: 200_000_000, ttft_samples: 2 },
  { hour: '2026-11-01T05:00:00Z', bucket_start: '2026-11-01T05:00:00Z', bucket_end: '2026-11-01T06:00:00Z', model: MODEL, requests: 3, failed_requests: 0, input_tokens: 200, output_tokens: 40, cached_tokens: 100, cache_read_tokens: 100, cache_creation_tokens: 0, total_tokens: 240, cache_rate_numerator: 100, cache_rate_denominator: 200, total_latency_ns: 1_500_000_000, latency_samples: 3, total_ttft_ns: 300_000_000, ttft_samples: 3 },
  { hour: '2026-11-01T06:00:00Z', bucket_start: '2026-11-01T06:00:00Z', bucket_end: '2026-11-01T07:00:00Z', model: MODEL, requests: 5, failed_requests: 0, input_tokens: 300, output_tokens: 60, cached_tokens: 150, cache_read_tokens: 150, cache_creation_tokens: 0, total_tokens: 360, cache_rate_numerator: 150, cache_rate_denominator: 300, total_latency_ns: 2_500_000_000, latency_samples: 5, total_ttft_ns: 500_000_000, ttft_samples: 5 },
  { hour: '2026-11-01T07:00:00Z', bucket_start: '2026-11-01T07:00:00Z', bucket_end: '2026-11-01T08:00:00Z', model: MODEL, requests: 1, failed_requests: 0, input_tokens: 50, output_tokens: 10, cached_tokens: 0, cache_read_tokens: 0, cache_creation_tokens: 0, total_tokens: 60, cache_rate_numerator: 0, cache_rate_denominator: 50, total_latency_ns: 500_000_000, latency_samples: 1, total_ttft_ns: 100_000_000, ttft_samples: 1 },
];

const groupItemsGenerate = [
  {
    model: MODEL, provider: 'openai', executor_type: 'openai', source: 'cli', auth_type: 'api_key',
    service_tier: 'priority', reasoning_effort: 'high', requests: 8, failed_requests: 0,
    input_tokens: 500, output_tokens: 100, reasoning_tokens: 20, cache_read_tokens: 250, cache_creation_tokens: 0, total_tokens: 600,
    average_ttft_ns: 100_000_000, average_latency_ns: 500_000_000,
    estimated_cost: { requests: 8, priced_requests: 8, unpriced_requests: 0, input_usd: 1.0, output_usd: 2.0, cache_read_usd: 0.25, cache_creation_usd: 0, reasoning_usd: 0.5, total_usd: 3.25, reported_cost_usd: 4.1, coverage: 'complete' },
    price_sources: ['models.dev (priority)'],
  },
  {
    model: MODEL, provider: 'custom-gateway', executor_type: 'custom-gateway', source: 'relay', auth_type: 'api_key',
    service_tier: 'standard', reasoning_effort: '', requests: 3, failed_requests: 0,
    input_tokens: 150, output_tokens: 30, reasoning_tokens: 0, cache_read_tokens: 50, cache_creation_tokens: 0, total_tokens: 180,
    average_ttft_ns: 100_000_000, average_latency_ns: 500_000_000,
    estimated_cost: { requests: 3, priced_requests: 3, partially_priced_requests: 1, unpriced_requests: 0, input_usd: 0.3, output_usd: 0.15, cache_read_usd: 0.0, cache_creation_usd: 0, total_usd: 0.45, coverage: 'partial' },
    price_sources: ['custom'],
  },
];

const requestsGenerate = [
  {
    sequence: 10, time: '2026-11-01T11:30:00Z', model: MODEL, provider: 'unknown', executor_type: 'custom-gateway',
    source: 'relay', result: '成功', failed: false,
    effective_service_tier: 'priority', service_tier: 'standard', speed: 'fast', operation: 'generate', generate: true,
    input_tokens: 300, output_tokens: 60, reasoning_tokens: 0, cache_read_tokens: 150, cached_tokens: 150, cache_creation_tokens: 0, total_tokens: 360,
    latency_ns: 500_000_000, ttft_ns: 100_000_000, tps: 120, cache_hit: true,
    accounting: { status: 'classified', cache_included_in_input: true },
    estimated_cost: { priced: true, source: 'custom', accounting_mode: 'token_breakdown', input_usd: 0.3, output_usd: 0.15, cache_read_usd: 0, cache_creation_usd: 0, total_usd: 0.45, coverage: 'partial', missing_reasons: ['missing_speed_tier:fast'], price_speed_tier: 'fast', reported_cost_usd: 0.55 },
  },
];

const requestsNonGenerate = [
  {
    sequence: 11, time: '2026-11-01T11:35:00Z', model: MODEL, provider: 'openai', executor_type: 'openai',
    source: 'cli', result: '成功', failed: false, operation: 'prewarm', generate: false,
    input_tokens: 40, output_tokens: 0, reasoning_tokens: 0, cache_read_tokens: 0, cached_tokens: 0, cache_creation_tokens: 0, total_tokens: 40,
    latency_ns: 50_000_000, ttft_ns: 50_000_000, tps: 0, cache_hit: false,
    accounting: { status: 'classified', cache_included_in_input: true },
  },
];


// Component subtotals overlap reasoning and TTL details; they must not be added twice.
function assertCostInvariant(cost) {
  const total = ['input_usd', 'output_usd', 'cache_read_usd', 'cache_creation_usd'].reduce((sum, key) => sum + Number(cost[key] || 0), 0);
  assert.ok(Math.abs(total - cost.total_usd) < 1e-10, 'cost components must sum to total');
  if (cost.requests !== undefined) {
    assert.equal(cost.priced_requests + cost.unpriced_requests, cost.requests);
    assert.ok((cost.partially_priced_requests || 0) <= cost.priced_requests);
  }
  assert.ok(['complete', 'partial', 'unpriced'].includes(cost.coverage));
  assert.ok((cost.reasoning_usd || 0) <= cost.output_usd);
}
groupItemsGenerate.forEach((group) => assertCostInvariant(group.estimated_cost));
requestsGenerate.forEach((request) => assertCostInvariant(request.estimated_cost));

const host = startDashboardServer({
  dashboardHTML,
  pluginId: 'accounting-e2e',
  capture,
  fixtures: {
    priceBook: {
      prices: {
        [MODEL]: {
          input: 1.25, output: 10, cache_read: 0.125, cache_creation: 1.5,
          cache_creation_1h: 2.0, input_audio: 15, output_audio: 40, reasoning: 12,
          service_tiers: { priority: { input: 2.5, output: 20, cache_read: 0.25, cache_creation: 3, cache_creation_1h: 4 } },
          speed_tiers: { fast: { input: 3.75, output: 30, cache_read: 0.375, cache_creation: 4.5, reasoning: 36 } },
          context_tiers: [{ threshold: 200000, input: 4, output: 18, cache_read: 0.4, cache_creation: 5, reasoning: 22 }],
          source: 'models.dev',
        },
      },
      revision: 3,
      sync_settings: { provider_priority: ['openai'], ignored_suffixes: ['-thinking'], mappings: [] },
    },
  },
  rawHandler: (request, response, url) => {
    const authHeader = request.headers.authorization || '';
    if (url.pathname.startsWith('/v0/management/plugins/accounting-e2e/') && authHeader !== `Bearer ${GOOD_KEY}`) {
      return false;
    }
    if (url.pathname.startsWith('/v0/management/plugins/accounting-e2e/')) {
      seenRequests.push({ path: url.pathname, params: Object.fromEntries(url.searchParams.entries()) });
    }
    const scope = url.searchParams.get('scope') || 'generate';
    if (url.pathname === '/v0/management/plugins/accounting-e2e/stats/initial') {
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify({
        generated_at: '2026-11-01T12:00:00.000Z',
        last_used: '2026-11-01T11:30:00.000Z',
        models: [{ model: MODEL, provider: 'openai', executor_type: 'openai', requests: scope === 'non_generate' ? 1 : 11, input_tokens: 650, output_tokens: 130, cache_read_tokens: 300, total_tokens: 780, cache_rate_numerator: 300, cache_rate_denominator: 650, total_latency_ns: 5_500_000_000, latency_samples: 11, total_ttft_ns: 1_100_000_000, ttft_samples: 11 }],
        all_models: [MODEL],
        sources: ['cli', 'relay'],
        bucket_seconds: 3600,
      }));
      return true;
    }
    if (url.pathname === '/v0/management/plugins/accounting-e2e/stats/trends') {
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify({ model_series: dstDaySeries, bucket_seconds: 3600 }));
      return true;
    }
    if (url.pathname === '/v0/management/plugins/accounting-e2e/stats/groups') {
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify({ items: scope === 'non_generate' ? [] : groupItemsGenerate, total: scope === 'non_generate' ? 0 : 2 }));
      return true;
    }
    if (url.pathname === '/v0/management/plugins/accounting-e2e/export') {
      const items = scope === 'non_generate' ? requestsNonGenerate : (scope === 'all' ? requestsGenerate.concat(requestsNonGenerate) : requestsGenerate);
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify({ requests: items, groups: scope === 'non_generate' ? [] : groupItemsGenerate, price_book_revision: 3, high_water: 11, data_generation: 0 }));
      return true;
    }
    if (url.pathname === '/v0/management/plugins/accounting-e2e/requests') {
      const items = scope === 'non_generate' ? requestsNonGenerate : (scope === 'all' ? requestsGenerate.concat(requestsNonGenerate) : requestsGenerate);
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify({ generated_at: '2026-11-01T12:00:00.000Z', range: 'custom', total: items.length, offset: 0, limit: 100, items }));
      return true;
    }
    if (url.pathname === '/v0/management/plugins/accounting-e2e/costs') {
      response.writeHead(200, { 'content-type': 'application/json' });
      const costResponse = {
        summary: { requests: 11, priced_requests: 11, partially_priced_requests: 1, unpriced_requests: 0, input_usd: 1.3, output_usd: 2.15, cache_read_usd: 0.25, reasoning_usd: 0.5, total_usd: 3.7, coverage: 'partial', reported_cost_usd: 4.65 },
        models: [{ model: MODEL, provider: 'openai', requests: 11, priced_requests: 11, partially_priced_requests: 1, unpriced_requests: 0, input_usd: 1.3, output_usd: 2.15, cache_read_usd: 0.25, reasoning_usd: 0.5, total_usd: 3.7, coverage: 'partial', reported_cost_usd: 4.65 }],
        price_book_revision: 3,
      };
      assertCostInvariant(costResponse.summary);
      costResponse.models.forEach(assertCostInvariant);
      response.end(JSON.stringify(costResponse));
      return true;
    }
    return false;
  },
});

const dashboardURL = await host.ready;
const browser = await chromium.launch({ executablePath: chromePath, headless: true });

try {
  const context = await browser.newContext({ locale: 'en-US', timezoneId: 'America/New_York' });
  installExportCapture(context);
  await context.addInitScript(() => {
    window.__canvasTextCalls = [];
    const origFillText = CanvasRenderingContext2D.prototype.fillText;
    CanvasRenderingContext2D.prototype.fillText = function (text, x, y, maxWidth) {
      window.__canvasTextCalls.push(String(text));
      return origFillText.call(this, text, x, y, maxWidth);
    };
  });

  const page = await context.newPage();
  const pageErrors = [];
  page.on('pageerror', (error) => pageErrors.push(String(error)));

  await page.clock.install({ time: new Date('2026-11-01T12:00:00.000Z') });
  await page.goto(dashboardURL, { waitUntil: 'domcontentloaded' });
  await authenticate(page, { managementBase: host.managementBase, key: GOOD_KEY });
  await page.waitForFunction(() => document.querySelectorAll('#groups tr').length === 2, undefined, { timeout: 5000 });

  // 1. Verify tz_name sent cleanly & DST fall-back 25-hour Today keeps 25 distinct hourly bars (no 01:00 collision).
  const initialCall = seenRequests.find((r) => r.path.endsWith('/stats/initial'));
  if (!initialCall || initialCall.params.tz_name !== 'America/New_York') {
    throw new Error(`expected tz_name=America/New_York on stats/initial, got ${JSON.stringify(initialCall)}`);
  }
  const hitCount = await page.locator('#analysisHitLayer .bar-hit').count();
  if (hitCount !== 25) {
    throw new Error(`expected 25 distinct hourly bars on America/New_York 2026-11-01 fall-back day, got ${hitCount}`);
  }

  // 2. Verify distinct per-group backend costs & price sources + partial '~' marker + request tier/cache-rate.
  const domState = await page.evaluate(() => ({
    groupRows: Array.from(document.querySelectorAll('#groups tr')).map((tr) => ({
      cost: tr.querySelector('td[data-column="estimated_cost"]')?.textContent || '',
      source: tr.querySelector('td[data-column="price_source"]')?.textContent || '',
    })),
    reqRow: {
      tier: document.querySelector('#requestRows tr td[data-column="service_tier"]')?.textContent || '',
      cost: document.querySelector('#requestRows tr td[data-column="estimated_cost"]')?.textContent || '',
      rate: document.querySelector('#requestRows tr td[data-column="cache_hit_rate"]')?.textContent || '',
    },
  }));
  if (domState.groupRows[0].cost !== '$3.25' || domState.groupRows[0].source !== 'models.dev (priority)') {
    throw new Error(`group 0 backend cost/source mismatch: ${JSON.stringify(domState.groupRows[0])}`);
  }
  if (!domState.groupRows[1].cost.startsWith('~$0.45') || domState.groupRows[1].source !== 'custom') {
    throw new Error(`group 1 partial backend cost/source mismatch: ${JSON.stringify(domState.groupRows[1])}`);
  }
  if (domState.reqRow.tier !== 'priority (fast)' || !domState.reqRow.cost.startsWith('~$0.45') || domState.reqRow.rate !== '50.00%') {
    throw new Error(`request row display mismatch: ${JSON.stringify(domState.reqRow)}`);
  }

  // 3. Export CSV + PNG and verify per-group CSV costs and PNG canvas axis labels.
  await page.locator('#exportButton').click();
  await page.locator('#exportCSV').click();
  await waitForExports(page, 2);
  await page.locator('#exportButton').click();
  await page.locator('#exportPNG').click();
  await waitForExports(page, 3);
  const exports = await readCapturedExports(page);
  const modelCsv = exports.find((e) => /^model-details-/.test(e.name || ''));
  const requestCsv = exports.find((e) => /^request-details-/.test(e.name || ''));
  if (!requestCsv?.text.includes('"priority (fast)"')) {
    throw new Error(`request CSV differs from displayed billing tier: ${requestCsv?.text}`);
  }
  if (!modelCsv || !modelCsv.text.includes('models.dev (priority)') || !modelCsv.text.includes('3.25000000') || !modelCsv.text.includes('0.45000000')) {
    throw new Error(`model CSV missing distinct per-group costs/sources: ${modelCsv?.text}`);
  }
  const pngTexts = await page.evaluate(() => window.__canvasTextCalls);
  if (!pngTexts.some((s) => s === 'Calls' || s === 'Tokens') || !pngTexts.includes('100%') || !pngTexts.some((s) => /\d+\/\d+/.test(s))) {
    throw new Error(`exportPNG missing axis labels/ticks: ${JSON.stringify(pngTexts)}`);
  }

  // 4. Edit gpt-5 in Pricing Modal and verify the single-entry PUT /prices (one model, checked against the
  //    version of the entry the form was opened on) preserves speed_tiers + extended rates.
  await page.locator('#pricingButton').click();
  await page.locator('#priceList .price-edit-link').first().click();
  await page.locator('#priceEditInput').fill('2.5');
  await page.locator('#priceEditSave').click();
  await page.waitForFunction(() => !document.getElementById('priceEditDialog').open);
  const put = capture.putPrices[0];
  const putBody = put?.op === 'set' && put?.model === MODEL ? put.price : undefined;
  if (!putBody || putBody.input !== 2.5 || putBody.cache_creation_1h !== 2.0 || putBody.speed_tiers?.fast?.reasoning !== 36 || putBody.context_tiers?.[0]?.reasoning !== 22) {
    throw new Error(`PUT /prices stripped speed_tiers or extended rates: ${JSON.stringify(put)}`);
  }
  if (typeof put.expected_entry_version !== 'string' || put.prices !== undefined || put.sync_settings !== undefined) {
    throw new Error(`PUT /prices must write one entry with its expected version, not the whole book: ${JSON.stringify(put)}`);
  }
  await page.locator('#cancelPricing').click();

  // 5. Switch #scopeFilter to non_generate and verify ?scope=non_generate + prewarm badge.
  seenRequests.length = 0;
  await page.locator('#scopeFilter').selectOption('non_generate', { force: true });
  await page.waitForFunction(() => Boolean(document.querySelector('#requestRows tr td[data-column="model"] .op-badge')), undefined, { timeout: 5000 });
  const badgeText = await page.locator('#requestRows tr td[data-column="model"] .op-badge').first().textContent();
  if (badgeText !== 'prewarm') {
    throw new Error(`expected prewarm op-badge on non_generate request, got ${JSON.stringify(badgeText)}`);
  }
  const nonGenStats = seenRequests.find((r) => r.path.endsWith('/stats/initial'));
  const nonGenHealth = seenRequests.find((r) => r.path.endsWith('/stats/health'));
  if (nonGenStats?.params?.scope !== 'non_generate' || nonGenHealth?.params?.scope !== 'non_generate') {
    throw new Error(`expected scope=non_generate across stats and health endpoints, got stats=${JSON.stringify(nonGenStats)} health=${JSON.stringify(nonGenHealth)}`);
  }

  if (pageErrors.length) {
    throw new Error(`unexpected page errors: ${pageErrors.join(' | ')}`);
  }
} finally {
  await browser.close();
  host.close();
}
