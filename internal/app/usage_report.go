package app

import (
	"cmp"
	"context"
	"slices"
	"time"
)

// Each matching request contributes immediately to totals, a table group and
// one non-empty chart point. Only the measured latency samples need exact
// per-request storage for nearest-rank percentiles.
type usageKey [2]string
type usagePoints map[int]*usageAgg

type usageReport struct {
	q                    UsageQuery
	bucket               string
	starts               []time.Time
	folds                map[int][2]int64
	previousFrom         time.Time
	group, second, split int
	options              [usageDimCount]map[string]*usageOption
	routeInfo            map[string]usageRouteInfo
	totals, previous     usageAgg
	groups, prior        map[usageKey]*usageAgg
	series               map[string]usagePoints
}

func newUsageReport(q UsageQuery, bucket string, starts []time.Time, previousFrom time.Time) *usageReport {
	report := &usageReport{
		q: q, bucket: bucket, starts: starts, previousFrom: previousFrom,
		group: usageDimIndex(q.Group), second: usageDimIndex(q.Group2), split: usageDimIndex(q.Split),
		groups: make(map[usageKey]*usageAgg), prior: make(map[usageKey]*usageAgg),
		series: make(map[string]usagePoints), routeInfo: make(map[string]usageRouteInfo),
	}
	if bucket != "hour" {
		for i, start := range starts {
			if back, again := midnightFold(start); i > 0 && !back.IsZero() {
				if report.folds == nil {
					report.folds = make(map[int][2]int64)
				}
				report.folds[i] = [2]int64{back.UnixMilli(), again.UnixMilli()}
			}
		}
	}
	for i := range report.options {
		report.options[i] = make(map[string]*usageOption)
	}
	if report.split < 0 {
		report.series[usageAllValue] = make(usagePoints)
	}
	return report
}

// Picker counts deliberately cover the current range before any filters.
// An excluded row never needs pricing, exact latency samples or group storage.
func (v *usageReport) match(r *usageRow, previous bool) bool {
	if !previous {
		ids := [usageDimCount]int64{dimKey: r.keyID, dimRoute: r.routeID, dimProvider: r.providerID}
		for i, value := range r.dims {
			option := v.options[i][value]
			if option == nil {
				option = &usageOption{Value: value}
				v.options[i][value] = option
			}
			option.Requests++
			if ids[i] > 0 {
				option.ID = ids[i]
			}
		}
	}
	return v.q.matches(r)
}

func (v *usageReport) add(r *usageRow, previous bool) {
	key := usageKey{r.dims[v.group], ""}
	if v.second >= 0 {
		key[1] = r.dims[v.second]
	}
	groups := v.groups
	if previous {
		v.previous.add(r)
		groups = v.prior
	} else {
		v.totals.add(r)
		name := usageAllValue
		if v.split >= 0 {
			name = r.dims[v.split]
		}
		points := v.series[name]
		if points == nil {
			points = make(usagePoints)
			v.series[name] = points
		}
		index, exact := slices.BinarySearchFunc(v.starts, r.started, func(start time.Time, ms int64) int {
			return cmp.Compare(start.UnixMilli(), ms)
		})
		if !exact && index > 0 {
			index--
		}
		if fold, ok := v.folds[index]; ok && r.started >= fold[0] && r.started < fold[1] {
			index--
		}
		if points[index] == nil {
			points[index] = &usageAgg{}
		}
		points[index].add(r)
	}
	if groups[key] == nil {
		groups[key] = &usageAgg{}
	}
	groups[key].add(r)
}

// Merge raw sums and samples rather than averages or already-computed
// percentiles. The "other" series has exactly the same semantics as a group.
func (a *usageAgg) merge(b *usageAgg) {
	a.requests += b.requests
	a.successes += b.successes
	a.failures += b.failures
	a.running += b.running
	a.interrupted += b.interrupted
	a.input += b.input
	a.cached += b.cached
	a.written += b.written
	a.output += b.output
	a.reasoning += b.reasoning
	a.estimated += b.estimated
	a.cost += b.cost
	a.priced += b.priced
	a.unpricedSuccesses += b.unpricedSuccesses
	a.paid += b.paid
	a.breakdowns += b.breakdowns
	a.savings += b.savings
	a.addBreakdown(&b.breakdown)
	a.durations = append(a.durations, b.durations...)
	a.ttfts = append(a.ttfts, b.ttfts...)
	a.firstEvents = append(a.firstEvents, b.firstEvents...)
	a.firstTexts = append(a.firstTexts, b.firstTexts...)
}

