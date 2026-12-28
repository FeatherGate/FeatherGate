package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestRoutePricingAudioValidationAndJSON(t *testing.T) {
	if !(&RoutePricing{}).empty() {
		t.Fatal("empty RoutePricing reported non-empty")
	}
	if (&RoutePricing{AudioInputPriceNano: int64ptr(0)}).empty() {
		t.Fatal("AudioInputPriceNano=0 reported empty")
	}
	if (&RoutePricing{AudioMinutePriceNano: int64ptr(4_500_000)}).empty() {
		t.Fatal("AudioMinutePriceNano reported empty")
	}
	for _, valid := range []*RoutePricing{
		{AudioInputPriceNano: int64ptr(0), AudioMinutePriceNano: int64ptr(0)},
		{AudioInputPriceNano: int64ptr(maxPriceNano), AudioMinutePriceNano: int64ptr(maxPriceNano)},
		{AudioInputPriceNano: int64ptr(6_000_000_000), AudioMinutePriceNano: int64ptr(4_500_000)},
	} {
		if err := validateRoutePricing(valid); err != nil {
			t.Fatalf("rejected valid pricing %+v: %v", valid, err)
		}
	}
	for _, invalid := range []*RoutePricing{
		{AudioInputPriceNano: int64ptr(-1)},
		{AudioInputPriceNano: int64ptr(maxPriceNano + 1)},
		{AudioMinutePriceNano: int64ptr(-1)},
		{AudioMinutePriceNano: int64ptr(maxPriceNano + 1)},
	} {
		if err := validateRoutePricing(invalid); err == nil {
			t.Fatalf("accepted invalid pricing %+v", invalid)
		}
	}
}

