package plugin

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
)

func TestDashboardUsesBoundedSafeRendering(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		"document.createDocumentFragment()",
		"AbortController",
		"setTimeout(function(){controller.abort();},timeout)",
		"body.replaceChildren(fragment)",
		"getElementById('analysisPlot').replaceChildren(fragment)",
		"var hitLayer=document.getElementById('analysisHitLayer');hitLayer.setAttribute('clip-path','url(#analysisClip)');if(!precomputed)hitLayer.replaceChildren(hitFragment)",
		"var managementBase=publicPathPrefix+'/v0/management/plugins/'",
		"var statsURL=managementBase+'/stats'",
		"localStorage.getItem('cli-proxy-auth')",
		"sessionStorage.getItem('tokens-statistic-key')",
		"sessionStorage.setItem('tokens-statistic-key',key)",
		"load(true).catch(function(error)",
		"window.parent.document.documentElement",
		"new MutationObserver",
		"attributeFilter:['data-theme','style','class','lang']",
		"initializeThemeSync()",
		"window.matchMedia",
		"supportedLocales=['en','zh-CN','zh-TW','ru','vi','ko','tr']",
		"function detectLocale()",
		"function normalizeLocale(value)",
		"navigator.languages",
		"window.addEventListener('languagechange'",
		"document.documentElement.lang=locale",
		"var formatterLocaleMap={'zh-CN':'zh-CN','zh-TW':'zh-TW',ru:'ru-RU',vi:'vi-VN',ko:'ko-KR',tr:'tr-TR',en:'en-US'}",
		"function resolveFormatterLocale(code){return formatterLocaleMap[code]||'en-US';}",
		"var locale=detectLocale(),formatterLocale=resolveFormatterLocale(locale);",
		"function applyLocaleChange(nextLocale)",
		"function translateStatic()",
		"function localeNumber(value,options)",
		"function localeDate(value,options)",
		"<html lang=\"zh-CN\" data-theme=\"dark\" style=\"background:#151412;color-scheme:dark\">",
		"<meta name=\"color-scheme\" content=\"dark light\">",
		"<style id=\"initial-theme\">",
		"html{background:#151412;color-scheme:dark}",
		"html:not([data-theme]){background:#faf9f5;color-scheme:light}",
		"html[data-theme='white']{background:#fff;color-scheme:light}",
		"html[data-theme='dark']{background:#151412;color-scheme:dark}",
		"var theme='dark',background='#151412';",
		"getComputedStyle(parentRoot).getPropertyValue('--bg-secondary')",
		"window.frameElement.style.backgroundColor=background",
	} {
		if !dashboardHas(html, required) {
			t.Fatalf("dashboard missing %q", required)
		}
	}
	for _, forbidden := range []string{
		`updated_at:base.updated_at||''`,
		"replaceChildren.apply",
		"Math.max.apply",
		// Storage writes/removals are bounded by the exact-count assertions below
		// and by TestDashboardSecurityContract; clear() stays forbidden outright.
		"localStorage.clear",
		"sessionStorage.clear",
		"data-theme-value",
		"themePopover",
		"connectButton",
		"logoutButton",
		"innerHTML",
		"column-hide-button",
		"data-hide-column",
		"data-hide-dimension-column",
		"row.hidden=true",
		`preserveAspectRatio="none"`,
		"fetch('stats')",
		`fetch("stats")`,
		`costFor(name,input,output)`,
		`fetch('https://models.dev`,
		`fetch("https://models.dev`,
		`fetch('https://open.er-api.com`,
		`fetch("https://open.er-api.com`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("dashboard contains unsafe pattern %q", forbidden)
		}
	}
	// localStorage: the shared host auth envelope read, the remembered-key
	// read, its single obfuscated write, its two by-name removals, the
	// remembered preference read, and the preference write.
	if got := strings.Count(html, "localStorage"); got != 7 {
		t.Fatalf("localStorage used %d times, want only the cli-proxy-auth read plus the remembered-key read, obfuscated write, two by-name removals and remember-preference read/write", got)
	}
	// sessionStorage: the per-tab gate key read, write and invalidation, plus
	// the rejected-host-credential marker read, write and visibility check.
	if got := strings.Count(html, "sessionStorage"); got != 6 {
		t.Fatalf("sessionStorage used %d times, want only the per-tab key read, write, invalidation and the rejected-host-credential marker read/write/visibility-check", got)
	}
}

func TestDashboardColumnMenusCanOverflowShortTables(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`.panel{overflow:hidden;min-width:0}`,
		`.table-panel{overflow:visible}`,
		`.table-wrap{max-height:540px;overflow:auto;border-radius:0 0 12px 12px;scrollbar-gutter:stable}`,
		`.request-columns-menu{position:absolute`,
		`max-height:calc(100dvh - 32px);overflow:auto`,
		`function positionColumnsMenu(menu,button)`,
		`menu.style.position='fixed'`,
		`window.addEventListener('resize',function(){if(!document.getElementById('requestColumnsMenu').hidden)positionColumnsMenu`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing short-table column menu fix %q", required)
		}
	}
}

func TestDashboardAnimatesEveryDropdownMenu(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`.dropdown-surface{opacity:0;pointer-events:none;transform:translateY(-6px) scale(.98)`,
		`.dropdown-surface.is-open{opacity:1;pointer-events:auto;transform:translateY(0) scale(1)}`,
		`.dropdown-surface.is-closing{transition-duration:120ms}`,
		`function openDropdownSurface(menu,button,position)`,
		`function closeDropdownSurface(menu,button,restoreFocus,afterClose)`,
		`event.propertyName==='opacity'`,
		`dropdownCloseTimers.set(menu,setTimeout`,
		`menu.classList.add('is-closing')`,
		`@media(prefers-reduced-motion:reduce)`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing dropdown animation contract %q", required)
		}
	}
}

func TestDashboardEnhancesNativeSelectMenus(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`function enhanceSelect(select)`,
		`function syncEnhancedSelect(select)`,
		`function enhanceDashboardSelects(root)`,
		`role='combobox'`,
		`role='listbox'`,
		`role='option'`,
		`aria-activedescendant`,
		`new Event('change',{bubbles:true})`,
		`['ArrowDown','ArrowUp','Home','End']`,
		`enhanceSelect(select);renderSourceOptions([]);`,
		`syncEnhancedSelect(select)`,
		`enhanceDashboardSelects(list)`,
		`enhanceDashboardSelects(document)`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing enhanced-select contract %q", required)
		}
	}
}

func TestDashboardIncludesInteractiveAnalyticsFeatures(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`id="granularity"`,
		`id="tokenUnitButton"`,
		`id="costCurrencyButton"`,
		`var exchangeRateURL=managementBase+'/exchange-rate'`,
		`function formatTokenTotal(value)`,
		`function toggleTokenUnit()`,
		`B:{suffix:'B',divisor:1e9}`,
		`k:{suffix:'K',divisor:1e3}`,
		`order=['auto','full','k','m','B']`,
		`token_display_mode:tokenDisplayMode`,
		`api(managementBase+'/preferences',{method:'POST'`,
		`scheduleDashboardPreferencesSave();`,
		`tokenDisplayModes[value.token_display_mode]?value.token_display_mode:'auto'`,
		`updateTokenUnitButton();updateRangeButton()`,
		`id="avgTTFT"`,
		`id="avgLatency"`,
		`id="estimatedCost"`,
		`id="costCurrencyButton"`,
		`id="totalCalls"`,
		`id="successCalls"`,
		`id="successRate"`,
		`id="failedCalls"`,
		`id="failureRate"`,
		`id="totalTokens"`,
		`id="inputTokens"`,
		`id="outputTokens"`,
		`id="cacheReadTokens"`,
		`id="cacheCreationTokens"`,
		`id="cacheRate"`,
		`aspect-ratio:1/1`,
		`white-space:nowrap`,
		`function toggleCostCurrency(`,
		`currencyDisplay:'narrowSymbol'`,
		`t('unit.switchFull')`,
		`function secondsText(value)`,
		`function rateText(rate)`,
		`function cacheKindSums(groups)`,
		`function trendCacheReadTokens(point)`,
		`bucket.cacheRead+=readTokens`,
		`item.cacheRate=item.denominator>0?Math.min(100,item.read/item.denominator*100):null;`,
		`item.ttft=item.ttftSamples>0?item.ttftTotal/item.ttftSamples/1e9:null;`,
		`item.latency=item.latencySamples>0?item.latencyTotal/item.latencySamples/1e9:null;`,
		`var analysisMetrics=[`,
		`function analysisSeriesLabel(key)`,
		`function analysisMetricValue(metric,point)`,
		`function analysisModelKind(name)`,
		`function analysisVisibleMetrics()`,
		`function aggregateAnalysis()`,
		`function renderAnalysis(precomputed)`,
		`function showAnalysisTooltip(event,point)`,
		`function smoothPath(points)`,
		`model_series`,
		`function selectModel(name)`,
		`function modelCell(row,group)`,
		`addEventListener('wheel'`,
		`moneyFormatters[key]`,
		`var costsURL=managementBase+'/costs'`,
		`function visibleCostSummary()`,
		`priceEditCacheRead`,
		`priceEditCacheWrite`,
		`function renderPriceTable()`,
		`function openPriceEditDialog(name)`,
		`item.estimated_cost`,
		`record.estimated_cost`,
		`estimated.input_usd`,
		`estimated.output_usd`,
		`estimated.cache_read_usd`,
		`estimated.cache_creation_usd`,
		`estimated.total_usd`,
		`async function exportCSV()`,
		`function exportPNG()`,
		`'request-details-'+range+'.csv'`,
		`'model-details-'+range+'.csv'`,
		`function csvCurrency(`,
		`function csvHeadersFor(`,
		`function buildModelDetailsCsv(`,
		`id="exportBackup"`,
		`var backupURL=managementBase+'/backup'`,
		`var restoreURL=managementBase+'/restore'`,
		`async function downloadBackup()`,
		`function restoreBackup()`,
		`async function confirmAndRestore(file)`,
		`if(file.size>64*1024*1024){text('error',t('backup.fileTooLarge'));return;}`,
		`selectedSource=''`,
		`renderSourceOptions([])`,
		`await loadDashboardPreferences()`,
		`function restoreBackup(){
  closeExportMenu();`,
		`data-i18n="button.downloadBackup"`,
		`data-i18n="button.restoreBackup"`,
		`该时间段内暂无调用记录`,
		`grid-template-columns:repeat(7`,
		`grid-template-columns:repeat(2`,
		`id="granularity" class="control granularity-select"`,
		`<option value="minute" data-i18n="granularity.minute">`,
		`<option value="hour" selected data-i18n="granularity.hour">`,
		`id="analysisChart"`,
		`id="analysisWrap"`,
		`id="analysisZoomInButton"`,
		`id="analysisZoomOutButton"`,
		`id="analysisResetZoomButton"`,
		`data-i18n="analysis.title"`,
		`function chartMetrics(svg,fallbackHeight)`,
		`function initializeChartResize()`,
		`new ResizeObserver`,
		`svg.setAttribute('viewBox','0 0 '+width+' '+height)`,
		`.bar-hit:focus-visible`,
		`Math.floor(plotW/85)`,
		`id="requestRows"`,
		`var requestsURL=managementBase+'/requests'`,
		`async function loadRequests(round)`,
		`id="requestPrev"`,
		`id="requestNext"`,
		`id="requestPageSize"`,
		`id="requestModelFilter"`,
		`id="requestSourceFilter"`,
		`id="requestResultFilter"`,
		`function renderRequestFilters()`,
		`requestSourceFilter=''`,
		`applyModelFilter(params,'model',requestModelFilter)`,
		`params.set('source',requestSourceFilter)`,
		`params.set('result',requestResultFilter)`,
		`requestLimit=Math.max(1,Math.min(500`,
		`id="requestColumnsButton"`,
		`id="requestColumnsMenu"`,
		`id="requestHeaders"`,
		`function requestTime(value)`,
		`second:'2-digit'`,
		`var requestColumns=[`,
		`sortButton.dataset.requestSort=column.key`,
		`function sortedRequestItems(items)`,
		`hiddenRequestColumns=new Set()`,
		`id="dimensionPrev"`,
		`id="dimensionNext"`,
		`id="dimensionPageSize"`,
		`dimensionLimit=Math.max(1,Math.min(500`,
		`id="dimensionColumnsButton"`,
		`id="dimensionColumnsMenu"`,
		`id="dimensionHeaders"`,
		`var dimensionColumns=[`,
		`sortButton.dataset.dimensionSort=column.key`,
		`hiddenDimensionColumns=new Set()`,
		`var preferencesURL=managementBase+'/preferences'`,
		`function dashboardPreferencesPayload()`,
		`function applyDashboardPreferences(value)`,
		`async function loadDashboardPreferences()`,
		`async function saveDashboardPreferences()`,
		`function scheduleDashboardPreferencesSave()`,
		`hidden_request_columns:Array.from(hiddenRequestColumns)`,
		`hidden_dimension_columns:Array.from(hiddenDimensionColumns)`,
		`time_range_mode:appliedRangeMode`,
		`keepalive:true`,
		`window.addEventListener('pagehide'`,
		`loadDashboardPreferences().catch(function(error)`,
		`function loadGroups(sequence,query,round)`,
		`var statsGroupsURL=managementBase+'/stats/groups'`,
		`params.set('offset',String(dimensionOffset))`,
		`params.set('sort',dimensionSortKey)`,
		`renderGroups(page.items,Number(page.total||0))`,
		`empty.colSpan=Math.max(1,columns.length)`,
		`function zoomTrend(points,zoom,factor,anchorRatio,render)`,
		`{passive:false,capture:true}`,
		`首字`,
		`缓存命中`,
	} {
		if !dashboardHas(html, required) {
			t.Fatalf("dashboard missing analytics feature %q", required)
		}
	}
}

func TestDashboardCacheRateUsesAccountingAwareDenominator(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`function trendCacheReadTokens(point){var kind=arguments[1],cacheRead=Number(point.cache_read_tokens||0),creation=Number(point.cache_creation_tokens||0),cached=Number(point.cached_tokens||0);if(cacheRead>0)return cacheRead;if(creation>0&&cached===creation)return 0;if(kind==='independent')return creation===0&&cached>0?cached:0;if(kind==='subset')return cached>0?cached:0;return 0;}`,
		`kind=hasModelSplit?analysisModelKind(name):null`,
		`if(typeof point.cache_rate_denominator==='number'){bucket.read+=Number(point.cache_rate_numerator||0);bucket.denominator+=point.cache_rate_denominator;}`,
		`bucket.denominator+=kind==='independent'?inputTokens+creationTokens+readTokens:inputTokens;`,
		`item.cacheRate=item.denominator>0?Math.min(100,item.read/item.denominator*100):null;`,
		`function cacheKindSums(groups){`,
		`kindSums.read/kindSums.denominator*100`,
		`function analysisModelKind(name){var rows=modelRows();for(var i=0;i<rows.length;i++){if(modelIdentity(rows[i].model)===name)return cacheAccountingKind(rows[i]);}return null;}`,
	} {
		if !dashboardHas(html, required) {
			t.Fatalf("dashboard missing accounting-aware cache rate contract %q", required)
		}
	}
}

