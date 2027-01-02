package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

var pluginIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// StoreEpochHeader carries the database instance identifier. Every management
// response that serves database state names the instance the data came from
// (the exchange rate is the exception: it is not database state), and every
// write must echo the instance its caller read (see store.StoreEpoch): a page
// opened before a restore, reset, or reopen is answered with 409
// store_epoch_mismatch instead of writing into the database that replaced the
// one it displays.
const StoreEpochHeader = "X-Store-Epoch"

// errStoreEpochMismatch mirrors the store's rejection for requests that can
// be turned away before reaching it.
var errStoreEpochMismatch = errs.WithCode(http.StatusConflict, "store_epoch_mismatch", "the database was reopened, restored, or reset after this page was loaded; reload the page and retry")

// storeEpochFromRequest returns the instance a write claims to be based on.
// A write without an epoch is rejected exactly like one with a stale epoch.
func storeEpochFromRequest(request pluginapi.ManagementRequest) (string, error) {
	epoch := strings.TrimSpace(request.Headers.Get(StoreEpochHeader))
	if epoch == "" {
		return "", errs.WithCode(http.StatusConflict, "store_epoch_mismatch", "the X-Store-Epoch header is required for writes; reload the page so it reflects the current database")
	}
	return epoch, nil
}

// errorResponse renders err as a JSON error body together with its stable
// code (see errs.WithCode) whenever it has one.
func errorResponse(err error) pluginapi.ManagementResponse {
	body := map[string]any{"error": err.Error()}
	if code := errs.Code(err); code != "" {
		body["code"] = code
	}
	return jsonResponse(errs.HTTPStatus(err), body)
}

// stampStoreEpoch records on a read response which database instance produced
// its data. The caller holds r.mu for the whole read, so the epoch cannot
// change between the data and the stamp: restore, reset, and reconfiguration
// take r.mu exclusively.
func (r *pluginRuntime) stampStoreEpoch(response pluginapi.ManagementResponse) pluginapi.ManagementResponse {
	if r.store != nil {
		response.Headers.Set(StoreEpochHeader, r.store.StoreEpoch())
	}
	return response
}

type managementRegistrationResponse struct {
	Routes    []pluginapi.ManagementRoute `json:"routes,omitempty"`
	Resources []pluginapi.ResourceRoute   `json:"resources,omitempty"`
}

type registeredRoutes struct {
	pluginID         string
	statsPath        string
	statsInitialPath string
	statsTrendPath   string
	statsGroupsPath  string
	statsHealthPath  string
	exportPath       string
	requestsPath     string
	costsPath        string
	exchangeRatePath string
	pricesPath       string
	priceSyncPath    string
	preferencesPath  string
	apiKeyInfoPath   string
	apiKeyLabelsPath string
	dashboardPath    string
	resetPath        string
	backupPath       string
	restorePath      string
}

func (r *pluginRuntime) registerManagement(raw []byte) (managementRegistrationResponse, error) {
	var request pluginapi.ManagementRegistrationRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		return managementRegistrationResponse{}, errs.WithStatus(400, "decode management registration: %v", err)
	}
	pluginID, err := pluginIDFromResourceBase(request.ResourceBasePath)
	if err != nil {
		return managementRegistrationResponse{}, err
	}

	// All dynamic endpoints live under the management route family where the
	// host enforces the management key. Resource routes serve static UI only.
	managementBase := "/v0/management/plugins/" + pluginID
	routes := registeredRoutes{
		pluginID:         pluginID,
		statsPath:        managementBase + "/stats",
		statsInitialPath: managementBase + "/stats/initial",
		statsTrendPath:   managementBase + "/stats/trends",
		statsGroupsPath:  managementBase + "/stats/groups",
		statsHealthPath:  managementBase + "/stats/health",
		exportPath:       managementBase + "/export",
		requestsPath:     managementBase + "/requests",
		costsPath:        managementBase + "/costs",
		exchangeRatePath: managementBase + "/exchange-rate",
		pricesPath:       managementBase + "/prices",
		priceSyncPath:    managementBase + "/prices/sync",
		preferencesPath:  managementBase + "/preferences",
		apiKeyInfoPath:   managementBase + "/api-key-info",
		apiKeyLabelsPath: managementBase + "/api-key-labels",
		dashboardPath:    "/v0/resource/plugins/" + pluginID + "/dashboard",
		resetPath:        managementBase + "/reset",
		backupPath:       managementBase + "/backup",
		restorePath:      managementBase + "/restore",
	}
	r.mu.Lock()
	r.routes = routes
	r.mu.Unlock()

	return managementRegistrationResponse{
		Routes: []pluginapi.ManagementRoute{
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/stats",
				Description: "Read aggregated token usage statistics.",
			},
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/stats/initial",
				Description: "Read compact first-screen token usage statistics.",
			},
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/stats/trends",
				Description: "Read downsampled per-model token trends.",
			},
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/stats/groups",
				Description: "Read detailed dimension statistics.",
			},
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/stats/health",
				Description: "Read fixed rolling success-rate health windows and real-time throughput metrics for the dashboard.",
			},
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/requests",
				Description: "Read paginated per-request token usage details.",
			},
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/export",
				Description: "Read one consistent request and group snapshot for CSV export.",
			},
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/costs",
				Description: "Read exact per-request-derived estimated cost statistics.",
			},
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/exchange-rate",
				Description: "Read the cached latest USD to CNY exchange rate for dashboard display.",
			},
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/prices",
				Description: "Read persisted model token prices for the plugin dashboard.",
			},
			{
				Method:      http.MethodPut,
				Path:        "/plugins/" + pluginID + "/prices",
				Description: "Persist per-model input, output, cache, and context-tier token prices.",
			},
			{
				Method:      http.MethodPost,
				Path:        "/plugins/" + pluginID + "/prices/sync",
				Description: "Synchronize CLIProxyAPI model prices from models.dev.",
			},
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/preferences",
				Description: "Read dashboard table preferences.",
			},
			{
				Method:      http.MethodPost,
				Path:        "/plugins/" + pluginID + "/preferences",
				Description: "Persist dashboard table and time-range preferences.",
			},
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/api-key-info",
				Description: "Read API key tracking state and labels for the dashboard filter.",
			},
			{
				Method:      http.MethodPut,
				Path:        "/plugins/" + pluginID + "/api-key-labels",
				Description: "Persist an API key label. Send JSON {ref, label} in the body.",
			},
			{
				Method:      http.MethodPost,
				Path:        "/plugins/" + pluginID + "/reset",
				Description: "Reset all persisted token usage statistics.",
			},
			{
				Method:      http.MethodGet,
				Path:        "/plugins/" + pluginID + "/backup",
				Description: "Download a full bbolt database backup of persisted token usage data.",
			},
			{
				Method:      http.MethodPost,
				Path:        "/plugins/" + pluginID + "/restore",
				Description: "Restore the persisted token usage database from a previous backup.",
			},
		},
		Resources: []pluginapi.ResourceRoute{
			{
				Path:        "/dashboard",
				Menu:        "Tokens Statistic",
				Description: "统计各模型的 Token 消耗、费用、成功率与响应延迟。",
			},
		},
	}, nil
}

