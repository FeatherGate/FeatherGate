package app

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Usage analytics (admin 使用统计). One scan of request_logs covers the selected range and the
// equally long period before it; rows are aggregated in Go, so any dimension can filter, group
// the table, or split the time series, and latencies use nearest-rank percentiles over observed
// samples. The log holds one row per request with at most a year retained, so nothing is
// pre-aggregated.

const (
	usageMaxBuckets = 1500
	usageMaxRows    = 500
	usageDefaultTop = 6
	usageMaxTop     = 12
	usageOtherValue = "__other__"
	usageAllValue   = "__all__"
	usageNoneValue  = "__none__"
)

// Dimensions, in the order options are reported. Each indexes usageRow.dims.
var usageDimensions = []string{"key", "model", "route", "provider", "source", "cost_type", "outcome", "endpoint", "delivery", "stream_outcome", "effort", "failure_kind"}

const (
	dimKey = iota
	dimModel
	dimRoute
	dimProvider
	dimSource
	dimCostType
	dimOutcome
	dimEndpoint
	dimDelivery
	dimStreamOutcome
	dimEffort
	dimFailureKind
	usageDimCount
)

// Metrics the client can rank a split series by or sort with. Non-additive ones rank by requests.
var usageMetrics = []string{"requests", "failures", "success_rate", "tokens", "input_tokens", "output_tokens", "cached_input_tokens",
	"reasoning_tokens", "cost", "savings", "duration_p50", "duration_p95", "duration_p99", "ttft_p50", "ttft_p95", "ttft_p99", "first_event_p95", "first_text_p95"}

type UsageQuery struct {
	From, To      time.Time
	EndExclusive  bool
	DistinctNames bool
	Bucket        string // auto, hour, day, week
	Group         string
	Group2        string
	Split         string
	Metric        string
	Top           int
	Filters       map[string]string
}

// Only route and provider use the missing-value marker. In distinct mode
// reserve one leading tilde for real names that would collide with it,
// including literal names such as "~__none__". Other strings pass unchanged.
func reservedReportName(name string) bool {
	return strings.HasSuffix(name, usageNoneValue) && strings.TrimLeft(name, "~") == usageNoneValue
}

func (q *UsageQuery) nameKey(name string) string {
	if name == "" {
		return usageNoneValue
	}
	if q.DistinctNames && reservedReportName(name) {
		return "~" + name
	}
	return name
}

func rawReportName(value string) string {
	if reservedReportName(value) {
		return strings.TrimPrefix(value, "~")
	}
	return value
}

func usageDimIndex(name string) int {
	return slices.Index(usageDimensions, name)
}

func usageQueryError(message string) *APIError {
	return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "invalid_usage_query", Message: message}
}

// ParseUsageQuery reads GET /admin/api/usage parameters. The default view is the last 30 days
// (Asia/Shanghai calendar days, today included) grouped by route.
func ParseUsageQuery(values url.Values, now time.Time, loc *time.Location) (UsageQuery, error) {
	local := now.In(loc)
	q := UsageQuery{
		To:      now,
		From:    time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -29),
		Bucket:  "auto",
		Group:   "route",
		Metric:  "requests",
		Top:     usageDefaultTop,
		Filters: map[string]string{},
	}
	exclusive, err := parseEndExclusive(values)
	if err != nil {
		return q, err
	}
	q.EndExclusive = exclusive
	q.DistinctNames, err = parseReportFlag(values, "distinct_names", "invalid_usage_query")
	if err != nil {
		return q, err
	}
	for name, target := range map[string]*time.Time{"from": &q.From, "to": &q.To} {
		if raw := values.Get(name); raw != "" {
			t, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return q, usageQueryError(name + " must be an RFC 3339 time")
			}
			*target = t
		}
	}
	if !q.From.Before(q.To) {
		return q, usageQueryError("from must be before to")
	}
	if raw := values.Get("bucket"); raw != "" {
		if !slices.Contains([]string{"auto", "hour", "day", "week"}, raw) {
			return q, usageQueryError("bucket must be auto, hour, day or week")
		}
		q.Bucket = raw
	}
	if raw := values.Get("group"); raw != "" {
		q.Group = raw
	}
	if usageDimIndex(q.Group) < 0 {
		return q, usageQueryError("unknown group dimension")
	}
	q.Group2, q.Split = values.Get("group2"), values.Get("split")
	if q.Group2 != "" && (usageDimIndex(q.Group2) < 0 || q.Group2 == q.Group) {
		return q, usageQueryError("group2 must be a different dimension")
	}
	if q.Split != "" && usageDimIndex(q.Split) < 0 {
		return q, usageQueryError("unknown split dimension")
	}
	if raw := values.Get("metric"); raw != "" {
		q.Metric = raw
	}
	if !slices.Contains(usageMetrics, q.Metric) {
		return q, usageQueryError("unknown metric")
	}
	if raw := values.Get("top"); raw != "" {
		top, err := strconv.Atoi(raw)
		if err != nil || top < 1 || top > usageMaxTop {
			return q, usageQueryError("top must be 1..12")
		}
		q.Top = top
	}
	for _, name := range usageDimensions {
		if value := values.Get(name); value != "" {
			q.Filters[name] = value
		}
	}
	return q, nil
}

