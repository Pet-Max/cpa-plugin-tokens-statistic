package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
	"time"

	bolt "go.etcd.io/bbolt"
)

func (s *Store) QueryDashboardPreferences() (DashboardPreferences, error) {
	result, err := requestStore(s, func(resp chan preferencesResult) any {
		return preferencesQueryCommand{resp: resp}
	})
	if err != nil {
		return DashboardPreferences{}, err
	}
	return result.preferences, result.err
}

// SaveDashboardPreferences persists the dashboard preferences. expectedEpoch
// must be the epoch the caller loaded its preferences under, so a page closed
// or saved after a restore cannot write the previous database's preferences
// into the restored one.
func (s *Store) SaveDashboardPreferences(preferences DashboardPreferences, expectedEpoch string) (DashboardPreferences, error) {
	normalized, err := NormalizeDashboardPreferences(preferences)
	if err != nil {
		return DashboardPreferences{}, errs.WithStatus(400, "%v", err)
	}
	result, err := requestStore(s, func(resp chan preferencesResult) any {
		return savePreferencesCommand{preferences: normalized, expectedEpoch: expectedEpoch, resp: resp}
	})
	if err != nil {
		return DashboardPreferences{}, err
	}
	return result.preferences, result.err
}

func (a *storeActor) saveDashboardPreferences(preferences DashboardPreferences) (DashboardPreferences, error) {
	encoded, err := json.Marshal(preferences)
	if err != nil {
		return DashboardPreferences{}, fmt.Errorf("encode dashboard preferences: %w", err)
	}
	if err := a.db.Update(func(tx *bolt.Tx) error {
		meta := tx.Bucket(metaBucket)
		if meta == nil {
			return errors.New("metadata bucket is missing")
		}
		return meta.Put(dashboardPreferencesKey, encoded)
	}); err != nil {
		return DashboardPreferences{}, fmt.Errorf("persist dashboard preferences: %w", err)
	}
	a.dashboardPreferences = cloneDashboardPreferences(preferences)
	return cloneDashboardPreferences(a.dashboardPreferences), nil
}

const (
	defaultDashboardPageSize = 100
	MaxDashboardPageSize     = 500
	defaultTimeRangeMode     = "today"
	defaultTokenDisplayMode  = "auto"
	// legacyTokenDisplayMode was the hardcoded default before the adaptive
	// "auto" mode existed; stored copies of it are upgraded on load so
	// existing installs show adaptive units without any manual step.
	legacyTokenDisplayMode = "m"
)

var dashboardTimeRangeModes = map[string]struct{}{
	"custom": {}, "today": {}, "last_5_hours": {}, "last_7_days": {}, "last_30_days": {}, "current_month": {},
}

var dashboardTokenDisplayModes = map[string]struct{}{
	"full": {}, "auto": {}, "k": {}, "m": {}, "B": {},
}

type DashboardPreferences struct {
	RequestPageSize        int      `json:"request_page_size"`
	DimensionPageSize      int      `json:"dimension_page_size"`
	HiddenRequestColumns   []string `json:"hidden_request_columns"`
	HiddenDimensionColumns []string `json:"hidden_dimension_columns"`
	HiddenSections         []string `json:"hidden_sections"`
	TimeRangeMode          string   `json:"time_range_mode"`
	TokenDisplayMode       string   `json:"token_display_mode"`
	TimeRangeStart         string   `json:"time_range_start,omitempty"`
	TimeRangeEnd           string   `json:"time_range_end,omitempty"`
}

// dashboardSectionKeys must stay aligned with validHiddenSections in dashboard.html.
var dashboardSectionKeys = []string{"metrics", "throughput", "health", "analysis", "requests", "dimensions"}

var requestColumnKeys = []string{
	"time", "model", "alias", "response_model", "source", "api_key", "service_tier", "result", "ttft_ns", "latency_ns", "tps",
	"reasoning_effort", "input_tokens", "output_tokens", "reasoning_tokens", "cache_read_tokens",
	"cache_creation_tokens", "total_tokens", "cache_hit", "cache_hit_rate", "estimated_cost", "price_source",
	// generation_ns is a historical alias for the latency column; it stays
	// accepted so older persisted preference payloads still normalize cleanly.
	"generation_ns",
}

var dimensionColumnKeys = []string{
	"model", "provider", "alias", "response_model", "source", "executor_type", "auth_type", "service_tier",
	"reasoning_effort", "api_key", "requests", "failed_requests", "input_tokens", "output_tokens",
	"reasoning_tokens", "cache_read_tokens", "cache_creation_tokens", "total_tokens",
	"average_latency_ns", "average_ttft_ns", "estimated_cost", "price_source",
}

func defaultDashboardPreferences() DashboardPreferences {
	return DashboardPreferences{
		RequestPageSize:        defaultDashboardPageSize,
		DimensionPageSize:      defaultDashboardPageSize,
		HiddenRequestColumns:   []string{},
		HiddenDimensionColumns: []string{},
		HiddenSections:         []string{},
		TimeRangeMode:          defaultTimeRangeMode,
		TokenDisplayMode:       defaultTokenDisplayMode,
	}
}

