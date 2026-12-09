import { chromium } from 'playwright-core';
import { readDashboardFile, startDashboardServer, authenticate, defaultFixtures, installExportCapture } from './helpers.mjs';

const [htmlPath, chromePath] = process.argv.slice(2);
if (!htmlPath || !chromePath) {
  throw new Error('usage: node test/dashboard_analysis_fixes.mjs <dashboard-html-path> <google-chrome-path>');
}

const dashboardHTML = await readDashboardFile(htmlPath);
const GOOD_KEY = 'analysis-fixes-key';
const CLAUDE_MODEL = 'claude-write-only';

let savedPreferences = {};
const preferencePosts = [];
const groupsRequests = [];
const trendRequests = [];
let holdTrendGate = null;

function releaseHeldTrend() {
  if (holdTrendGate) {
    holdTrendGate.resolve();
    holdTrendGate = null;
  }
}

const claudePointMinute601 = {
  hour: '2026-08-23T10:01:00Z',
  model: CLAUDE_MODEL,
  requests: 2,
  failed_requests: 0,
  input_tokens: 1000,
  output_tokens: 200,
  cached_tokens: 500,
  cache_read_tokens: 0,
  cache_creation_tokens: 500,
  total_tokens: 1700,
  total_latency_ns: 12345000000,
  latency_samples: 1,
  total_ttft_ns: 500000000,
  ttft_samples: 1,
  cache_rate_numerator: 0,
  cache_rate_denominator: 1500,
};

let currentPoints = [claudePointMinute601];
let includeUntitledModel = false;

const base = defaultFixtures({ model: CLAUDE_MODEL });

const host = startDashboardServer({
  dashboardHTML,
  pluginId: 'analysis-fixes-test',
  fixtures: base,
  rawHandler: (request, response, url) => {
    const authHeader = request.headers.authorization || '';
    const key = authHeader.startsWith('Bearer ') ? authHeader.slice(7) : '';
    if (url.pathname.startsWith('/v0/management/plugins/analysis-fixes-test/') && key !== GOOD_KEY) {
      return false;
    }

    if (url.pathname === '/v0/management/plugins/analysis-fixes-test/preferences') {
      if (request.method === 'POST') {
        let body = '';
        request.setEncoding('utf8');
        request.on('data', (c) => { body += c; });
        request.on('end', () => {
          const parsed = JSON.parse(body || '{}');
          preferencePosts.push(parsed);
          savedPreferences = parsed;
          response.writeHead(200, { 'content-type': 'application/json' });
          response.end(JSON.stringify(savedPreferences));
        });
        return true;
      }
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify(savedPreferences));
      return true;
    }

    if (url.pathname === '/v0/management/plugins/analysis-fixes-test/stats/initial') {
      const scopeModel = url.searchParams.get('scope_model') || '';
      const models = [{
        model: CLAUDE_MODEL,
        provider: 'claude',
        executor_type: 'anthropic',
        requests: currentPoints.reduce((s, p) => s + p.requests, 0),
        failed_requests: 0,
        input_tokens: currentPoints.reduce((s, p) => s + p.input_tokens, 0),
        output_tokens: currentPoints.reduce((s, p) => s + p.output_tokens, 0),
        cached_tokens: currentPoints.reduce((s, p) => s + p.cached_tokens, 0),
        cache_read_tokens: 0,
        cache_creation_tokens: currentPoints.reduce((s, p) => s + p.cache_creation_tokens, 0),
        total_tokens: currentPoints.reduce((s, p) => s + p.total_tokens, 0),
        average_latency_ns: 12345000000,
        average_ttft_ns: 500000000,
        cache_rate_numerator: 0,
        cache_rate_denominator: 1500 * currentPoints.length,
      }];
      if (includeUntitledModel && !scopeModel) {
        models.push({
          model: '',
          provider: 'openai',
          requests: 3,
          input_tokens: 500,
          output_tokens: 100,
          total_tokens: 600,
          cache_rate_numerator: 0,
          cache_rate_denominator: 500,
        });
      }
      const gran = url.searchParams.get('granularity') || '';
      const bucketSeconds = gran === 'minute' ? 60 : 3600;
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify({
        generated_at: '2026-08-23T12:00:00.000Z',
        last_used: '2026-08-23T14:02:00.000Z',
        bucket_seconds: bucketSeconds,
        models,
        all_models: [CLAUDE_MODEL],
        sources: ['cli'],
        series: currentPoints.map((p) => ({ ...p })),
      }));
      return true;
    }

    if (url.pathname === '/v0/management/plugins/analysis-fixes-test/stats/trends') {
      const gran = url.searchParams.get('granularity') || '';
      const bucketSeconds = gran === 'minute' ? 60 : 3600;
      trendRequests.push({
        start: url.searchParams.get('start') || '',
        end: url.searchParams.get('end') || '',
        granularity: gran,
      });
      const sendTrends = () => {
        response.writeHead(200, { 'content-type': 'application/json' });
        response.end(JSON.stringify({
          bucket_seconds: bucketSeconds,
          model_series: currentPoints.map((p) => ({ ...p })),
        }));
      };
      if (holdTrendGate) {
        holdTrendGate.promise.then(sendTrends);
      } else {
        sendTrends();
      }
      return true;
    }

    if (url.pathname === '/v0/management/plugins/analysis-fixes-test/stats/groups') {
      const scopeModel = url.searchParams.get('scope_model') || '';
      const localModel = url.searchParams.get('model') || '';
      groupsRequests.push({ scopeModel, localModel });
      let items = [{
        model: CLAUDE_MODEL,
        provider: 'claude',
        source: 'cli',
        executor_type: 'anthropic',
        auth_type: 'api_key',
        service_tier: '',
        reasoning_effort: '',
        requests: currentPoints.reduce((s, p) => s + p.requests, 0),
        failed_requests: 0,
        input_tokens: 1000,
        output_tokens: 200,
        reasoning_tokens: 0,
        cache_read_tokens: 0,
        cache_creation_tokens: 500,
        total_tokens: 1700,
        average_ttft_ns: 500000000,
        average_latency_ns: 12345000000,
        api_key_ref: 'g1:ab',
        api_key: '',
        api_key_status: 'available',
        estimated_cost: {
          requests: currentPoints.reduce((s, p) => s + p.requests, 0),
          priced_requests: currentPoints.reduce((s, p) => s + p.requests, 0),
          unpriced_requests: 0,
          coverage: 'complete',
          input_usd: 0.003,
          output_usd: 0.003,
          cache_read_usd: 0,
          cache_creation_usd: 0.001875,
          total_usd: 0.007875,
        },
        price_sources: ['manual'],
      }];
      if (includeUntitledModel) {
        items.push({
          model: '',
          provider: 'openai',
          source: 'cli',
          executor_type: 'openai',
          auth_type: 'api_key',
          service_tier: '',
          reasoning_effort: '',
          requests: 3,
          failed_requests: 0,
          input_tokens: 500,
          output_tokens: 100,
          reasoning_tokens: 0,
          cache_read_tokens: 0,
          cache_creation_tokens: 0,
          total_tokens: 600,
          average_ttft_ns: 200000000,
          average_latency_ns: 800000000,
          api_key_ref: 'g1:ab',
          api_key: '',
          api_key_status: 'available',
          estimated_cost: {
            requests: 3,
            priced_requests: 3,
            unpriced_requests: 0,
            coverage: 'complete',
            input_usd: 0.001,
            output_usd: 0.001,
            cache_read_usd: 0,
            cache_creation_usd: 0,
            total_usd: 0.002,
          },
          price_sources: ['manual'],
        });
      }
      const activeModel = scopeModel || localModel;
      if (activeModel) {
        items = items.filter((it) => (activeModel === '__untitled__' ? it.model === '' : it.model === activeModel));
      }
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify({ items, total: items.length }));
      return true;
    }

    if (url.pathname === '/v0/management/plugins/analysis-fixes-test/costs') {
      const models = [{
        model: CLAUDE_MODEL,
        provider: 'claude',
        requests: 2,
        priced_requests: 2,
        unpriced_requests: 0,
        input_usd: 0.003,
        output_usd: 0.003,
        cache_read_usd: 0,
        cache_creation_usd: 0.001875,
        total_usd: 0.007875,
      }];
      if (includeUntitledModel) {
        models.push({
          model: '',
          provider: 'openai',
          requests: 3,
          priced_requests: 3,
          unpriced_requests: 0,
          input_usd: 0.001,
          output_usd: 0.001,
          cache_read_usd: 0,
          cache_creation_usd: 0,
          total_usd: 0.002,
        });
      }
      const summary = models.reduce((acc, m) => ({
        requests: acc.requests + m.requests,
        priced_requests: acc.priced_requests + m.priced_requests,
        unpriced_requests: acc.unpriced_requests + m.unpriced_requests,
        total_usd: acc.total_usd + m.total_usd,
      }), { requests: 0, priced_requests: 0, unpriced_requests: 0, total_usd: 0 });
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify({
        summary,
        models,
        price_book_revision: 1,
      }));
      return true;
    }

    if (url.pathname === '/v0/management/plugins/analysis-fixes-test/prices' && request.method === 'GET') {
      response.writeHead(200, { 'content-type': 'application/json' });
      response.end(JSON.stringify({
        revision: 1,
        prices: {
          [CLAUDE_MODEL]: { input: 3, output: 15, cache_read: 0.3, cache_creation: 3.75, source: 'manual' },
          '未标记模型': { input: 2, output: 4, source: 'manual' },
        },
        sync_settings: { provider_priority: [], ignored_suffixes: [], mappings: [] },
      }));
      return true;
    }

    return false;
  },
});

