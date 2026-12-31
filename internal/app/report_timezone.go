package app

import (
	"net/http"
	"net/url"
	"regexp"
	"time"
)

// IANA identifiers start with a capitalized area or alias. Keep host-specific
// files (localtime, posixrules, right/..., etc.) and paths out of LoadLocation.
var (
	reportZoneName = regexp.MustCompile(`^[A-Z][A-Za-z0-9_+-]*(/[A-Za-z][A-Za-z0-9_+-]*){0,2}$`)
	reportOffset   = regexp.MustCompile(`^[+-]([01][0-9]|2[0-3]):[0-5][0-9]$`)
)

// URL.Query silently drops a malformed parameter, which could turn an
// explicit timezone request into a legacy Shanghai report.
func reportParams(r *http.Request, code string) (url.Values, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: code, Message: "invalid report query encoding"}
	}
	return values, nil
}

// A nil location means a legacy request with no timezone parameter.
func parseReportZone(values url.Values, code string) (*time.Location, error) {
	names, ok := values["timezone"]
	if !ok {
		return nil, nil
	}
	if len(names) == 1 {
		name := names[0]
		switch {
		case reportOffset.MatchString(name):
			t, _ := time.Parse("-07:00", name)
			_, offset := t.Zone()
			return time.FixedZone(name, offset), nil
		case len(name) <= 80 && name != "Local" && reportZoneName.MatchString(name):
			if loc, err := time.LoadLocation(name); err == nil {
				return loc, nil
			}
		}
	}
	return nil, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: code,
		Message: "timezone must be one IANA time zone or a fixed offset (±HH:MM)"}
}

// Resolve midnight with the earliest applicable offset. time.Date alone can
// pick the second midnight of a fold or the previous date during a gap.
// A skipped midnight starts at the transition instead (e.g. São Paulo).
func reportDay(t time.Time, delta int) time.Time {
	y, m, d := t.Date()
	wall := time.Date(y, m, d+delta, 0, 0, 0, 0, time.UTC)
	loc := t.Location()
	// No supported UTC offset spans 24 hours. Walk the zone intervals
	// starting just before the earliest possible instant of this day.
	start := wall.Add(-24 * time.Hour).In(loc)
	for {
		_, offset := start.Zone()
		midnight := wall.Add(-time.Duration(offset) * time.Second).In(loc)
		if midnight.Before(start) {
			return start
		}
		_, end := start.ZoneBounds()
		// end belongs to the next interval. A clock may roll back from
		// midnight to 23:00 of the same day (e.g. Santiago).
		if !end.After(start) || midnight.Before(end) {
			return midnight
		}
		start = end
	}
}

// Some historical rollbacks happened just AFTER midnight (St John's,
// 2010-11-07 00:01). The interval between the rollback and the second
// midnight still belongs to the preceding calendar day.
func midnightFold(day time.Time) (time.Time, time.Time) {
	_, back := day.ZoneBounds()
	if back.After(day) && back.Sub(day) < 24*time.Hour {
		y, m, d := day.Date()
		_, offset := back.Zone()
		again := time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Add(-time.Duration(offset) * time.Second)
		if again.After(back) {
			return back, again
		}
	}
	return time.Time{}, time.Time{}
}

// Subtract the local minutes, not a UTC truncation or a reconstructed wall
// time. This preserves both occurrences of a repeated hour. A transition in
// the middle of an hour (Lord Howe) starts a new partial bucket.
func reportHour(t time.Time, next bool) time.Time {
	elapsed := time.Duration(t.Minute())*time.Minute + time.Duration(t.Second())*time.Second + time.Duration(t.Nanosecond())
	hour := t.Add(-elapsed)
	start, end := t.ZoneBounds()
	if next {
		hour = hour.Add(time.Hour)
		if end.After(t) && end.Before(hour) {
			return end
		}
	} else if !start.IsZero() && start.After(hour) {
		return start
	}
	return hour
}

// Actual starts, including the first partial bucket. Daily and Monday-based
// weekly buckets need not span a fixed number of hours.
func usageBucketStarts(q UsageQuery, bucket string, loc *time.Location, endMS int64) ([]time.Time, error) {
	at := usageBucketStart(q.From, bucket, loc)
	if bucket != "hour" {
		// The range can begin in the first minute of a date, then revisit
		// yesterday. Include its bucket without widening the SQL range.
		if back, again := midnightFold(at); !back.IsZero() && back.UnixMilli() < endMS && q.From.Before(again) {
			at = usageBucketStart(back, bucket, loc)
		}
	}
	var starts []time.Time
	for at.UnixMilli() < endMS {
		// A query entirely within a rollback can see yesterday only.
		// The next date's first midnight predates the query in that case.
		if len(starts) > 0 && at.Before(q.From) {
			if back, again := midnightFold(at); !back.IsZero() && !q.From.Before(back) && endMS <= again.UnixMilli() {
				break
			}
		}
		// Inclusive legacy requests can include exactly one extra boundary instant.
		if len(starts) >= usageMaxBuckets && (q.EndExclusive || !q.To.Equal(at)) {
			return nil, usageQueryError("too many buckets for this range; choose a coarser bucket")
		}
		starts = append(starts, at)
		switch bucket {
		case "hour":
			at = reportHour(at, true)
		case "week":
			at = reportDay(at, 7-(int(at.Weekday())+6)%7)
		default:
			at = reportDay(at, 1)
		}
		if !at.After(starts[len(starts)-1]) {
			return nil, usageQueryError("invalid time bucket boundary")
		}
	}
	if len(starts) == 0 {
		return nil, usageQueryError("from must be before to")
	}
	return starts, nil
}
