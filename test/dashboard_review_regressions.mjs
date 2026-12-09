import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

const [htmlPath, casesPath] = process.argv.slice(2);
const html = fs.readFileSync(htmlPath, 'utf8');
const context = vm.createContext({ URLSearchParams, Blob, AbortController, setTimeout, clearTimeout });
const line = (name) => {
  const value = html.split('\n').find((item) => item.includes(`function ${name}(`));
  assert.ok(value, `missing function ${name}`);
  return value;
};
vm.runInContext(`
var requestModelFilter='',requestSourceFilter='',requestResultFilter='',currentData=null,currentCosts=null,costLoadError='';
var selectedSource='',scopeModel='',selectedModel='',hiddenModels=new Set(),requestOffset=0,dimensionOffset=0;
var displayCurrency='USD',exchangeRate=null,dimensionSortKey='price_source',dimensionSortDirection='asc';
var formatterLocale='en-US',exportsURL='/export',restoreURL='/restore',saved=[],capturedURL='',resolveExport;
var button={disabled:false},document={getElementById:function(id){return id==='exportCSV'?button:null;}};
function t(key){return key.indexOf('Headers')>=0?Array(28).fill('column').join(','):key;}
function text(){} function renderAPIKeyFilter(){} function renderStatusLine(){} function renderVisuals(){}
function setRequestFilterOptions(){} function renderSourceOptions(){} function resetTrendZooms(){}
function groupModels(rows){return rows;} function modelName(name){return name||'untitled';}
function priceFor(){return {source:'unrelated-live-price'};}
function dateRangeFilePart(){return 'range';} function dateRangeQuery(){return 'scope=generate&source=global-source';}
function serverModelParam(name){return name==='untitled'?'__untitled__':name;}
function translateRawResult(value){return value;} function fmt(value){return String(value);}
function closeExportMenu(){} function confirm(){return true;}
async function askBackupManagementKey(){return 'key';} async function loadDashboardPreferences(){} async function load(){}
async function fetch(){return {ok:true};}
function api(url){capturedURL=url;return new Promise(function(resolve){resolveExport=resolve;});}
function downloadBlob(blob,name){saved.push({blob:blob,name:name});}
`, context);
for (const name of ['cacheAccountingKind', 'groupCostOf', 'groupPriceSourcesText', 'groupPriceSourcesCsv', 'formatTierDisplay', 'modelRows', 'renderRequestFilters', 'render', 'csvCell', 'csvCurrency', 'buildModelDetailsCsv', 'exportCSV']) {
  vm.runInContext(line(name), context);
}
const restoreStart = html.indexOf('async function confirmAndRestore(file){');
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

vm.runInContext("currentData={};selectedModel='group-model';hiddenModels.add('hidden-model');requestModelFilter='request-model';requestSourceFilter='request-source';requestResultFilter='success';", context);
const exporting = vm.runInContext('exportCSV()', context);
const params = new URL(context.capturedURL, 'http://localhost').searchParams;
assert.equal(params.get('model'), 'group-model');
assert.deepEqual(params.getAll('exclude_model'), ['hidden-model']);
assert.equal(params.get('request_model'), 'request-model');
assert.equal(params.get('request_source'), 'request-source');
assert.equal(params.get('request_result'), 'success');
assert.equal(params.get('source'), 'global-source');
// In-flight changes cannot alter the captured server query or CSV money format.
vm.runInContext("selectedModel='changed';hiddenModels.add('group-model');requestModelFilter='changed';displayCurrency='CNY';exchangeRate={rate:7};", context);
context.resolveExport({requests:[{model:'request-model',service_tier:'auto',billing_service_tier:'priority',speed:'fast'}],groups:[{model:'group-model',estimated_cost:{priced_requests:1,total_usd:1},price_sources:[]}]});
await exporting;
assert.equal(context.saved.length, 2);
const requestCsv = await context.saved[0].blob.text();
const modelCsv = await context.saved[1].blob.text();
assert.ok(requestCsv.includes('"priority (fast)"'));
assert.ok(requestCsv.includes('"request-model"'));
assert.ok(modelCsv.includes('"group-model"') && modelCsv.includes('"1.00000000"'));
assert.equal(requestCsv.split('\r\n')[1].split(',').length, 28);
assert.equal(modelCsv.split('\r\n')[1].split(',').length, 28);
assert.equal(context.button.disabled, false);