func (r *pluginRuntime) handleManagement(raw []byte) (pluginapi.ManagementResponse, error) {
	var request pluginapi.ManagementRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		return pluginapi.ManagementResponse{}, errs.WithStatus(400, "decode management request: %v", err)
	}

	r.mu.RLock()
	routes := r.routes
	config := r.config
	r.mu.RUnlock()
	response, err := r.dispatchManagement(request, routes)
	if err != nil {
		return pluginapi.ManagementResponse{}, err
	}
	return maybeCompressResponse(request, response, config), nil
}

func (r *pluginRuntime) dispatchManagement(request pluginapi.ManagementRequest, routes registeredRoutes) (pluginapi.ManagementResponse, error) {
	if routes.pluginID == "" {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "management routes are not registered"}), nil
	}

	switch request.Path {
	case routes.dashboardPath:
		if request.Method != "" && !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodGet), nil
		}
		return dashboardResponse(), nil
	case routes.statsPath:
		if !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodGet), nil
		}
		return r.statsResponse(request)
	case routes.statsInitialPath:
		if !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodGet), nil
		}
		return r.initialStatsResponse(request)
	case routes.statsTrendPath:
		if !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodGet), nil
		}
		return r.statsTrendResponse(request)
	case routes.statsGroupsPath:
		if !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodGet), nil
		}
		return r.groupsStatsResponse(request)
	case routes.statsHealthPath:
		if !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodGet), nil
		}
		return r.healthStatsResponse(request)
	case routes.requestsPath:
		if !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodGet), nil
		}
		return r.requestsResponse(request)
	case routes.exportPath:
		if !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodGet), nil
		}
		return r.exportResponse(request)
	case routes.costsPath:
		if !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodGet), nil
		}
		return r.costsResponse(request)
	case routes.exchangeRatePath:
		if !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodGet), nil
		}
		return r.exchangeRateResponse()
	case routes.pricesPath:
		if strings.EqualFold(request.Method, http.MethodGet) {
			return r.pricesResponse()
		}
		if strings.EqualFold(request.Method, http.MethodPut) {
			return r.savePricesResponse(request)
		}
		return methodNotAllowed(http.MethodGet + ", " + http.MethodPut), nil
	case routes.priceSyncPath:
		if !strings.EqualFold(request.Method, http.MethodPost) {
			return methodNotAllowed(http.MethodPost), nil
		}
		return r.syncPricesResponse(request)
	case routes.preferencesPath:
		if strings.EqualFold(request.Method, http.MethodGet) {
			return r.preferencesResponse(request)
		}
		if strings.EqualFold(request.Method, http.MethodPost) {
			return r.saveDashboardPreferencesResponse(request)
		}
		return methodNotAllowed(http.MethodGet + ", " + http.MethodPost), nil
	case routes.apiKeyInfoPath:
		if !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodGet), nil
		}
		return r.apiKeyInfoResponse()
	case routes.apiKeyLabelsPath:
		if !strings.EqualFold(request.Method, http.MethodPut) && !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodPut + ", " + http.MethodGet), nil
		}
		return r.setAPIKeyLabelResponse(request)
	case routes.resetPath:
		if !strings.EqualFold(request.Method, http.MethodPost) {
			return methodNotAllowed(http.MethodPost), nil
		}
		return r.resetResponse(request)
	case routes.backupPath:
		if !strings.EqualFold(request.Method, http.MethodGet) {
			return methodNotAllowed(http.MethodGet), nil
		}
		return r.backupResponse()
	case routes.restorePath:
		if !strings.EqualFold(request.Method, http.MethodPost) {
			return methodNotAllowed(http.MethodPost), nil
		}
		return r.restoreResponse(request)
	default:
		return jsonResponse(http.StatusNotFound, map[string]any{"error": "route not found"}), nil
	}
}

func queryOptionsFromRequest(request pluginapi.ManagementRequest) (store.QueryOptions, error) {
	scope, err := store.ParseScope(request.Query.Get("scope"))
	if err != nil {
		return store.QueryOptions{}, err
	}
	tzMinutes := 0
	if raw := request.Query.Get("tz"); raw != "" {
		value, convErr := strconv.Atoi(raw)
		if convErr != nil || value < -840 || value > 840 {
			return store.QueryOptions{}, errs.WithStatus(http.StatusBadRequest, "tz must be an integer between -840 and 840 minutes")
		}
		tzMinutes = value
	}
	tzName := request.Query.Get("tz_name")
	loc, _, err := store.ParseTimeLocation(tzName, tzMinutes)
	if err != nil {
		return store.QueryOptions{}, err
	}
	return store.QueryOptions{
		Scope:     scope,
		TZName:    strings.TrimSpace(tzName),
		TZMinutes: tzMinutes,
		Location:  loc,
	}, nil
}

func (r *pluginRuntime) statsResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.store == nil {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "storage is not initialized"}), nil
	}
	opts, err := queryOptionsFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	apiKeyIdentities, err := apiKeyIdentitiesFromRequest(request, r.store)
	if err != nil {
		return errorResponse(err), nil
	}
	queryRange, err := store.RangeFromQuery(request.Query.Get("range"), request.Query.Get("start"), request.Query.Get("end"), time.Now().UTC())
	if err != nil {
		return errorResponse(err), nil
	}
	filter, err := scopeModelFilter(request, store.NewFilterFromIdentities(request.Query.Get("source"), apiKeyIdentities))
	if err != nil {
		return errorResponse(err), nil
	}
	stats, err := r.store.QueryStatsWithOptions(queryRange, filter, opts)
	if err != nil {
		return errorResponse(err), nil
	}
	_, generations := r.store.APIKeyCryptoState()
	return r.stampStoreEpoch(r.sensitiveJSONResponse(http.StatusOK, &stats, r.crypto, generations)), nil
}