const dashboardURL = await host.ready;
const browser = await chromium.launch({ executablePath: chromePath, headless: true });

try {
  const context = await browser.newContext({ locale: 'zh-CN', timezoneId: 'UTC', viewport: { width: 1280, height: 900 } });
  installExportCapture(context);
  const page = await context.newPage();
  const pageErrors = [];
  page.on('pageerror', (error) => pageErrors.push(String(error)));

  await page.clock.install({ time: new Date('2026-08-23T12:00:00.000Z') });
  await page.goto(dashboardURL, { waitUntil: 'domcontentloaded' });
  await authenticate(page, { managementBase: host.managementBase, key: GOOD_KEY, waitFor: ['stats/initial', 'stats/trends', 'requests', 'stats/groups', 'costs', 'prices'] });

  // 1440-minute dense chart: switch to minute -> single call at index 601 must draw a bar,
  // render a visible single-point symbol on line series (>36 buckets), expose non-empty hit rect,
  // and agree with Metric Card cache rate (0.00% vs 0.0%) for Claude write-only cache.
  const granButton = page.locator('.granularity-select .enhanced-select-button');
  const listboxId = await granButton.getAttribute('aria-controls');
  const granMenu = page.locator(`#${listboxId}`);
  await granButton.click();
  await granMenu.waitFor({ state: 'visible' });
  await Promise.all([
    page.waitForResponse((res) =>
      new URL(res.url()).pathname === `${host.managementBase}/stats/trends` &&
      new URL(res.url()).searchParams.get('granularity') === 'minute',
    ),
    granMenu.locator('[role="option"][data-index="0"]').click(),
  ]);

  // Turn on totalTokens so single-point line renders too.
  await page.locator('.series-key-button[data-series="totalTokens"]').click();
  await page.waitForFunction(() => Boolean(document.querySelector('#analysisHitLayer .bar-hit[data-index="601"]')) && document.querySelectorAll('#analysisPlot circle.analysis-symbol').length >= 1, undefined, { timeout: 5000 }).catch(() => {});

  const cardCacheRate = await page.locator('#cacheRate').textContent();
  if (cardCacheRate !== '0.00%') {
    throw new Error(`expected Metric Card cacheRate "0.00%", got "${cardCacheRate}"`);
  }

  const denseState = await page.evaluate(() => {
    const plot = document.getElementById('analysisPlot');
    const hitLayer = document.getElementById('analysisHitLayer');
    const bars = Array.from(plot.querySelectorAll('.analysis-bar'));
    const symbols = Array.from(plot.querySelectorAll('circle.analysis-symbol'));
    const hits = Array.from(hitLayer.querySelectorAll('.bar-hit'));
    const hit601 = hits.find((h) => Number(h.dataset.index) === 601);
    return {
      barCount: bars.length,
      symbolCount: symbols.length,
      hit601Present: Boolean(hit601),
      hit601Label: hit601 ? hit601.getAttribute('aria-label') : '',
    };
  });
  if (denseState.barCount < 1 || denseState.symbolCount < 1 || !denseState.hit601Present) {
    throw new Error(`dense 1440-minute chart dropped single bucket 601 or single-point dot: ${JSON.stringify(denseState)}`);
  }
  if (!denseState.hit601Label.includes('0.0%') || denseState.hit601Label.includes('无请求')) {
    throw new Error(`hit 601 aria-label mismatch (expected 0.0% cache rate and non-empty call): "${denseState.hit601Label}"`);
  }
  await page.locator('#analysisHitLayer .bar-hit[data-index="601"]').hover();
  const tooltipText = await page.locator('#tooltip').textContent();
  if (!tooltipText.includes('0.0%') || tooltipText.includes('无请求')) {
    throw new Error(`hovering minute 601 tooltip mismatch: "${tooltipText}"`);
  }

  // Add 4h gap + two adjacent buckets at 14:01Z & 14:02Z; enable latency (12.345 s) + percent axes ->
  // verify empty gap creates >=2 separate paths (does NOT bridge straight across 4h gap),
  // and verify right dual-Y axes align cleanly with zero overlap/clipping.
  currentPoints = [
    claudePointMinute601,
    { ...claudePointMinute601, hour: '2026-08-23T14:01:00Z' },
    { ...claudePointMinute601, hour: '2026-08-23T14:02:00Z' },
  ];
  await Promise.all([
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/trends`),
    page.locator('#refreshButton').click(),
  ]);
  await page.locator('.series-key-button[data-series="latency"]').click();
  await page.waitForFunction(() => document.querySelectorAll('#analysisChart path.analysis-line.count').length === 2 && Boolean(document.querySelector('#analysisChart .analysis-latency-axis')), undefined, { timeout: 5000 }).catch(() => {});

  const geometry = await page.evaluate(() => {
    const svg = document.getElementById('analysisChart');
    const vb = svg.viewBox.baseVal;
    const gridLine = svg.querySelector('.chart-grid');
    const latAxis = svg.querySelector('.analysis-latency-axis');
    const pctAxis = svg.querySelector('.analysis-percent-axis');
    const latLabels = Array.from(svg.querySelectorAll('.analysis-latency-label')).map((n) => {
      const r = n.getBBox();
      return { text: n.textContent, left: r.x, right: r.x + r.width };
    });
    const pctLabels = Array.from(svg.querySelectorAll('.analysis-percent-label')).map((n) => {
      const r = n.getBBox();
      return { text: n.textContent, left: r.x, right: r.x + r.width };
    });
    const tokenPaths = Array.from(svg.querySelectorAll('path.analysis-line.count'));
    return {
      svgWidth: vb.width,
      gridX2: gridLine ? Number(gridLine.getAttribute('x2')) : null,
      latAxisX1: latAxis ? Number(latAxis.getAttribute('x1')) : null,
      pctAxisX1: pctAxis ? Number(pctAxis.getAttribute('x1')) : null,
      maxLatRight: Math.max(...latLabels.map((l) => l.right)),
      maxPctRight: Math.max(...pctLabels.map((l) => l.right)),
      tokenPathCount: tokenPaths.length,
    };
  });
  const tokenPathCount = geometry.tokenPathCount;
  if (tokenPathCount !== 2) {
    throw new Error(`expected 2 disconnected segments across 4h gap, got ${geometry.tokenPathCount}: ${JSON.stringify(geometry)}`);
  }
  const denseSymbolCheck = await page.evaluate(() => {
    const circles = Array.from(document.querySelectorAll('#analysisPlot circle.analysis-symbol'));
    const byStroke = {};
    for (const c of circles) {
      const s = c.getAttribute('stroke') || '';
      byStroke[s] = (byStroke[s] || 0) + 1;
    }
    return { total: circles.length, byStroke, radii: Array.from(new Set(circles.map((c) => c.getAttribute('r')))) };
  });
  // In dense 1440-minute mode (slot < 18), only the isolated single-point segment (10:01Z) gets 1 hollow dot per visible line metric (4 metrics: latency, successRate, cacheRate, totalTokens); the 2-point contiguous segment (14:01Z-14:02Z) gets 0 dots.
  if (denseSymbolCheck.total !== 4 || denseSymbolCheck.radii.join(',') !== '3' || Object.values(denseSymbolCheck.byStroke).some((n) => n !== 1)) {
    throw new Error(`dense 1440-minute chart must draw 1 hollow r=3 symbol per isolated segment and 0 on contiguous segments: ${JSON.stringify(denseSymbolCheck)}`);
  }
  if (geometry.gridX2 !== geometry.latAxisX1) {
    throw new Error(`latency axis x1 must equal grid x2: ${JSON.stringify(geometry)}`);
  }
  if (!(geometry.maxLatRight < geometry.pctAxisX1 - 2) || !(geometry.maxPctRight <= geometry.svgWidth)) {
    throw new Error(`dual right Y-axes overlapped or clipped: ${JSON.stringify(geometry)}`);
  }
  await page.locator('.series-key-button[data-series="latency"]').click();
  await page.locator('.series-key-button[data-series="totalTokens"]').click();

  // All series hidden -> must render empty message "已隐藏全部序列".
  const pressedKeys = page.locator('.series-key-button[aria-pressed="true"]');
  while (await pressedKeys.count() > 0) {
    await pressedKeys.first().click();
  }
  const hiddenText = await page.locator('#analysisPlot').textContent();
  if (!hiddenText.includes('已隐藏全部序列')) {
    throw new Error(`expected all-hidden prompt in #analysisPlot, got "${hiddenText}"`);
  }
  await page.locator('.series-key-button[data-series="requests"]').click();
  await page.locator('.series-key-button[data-series="successRate"]').click();
  await page.locator('.series-key-button[data-series="cacheRate"]').click();

  // Single-model drill-down while /stats/trends is held on range switch -> must NOT flash "该时间段内暂无调用记录".
  await page.locator('.dimension-table .model-cell').first().click();
  let resolveTrendHold;
  holdTrendGate = { promise: new Promise((resolve) => { resolveTrendHold = resolve; }), resolve: resolveTrendHold };
  const trendCountBeforeHold = trendRequests.length;
  await page.locator('#rangeButton').click();
  await page.locator('[data-range-preset="last_5_hours"]').click();
  const fiveHourInitial = page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/initial`);
  await page.locator('#confirmDateRange').click();
  await fiveHourInitial;
  while (trendRequests.length === trendCountBeforeHold) {
    await new Promise((r) => setTimeout(r, 15));
  }
  const midFlightPlotText = await page.locator('#analysisPlot').textContent();
  if (midFlightPlotText.includes('暂无调用记录')) {
    throw new Error(`single-model drill-down flashed noCalls while /stats/trends was loading: "${midFlightPlotText}"`);
  }
  const fiveHourTrend = page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/trends`);
  releaseHeldTrend();
  await fiveHourTrend;

  // Rolling preset (last_5_hours) 15s tick advances #status timestamp/range.
  const statusBeforeTick = await page.locator('#status').textContent();
  const tickInitial = page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/initial`);
  const tickGroups = page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/groups`);
  const tickCosts = page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/costs`);
  await page.clock.fastForward(15500);
  await Promise.all([tickInitial, tickGroups, tickCosts]);
  await page.waitForFunction((prev) => document.getElementById('status')?.textContent !== prev, statusBeforeTick, { timeout: 5000 }).catch(() => {});
  const statusAfterTick = await page.locator('#status').textContent();
  if (statusAfterTick === statusBeforeTick) {
    throw new Error(`rolling preset #status froze across 15s tick: "${statusBeforeTick}"`);
  }
  await Promise.all([
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/groups`),
    page.locator('#resetModelButton').click(),
  ]);

  // Global #modelFilter sends scope_model to /stats/groups and unnamed model shows cost & source.
  includeUntitledModel = true;
  await Promise.all([
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/groups`),
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/costs`),
    page.locator('#refreshButton').click(),
  ]);
  await page.waitForFunction(() => {
    const rows = Array.from(document.querySelectorAll('#groups tr'));
    const target = rows.find((r) => r.querySelector('td[data-column="model"]')?.textContent === '未标记模型');
    const costText = target?.querySelector('td[data-column="estimated_cost"]')?.textContent || '';
    return Boolean(target && costText && costText !== '未定价');
  });
  const untitledRow = await page.evaluate(() => {
    const rows = Array.from(document.querySelectorAll('#groups tr'));
    const target = rows.find((r) => r.querySelector('td[data-column="model"]')?.textContent === '未标记模型');
    if (!target) return null;
    return {
      cost: target.querySelector('td[data-column="estimated_cost"]')?.textContent,
      source: target.querySelector('td[data-column="price_source"]')?.textContent,
    };
  });
  if (!untitledRow || untitledRow.cost === '未定价' || untitledRow.source !== 'manual') {
    throw new Error(`unnamed model row cost/source lookup failed: ${JSON.stringify(untitledRow)}`);
  }

  const modelFilterBtn = page.locator('#modelFilter').locator('..').locator('.enhanced-select-button');
  const modelFilterListId = await modelFilterBtn.getAttribute('aria-controls');
  await modelFilterBtn.click();
  const modelFilterMenu = page.locator(`#${modelFilterListId}`);
  const claudeOpt = modelFilterMenu.locator('[role="option"]').filter({ hasText: CLAUDE_MODEL });
  await Promise.all([
    page.waitForResponse((res) => {
      const u = new URL(res.url());
      return u.pathname === `${host.managementBase}/stats/groups` && u.searchParams.get('scope_model') === CLAUDE_MODEL;
    }),
    claudeOpt.click(),
  ]);
  await page.waitForFunction((expected) => {
    const table = document.querySelector('.dimension-table');
    if (table && table.classList.contains('is-loading')) return false;
    const cells = Array.from(document.querySelectorAll('#groups td[data-column="model"]')).map((n) => n.textContent);
    return cells.length === 1 && cells[0] === expected;
  }, CLAUDE_MODEL, { timeout: 5000 }).catch(() => {});
  const groupModelTexts = await page.locator('#groups td[data-column="model"]').allTextContents();
  if (groupModelTexts.length !== 1 || groupModelTexts[0] !== CLAUDE_MODEL) {
    throw new Error(`global #modelFilter failed to narrow Model details: ${JSON.stringify(groupModelTexts)}`);
  }

  // Hiding Service Health in Display Settings persists across reload.
  await page.locator('#displaySettingsButton').click();
  await Promise.all([
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/preferences` && res.request().method() === 'POST'),
    page.locator('#displaySectionHealth').uncheck(),
  ]);
  const postedSections = preferencePosts[preferencePosts.length - 1]?.hidden_sections || [];
  if (!postedSections.includes('health')) {
    throw new Error(`preferences POST did not include "health": ${JSON.stringify(postedSections)}`);
  }
  await Promise.all([
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/preferences` && res.request().method() === 'GET'),
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/initial`),
    page.reload({ waitUntil: 'domcontentloaded' }),
  ]);
  const healthHiddenAfterReload = await page.locator('#healthPanel').evaluate((el) => el.hidden);
  if (!healthHiddenAfterReload) {
    throw new Error('#healthPanel did not remain hidden after reload');
  }

  // Unified hollow symbols (r=3, stroke-width=1.8): check 24h distribution with gap + 0% value + null cacheRate,
  // theme-reactive fill, flat DOM layering (bars -> all paths incl. halos -> circles), max-reserved-width slot threshold,
  // extreme-point hover/focus hit expansion, hidden-panel / mobile PNG exports, and Canvas 76/77 boundary.
  const makeHourly = (iso, req, failed, cacheNum, cacheDen) => ({
    ...claudePointMinute601,
    hour: iso,
    requests: req,
    failed_requests: failed,
    input_tokens: cacheDen,
    cache_read_tokens: cacheNum,
    cache_creation_tokens: 0,
    cached_tokens: cacheNum,
    total_tokens: cacheDen + 200,
    cache_rate_numerator: cacheNum,
    cache_rate_denominator: cacheDen,
  });
  const screenshotLike24 = [
    makeHourly('2026-08-23T10:00:00Z', 37, 0, 960, 1000),
    makeHourly('2026-08-23T11:00:00Z', 1, 0, 150, 1000),
    makeHourly('2026-08-23T12:00:00Z', 55, 0, 980, 1000),
    makeHourly('2026-08-23T13:00:00Z', 20, 0, 930, 1000),
    makeHourly('2026-08-23T14:00:00Z', 57, 2, 980, 1000),
    makeHourly('2026-08-23T15:00:00Z', 3, 0, 720, 1000),
    makeHourly('2026-08-23T16:00:00Z', 70, 0, 950, 1000),
    makeHourly('2026-08-23T17:00:00Z', 12, 0, 870, 1000),
    makeHourly('2026-08-23T18:00:00Z', 55, 0, 970, 1000),
    makeHourly('2026-08-23T20:00:00Z', 26, 0, 940, 1000),
    makeHourly('2026-08-23T21:00:00Z', 23, 0, 940, 1000),
    makeHourly('2026-08-23T22:00:00Z', 57, 8, 960, 1000),
    makeHourly('2026-08-23T23:00:00Z', 1, 0, 0, 1000),
  ];
  const expected24ActiveBuckets = [10, 11, 12, 13, 14, 15, 16, 17, 18, 20, 21, 22, 23];
  const expected24Pairs = [
    ...expected24ActiveBuckets.map((b) => `rgb(103, 194, 58)@${b}`),
    ...expected24ActiveBuckets.map((b) => `rgb(212, 91, 157)@${b}`),
  ];

  currentPoints = screenshotLike24;
  await page.setViewportSize({ width: 1400, height: 900 });
  await page.locator('#rangeButton').click();
  await page.locator('[data-range-preset="last_7_days"]').click();
  await page.locator('[data-date="2026-08-23"]').click();
  await page.locator('[data-date="2026-08-23"]').click();
  await Promise.all([
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/trends`),
    page.locator('#confirmDateRange').click(),
  ]);
  await page.waitForFunction(() => document.querySelectorAll('#analysisHitLayer .bar-hit').length === 24 && document.querySelectorAll('#analysisPlot circle.analysis-symbol').length === 26, undefined, { timeout: 5000 });

  // Verify flat DOM layering (including non-percent halo <path> elements when totalTokens is enabled), expected bucket pairs, and 3-theme fills.
  await page.locator('.series-key-button[data-series="totalTokens"]').click();
  await page.waitForFunction(() => document.querySelectorAll('#analysisPlot circle.analysis-symbol').length === 39, undefined, { timeout: 5000 });
  const hollowLayeringWithHalo = await page.evaluate(() => {
    const group = document.querySelector('#analysisPlot > g[clip-path]');
    const children = Array.from(group.children);
    const barIdx = children.map((el, i) => (el.classList.contains('analysis-bar') ? i : -1)).filter((i) => i >= 0);
    const allPathIdx = children.map((el, i) => (el.tagName === 'path' ? i : -1)).filter((i) => i >= 0);
    const circleIdx = children.map((el, i) => (el.tagName === 'circle' && el.classList.contains('analysis-symbol') ? i : -1)).filter((i) => i >= 0);
    return {
      bars: barIdx.length,
      allPaths: allPathIdx.length,
      circles: circleIdx.length,
      barsBeforeAllPaths: barIdx.length > 0 && allPathIdx.length > 0 && Math.max(...barIdx) < Math.min(...allPathIdx),
      allPathsBeforeCircles: allPathIdx.length > 0 && circleIdx.length > 0 && Math.max(...allPathIdx) < Math.min(...circleIdx),
    };
  });
  if (
    hollowLayeringWithHalo.bars !== 13 ||
    hollowLayeringWithHalo.allPaths !== 8 ||
    hollowLayeringWithHalo.circles !== 39 ||
    !hollowLayeringWithHalo.barsBeforeAllPaths ||
    !hollowLayeringWithHalo.allPathsBeforeCircles
  ) {
    throw new Error(`unexpected flat layering with halo paths: ${JSON.stringify(hollowLayeringWithHalo)}`);
  }
  await page.locator('.series-key-button[data-series="totalTokens"]').click();
  await page.waitForFunction(() => document.querySelectorAll('#analysisPlot circle.analysis-symbol').length === 26, undefined, { timeout: 5000 });

  const hollow24 = await page.evaluate(() => {
    const clip = document.querySelector('#analysisClip rect');
    const left = Number(clip.getAttribute('x'));
    const slot = Number(clip.getAttribute('width')) / 24;
    const group = document.querySelector('#analysisPlot > g[clip-path]');
    const children = Array.from(group.children);
    const barIdx = children.map((el, i) => (el.classList.contains('analysis-bar') ? i : -1)).filter((i) => i >= 0);
    const pathIdx = children.map((el, i) => (el.tagName === 'path' ? i : -1)).filter((i) => i >= 0);
    const circleIdx = children.map((el, i) => (el.tagName === 'circle' && el.classList.contains('analysis-symbol') ? i : -1)).filter((i) => i >= 0);
    const circles = circleIdx.map((i) => children[i]);
    const sampleStyle = (el) => {
      const cs = getComputedStyle(el);
      return { r: el.getAttribute('r'), sw: cs.strokeWidth, pe: cs.pointerEvents, fill: cs.fill, stroke: cs.stroke, inline: el.getAttribute('style') || '' };
    };
    const svgPairs = circles.map((el) => `${getComputedStyle(el).stroke}@${Math.round((Number(el.getAttribute('cx')) - left) / slot - 0.5)}`);
    const prevTheme = document.documentElement.getAttribute('data-theme');
    const rootThemes = {};
    for (const [name, attr, expected] of [['warm', '', 'rgb(255, 253, 249)'], ['white', 'white', 'rgb(255, 255, 255)'], ['dark', 'dark', 'rgb(29, 27, 24)']]) {
      if (attr) document.documentElement.setAttribute('data-theme', attr);
      else document.documentElement.removeAttribute('data-theme');
      rootThemes[name] = { expected, circleFill: getComputedStyle(circles[0]).fill };
    }
    if (prevTheme === null) document.documentElement.removeAttribute('data-theme');
    else document.documentElement.setAttribute('data-theme', prevTheme);
    return {
      bars: barIdx.length,
      paths: pathIdx.length,
      count: circles.length,
      barsBeforePaths: barIdx.length > 0 && pathIdx.length > 0 && Math.max(...barIdx) < Math.min(...pathIdx),
      pathsBeforeCircles: pathIdx.length > 0 && circleIdx.length > 0 && Math.max(...pathIdx) < Math.min(...circleIdx),
      svgPairs,
      styles: circles.map(sampleStyle),
      rootThemes,
    };
  });
  if (hollow24.bars !== 13 || hollow24.paths !== 4 || hollow24.count !== 26 || !hollow24.barsBeforePaths || !hollow24.pathsBeforeCircles) {
    throw new Error(`24h hollow symbol count or layering mismatch: ${JSON.stringify({ bars: hollow24.bars, paths: hollow24.paths, count: hollow24.count, barsBeforePaths: hollow24.barsBeforePaths, pathsBeforeCircles: hollow24.pathsBeforeCircles })}`);
  }
  if (JSON.stringify(hollow24.svgPairs) !== JSON.stringify(expected24Pairs)) {
    throw new Error(`24h SVG symbol bucket pairs mismatch:\nactual:   ${JSON.stringify(hollow24.svgPairs)}\nexpected: ${JSON.stringify(expected24Pairs)}`);
  }
  if (hollow24.styles.some((s) => s.r !== '3' || s.sw !== '1.8px' || s.pe !== 'none' || s.inline !== '')) {
    throw new Error(`unexpected hollow symbol geometry/style: ${JSON.stringify(hollow24.styles.slice(0, 4))}`);
  }
  for (const [themeName, pair] of Object.entries(hollow24.rootThemes)) {
    if (pair.circleFill !== pair.expected) {
      throw new Error(`hollow symbol fill did not match --bg-primary on theme ${themeName}: ${JSON.stringify(pair)}`);
    }
  }

  // Extreme-point hover (100% top rim/center/inside & 0% bottom inside/center/rim) and keyboard focus on expanded .bar-hit.
  await page.locator('.analysis-panel').scrollIntoViewIfNeeded();
  const extremeBoxes = await page.evaluate(() => {
    const circles = Array.from(document.querySelectorAll('#analysisPlot circle.analysis-symbol'));
    const top100 = circles[0].getBoundingClientRect();
    const bot0 = circles[circles.length - 1].getBoundingClientRect();
    return {
      top100: { x: top100.left + top100.width / 2, y: top100.top + top100.height / 2 },
      bot0: { x: bot0.left + bot0.width / 2, y: bot0.top + bot0.height / 2 },
    };
  });
  for (const [label, pt, dys, expectedText] of [
    ['100%', extremeBoxes.top100, [-3, 0, 2], '10:00'],
    ['0%', extremeBoxes.bot0, [-2, 0, 3], '23:00'],
  ]) {
    for (const dy of dys) {
      await page.mouse.move(4, 4);
      await page.mouse.move(pt.x, pt.y + dy);
      const tip = await page.evaluate(() => ({
        visible: document.getElementById('tooltip').classList.contains('visible'),
        title: document.querySelector('#tooltip .tooltip-title')?.textContent || '',
      }));
      if (!tip.visible || !tip.title.includes(expectedText)) {
        throw new Error(`extreme ${label} symbol hover failed at dy=${dy}: ${JSON.stringify(tip)}`);
      }
    }
  }
  await page.mouse.move(4, 4);
  await page.locator('#analysisHitLayer .bar-hit[data-index="23"]').focus();
  const focusTip = await page.evaluate(() => ({
    visible: document.getElementById('tooltip').classList.contains('visible'),
    title: document.querySelector('#tooltip .tooltip-title')?.textContent || '',
  }));
  if (!focusTip.visible || !focusTip.title.includes('23:00')) {
    throw new Error(`keyboard focus on expanded .bar-hit failed for 23:00: ${JSON.stringify(focusTip)}`);
  }
  await page.locator('#analysisHitLayer .bar-hit[data-index="23"]').blur();

  // Scoped, per-context Canvas PNG export capture (WeakMap keyed by context on the 1600x1132 export canvas,
  // reset on beginPath, decoded via createImageBitmap, and restored in finally) + cross-canvas isolation self-check.
  const capturePngExport = async () => {
    const beforeCount = await page.evaluate(() => window.__exports.length);
    await page.evaluate(() => {
      const proto = CanvasRenderingContext2D.prototype;
      const orig = { beginPath: proto.beginPath, arc: proto.arc, fill: proto.fill, stroke: proto.stroke };
      const pendingByCtx = new WeakMap();
      const ops = [];
      const isExportCtx = (ctx) => Boolean(ctx && ctx.canvas && ctx.canvas.width === 1600 && ctx.canvas.height === 1132);
      proto.beginPath = function (...args) {
        pendingByCtx.delete(this);
        return orig.beginPath.apply(this, args);
      };
      proto.arc = function (x, y, r, s, e, ccw) {
        if (isExportCtx(this) && r === 3 && Math.abs(e - Math.PI * 2) < 0.01) {
          pendingByCtx.set(this, { x, y, r, lineWidth: this.lineWidth, dash: this.getLineDash().slice(), fillStyle: this.fillStyle, strokeStyle: this.strokeStyle, seq: [] });
        } else {
          pendingByCtx.delete(this);
        }
        return orig.arc.call(this, x, y, r, s, e, ccw);
      };
      proto.fill = function (...args) {
        if (isExportCtx(this)) {
          const entry = pendingByCtx.get(this);
          if (entry) entry.seq.push('fill');
        }
        return orig.fill.apply(this, args);
      };
      proto.stroke = function (...args) {
        if (isExportCtx(this)) {
          const entry = pendingByCtx.get(this);
          if (entry) {
            entry.seq.push('stroke');
            ops.push({ type: 'symbol', ...entry });
            pendingByCtx.delete(this);
          } else {
            ops.push({ type: 'stroke', dash: this.getLineDash().slice() });
          }
        }
        return orig.stroke.apply(this, args);
      };
      // Cross-canvas isolation check: arc on canvasA + fill/stroke on canvasB must NOT record a symbol.
      const ca = document.createElement('canvas'); ca.width = 1600; ca.height = 1132;
      const cb = document.createElement('canvas'); cb.width = 1600; cb.height = 1132;
      ca.getContext('2d').arc(50, 50, 3, 0, Math.PI * 2);
      cb.getContext('2d').fill();
      cb.getContext('2d').stroke();
      const leakedOps = ops.filter((op) => op.type === 'symbol').length;
      ops.length = 0;
      window.__pngTracer = { orig, ops, leakedOps };
    });
    try {
      await page.locator('#exportButton').click();
      await page.locator('#exportMenu').waitFor({ state: 'visible' });
      await page.locator('#exportPNG').click();
      await page.waitForFunction(
        (prev) => window.__exports.length > prev && Boolean(window.__exports[prev].name),
        beforeCount,
        { timeout: 5000 },
      );
      return await page.evaluate(async (idx) => {
        const exp = window.__exports[idx];
        const bmp = await createImageBitmap(exp.blob);
        const dims = { width: bmp.width, height: bmp.height };
        bmp.close();
        return {
          name: exp.name,
          type: exp.type,
          size: exp.size,
          dims,
          leakedOps: window.__pngTracer.leakedOps,
          ops: window.__pngTracer.ops.slice(),
        };
      }, beforeCount);
    } finally {
      await page.evaluate(() => {
        const proto = CanvasRenderingContext2D.prototype;
        if (window.__pngTracer?.orig) Object.assign(proto, window.__pngTracer.orig);
        delete window.__pngTracer;
      });
    }
  };

  const toPngPairs = (syms, bucketCount) => page.evaluate(([list, n]) => {
    const ctx = document.createElement('canvas').getContext('2d');
    const norm = (val) => { ctx.strokeStyle = val; return ctx.strokeStyle; };
    const rootStyle = getComputedStyle(document.documentElement);
    const okHex = norm(rootStyle.getPropertyValue('--metric-success').trim());
    const caHex = norm(rootStyle.getPropertyValue('--metric-cache-rate').trim());
    const slot = 1380 / n;
    return list.map((s) => {
      const idx = Math.round((s.x - 116) / slot - 0.5);
      const rgb = norm(s.strokeStyle) === okHex ? 'rgb(103, 194, 58)' : (norm(s.strokeStyle) === caHex ? 'rgb(212, 91, 157)' : s.strokeStyle);
      return `${rgb}@${idx}`;
    });
  }, [syms, bucketCount]);

  const sparseExport = await capturePngExport();
  if (sparseExport.leakedOps !== 0 || sparseExport.type !== 'image/png' || sparseExport.dims.width !== 1600 || sparseExport.dims.height !== 1132) {
    throw new Error(`unexpected PNG export metadata or tracer leak: ${JSON.stringify({ leakedOps: sparseExport.leakedOps, type: sparseExport.type, dims: sparseExport.dims })}`);
  }
  const sparseSyms = sparseExport.ops.filter((op) => op.type === 'symbol');
  const lastLineStrokeIdx = sparseExport.ops.map((op, i) => (op.type === 'stroke' ? i : -1)).reduce((a, b) => Math.max(a, b), -1);
  const firstSymIdx = sparseExport.ops.findIndex((op) => op.type === 'symbol');
  if (
    sparseSyms.length !== 26 ||
    lastLineStrokeIdx < 0 ||
    firstSymIdx <= lastLineStrokeIdx ||
    sparseSyms.some((s) => Math.abs(s.lineWidth - 1.8) > 0.001 || s.dash.length !== 0 || s.seq.join(',') !== 'fill,stroke')
  ) {
    throw new Error(`sparse PNG export symbol mismatch: count=${sparseSyms.length} firstSym=${firstSymIdx} lastLine=${lastLineStrokeIdx} sample=${JSON.stringify(sparseSyms[0])}`);
  }
  const sparsePngPairs = await toPngPairs(sparseSyms, 24);
  if (JSON.stringify(sparsePngPairs) !== JSON.stringify(expected24Pairs)) {
    throw new Error(`sparse PNG symbol bucket pairs mismatch:\nactual:   ${JSON.stringify(sparsePngPairs)}\nexpected: ${JSON.stringify(expected24Pairs)}`);
  }

  // Max-reserved-width SVG density boundary for 24 buckets: left=58, reserved=110 -> symbolPlotW = svgW - 168.
  // 599 -> symbolPlotW=431 (17.958 -> 0), 600 -> 432 (18.0 -> 26), 601 -> 433 (18.042 -> 26).
  for (const [svgW, expectedCircles] of [[599, 0], [600, 26], [601, 26]]) {
    await page.evaluate((w) => { document.getElementById('analysisWrap').style.width = `${w}px`; }, svgW);
    await page.waitForFunction(
      ([w, n]) => {
        const svg = document.getElementById('analysisChart');
        return svg && svg.viewBox.baseVal.width === w && document.querySelectorAll('#analysisPlot circle.analysis-symbol').length === n;
      },
      [svgW, expectedCircles],
      { timeout: 5000 },
    );
  }
  await page.evaluate(() => { document.getElementById('analysisWrap').style.width = ''; });
  await page.waitForFunction(() => document.querySelectorAll('#analysisPlot circle.analysis-symbol').length === 26, undefined, { timeout: 5000 });

  // Narrow 390px viewport hides dense SVG symbols (0) while fixed 1600x1132 PNG export still renders all 26 symbols using Canvas's own slot (57.5px).
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForFunction(() => document.querySelectorAll('#analysisPlot circle.analysis-symbol').length === 0, undefined, { timeout: 5000 });
  const mobileExport = await capturePngExport();
  const mobilePngPairs = await toPngPairs(mobileExport.ops.filter((op) => op.type === 'symbol'), 24);
  if (JSON.stringify(mobilePngPairs) !== JSON.stringify(expected24Pairs)) {
    throw new Error(`mobile 390px wide PNG export must render all 26 symbols independently of screen width: got ${mobilePngPairs.length}`);
  }

  // Hidden #displaySectionAnalysis panel must NOT suppress PNG export symbols; re-enabling restores SVG symbols.
  await page.setViewportSize({ width: 1400, height: 900 });
  await page.waitForFunction(() => document.querySelectorAll('#analysisPlot circle.analysis-symbol').length === 26, undefined, { timeout: 5000 });
  await page.locator('#displaySettingsButton').click();
  await page.locator('#displaySectionAnalysis').uncheck();
  await page.locator('#displaySettingsButton').click();
  await page.waitForFunction(() => document.querySelector('.analysis-panel').hidden === true, undefined, { timeout: 5000 });
  await Promise.all([
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/trends`),
    page.locator('#refreshButton').click(),
  ]);
  const hiddenExport = await capturePngExport();
  const hiddenPngPairs = await toPngPairs(hiddenExport.ops.filter((op) => op.type === 'symbol'), 24);
  if (JSON.stringify(hiddenPngPairs) !== JSON.stringify(expected24Pairs)) {
    throw new Error(`hidden analysis panel PNG export lost symbols: got ${hiddenPngPairs.length}`);
  }
  await page.locator('#displaySettingsButton').click();
  await page.locator('#displaySectionAnalysis').check();
  await page.locator('#displaySettingsButton').click();
  await page.waitForFunction(() => !document.querySelector('.analysis-panel').hidden && document.querySelectorAll('#analysisPlot circle.analysis-symbol').length === 26, undefined, { timeout: 5000 });

  // Null cacheRate (denominator === 0) omits cacheRate dot while keeping successRate dot.
  currentPoints = [
    makeHourly('2026-08-23T10:00:00Z', 10, 0, 800, 1000),
    makeHourly('2026-08-23T11:00:00Z', 5, 5, 0, 0),
  ];
  await Promise.all([
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/trends`),
    page.locator('#refreshButton').click(),
  ]);
  await page.waitForFunction(() => document.querySelectorAll('#analysisPlot circle.analysis-symbol').length === 3, undefined, { timeout: 5000 });

  // >36 buckets (48h, 10 contiguous hours):
  // (a) stable symbol count when toggling latency/ttft/percent at critical width (svgW=1032 -> symbolPlotW=864 -> 18.0/bucket),
  // (b) 200px 6-bucket dual-right-axis guard never draws overlapping contiguous dots.
  currentPoints = Array.from({ length: 10 }, (_, k) => makeHourly(`2026-08-23T${String(10 + k).padStart(2, '0')}:00:00Z`, 20, 0, 800, 1000));
  await page.locator('#rangeButton').click();
  await page.locator('[data-date="2026-08-22"]').click();
  await page.locator('[data-date="2026-08-23"]').click();
  await Promise.all([
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/trends`),
    page.locator('#confirmDateRange').click(),
  ]);
  await page.waitForFunction(() => document.querySelectorAll('#analysisHitLayer .bar-hit').length === 48 && document.querySelectorAll('#analysisPlot circle.analysis-symbol').length === 20, undefined, { timeout: 5000 });

  await page.evaluate(() => { document.getElementById('analysisWrap').style.width = '1032px'; });
  await page.waitForFunction(() => document.getElementById('analysisChart').viewBox.baseVal.width === 1032 && document.querySelectorAll('#analysisPlot circle.analysis-symbol').length === 20, undefined, { timeout: 5000 });
  const beforeAxisToggle = await page.evaluate(() => Array.from(document.querySelectorAll('#analysisPlot circle.analysis-symbol[stroke="var(--metric-success)"], #analysisPlot circle.analysis-symbol[stroke="var(--metric-cache-rate)"]')).length);
  await page.locator('.series-key-button[data-series="latency"]').click();
  await page.waitForFunction(() => Boolean(document.querySelector('#analysisPlot .analysis-latency-axis')) && document.querySelectorAll('#analysisPlot circle.analysis-symbol').length === 30, undefined, { timeout: 5000 });
  const afterAxisToggle = await page.evaluate(() => Array.from(document.querySelectorAll('#analysisPlot circle.analysis-symbol[stroke="var(--metric-success)"], #analysisPlot circle.analysis-symbol[stroke="var(--metric-cache-rate)"]')).length);
  if (beforeAxisToggle !== 20 || afterAxisToggle !== 20) {
    throw new Error(`toggling latency axis altered existing percent symbols at svgW=1032: before=${beforeAxisToggle} after=${afterAxisToggle}`);
  }
  await page.evaluate(() => { document.getElementById('analysisWrap').style.width = ''; });
  await page.locator('.series-key-button[data-series="latency"]').click();

  // 200px 6-bucket dual-right-axis guard: keep latency + percent on, 6 contiguous minute buckets -> actual slot=40/6=6.67 -> 0 circles.
  currentPoints = Array.from({ length: 6 }, (_, m) => ({ ...claudePointMinute601, hour: `2026-08-23T10:0${m}:00Z` }));
  await page.locator('.series-key-button[data-series="latency"]').click();
  await page.locator('#rangeButton').click();
  await page.locator('[data-date="2026-08-23"]').click();
  await page.locator('[data-date="2026-08-23"]').click();
  await page.evaluate(() => {
    const start = document.getElementById('startTime');
    const end = document.getElementById('endTime');
    start.value = '10:00:00'; start.dispatchEvent(new Event('input', { bubbles: true })); start.dispatchEvent(new Event('change', { bubbles: true }));
    end.value = '10:06:00'; end.dispatchEvent(new Event('input', { bubbles: true })); end.dispatchEvent(new Event('change', { bubbles: true }));
  });
  await Promise.all([
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/trends`),
    page.locator('#confirmDateRange').click(),
  ]);
  await page.evaluate(() => { document.getElementById('analysisWrap').style.width = '200px'; });
  await page.waitForFunction(() => document.getElementById('analysisChart').viewBox.baseVal.width === 200 && document.querySelectorAll('#analysisHitLayer .bar-hit').length === 6, undefined, { timeout: 5000 });
  const narrowDualCircles = await page.evaluate(() => document.querySelectorAll('#analysisPlot circle.analysis-symbol').length);
  if (narrowDualCircles !== 0) {
    throw new Error(`200px 6-bucket dual-right-axis chart must not draw overlapping circles, got ${narrowDualCircles}`);
  }
  await page.evaluate(() => { document.getElementById('analysisWrap').style.width = ''; });
  await page.locator('.series-key-button[data-series="latency"]').click();

  // Canvas 76 vs 77 bucket boundary (1380/76=18.16 >= 18 -> 6 symbols; 1380/77=17.92 < 18 -> 0 symbols for 3 contiguous points).
  currentPoints = [
    { ...claudePointMinute601, hour: '2026-08-23T10:10:00Z' },
    { ...claudePointMinute601, hour: '2026-08-23T10:11:00Z' },
    { ...claudePointMinute601, hour: '2026-08-23T10:12:00Z' },
  ];
  for (const [endTimeStr, expectedBuckets, expectedPngSyms] of [['11:16:00', 76, 6], ['11:17:00', 77, 0]]) {
    await page.locator('#rangeButton').click();
    await page.evaluate((et) => {
      const end = document.getElementById('endTime');
      end.value = et;
      end.dispatchEvent(new Event('input', { bubbles: true }));
      end.dispatchEvent(new Event('change', { bubbles: true }));
    }, endTimeStr);
    await Promise.all([
      page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/trends`),
      page.locator('#confirmDateRange').click(),
    ]);
    await page.waitForFunction((n) => document.querySelectorAll('#analysisHitLayer .bar-hit').length === n, expectedBuckets, { timeout: 5000 });
    const boundaryExport = await capturePngExport();
    const symCount = boundaryExport.ops.filter((op) => op.type === 'symbol').length;
    if (symCount !== expectedPngSyms) {
      throw new Error(`Canvas PNG ${expectedBuckets}-bucket boundary mismatch: expected ${expectedPngSyms} symbols, got ${symCount}`);
    }
  }

  // Empty analysis chart (no calls) must omit grid lines and bottom/right axes on both desktop and mobile even with latency + percent series enabled.
  currentPoints = [];
  await page.locator('.series-key-button[data-series="latency"]').click();
  await Promise.all([
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/initial`),
    page.waitForResponse((res) => new URL(res.url()).pathname === `${host.managementBase}/stats/trends`),
    page.locator('#refreshButton').click(),
  ]);
  await page.waitForFunction(() => Boolean(document.querySelector('#analysisPlot .chart-empty-title')), undefined, { timeout: 5000 });
  for (const vp of [{ name: 'desktop', width: 1280, height: 800 }, { name: 'mobile', width: 390, height: 844 }]) {
    await page.setViewportSize({ width: vp.width, height: vp.height });
    await page.waitForFunction((maxW) => {
      const svg = document.getElementById('analysisChart');
      return svg && svg.viewBox.baseVal.width > 0 && svg.viewBox.baseVal.width <= maxW;
    }, vp.width, { timeout: 5000 });
    const emptyChart = await page.evaluate(() => {
      const plot = document.getElementById('analysisPlot');
      const hitLayer = document.getElementById('analysisHitLayer');
      return {
        grid: plot.querySelectorAll('.chart-grid').length,
        axis: plot.querySelectorAll('.axis').length,
        percentAxis: plot.querySelectorAll('.analysis-percent-axis').length,
        latencyAxis: plot.querySelectorAll('.analysis-latency-axis').length,
        clipPath: plot.querySelectorAll('clipPath').length,
        circles: plot.querySelectorAll('circle').length,
        emptyTexts: Array.from(plot.querySelectorAll('.chart-empty')).map((n) => n.textContent),
        hits: hitLayer ? hitLayer.children.length : -1,
      };
    });
    if (
      emptyChart.grid !== 0 ||
      emptyChart.axis !== 0 ||
      emptyChart.percentAxis !== 0 ||
      emptyChart.latencyAxis !== 0 ||
      emptyChart.clipPath !== 0 ||
      emptyChart.circles !== 1 ||
      emptyChart.emptyTexts.length !== 2 ||
      emptyChart.hits !== 0
    ) {
      throw new Error(`empty analysis chart on ${vp.name} rendered stray axes/grid or wrong empty state: ${JSON.stringify(emptyChart)}`);
    }
  }

  if (pageErrors.length) {
    throw pageErrors[0];
  }
} finally {
  releaseHeldTrend();
  await browser.close();
  await host.close();
}