func TestDashboardAnalysisKeepsContinuousTimeBuckets(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`function nextBucketInfo(info,granularity)`,
		`function continuousBuckets(map,granularity,emptyBucket)`,
		`var range=resolvedDateRange(),start=bucketInfo(range.start,granularity),end=bucketInfo(new Date(range.end.getTime()-1),granularity)`,
		`while(info.stamp<=end.stamp&&steps<100000)`,
		`function emptyAnalysisBucket(info){return {key:info.key,label:info.label,stamp:info.stamp,hasData:false`,
		`if(!point.hasData){tooltipRow(t('chart.noRequests'),t('locale.unavailable'));`,
		`return continuousBuckets(map,granularity,emptyAnalysisBucket)`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing continuous time-series behavior %q", required)
		}
	}
	if strings.Contains(html, `return capSeries(result);`) {
		t.Fatal("continuous time buckets must not be downsampled because that would skip empty intervals")
	}
}

func TestDashboardRefreshPreservesTrendZoom(t *testing.T) {
	html := dashboardHTML
	if !dashboardHas(html, "function startTimer(){if(refreshTimer)clearInterval(refreshTimer);refreshTimer=setInterval(pollTick,15000);}") || !dashboardHas(html, "function pollTick(){if(storeStale||lifecycleBusy||pricingBusy||activeRounds.size)return;backgroundLoad=true;load()") {
		t.Fatal("dashboard must retain its automatic refresh path")
	}
	if strings.Contains(html, "if(costLoadError)text('error',t('error.costUnavailable',{message:costLoadError}));resetTrendZooms();renderRequestFilters()") {
		t.Fatal("dashboard render must not reset either trend zoom during a refresh")
	}
	for _, required := range []string{
		"function confirmDateRange(){",
		"updateGranularityForRange();resetTrendZooms();",
		"if(backgroundTick)return;",
		"if(!backgroundTick){document.getElementById('dimensionPrev').disabled=true;",
		"if(!backgroundTick){document.getElementById('requestPrev').disabled=true;",
		"var signature=displaySignature()+'|'+dimensionOffset+'|'+dimensionLimit+'|'+dimensionTotal+'|'+dimensionSortKey+'|'+dimensionSortDirection+'|'+visibleDimensionColumns().map(function(column){return column.key;}).join(',')+'|'+JSON.stringify(page);",
		"document.getElementById('granularity').addEventListener('change',handleGranularityChange)",
	} {
		if !dashboardHas(html, required) {
			t.Fatalf("dashboard must still reset both trend zooms when their data scope changes: %q", required)
		}
	}
}

func TestDashboardRefreshRetainsMatchingCostSnapshot(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		"currentCosts=null,costLoadError=''",
		"render(initial,retainedCosts)",
		"costScope=currentScope;costPending=false;costLoadError='';render(currentData,costs);",
		"costLoadError=error.message;render(currentData,retainedCosts);",
	} {
		if !dashboardHas(html, required) {
			t.Fatalf("dashboard refresh must retain matching cost data until its replacement arrives: %q", required)
		}
	}
}

func TestDashboardRefreshHasSingleCostStateOwner(t *testing.T) {
	for _, required := range []string{"var retainedCosts=costScope===currentScope?currentCosts:null;costPending=true;", "costSequence!==costLoadSequence", "status.costRefreshing", "status.costRefreshFailed"} {
		if !dashboardHas(dashboardHTML, required) {
			t.Fatalf("missing refresh guard: %s", required)
		}
	}
	if strings.Contains(dashboardHTML, "baseRender=render") {
		t.Fatal("duplicate render cost owner")
	}
}

func TestDashboardAnalysisZoomContract(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		"analysisZoom={start:0,size:0},lastAnalysis=[]",
		"function resetTrendZooms(){resetTrendZoom(analysisZoom);}",
		"function renderAnalysis(precomputed){var svg=document.getElementById('analysisChart');if(!svg)return;",
		"all=precomputed||aggregateAnalysis(),series=visibleTrend(all,analysisZoom);lastAnalysis=all;",
		`id="analysisZoomOutButton"`,
		`id="analysisZoomInButton"`,
		`id="analysisResetZoomButton"`,
		`id="analysisWrap"`,
		"document.getElementById('analysisZoomInButton').addEventListener('click',function(){zoomTrend(lastAnalysis,analysisZoom,.7,.5,renderAnalysis);})",
		"document.getElementById('analysisZoomOutButton').addEventListener('click',function(){zoomTrend(lastAnalysis,analysisZoom,1/.7,.5,renderAnalysis);})",
		"document.getElementById('analysisResetZoomButton').addEventListener('click',function(){analysisZoom.start=0;analysisZoom.size=lastAnalysis.length;renderAnalysis();})",
		"document.getElementById('analysisWrap').addEventListener('wheel',function(event){if(lastAnalysis.length<2)return;",
		"zoomTrend(lastAnalysis,analysisZoom,factor,ratio,function(){});scheduleAnalysisRender();",
		"function scheduleAnalysisRender(){if(analysisWheelFrame)return;analysisWheelFrame=requestAnimationFrame(function(){analysisWheelFrame=0;renderAnalysis();});}",
		"if(data.length){ctx.strokeStyle=border;ctx.lineWidth=1;for(var grid=0;grid<=4;grid++){",
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing analysis zoom contract %q", required)
		}
	}
	renderStart := strings.Index(html, "function renderAnalysis(precomputed){")
	if renderStart < 0 {
		t.Fatal("dashboard missing renderAnalysis definition")
	}
	renderBody := html[renderStart:]
	emptyIdx := strings.Index(renderBody, "if(!series.length){")
	for _, marker := range []string{"class:'chart-grid'", "class:'axis'", "class:'analysis-percent-axis'", "class:'analysis-latency-axis'"} {
		markerIdx := strings.Index(renderBody, marker)
		if emptyIdx < 0 || markerIdx < 0 || emptyIdx > markerIdx {
			t.Fatalf("renderAnalysis must return empty state before drawing %q (emptyIdx=%d, markerIdx=%d)", marker, emptyIdx, markerIdx)
		}
	}
	for _, forbidden := range []string{"barZoomStart", "barZoomSize", "tokenTrendZoom", "costTrendZoom"} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("dashboard must not retain stale trend zoom state %q", forbidden)
		}
	}
}

func TestDashboardRequestCacheHitRateContract(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`{key:'cache_hit_rate',label:'table.cacheHitRate',numeric:true}`,
		`function cacheAccountingKind(point)`,
		`function cacheHitRateForPoint(point)`,
		`denominator=input+creation+read`,
		`return cacheHitRate(cacheReadTokens(point),cacheHitDenominator(point))`,
		`case 'cache_hit_rate':return cacheHitRateForPoint(item);`,
		`case 'cache_hit_rate':td=cell(row,formatCacheHitRate(cacheHitRateForPoint(item)),'num');break;`,
		`return rate===null?'—':localeNumber(rate,{minimumFractionDigits:2,maximumFractionDigits:2})+'%'`,
		`localeNumber(rate,{minimumFractionDigits:2,maximumFractionDigits:2})+'%'`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing request cache hit rate contract %q", required)
		}
	}
}

func TestDashboardTableColumnAlignmentContract(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		// centered columns: request details
		`{key:'service_tier',label:'table.tier',center:true},`,
		`{key:'result',label:'table.result',center:true},`,
		`{key:'cache_hit',label:'table.cacheHit',center:true},`,
		// centered columns: both tables share this definition
		`{key:'reasoning_effort',label:'table.reasoningEffort',center:true},`,
		`{key:'price_source',label:'table.priceSource',center:true}`,
		// centered columns: model details
		`{key:'executor_type',label:'table.executor',center:true},`,
		`{key:'auth_type',label:'table.authType',center:true},`,
		`{key:'service_tier',label:'table.serviceTier',center:true},`,
		"{key:'price_source',label:'table.priceSource',center:true}\n];",
		// alignment CSS: empty sort placeholder collapses, center class aligns header and body
		`td.center,th.center{text-align:center}`,
		`th.center .request-sort-button{margin:0 auto;text-align:center}`,
		`.sort-indicator:empty{display:none}`,
		`if(column.numeric)th.className='num';if(column.center)th.className='center';`,
		`if(td&&column.center)td.classList.add('center');if(td)td.dataset.column=column.key;return td;`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing table column alignment contract %q", required)
		}
	}
}

func TestDashboardDimensionCostSortContract(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`{key:'estimated_cost',label:'table.estimatedCost',numeric:true},`,
		`{key:'price_source',label:'table.priceSource',center:true}`,
		`'average_ttft_ns','estimated_cost'].indexOf(key)>=0?'desc':'asc'`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing dimension cost sort contract %q", required)
		}
	}
	if strings.Contains(html, ",sortable:false") {
		t.Fatal("dashboard still has unsortable dimension columns; estimated_cost and price_source must be sortable")
	}
}

func TestDashboardAnalysisSeriesRenderContract(t *testing.T) {
	for _, required := range []string{
		// requests render before line series; full-scale when sole count metric, secondary when combined with tokens
		`var orderedVisible=visible.slice().sort(function(a,b){return (a.key==='requests'?0:1)-(b.key==='requests'?0:1);});`,
		`if(metric.key==='requests'){var barBase=top+plotH,barZone=tokenVisible?plotH*0.35:plotH,barStride=Math.max(1,Math.ceil(3/slot));var barW=Math.max(3.2,Math.min(18,slot*0.52)),barRx=Math.min(3,barW/2),barCls=tokenVisible?'analysis-bar is-secondary':'analysis-bar';`,
		`analysis.axis.calls`,
		`analysis.axis.tokens`,
		`analysis.axis.percent`,
		`analysis.axis.seconds`,
		`series-key-fade`,
		`c1y=Math.max(lo,Math.min(hi,p1.y+(p2.y-p0.y)/6)),c2y=Math.max(lo,Math.min(hi,p2.y-(p3.y-p1.y)/6))`,
		`svgNode('rect',{x:left,y:top-6,width:plotW,height:plotH+12})`,
		`.analysis-bar{fill:var(--metric-requests);opacity:.8}`,
		`.analysis-bar.is-secondary{opacity:.35}`,
		// token series: smoothed 2px lines over a bg halo; durations keep smooth 2.5px; ratios stay dashed
		`function analysisSegments(list)`,
		`class:'analysis-line'+(metric.kind==='percent'?' percent':(metric.kind==='count'?' count':''))`,
		`.analysis-line.count{stroke-width:2}`,
		`.analysis-symbol{fill:var(--bg-primary);stroke-width:1.8;pointer-events:none}`,
		`function analysisShowsAllSymbols(slot){return Number.isFinite(slot)&&slot>=18;}`,
		`var symbolPlotW=Math.max(40,width-left-latencyAxisW-percentAxisW),showAllSymbols=analysisShowsAllSymbols(symbolPlotW/windowSize),symbolFragment=document.createDocumentFragment();`,
		`symbolFragment.appendChild(svgNode('circle',{cx:pt.x,cy:pt.y,r:3,stroke:metric.color,class:'analysis-symbol'}));`,
		`dataFragment.appendChild(symbolFragment);`,
		`y:top-6,width:Math.max(4,slot*(binEnd-h)),height:plotH+12,class:'bar-hit'`,
		// latency recolored to violet in both themes
		`--metric-latency:#8b5cf6`,
		`--metric-latency:#a78bfa`,
	} {
		if !strings.Contains(dashboardHTML, required) {
			t.Fatalf("dashboard missing analysis series render contract %q", required)
		}
	}
	if strings.Contains(dashboardHTML, "'fill-opacity'") {
		t.Fatal("analysis chart still renders area fills; token series must be plain lines")
	}
	for _, forbidden := range []string{`series.length<=36`, `series.length>36`, `r:3.4`, `r:1.4`, `r:2.4`, `analysisShowAllSymbols`} {
		if strings.Contains(dashboardHTML, forbidden) {
			t.Fatalf("analysis chart still contains obsolete symbol code %q", forbidden)
		}
	}
	// PNG export mirrors the analysis series rendering on canvas.
	for _, required := range []string{
		`if(metric.key==='requests'){var barZone=tokenVisible?chartH*0.35:chartH,barW=Math.max(3.2,Math.min(18,slot*0.52)),barRx=Math.min(3,barW/2),barAlpha=tokenVisible?.35:.8;`,
		`var lineWidth=metric.kind==='percent'?2:(metric.kind==='count'?2:2.5);`,
		`function canvasSmooth(ctx,pts)`,
		`var showAllSymbols=analysisShowsAllSymbols(slot),symbolDraws=[];`,
		`ctx.setLineDash([]);ctx.globalAlpha=1;ctx.lineWidth=1.8;ctx.fillStyle=symbolFill;`,
		`ctx.arc(sym.x,sym.y,3,0,Math.PI*2);ctx.fill();ctx.stroke();`,
	} {
		if !strings.Contains(dashboardHTML, required) {
			t.Fatalf("dashboard missing analysis export render contract %q", required)
		}
	}
	if strings.Contains(dashboardHTML, "'fill-opacity'") {
		t.Fatal("analysis PNG export still renders area fills; token series must be plain lines")
	}
}

func TestDashboardAnalysisContinuousWindowContract(t *testing.T) {
	publicHTML := dashboardHTML
	for _, required := range []string{
		// fractional window: slice spans partial edge buckets
		`return points.slice(Math.max(0,Math.floor(zoom.start)),Math.min(points.length,Math.ceil(zoom.start+zoom.size)));`,
		`var windowStart=analysisZoom.size?analysisZoom.start:0,windowSize=analysisZoom.size||all.length,absBase=Math.floor(windowStart),slot=plotW/windowSize,`,
		`function xAt(index){return series.length>1?left+(absBase+index-windowStart)*slot+slot/2:left+plotW/2;}`,
		// clip data series to the plot area; partial edge buckets lose their x label
		`var plotClip=svgNode('clipPath',{id:'analysisClip'});`,
		`var clippedSeries=svgNode('g',{'clip-path':'url(#analysisClip)'});`,
		`var bucketLeft=absBase+index-windowStart;if(bucketLeft<0||bucketLeft+1>windowSize)return;`,
		// drag, track click, zoom anchor and pan step are continuous (no bucket rounding)
		`var next=clampStart(drag.start+(event.clientX-drag.x)/rect.width*lastAnalysis.length);`,
		`target=clampStart((event.clientX-rect.left)/rect.width*lastAnalysis.length-visible/2);`,
		`zoom.start=anchor-ratio*next;`,
		`var current=zoom.size||points.length,step=current*.12;`,
		// drag renders are throttled to ~30fps and dense windows downsample bars/hit zones
		`barStride=Math.max(1,Math.ceil(3/slot));`,
		`var hitStride=Math.max(1,Math.ceil(4/slot));`,
		`if(duration<6*60*60*1000)return 'minute';`,
		`select.value=defaultGranularityForRange(resolvedRangeDuration());syncGranularityOptions();`,
	} {
		if !strings.Contains(publicHTML, required) {
			t.Fatalf("dashboard missing analysis continuous window contract %q", required)
		}
	}
	// PNG export mirrors the continuous window with canvas clipping
	for _, required := range []string{
		`var windowStart=analysisZoom.size?analysisZoom.start:0,windowSize=analysisZoom.size||data.length,absBase=Math.floor(windowStart),slot=chartW/windowSize;`,
		`ctx.rect(chartX,chartY-6,chartW,chartH+12);ctx.clip();`,
	} {
		if !strings.Contains(dashboardHTML, required) {
			t.Fatalf("full dashboard missing analysis export continuous window contract %q", required)
		}
	}
}