type usageRow struct {
	started                        int64
	dims                           [usageDimCount]string
	keyID, routeID, providerID     int64
	success, finished              bool
	input, cached, written, output int64
	reasoning                      int64
	estimated                      bool
	cost                           int64
	costKnown                      bool
	breakdown                      *CostBreakdown
	savings                        int64
	duration                       int64
	ttft, firstEvent, firstText    sql.NullInt64
}

type usageAgg struct {
	requests, successes, failures, running, interrupted int64
	input, cached, written, output, reasoning           int64
	estimated                                           int64
	cost, priced, unpricedSuccesses, paid               int64
	breakdowns, savings                                 int64
	breakdown                                           CostBreakdown
	durations, ttfts, firstEvents, firstTexts           []int64
}

func (a *usageAgg) add(r *usageRow) {
	a.requests++
	switch r.dims[dimOutcome] {
	case "success":
		a.successes++
	case "failure":
		a.failures++
	case requestStateRunning:
		a.running++
	default:
		a.interrupted++
	}
	a.input += r.input
	a.cached += r.cached
	a.written += r.written
	a.output += r.output
	a.reasoning += r.reasoning
	if r.estimated {
		a.estimated++
	}
	if r.costKnown {
		a.cost += r.cost
		a.priced++
	} else if r.success {
		a.unpricedSuccesses++
	}
	if r.dims[dimCostType] == "paid" {
		a.paid++
	}
	if b := r.breakdown; b != nil {
		a.breakdowns++
		a.savings += r.savings
		a.addBreakdown(b)
	}
	if r.finished {
		a.durations = append(a.durations, r.duration)
	}
	for _, sample := range []struct {
		value sql.NullInt64
		into  *[]int64
	}{{r.ttft, &a.ttfts}, {r.firstEvent, &a.firstEvents}, {r.firstText, &a.firstTexts}} {
		if sample.value.Valid {
			*sample.into = append(*sample.into, sample.value.Int64)
		}
	}
}

func (a *usageAgg) addBreakdown(b *CostBreakdown) {
	a.breakdown.UncachedInputTokens += b.UncachedInputTokens
	a.breakdown.CachedInputTokens += b.CachedInputTokens
	a.breakdown.CacheWriteTokens += b.CacheWriteTokens
	a.breakdown.AudioInputTokens += b.AudioInputTokens
	a.breakdown.OutputTokens += b.OutputTokens
	a.breakdown.AudioDurationMS += b.AudioDurationMS
	a.breakdown.InputCostNano += b.InputCostNano
	a.breakdown.CachedInputCostNano += b.CachedInputCostNano
	a.breakdown.CacheWriteCostNano += b.CacheWriteCostNano
	a.breakdown.AudioInputCostNano += b.AudioInputCostNano
	a.breakdown.OutputCostNano += b.OutputCostNano
	a.breakdown.AudioDurationCostNano += b.AudioDurationCostNano
}

// nearestRank returns the p-th percentile (nearest rank) of samples, sorting them in place.
func nearestRank(samples []int64, p int) any {
	if len(samples) == 0 {
		return nil
	}
	if !slices.IsSorted(samples) {
		slices.Sort(samples)
	}
	rank := max(1, (len(samples)*p+99)/100)
	return samples[rank-1]
}

