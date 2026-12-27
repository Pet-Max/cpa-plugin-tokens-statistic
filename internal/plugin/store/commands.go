package store

import (
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/config"
	bolt "go.etcd.io/bbolt"
	"time"
)

type recordCommand struct {
	usage Usage
	resp  chan error
}

type statsQueryMode uint8

const (
	statsQueryFull statsQueryMode = iota
	statsQueryInitial
	statsQueryTrend
	statsQueryGroups
	statsQueryHealth
)

type queryCommand struct {
	includeCosts bool
	emptyResult  bool
	queryRange   Range
	filter       Filter
	spec         GroupSpec
	mode         statsQueryMode
	tzMinutes    int
	tzName       string
	location     *time.Location
	scope        string
	granularity  string
	resp         chan queryResult
}

type queryResult struct {
	costSnapshot costQuerySnapshot
	costTx       *bolt.Tx
	stats        StatsResponse
	initial      InitialStatsResponse
	trend        StatsTrendResponse
	groups       GroupStatsPage
	health       HealthResponse
	err          error
}

type requestQueryCommand struct {
	queryRange Range
	offset     int
	limit      int
	model      string
	modelKind  ModelKind
	filter     Filter
	result     string
	scope      string
	resp       chan requestQueryResult
}

type requestQueryResult struct {
	page RequestPage
	err  error
}

type priceQueryCommand struct{ resp chan priceQueryResult }
type priceQueryResult struct {
	response ModelPricesResponse
	err      error
}
type savePricesCommand struct {
	prices           map[string]ModelPrice
	settings         *PriceSyncSettings
	expectedRevision *uint64
	expectedEpoch    string
	resp             chan priceQueryResult
}
type syncPricesCommand struct {
	prices           map[string]ModelPrice
	settings         PriceSyncSettings
	metadata         PriceSyncMetadata
	expectedRevision uint64
	expectedEpoch    string
	resp             chan priceQueryResult
}

// priceEntryCommand stores or deletes a single model price. price == nil
// deletes. expectedVersion is the entry version the caller edited.
type priceEntryCommand struct {
	model           string
	price           *ModelPrice
	expectedVersion string
	expectedEpoch   string
	resp            chan priceQueryResult
}

// priceSettingsCommand replaces only the price matching settings.
type priceSettingsCommand struct {
	settings        PriceSyncSettings
	expectedVersion string
	expectedEpoch   string
	resp            chan priceQueryResult
}

// priceRestoreCommand replaces one model's price with its reference price.
type priceRestoreCommand struct {
	model                   string
	price                   ModelPrice
	expectedVersion         string
	expectedSettingsVersion string
	expectedEpoch           string
	resp                    chan priceQueryResult
}
type observedModelsCommand struct {
	now  time.Time
	resp chan observedModelsResult
}
type observedModelsResult struct {
	models []string
	err    error
}
type costSnapshotCommand struct {
	queryRange Range
	filter     Filter
	scope      string
	resp       chan costSnapshotResult
}
type costSnapshotResult struct {
	snapshot costQuerySnapshot
	err      error
}
type preferencesQueryCommand struct{ resp chan preferencesResult }
type savePreferencesCommand struct {
	preferences   DashboardPreferences
	expectedEpoch string
	resp          chan preferencesResult
}
type preferencesResult struct {
	preferences DashboardPreferences
	err         error
}

type labelQueryCommand struct{ resp chan labelQueryResult }
type labelQueryResult struct {
	labels map[string]string
	err    error
}
type labelSetCommand struct {
	hash          string
	label         string
	expectedEpoch string
	resp          chan error
}
type apiKeyResolveCommand struct {
	hash string
	resp chan apiKeyResolveResult
}
type apiKeyResolveResult struct {
	ref string
	err error
}

type resetCommand struct {
	expectedEpoch string
	resp          chan resetResult
}
type resetResult struct {
	generation  uint64
	generations map[uint64]apikey.APIKeyCryptoGeneration
	epoch       string
	err         error
}
type configCommand struct {
	config config.Config
	crypto apikey.CryptoContext
	resp   chan configResult
}
type configResult struct {
	generation  uint64
	generations map[uint64]apikey.APIKeyCryptoGeneration
	err         error
}
type closeCommand struct{ resp chan error }