func TestDashboardRequestCacheHitRateExecution(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available")
	}
	start := strings.Index(dashboardHTML, "function cacheCounter(point,key)")
	end := strings.Index(dashboardHTML, "function renderRequestHeaders()")
	if start < 0 || end < start {
		t.Fatal("dashboard cache-hit helpers are missing")
	}
	script := `
var requestSortKey='cache_hit_rate',requestSortDirection='asc',formatterLocale='en-US';
` + dashboardHTML[start:end] + `
function equal(actual,expected,label){if(actual!==expected)throw new Error(label+': expected '+expected+', got '+actual);}
function rate(point){return cacheHitRateForPoint(point);}
var creationOnly=[
  ['openai',{provider:'openai',input_tokens:100,cache_read_tokens:0,cache_creation_tokens:10,cached_tokens:10}],
  ['claude',{provider:'claude',input_tokens:10,cache_read_tokens:0,cache_creation_tokens:10,cached_tokens:10}],
  ['gemini',{provider:'gemini',input_tokens:100,cache_read_tokens:0,cache_creation_tokens:10,cached_tokens:10}]
];
creationOnly.forEach(function(example){equal(rate(example[1]),0,example[0]+' creation-only');});
equal(cacheReadTokens({provider:'unknown',input_tokens:100,cache_read_tokens:0,cache_creation_tokens:10,cached_tokens:10}),0,'unknown creation-only cache read');
equal(rate({provider:'openai',input_tokens:100,cache_read_tokens:30,cache_creation_tokens:0,cached_tokens:0}),30,'subset read-only');
equal(rate({provider:'gemini',input_tokens:100,cache_read_tokens:30,cache_creation_tokens:0,cached_tokens:0}),30,'separate read-only');
equal(rate({provider:'gemini',input_tokens:100,cache_read_tokens:30,cache_creation_tokens:10,cached_tokens:0}),30,'separate read plus creation');
equal(rate({provider:'claude',input_tokens:10,cache_read_tokens:80,cache_creation_tokens:10,cached_tokens:0}),80,'independent read plus creation');
equal(rate({provider:'claude',input_tokens:100,cache_read_tokens:80,cache_creation_tokens:10,cached_tokens:80,accounting:{status:'classified',cache_included_in_input:false,input_total_tokens:100}}),80,'canonical context is not expanded twice');
equal(rate({provider:'unknown',input_tokens:100,cache_read_tokens:30,cache_creation_tokens:0,cached_tokens:0}),null,'unknown provider');
var items=[
  {sequence:1,provider:'openai',input_tokens:100,cache_read_tokens:25,cache_creation_tokens:0,cached_tokens:0},
  {sequence:2,provider:'unknown',input_tokens:100,cache_read_tokens:25,cache_creation_tokens:0,cached_tokens:0},
  {sequence:3,provider:'openai',input_tokens:100,cache_read_tokens:50,cache_creation_tokens:0,cached_tokens:0}
];
equal(sortedRequestItems(items).map(function(item){return item.sequence;}).join(','),'1,3,2','ascending null last');
requestSortDirection='desc';
equal(sortedRequestItems(items).map(function(item){return item.sequence;}).join(','),'3,1,2','descending null last');
`
	command := exec.Command(node, "--check", "-")
	command.Stdin = strings.NewReader(script)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("dashboard cache-hit test script syntax: %v\n%s", err, output)
	}
	command = exec.Command(node, "-")
	command.Stdin = strings.NewReader(script)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("dashboard cache-hit execution: %v\n%s", err, output)
	}
}

func TestDashboardCardCacheRateExecution(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available")
	}
	start := strings.Index(dashboardHTML, "function cacheCounter(point,key)")
	end := strings.Index(dashboardHTML, "function renderRequestHeaders()")
	cardStart := strings.Index(dashboardHTML, "function secondsText(value)")
	cardMid := strings.Index(dashboardHTML, "function cacheKindSums(groups)")
	cardEnd := strings.Index(dashboardHTML, "function modelCell(")
	if start < 0 || end < start || cardStart < 0 || cardEnd < cardStart {
		t.Fatal("dashboard cache-rate helpers are missing")
	}
	script := `
var requestSortKey='time',requestSortDirection='desc',formatterLocale='en-US';
function localeNumber(value,options){return new Intl.NumberFormat(formatterLocale,options).format(Number(value||0));}
` + dashboardHTML[start:end] + `
` + dashboardHTML[cardStart:cardMid] + `
` + dashboardHTML[cardMid:cardEnd] + `
function equal(actual,expected,label){if(actual!==expected)throw new Error(label+': expected '+expected+', got '+actual);}
var sums=cacheKindSums([
 {model:'claude-sonnet-4-5',provider:'claude',executor_type:'anthropic',input_tokens:100,cache_read_tokens:80,cache_creation_tokens:10,cached_tokens:0},
 {model:'gpt-5.2',provider:'openai',executor_type:'openaicompatexecutor',input_tokens:200,cache_read_tokens:50,cache_creation_tokens:0,cached_tokens:50},
 {model:'mystery',input_tokens:10,cache_read_tokens:10,total_tokens:20}
]);
equal(sums.read,130,'cache read sum');
equal(sums.denominator,390,'denominator sums input+creation+read for independent models and input for subset models, skipping unknown providers');
equal(cacheKindSums([{model:'x',provider:'unknown',input_tokens:10,cache_read_tokens:5}]).denominator,0,'unknown providers are skipped');
equal(rateText(null),'—','empty rate shows dash');
equal(secondsText(null),'—','empty seconds shows dash');
equal(rateText(96.55),'96.6%','rate formatting');
equal(secondsText(0.285),'0.285 s','seconds formatting');
`
	command := exec.Command(node, "--check", "-")
	command.Stdin = strings.NewReader(script)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("dashboard card cache-rate script syntax: %v\n%s", err, output)
	}
	command = exec.Command(node, "-")
	command.Stdin = strings.NewReader(script)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("dashboard card cache-rate execution: %v\n%s", err, output)
	}
}

func TestDashboardSourceFilterUsesSharedQueryScope(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`function initializeSourceFilter()`,
		`select.id='sourceFilter'`,
		`rangeButton.insertAdjacentElement('afterend',select)`,
		`function renderSourceOptions(sources)`,
		`currentData&&currentData.sources`,
		`params.set('source',selectedSource)`,
		`load(true).catch(function(error){text('error',error.message);})`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing source-filter contract %q", required)
		}
	}
}

func TestDashboardPreservesReverseProxyPathPrefix(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`function readDashboardRoute()`,
		`marker='/v0/resource/plugins/'`,
		`index=path.lastIndexOf(marker)`,
		`publicPathPrefix:path.slice(0,index)`,
		`var publicPathPrefix=dashboardRoute.publicPathPrefix`,
		`var managementBase=publicPathPrefix+'/v0/management/plugins/'`,
		`var modelsURL=publicPathPrefix+'/v1/models'`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing reverse-proxy path-prefix contract %q", required)
		}
	}
	for _, forbidden := range []string{
		`var resourceBase='/v0/resource/plugins/'`,
		`var managementBase='/v0/management/plugins/'`,
		`var modelsURL='/v1/models'`,
		`parts.indexOf('plugins')`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("dashboard retains root-only path construction %q", forbidden)
		}
	}
}

func TestDashboardUsesExactBackendCostsAndPricingSync(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`var costsURL=managementBase+'/costs'`,
		`var pricesURL=managementBase+'/prices'`,
		`var savePricesURL=managementBase+'/prices'`,
		`var syncPricesURL=managementBase+'/prices/sync'`,
		`id="pricingDialog"`,
		`id="cliModelsKeyInput"`,
		`id="loadCLIModels"`,
		`id="priceEditModel"`,
		`id="addPriceEntry"`,
		`id="priceEditDialog"`,
		`priceSearchQuery=''`,
		`function openPriceEditDialog(name)`,
		`function renderPriceTable()`,
		`function collectEditEntry(name)`,
		`if(base.updated_at)entry.updated_at=base.updated_at`,
		`priceEditCurrent=''`,
		`var modelsURL=publicPathPrefix+'/v1/models'`,
		`function normalizeCLIModels(payload)`,
		`async function fetchCLIModels(renderEditor)`,
		`cliModelsPromise=api(modelsURL`,
		`api(costsURL+'?'+query)`,
		`currentCosts.models`,
		`price_book_revision`,
		`priced_requests`,
		`unpriced_requests`,
		`input_usd`,
		`output_usd`,
		`cache_read_usd`,
		`cache_creation_usd`,
		`total_usd`,
		`estimated_cost`,
		`accounting_mode`,
		`tier_threshold`,
		`context_tiers`,
		`service_tiers`,
		`provider_priority`,
		`ignored_suffixes`,
		`mappings`,
		`last_sync`,
		`source:'models.dev'`,
		`var body={op:entry?'set':'delete',model:name,expected_entry_version:operation.version};`,
		`if(entry)body.price=entry;`,
		`var book=await api(savePricesURL,{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify(body),epoch:operation.epoch});`,
		`var book=await api(syncPricesURL,{method:'POST',headers:{'Content-Type':'application/json','Authorization':'Bearer '+managementKey},body:JSON.stringify({source:'models.dev',models:models}),timeout:25000,epoch:storeEpoch});`,
		`value*Number(exchangeRate.rate||0)`,
		`formatTokenTotal(summary.total_tokens)`,
		`await Promise.all([loadGroups(statsSeq,query),loadRequests()].map`,
		`function finishPricingDialogClose(token)`,
		`function closePricingDialog(restoreFocus)`,
		`function openPricing()`,
		`pricingDialogAnimationToken`,
		`pricingDialogCloseTimer`,
		`pricingDialog.classList.add('is-open')`,
		`pricingDialog.classList.add('is-closing')`,
		`pricingDialog.addEventListener('transitionend'`,
		`pricingDialog.addEventListener('cancel',function(event){event.preventDefault();if(!pricingBusy)closePricingDialog(true);})`,
		`dialog#pricingDialog.is-open{pointer-events:auto}`,
		`#pricingDialog.is-closing .dialog-body{opacity:0;transform:translateY(10px) scale(.985);`,
		`dialog#pricingDialog::backdrop{background:rgb(0 0 0/0)`,
		`if(priceEditDialog.open)priceEditDialog.close();`,
		`pricingDialog.addEventListener('close',function(){clearCLIModelState();if(priceEditDialog.open)priceEditDialog.close();unbindPricingDialogTopOffset();`,
		`tier-edit-fields`,
		`id="priceEditAddTier"`,
		`remove-context-tier`,
		`remove-model-price`,
		`function syncEditTierFields()`,
		`priceEditCurrent=''`,
		`t('pricing.editTitle')`,
		`function restorePriceEntry(name,snap)`,
		`restore-cell`,
		`t('pricing.restoreConfirm'`,
		`function savePriceEntry(name,entry,version)`,
		`savePriceEntry(name,null,snap)`,
		`op:entry?'set':'delete'`,
		`clearCLIModelState()`,
		`id="providerPriority"`,
		`id="ignoredSuffixes"`,
		`id="syncMappings"`,
		`id="syncPrices"`,
		`t('pricing.coverageWaiting')`,
		`t('pricing.tagUnpriced')`,
		`t('pricing.syncingCatalog')`,
		`t('pricing.syncFailed'`,
	} {
		if !dashboardHas(html, required) {
			t.Fatalf("dashboard missing exact-cost/pricing contract %q", required)
		}
	}
	for _, forbidden := range []string{
		`costFor(name,input,output)`,
		`costFor(`,
		// localStorage policy lives in TestDashboardSecurityContract; costs and
		// prices must never be cached client-side regardless of key name.
		`localStorage.setItem('tokens-statistic-prices`,
		`localStorage.setItem('tokens-statistic-cost`,
		`fetch('https://models.dev`,
		`fetch("https://models.dev`,
		`fetch('https://open.er-api.com`,
		`fetch("https://open.er-api.com`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("dashboard contains forbidden pricing pattern %q", forbidden)
		}
	}
}

func TestDashboardUsesSingleMonthLocalDateRangePicker(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`id="rangeButton"`,
		`aria-expanded="false" aria-controls="dateRangePopover"`,
		`id="dateRangePopover" class="date-range-popover" role="dialog" aria-modal="false"`,
		`id="dateRangeTitle"`,
		`id="calendarPanels" class="calendar-panels"`,
		`id="calendar" class="calendar-panel"`,
		`id="confirmDateRange"`,
		`id="resetDateRange"`,
		`id="startTime" class="native-time-source" type="time" step="1"`,
		`id="endTime" class="native-time-source" type="time" step="1"`,
		`id="startTimeButton" class="time-picker-button" type="button" aria-haspopup="dialog"`,
		`id="endTimeButton" class="time-picker-button" type="button" aria-haspopup="dialog"`,
		`id="startTimePicker" class="time-picker-surface" role="dialog"`,
		`id="endTimePicker" class="time-picker-surface" role="dialog"`,
		`data-time-part="hour" type="number"`,
		`data-time-part="minute" type="number"`,
		`data-time-part="second" type="number"`,
		`limit=index===0?23:59,span=limit+1,value=Math.floor(Number(field.value));if(index<0||!Number.isFinite(value))return;value=((value%span)+span)%span;`,
		`function initializeTimePickers()`,
		`function closeTimePickers(restoreFocus)`,
		`function finishTimePickerClose(picker,token)`,
		`input.dispatchEvent(new Event('input',{bubbles:true}))`,
		`.time-picker-surface.is-open{opacity:1`,
		`.time-picker-surface.is-closing{transition-duration:120ms}`,
		`event.key==='Escape'&&activeTimePicker`,
		`data-i18n="range.endExclusive"`,
		`function setDraftTime(boundary,value)`,
		`draftRangeStart.getTime()<draftRangeEnd.getTime()`,
		`document.getElementById('startTime').addEventListener('input'`,
		`document.getElementById('endTime').addEventListener('input'`,
		`appliedRangeStart.toISOString()`,
		`appliedRangeEnd.toISOString()`,
		`function parseSavedRange(value)`,
		`if(duration<6*60*60*1000)return 'minute';`,
		`select.value=defaultGranularityForRange(resolvedRangeDuration());syncGranularityOptions();`,
		`function positionDateRangePopover()`,
		`placeBelow=below>=popoverHeight||below>=above`,
		`dateRangePopover.dataset.placement=placeBelow?'bottom':'top'`,
		`function closeDateRange(restoreFocus)`,
		`function finishDateRangeClose(token)`,
		`token!==dateRangeAnimationToken`,
		`dateRangePopover.classList.add('is-closing')`,
		`dateRangePopover.classList.add('is-open')`,
		`var wasHidden=dateRangePopover.hidden`,
		`clearTimeout(dateRangeCloseTimer)`,
		`dateRangeCloseTimer=setTimeout(function(){finishDateRangeClose(token);},180)`,
		`event.propertyName==='opacity'`,
		`dateRangePopover.hidden=true`,
		`dateRangePopover.hidden=false`,
		`rangeButton.setAttribute('aria-expanded','true')`,
		`dateRangePopover.hidden||dateRangePopover.classList.contains('is-closing')`,
		`event.key==='Escape'&&!dateRangePopover.hidden`,
		`event.composedPath?event.composedPath():[]`,
		`path.indexOf(rangeButton)<0&&path.indexOf(dateRangePopover)<0`,
		`dateRangePopover.addEventListener('click',function(event){event.stopPropagation()`,
		`id="quickRanges" class="quick-ranges" role="group"`,
		`data-range-preset="last_5_hours"`,
		`data-range-preset="last_7_days"`,
		`data-range-preset="last_30_days"`,
		`data-range-preset="current_month"`,
		`button.setAttribute('aria-pressed'`,
		`function applyRangePreset(mode)`,
		`function dateRangeQuery()`,
		`function resolvedDateRange()`,
		`now.getTime()-5*60*60*1000`,
		`today.getFullYear(),today.getMonth(),today.getDate()-6`,
		`today.getFullYear(),today.getMonth(),today.getDate()-29`,
		`today.getFullYear(),today.getMonth(),today.getDate()+1`,
		`new Date(today.getFullYear(),today.getMonth(),1)`,
		`draftRangeMode='custom'`,
		`document.getElementById('confirmDateRange').disabled=!complete`,
		`params.set('start',range.start.toISOString())`,
		`params.set('end',range.end.toISOString())`,
		`scheduleDashboardPreferencesSave();closeDateRange(true)`,
		`panels.classList.add(delta>0?'is-shifting-next':'is-shifting-previous')`,
		`.calendar-panels.is-shifting-next .calendar-panel{animation:calendar-enter-next`,
		`.calendar-panels.is-shifting-previous .calendar-panel{animation:calendar-enter-previous`,
		`if(reducedMotion)return`,
		`.calendar-panels{display:grid;grid-template-columns:minmax(0,1fr)`,
		`.date-range-popover{--date-popover-shift:-6px;position:fixed`,
		`transform:translateY(var(--date-popover-shift)) scale(.98)`,
		`.date-range-popover[data-placement='top']`,
		`.date-range-popover.is-open{opacity:1;pointer-events:auto`,
		`.date-range-popover.is-closing{transition-duration:120ms}`,
		`@media(prefers-reduced-motion:reduce)`,
		`@media(max-width:560px){.range-control`,
		`width:min(420px,calc(100vw - 28px))`,
		`function renderCalendarPanel(container,month)`,
		`prevButton.dataset.calendarShift='-1'`,
		`nextButton.dataset.calendarShift='1'`,
		`rangeSelectionStage='range'`,
		`draftRangeEnd=new Date(selectedDate.getFullYear(),selectedDate.getMonth(),selectedDate.getDate()+1);rangeSelectionStage='day';`,
		`' · '+t('range.extendHint')`,
		`calendarBaseMonth=new Date(draftRangeStart.getFullYear(),draftRangeStart.getMonth(),1)`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing single-month date range picker contract %q", required)
		}
	}
	for _, forbidden := range []string{
		`<select id="range"`,
		`document.getElementById('range').addEventListener('change'`,
		`<dialog id="dateRangeDialog"`,
		`dateRangeDialog.showModal()`,
		`id="calendarRight"`,
		`calendarLeft`,
		`calendarBaseMonth.getFullYear(),calendarBaseMonth.getMonth()+1`,
		`grid-template-columns:repeat(2,minmax(0,1fr));gap:18px`,
		`width:min(760px,calc(100vw - 28px))`,
		`data-time-part="hour" type="number" min=`,
		`data-time-part="minute" type="number" min=`,
		`data-time-part="second" type="number" min=`,
		`value=Math.max(0,Math.min(limit,Math.floor(Number(field.value))))`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("dashboard retains obsolete two-month date range picker pattern %q", forbidden)
		}
	}
}

