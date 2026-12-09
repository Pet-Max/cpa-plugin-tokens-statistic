package store

import (
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
)

const (
	ScopeGenerate    = "generate"
	ScopeNonGenerate = "non_generate"
	ScopeAll         = "all"
)

// QueryOptions controls semantic request scoping and viewer timezone calendar
// alignment across aggregate, trend, group, health, request, and cost queries.
type QueryOptions struct {
	Scope     string
	TZName    string
	TZMinutes int
	Location  *time.Location
}

// ParseScope validates the request scope filter ("generate", "non_generate", "all"),
// defaulting empty to "generate".
func ParseScope(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", ScopeGenerate:
		return ScopeGenerate, nil
	case ScopeNonGenerate:
		return ScopeNonGenerate, nil
	case ScopeAll:
		return ScopeAll, nil
	default:
		return "", errs.WithStatus(400, "unsupported scope %q", value)
	}
}

func matchesScope(scope string, nonGenerate bool) bool {
	switch scope {
	case ScopeAll:
		return true
	case ScopeNonGenerate:
		return nonGenerate
	default:
		return !nonGenerate
	}
}

// ParseTimeLocation resolves tz_name (IANA zone via embedded tzdata) with fallback to
// fixed numeric tz minutes (-840..840), defaulting to UTC when neither is provided.
func ParseTimeLocation(tzName string, tzMinutes int) (*time.Location, string, error) {
	if tzMinutes < -840 || tzMinutes > 840 {
		return nil, "", errs.WithStatus(400, "tz must be an integer between -840 and 840 minutes")
	}
	tzName = strings.TrimSpace(tzName)
	if tzName != "" {
		loc, err := time.LoadLocation(tzName)
		if err != nil {
			return nil, "", errs.WithStatus(400, "invalid tz_name %q: %v", tzName, err)
		}
		return loc, tzName, nil
	}
	if tzMinutes != 0 {
		sign := "+"
		absMin := tzMinutes
		if absMin < 0 {
			sign = "-"
			absMin = -absMin
		}
		label := fmt.Sprintf("UTC%s%02d:%02d", sign, absMin/60, absMin%60)
		return time.FixedZone(label, tzMinutes*60), "", nil
	}
	return time.UTC, "UTC", nil
}

func (o QueryOptions) resolvedLocation() *time.Location {
	if o.Location != nil {
		return o.Location
	}
	if o.TZName != "" || o.TZMinutes != 0 {
		if loc, _, err := ParseTimeLocation(o.TZName, o.TZMinutes); err == nil && loc != nil {
			return loc
		}
	}
	return time.UTC
}

func (o QueryOptions) normalizedScope() string {
	if s, err := ParseScope(o.Scope); err == nil {
		return s
	}
	return ScopeGenerate
}

func localMinuteStart(t time.Time, loc *time.Location) time.Time {
	local := t.In(loc)
	return local.Add(-time.Duration(local.Second())*time.Second - time.Duration(local.Nanosecond()))
}

func localHourStart(t time.Time, loc *time.Location) time.Time {
	local := t.In(loc)
	return local.Add(-time.Duration(local.Minute())*time.Minute - time.Duration(local.Second())*time.Second - time.Duration(local.Nanosecond()))
}

// calendarBucket computes the [startUnix, endUnix) UTC epoch bounds of the bucket
// containing t under granularity and loc. Calendar granularities ("minute", "hour",
// "day", "week", "month") respect IANA DST transitions (including repeated fall-back
// hours and 23h/25h days) and half-hour offsets, while omitted granularity falls back
// to fixed epoch quantization.
func calendarBucket(t time.Time, granularity string, loc *time.Location, defaultWidth uint64) (int64, int64) {
	if loc == nil {
		loc = time.UTC
	}
	switch granularity {
	case "minute":
		start := localMinuteStart(t, loc)
		end := start.Add(time.Minute)
		return start.UTC().Unix(), end.UTC().Unix()
	case "hour":
		start := localHourStart(t, loc)
		end := start.Add(time.Hour)
		return start.UTC().Unix(), end.UTC().Unix()
	case "day":
		local := t.In(loc)
		start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
		end := start.AddDate(0, 0, 1)
		return start.UTC().Unix(), end.UTC().Unix()
	case "week":
		local := t.In(loc)
		weekdayOffset := (int(local.Weekday()) + 6) % 7 // ISO Monday start
		start := time.Date(local.Year(), local.Month(), local.Day()-weekdayOffset, 0, 0, 0, 0, loc)
		end := start.AddDate(0, 0, 7)
		return start.UTC().Unix(), end.UTC().Unix()
	case "month":
		local := t.In(loc)
		start := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, loc)
		end := start.AddDate(0, 1, 0)
		return start.UTC().Unix(), end.UTC().Unix()
	default:
		if defaultWidth == 0 {
			defaultWidth = 3600
		}
		b := compactBucket(t.UTC().Unix(), defaultWidth)
		return b, b + int64(defaultWidth)
	}
}