func (r *pluginRuntime) statsFilter(request pluginapi.ManagementRequest) (store.Range, store.Filter, error) {
	queryRange, err := store.RangeFromQuery(request.Query.Get("range"), request.Query.Get("start"), request.Query.Get("end"), time.Now().UTC())
	if err != nil {
		return store.Range{}, store.Filter{}, err
	}
	if r.store == nil {
		return store.Range{}, store.Filter{}, errs.WithStatus(http.StatusServiceUnavailable, "storage is not initialized")
	}
	apiKeyIdentities, err := apiKeyIdentitiesFromRequest(request, r.store)
	if err != nil {
		return store.Range{}, store.Filter{}, err
	}
	filter, err := scopeModelFilter(request, store.NewFilterFromIdentities(request.Query.Get("source"), apiKeyIdentities))
	if err != nil {
		return store.Range{}, store.Filter{}, err
	}
	return queryRange, filter, nil
}

// scopeModelFilter applies the dashboard-wide model filter (scope_model with
// its optional kind) on top of the per-surface filters; the requests, groups,
// and export endpoints keep their own local `model` parameter for
// table-level narrowing.
func scopeModelFilter(request pluginapi.ManagementRequest, filter store.Filter) (store.Filter, error) {
	model, kind, err := modelFilterFromQuery(request.Query, "scope_model", true)
	if err != nil {
		return store.Filter{}, err
	}
	filter.Model, filter.ModelKind = store.CompactModelName(model), kind
	return filter, nil
}

// modelFilterFromQuery reads a model filter value together with its optional
// kind, named like the value's parameter with a "_kind" suffix: "named" for
// the model that carries the value as its name, "untitled" for requests
// without a model name. Without a kind the value keeps its older meaning. A
// kind that does not fit the value is a parameter error, not another filter.
// normalize says whether the value is normalized like scope_model, model, and
// exclude_model are; request_model and the request table's model are
// compared as sent, as before.
func modelFilterFromQuery(query url.Values, nameParameter string, normalize bool) (string, store.ModelKind, error) {
	kindParameter := nameParameter + "_kind"
	if len(query[kindParameter]) > 1 {
		return "", "", errs.WithStatus(http.StatusBadRequest, "%s must not be repeated", kindParameter)
	}
	kind, err := store.ParseModelKind(query.Get(kindParameter))
	if err != nil {
		return "", "", errs.WithStatus(http.StatusBadRequest, "%s must be named or untitled", kindParameter)
	}
	name := query.Get(nameParameter)
	if normalize {
		name = store.NormalizeDimension(name)
	}
	switch kind {
	case store.ModelKindNamed:
		if strings.TrimSpace(name) == "" {
			return "", "", errs.WithStatus(http.StatusBadRequest, "%s is required when %s is named", nameParameter, kindParameter)
		}
	case store.ModelKindUntitled:
		if name != "" {
			return "", "", errs.WithStatus(http.StatusBadRequest, "%s cannot be combined with %s untitled", nameParameter, kindParameter)
		}
	}
	return name, kind, nil
}

// modelExclusionsFromQuery reads which models are left out of the model rows:
// the exclude_model names under their optional kind, and exclude_untitled=1
// for requests without a model name.
func modelExclusionsFromQuery(query url.Values) ([]string, store.ModelKind, bool, error) {
	if len(query["exclude_model_kind"]) > 1 {
		return nil, "", false, errs.WithStatus(http.StatusBadRequest, "exclude_model_kind must not be repeated")
	}
	kind, err := store.ParseModelKind(query.Get("exclude_model_kind"))
	if err != nil {
		return nil, "", false, errs.WithStatus(http.StatusBadRequest, "exclude_model_kind must be named or untitled")
	}
	if raw := query.Get("exclude_untitled"); raw != "" && raw != "1" {
		return nil, "", false, errs.WithStatus(http.StatusBadRequest, "exclude_untitled must be 1")
	}
	var excluded []string
	for _, model := range query["exclude_model"] {
		if model = store.NormalizeDimension(model); model != "" {
			excluded = append(excluded, model)
		}
	}
	return excluded, kind, query.Get("exclude_untitled") == "1", nil
}

func (r *pluginRuntime) initialStatsResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	opts, err := queryOptionsFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	queryRange, filter, err := r.statsFilter(request)
	if err != nil {
		return errorResponse(err), nil
	}
	granularity, err := store.ParseGranularity(request.Query.Get("granularity"))
	if err != nil {
		return errorResponse(err), nil
	}
	stats, err := r.store.QueryInitialStatsWithOptions(queryRange, filter, granularity, opts)
	if err != nil {
		return errorResponse(err), nil
	}
	_, generations := r.store.APIKeyCryptoState()
	return r.stampStoreEpoch(r.sensitiveJSONResponse(http.StatusOK, &stats, r.crypto, generations)), nil
}

func (r *pluginRuntime) statsTrendResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	opts, err := queryOptionsFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	queryRange, filter, err := r.statsFilter(request)
	if err != nil {
		return errorResponse(err), nil
	}
	granularity, err := store.ParseGranularity(request.Query.Get("granularity"))
	if err != nil {
		return errorResponse(err), nil
	}
	stats, err := r.store.QueryStatsTrendWithOptions(queryRange, filter, granularity, opts)
	if err != nil {
		return errorResponse(err), nil
	}
	return r.stampStoreEpoch(jsonResponse(http.StatusOK, stats)), nil
}

// healthStatsResponse serves the dashboard health and real-time throughput
// panels. Unlike every other stats surface it takes no time-range parameters:
// both panels are defined by fixed rolling windows anchored at the current
// moment. Object dimensions (source, scope_model, API key refs), scope, and
// tz_name / tz timezone alignment apply.
func (r *pluginRuntime) healthStatsResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.store == nil {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "storage is not initialized"}), nil
	}
	opts, err := queryOptionsFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	apiKeyIdentities, err := apiKeyIdentitiesFromRequest(request, r.store)
	if err != nil {
		return errorResponse(err), nil
	}
	filter, err := scopeModelFilter(request, store.NewFilterFromIdentities(request.Query.Get("source"), apiKeyIdentities))
	if err != nil {
		return errorResponse(err), nil
	}
	health, err := r.store.QueryHealthWithOptions(filter, opts)
	if err != nil {
		return errorResponse(err), nil
	}
	health.WarnPercent = r.config.HealthWarn
	health.CritPercent = r.config.HealthCrit
	return r.stampStoreEpoch(jsonResponse(http.StatusOK, health)), nil
}