func TestDashboardPaintsDarkBeforeRunningThemeSync(t *testing.T) {
	html := dashboardHTML
	rootStart := strings.Index(html, `<html lang="zh-CN" data-theme="dark" style="background:#151412;color-scheme:dark">`)
	initialStyle := strings.Index(html, `<style id="initial-theme">`)
	initialScript := strings.Index(html, `<script>`)
	if rootStart < 0 || initialStyle < 0 || initialScript < 0 || rootStart > initialStyle || initialStyle > initialScript {
		t.Fatal("dark root background and initial stylesheet must be available before theme sync script runs")
	}
}

func TestDashboardSynchronizesHostFrameBackground(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		"getComputedStyle(parentRoot).getPropertyValue('--bg-secondary')",
		"root.style.backgroundColor=background",
		"window.frameElement.style.backgroundColor=background",
		"window.frameElement.parentElement.style.backgroundColor=background",
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing host background sync %q", required)
		}
	}
}

func TestDashboardResponseHeaders(t *testing.T) {
	response := dashboardResponse()
	if response.Headers.Get("Cache-Control") != "no-store" {
		t.Fatal("missing no-store")
	}
	if response.Headers.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("missing referrer policy")
	}
	csp := response.Headers.Get("Content-Security-Policy")
	for _, directive := range []string{"default-src 'none'", "connect-src 'self'", "base-uri 'none'", "form-action 'none'"} {
		if !strings.Contains(csp, directive) {
			t.Fatalf("CSP missing %q: %s", directive, csp)
		}
	}
}

func TestDashboardSinglePageManagementAuth(t *testing.T) {
	// The dashboard is served as a single page backed by management-key
	// protected /v0/management/plugins/ endpoints without a separate session flow.
	for _, forbidden := range []string{
		`/full-mode/`, `X-Full-Mode-Session`, `fullMode`, `fullDashboard`, `fullModeSession`,
	} {
		if strings.Contains(dashboardHTML, forbidden) {
			t.Fatalf("dashboard must not reference the removed full-mode flow %q", forbidden)
		}
	}
	for _, forbidden := range []string{
		`id="keyGateDialog"`, `function ensureManagementKey(`, `keyGatePromise`,
	} {
		if strings.Contains(dashboardHTML, forbidden) {
			t.Fatalf("dashboard must not reference the removed key-gate dialog %q", forbidden)
		}
	}
	for _, required := range []string{
		`id="authView"`,
		`id="authSubmit"`,
		`id="authKeyInput"`,
		`id="authRemember"`,
		`function showAuth(`,
		`function hideAuth(`,
		`function submitAuth(`,
		`function decodeCliProxyAuth(`,
		`function encodeStorageValue(`,
		`function readRememberedKey(`,
		`function forgetStoredKeys(`,
		`localStorage.getItem('cli-proxy-auth')`,
		`sessionStorage.getItem('tokens-statistic-key')`,
		`localStorage.setItem('tokens-statistic-remembered-key',encodeStorageValue(JSON.stringify({key:key})))`,
		`sessionStorage.getItem('tokens-statistic-center-rejected')`,
		`t('gate.centerInvalid')`,
		`t('gate.notFound')`,
		`new TextDecoder('utf-8',{fatal:true})`,
		`localStorage.getItem('tokens-statistic-remember-pref')`,
	} {
		if !strings.Contains(dashboardHTML, required) {
			t.Fatalf("dashboard missing management-auth page contract %q", required)
		}
	}
	for _, required := range []string{
		`id="pricingButton"`, `id="pricingDialog"`, `id="priceList"`, `id="saveSyncSettings"`, `id="syncPrices"`, `id="priceEditDialog"`, `id="addPriceEntry"`,
		`id="exportButton"`, `id="exportMenu"`, `id="exportCSV"`, `id="exportPNG"`, `id="exportBackup"`, `id="restoreBackup"`, `id="backupDialog"`,
		`id="resetDialog"`,
		`var resetURL=managementBase+'/reset'`,
		`var backupURL=managementBase+'/backup'`,
		`var restoreURL=managementBase+'/restore'`,
		`Authorization':'Bearer '+managementKey`,
	} {
		if !strings.Contains(dashboardHTML, required) {
			t.Fatalf("dashboard must keep the protected feature on the single page %q", required)
		}
	}
	if strings.Contains(dashboardHTML, `sensitive_data":[]`) {
		t.Fatal("dashboard HTML must not embed protected data")
	}
}

func TestDashboardAuthGateContract(t *testing.T) {
	start := strings.Index(dashboardHTML, "async function api(url,options){")
	end := strings.Index(dashboardHTML, "function staleStoreError(){")
	if start < 0 || end < 0 || end < start {
		t.Fatal("api() function not found in dashboard script")
	}
	body := dashboardHTML[start:end]
	managed := strings.Index(body, "managed=String(url).indexOf(managementBase)===0")
	guard := strings.Index(body, "if(!managementKey&&managed)throw authError(t('gate.required'));")
	sentKey := strings.Index(body, "var sentKeyValue=managementKey;")
	timer := strings.Index(body, "var timer=setTimeout(function(){")
	if managed < 0 || guard < 0 || sentKey < 0 || timer < 0 {
		t.Fatal("api() must contain the no-key guard, capture whether a key was sent before the fetch, and start the abort timer")
	}
	if guard > timer {
		t.Fatal("api() must refuse unauthenticated management requests before starting the abort timer")
	}
	for _, required := range []string{
		"if(response.status===401||response.status===403)",
		// An answer for a key the page has already replaced must not end the session in use.
		"if(managed&&managementKey!==sentKeyValue)throw authError(t('gate.invalid'));",
		"var failedKey=sentKeyValue;",
		"var centerKey=decodeCliProxyAuth(true);",
		"forgetStoredKeys();",
		"managementKey='';",
		"if(failedKey&&centerKey&&failedKey===centerKey){try{sessionStorage.setItem('tokens-statistic-center-rejected',centerKey);}catch(_error){}}",
		"var centerRejected=centerKey&&sessionStorage.getItem('tokens-statistic-center-rejected')===centerKey;",
		"showAuth(failedKey?(centerRejected?t('gate.centerInvalid'):t('gate.invalid')):t('gate.required'),true);",
		"throw authError(failedKey?t('gate.invalid'):t('gate.required'));",
		// A 404 that carries one of the plugin's codes is a business answer; only a 404 without one means the plugin is not there.
		"if(response.status===404&&!(payload&&payload.code)){showAuth(t('gate.notFound'),true);throw authError(t('gate.notFound'));}",
	} {
		if !dashboardHas(body, required) {
			t.Fatalf("api() must classify 401/403 as an auth failure (recording a rejected center credential), guide on 404, and return to the auth page: missing %q", required)
		}
	}
	if !strings.Contains(dashboardHTML, `<div id="authView" class="auth-view" hidden>`) {
		t.Fatal("auth view must exist and start hidden")
	}
	for _, required := range []string{
		"managementKey=sessionStorage.getItem('tokens-statistic-key')||readRememberedKey()||decodeCliProxyAuth()||'';if(managementKey)startDashboard();else showAuth();",
		"function showAuth(message,isError){if(refreshTimer){clearInterval(refreshTimer);refreshTimer=null;}",
		"if(!key){authMessage(t('gate.required'),true);return;}",
		"api(managementBase+'/preferences',{onStoreEpoch:function(seen){authEpoch=seen;}}).then(function(){",
		"hideAuth();startDashboard();",
		"authMessage(error&&error.isAuthError?t('gate.invalid'):t('gate.network'),true)",
		"#appView.hidden{display:none!important}",
	} {
		if !strings.Contains(dashboardHTML, required) {
			t.Fatalf("dashboard missing auth-page flow contract %q", required)
		}
	}
}

func TestDashboardAuthPageAssets(t *testing.T) {
	start := strings.Index(dashboardHTML, `<div id="authView"`)
	end := strings.Index(dashboardHTML, `<div id="appView">`)
	if start < 0 || end < 0 || end < start {
		t.Fatal("auth view markup not found before the app view")
	}
	auth := dashboardHTML[start:end]
	for _, required := range []string{
		`src="data:image/svg+xml;base64,`,
		`width="72" height="72"`,
		`data-i18n="app.tagline"`,
		`data-i18n="gate.heading"`,
		`data-i18n="gate.description"`,
		`data-i18n-placeholder="gate.placeholder"`,
		`data-i18n="gate.verify"`,
		`data-i18n="gate.remember"`,
		`class="eye-button"`,
	} {
		if !strings.Contains(auth, required) {
			t.Fatalf("auth view missing required asset or i18n hook %q", required)
		}
	}
	for _, code := range []string{"en", "zh-CN", "zh-TW", "ru", "vi", "ko", "tr"} {
		data, err := os.ReadFile(filepath.Join("web", "locales", code+".json"))
		if err != nil {
			t.Fatalf("read locale %s: %v", code, err)
		}
		entries := map[string]string{}
		if err := json.Unmarshal(data, &entries); err != nil {
			t.Fatalf("locale %s invalid JSON: %v", code, err)
		}
		for _, key := range []string{"app.tagline", "gate.heading", "gate.verify", "gate.remember", "gate.invalid", "gate.network", "gate.showKey", "gate.hideKey"} {
			if entries[key] == "" {
				t.Fatalf("locale %s missing auth-page string %q", code, key)
			}
		}
	}
}

func TestDashboardSyncSettingsSaveFeedback(t *testing.T) {
	start := strings.Index(dashboardHTML, "async function saveSyncSettings(){")
	end := strings.Index(dashboardHTML, "function setPricingBusy(")
	if start < 0 || end < 0 || end < start {
		t.Fatal("saveSyncSettings() not found in dashboard script")
	}
	body := dashboardHTML[start:end]
	for _, required := range []string{
		"document.getElementById('syncSettingsToast')",
		"t('pricing.settingsSaved'",
		"toast.classList.add('is-visible')",
		"syncSettingsToastTimer=setTimeout(function(){toast.classList.remove('is-visible');},2500)",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("saveSyncSettings must surface the save result via the top-center toast: missing %q", required)
		}
	}
	if strings.Contains(body, "text('status'") {
		t.Fatal("saveSyncSettings must not report success via the page-level #status element hidden behind the modal dialog")
	}
	if strings.Contains(dashboardHTML, "syncSettingsStatus") {
		t.Fatal("the superseded inline sync-settings status tag must be removed")
	}
	if !strings.Contains(dashboardHTML, `<div id="syncSettingsToast" class="pricing-toast" role="status" aria-live="polite"></div>`) {
		t.Fatal("pricing dialog must contain the top-center toast element")
	}
	for _, css := range []string{
		".apikey-filter-count[hidden]{display:none}",
		".pricing-toast{position:fixed;top:64px;left:50%",
		".pricing-toast.is-visible{opacity:1",
		".pricing-toast{transition:none}",
	} {
		if !strings.Contains(dashboardHTML, css) {
			t.Fatalf("dashboard stylesheet missing rule %q", css)
		}
	}
}

func TestDashboardTimePickerWrapsAtLimits(t *testing.T) {
	for _, stale := range []string{`max="23"`, `max="59"`} {
		if strings.Contains(dashboardHTML, stale) {
			t.Fatalf("time picker inputs must not hard-cap the native spinner: found %s", stale)
		}
	}
	if !strings.Contains(dashboardHTML, "value=((value%span)+span)%span;") {
		t.Fatal("applyTimePickerPart must wrap overflow in both directions (up: 23->00, down: 0->23)")
	}
}