// metric is the ranking value of an aggregate. Ratios and latencies rank by request count.
func (a *usageAgg) metric(name string) int64 {
	switch name {
	case "cost":
		return a.cost
	case "savings":
		return a.savings
	case "failures":
		return a.failures
	case "tokens":
		return a.input + a.output
	case "input_tokens":
		return a.input
	case "output_tokens":
		return a.output
	case "cached_input_tokens":
		return a.cached
	case "reasoning_tokens":
		return a.reasoning
	default:
		return a.requests
	}
}

func (a *usageAgg) json() map[string]any {
	out := map[string]any{
		"requests": a.requests, "successes": a.successes, "failures": a.failures,
		"running": a.running, "interrupted": a.interrupted, "success_rate": nil,
		"input_tokens": a.input, "cached_input_tokens": a.cached, "cache_write_tokens": a.written,
		"output_tokens": a.output, "reasoning_tokens": a.reasoning, "total_tokens": a.input + a.output,
		"estimated_requests": a.estimated, "cost_nano": nil, "priced_requests": a.priced,
		"unpriced_successes": a.unpricedSuccesses, "paid_requests": a.paid,
		"savings_nano": nil, "cost_breakdown": nil,
		"duration_p50_ms": nearestRank(a.durations, 50), "duration_p95_ms": nearestRank(a.durations, 95), "duration_p99_ms": nearestRank(a.durations, 99),
		"ttft_p50_ms": nearestRank(a.ttfts, 50), "ttft_p95_ms": nearestRank(a.ttfts, 95), "ttft_p99_ms": nearestRank(a.ttfts, 99),
		"first_event_p50_ms": nearestRank(a.firstEvents, 50), "first_event_p95_ms": nearestRank(a.firstEvents, 95),
		"first_text_p50_ms": nearestRank(a.firstTexts, 50), "first_text_p95_ms": nearestRank(a.firstTexts, 95),
		"ttft_samples": len(a.ttfts), "first_event_samples": len(a.firstEvents), "first_text_samples": len(a.firstTexts),
	}
	// Running requests have no outcome yet; interrupted ones count as not completed.
	if finished := a.requests - a.running; finished > 0 {
		out["success_rate"] = float64(a.successes) / float64(finished)
	}
	if a.priced > 0 {
		out["cost_nano"] = a.cost
	}
	if a.breakdowns > 0 {
		out["savings_nano"] = a.savings
		b := a.breakdown
		out["cost_breakdown"] = map[string]any{
			"requests":                 a.breakdowns,
			"uncached_input_tokens":    b.UncachedInputTokens,
			"cached_input_tokens":      b.CachedInputTokens,
			"cache_write_tokens":       b.CacheWriteTokens,
			"audio_input_tokens":       b.AudioInputTokens,
			"output_tokens":            b.OutputTokens,
			"audio_duration_ms":        b.AudioDurationMS,
			"input_cost_nano":          b.InputCostNano,
			"cached_input_cost_nano":   b.CachedInputCostNano,
			"cache_write_cost_nano":    b.CacheWriteCostNano,
			"audio_input_cost_nano":    b.AudioInputCostNano,
			"output_cost_nano":         b.OutputCostNano,
			"audio_duration_cost_nano": b.AudioDurationCostNano,
		}
	}
	return out
}

func usageBucketStart(t time.Time, bucket string, loc *time.Location) time.Time {
	t = t.In(loc)
	switch bucket {
	case "hour":
		return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, loc)
	case "week":
		day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
		return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
	default:
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	}
}

// usageBucketStep is the bucket length. Asia/Shanghai has no DST, so buckets are uniform.
func usageBucketStep(bucket string) time.Duration {
	switch bucket {
	case "hour":
		return time.Hour
	case "week":
		return 7 * 24 * time.Hour
	default:
		return 24 * time.Hour
	}
}

func usageAutoBucket(span time.Duration) string {
	switch {
	case span <= 48*time.Hour:
		return "hour"
	case span <= 180*24*time.Hour:
		return "day"
	default:
		return "week"
	}
}

type usageOption struct {
	Value    string `json:"value"`
	Requests int64  `json:"requests"`
	ID       int64  `json:"id,omitempty"`
}

