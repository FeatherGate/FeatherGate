package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// RoutePricing holds the price dimensions beyond the standard input/output
// rates. Token prices are nano USD per one million tokens; AudioMinutePriceNano
// is nano USD per minute of audio. Multipliers are thousandths and apply to
// the whole request once its input exceeds the threshold, matching how the
// official price tables state long-context rates.
type RoutePricing struct {
	CachedInputPriceNano             *int64 `json:"cached_input_price_nano,omitempty"`
	CacheWritePriceNano              *int64 `json:"cache_write_price_nano,omitempty"`
	AudioInputPriceNano              *int64 `json:"audio_input_price_nano,omitempty"`
	AudioMinutePriceNano             *int64 `json:"audio_minute_price_nano,omitempty"`
	LongContextThresholdTokens       *int64 `json:"long_context_threshold_tokens,omitempty"`
	LongContextInputMultiplierMilli  *int64 `json:"long_context_input_multiplier_milli,omitempty"`
	LongContextOutputMultiplierMilli *int64 `json:"long_context_output_multiplier_milli,omitempty"`
}

const (
	maxPriceNano           = int64(1_000_000_000_000) // $1000 per 1M tokens (or per minute)
	maxPriceMultiplier     = int64(100_000)           // 100x
	maxStoredUsageRawBytes = 4096
)

func (p *RoutePricing) empty() bool {
	return p == nil || (p.CachedInputPriceNano == nil && p.CacheWritePriceNano == nil &&
		p.AudioInputPriceNano == nil && p.AudioMinutePriceNano == nil &&
		p.LongContextThresholdTokens == nil && p.LongContextInputMultiplierMilli == nil && p.LongContextOutputMultiplierMilli == nil)
}

func validateRoutePricing(p *RoutePricing) error {
	if p.empty() {
		return nil
	}
	for _, price := range []*int64{p.CachedInputPriceNano, p.CacheWritePriceNano, p.AudioInputPriceNano, p.AudioMinutePriceNano} {
		if price != nil && (*price < 0 || *price > maxPriceNano) {
			return errors.New("pricing prices must be 0..1000000000000 nano USD per million tokens")
		}
	}
	if p.LongContextThresholdTokens != nil && (*p.LongContextThresholdTokens <= 0 || *p.LongContextThresholdTokens > maxModelTokenLimit) {
		return fmt.Errorf("pricing long_context_threshold_tokens must be 1..%d", maxModelTokenLimit)
	}
	for _, multiplier := range []*int64{p.LongContextInputMultiplierMilli, p.LongContextOutputMultiplierMilli} {
		if multiplier == nil {
			continue
		}
		if *multiplier < 1 || *multiplier > maxPriceMultiplier {
			return errors.New("pricing long-context multipliers must be 1..100000 thousandths")
		}
		if p.LongContextThresholdTokens == nil {
			return errors.New("pricing long-context multipliers require long_context_threshold_tokens")
		}
	}
	return nil
}

// marshalRoutePricing stores an absent or empty document as NULL.
func marshalRoutePricing(p *RoutePricing) any {
	if p.empty() {
		return nil
	}
	encoded, _ := json.Marshal(p)
	return string(encoded)
}

func scanRoutePricing(raw sql.NullString) *RoutePricing {
	if !raw.Valid || raw.String == "" {
		return nil
	}
	var p RoutePricing
	if json.Unmarshal([]byte(raw.String), &p) != nil || p.empty() {
		return nil
	}
	return &p
}

// CostBreakdown reports how one request was priced. Costs are nano USD after
// the long-context multiplier.
type CostBreakdown struct {
	UncachedInputTokens   int64 `json:"uncached_input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteTokens      int64 `json:"cache_write_tokens"`
	AudioInputTokens      int64 `json:"audio_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	AudioDurationMS       int64 `json:"audio_duration_ms"`
	InputCostNano         int64 `json:"input_cost_nano"`
	CachedInputCostNano   int64 `json:"cached_input_cost_nano"`
	CacheWriteCostNano    int64 `json:"cache_write_cost_nano"`
	AudioInputCostNano    int64 `json:"audio_input_cost_nano"`
	OutputCostNano        int64 `json:"output_cost_nano"`
	AudioDurationCostNano int64 `json:"audio_duration_cost_nano"`
	LongContext           bool  `json:"long_context"`
}

func (b CostBreakdown) total() int64 {
	return b.InputCostNano + b.CachedInputCostNano + b.CacheWriteCostNano + b.AudioInputCostNano + b.OutputCostNano + b.AudioDurationCostNano
}

// durationCostNano computes floor(ms * pricePerMinuteNano / 60000) without
// int64 overflow for durations up to years and prices up to maxPriceNano.
func durationCostNano(ms, pricePerMinuteNano int64) int64 {
	if ms <= 0 || pricePerMinuteNano <= 0 {
		return 0
	}
	return (ms/60_000)*pricePerMinuteNano + (ms%60_000)*pricePerMinuteNano/60_000
}