func NormalizeDashboardPreferences(input DashboardPreferences) (DashboardPreferences, error) {
	if input.RequestPageSize < 1 || input.RequestPageSize > MaxDashboardPageSize {
		return DashboardPreferences{}, fmt.Errorf("request_page_size must be between 1 and %d", MaxDashboardPageSize)
	}
	if input.DimensionPageSize < 1 || input.DimensionPageSize > MaxDashboardPageSize {
		return DashboardPreferences{}, fmt.Errorf("dimension_page_size must be between 1 and %d", MaxDashboardPageSize)
	}
	hiddenRequests, err := normalizeHiddenColumns(input.HiddenRequestColumns, requestColumnKeys, "hidden_request_columns")
	if err != nil {
		return DashboardPreferences{}, err
	}
	hiddenDimensions, err := normalizeHiddenColumns(input.HiddenDimensionColumns, dimensionColumnKeys, "hidden_dimension_columns")
	if err != nil {
		return DashboardPreferences{}, err
	}
	hiddenSections := normalizeHiddenSections(input.HiddenSections)
	mode := input.TimeRangeMode
	if mode == "" {
		mode = defaultTimeRangeMode
	}
	if _, ok := dashboardTimeRangeModes[mode]; !ok {
		return DashboardPreferences{}, fmt.Errorf("time_range_mode is unsupported")
	}
	tokenDisplayMode := input.TokenDisplayMode
	if tokenDisplayMode == "" {
		tokenDisplayMode = defaultTokenDisplayMode
	}
	if _, ok := dashboardTokenDisplayModes[tokenDisplayMode]; !ok {
		return DashboardPreferences{}, fmt.Errorf("token_display_mode is unsupported")
	}
	start, end := "", ""
	if mode == "custom" && (input.TimeRangeStart != "" || input.TimeRangeEnd != "") {
		if input.TimeRangeStart == "" || input.TimeRangeEnd == "" {
			return DashboardPreferences{}, fmt.Errorf("time_range_start and time_range_end must be supplied together")
		}
		startTime, startLegacy, startErr := parseDashboardRangeTime(input.TimeRangeStart)
		endTime, endLegacy, endErr := parseDashboardRangeTime(input.TimeRangeEnd)
		if startErr != nil || endErr != nil || startLegacy != endLegacy ||
			(startLegacy && endTime.Before(startTime)) ||
			(!startLegacy && !startTime.Before(endTime)) {
			return DashboardPreferences{}, fmt.Errorf("custom time range must contain ordered YYYY-MM-DD dates or RFC3339 timestamps")
		}
		start, end = input.TimeRangeStart, input.TimeRangeEnd
	}
	return DashboardPreferences{
		RequestPageSize:        input.RequestPageSize,
		DimensionPageSize:      input.DimensionPageSize,
		HiddenRequestColumns:   hiddenRequests,
		HiddenDimensionColumns: hiddenDimensions,
		HiddenSections:         hiddenSections,
		TimeRangeMode:          mode,
		TokenDisplayMode:       tokenDisplayMode,
		TimeRangeStart:         start,
		TimeRangeEnd:           end,
	}, nil
}

func parseDashboardRangeTime(value string) (time.Time, bool, error) {
	if date, err := time.Parse("2006-01-02", value); err == nil {
		return date, true, nil
	}
	timestamp, err := time.Parse(time.RFC3339, value)
	return timestamp, false, err
}

func normalizeHiddenColumns(input, allowed []string, field string) ([]string, error) {
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		allowedSet[key] = struct{}{}
	}
	hiddenSet := make(map[string]struct{}, len(input))
	for _, key := range input {
		if _, ok := allowedSet[key]; !ok {
			return nil, fmt.Errorf("%s contains unsupported column %q", field, key)
		}
		hiddenSet[key] = struct{}{}
	}
	if len(hiddenSet) >= len(allowed) {
		return nil, fmt.Errorf("%s must leave at least one column visible", field)
	}
	normalized := make([]string, 0, len(hiddenSet))
	for _, key := range allowed {
		if _, ok := hiddenSet[key]; ok {
			normalized = append(normalized, key)
		}
	}
	return normalized, nil
}

func normalizeHiddenSections(input []string) []string {
	hiddenSet := make(map[string]struct{}, len(input))
	for _, key := range input {
		hiddenSet[key] = struct{}{}
	}
	normalized := make([]string, 0, len(hiddenSet))
	for _, key := range dashboardSectionKeys {
		if _, ok := hiddenSet[key]; ok {
			normalized = append(normalized, key)
		}
	}
	return normalized
}

func cloneDashboardPreferences(value DashboardPreferences) DashboardPreferences {
	value.HiddenRequestColumns = append([]string{}, value.HiddenRequestColumns...)
	value.HiddenDimensionColumns = append([]string{}, value.HiddenDimensionColumns...)
	value.HiddenSections = append([]string{}, value.HiddenSections...)
	return value
}

// migrateLegacyTokenDisplayMode upgrades a stored legacy default token unit to
// the adaptive default. Load-time only: a preference explicitly saved as the
// legacy value still round-trips through NormalizeDashboardPreferences.
func migrateLegacyTokenDisplayMode(value DashboardPreferences) DashboardPreferences {
	if value.TokenDisplayMode == legacyTokenDisplayMode {
		value.TokenDisplayMode = defaultTokenDisplayMode
	}
	return value
}