func TestDashboardDimensionTableStaysStableDuringRefresh(t *testing.T) {
	start := strings.Index(dashboardHTML, "async function load(resetRequestPage){")
	end := strings.Index(dashboardHTML, "function animateText(")
	if start < 0 || end < 0 || end < start {
		t.Fatal("load() not found in dashboard script")
	}
	loadBody := dashboardHTML[start:end]
	if strings.Contains(loadBody, "currentDimensionGroups=[]") || strings.Contains(loadBody, "dimensionTotal=0;") {
		t.Fatal("load() must not wipe the dimension table before refetching: keep the previous rows visible until the fresh groups response replaces them")
	}
	rvStart := strings.Index(dashboardHTML, "function renderVisuals(){")
	rvEnd := strings.Index(dashboardHTML, "function cell(row,value,cls){")
	if rvStart < 0 || rvEnd < 0 || rvEnd < rvStart {
		t.Fatal("renderVisuals() not found in dashboard script")
	}
	renderBody := dashboardHTML[rvStart:rvEnd]
	guarded := "if(!currentDimensionGroups.length&&!dimensionTotal)renderGroups(currentDimensionGroups,dimensionTotal);"
	if !strings.Contains(renderBody, guarded) {
		t.Fatal("renderVisuals must re-render the dimension table only on first paint; loadGroups owns later updates")
	}
	tuStart := strings.Index(dashboardHTML, "function toggleTokenUnit(){")
	tuEnd := strings.Index(dashboardHTML, "function duration(")
	if tuStart < 0 || tuEnd < 0 || tuEnd < tuStart {
		t.Fatal("toggleTokenUnit() not found in dashboard script")
	}
	if !strings.Contains(dashboardHTML[tuStart:tuEnd], "renderGroups(currentDimensionGroups,dimensionTotal);") {
		t.Fatal("toggleTokenUnit must re-render the dimension table so its token columns follow the switched unit")
	}
}

func TestDashboardDimensionSortInstantFeedback(t *testing.T) {
	start := strings.Index(dashboardHTML, "function setDimensionSort(key){")
	end := strings.Index(dashboardHTML, "function setDimensionColumnVisible(key,visible){")
	if start < 0 || end < 0 || end < start {
		t.Fatal("setDimensionSort() not found in dashboard script")
	}
	body := dashboardHTML[start:end]
	header := strings.Index(body, "renderDimensionHeaders();")
	fetch := strings.Index(body, "loadGroups(statsLoadSequence")
	if header < 0 || fetch < 0 {
		t.Fatal("setDimensionSort must re-render the headers and refetch groups")
	}
	if header > fetch {
		t.Fatal("setDimensionSort must update the sort arrows before the server round trip so the click is acknowledged instantly")
	}
	lgStart := strings.Index(dashboardHTML, "function setDimensionTableLoading(loading){")
	lgEnd := strings.Index(dashboardHTML, "function loadGroups(sequence,query,round){")
	if lgStart < 0 || lgEnd < 0 {
		t.Fatal("setDimensionTableLoading() helper or loadGroups() not found")
	}
	helperEnd := strings.Index(dashboardHTML[lgStart:], "\n}")
	if helperEnd < 0 {
		t.Fatal("setDimensionTableLoading() helper has no end")
	}
	helper := dashboardHTML[lgStart : lgStart+helperEnd]
	for _, required := range []string{
		"table.classList.toggle('is-loading',!!loading)",
		"table.setAttribute('aria-busy','true')",
		"table.removeAttribute('aria-busy')",
	} {
		if !strings.Contains(helper, required) {
			t.Fatalf("setDimensionTableLoading must drive the is-loading class and aria-busy state: missing %q", required)
		}
	}
	loadBody := dashboardHTML[lgEnd : lgEnd+2200]
	for _, required := range []string{
		"dimensionLoadPending++;setDimensionTableLoading(true);",
		".finally(function(){dimensionLoadPending=Math.max(0,dimensionLoadPending-1);if(!dimensionLoadPending)setDimensionTableLoading(false);})",
	} {
		if !dashboardHas(loadBody, required) {
			t.Fatalf("loadGroups must show the loading state while the groups request is in flight and clear it afterwards: missing %q", required)
		}
	}
	if !strings.Contains(dashboardHTML, "dimensionLoadPending=0,") {
		t.Fatal("dimensionLoadPending counter must be declared in the dashboard state variables")
	}
	for _, css := range []string{
		".dimension-table tbody{transition:opacity .12s ease}",
		".dimension-table.is-loading tbody{opacity:.55}",
	} {
		if !strings.Contains(dashboardHTML, css) {
			t.Fatalf("dashboard stylesheet missing dimension-table loading rule %q", css)
		}
	}
}

func TestDashboardCliProxyAuthReadsStateEnvelope(t *testing.T) {
	start := strings.Index(dashboardHTML, "function decodeCliProxyAuth(")
	end := strings.Index(dashboardHTML, "function decodeStorageValue(")
	if start < 0 || end < 0 || end < start {
		t.Fatal("decodeCliProxyAuth() not found in dashboard script")
	}
	body := dashboardHTML[start:end]
	if !strings.Contains(body, "parsed.managementKey") {
		t.Fatal("decodeCliProxyAuth must still read the management key from the flat cli-proxy-auth format")
	}
	if !strings.Contains(body, "parsed.state&&parsed.state.managementKey") {
		t.Fatal("decodeCliProxyAuth must fall back to the nested {state:{managementKey}} storage envelope; without it embedded authentication opens the key gate")
	}
}

func TestDashboardApiKeyTrackingThreeState(t *testing.T) {
	// The tracking switch starts UNKNOWN (null) so the dashboard never flashes
	// "API Key 追踪未启用" before /api-key-info answers; the notice may only
	// render once the backend has explicitly reported tracking as disabled.
	if !strings.Contains(dashboardHTML, "apiKeyTrackingEnabled=null") {
		t.Fatal("tracking switch must start in the unknown state (null), not assumed-disabled")
	}
	start := strings.Index(dashboardHTML, "function renderAPIKeyFilter(focusRef){")
	end := strings.Index(dashboardHTML, "function setSelectedAPIKeyRefs(values,focusRef){")
	if start < 0 || end < 0 || end < start {
		t.Fatal("renderAPIKeyFilter() not found in dashboard script")
	}
	body := dashboardHTML[start:end]
	for _, required := range []string{
		"var trackingKnown=apiKeyTrackingEnabled!==null;",
		"filter.hidden=!trackingKnown||!apiKeyTrackingEnabled;",
		"tracking.hidden=!trackingKnown||!!apiKeyTrackingEnabled;",
		"button.disabled=!trackingKnown||!apiKeyTrackingEnabled;",
		"if(!trackingKnown||!apiKeyTrackingEnabled){closeAPIKeyFilterMenu(false);return;}",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("renderAPIKeyFilter must implement the unknown/enabled/disabled three-state contract: missing %q", required)
		}
	}
	// The API Key filter button must match enhanced-select baseline sizing
	// (min-width 160px, max-width min(420px, 100%), min-height 38px) and use the
	// shared CSS-drawn chevron (content-box 7px + 1.5px currentColor strokes,
	// matching ::after pseudo-element sizing, flip-on-open) rather than a font glyph.
	for _, required := range []string{
		".apikey-filter-button{position:relative;display:inline-flex;align-items:center;gap:6px;min-width:160px;max-width:min(420px,100%);min-height:38px;padding:8px 30px 8px 11px;",
		"@media(max-width:560px){.apikey-filter{width:100%;min-width:0;align-items:stretch;flex-direction:column}.apikey-filter-button{width:100%;min-width:0;max-width:none}}",
		".apikey-filter-caret{position:absolute;right:11px;box-sizing:content-box;width:7px;height:7px;border-right:1.5px solid currentColor;border-bottom:1.5px solid currentColor;transform:translateY(-2px) rotate(45deg);transition:transform 160ms cubic-bezier(.2,.8,.2,1)}",
		".apikey-filter-button[aria-expanded='true'] .apikey-filter-caret{transform:translateY(2px) rotate(225deg)}",
		`<span class="apikey-filter-caret" aria-hidden="true"></span>`,
	} {
		if !strings.Contains(dashboardHTML, required) {
			t.Fatalf("API Key filter caret must mirror the enhanced-select chevron: missing %q", required)
		}
	}
	for _, forbidden := range []string{
		"aria-hidden=\"true\">⌄</span>",
		".apikey-filter-caret{margin-left:auto",
	} {
		if strings.Contains(dashboardHTML, forbidden) {
			t.Fatalf("API Key filter caret must not fall back to a text glyph %q", forbidden)
		}
	}
}

func TestDashboardCardsWatermarkUsesPluginLogo(t *testing.T) {
	if !strings.Contains(dashboardHTML, `.card::after{content:"";position:absolute;right:-62px;bottom:-66px;width:152px;height:152px;background-color:color-mix(in srgb,var(--primary-color) 8%,transparent)`) {
		t.Fatal("summary cards must carry the plugin-logo corner watermark at 8% tint")
	}
	if !strings.Contains(dashboardHTML, `-webkit-mask:url("data:image/svg+xml;base64,`) || !strings.Contains(dashboardHTML, `mask:url("data:image/svg+xml;base64,`) {
		t.Fatal("card watermark mask must resolve the inlined plugin logo data URI")
	}
	if strings.Contains(dashboardHTML, "right:-29px;bottom:-36px;width:90px;height:90px") {
		t.Fatal("the superseded corner arc decoration must be removed")
	}
}

func TestDashboardDoesNotServerRenderUsageValues(t *testing.T) {
	malicious := `</td><script>alert(1)</script>`
	if strings.Contains(dashboardHTML, malicious) {
		t.Fatal("dashboard unexpectedly embeds usage fixture")
	}
	if !strings.Contains(dashboardHTML, "td.textContent=value") {
		t.Fatal("usage cells are not rendered with textContent")
	}
}

func TestDashboardHeaderKeepsHostClearanceAndControlGroups(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`.heading{min-width:0;padding:2px clamp(96px,10vw,152px) 0 0}`,
		`class="control-row control-filters"`,
		`class="control-group control-actions"`,
		`flex-wrap:nowrap`,
		`.control-actions{flex:0 0 auto;margin-left:auto}`,
		`button.control{display:inline-flex;align-items:center;justify-content:center;gap:7px;padding:8px 12px;font-weight:650;white-space:nowrap}`,
		`@media(max-width:820px){.heading{padding-right:clamp(72px,12vw,112px)}`,
		`.control-row{display:flex;align-items:center;gap:8px;min-width:0;flex-wrap:wrap}`,
		`.control-actions{margin-left:0}`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing header layout contract %q", required)
		}
	}
	for _, forbidden := range []string{
		`--host-overlay-safe-inset`,
		`<label class="language-control">`,
		`id="languageSelect"`,
		`__MSG_`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("dashboard unexpectedly contains forbidden header markup %q", forbidden)
		}
	}
}

func TestDashboardAnalysisSeriesTogglesAreAccessible(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`class="series-key" role="group"`,
		`data-i18n-aria="analysis.series.aria"`,
		`class="series-key-button" data-series="ttft" aria-pressed="false"`,
		`class="series-key-button" data-series="latency" aria-pressed="false"`,
		`class="series-key-button" data-series="requests" aria-pressed="true"`,
		`class="series-key-button" data-series="successRate" aria-pressed="true"`,
		`class="series-key-button" data-series="cacheRate" aria-pressed="true"`,
		`data-series="totalTokens"`,
		`data-series="input"`,
		`data-series="output"`,
		`data-series="cacheRead"`,
		`function toggleTrendSeries(key)`,
		`function trendSeriesVisible(key)`,
		`hiddenTrendSeries=new Set(['ttft','latency','totalTokens','input','output','cacheRead'])`,
		`button.setAttribute('aria-pressed',visible?'true':'false')`,
		`t('analysis.series.hide',{series:trendSeriesLabel(key)})`,
		`t('analysis.series.show',{series:trendSeriesLabel(key)})`,
		`t('analysis.series.allHidden')`,
		`syncTrendSeriesButtons();renderAnalysis();`,
		`.series-key-button[aria-pressed='false']`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing analysis series toggle contract %q", required)
		}
	}
}

func TestDashboardAnalysisZoomHelpDoesNotOverlapAxis(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`.chart-wrap{position:relative;display:grid;grid-template-rows:minmax(0,1fr) auto;`,
		`document.getElementById('analysisWrap').addEventListener('wheel'`,
		`id="analysisZoomTip" data-info-tip-key="trend.zoomTip" data-info-tip-label-key="trend.zoom.aria"`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing zoom-help contract %q", required)
		}
	}
	for _, forbidden := range []string{
		`.zoom-tip{position:absolute;right:6px;bottom:2px`,
		`.chart-wrap,.chart-wrap svg{min-height:300px;height:300px}`,
		`<div class="chart-footer"`,
		`</svg><div class="zoom-tip"`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("dashboard retained overlapping or obsolete zoom-help layout %q", forbidden)
		}
	}
}

func TestDashboardChartAccessibilityIsKeyboardOperable(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		"class:'bar-hit',tabindex:0",
		"'aria-label':point.label+' '+parts.join(' ')",
		"hit.dataset.index=index;",
		"function initializeAnalysisTooltipDelegation(){var chart=document.getElementById('analysisChart');if(!chart)return;var active=null;",
		"chart.addEventListener('mouseover',function(event){var point=pointAt(event.target);if(point&&active!==point){active=point;showAnalysisTooltip(event,point);}});",
		"chart.addEventListener('mousemove',function(event){var point=pointAt(event.target);if(point)moveTooltip(event);else if(active){active=null;hideTooltip();}});",
		"chart.addEventListener('mouseleave',function(){if(active){active=null;hideTooltip();}});",
		"chart.addEventListener('focusin',function(event){var point=pointAt(event.target);if(point){active=point;showAnalysisTooltip(event,point);}});",
		"chart.addEventListener('focusout',function(){if(active){active=null;hideTooltip();}});",
		"if(event.key==='Enter'||event.key===' ')",
		"event.preventDefault();selectModel(modelIdentity(group.model));",
		"td.classList.add('model-cell')",
		"td.setAttribute('role','button')",
		`data-i18n-aria="trend.zoomOut.title"`,
		`data-i18n-aria="trend.zoomIn.title"`,
		`.bar-hit:focus-visible`,
		`class="series-key-button"`,
		`aria-pressed="true"`,
	} {
		if !dashboardHas(html, required) {
			t.Fatalf("dashboard missing interactive chart accessibility behavior %q", required)
		}
	}
}

func TestDashboardSummaryCardsShowAllTwelveMetrics(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`animateText('avgTTFT',secondsText(avgTTFT))`,
		`animateText('avgLatency',secondsText(avgLatency))`,
		`animateText('totalCalls',fmt(totalCalls))`,
		`animateText('successCalls',fmt(successCalls))`,
		`animateText('successRate',rateText(successRate))`,
		`animateText('failedCalls',fmt(failedCalls))`,
		`animateText('failureRate',rateText(failureRate))`,
		`animateText('totalTokens',formatTokenTotal(summary.total_tokens))`,
		`animateText('inputTokens',formatTokenTotal(summary.input_tokens))`,
		`animateText('outputTokens',formatTokenTotal(summary.output_tokens))`,
		`animateText('cacheReadTokens',formatTokenTotal(summary.cache_read_tokens))`,
		`animateText('cacheRate',formatCacheHitRate(cacheRate))`,
		`successCalls=Math.max(0,totalCalls-failedCalls)`,
		`successRate=totalCalls?successCalls/totalCalls*100:null`,
		`failureRate=totalCalls?failedCalls/totalCalls*100:null`,
		`kindSums.read/kindSums.denominator*100`,
		`avgTTFT=Number(summary.ttft_samples||0)>0?Number(summary.total_ttft_ns||0)/Number(summary.ttft_samples||0)/1e9:null`,
		`avgLatency=Number(summary.latency_samples||0)>0?Number(summary.total_latency_ns||0)/Number(summary.latency_samples||0)/1e9:null`,
		`cache_read_tokens`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing summary card metric %q", required)
		}
	}
	for _, forbidden := range []string{
		`animateText('totalCost'`,
		`animateText('topModel'`,
		`animateText('requests'`,
		`text('requestDetail'`,
		`text('tokenDetail'`,
		`summary.total_tokens=summary.input_tokens`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("dashboard retained obsolete summary card behavior via %q", forbidden)
		}
	}
}