func TestComputeCostAudioDurationAndTokens(t *testing.T) {
	// Duration-billed route with only audio_minute_price_nano ($0.0045/min).
	durRoute := Route{
		CostType: "paid",
		Pricing:  &RoutePricing{AudioMinutePriceNano: int64ptr(4_500_000)},
	}
	b := computeCostBreakdown(durRoute, Usage{AudioDurationMS: int64ptr(9_000), Quality: "real"})
	if b == nil || b.AudioDurationMS != 9_000 || b.AudioDurationCostNano != 675_000 || b.total() != 675_000 {
		t.Fatalf("wrong 9s duration breakdown: %+v", b)
	}
	// Fractional seconds: 12.5s = 12500ms -> 937_500 nano USD.
	bFrac := computeCostBreakdown(durRoute, Usage{AudioDurationMS: int64ptr(12_500), Quality: "real"})
	if bFrac == nil || bFrac.AudioDurationCostNano != 937_500 || bFrac.total() != 937_500 {
		t.Fatalf("wrong 12.5s duration breakdown: %+v", bFrac)
	}
	// Overflow safety: 24h (86_400_000ms) at maxPriceNano ($1000/min) = 1440 * 10^12.
	maxDurRoute := Route{
		CostType: "paid",
		Pricing:  &RoutePricing{AudioMinutePriceNano: int64ptr(maxPriceNano)},
	}
	b24h := computeCostBreakdown(maxDurRoute, Usage{AudioDurationMS: int64ptr(86_400_000), Quality: "real"})
	if b24h == nil || b24h.AudioDurationCostNano != 1_440_000_000_000_000 {
		t.Fatalf("24h max price overflowed or wrong: %+v", b24h)
	}
	// Missing minute price on paid route -> nil (unknown, never 0).
	noMinPriceRoute := Route{CostType: "paid", InputPriceNano: int64ptr(2_500_000_000), OutputPriceNano: int64ptr(10_000_000_000)}
	if got := computeCostBreakdown(noMinPriceRoute, Usage{AudioDurationMS: int64ptr(9_000), Quality: "real"}); got != nil {
		t.Fatalf("missing minute price produced breakdown: %+v", got)
	}
	if got := ComputeCost(noMinPriceRoute, Usage{AudioDurationMS: int64ptr(9_000), Quality: "real"}); got != nil {
		t.Fatalf("missing minute price produced cost: %d", *got)
	}
	// Estimated duration usage -> nil.
	if got := computeCostBreakdown(durRoute, Usage{AudioDurationMS: int64ptr(9_000), Quality: "estimated"}); got != nil {
		t.Fatalf("estimated duration usage priced: %+v", got)
	}
	// Free route with duration -> ComputeCost returns 0.
	freeCost := ComputeCost(Route{CostType: "free"}, Usage{AudioDurationMS: int64ptr(9_000), Quality: "real"})
	if freeCost == nil || *freeCost != 0 {
		t.Fatalf("free route duration cost=%v want 0", freeCost)
	}

	// Token-billed transcription with audio_input_price_nano ($6/1M audio, $2.5/1M text, $10/1M output).
	tokRoute := Route{
		CostType:        "paid",
		InputPriceNano:  int64ptr(2_500_000_000),
		OutputPriceNano: int64ptr(10_000_000_000),
		Pricing:         &RoutePricing{AudioInputPriceNano: int64ptr(6_000_000_000)},
	}
	uTok := Usage{
		InputTokens:      int64ptr(1_000_000),
		OutputTokens:     int64ptr(100_000),
		AudioInputTokens: int64ptr(600_000),
		Quality:          "real",
	}
	bTok := computeCostBreakdown(tokRoute, uTok)
	// 400k text * $2.5 + 600k audio * $6 + 100k output * $10 = $1.0 + $3.6 + $1.0 = $5.6.
	if bTok == nil || bTok.UncachedInputTokens != 400_000 || bTok.AudioInputTokens != 600_000 ||
		bTok.InputCostNano != 1_000_000_000 || bTok.AudioInputCostNano != 3_600_000_000 ||
		bTok.OutputCostNano != 1_000_000_000 || bTok.total() != 5_600_000_000 {
		t.Fatalf("wrong audio-token breakdown: %+v", bTok)
	}

	// Without audio_input_price_nano, audio tokens fall back to route input price.
	fallbackRoute := Route{
		CostType:        "paid",
		InputPriceNano:  int64ptr(2_500_000_000),
		OutputPriceNano: int64ptr(10_000_000_000),
	}
	bFallback := computeCostBreakdown(fallbackRoute, uTok)
	if bFallback == nil || bFallback.UncachedInputTokens != 400_000 || bFallback.AudioInputTokens != 600_000 ||
		bFallback.InputCostNano != 1_000_000_000 || bFallback.AudioInputCostNano != 1_500_000_000 ||
		bFallback.total() != 3_500_000_000 {
		t.Fatalf("wrong fallback audio-token breakdown: %+v", bFallback)
	}

	// Carve-out clamping with cached + cache_write + audio and long-context 2x input / 1.5x output multiplier.
	lcRoute := Route{
		CostType:        "paid",
		InputPriceNano:  int64ptr(2_000_000_000),
		OutputPriceNano: int64ptr(10_000_000_000),
		Pricing: &RoutePricing{
			CachedInputPriceNano:             int64ptr(500_000_000),
			CacheWritePriceNano:              int64ptr(2_500_000_000),
			AudioInputPriceNano:              int64ptr(6_000_000_000),
			LongContextThresholdTokens:       int64ptr(200_000),
			LongContextInputMultiplierMilli:  int64ptr(2_000),
			LongContextOutputMultiplierMilli: int64ptr(1_500),
		},
	}
	uLC := Usage{
		InputTokens:       int64ptr(300_000),
		CachedInputTokens: int64ptr(100_000),
		CacheWriteTokens:  int64ptr(50_000),
		AudioInputTokens:  int64ptr(200_000), // clamped to 300k - 100k - 50k = 150k
		OutputTokens:      int64ptr(10_000),
		Quality:           "real",
	}
	bLC := computeCostBreakdown(lcRoute, uLC)
	// uncached=0, cached=100k*0.5*2=100M, write=50k*2.5*2=250M, audio=150k*6*2=1800M, output=10k*10*1.5=150M.
	if bLC == nil || !bLC.LongContext || bLC.UncachedInputTokens != 0 || bLC.AudioInputTokens != 150_000 ||
		bLC.CachedInputCostNano != 100_000_000 || bLC.CacheWriteCostNano != 250_000_000 ||
		bLC.AudioInputCostNano != 1_800_000_000 || bLC.OutputCostNano != 150_000_000 ||
		bLC.total() != 2_300_000_000 {
		t.Fatalf("wrong long-context audio breakdown: %+v", bLC)
	}
}

