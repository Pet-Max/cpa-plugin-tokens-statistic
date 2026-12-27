import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

const [htmlPath, casesPath] = process.argv.slice(2);
const html = fs.readFileSync(htmlPath, 'utf8');
const context = vm.createContext({ URLSearchParams, Blob, AbortController, setTimeout, clearTimeout });
// One whole function of the dashboard script, from its signature to its closing brace. A function written on
// one line is taken from its line; a multi-line function is followed brace by brace (string and line-comment aware).
const braceBalance = (text) => [...text].reduce((depth, ch) => depth + (ch === '{' ? 1 : ch === '}' ? -1 : 0), 0);
const fnSource = (name) => {
  const head = html.indexOf(`function ${name}(`);
  assert.ok(head >= 0, `missing function ${name}`);
  let start = head;
  if (html.slice(Math.max(0, head - 6), head) === 'async ') start = head - 6;
  const lineEnd = html.indexOf('\n', head);
  const line = html.slice(start, lineEnd).trimEnd();
  if (braceBalance(line) === 0 && line.endsWith('}')) return line;
  const open = html.indexOf('{', head);
  let depth = 0, quote = null;
  for (let i = open; i < html.length; i++) {
    const ch = html[i];
    if (quote) {
      if (ch === '\\') { i++; continue; }
      if (ch === quote) quote = null;
      continue;
    }
    if (ch === "'" || ch === '"' || ch === '`') { quote = ch; continue; }
    if (ch === '/' && html[i + 1] === '/') { i = html.indexOf('\n', i); continue; }
    if (ch === '{') depth++;
    else if (ch === '}' && --depth === 0) return html.slice(start, i + 1);
  }
  throw new Error(`function ${name} is not closed`);
};
vm.runInContext(`
var UNTITLED_MODEL='\\u0000untitled';
var requestModelFilter='',requestSourceFilter='',requestResultFilter='',currentData=null,currentCosts=null,costLoadError='';
var selectedSource='',scopeModel='',selectedModel='',hiddenModels=new Set(),requestOffset=0,dimensionOffset=0;
var displayCurrency='USD',exchangeRate=null,dimensionSortKey='price_source',dimensionSortDirection='asc';
var dimensionColumns=[{key:'model'},{key:'provider'},{key:'api_key'}],dimensionGroupFields=['provider','api_key'],hiddenDimensionColumns=new Set();
var formatterLocale='en-US',exportsURL='/export',restoreURL='/restore',saved=[],capturedURL='',resolveExport;
var locale='en',locales={en:{}};
// State of a restore or reset (see clearPageData) and the store epoch every write names.
var lifecycleBusy=false,pendingExternalEpoch='',storeEpoch='',storeEpochSeen=Object.create(null),storeStale=false,scopeEpoch=0,activeRounds=new Set(),backgroundTick=false;
var prices=Object.create(null),priceBookRevision=0,priceBookLoaded=false,priceLoadSequence=0,priceEntryVersions=Object.create(null),priceSettingsVersion='',priceOverLimit=false,syncSettings={provider_priority:[],ignored_suffixes:[],mappings:[]},syncSettingsBaselineVersion='',syncSettingsDirty=false,syncSettingsConflictLocked=false,priceEditBaseline=null,priceEditCurrent='',priceEditConflictLocked=false,priceEditConflictModel='',priceEditSessionToken=0,lastSync=null,lastSaved=null,lastPriceTableSignature='';
function normalizeClientSyncSettings(){return {provider_priority:[],ignored_suffixes:[],mappings:[]};}
function adoptStoreEpoch(seen){if(!seen)return;storeEpochSeen[seen]=true;storeEpoch=seen;}
var trendsLoadSequence=0,requestLoadSequence=0,dimensionLoadSequence=0,lastStatsScope='',costScope='',costPending=false;
var currentDimensionGroups=[],dimensionTotal=0,dimensionLoadPending=0,currentRequestPage=null,requestTotal=0,trendsLoading=false;
var lastAnalysis=[],analysisSeriesPoints=[],analysisZoom={start:0,size:0},apiKeyOptions=[],selectedAPIKeyRefs=[],apiKeyLabels=Object.create(null);
var healthBuckets=null,healthCalls=[],healthHover=null;
function discardDashboardPreferencesSave(){} function noteStoreEpoch(){} function markStoreStale(){}
function renderAPIKeyFilter(){} function renderStatusLine(){} function renderVisuals(){}
function renderModelOptions(){} function renderGroups(){} function renderRequests(){} function renderHealthRows(){} function renderHealthHero(){} function renderHealthTip(){} function renderAnalysis(){}
function setRequestFilterOptions(){} function renderSourceOptions(){} function resetTrendZooms(){}
function groupModels(rows){return rows;} function modelName(name){return name||'untitled';}
function priceFor(){return {source:'unrelated-live-price'};}
function dateRangeFilePart(){return 'range';} function dateRangeQuery(){return 'scope=generate&source=global-source';}
function translateRawResult(value){return value;} function fmt(value){return String(value);}
function closeExportMenu(){} function confirm(){return true;} function prompt(){return 'reset';}
async function askBackupManagementKey(){return 'key';} async function loadDashboardPreferences(){} async function load(){}
async function fetch(){return {ok:true,json:function(){return Promise.resolve({});},headers:{get:function(){return null;}}};}
function api(url){capturedURL=url;return new Promise(function(resolve){resolveExport=resolve;});}
function downloadBlob(blob,name){saved.push({blob:blob,name:name});}
var button={disabled:false},document={getElementById:function(id){return id==='exportCSV'?button:(id==='resetModelButton'?{}:null);}};
function t(key){
  if(key==='export.modelCsvHeaders')return Array(29).fill('column').join(',');
  return key.indexOf('Headers')>=0?Array(28).fill('column').join(','):key;
}
var shown=[];
function text(id,value){if(id==='error'&&value)shown.push(value);}
`, context);
for (const name of ['cacheAccountingKind', 'groupCostOf', 'groupPriceSourcesText', 'groupPriceSourcesCsv', 'formatTierDisplay', 'modelRows', 'renderRequestFilters', 'render', 'csvCell', 'csvCurrency', 'csvHeadersFor', 'buildModelDetailsCsv', 'translateIn', 'apiKeyCodes', 'applyModelFilter', 'appendModelExclusions', 'isDimensionGroupField', 'visibleGroupBy', 'exportCSV']) {
  vm.runInContext(fnSource(name), context);
}
// What a restore or reset clears (clearPageData), the page without data (blankSummary), and both operations.
const restoreStart = html.indexOf('function clearPriceBookState(){');
const restoreEnd = html.indexOf('// Position export menu', restoreStart);
assert.ok(restoreStart >= 0 && restoreEnd > restoreStart);
vm.runInContext(html.slice(restoreStart, restoreEnd), context);
for (const item of JSON.parse(fs.readFileSync(casesPath, 'utf8'))) {
  context.point = item.point;
  assert.equal(vm.runInContext('cacheAccountingKind(point)', context), item.expected, JSON.stringify(item.point));
}
assert.equal(vm.runInContext("cacheAccountingKind({provider:'unknown',accounting:{status:'classified',cache_included_in_input:false}})", context), 'independent');
assert.equal(vm.runInContext("cacheAccountingKind({provider:'openai',accounting:{status:'unclassified'}})", context), null);
assert.equal(vm.runInContext("groupPriceSourcesText({model:'m',price_sources:[]})", context), '');
assert.equal(vm.runInContext("groupPriceSourcesCsv({model:'m'})", context), '');