type usageRouteInfo struct {
	RouteID                    int64  `json:"route_id"`
	Provider                   string `json:"provider"`
	CostType                   string `json:"cost_type"`
	InputPriceNano             *int64 `json:"input_price_nano"`
	OutputPriceNano            *int64 `json:"output_price_nano"`
	CachedInputPriceNano       *int64 `json:"cached_input_price_nano"`
	CacheWritePriceNano        *int64 `json:"cache_write_price_nano"`
	AudioInputPriceNano        *int64 `json:"audio_input_price_nano"`
	AudioMinutePriceNano       *int64 `json:"audio_minute_price_nano"`
	LongContextThresholdTokens *int64 `json:"long_context_threshold_tokens"`
}

func usageEffort(raw string) string {
	if raw == "" || raw == "null" {
		return "unspecified"
	}
	var audit struct {
		EffectiveEffort string `json:"effective_effort"`
	}
	if json.Unmarshal([]byte(raw), &audit) != nil || audit.EffectiveEffort == "" {
		return "unspecified"
	}
	return audit.EffectiveEffort
}

// failure_kind refines failures while outcome retains its stable completion
// categories. Only the last dispatched attempt can explain all_routes_failed;
// a prior timeout followed by a different failure must not label the request.
func usageFailureKind(outcome, finalError, rawAttempts string) string {
	if outcome == "success" || outcome == requestStateRunning {
		return "none"
	}
	classify := func(code, stage string) string {
		switch code {
		case "upstream_failover_timeout", "upstream_header_timeout", "upstream_first_event_timeout", "upstream_first_progress_timeout":
			return "timeout_failover"
		case "upstream_max_duration_timeout", "upstream_total_timeout", "upstream_stream_total_timeout":
			return "timeout_max_duration"
		case "upstream_idle_timeout":
			return "timeout_idle"
		case "upstream_connect_timeout", "upstream_tls_timeout":
			return "timeout_connect"
		case "upstream_timeout":
			if stage == "connect" || stage == "tls" {
				return "timeout_connect"
			}
		case "downstream_closed", "downstream_deadline", "client_cancelled":
			return "client_cancelled"
		}
		return "other"
	}
	if kind := classify(finalError, ""); kind != "other" {
		return kind
	}
	if rawAttempts == "" || rawAttempts == "[]" || rawAttempts == "null" {
		return "other"
	}
	var attempts []struct {
		Status    string `json:"status"`
		Reasoning *struct {
			DispatchState string `json:"dispatch_state"`
		} `json:"reasoning"`
		Diagnostics *struct {
			ErrorCode    string                  `json:"error_code"`
			ErrorStage   string                  `json:"error_stage"`
			RequestError *RequestDiagnosticError `json:"request_error"`
		} `json:"diagnostics"`
	}
	if json.Unmarshal([]byte(rawAttempts), &attempts) != nil {
		return "other"
	}
	// A request can be cancelled or reach its deadline between attempts. That
	// request-level cause takes precedence over the preceding upstream failure.
	for i := len(attempts) - 1; i >= 0; i-- {
		if d := attempts[i].Diagnostics; d != nil && d.RequestError != nil {
			return classify(d.RequestError.Code, d.RequestError.Stage)
		}
	}
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if a.Status == "skipped" || (a.Reasoning != nil && a.Reasoning.DispatchState != "" && a.Reasoning.DispatchState != "dispatch_attempted") {
			continue
		}
		if d := a.Diagnostics; d != nil {
			if d.ErrorStage == "prepare" {
				continue
			}
			return classify(d.ErrorCode, d.ErrorStage)
		}
		return "other"
	}
	return "other"
}