// computeCostBreakdown prices real usage on a paid route. The upstream's input
// total includes cache hits, cache writes and audio input tokens, so those are
// carved out of it and billed at their own rates; a missing rate falls back to
// the input price. Duration-billed usage requires AudioMinutePriceNano.
// Estimated usage is never priced: an invented token count is not a bill.
func computeCostBreakdown(r Route, u Usage) *CostBreakdown {
	if r.CostType != "paid" || u.Quality == "estimated" {
		return nil
	}
	hasDuration := u.AudioDurationMS != nil
	hasTokens := u.InputTokens != nil && u.OutputTokens != nil
	if !hasDuration && !hasTokens {
		return nil
	}
	var b CostBreakdown
	if hasDuration {
		if r.Pricing == nil || r.Pricing.AudioMinutePriceNano == nil {
			return nil
		}
		b.AudioDurationMS = max(*u.AudioDurationMS, 0)
		b.AudioDurationCostNano = durationCostNano(b.AudioDurationMS, *r.Pricing.AudioMinutePriceNano)
	}
	if hasTokens {
		if r.InputPriceNano == nil || r.OutputPriceNano == nil {
			return nil
		}
		input, output := max(*u.InputTokens, 0), max(*u.OutputTokens, 0)
		cached := clampTokens(u.CachedInputTokens, input)
		written := clampTokens(u.CacheWriteTokens, input-cached)
		audio := clampTokens(u.AudioInputTokens, input-cached-written)
		b.UncachedInputTokens = input - cached - written - audio
		b.CachedInputTokens = cached
		b.CacheWriteTokens = written
		b.AudioInputTokens = audio
		b.OutputTokens = output
		cachedPrice, writePrice, audioPrice := *r.InputPriceNano, *r.InputPriceNano, *r.InputPriceNano
		inputMultiplier, outputMultiplier := int64(1000), int64(1000)
		if p := r.Pricing; p != nil {
			if p.CachedInputPriceNano != nil {
				cachedPrice = *p.CachedInputPriceNano
			}
			if p.CacheWritePriceNano != nil {
				writePrice = *p.CacheWritePriceNano
			}
			if p.AudioInputPriceNano != nil {
				audioPrice = *p.AudioInputPriceNano
			}
			if p.LongContextThresholdTokens != nil && input > *p.LongContextThresholdTokens {
				b.LongContext = true
				if p.LongContextInputMultiplierMilli != nil {
					inputMultiplier = *p.LongContextInputMultiplierMilli
				}
				if p.LongContextOutputMultiplierMilli != nil {
					outputMultiplier = *p.LongContextOutputMultiplierMilli
				}
			}
		}
		// Divide before applying the multiplier so the product stays inside int64.
		price := func(tokens, perMillion, multiplier int64) int64 {
			return tokens * perMillion / 1_000_000 * multiplier / 1000
		}
		b.InputCostNano = price(b.UncachedInputTokens, *r.InputPriceNano, inputMultiplier)
		b.CachedInputCostNano = price(cached, cachedPrice, inputMultiplier)
		b.CacheWriteCostNano = price(written, writePrice, inputMultiplier)
		b.AudioInputCostNano = price(audio, audioPrice, inputMultiplier)
		b.OutputCostNano = price(output, *r.OutputPriceNano, outputMultiplier)
	}
	return &b
}

func clampTokens(value *int64, limit int64) int64 {
	if value == nil || *value <= 0 {
		return 0
	}
	return min(*value, max(limit, 0))
}

// ComputeCost returns nil when the cost is unknown; a free route costs zero.
func ComputeCost(r Route, u Usage) *int64 {
	if r.CostType == "free" {
		v := int64(0)
		return &v
	}
	b := computeCostBreakdown(r, u)
	if b == nil {
		return nil
	}
	v := b.total()
	return &v
}

// storedUsageDetail is the usage_json column: the upstream usage object kept
// verbatim so a request can be re-priced after a price table changes.
type storedUsageDetail struct {
	ServiceTier string          `json:"service_tier,omitempty"`
	Usage       json.RawMessage `json:"usage,omitempty"`
}

func marshalUsageDetail(u Usage) any {
	detail := storedUsageDetail{ServiceTier: u.ServiceTier, Usage: u.Raw}
	if detail.ServiceTier == "" && len(detail.Usage) == 0 {
		return nil
	}
	encoded, err := json.Marshal(detail)
	if err != nil {
		return nil
	}
	return string(encoded)
}

// boundedUsageRaw keeps a valid, reasonably small usage object and drops anything else.
func boundedUsageRaw(raw json.RawMessage) json.RawMessage {
	if !hasSemanticValue(raw) || len(raw) > maxStoredUsageRawBytes || !json.Valid(raw) {
		return nil
	}
	return cloneRaw(raw)
}

func nonNegativeTokens(value *int64) *int64 {
	if value == nil || *value < 0 {
		return nil
	}
	return value
}

func nonNegativeJSONInt64(raw json.RawMessage) *int64 {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var value int64
	if json.Unmarshal(raw, &value) != nil || value < 0 {
		return nil
	}
	return &value
}

// costColumns are added independently of numbered schema migrations.
var costColumns = []struct{ table, column, definition string }{
	{"routes", "pricing_json", "TEXT"},
	{"request_logs", "cached_input_tokens", "INTEGER"},
	{"request_logs", "cache_write_tokens", "INTEGER"},
	{"request_logs", "audio_input_tokens", "INTEGER"},
	{"request_logs", "audio_duration_ms", "INTEGER"},
	{"request_logs", "usage_json", "TEXT"},
}

func ensureCostColumns(ctx context.Context, tx *sql.Tx) error {
	for _, c := range costColumns {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info(?) WHERE name=?`, c.table, c.column).Scan(&present); err != nil {
			return err
		}
		if present == 0 {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE `+c.table+` ADD COLUMN `+c.column+` `+c.definition); err != nil {
				return err
			}
		}
	}
	return nil
}

func rawJSONString(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return truncateUTF8(value, 64)
}