func TestDashboardSummaryCardsShareUniformVerticalRhythm(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`.card{position:relative;display:grid;grid-template-rows:auto minmax(2.4em,1fr) auto`,
		`.card .label{display:flex;align-items:center;gap:7px;min-height:28px;color:var(--text-secondary);font-size:12px;font-weight:650;white-space:nowrap}`,
		`.card .value{position:relative;z-index:1;display:flex;align-items:center;margin-top:10px;min-height:2.4em`,
		`.card .detail{position:relative;z-index:1;margin-top:8px;min-height:2.7em`,
		`line-height:1.35`,
		`.card-switch{position:absolute;top:15px;right:8px;`,
		`id="tokenUnitButton" class="card-switch"`,
		`.card::after{content:"";position:absolute;right:-62px;bottom:-66px;width:152px;height:152px`,
		`.cards{display:grid;grid-template-columns:repeat(7,minmax(118px,1fr))`,
		`@media(max-width:820px){.heading{padding-right:clamp(72px,12vw,112px)}`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing summary-card rhythm contract %q", required)
		}
	}
	for _, forbidden := range []string{
		`id="modelBadge"`,
		`id="currencyButton"`,
		`class="value model-value"`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("dashboard retained obsolete summary card markup %q", forbidden)
		}
	}
}

func TestPricingDialogSyncHelpAndScrollContract(t *testing.T) {
	// The pricing dialog keeps wheel scrolling contained, splits list/sync panels
	// into tabs with mobile card layout, surfaces edit validation inside the edit
	// modal, provides an in-theme confirmation dialog, and moves sync help into
	// sibling info-tip triggers outside field labels.
	required := []string{
		`box-shadow:0 24px 70px rgb(0 0 0/.32);overscroll-behavior:contain}`,
		`html:has(dialog:modal){overflow:hidden;padding-right:var(--modal-scrollbar-gap,0px)}`,
		`dialog input:not([type=checkbox]),dialog textarea,.auth-field input{font-size:16px}`,
		`initializeModalScrollbarCompensation()`,
		`window.matchMedia('(pointer: coarse)').matches`,
		`id="pricingTabList"`,
		`id="pricingTabSync"`,
		`id="priceCardList"`,
		`id="priceEditError"`,
		`id="priceConfirmDialog"`,
		`id="pricingLockInfoTip" data-info-tip-key="pricing.lockSummaryTip"`,
		`<div class="model-source-main"><button id="loadCLIModels" class="control" type="button" data-i18n="button.loadModels">Load current models</button><button type="button" class="info-tip" id="modelSourceInfoTip" data-info-tip-key="pricing.modelSourceHint"`,
		`.model-source-main{display:flex;align-items:center;gap:10px;flex-wrap:wrap}`,
		`id="providerPriorityInfoTip" data-info-tip-key="pricing.providerPriorityHelp" data-info-tip-label-key="pricing.providerPriority" data-info-tip-desc-id="providerPriorityDesc"`,
		`<textarea id="providerPriority" autocomplete="off" aria-describedby="providerPriorityDesc"></textarea><span id="providerPriorityDesc" class="sr-only" data-i18n="pricing.providerPriorityHelp">`,
		`id="ignoredSuffixesInfoTip" data-info-tip-key="pricing.ignoredSuffixesHelp" data-info-tip-label-key="pricing.ignoredSuffixes" data-info-tip-desc-id="ignoredSuffixesDesc"`,
		`<textarea id="ignoredSuffixes" autocomplete="off" aria-describedby="ignoredSuffixesDesc"></textarea><span id="ignoredSuffixesDesc" class="sr-only" data-i18n="pricing.ignoredSuffixesHelp">`,
		`id="syncMappingsInfoTip" data-info-tip-key="pricing.mappingsHelp" data-info-tip-label-key="pricing.mappings" data-info-tip-desc-id="syncMappingsDesc"`,
		`<textarea id="syncMappings" autocomplete="off" aria-describedby="syncMappingsDesc"></textarea><span id="syncMappingsDesc" class="sr-only" data-i18n="pricing.mappingsHelp">`,
	}
	html := dashboardHTML
	for _, item := range required {
		if !strings.Contains(html, item) {
			t.Fatalf("pricing dialog missing sync help/scroll contract %q", item)
		}
	}
	for _, forbidden := range []string{
		"margin-right:176px",
		".sync-field small",
		".model-source-status",
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("pricing dialog still contains obsolete pattern %q", forbidden)
		}
	}
}

func TestDashboardInfoTipArchitectureContract(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`.info-tip{`,
		`.info-tip::before{`,
		`@media(hover:hover) and (pointer:fine){.info-tip:hover{`,
		`.info-tip-bubble{position:fixed;`,
		`function initializeInfoTips()`,
		`function syncInfoTipsLocale()`,
		`button.closest('dialog[open]')||document.body`,
		`document.addEventListener('cancel',`,
		`event.pointerType==='touch'`,
		`(activeInfoTipReason==='focus'||activeInfoTipReason==='pinned')&&activeInfoTipTrigger`,
		`id="throughputInfoTip" data-info-tip-key="throughput.subtitle" data-info-tip-label-key="throughput.title"`,
		`id="healthInfoTip" data-info-tip-key="health.subtitle" data-info-tip-label-key="health.title"`,
		`id="analysisInfoTip" data-info-tip-key="analysis.subtitle" data-info-tip-label-key="analysis.title"`,
		`id="analysisZoomTip"`,
		`id="requestTableInfoTip"`,
		`id="dimensionTableInfoTip" data-info-tip-key="table.dimensions.subtitle" data-info-tip-label-key="table.dimensions.title"`,
		`id="rangeEndInfoTip"`,
		`id="pricingLockInfoTip" data-info-tip-key="pricing.lockSummaryTip" data-info-tip-label-key="pricing.title" data-info-tip-placement="bottom"`,
		`id="modelSourceInfoTip"`,
		`id="providerPriorityInfoTip"`,
		`id="ignoredSuffixesInfoTip"`,
		`id="syncMappingsInfoTip"`,
		// Layout regression contracts for subgrid health rows, read-only count boxes, and Russian pricing min-width.
		`.health-body{display:grid;grid-template-columns:max-content minmax(0,1fr) minmax(44px,max-content);`,
		`.page-count-value{display:inline-flex;align-items:center;min-width:66px;min-height:30px;padding:5px 7px;border:1px solid var(--border-color);border-radius:7px;background:var(--bg-primary);color:var(--text-primary);font-size:11px;font-variant-numeric:tabular-nums;line-height:1.2;user-select:text;cursor:default;`,
		`:lang(ru) .price-table{min-width:1020px}`,
		`button,select,input,textarea{font:inherit}`,
		`button.control.danger{border-color:var(--warning-color);background:var(--warning-color);color:#fff}`,
		`button.control.danger:hover:not(:disabled){border-color:color-mix(in srgb,var(--warning-color) 86%,#000);background:color-mix(in srgb,var(--warning-color) 86%,#000);color:#fff}`,
		`.price-card-btn.danger{color:var(--error-color);border-color:var(--error-border);background:var(--error-soft)}`,
		`.price-card-btn:disabled,.price-card-btn.danger:disabled{color:var(--text-tertiary);border-color:var(--border-color);background:var(--bg-primary);`,
		`.price-table-scroll{max-height:min(54vh,520px);overflow:auto;border:1px solid var(--border-color);border-radius:10px;`,
		`.price-edit-switch input{width:14px;height:14px;flex:0 0 auto;margin:0;accent-color:var(--primary-color);cursor:pointer}`,
		`.pricing-tags-row{display:flex;gap:6px;flex-wrap:wrap;align-items:center}`,
		`#pricingDialog .pricing-tags-row{display:contents}`,
		`.tag[hidden]{display:none!important}`,
		`requestTime(new Date(data.last_used))`,
		`clockTime(new Date(data.generated_at))`,
		`var priceSeq=++priceLoadSequence,`,
		`function priceTableSignature()`,
		`threshold.value=tier&&tier.threshold?String(tier.threshold):''`,
		`if(Number.isNaN(d.getTime()))return t('locale.unavailable')`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing info-tip contract %q", required)
		}
	}
	for _, forbidden := range []string{
		`id="costInfoTip"`,
		`id="requestTableSubtitle"`,
		`id="healthScope"`,
		`id="tableSubtitle"`,
		`id="requestPageStatus"`,
		`id="dimensionPageStatus"`,
		`border-radius:var(--radius-md)`,
		`cursor:help`,
		`button.danger{`,
		`button.danger:hover`,
		`status.costUnavailable`,
		`status.priceBook`,
		`pricing.missingNone`,
		`pricing.syncSummary`,
		`renderHealthScope`,
		`data-info-tip-parts`,
		`export-caret`,
		`.model-filter{`,
		`.source-filter{`,
		`.price-table th.num-col{`,
		`pagination.count`,
		`pagination.countRange`,
		`model.groups`,
		`model.groupsRange`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("dashboard should not contain removed pattern %q", forbidden)
		}
	}
	// Keep frontend fallback sync defaults aligned with store.DefaultPriceSyncSettings().
	defaults := store.DefaultPriceSyncSettings()
	defaultMatch := regexp.MustCompile(`var DEFAULT_PRICE_SYNC_SETTINGS=(\{[^;]+\});`).FindStringSubmatch(html)
	if len(defaultMatch) != 2 {
		t.Fatal("dashboard missing DEFAULT_PRICE_SYNC_SETTINGS definition")
	}
	jsObj := strings.ReplaceAll(defaultMatch[1], `'`, `"`)
	jsObj = regexp.MustCompile(`([{\[,])([a-z_]+):`).ReplaceAllString(jsObj, `$1"$2":`)
	var frontDefaults struct {
		ProviderPriority []string `json:"provider_priority"`
		IgnoredSuffixes  []string `json:"ignored_suffixes"`
	}
	if err := json.Unmarshal([]byte(jsObj), &frontDefaults); err != nil {
		t.Fatalf("parse DEFAULT_PRICE_SYNC_SETTINGS: %v (%s)", err, jsObj)
	}
	if !reflect.DeepEqual(frontDefaults.ProviderPriority, defaults.ProviderPriority) || !reflect.DeepEqual(frontDefaults.IgnoredSuffixes, defaults.IgnoredSuffixes) {
		t.Fatalf("frontend sync defaults %+v diverge from backend %+v", frontDefaults, defaults)
	}
	// Keep info-tip copy concise and clean without semicolons or parentheses across all locales.
	for _, code := range []string{"en", "zh-CN", "zh-TW", "ru", "vi", "ko", "tr"} {
		data, err := localeFS.ReadFile("web/locales/" + code + ".json")
		if err != nil {
			t.Fatalf("locale %s: %v", code, err)
		}
		var catalog map[string]string
		if err := json.Unmarshal(data, &catalog); err != nil {
			t.Fatalf("locale %s decode: %v", code, err)
		}
		for _, key := range []string{
			"throughput.subtitle",
			"health.subtitle",
			"analysis.subtitle",
			"trend.zoomTip",
			"table.requests.subtitle",
			"table.dimensions.subtitle",
			"range.endExclusive",
			"pricing.lockSummaryTip",
			"pricing.modelSourceHint",
			"pricing.providerPriorityHelp",
			"pricing.ignoredSuffixesHelp",
			"pricing.mappingsHelp",
		} {
			if strings.ContainsAny(catalog[key], `;；()（）`) {
				t.Fatalf("locale %s key %q should avoid semicolons and parentheses: %q", code, key, catalog[key])
			}
		}
	}
	// Keep info-tip triggers outside <label> so touch taps do not focus inputs and screen readers do not pollute control names.
	for _, labelHTML := range regexp.MustCompile(`<label\b[^>]*>[\s\S]*?</label>`).FindAllString(html, -1) {
		if strings.Contains(labelHTML, `class="info-tip"`) {
			t.Fatalf("info-tip trigger must never be placed inside a <label> element: %s", labelHTML)
		}
	}
}

func TestDashboardPricingLastSavedContract(t *testing.T) {
	// Save confirmation toast is fixed 64px below the viewport top; pricing tags are
	// grouped into two desktop rows (flattened on mobile) with server-backed last-sync
	// and last-saved chips that refresh immediately on save.
	required := []string{
		`<div class="pricing-tags"><div class="pricing-tags-row"><span id="priceRevision" class="tag plain">Price book version: #—</span><span id="priceCoverageStatus" class="tag plain" data-i18n="pricing.coverageWaiting">Price coverage: cost data unavailable</span><span id="lastSyncSummaryStatus" class="tag plain" hidden></span></div><div class="pricing-tags-row"><span id="lastSyncStatus" class="tag plain" data-i18n="pricing.lastSync">Not synchronized with models.dev</span><span id="lastSaveStatus" class="tag plain" data-i18n="pricing.lastSavedNone">Never saved</span><span id="missingPriceStatus" class="tag plain" hidden></span><span id="priceLimitStatus" class="tag warn" hidden></span></div></div>`,
		"lastSync=null,lastSaved=null",
		"lastSaved=book.saved_at?new Date(book.saved_at):null;",
		".pricing-toast{position:fixed;top:64px;left:50%;transform:translate(-50%,-8px);",
		"fillSyncSettings();renderPricingStatus();",
		"lastSync.completed_at?requestTime(new Date(lastSync.completed_at)):t('locale.unavailable')",
		"text('lastSyncStatus',t('pricing.lastSyncTime',{time:completed}));",
		"text('lastSyncSummaryStatus',t('pricing.syncStats',{",
		"text('lastSaveStatus',lastSaved?t('pricing.lastSaved',{time:requestTime(lastSaved)}):t('pricing.lastSavedNone'));",
		"(missing.length>8?' +'+(missing.length-8):'')",
		// The dialog entrance animation must stay on .dialog-body: a transform
		// (or will-change) on the dialog itself would turn it into the fixed
		// toast's containing block and silently re-anchor top:64px to the dialog.
		"dialog#pricingDialog{width:min(1120px,calc(100vw - 28px));border:0;border-radius:0;background:transparent;box-shadow:none;overflow:visible;pointer-events:none}",
		"#pricingDialog .dialog-body{border:1px solid var(--border-color);border-radius:13px;background:var(--bg-primary);box-shadow:0 24px 70px rgb(0 0 0/.32);opacity:0;transform:translateY(14px) scale(.975);transition:opacity 240ms cubic-bezier(.16,1,.3,1),transform 240ms cubic-bezier(.16,1,.3,1);will-change:opacity,transform}",
		"#pricingDialog.is-open .dialog-body{opacity:1;transform:translateY(0) scale(1)}",
		"void pricingDialog.offsetWidth;",
	}
	for _, item := range required {
		if !dashboardHas(dashboardHTML, item) {
			t.Fatalf("dashboard missing last-saved contract %q", item)
		}
	}
	for _, forbidden := range []string{
		".pricing-toast{position:fixed;bottom:18px",
		"saved_at?new Date(book.saved_at):'',",
		"pointer-events:none;transform:translateY(8px)",
		"dialog#pricingDialog.is-open{opacity:1;pointer-events:auto;transform:",
	} {
		if strings.Contains(dashboardHTML, forbidden) {
			t.Fatalf("dashboard contains outdated last-saved pattern %q", forbidden)
		}
	}
}

