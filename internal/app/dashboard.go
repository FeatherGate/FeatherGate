package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

func (s *Store) Dashboard(ctx context.Context) (map[string]any, error) {
	return s.dashboardAt(ctx, time.Now())
}

func (s *Store) dashboardAt(ctx context.Context, now time.Time) (map[string]any, error) {
	return s.dashboardIn(ctx, now.In(s.shanghai))
}

func (s *Store) dashboardIn(ctx context.Context, now time.Time) (map[string]any, error) {
	today := reportDay(now, 0)
	since := reportDay(now, -6)
	end := reportDay(now, 1)
	out := map[string]any{"timezone": now.Location().String()}
	// The numerator, denominator and chart must see the same rows, even if a
	// reservation or completion commits while we read the dashboard.
	err := s.withRequestSnapshot(ctx, func(db requestSnapshot) error {
		if err := db.dashboardTraffic(ctx, today, end, out); err != nil {
			return err
		}
		if err := dashboardRankings(ctx, db, since, end, out); err != nil {
			return err
		}
		recent, err := db.listRequestLogs(ctx, LogFilter{Limit: 10})
		if err != nil {
			return err
		}
		out["recent"] = recent
		return nil
	})
	if err != nil {
		return nil, err
	}
	for name, q := range map[string]string{
		"provider_count": "SELECT count(*) FROM providers",
		"route_count":    "SELECT count(*) FROM routes WHERE enabled=1",
		"group_count":    "SELECT count(*) FROM model_groups WHERE enabled=1",
		"key_count":      "SELECT count(*) FROM downstream_keys WHERE enabled=1",
	} {
		var n int
		if err := s.db.QueryRowContext(ctx, q).Scan(&n); err != nil {
			return nil, err
		}
		out[name] = n
	}
	return out, nil
}

// Keep indexed scans for the normal contiguous window. When a historical
// midnight fold crosses an outer boundary, exclude or restore that segment.
// Only fixed SQL fragments are selected here. All instants are parameters.
func dashboardWindow(start, end time.Time) (string, []any) {
	const span = "(started_at>=? AND started_at<?)"
	args := []any{start.UnixMilli(), end.UnixMilli()}
	if back, again := midnightFold(start); !back.IsZero() {
		return "(" + span + " AND NOT " + span + ")", append(args, back.UnixMilli(), again.UnixMilli())
	}
	if back, again := midnightFold(end); !back.IsZero() {
		return "(" + span + " OR " + span + ")", append(args, back.UnixMilli(), again.UnixMilli())
	}
	return span, args
}

func (db requestSnapshot) dashboardTraffic(ctx context.Context, today, end time.Time, out map[string]any) error {
	// Check only active IDs, including those from before midnight. A handler
	// awaiting EndRequest may already have persisted its final status.
	ids, err := json.Marshal(db.inflightIDs())
	if err != nil {
		return err
	}
	window, args := dashboardWindow(today, end)
	var running, todayRunning int
	if err := db.QueryRowContext(ctx, `
		SELECT count(*), count(*) FILTER (WHERE `+window+`)
		FROM request_logs WHERE id IN (SELECT value FROM json_each(?))
		AND success=0 AND final_error=''`, append(args, string(ids))...).Scan(&running, &todayRunning); err != nil {
		return err
	}

	var requests, successes, unknownCosts int
	var input, output int64
	var cost sql.NullInt64
	if err := db.QueryRowContext(ctx, `
		SELECT count(*), count(*) FILTER (WHERE success=1),
		       coalesce(sum(input_tokens),0), coalesce(sum(output_tokens),0), sum(cost_nano),
		       count(*) FILTER (WHERE success=1 AND cost_nano IS NULL)
		FROM request_logs WHERE `+window, args...).
		Scan(&requests, &successes, &input, &output, &cost, &unknownCosts); err != nil {
		return err
	}
	out["today_requests"] = requests
	out["today_input_tokens"] = input
	out["today_output_tokens"] = output
	out["unknown_cost_requests"] = unknownCosts
	out["today_cost_nano"] = nil
	if cost.Valid {
		out["today_cost_nano"] = cost.Int64
	}
	// Interrupted rows count as incomplete. Only live requests are pending.
	finished := requests - todayRunning
	out["running"] = running
	out["today_running"] = todayRunning
	out["today_finished"] = finished
	out["today_successes"] = successes
	out["today_incomplete"] = finished - successes
	out["today_success_rate"] = nil
	if finished > 0 {
		out["today_success_rate"] = float64(successes) / float64(finished)
	}

	// Use adjacent local midnights for indexed range scans. Empty days keep
	// their place, and today's bar reuses the card's totals.
	days := make([]map[string]any, 7)
	for i := range days {
		day := reportDay(today, i-6)
		var n, in, outputTokens int64
		if i == 6 {
			n, in, outputTokens = int64(requests), input, output
		} else {
			window, args := dashboardWindow(day, reportDay(today, i-5))
			if err := db.QueryRowContext(ctx, `
				SELECT count(*), coalesce(sum(input_tokens),0), coalesce(sum(output_tokens),0)
				FROM request_logs WHERE `+window, args...).Scan(&n, &in, &outputTokens); err != nil {
				return err
			}
		}
		days[i] = map[string]any{"day": day.Format(time.DateOnly), "requests": n, "input_tokens": in, "output_tokens": outputTokens}
	}
	out["days"] = days
	return nil
}

func dashboardRankings(ctx context.Context, db configDB, since, end time.Time, out map[string]any) error {
	window, args := dashboardWindow(since, end)
	// Group by identity even if the client model changed. The window sum
	// covers all group calls before LIMIT, excluding direct route calls.
	groups, err := db.QueryContext(ctx, `
		SELECT g.name, count(*) AS calls, sum(count(*)) OVER ()
		FROM request_logs l JOIN model_groups g ON g.id=l.model_group_id
		WHERE `+window+`
		GROUP BY g.id ORDER BY calls DESC, g.id LIMIT 20`, args...)
	if err != nil {
		return err
	}
	defer groups.Close()
	groupShare := []map[string]any{}
	var total int64
	for groups.Next() {
		var label string
		var value int64
		if err := groups.Scan(&label, &value, &total); err != nil {
			return err
		}
		groupShare = append(groupShare, map[string]any{"label": label, "value": value})
	}
	if err := groups.Err(); err != nil {
		return err
	}
	out["group_total"] = total
	out["group_share"] = groupShare

	routes, err := db.QueryContext(ctx, `
		SELECT actual_route_alias, count(*) AS calls
		FROM request_logs WHERE `+window+` AND actual_route_alias<>''
		GROUP BY actual_route_id, actual_route_alias ORDER BY calls DESC, actual_route_alias, actual_route_id LIMIT 20`, args...)
	if err != nil {
		return err
	}
	defer routes.Close()
	routeUsage := []map[string]any{}
	for routes.Next() {
		var label string
		var value int64
		if err := routes.Scan(&label, &value); err != nil {
			return err
		}
		routeUsage = append(routeUsage, map[string]any{"label": label, "value": value})
	}
	if err := routes.Err(); err != nil {
		return err
	}
	out["route_usage"] = routeUsage
	return nil
}
