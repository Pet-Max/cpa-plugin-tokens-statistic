import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

const html = fs.readFileSync(process.argv[2], 'utf8');
const source = html.slice(html.indexOf('function costScopeForRange(activeRange){'), html.indexOf('function animateText('));
const events = [], pending = [];
let tick = 0;
const c = {
  Date, Number, Set, console, clearErrors() {},
  document: { getElementById() { return { disabled: false }; } },
  statsLoadSequence: 0, costLoadSequence: 0, requestOffset: 0, dimensionOffset: 0, syncGranularityOptions() {},
  resolvedDateRange() { tick++; return { start: new Date(1_700_000_000_000 + tick * 1000), end: new Date(1_700_018_000_000 + tick * 1000) }; },
  appliedRangeMode: 'last_5_hours', updateRangeButton() {}, dateRangeQuery() { return `window-${tick}`; },
  selectedSource: '', scopeModel: '', selectedScope: 'generate', selectedAPIKeyRefs: [],
  selectedGranularity() { return 'hour'; }, statsGranularityQuery(q) { return q; },
  statsInitialURL: 'initial', api(url) {
    if (url.startsWith('initial')) return Promise.resolve({ models: [], bucket_seconds: 3600 });
    if (url.startsWith('cost')) return new Promise((resolve, reject) => pending.push({ resolve, reject }));
    return new Promise(() => {});
  },
  currentData: null, currentCosts: null, costScope: '', costPending: false,
  lastStatsScope: '', managementBase: 'manage', trendsLoading: false,
  render(data, costs) { events.push(costs?.summary?.total_usd ?? null); c.currentData = data; c.currentCosts = costs; return false; },
  dateRangeLabel() { return 'range'; }, granularityWidths: { hour: 3600 }, correctGranularityToBucketSeconds() {},
  loadRequests() { return Promise.resolve(); }, loadGroups() { return Promise.resolve(); }, loadHealth() {},
  trendsLoadSequence: 0, statsTrendsURL: 'trend', fetchLatestPriceBook() {}, costsURL: 'cost',
  currentDimensionGroups: [], dimensionTotal: 0, text() {}, renderAnalysis() {}, renderVisuals() {},
  // State of a load round (see beginRound) and the counters it bumps.
  scopeEpoch: 0, activeRounds: new Set(), backgroundLoad: false, backgroundTick: false, apiKeyInfoSequence: 0, priceBookRevision: 0,
  syncAPIKeyOptions() { return true; },
};
vm.createContext(c);
vm.runInContext(source, c);
const flush = () => new Promise((resolve) => setImmediate(resolve));
const cost = (amount) => ({ summary: { total_usd: amount } });
await c.load(false);
pending[0].resolve(cost(12)); await flush();
assert.equal(c.currentCosts.summary.total_usd, 12);
await c.load(false);
assert.equal(events.at(-1), 12, 'rolling refresh must retain previous cost');
assert.equal(c.costPending, true, 'retained cost must be marked stale');
c.selectedSource = 'another-source';
await c.load(false);
assert.equal(events.at(-1), null, 'changed filter must clear unrelated costs');
pending[1].resolve(cost(999)); await flush();
assert.equal(events.at(-1), null, 'superseded cost response must be ignored');
pending[2].resolve(cost(13)); await flush();
assert.equal(events.at(-1), 13);
assert.equal(c.costPending, false);
await c.load(false);
pending[3].reject(new Error('offline')); await flush();
assert.equal(events.at(-1), 13, 'failed same-scope refresh must retain previous cost');
assert.equal(c.costPending, false);
assert.equal(c.costLoadError, 'offline');
// A fixed query still needs a pending marker while a newer snapshot is loading.
c.dateRangeQuery = () => 'fixed-window';
await c.load(false);
pending[4].resolve(cost(14)); await flush();
await c.load(false);
assert.equal(c.costPending, true);
assert.equal(c.currentCosts.summary.total_usd, 14);
pending[5].resolve(cost(15)); await flush();
assert.equal(c.costPending, false);