// Sorting, merging the tail and formatting take place after the connection
// and its WAL snapshot have been released.
func (v *usageReport) result(ctx context.Context) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q := v.q
	keys := make([]usageKey, 0, len(v.groups))
	for key := range v.groups {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b usageKey) int {
		return cmp.Or(cmp.Compare(v.groups[b].metric(q.Metric), v.groups[a].metric(q.Metric)),
			cmp.Compare(v.groups[b].requests, v.groups[a].requests), cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	})
	truncated := len(keys) > usageMaxRows
	if truncated {
		keys = keys[:usageMaxRows]
	}
	tableRows := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		item := v.groups[key].json()
		item["group"] = key[0]
		if v.second >= 0 {
			item["group2"] = key[1]
		}
		if prior := v.prior[key]; prior != nil {
			item["previous"] = prior.json()
		}
		tableRows = append(tableRows, item)
	}

	seriesGroups, err := v.rankedSeries(ctx)
	if err != nil {
		return nil, err
	}
	buckets := make([]map[string]any, len(v.starts))
	for i := range buckets {
		buckets[i] = map[string]any{"start": v.starts[i]}
	}
	optionOut := make(map[string][]usageOption, usageDimCount)
	for i, name := range usageDimensions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		list := make([]usageOption, 0, len(v.options[i]))
		for _, option := range v.options[i] {
			list = append(list, *option)
		}
		slices.SortFunc(list, func(a, b usageOption) int {
			return cmp.Or(cmp.Compare(b.Requests, a.Requests), cmp.Compare(a.Value, b.Value))
		})
		optionOut[name] = list
	}
	return map[string]any{
		"range":  map[string]any{"from": q.From, "to": q.To, "bucket": v.bucket, "timezone": v.starts[0].Location().String(), "previous_from": v.previousFrom, "previous_to": q.From},
		"query":  map[string]any{"group": q.Group, "group2": q.Group2, "split": q.Split, "metric": q.Metric, "top": q.Top, "filters": q.Filters},
		"totals": v.totals.json(), "previous": v.previous.json(),
		"series": map[string]any{"split": q.Split, "buckets": buckets, "groups": seriesGroups},
		"rows":   tableRows, "rows_truncated": truncated,
		"options": optionOut, "routes": v.routeInfo,
	}, nil
}

func (v *usageReport) rankedSeries(ctx context.Context) ([]map[string]any, error) {
	type line struct {
		value  string
		score  int64
		points usagePoints
		other  bool
	}
	ranked := make([]line, 0, len(v.series))
	for value, points := range v.series {
		var score int64
		for _, p := range points {
			score += p.metric(v.q.Metric)
		}
		ranked = append(ranked, line{value: value, score: score, points: points})
	}
	slices.SortFunc(ranked, func(a, b line) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.value, b.value))
	})
	if top := v.q.Top; v.split >= 0 && len(ranked) > top {
		other := line{value: usageOtherValue, points: make(usagePoints), other: true}
		for _, l := range ranked[top:] {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			for i, src := range l.points {
				if dst := other.points[i]; dst != nil {
					dst.merge(src)
				} else {
					other.points[i] = src
				}
			}
		}
		ranked = append(ranked[:top], other)
	}
	out := make([]map[string]any, 0, len(ranked))
	for _, l := range ranked {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pts := make([]map[string]any, len(v.starts))
		for i := range pts {
			p := l.points[i]
			if p == nil {
				p = &usageAgg{}
			}
			pts[i] = p.json()
		}
		item := map[string]any{"value": l.value, "points": pts}
		// A real key or model may be named exactly like a synthetic bucket.
		if l.value == usageOtherValue {
			item["other"] = l.other
		}
		out = append(out, item)
	}
	return out, nil
}