func (r *pluginRuntime) groupsStatsResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	opts, err := queryOptionsFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	queryRange, filter, err := r.statsFilter(request)
	if err != nil {
		return errorResponse(err), nil
	}
	localModel, localKind, err := modelFilterFromQuery(request.Query, "model", true)
	if err != nil {
		return errorResponse(err), nil
	}
	// The dashboard-wide filter and the table's own one both apply, here as in
	// the request table and the export: the query runs on what they share, and
	// selects nothing when they share nothing.
	disjointModelFilter := false
	if localModel != "" || localKind != "" {
		kind, name, overlap := store.IntersectModelFilter(filter.ModelKind, filter.Model, localKind, localModel)
		disjointModelFilter = !overlap
		filter.ModelKind, filter.Model = kind, name
	}
	spec, err := store.ParseGroupSpec(request.Query["group_by"])
	if err != nil {
		return errorResponse(err), nil
	}
	excludedModels, excludedKind, excludeUntitled, err := modelExclusionsFromQuery(request.Query)
	if err != nil {
		return errorResponse(err), nil
	}
	var stats store.GroupStatsPage
	if disjointModelFilter {
		stats, err = r.store.QueryEmptyGroupsWithOptions(queryRange, opts)
	} else {
		stats, err = r.store.QueryGroupsWithCosts(queryRange, filter, spec, opts)
	}
	if err != nil {
		return errorResponse(err), nil
	}
	if len(excludedModels) > 0 || excludeUntitled {
		items := stats.Items[:0]
		for _, item := range stats.Items {
			if !store.ModelIsExcluded(item.Model, excludedModels, excludedKind, excludeUntitled) {
				items = append(items, item)
			}
		}
		stats.Items = items
		stats.Total = len(items)
	}
	sortKey := request.Query.Get("sort")
	if err := sortGroupStats(stats.Items, sortKey, request.Query.Get("direction")); err != nil {
		return errorResponse(err), nil
	}
	offset, err := parseNonNegativeQueryInt(request.Query.Get("offset"), 0, "offset")
	if err != nil {
		return errorResponse(err), nil
	}
	limit, err := parseNonNegativeQueryInt(request.Query.Get("limit"), store.DefaultRequestPageSize, "limit")
	if err != nil || limit < 1 || limit > store.MaxDashboardPageSize {
		return jsonResponse(http.StatusBadRequest, map[string]any{"error": "limit must be an integer between 1 and 500"}), nil
	}
	if offset > stats.Total {
		offset = stats.Total
	}
	end := offset + limit
	if end > stats.Total {
		end = stats.Total
	}
	stats.Items = stats.Items[offset:end]
	_, generations := r.store.APIKeyCryptoState()
	return r.stampStoreEpoch(r.sensitiveJSONResponse(http.StatusOK, &stats, r.crypto, generations)), nil
}

func sortGroupStats(items []store.GroupStats, sortKey, direction string) error {
	if sortKey == "" {
		sortKey = "total_tokens"
	}
	if direction == "" {
		direction = "desc"
	}
	if direction != "asc" && direction != "desc" {
		return errs.WithStatus(http.StatusBadRequest, "direction must be asc or desc")
	}
	numeric := map[string]bool{"requests": true, "failed_requests": true, "input_tokens": true, "output_tokens": true, "reasoning_tokens": true, "cache_read_tokens": true, "cache_creation_tokens": true, "total_tokens": true, "average_latency_ns": true, "average_ttft_ns": true, "estimated_cost": true}
	text := map[string]bool{"model": true, "provider": true, "api_key": true, "alias": true, "response_model": true, "source": true, "executor_type": true, "auth_type": true, "service_tier": true, "reasoning_effort": true, "price_source": true}
	if !numeric[sortKey] && !text[sortKey] {
		return errs.WithStatus(http.StatusBadRequest, "unsupported group sort %q", sortKey)
	}
	value := func(item store.GroupStats) string {
		switch sortKey {
		case "model":
			return store.CompactModelName(item.Model)
		case "provider":
			return item.Provider
		case "api_key":
			return item.APIKeyHash
		case "alias":
			return item.Alias
		case "response_model":
			return item.ResponseModel
		case "source":
			return item.Source
		case "executor_type":
			return item.ExecutorType
		case "auth_type":
			return item.AuthType
		case "service_tier":
			return item.ServiceTier
		case "reasoning_effort":
			return item.ReasoningEffort
		case "price_source":
			return strings.Join(item.PriceSources, ",")
		default:
			return ""
		}
	}
	number := func(item store.GroupStats) uint64 {
		switch sortKey {
		case "requests":
			return item.Requests
		case "failed_requests":
			return item.FailedRequests
		case "input_tokens":
			return item.InputTokens
		case "output_tokens":
			return item.OutputTokens
		case "reasoning_tokens":
			return item.ReasoningTokens
		case "cache_read_tokens":
			return item.CacheReadTokens
		case "cache_creation_tokens":
			return item.CacheCreationTokens
		case "total_tokens":
			return item.TotalTokens
		case "average_latency_ns":
			return item.AverageLatencyNS
		case "average_ttft_ns":
			return item.AverageTTFTNS
		default:
			return 0
		}
	}
	costForItem := func(item store.GroupStats) (bool, float64) {
		if item.EstimatedCost != nil {
			return item.EstimatedCost.PricedRequests > 0, item.EstimatedCost.TotalUSD
		}
		return false, 0
	}
	sort.SliceStable(items, func(i, j int) bool {
		var less bool
		if sortKey == "estimated_cost" {
			lHas, lUSD := costForItem(items[i])
			rHas, rUSD := costForItem(items[j])
			if lHas != rHas {
				return lHas
			}
			if !lHas {
				return store.CompareDimensions(items[i].Dimensions, items[j].Dimensions) < 0
			}
			less = lUSD < rUSD
			if lUSD == rUSD {
				return store.CompareDimensions(items[i].Dimensions, items[j].Dimensions) < 0
			}
		} else {
			if numeric[sortKey] {
				less = number(items[i]) < number(items[j])
			} else {
				less = value(items[i]) < value(items[j])
			}
			if numeric[sortKey] && number(items[i]) == number(items[j]) || !numeric[sortKey] && value(items[i]) == value(items[j]) {
				return store.CompareDimensions(items[i].Dimensions, items[j].Dimensions) < 0
			}
		}
		if direction == "desc" {
			return !less
		}
		return less
	})
	return nil
}