func TestDashboardLocalesCatalog(t *testing.T) {
	// All seven locale codes must be embedded in the HTML.
	for _, code := range []string{"en", "zh-CN", "zh-TW", "ru", "vi", "ko", "tr"} {
		if !strings.Contains(dashboardHTML, `"`+code+`"`) {
			t.Fatalf("dashboardHTML missing locale code %q", code)
		}
	}

	// The embedded JSON blob must decode to a map containing all seven locales
	// with the required base keys.
	const marker = "/*LOCALE_PLACEHOLDER*/"
	if strings.Contains(dashboardHTML, marker) {
		t.Fatal("dashboardHTML still contains unresolved locale placeholder")
	}

	// Verify each locale file individually via the embed FS.
	requiredKeys := []string{
		"app.title",
		"button.refresh",
		"button.reset",
		"button.downloadBackup",
		"button.restoreBackup",
		"backup.preparing",
		"backup.success",
		"backup.failed",
		"backup.keyPrompt",
		"backup.restoreWarning",
		"backup.restoring",
		"backup.restored",
		"backup.fileTooLarge",
		"status.loading",
		"status.costRefreshing",
		"status.costRefreshFailed",
		"chart.noCalls",
		"chart.noRequests",
		"table.cacheHitRate",
		"table.dimensions.subtitle",
		"sourceFilter.label",
		"sourceFilter.all",
		"range.quickRanges",
		"range.lastFiveHours",
		"range.lastSevenDays",
		"range.lastThirtyDays",
		"range.currentMonth",
		"range.startTime",
		"range.endTime",
		"range.endExclusive",
		"range.invalidTimeRange",
		"card.successRate",
		"card.ttft",
		"card.latency",
		"card.totalCalls",
		"card.success",
		"card.failed",
		"card.failureRate",
		"card.cacheRate",
		"card.totalTokens",
		"card.input",
		"card.output",
		"card.cacheRead",
		"requestFilter.model",
		"requestFilter.source",
		"requestFilter.result",
		"requestFilter.allModels",
		"requestFilter.allSources",
		"requestFilter.allResults",
		"empty.calls",
		"requestColumns.button",
		"requestColumns.title",
		"requestColumns.showAll",
		"pagination.rowsPerPage",
		"pagination.totalRequests",
		"model.totalGroups",
		"pagination.rangeValue",
		"sort.ascending",
		"sort.descending",
		"model.untitled",
		"pricing.title",
		"pricing.lastSyncTime",
		"pricing.syncStats",
		"button.addPricing",
		"button.saveSyncSettings",
		"pricing.providerPriorityHelp",
		"pricing.ignoredSuffixesHelp",
		"pricing.mappingsHelp",
		"pricing.colInput",
		"pricing.colOutput",
		"pricing.colCacheRead",
		"pricing.colCacheWrite",
		"pricing.tagReference",
		"pricing.tagCustom",
		"pricing.tagUnpriced",
		"pricing.edit",
		"pricing.remove",
		"pricing.referenceLockHint",
		"pricing.confirmDelete",
		"pricing.editTitle",
		"pricing.addTitle",
		"pricing.modelId",
		"pricing.fieldInput",
		"pricing.fieldOutput",
		"pricing.fieldCacheRead",
		"pricing.fieldCacheWrite",
		"pricing.tieredSwitch",
		"pricing.save",
		"pricing.savedEntry",
		"pricing.deletedEntry",
		"pricing.duplicateModel",
		"pricing.invalidMapping",
		"pricing.tierColThreshold",
		"pricing.tierColInput",
		"pricing.tierColOutput",
		"pricing.tierColCacheRead",
		"pricing.tierColCacheWrite",
		"pricing.restoreCol",
		"pricing.restore",
		"pricing.restoredEntry",
		"pricing.restoreConfirm",
		"pricing.lastSaved",
		"pricing.lastSavedNone",
		"pricing.restoreReferenceHint",
		"pricing.lockSummaryTip",
		"infoTip.moreInfo",
		"infoTip.moreInfoAbout",
		"pricing.addTier",
		"error.missingModelId",
		"analysis.title",
		"analysis.subtitle",
		"analysis.series.aria",
		"analysis.series.hide",
		"analysis.series.show",
		"analysis.series.allHidden",
		"analysis.chart.aria",
		"analysis.selected",
		"analysis.modelDrill",
		"analysis.axis.calls",
		"analysis.axis.tokens",
		"analysis.axis.percent",
		"analysis.axis.seconds",
		"pricing.tab.list",
		"pricing.tab.sync",
		"pricing.confirmTitle",
		"pricing.confirmOk",
		"export.group.report",
		"export.group.backup",
		"export.desc.csv",
		"export.desc.png",
		"export.desc.backup",
		"export.desc.restore",
		"export.badge.replace",
		"result.success",
		"result.failed",
		"result.failedHttp",
	}
	for _, code := range []string{"en", "zh-CN", "zh-TW", "ru", "vi", "ko", "tr"} {
		data, err := localeFS.ReadFile("web/locales/" + code + ".json")
		if err != nil {
			t.Fatalf("locale %s: %v", code, err)
		}
		var m map[string]string
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("locale %s invalid JSON: %v", code, err)
		}
		for _, key := range requiredKeys {
			if _, ok := m[key]; !ok {
				t.Fatalf("locale %s missing required key %q", code, key)
			}
		}
	}

	// Seven-locale parity: every catalog must carry exactly the zh-CN key set,
	// in the same order, with non-blank values and identical {var} placeholder
	// sets; CSV headers contain 28 columns with the five USD columns; zh-TW keeps
	// the Taiwan-traditional vocabulary baseline (the banned simplified-
	// conversion terms are enumerated in twBanned below); and the dashboard
	// HTML wires the i18n hooks for the auth gate, key dialogs and the CLI
	// models key input.
	catalogs := map[string]map[string]string{}
	orders := map[string][]string{}
	for _, code := range []string{"en", "zh-CN", "zh-TW", "ru", "vi", "ko", "tr"} {
		data, err := localeFS.ReadFile("web/locales/" + code + ".json")
		if err != nil {
			t.Fatalf("locale %s: %v", code, err)
		}
		// Preserve the shipped order so the embedded blob renders keys in the
		// documented sequence across all seven languages.
		decoder := json.NewDecoder(strings.NewReader(string(data)))
		if _, err := decoder.Token(); err != nil {
			t.Fatalf("locale %s opening token: %v", code, err)
		}
		var order []string
		catalog := map[string]string{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				t.Fatalf("locale %s key token: %v", code, err)
			}
			key, ok := keyToken.(string)
			if !ok {
				t.Fatalf("locale %s non-string key token %v", code, keyToken)
			}
			var value string
			if err := decoder.Decode(&value); err != nil {
				t.Fatalf("locale %s value for %q: %v", code, key, err)
			}
			order = append(order, key)
			catalog[key] = value
		}
		if _, err := decoder.Token(); err != nil {
			t.Fatalf("locale %s trailing JSON: %v", code, err)
		}
		catalogs[code] = catalog
		orders[code] = order
	}
	baseOrder := orders["zh-CN"]
	basePlaceholders := func(value string) []string {
		var fields []string
		rest := value
		for {
			start := strings.Index(rest, "{")
			if start < 0 {
				break
			}
			end := strings.Index(rest[start:], "}")
			if end < 0 {
				break
			}
			fields = append(fields, rest[start+1:start+end])
			rest = rest[start+end+1:]
		}
		sort.Strings(fields)
		return fields
	}
	nonEnglishChar := map[string]*regexp.Regexp{
		"ru": regexp.MustCompile(`[А-Яа-яЁё]`),
		"vi": regexp.MustCompile(`[ăâđêôơưáàảãạắằẳẵặấầẩẫậéèẻẽẹếềểễệíìỉĩịóòỏõọốồổỗộớờởỡợúùủũụứừửữựýỳỷỹỵ]`),
		"ko": regexp.MustCompile(`[가-힣]`),
		"tr": regexp.MustCompile(`[çğıöşüÇĞİÖŞÜ]`),
	}
	twBanned := []string{"導出", "導入", "加載", "數據", "接口", "創建", "密鑰", "外掛", "撤銷", "保存", "刷新", "響應", "配置", "提供商", "鑑權"}
	for _, code := range []string{"en", "zh-CN", "zh-TW", "ru", "vi", "ko", "tr"} {
		catalog := catalogs[code]
		if len(orders[code]) != len(baseOrder) {
			t.Fatalf("locale %s has %d keys, zh-CN has %d", code, len(orders[code]), len(baseOrder))
		}
		for index, key := range baseOrder {
			if orders[code][index] != key {
				t.Fatalf("locale %s key order diverges from zh-CN at position %d (%q vs %q)", code, index, orders[code][index], key)
			}
			if strings.TrimSpace(catalog[key]) == "" {
				t.Fatalf("locale %s key %q is blank", code, key)
			}
			if !reflect.DeepEqual(basePlaceholders(catalog[key]), basePlaceholders(catalogs["zh-CN"][key])) {
				t.Fatalf("locale %s key %q placeholders differ from zh-CN", code, key)
			}
		}
		for _, headerKey := range []string{"export.csvHeaders", "export.modelCsvHeaders"} {
			columns := strings.Split(catalog[headerKey], ",")
			want := 28
			if headerKey == "export.modelCsvHeaders" {
				// The model details end with the anonymous API key code.
				want = 29
			}
			if len(columns) != want {
				t.Fatalf("locale %s %s has %d columns, want %d", code, headerKey, len(columns), want)
			}
			for _, usd := range []string{"Input USD", "Output USD", "Cache Read USD", "Cache Creation USD", "Total USD"} {
				found := false
				for _, column := range columns {
					if column == usd {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("locale %s %s misses the %q column", code, headerKey, usd)
				}
			}
		}
		if pattern, ok := nonEnglishChar[code]; ok {
			for _, headerKey := range []string{"export.csvHeaders", "export.modelCsvHeaders"} {
				if !pattern.MatchString(catalog[headerKey]) {
					t.Fatalf("locale %s %s regressed to plain English", code, headerKey)
				}
			}
		}
		if code == "zh-TW" {
			for key, value := range catalog {
				for _, banned := range twBanned {
					if strings.Contains(value, banned) {
						t.Fatalf("zh-TW key %q contains banned term %q", key, banned)
					}
				}
			}
		}
	}
	for _, required := range []string{
		`<section class="auth-card" data-i18n-aria="gate.authAria"`,
		`id="authKeyInput" type="password" autocomplete="off" data-i18n-placeholder="gate.placeholder" data-i18n-aria="gate.placeholder"`,
		`id="authKeyToggle" type="button" class="eye-button" data-i18n-aria="gate.showKey"`,
		`id="resetKeyInput" class="key-input" type="password" autocomplete="off" data-i18n-placeholder="gate.placeholder" data-i18n-aria="gate.placeholder"`,
		`id="backupKeyInput" class="key-input" type="password" autocomplete="off" data-i18n-placeholder="gate.placeholder" data-i18n-aria="gate.placeholder"`,
		`id="cliModelsKeyInput" class="key-input" type="password" autocomplete="off" data-i18n-placeholder="pricing.apiKeyPlaceholder" data-i18n-aria="pricing.apiKeyPlaceholder"`,
		`function renderStatusLine(){`,
		`.join(t('locale.listSeparator'))`,
		`if(!pluginID){text('error',t('error.missingPluginID'));return;}`,
	} {
		if !strings.Contains(dashboardHTML, required) {
			t.Fatalf("dashboardHTML missing seven-locale i18n hook %q", required)
		}
	}

	// Guard translateRawResult and its call sites so Simplified-Chinese
	// backend result literals stay mapped through the locale catalog.
	for _, required := range []string{
		"function translateRawResult(raw,failed,translate)",
		`/^失败`,
		"translateRawResult(item.result,item.failed)",
		"case 'result':return translateRawResult(item.result,item.failed);",
	} {
		if !strings.Contains(dashboardHTML, required) {
			t.Fatalf("dashboardHTML missing translateRawResult coverage %q", required)
		}
	}
	if !strings.Contains(dashboardHTML, "translateRawResult(record.result,record.failed,translate)") {
		t.Fatal("full dashboardHTML missing export translateRawResult coverage")
	}

	// Verify the locale runtime is wired: translateStatic must be called
	// during initialisation (after theme and chart resize setup).
	initSeq := "initializeThemeSync();initializeChartResize();translateStatic();"
	if !strings.Contains(dashboardHTML, initSeq) {
		t.Fatalf("dashboardHTML missing init sequence %q", initSeq)
	}
}

func TestDashboardLocalizesUntitledModelInAllLocales(t *testing.T) {
	for _, code := range []string{"en", "zh-CN", "zh-TW", "ru", "vi", "ko", "tr"} {
		data, err := localeFS.ReadFile("web/locales/" + code + ".json")
		if err != nil {
			t.Fatalf("read locale %s: %v", code, err)
		}
		var values map[string]string
		if err := json.Unmarshal(data, &values); err != nil || strings.TrimSpace(values["model.untitled"]) == "" {
			t.Fatalf("locale %s has invalid model.untitled: %v", code, err)
		}
	}
	if !dashboardHas(dashboardHTML, "function modelName(value,translate){return value===UNTITLED_MODEL||!(value&&String(value).trim())?(translate||t)('model.untitled'):String(value);}") {
		t.Fatal("dashboard does not localize backend-neutral unnamed models")
	}
}

func TestDashboardTemplateMarkersAreUniqueAndReplaced(t *testing.T) {
	// The full-mode markers are flattened into web/dashboard.html itself; they
	// must survive neither the template nor the generated page.
	markers := []string{
		"/*FULL_MODE_APIKEY_STYLES*/",
		"/*FULL_MODE_APIKEY_FILTER*/",
		"/*FULL_MODE_APIKEY_MARKUP*/",
		"/*FULL_MODE_APIKEY_DIALOG*/",
		"/*FULL_MODE_APIKEY_QUERY*/",
		"/*FULL_MODE_APIKEY_LOAD*/",
		"/*FULL_MODE_APIKEY_RENDER*/",
		"/*FULL_MODE_APIKEY_DIMENSION_COLUMN*/",
		"/*FULL_MODE_APIKEY_DIMENSION_SORT*/",
		"/*FULL_MODE_APIKEY_DIMENSION_CELL*/",
		"/*FULL_MODE_APIKEY_REQUEST_COLUMN*/",
		"/*FULL_MODE_APIKEY_REQUEST_SORT*/",
		"/*FULL_MODE_APIKEY_REQUEST_CELL*/",
		"/*FULL_MODE_APIKEY_LANGUAGE*/",
		"/*FULL_MODE_APIKEY_SCRIPT*/",
	}
	for _, marker := range markers {
		if strings.Contains(dashboardTemplate, marker) {
			t.Fatalf("template still carries flattened marker %s", marker)
		}
		if strings.Contains(dashboardHTML, marker) {
			t.Fatalf("generated dashboard retains marker %s", marker)
		}
	}
	if count := strings.Count(dashboardTemplate, "/*LOCALE_PLACEHOLDER*/"); count != 1 {
		t.Fatalf("locale placeholder appears %d times in template, want 1", count)
	}
	if strings.Contains(dashboardHTML, "/*LOCALE_PLACEHOLDER*/") {
		t.Fatal("generated dashboard retains the locale placeholder")
	}
	if count := strings.Count(dashboardTemplate, "__CARD_LOGO_DATA_URI__"); count != 3 {
		t.Fatalf("logo placeholder appears %d times in template, want 3", count)
	}
	if strings.Contains(dashboardHTML, "__CARD_LOGO_DATA_URI__") {
		t.Fatal("generated dashboard retains the logo placeholder")
	}
}
func TestDashboardScriptParsesWithNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available")
	}
	variants := map[string]string{"dashboard": dashboardHTML}
	for name, html := range variants {
		start := strings.Index(html, "<script>")
		scriptIndex := 0
		for start >= 0 {
			end := strings.Index(html[start:], "</script>")
			if end < 0 {
				t.Fatalf("%s: unterminated script block", name)
			}
			script := html[start+len("<script>") : start+end]
			resolved := strings.ReplaceAll(script, "/*LOCALE_PLACEHOLDER*/", "{}")
			for _, marker := range []string{"STYLES", "FILTER", "MARKUP", "DIALOG", "QUERY", "LOAD", "RENDER", "DIMENSION_COLUMN", "DIMENSION_SORT", "DIMENSION_CELL", "REQUEST_COLUMN", "REQUEST_SORT", "REQUEST_CELL", "LANGUAGE", "SCRIPT"} {
				resolved = strings.ReplaceAll(resolved, "/*FULL_MODE_APIKEY_"+marker+"*/", "")
			}
			command := exec.Command(node, "--check", "-")
			command.Stdin = strings.NewReader(resolved)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("%s script %d failed node --check: %v\n%s", name, scriptIndex, err, output)
			}
			scriptIndex++
			next := start + end + len("</script>")
			idx := strings.Index(html[next:], "<script>")
			if idx < 0 {
				break
			}
			start = next + idx
		}
	}
}

