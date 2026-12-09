package store

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
)

// ExportSnapshot contains both CSV datasets from one database and price snapshot.
// The read transaction is released before the payload leaves the Store.
type ExportSnapshot struct {
	GeneratedAt       time.Time       `json:"generated_at"`
	HighWater         uint64          `json:"high_water"`
	DataGeneration    uint64          `json:"data_generation"`
	PriceBookRevision uint64          `json:"price_book_revision"`
	Requests          []RequestDetail `json:"requests"`
	Groups            []GroupStats    `json:"groups"`
}

func (p *ExportSnapshot) Redact() {
	for i := range p.Requests {
		p.Requests[i].Dimensions.Redact()
	}
	for i := range p.Groups {
		p.Groups[i].Dimensions.Redact()
	}
}

func (p *ExportSnapshot) Reveal(decrypt DecryptFunc) {
	for i := range p.Requests {
		p.Requests[i].Dimensions.Reveal(decrypt)
	}
	for i := range p.Groups {
		p.Groups[i].Dimensions.Reveal(decrypt)
	}
}

// ExportFilters keeps each table's local filters separate from the common
// time, scope and API-key filters. RequestSource overrides the common source,
// matching the request table's source selector.
type ExportFilters struct {
	Model          string
	ExcludedModels []string
	RequestModel   string
	RequestSource  string
	RequestResult  string
}

func (s *Store) QueryExportWithOptions(queryRange Range, filter Filter, opts QueryOptions, tables ExportFilters) (ExportSnapshot, error) {
	if tables.RequestResult != "" && tables.RequestResult != "success" && tables.RequestResult != "failed" {
		return ExportSnapshot{}, errs.WithStatus(400, "result must be success or failed")
	}
	groups, snapshot, err := s.acquireGroupCostSnapshot(queryRange, filter, allGroupFields(), opts)
	if err != nil {
		return ExportSnapshot{}, err
	}
	defer snapshot.readTx.Rollback()
	return exportFromSnapshot(snapshot, queryRange, filter, tables, groups.Items)
}

func exportFromSnapshot(snapshot costQuerySnapshot, queryRange Range, filter Filter, tables ExportFilters, groups []GroupStats) (ExportSnapshot, error) {
	result := ExportSnapshot{
		GeneratedAt: snapshot.GeneratedAt, HighWater: snapshot.HighWater,
		DataGeneration: snapshot.Generation, PriceBookRevision: snapshot.PriceRevision,
		Requests: make([]RequestDetail, 0), Groups: make([]GroupStats, 0),
	}
	resolver := newModelPriceResolver(snapshot.Prices, snapshot.PriceSettings)
	// Groups retain aggregate-only history and its incomplete cost coverage.
	// Table-local model filters do not restrict the request-detail dataset.
	for _, group := range groups {
		if tables.Model != "" && !ModelFilterMatches(tables.Model, group.Model) {
			continue
		}
		excluded := false
		for _, model := range tables.ExcludedModels {
			if ModelFilterMatches(model, group.Model) {
				excluded = true
				break
			}
		}
		if !excluded {
			result.Groups = append(result.Groups, group)
		}
	}
	requestFilter := filter
	if tables.RequestSource != "" {
		requestFilter.Source = NormalizeDimension(tables.RequestSource)
	}
	requests := snapshot.readTx.Bucket(requestsBucket)
	if requests == nil {
		return ExportSnapshot{}, fmt.Errorf("requests bucket is missing")
	}
	cursor := requests.Cursor()
	for key, value := seekRequestEnd(cursor, queryRange.End); key != nil; key, value = cursor.Prev() {
		if len(key) != 16 || value == nil {
			continue
		}
		at := time.Unix(0, decodeInt64(key[:8])).UTC()
		if !queryRange.Start.IsZero() && at.Before(queryRange.Start) {
			break
		}
		if !queryRange.End.IsZero() && !at.Before(queryRange.End) {
			continue
		}
		var item RequestDetail
		if err := json.Unmarshal(value, &item); err != nil {
			return ExportSnapshot{}, fmt.Errorf("decode export request: %w", err)
		}
		item.Dimensions = SanitizeDimensionsSource(item.Dimensions)
		if item.Sequence > snapshot.HighWater || !matchesScope(snapshot.Scope, item.NonGenerate) {
			continue
		}
		requestIncluded := requestFilter.matches(item.Dimensions) && (tables.RequestModel == "" || ModelFilterMatches(tables.RequestModel, item.Model)) &&
			(tables.RequestResult == "" || tables.RequestResult == "failed" && item.Failed || tables.RequestResult == "success" && !item.Failed)
		if !requestIncluded {
			continue
		}
		// Both datasets use this transaction's high-water mark and price book.
		item = finalizeRequestDetail(item, resolver)
		// CSV uses the resolved totals and price estimate, not the full telemetry.
		item.Extended, item.Accounting, item.RawTokens, item.Counters.DisplayTokens = nil, nil, nil, nil
		result.Requests = append(result.Requests, item)
	}
	return result, nil
}