vm.runInContext("requestModelFilter='old-model';requestSourceFilter='old-source';scopeModel='old-model';selectedSource='old-source';render({models:[],sources:[],all_models:[]},null);", context);
assert.equal(vm.runInContext("[requestModelFilter,requestSourceFilter,scopeModel,selectedSource].join('|')", context), '|||');
vm.runInContext("requestModelFilter='pending-model';requestSourceFilter='pending-source';scopeModel='pending-model';selectedSource='pending-source';render({},null);", context);
assert.equal(vm.runInContext("[requestModelFilter,requestSourceFilter,scopeModel,selectedSource].join('|')", context), 'pending-model|pending-source|pending-model|pending-source');
vm.runInContext("requestResultFilter='failed';", context);
await vm.runInContext('confirmAndRestore({size:1024})', context);
assert.equal(vm.runInContext("[requestModelFilter,requestSourceFilter,scopeModel,selectedSource].join('|')", context), '|||');
assert.equal(context.requestResultFilter, 'failed');
// The request named the database instance the page read, and the page is back to normal operation afterwards.
assert.equal(vm.runInContext("lifecycleBusy||Boolean(pendingExternalEpoch)", context), false);
// Nothing of the previous database stays on the page: cards, tables, trends, health, keys, and labels are cleared.
assert.equal(vm.runInContext("[currentData,currentCosts,costScope,selectedAPIKeyRefs.join(','),apiKeyLabels.team,healthBuckets,dimensionOffset,requestOffset,selectedModel].join('|')", context), ['', '', '', '', '', '', '0', '0', ''].join('|'));
assert.equal(vm.runInContext("shown.length", context), 0, 'a successful restore reports no error');