func TestAudioUsageParsers(t *testing.T) {
	// Transcription duration usage.
	uDur := transcriptionUsage("application/json", []byte(`{"text":"hi","usage":{"type":"duration","seconds":9}}`), "")
	if uDur.Quality != "real" || !equalOptionalPrice(uDur.AudioDurationMS, int64ptr(9_000)) || len(uDur.Raw) == 0 {
		t.Fatalf("wrong integer duration usage: %+v", uDur)
	}
	uFrac := transcriptionUsage("application/json", []byte(`{"text":"hi","usage":{"type":"duration","seconds":12.3456}}`), "")
	if uFrac.Quality != "real" || !equalOptionalPrice(uFrac.AudioDurationMS, int64ptr(12_346)) {
		t.Fatalf("wrong fractional duration usage: %+v", uFrac)
	}
	for _, bad := range []string{
		`{"text":"hi","usage":{"type":"duration","seconds":-1}}`,
		`{"text":"hi","usage":{"type":"duration","seconds":"9"}}`,
		`{"text":"hi","usage":{"type":"duration","seconds":null}}`,
		`{"text":"hi","usage":{"type":"duration"}}`,
	} {
		if got := transcriptionUsage("application/json", []byte(bad), ""); got.Quality != "unknown" || got.AudioDurationMS != nil {
			t.Fatalf("accepted invalid duration usage %s: %+v", bad, got)
		}
	}

	// Transcription tokens usage (singular input_token_details).
	uTransTok := transcriptionUsage("application/json", []byte(`{"text":"hi","usage":{"type":"tokens","input_tokens":100,"input_token_details":{"text_tokens":20,"audio_tokens":80},"output_tokens":15,"total_tokens":115}}`), "")
	if uTransTok.Quality != "real" || !equalOptionalPrice(uTransTok.InputTokens, int64ptr(100)) ||
		!equalOptionalPrice(uTransTok.OutputTokens, int64ptr(15)) || !equalOptionalPrice(uTransTok.AudioInputTokens, int64ptr(80)) {
		t.Fatalf("wrong transcription token usage: %+v", uTransTok)
	}

	// Chat Completions usage parsing (prompt_tokens_details.audio_tokens).
	uChat := parseOpenAIUsage(json.RawMessage(`{"prompt_tokens":50,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":5,"audio_tokens":30}}`))
	if uChat.Quality != "real" || !equalOptionalPrice(uChat.AudioInputTokens, int64ptr(30)) || !equalOptionalPrice(uChat.CachedInputTokens, int64ptr(5)) {
		t.Fatalf("wrong chat audio usage: %+v", uChat)
	}
	// Non-integer or negative audio_tokens ignored without breaking input/output.
	uChatBad := parseOpenAIUsage(json.RawMessage(`{"prompt_tokens":50,"completion_tokens":10,"prompt_tokens_details":{"audio_tokens":-3}}`))
	if uChatBad.Quality != "real" || uChatBad.AudioInputTokens != nil {
		t.Fatalf("negative chat audio_tokens accepted: %+v", uChatBad)
	}
	uChatFloat := parseOpenAIUsage(json.RawMessage(`{"prompt_tokens":50,"completion_tokens":10,"prompt_tokens_details":{"audio_tokens":1.5}}`))
	if uChatFloat.Quality != "real" || uChatFloat.AudioInputTokens != nil {
		t.Fatalf("float chat audio_tokens accepted: %+v", uChatFloat)
	}

	// Responses usage parsing (input_tokens_details.audio_tokens).
	uResp := nativeResponsesUsage(map[string]json.RawMessage{
		"usage": json.RawMessage(`{"input_tokens":80,"output_tokens":20,"input_tokens_details":{"cached_tokens":10,"audio_tokens":45}}`),
	})
	if uResp.Quality != "real" || !equalOptionalPrice(uResp.AudioInputTokens, int64ptr(45)) || !equalOptionalPrice(uResp.CachedInputTokens, int64ptr(10)) {
		t.Fatalf("wrong responses audio usage: %+v", uResp)
	}
	uRespNeg := nativeResponsesUsage(map[string]json.RawMessage{
		"usage": json.RawMessage(`{"input_tokens":80,"output_tokens":20,"input_tokens_details":{"audio_tokens":-1}}`),
	})
	if uRespNeg.Quality != "real" || uRespNeg.AudioInputTokens != nil {
		t.Fatalf("negative responses audio_tokens accepted: %+v", uRespNeg)
	}
}

func TestRequestLogAudioColumnsRoundTrip(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	now := time.Now()
	if err := store.reservePlaygroundRequest(ctx, "gpt-transcribe", "req-dur", now, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishRequest(ctx, RequestRecord{
		ID: "req-dur", KeyName: "Playground", ClientModel: "gpt-transcribe",
		Success: true, HTTPStatus: 200, StartedAt: now, DurationMS: 120, TPSQuality: "unknown",
		Usage:    Usage{AudioDurationMS: int64ptr(12_500), Quality: "real", Raw: json.RawMessage(`{"type":"duration","seconds":12.5}`)},
		CostNano: int64ptr(937_500),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.reservePlaygroundRequest(ctx, "gpt-4o-transcribe", "req-tok", now.Add(time.Second), nil); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishRequest(ctx, RequestRecord{
		ID: "req-tok", KeyName: "Playground", ClientModel: "gpt-4o-transcribe",
		Success: true, HTTPStatus: 200, StartedAt: now.Add(time.Second), DurationMS: 100, TPSQuality: "unknown",
		Usage:    Usage{InputTokens: int64ptr(100), OutputTokens: int64ptr(20), AudioInputTokens: int64ptr(80), Quality: "real"},
		CostNano: int64ptr(730),
	}); err != nil {
		t.Fatal(err)
	}

	listed, err := store.ListRequestLogs(ctx, LogFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, item := range listed["items"].([]map[string]any) {
		byID[item["id"].(string)] = item
	}
	durItem := byID["req-dur"]
	if durItem["audio_duration_seconds"] != float64(12.5) {
		t.Fatalf("wrong audio_duration_seconds: %#v", durItem)
	}
	if _, present := durItem["audio_input_tokens"]; present {
		t.Fatalf("unexpected audio_input_tokens on duration row: %#v", durItem)
	}
	tokItem := byID["req-tok"]
	if tokItem["audio_input_tokens"] != int64(80) {
		t.Fatalf("wrong audio_input_tokens: %#v", tokItem)
	}
	if _, present := tokItem["audio_duration_seconds"]; present {
		t.Fatalf("unexpected audio_duration_seconds on token row: %#v", tokItem)
	}
}