func (r *pluginRuntime) requestsResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	opts, err := queryOptionsFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	queryRange, err := store.RangeFromQuery(request.Query.Get("range"), request.Query.Get("start"), request.Query.Get("end"), time.Now().UTC())
	if err != nil {
		return errorResponse(err), nil
	}
	offset, err := parseNonNegativeQueryInt(request.Query.Get("offset"), 0, "offset")
	if err != nil {
		return errorResponse(err), nil
	}
	limit, err := parseNonNegativeQueryInt(request.Query.Get("limit"), store.DefaultRequestPageSize, "limit")
	if err != nil {
		return errorResponse(err), nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.store == nil {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "storage is not initialized"}), nil
	}
	apiKeyIdentities, err := apiKeyIdentitiesFromRequest(request, r.store)
	if err != nil {
		return errorResponse(err), nil
	}
	localModel, localKind, err := modelFilterFromQuery(request.Query, "model", false)
	if err != nil {
		return errorResponse(err), nil
	}
	filter, err := scopeModelFilter(request, store.NewFilterFromIdentities(request.Query.Get("source"), apiKeyIdentities))
	if err != nil {
		return errorResponse(err), nil
	}
	page, err := r.store.QueryRequestPageWithModelKind(queryRange, offset, limit, localModel, localKind, filter, request.Query.Get("result"), opts)
	if err != nil {
		return errorResponse(err), nil
	}
	_, generations := r.store.APIKeyCryptoState()
	return r.stampStoreEpoch(r.sensitiveJSONResponse(http.StatusOK, &page, r.crypto, generations)), nil
}

func (r *pluginRuntime) exportResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	opts, err := queryOptionsFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	queryRange, err := store.RangeFromQuery(request.Query.Get("range"), request.Query.Get("start"), request.Query.Get("end"), time.Now().UTC())
	if err != nil {
		return errorResponse(err), nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.store == nil {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "storage is not initialized"}), nil
	}
	identities, err := apiKeyIdentitiesFromRequest(request, r.store)
	if err != nil {
		return errorResponse(err), nil
	}
	filter, err := scopeModelFilter(request, store.NewFilterFromIdentities(request.Query.Get("source"), identities))
	if err != nil {
		return errorResponse(err), nil
	}
	// The model rows follow the page's visible dimension columns; a request
	// without group_by keeps every group field.
	spec, err := store.ParseGroupSpec(request.Query["group_by"])
	if err != nil {
		return errorResponse(err), nil
	}
	// Each table keeps its own model filter; both use the same parsing and
	// exclusions as the paged endpoints.
	tableModel, tableKind, err := modelFilterFromQuery(request.Query, "model", true)
	if err != nil {
		return errorResponse(err), nil
	}
	requestModel, requestKind, err := modelFilterFromQuery(request.Query, "request_model", false)
	if err != nil {
		return errorResponse(err), nil
	}
	excludedModels, excludedKind, excludeUntitled, err := modelExclusionsFromQuery(request.Query)
	if err != nil {
		return errorResponse(err), nil
	}
	tables := store.ExportFilters{
		Model:            tableModel,
		ModelKind:        tableKind,
		RequestModel:     requestModel,
		RequestModelKind: requestKind,
		RequestSource:    request.Query.Get("request_source"),
		RequestResult:    request.Query.Get("request_result"),
		ExcludedModels:   excludedModels,
		ExcludedKind:     excludedKind,
		ExcludeUntitled:  excludeUntitled,
	}
	payload, err := r.store.QueryExportGroupedBy(queryRange, filter, spec, opts, tables)
	if err != nil {
		return errorResponse(err), nil
	}
	if err := sortGroupStats(payload.Groups, request.Query.Get("sort"), request.Query.Get("direction")); err != nil {
		return errorResponse(err), nil
	}
	_, generations := r.store.APIKeyCryptoState()
	return r.stampStoreEpoch(r.sensitiveJSONResponse(http.StatusOK, &payload, r.crypto, generations)), nil
}

func (r *pluginRuntime) costsResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	opts, err := queryOptionsFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	queryRange, err := store.RangeFromQuery(request.Query.Get("range"), request.Query.Get("start"), request.Query.Get("end"), time.Now().UTC())
	if err != nil {
		return errorResponse(err), nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.store == nil {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "storage is not initialized"}), nil
	}
	apiKeyIdentities, err := apiKeyIdentitiesFromRequest(request, r.store)
	if err != nil {
		return errorResponse(err), nil
	}
	filter, err := scopeModelFilter(request, store.NewFilterFromIdentities(request.Query.Get("source"), apiKeyIdentities))
	if err != nil {
		return errorResponse(err), nil
	}
	costs, err := r.store.QueryCostsWithOptions(queryRange, filter, opts)
	if err != nil {
		return errorResponse(err), nil
	}
	_, generations := r.store.APIKeyCryptoState()
	return r.stampStoreEpoch(r.sensitiveJSONResponse(http.StatusOK, &costs, r.crypto, generations)), nil
}