func (db requestSnapshot) usageRows(ctx context.Context, previousMS, startMS, endMS int64, routes map[int64]Route, v *usageReport) error {
	query := `SELECT CASE WHEN l.success=0 AND l.final_error='' THEN l.id ELSE '' END,l.started_at,l.downstream_key_id,l.downstream_key_name,l.client_model,l.actual_route_id,l.actual_route_alias,
l.provider_id,l.provider_name,l.source,l.success,l.final_error,l.duration_ms,l.ttft_ms,l.input_tokens,l.cached_input_tokens,l.cache_write_tokens,
l.audio_input_tokens,l.audio_duration_ms,l.output_tokens,l.reasoning_tokens,l.usage_quality,l.cost_nano,t.endpoint,t.delivery_mode,t.stream_outcome,t.first_event_ms,t.first_visible_text_ms,l.reasoning_json,
CASE WHEN l.success=0 AND l.final_error<>'' THEN l.attempts_json END
FROM request_logs l LEFT JOIN request_telemetry t ON t.request_id=l.id WHERE l.started_at>=? AND l.started_at<?`
	args := []any{previousMS, endMS}
	// Current picker counts require every row. For the comparison period we
	// can prune cheap equality mismatches before reading JSON and telemetry.
	var prior []string
	for _, pair := range [][2]string{
		{"key", "l.downstream_key_name"}, {"model", "l.client_model"}, {"source", "l.source"},
		{"route", "l.actual_route_alias"}, {"provider", "l.provider_name"},
	} {
		if value := v.q.Filters[pair[0]]; value != "" && value != usageNoneValue {
			if v.q.DistinctNames && (pair[0] == "route" || pair[0] == "provider") {
				value = rawReportName(value)
			}
			prior = append(prior, pair[1]+"=?")
			args = append(args, value)
		}
	}
	if len(prior) > 0 {
		query += " AND ((" + strings.Join(prior, " AND ") + ") OR l.started_at>=?)"
		args = append(args, startMS)
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	// Reuse scan destinations. add consumes the row before the next Scan.
	var id, keyName, model, routeAlias, providerName, source, finalErr, quality string
	var success int
	var keyID, routeID, providerID, input, cached, written, audioInput, audioDuration, output, reasoning, cost sql.NullInt64
	var endpoint, delivery, outcome sql.NullString
	var reasoningJSON, attemptsJSON sql.NullString
	var r usageRow
	for rows.Next() {
		r = usageRow{}
		if err := rows.Scan(&id, &r.started, &keyID, &keyName, &model, &routeID, &routeAlias, &providerID, &providerName, &source, &success, &finalErr,
			&r.duration, &r.ttft, &input, &cached, &written, &audioInput, &audioDuration, &output, &reasoning, &quality, &cost, &endpoint, &delivery, &outcome,
			&r.firstEvent, &r.firstText, &reasoningJSON, &attemptsJSON); err != nil {
			return err
		}
		r.keyID, r.routeID, r.providerID = keyID.Int64, routeID.Int64, providerID.Int64
		r.input, r.cached, r.written = max(input.Int64, 0), max(cached.Int64, 0), max(written.Int64, 0)
		r.output, r.reasoning = max(output.Int64, 0), max(reasoning.Int64, 0)
		r.estimated = quality == "estimated"
		r.cost, r.costKnown = cost.Int64, cost.Valid
		r.success = success != 0
		r.dims[dimKey], r.dims[dimModel], r.dims[dimSource] = keyName, model, source
		r.dims[dimRoute], r.dims[dimProvider] = v.q.nameKey(routeAlias), v.q.nameKey(providerName)
		r.dims[dimEndpoint] = cmp.Or(endpoint.String, "unknown")
		r.dims[dimDelivery] = cmp.Or(delivery.String, "unknown")
		r.dims[dimStreamOutcome] = cmp.Or(outcome.String, "none")
		switch {
		case r.success:
			r.dims[dimOutcome], r.finished = "success", true
		case finalErr != "":
			r.dims[dimOutcome], r.finished = "failure", true
		default:
			r.dims[dimOutcome] = db.unfinishedRequestState(id)
		}
		r.dims[dimEffort] = usageEffort(reasoningJSON.String)
		r.dims[dimFailureKind] = usageFailureKind(r.dims[dimOutcome], finalErr, attemptsJSON.String)
		r.dims[dimCostType] = "none"
		route, found := routes[r.routeID]
		if found && r.routeID > 0 {
			r.dims[dimCostType] = cmp.Or(route.CostType, "unknown")
		}
		previous := r.started < startMS
		if !v.match(&r, previous) {
			continue
		}
		if found && r.routeID > 0 {
			// The stored cost is what was billed. Its split into input, cache, audio and output parts,
			// and what the cache saved, are recomputed with the route's current prices.
			if r.costKnown && ((input.Valid && output.Valid) || audioDuration.Valid) {
				usage := Usage{Quality: quality}
				if input.Valid && output.Valid {
					usage.InputTokens = &r.input
					usage.OutputTokens = &r.output
					usage.CachedInputTokens = &r.cached
					usage.CacheWriteTokens = &r.written
					if audioInput.Valid {
						audio := max(audioInput.Int64, 0)
						usage.AudioInputTokens = &audio
					}
				}
				if audioDuration.Valid {
					ms := max(audioDuration.Int64, 0)
					usage.AudioDurationMS = &ms
				}
				if b := computeCostBreakdown(route, usage); b != nil {
					r.breakdown = b
					usage.CachedInputTokens = nil
					if full := computeCostBreakdown(route, usage); full != nil {
						r.savings = full.total() - b.total()
					}
				}
			}
		}
		v.add(&r, previous)
	}
	return rows.Err()
}

func (q UsageQuery) matches(r *usageRow) bool {
	for name, value := range q.Filters {
		if r.dims[usageDimIndex(name)] != value {
			return false
		}
	}
	return true
}

// UsageAnalytics answers one 使用统计 view: totals for the range and the period before it,
// a bucketed series (optionally split by a dimension, top N plus "other"), a table grouped
// by one or two dimensions, the values each dimension takes in the range, and current route prices.
func (s *Store) UsageAnalytics(ctx context.Context, q UsageQuery) (map[string]any, error) {
	var report *usageReport
	err := s.withRequestSnapshot(ctx, func(db requestSnapshot) error {
		var err error
		report, err = s.readUsageReport(ctx, db, q)
		return err
	})
	if err != nil {
		return nil, err
	}
	return report.result(ctx)
}

func (s *Store) readUsageReport(ctx context.Context, db requestSnapshot, q UsageQuery) (*usageReport, error) {
	var earliest sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT min(started_at) FROM request_logs`).Scan(&earliest); err != nil {
		return nil, err
	}
	// "All time" and other ranges reaching before the first request start at that request.
	if earliest.Valid {
		if first := time.UnixMilli(earliest.Int64); q.From.Before(first) && first.Before(q.To) {
			q.From = usageBucketStart(first, "day", s.shanghai)
		}
	}
	bucket := q.Bucket
	if bucket == "auto" || bucket == "" {
		bucket = usageAutoBucket(q.To.Sub(q.From))
	}
	step := usageBucketStep(bucket)
	firstBucket := usageBucketStart(q.From, bucket, s.shanghai)
	// All SQL ranges use an exclusive end. Keep the last instant in the
	// chart as well, including a boundary millisecond for legacy callers.
	endMS := q.To.UnixMilli() + 1
	if q.EndExclusive {
		endMS = ceilUnixMilli(q.To)
	}
	count := int(time.UnixMilli(endMS-1).Sub(firstBucket)/step) + 1
	// Older callers could request exactly 1500 full buckets including the
	// endpoint. Keep accepting this single extra boundary instant.
	legacyBoundary := !q.EndExclusive && q.To.Equal(firstBucket.Add(usageMaxBuckets*step))
	if count > usageMaxBuckets && !legacyBoundary {
		return nil, usageQueryError("too many buckets for this range; choose a coarser bucket")
	}
	previousFrom := q.From.Add(-q.To.Sub(q.From))
	previousMS, startMS := previousFrom.UnixMilli(), q.From.UnixMilli()
	if q.EndExclusive {
		previousMS, startMS = ceilUnixMilli(previousFrom), ceilUnixMilli(q.From)
	}

	routeList, err := listRoutesFromDB(ctx, db, false)
	if err != nil {
		return nil, err
	}
	routes := make(map[int64]Route, len(routeList))
	report := newUsageReport(q, bucket, firstBucket, previousFrom, step, count)
	for _, route := range routeList {
		routes[route.ID] = route
		info := usageRouteInfo{RouteID: route.ID, Provider: route.ProviderName, CostType: route.CostType,
			InputPriceNano: route.InputPriceNano, OutputPriceNano: route.OutputPriceNano}
		if p := route.Pricing; p != nil {
			info.CachedInputPriceNano, info.CacheWritePriceNano, info.AudioInputPriceNano, info.AudioMinutePriceNano, info.LongContextThresholdTokens =
				p.CachedInputPriceNano, p.CacheWritePriceNano, p.AudioInputPriceNano, p.AudioMinutePriceNano, p.LongContextThresholdTokens
		}
		report.routeInfo[q.nameKey(route.Alias)] = info
	}

	return report, db.usageRows(ctx, previousMS, startMS, endMS, routes, report)
}