vm.runInContext("currentData={};selectedModel='group-model';hiddenModels.add('hidden-model');requestModelFilter='request-model';requestSourceFilter='request-source';requestResultFilter='success';", context);
const exporting = vm.runInContext('exportCSV()', context);
const params = new URL(context.capturedURL, 'http://localhost').searchParams;
assert.equal(params.get('model'), 'group-model');
assert.equal(params.get('model_kind'), 'named');
assert.deepEqual(params.getAll('exclude_model'), ['hidden-model']);
assert.equal(params.get('exclude_model_kind'), 'named');
assert.equal(params.get('request_model'), 'request-model');
assert.equal(params.get('request_source'), 'request-source');
assert.equal(params.get('request_result'), 'success');
assert.equal(params.get('source'), 'global-source');
// The export asks for the grouping the model table shows.
assert.equal(params.get('group_by'), 'model,provider,api_key');
// In-flight changes cannot alter the captured server query or CSV money format.
vm.runInContext("selectedModel='changed';hiddenModels.add('group-model');requestModelFilter='changed';displayCurrency='CNY';exchangeRate={rate:7};", context);
context.resolveExport({ requests: [{ model: 'request-model', service_tier: 'auto', billing_service_tier: 'priority', speed: 'fast' }], groups: [{ model: 'group-model', estimated_cost: { priced_requests: 1, total_usd: 1 }, price_sources: [] }] });
await exporting;
assert.equal(context.saved.length, 2);
const requestCsv = await context.saved[0].blob.text();
const modelCsv = await context.saved[1].blob.text();
assert.ok(requestCsv.includes('"priority (fast)"'));
assert.ok(requestCsv.includes('"request-model"'));
assert.ok(modelCsv.includes('"group-model"') && modelCsv.includes('"1.00000000"'));
assert.equal(requestCsv.split('\r\n')[0].split(',').length, 28);
assert.equal(requestCsv.split('\r\n')[1].split(',').length, 28);
// The model details end with the anonymous API key code; a row without a key gets none.
assert.equal(modelCsv.split('\r\n')[0].split(',').length, 29);
assert.equal(modelCsv.split('\r\n')[1].split(',').length, 29);
assert.equal(modelCsv.split('\r\n')[1].split(',').at(-1), '""');

// A request without a model name is selected through its kind; the page label is never sent.
vm.runInContext("selectedModel=UNTITLED_MODEL;hiddenModels.add(UNTITLED_MODEL);requestModelFilter=UNTITLED_MODEL;", context);
const unnamed = vm.runInContext('exportCSV()', context);
const unnamedParams = new URL(context.capturedURL, 'http://localhost').searchParams;
assert.equal(unnamedParams.has('model') || unnamedParams.has('request_model'), false);
assert.equal(unnamedParams.get('model_kind'), 'untitled');
assert.equal(unnamedParams.get('request_model_kind'), 'untitled');
assert.equal(unnamedParams.get('exclude_untitled'), '1');
// No value carries the internal identity or the page label of an unnamed model.
assert.equal([...unnamedParams.values()].some((value) => value.includes('\u0000') || value === '__untitled__' || value.includes('未标记')), false);
context.resolveExport({ requests: [], groups: [] });
await unnamed;

// One code per full internal reference, numbered in sorted order; nothing of the key itself is written.
const REF_A = `g1:${'a'.repeat(32)}`, REF_C = `g10:${'c'.repeat(32)}`;
const keyed = vm.runInContext('exportCSV()', context);
context.resolveExport({ requests: [], groups: [{ model: 'm', api_key_ref: REF_C }, { model: 'm', api_key_ref: REF_A }, { model: 'm', api_key_ref: '' }] });
await keyed;
const keyedCsv = await context.saved[5].blob.text();
const codes = keyedCsv.split('\r\n').slice(1).map((line) => line.split(',').at(-1));
assert.deepEqual(codes, ['"Key-001"', '"Key-002"', '""']);
assert.equal(keyedCsv.includes(REF_A) || keyedCsv.includes(REF_C) || keyedCsv.includes('aaaa'), false);
// With the API key grouping hidden the rows are merged on the server and carry no code.
vm.runInContext("hiddenDimensionColumns.add('api_key');", context);
const merged = vm.runInContext('exportCSV()', context);
const mergedParams = new URL(context.capturedURL, 'http://localhost').searchParams;
assert.equal(mergedParams.get('group_by'), 'model,provider');
context.resolveExport({ requests: [], groups: [{ model: 'm', api_key_ref: REF_A }] });
await merged;
assert.equal(context.saved.length, 8);
const mergedCsv = await context.saved[7].blob.text();
assert.equal(mergedCsv.split('\r\n')[1].split(',').at(-1), '""');
assert.equal(context.button.disabled, false);