func apiKeyIdentitiesFromRequest(request pluginapi.ManagementRequest, store *store.Store) ([]string, error) {
	refs := nonEmptyQueryValues(request.Query["api_key_ref"])
	hashes := nonEmptyQueryValues(request.Query["api_key_hash"])
	if len(refs) == 0 && len(hashes) == 0 {
		return nil, nil
	}
	if len(refs) > 0 && len(hashes) > 0 {
		return nil, errs.WithStatus(http.StatusBadRequest, "api_key_ref and api_key_hash cannot be used together")
	}
	if len(refs) > 0 {
		seen := make(map[string]struct{}, len(refs))
		identities := make([]string, 0, len(refs))
		for _, ref := range refs {
			if _, _, ok := apikey.ParseRef(ref); !ok {
				return nil, errs.WithStatus(http.StatusBadRequest, "api_key_ref is invalid")
			}
			if _, exists := seen[ref]; exists {
				continue
			}
			seen[ref] = struct{}{}
			identities = append(identities, ref)
		}
		return identities, nil
	}
	if len(hashes) > 1 {
		return nil, errs.WithStatus(http.StatusBadRequest, "api_key_hash cannot be repeated; use api_key_ref")
	}
	hash := hashes[0]
	if !apikey.ValidHash(hash) {
		return nil, errs.WithStatus(http.StatusBadRequest, "api_key_hash must be 32 lowercase hexadecimal characters")
	}
	if store == nil {
		return nil, errs.WithStatus(http.StatusServiceUnavailable, "storage is not initialized")
	}
	resolved, err := store.ResolveAPIKeyHash(hash)
	if err != nil {
		return nil, err
	}
	return []string{resolved}, nil
}

func nonEmptyQueryValues(values []string) []string {
	filtered := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" {
			filtered = append(filtered, value)
		}
	}
	return filtered
}

func (r *pluginRuntime) exchangeRateResponse() (pluginapi.ManagementResponse, error) {
	r.mu.Lock()
	service := r.exchangeRates
	if service == nil {
		service = newExchangeRateService()
		r.exchangeRates = service
	}
	r.mu.Unlock()
	rate, err := service.latest()
	if err != nil {
		return errorResponse(err), nil
	}
	return jsonResponse(http.StatusOK, rate), nil
}

func (r *pluginRuntime) pricesResponse() (pluginapi.ManagementResponse, error) {
	// The read lock is held through the query so the stamped epoch belongs to
	// the same database instance as the returned book.
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.store == nil {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "storage is not initialized"}), nil
	}
	priceBook, err := r.store.QueryPriceBook()
	if err != nil {
		return errorResponse(err), nil
	}
	response := jsonResponse(http.StatusOK, priceBook)
	response.Headers.Set(StoreEpochHeader, priceBook.StoreEpoch)
	return response, nil
}

func (r *pluginRuntime) preferencesResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.store == nil {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "storage is not initialized"}), nil
	}
	preferences, err := r.store.QueryDashboardPreferences()
	if err != nil {
		return errorResponse(err), nil
	}
	return r.stampStoreEpoch(jsonResponse(http.StatusOK, preferences)), nil
}

func (r *pluginRuntime) saveDashboardPreferencesResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	contentType, _, err := mime.ParseMediaType(request.Headers.Get("Content-Type"))
	if err != nil || !strings.EqualFold(contentType, "application/json") {
		return jsonResponse(http.StatusUnsupportedMediaType, map[string]any{"error": "Content-Type must be application/json"}), nil
	}
	if len(request.Body) > 2<<20 {
		return jsonResponse(http.StatusRequestEntityTooLarge, map[string]any{"error": "dashboard preferences JSON is too large"}), nil
	}
	preferences, err := dashboardPreferencesFromBody(request.Body)
	if err != nil {
		return errorResponse(err), nil
	}
	epoch, err := storeEpochFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	return r.persistDashboardPreferences(preferences, epoch)
}

func (r *pluginRuntime) persistDashboardPreferences(preferences store.DashboardPreferences, epoch string) (pluginapi.ManagementResponse, error) {
	r.mu.RLock()
	store := r.store
	r.mu.RUnlock()
	if store == nil {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "storage is not initialized"}), nil
	}
	preferences, err := store.SaveDashboardPreferences(preferences, epoch)
	if err != nil {
		return errorResponse(err), nil
	}
	// The write succeeded under the caller's epoch; stamping that same value
	// keeps the response consistent even if a restore follows immediately.
	response := jsonResponse(http.StatusOK, preferences)
	response.Headers.Set(StoreEpochHeader, epoch)
	return response, nil
}

func dashboardPreferencesFromBody(raw []byte) (store.DashboardPreferences, error) {
	var preferences store.DashboardPreferences
	if err := decodeStrictJSON(raw, &preferences); err != nil {
		return store.DashboardPreferences{}, errs.WithStatus(http.StatusBadRequest, "invalid dashboard preferences JSON: %v", err)
	}
	normalized, err := store.NormalizeDashboardPreferences(preferences)
	if err != nil {
		return store.DashboardPreferences{}, errs.WithStatus(http.StatusBadRequest, "%v", err)
	}
	return normalized, nil
}