func TestDashboardAnalysisHasZoomScrollbar(t *testing.T) {
	html := dashboardHTML
	for _, required := range []string{
		`id="analysisScrollbar" class="chart-scrollbar" hidden`,
		`.chart-scrollbar{position:relative;height:10px;flex:none;touch-action:none}`,
		`.chart-scrollbar-thumb{position:absolute;top:1px;bottom:1px;border-radius:999px;background:var(--border-color);cursor:grab}`,
		`.chart-scrollbar-thumb:hover,.chart-scrollbar-thumb.is-dragging{background:var(--border-hover)}`,
		`scrollbar.hidden=!(all.length>1)`,
		`var thumbWidth=Math.max(scrollFraction*100,4);`,
		`scrollThumb.style.left=Math.min(all.length?analysisZoom.start/all.length*100:0,100-thumbWidth)+'%'`,
		`scrollThumb.style.width=thumbWidth+'%'`,
		`drag={x:event.clientX,start:analysisZoom.start,all:lastAnalysis};`,
		`function dragFrameTick(){dragFrame=0;if(!pendingDragRender)return;var now=performance.now();if(now-lastDragRenderAt<30){if(!dragFrame)dragFrame=requestAnimationFrame(dragFrameTick);return;}pendingDragRender=false;lastDragRenderAt=now;renderAnalysis(drag?drag.all:undefined);}`,
		`if(Math.abs(next-analysisZoom.start)<0.0001)return;analysisZoom.start=next;pendingDragRender=true;if(!dragFrame)dragFrame=requestAnimationFrame(dragFrameTick);`,
		`if(dragFrame){cancelAnimationFrame(dragFrame);dragFrame=0;}pendingDragRender=false;drag=null;thumb.classList.remove('is-dragging');renderAnalysis();`,
		`function initializeAnalysisScrollbar()`,
		`initializeAnalysisScrollbar();initializeAnalysisTooltipDelegation();`,
		`thumb.addEventListener('pointerdown',function(event){drag={x:event.clientX,start:analysisZoom.start,all:lastAnalysis};`,
		`scrollbar.addEventListener('pointerdown',function(event){if(event.target===thumb||lastAnalysis.length<2)return;`,
		`.chart-wrap{position:relative;display:grid;grid-template-rows:minmax(0,1fr) auto;`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard missing analysis zoom scrollbar contract %q", required)
		}
	}
}

func TestDashboardRollingCostsExecution(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js unavailable")
	}
	htmlPath := filepath.Join(t.TempDir(), "dashboard.html")
	if err := os.WriteFile(htmlPath, []byte(dashboardHTML), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, filepath.Join("..", "..", "test", "dashboard_cost_refresh.mjs"), htmlPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("rolling cost refresh: %v\n%s", err, out)
	}
}

func TestDashboardAccountingContractsAndNodeExecution(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available")
	}
	for _, required := range []string{
		`function initializeScopeFilter()`,
		`select.id='scopeFilter'`,
		`params.set('scope',selectedScope)`,
		`params.set('tz_name',tzName)`,
		`var extendedRateKeys=`,
		`function cloneTierScheduleMap(raw)`,
		`function groupCostOf(group)`,
		`function groupPriceSourcesText(group)`,
		`function groupPriceSourcesCsv(group)`,
		`point.bucket_start||point.hour`,
		`info.stamp+3600000`,
		`canvasText(ctx,compact(max*(4-axisTick)/4)`,
		`canvasText(ctx,point.label`,
	} {
		if !strings.Contains(dashboardHTML, required) {
			t.Fatalf("dashboard missing accounting contract %q", required)
		}
	}

	extract := func(startMarker, endMarker string) string {
		start := strings.Index(dashboardHTML, startMarker)
		if start < 0 {
			t.Fatalf("missing start marker %q", startMarker)
		}
		end := strings.Index(dashboardHTML[start:], endMarker)
		if end < 0 {
			t.Fatalf("missing end marker %q after %q", endMarker, startMarker)
		}
		return dashboardHTML[start : start+end]
	}

	ratesSlice := extract("function cleanRate(value){", "// The status line carries live statistics")
	cacheSlice := extract("function cacheCounter(point,key)", "function renderRequestHeaders()")
	bucketSlice := extract("function bucketInfo(value,granularity)", "function continuousBuckets(")
	editSlice := extract("function collectEditEntry(name){", "// handlePriceConflict")

	script := `
var formatterLocale='en-US',displayCurrency='USD',exchangeRate=null,prices=Object.create(null),currentCosts=null,hiddenModels=new Set(),selectedModel='';
var requestSortKey='time',requestSortDirection='desc',priceEditCurrent='gpt-5',priceEditBaseline=null,priceEditAdvancedJSON='';
function modelName(v){return v&&String(v).trim()?String(v):'untitled';}
function t(k,vals){
  if(k==='locale.listSeparator')return ', ';
  if(k==='pricing.reportedCostNote')return 'Upstream reported '+vals.value;
  if(k==='pricing.reasoningCostNote')return 'Reasoning '+vals.value;
  if(k==='pricing.cache1hCostNote')return '1h Cache '+vals.value;
  if(k==='pricing.speedTierNote')return 'Speed '+vals.value;
  if(k==='pricing.partialCoverage')return 'Partial ('+vals.missing+')';
  if(k==='pricing.groupCostBreakdown')return 'In '+vals.input+' Out '+vals.output+' Read '+vals.cacheRead+' Write '+vals.cacheCreation;
  if(k==='pricing.costBreakdown')return vals.mode+':'+vals.tier;
  if(k==='pricing.noCost')return 'no cost';
  if(k==='pricing.unpriced')return 'unpriced';
  if(k==='weekLabel')return 'wk';
  return k;
}
function fmt(n){return String(n);}
function money(v){return '$'+Number(v||0).toFixed(4);}
function pad2(v){return String(v).padStart(2,'0');}
function md(d){return (d.getMonth()+1)+'/'+d.getDate();}
function hm(d){return pad2(d.getHours())+':'+pad2(d.getMinutes());}
function dateKey(d){return d.getFullYear()+'-'+pad2(d.getMonth()+1)+'-'+pad2(d.getDate());}
var document={getElementById:function(id){
  var map={priceEditInput:{value:'2.5'},priceEditOutput:{value:'10'},priceEditCacheRead:{value:'0.25'},priceEditCacheWrite:{value:'3.125'},priceEditTiersEnabled:{checked:true},priceEditAdvanced:{get value(){return priceEditAdvancedJSON;}}};
  return map[id]||{value:'',checked:false};
},querySelectorAll:function(){return [{querySelector:function(cls){
  var m={'.tier-threshold':{value:'200000'},'.tier-input':{value:'5'},'.tier-output':{value:'20'},'.tier-cache-read':{value:'0.5'},'.tier-cache-creation':{value:'6.25'}};
  return m[cls];
}}];}};
` + ratesSlice + cacheSlice + bucketSlice + editSlice + `
function assert(cond,msg){if(!cond)throw new Error(msg);}

// 1. Extended pricing preservation across applyPrices -> priceFor -> collectEditEntry.
applyPrices({
  'gpt-5': {
    input: 1.25, output: 10, cache_read: 0.125, cache_creation: 1.5,
    cache_creation_1h: 2.0, input_audio: 15, output_audio: 40, reasoning: 12,
    service_tiers: { priority: { input: 2.5, output: 20, cache_read: 0.25, cache_creation: 3, cache_creation_1h: 4 } },
    speed_tiers: { fast: { input: 3.75, output: 30, cache_read: 0.375, cache_creation: 4.5, reasoning: 36 } },
    context_tiers: [{ threshold: 200000, input: 4, output: 18, cache_read: 0.4, cache_creation: 5, reasoning: 22 }],
    source: 'models.dev'
  }
});
// The dialog fills the advanced editor with the schedules and the extended rates of the price being edited.
priceEditAdvancedJSON=JSON.stringify(copyExtendedRates({service_tiers:cloneTierScheduleMap(priceFor('gpt-5').service_tiers),speed_tiers:cloneTierScheduleMap(priceFor('gpt-5').speed_tiers)},priceFor('gpt-5')));
var saved = collectEditEntry('gpt-5');
assert(saved.input === 2.5, 'edited input rate updated');
assert(saved.cache_creation_1h === 2.0, 'top-level cache_creation_1h preserved');
assert(saved.input_audio === 15 && saved.output_audio === 40 && saved.reasoning === 12, 'audio & reasoning rates preserved');
assert(saved.speed_tiers.fast && saved.speed_tiers.fast.reasoning === 36, 'speed_tiers preserved cleanly');
assert(saved.service_tiers.priority && saved.service_tiers.priority.cache_creation_1h === 4, 'service_tiers preserved cleanly');
assert(saved.context_tiers[0].reasoning === 22, 'context tier extended rate preserved');
// A blank advanced JSON is {}: it clears the extended rates and the schedules this editor owns and leaves every other rate of the form alone.
priceEditAdvancedJSON='';
var cleared = collectEditEntry('gpt-5');
assert(cleared.input === 2.5 && cleared.cache_creation_1h === undefined && cleared.input_audio === undefined, 'blank advanced JSON clears the extended rates of its editor');
assert(cleared.service_tiers.fast === undefined && Object.keys(cleared.speed_tiers).length === 0, 'blank advanced JSON clears the schedules of its editor');
assert(cleared.context_tiers.length === 1 && cleared.context_tiers[0].reasoning === 22, 'blank advanced JSON leaves the context tiers of the form alone');
// A missing editor (no dialog open) leaves the entry as collected.
priceEditAdvancedJSON=undefined;
var mapless=document.getElementById;document.getElementById=function(id){return id==='priceEditAdvanced'?null:mapless(id);};
var untouched = collectEditEntry('gpt-5');
assert(untouched.cache_creation_1h === 2.0 && untouched.input_audio === 15, 'a missing advanced editor keeps the entry');
document.getElementById=mapless;
assert(cloneTierScheduleMap(JSON.parse('{"__proto__":{"input":99},"fast":{"input":3}}')).__proto__ === Object.prototype, '__proto__ stripped in cloneTierScheduleMap');

// 2. Per-group backend cost & partial coverage & tier formatting.
currentCosts = { models: [{ model: 'gpt-5', requests: 2, priced_requests: 2, unpriced_requests: 0, input_usd: 9, output_usd: 0, cache_read_usd: 0, cache_creation_usd: 0, total_usd: 9 }] };
var g1 = { model: 'gpt-5', estimated_cost: { priced_requests: 1, unpriced_requests: 0, input_usd: 1, output_usd: 2, cache_read_usd: 0, cache_creation_usd: 0, total_usd: 3, reasoning_usd: 0.5, reported_cost_usd: 4.2, coverage: 'complete' }, price_sources: ['models.dev (priority)'] };
assert(groupCostOf(g1).total_usd === 3, 'uses the backend cost for this group');
assert(groupCostOf({model:'gpt-5'}) === null, 'missing group cost must not reuse the model total');
assert(groupCostOf(null) === null, 'missing group has no estimated cost');
assert(groupCostOf({model:'gpt-5',estimated_cost:{requests:1,priced_requests:0,unpriced_requests:1,total_usd:0}}).priced_requests === 0, 'unpriced group must not reuse a priced model total');
assert(costIsPartial({priced_requests:0,unpriced_requests:2,coverage:'unpriced'}), 'a wholly unpriced summary is not a complete estimate');
assert(groupPriceSourcesText(g1) === 'models.dev (priority)', 'uses group.price_sources');
assert(groupCostBreakdownTitle(g1.estimated_cost).includes('Upstream reported $4.2000'), 'surfaces reported_cost_usd note without mutating total');
assert(formatTierDisplay({ effective_service_tier: 'priority', speed: 'fast' }) === 'priority (fast)', 'formats tier with speed cleanly');
assert(formatTierDisplay({ billing_service_tier: 'priority', effective_service_tier: 'standard', service_tier: 'auto' }) === 'priority', 'response billing tier precedes requested tier');

// 3. Canonical cache accounting on custom/unknown provider + unclassified rejection.
var customClassified = { provider: 'unknown', executor_type: 'custom-gateway', input_tokens: 100, cache_read_tokens: 40, cache_creation_tokens: 0, cached_tokens: 40, accounting: { status: 'classified', cache_included_in_input: true } };
assert(cacheHitRateForPoint(customClassified) === 40, 'classified unknown provider calculates exact cache rate');
var customUnclassified = { provider: 'unknown', executor_type: 'custom-gateway', input_tokens: 100, cache_read_tokens: 40, cache_creation_tokens: 0, cached_tokens: 40, accounting: { status: 'unclassified' } };
assert(cacheHitRateForPoint(customUnclassified) === null, 'unclassified request refuses to guess cache rate');

// 4. DST fall-back hour keys & +1h step never collide.
var b1 = bucketInfo('2026-11-01T05:00:00Z', 'hour');
var b2 = nextBucketInfo(b1, 'hour');
assert(b1.stamp !== b2.stamp && b2.stamp - b1.stamp === 3600000, 'hour nextBucketInfo steps 3600s physically');
assert(b1.key !== b2.key, 'hour bucket keys remain distinct across DST fall-back');
`
	cmd := exec.Command(node, "-")
	cmd.Env = append(os.Environ(), "TZ=America/New_York")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("accounting node execution check failed: %v\n%s", err, out)
	}
}

// dashboardHas reports whether the dashboard script contains snippet. Whitespace
// in the script is ignored, so a statement counts whether it is written on one
// line or several; every other character has to match.
func dashboardHas(script, snippet string) bool {
	var pattern strings.Builder
	for index, char := range snippet {
		if index > 0 {
			pattern.WriteString(`\s*`)
		}
		pattern.WriteString(regexp.QuoteMeta(string(char)))
	}
	return regexp.MustCompile(pattern.String()).MatchString(script)
}