// savePricesResponse serves PUT /prices in two shapes. Without "op" it keeps
// the original whole-book replacement ({prices, sync_settings?, expected_revision?})
// guarded by the book revision. With "op" it performs one single-entry
// operation that is checked against that entry alone, so pages editing
// different models never conflict:
//
//	op=set       {model, price, expected_entry_version}            store one price
//	op=delete    {model, expected_entry_version}                   delete one price
//	op=settings  {sync_settings, expected_settings_version}        save matching settings
//
// expected_entry_version is the version GET /prices reported for the model;
// "" states that the model did not exist. Every shape requires X-Store-Epoch.
func (r *pluginRuntime) savePricesResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	contentType, _, err := mime.ParseMediaType(request.Headers.Get("Content-Type"))
	if err != nil || !strings.EqualFold(contentType, "application/json") {
		return jsonResponse(http.StatusUnsupportedMediaType, map[string]any{"error": "Content-Type must be application/json"}), nil
	}
	if len(request.Body) > 2<<20 {
		return jsonResponse(http.StatusRequestEntityTooLarge, map[string]any{"error": "model prices JSON is too large"}), nil
	}
	var input struct {
		Prices           map[string]store.ModelPrice `json:"prices"`
		SyncSettings     *store.PriceSyncSettings    `json:"sync_settings,omitempty"`
		ExpectedRevision *uint64                     `json:"expected_revision,omitempty"`
		Op               string                      `json:"op,omitempty"`
		Model            string                      `json:"model,omitempty"`
		Price            *store.ModelPrice           `json:"price,omitempty"`
		// ExpectedEntryVersion is a pointer so that an explicit "" (the model
		// did not exist) is told apart from a missing field.
		ExpectedEntryVersion    *string `json:"expected_entry_version,omitempty"`
		ExpectedSettingsVersion string  `json:"expected_settings_version,omitempty"`
	}
	if err := decodeStrictJSON(request.Body, &input); err != nil {
		return jsonResponse(http.StatusBadRequest, map[string]any{"error": "invalid model prices JSON"}), nil
	}
	singleEntry := input.Model != "" || input.Price != nil || input.ExpectedEntryVersion != nil || input.ExpectedSettingsVersion != ""
	switch input.Op {
	case "":
		if input.Prices == nil || singleEntry {
			return jsonResponse(http.StatusBadRequest, map[string]any{"error": "invalid model prices JSON"}), nil
		}
	case "set":
		if input.Prices != nil || input.SyncSettings != nil || input.ExpectedRevision != nil || input.Model == "" || input.Price == nil || input.ExpectedEntryVersion == nil || input.ExpectedSettingsVersion != "" {
			return jsonResponse(http.StatusBadRequest, map[string]any{"error": "invalid model prices JSON"}), nil
		}
	case "delete":
		if input.Prices != nil || input.SyncSettings != nil || input.ExpectedRevision != nil || input.Model == "" || input.Price != nil || input.ExpectedEntryVersion == nil || input.ExpectedSettingsVersion != "" {
			return jsonResponse(http.StatusBadRequest, map[string]any{"error": "invalid model prices JSON"}), nil
		}
	case "settings":
		if input.Prices != nil || input.SyncSettings == nil || input.ExpectedRevision != nil || input.Model != "" || input.Price != nil || input.ExpectedEntryVersion != nil || input.ExpectedSettingsVersion == "" {
			return jsonResponse(http.StatusBadRequest, map[string]any{"error": "invalid model prices JSON"}), nil
		}
	default:
		return jsonResponse(http.StatusBadRequest, map[string]any{"error": "invalid model prices JSON"}), nil
	}
	// A model name made of blanks only names no model; it is refused here, before
	// anything is looked up, exactly as the store refuses it.
	if (input.Op == "set" || input.Op == "delete") && strings.TrimSpace(input.Model) == "" {
		return jsonResponse(http.StatusBadRequest, map[string]any{"error": "model price name must not be empty"}), nil
	}
	epoch, err := storeEpochFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	r.mu.RLock()
	st := r.store
	r.mu.RUnlock()
	if st == nil {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "storage is not initialized"}), nil
	}
	var priceBook store.ModelPricesResponse
	switch input.Op {
	case "set":
		priceBook, err = st.SetModelPrice(input.Model, input.Price, *input.ExpectedEntryVersion, epoch)
	case "delete":
		priceBook, err = st.SetModelPrice(input.Model, nil, *input.ExpectedEntryVersion, epoch)
	case "settings":
		priceBook, err = st.SavePriceSyncSettings(*input.SyncSettings, input.ExpectedSettingsVersion, epoch)
	default:
		expectedRevision := input.ExpectedRevision
		if expectedRevision == nil {
			// Omitted revisions permit initial creation, never an unchecked overwrite.
			zero := uint64(0)
			expectedRevision = &zero
		}
		priceBook, err = st.SavePriceBookWithRevision(input.Prices, input.SyncSettings, expectedRevision, epoch)
	}
	if err != nil {
		return errorResponse(err), nil
	}
	response := jsonResponse(http.StatusOK, priceBook)
	response.Headers.Set(StoreEpochHeader, priceBook.StoreEpoch)
	return response, nil
}

// syncPricesResponse serves POST /prices/sync in two shapes. Without "op" it
// runs the batch models.dev synchronization for "models" with the persisted
// matching settings. With "op":"restore" it restores one model's reference
// price in a single commit: nothing is deleted up front, the catalog is
// fetched first, and an unmatched model leaves the stored price untouched.
// Both shapes require X-Store-Epoch.
func (r *pluginRuntime) syncPricesResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	contentType, _, err := mime.ParseMediaType(request.Headers.Get("Content-Type"))
	if err != nil || !strings.EqualFold(contentType, "application/json") {
		return jsonResponse(http.StatusUnsupportedMediaType, map[string]any{"error": "Content-Type must be application/json"}), nil
	}
	if len(request.Body) > 2<<20 {
		return jsonResponse(http.StatusRequestEntityTooLarge, map[string]any{"error": "model price synchronization JSON is too large"}), nil
	}
	var input struct {
		Source string   `json:"source"`
		Models []string `json:"models"`
		Op     string   `json:"op,omitempty"`
		Model  string   `json:"model,omitempty"`
		// ExpectedEntryVersion is a pointer so that an explicit "" (the model
		// had no price) is told apart from a missing field.
		ExpectedEntryVersion    *string `json:"expected_entry_version,omitempty"`
		ExpectedSettingsVersion string  `json:"expected_settings_version,omitempty"`
	}
	if err := decodeStrictJSON(request.Body, &input); err != nil {
		return jsonResponse(http.StatusBadRequest, map[string]any{"error": "invalid model price synchronization JSON"}), nil
	}
	if input.Source != "" && input.Source != store.PriceSourceModelsDev {
		return jsonResponse(http.StatusBadRequest, map[string]any{"error": `source must be "models.dev"`}), nil
	}
	restore := input.Op == "restore"
	if !restore && (input.Op != "" || input.Model != "" || input.ExpectedEntryVersion != nil || input.ExpectedSettingsVersion != "") {
		return jsonResponse(http.StatusBadRequest, map[string]any{"error": "invalid model price synchronization JSON"}), nil
	}
	if restore && (len(input.Models) != 0 || input.Model == "" || input.ExpectedEntryVersion == nil || input.ExpectedSettingsVersion == "") {
		return jsonResponse(http.StatusBadRequest, map[string]any{"error": "invalid model price synchronization JSON"}), nil
	}
	// A model name made of blanks only names no model: nothing is looked up in the catalog for it.
	if restore && strings.TrimSpace(input.Model) == "" {
		return jsonResponse(http.StatusBadRequest, map[string]any{"error": "model price name must not be empty"}), nil
	}
	epoch, err := storeEpochFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	var priceBook store.ModelPricesResponse
	if restore {
		priceBook, err = r.restoreModelReferencePrice(epoch, input.Model, *input.ExpectedEntryVersion, input.ExpectedSettingsVersion)
	} else {
		priceBook, err = r.syncModelsDev(epoch, input.Models)
	}
	if err != nil {
		return errorResponse(err), nil
	}
	response := jsonResponse(http.StatusOK, priceBook)
	response.Headers.Set(StoreEpochHeader, priceBook.StoreEpoch)
	return response, nil
}

func decodeStrictJSON(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("multiple JSON values are not allowed")
		}
		return err
	}
	return nil
}

func parseNonNegativeQueryInt(raw string, fallback int, name string) (int, error) {
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return 0, errs.WithStatus(http.StatusBadRequest, "%s must be a non-negative integer", name)
	}
	return value, nil
}

func (r *pluginRuntime) backupResponse() (pluginapi.ManagementResponse, error) {
	r.mu.RLock()
	store := r.store
	r.mu.RUnlock()
	if store == nil {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "storage is not initialized"}), nil
	}
	data, err := store.Backup()
	if err != nil {
		return errorResponse(err), nil
	}
	filename := "tokens-statistic-" + nowUTC().UTC().Format("20060102-150405") + ".db"
	return r.stampStoreEpoch(pluginapi.ManagementResponse{
		StatusCode: http.StatusOK,
		Headers: http.Header{
			"Content-Type":           []string{"application/octet-stream"},
			"Content-Disposition":    []string{`attachment; filename="` + filename + `"`},
			"Cache-Control":          []string{"no-store"},
			"X-Content-Type-Options": []string{"nosniff"},
		},
		Body: data,
	}), nil
}

func (r *pluginRuntime) restoreResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	contentType := strings.TrimSpace(request.Headers.Get("Content-Type"))
	if contentType != "" {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || !strings.EqualFold(mediaType, "application/octet-stream") {
			return jsonResponse(http.StatusUnsupportedMediaType, map[string]any{"error": "Content-Type must be application/octet-stream"}), nil
		}
	}
	if request.Headers.Get("X-Confirm-Restore") != "replace" {
		return jsonResponse(http.StatusBadRequest, map[string]string{"error": "missing X-Confirm-Restore: replace header"}), nil
	}
	if len(request.Body) == 0 {
		return jsonResponse(http.StatusBadRequest, map[string]any{"error": "backup body must not be empty"}), nil
	}
	if len(request.Body) > store.MaxDatabaseBackupBytes {
		return jsonResponse(http.StatusRequestEntityTooLarge, map[string]any{"error": "backup body is too large"}), nil
	}
	epoch, err := storeEpochFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	store := r.store
	if store == nil {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "storage is not initialized"}), nil
	}
	if err := store.RestoreBackup(request.Body, epoch); err != nil {
		status := errs.HTTPStatus(err)
		message := err.Error()
		if status >= 500 {
			// Internal restore failures can embed data-directory paths; keep
			// the detail in the log and return a generic message.
			fmt.Fprintf(os.Stderr, "tokens-statistic: restore backup failed: %v\n", err)
			message = "restore backup failed"
		}
		body := map[string]any{"error": message}
		if code := errs.Code(err); code != "" {
			body["code"] = code
		}
		return jsonResponse(status, body), nil
	}
	generation, generations := store.APIKeyCryptoState()
	if r.store == store {
		r.apiKeyGeneration = generation
		r.apiKeyGenerations = generations
	}
	// The restored database is a new instance: report its epoch so the page
	// that restored it can continue writing without a round trip.
	response := jsonResponse(http.StatusOK, map[string]any{
		"restored":    true,
		"restored_at": nowUTC(),
		"store_epoch": store.StoreEpoch(),
	})
	response.Headers.Set(StoreEpochHeader, store.StoreEpoch())
	return response, nil
}

func (r *pluginRuntime) resetResponse(request pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	contentType, _, err := mime.ParseMediaType(request.Headers.Get("Content-Type"))
	if err != nil || !strings.EqualFold(contentType, "application/json") {
		return jsonResponse(http.StatusUnsupportedMediaType, map[string]any{"error": "Content-Type must be application/json"}), nil
	}
	var confirmation struct {
		Confirm string `json:"confirm"`
	}
	if len(request.Body) > 2<<20 {
		return jsonResponse(http.StatusRequestEntityTooLarge, map[string]any{"error": "reset confirmation JSON is too large"}), nil
	}
	if err := json.Unmarshal(request.Body, &confirmation); err != nil || confirmation.Confirm != "reset" {
		return jsonResponse(http.StatusBadRequest, map[string]any{"error": `body must be {"confirm":"reset"}`}), nil
	}
	epoch, err := storeEpochFromRequest(request)
	if err != nil {
		return errorResponse(err), nil
	}
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	store := r.store
	if store == nil {
		return jsonResponse(http.StatusServiceUnavailable, map[string]any{"error": "storage is not initialized"}), nil
	}
	if err := store.Reset(epoch); err != nil {
		return errorResponse(err), nil
	}
	generation, generations := store.APIKeyCryptoState()
	if r.store == store {
		r.apiKeyGeneration = generation
		r.apiKeyGenerations = generations
	}
	// The cleared database is a new instance; report its epoch so the page
	// that reset it can continue writing without a round trip.
	response := jsonResponse(http.StatusOK, map[string]any{
		"reset":       true,
		"reset_at":    nowUTC(),
		"store_epoch": store.StoreEpoch(),
	})
	response.Headers.Set(StoreEpochHeader, store.StoreEpoch())
	return response, nil
}

func pluginIDFromResourceBase(base string) (string, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	const prefix = "/v0/resource/plugins/"
	if !strings.HasPrefix(base, prefix) {
		return "", errs.WithStatus(400, "invalid resource base path %q", base)
	}
	pluginID := strings.TrimPrefix(base, prefix)
	if strings.Contains(pluginID, "/") || !pluginIDPattern.MatchString(pluginID) {
		return "", errs.WithStatus(400, "invalid plugin ID in resource base path")
	}
	return pluginID, nil
}

func methodNotAllowed(allowed string) pluginapi.ManagementResponse {
	response := jsonResponse(http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	response.Headers.Set("Allow", allowed)
	return response
}

func jsonResponse(status int, value any) pluginapi.ManagementResponse {
	body, err := json.Marshal(value)
	if err != nil {
		status = http.StatusInternalServerError
		body = []byte(fmt.Sprintf(`{"error":%q}`, err.Error()))
	}
	return pluginapi.ManagementResponse{
		StatusCode: status,
		Headers: http.Header{
			"Content-Type":           []string{"application/json; charset=utf-8"},
			"Cache-Control":          []string{"no-store"},
			"X-Content-Type-Options": []string{"nosniff"},
		},
		Body: body,
	}
}
