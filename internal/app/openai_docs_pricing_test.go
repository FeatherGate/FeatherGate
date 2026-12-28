package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Same shape as the official GPT-6.1 model pages.
const openAIPricingFixture = `# Example model
Model ID: ` + "`example-priced`" + `

## Pricing

### Text tokens

| Metric | Price | Unit |
| --- | ---: | --- |
| Input | $2.50 | 1M tokens |
| Cached input | $0.10 | 1M tokens |
| Cache writes | $3.125 | 1M tokens |
| Output | $10 | 1M tokens |

- API prompts with more than 272K input tokens are priced at 2x input and cache rates and 1.5x output for the full request.

### Image tokens

| Metric | Price | Unit |
| --- | ---: | --- |
| Input | $20 | 1M tokens |
| Output | $30 | 1M tokens |

## Snapshots
- Default snapshot: ` + "`example-priced-2026-11-05`" + `
`

func TestOpenAIDocsTextPricing(t *testing.T) {
	pricing := parseOpenAITextPricing(openAIPricingFixture)
	if pricing == nil || !equalOptionalPrice(pricing.InputPriceNano, int64ptr(2_500_000_000)) || !equalOptionalPrice(pricing.OutputPriceNano, int64ptr(10_000_000_000)) || !strings.Contains(pricing.Note, "272K") {
		t.Fatalf("wrong standard text rates: %+v", pricing)
	}
	for name, markdown := range map[string]string{
		"missing output":  strings.Replace(openAIPricingFixture, "| Output | $10 | 1M tokens |", "", 1),
		"other unit":      strings.Replace(openAIPricingFixture, "| Input | $2.50 | 1M tokens |", "| Input | $2.50 | 1K tokens |", 1),
		"missing dollar":  strings.Replace(openAIPricingFixture, "$2.50", "2.50", 1),
		"ambiguous value": strings.Replace(openAIPricingFixture, "$2.50", "$2.50–$5", 1),
		"duplicate row":   strings.Replace(openAIPricingFixture, "| Output | $10 | 1M tokens |", "| Input | $5 | 1M tokens |\n| Output | $10 | 1M tokens |", 1),
		"duplicate text":  strings.Replace(openAIPricingFixture, "### Image tokens", "### Text tokens", 1),
		"duplicate price": openAIPricingFixture + "\n## Pricing\n",
		"sub-nano":        strings.Replace(openAIPricingFixture, "$2.50", "$0.0000000001", 1),
		"overflow":        strings.Replace(openAIPricingFixture, "$2.50", "$9223372036.854775808", 1),
		"zero rates":      strings.NewReplacer("$2.50", "$0", "$10", "$0").Replace(openAIPricingFixture),
	} {
		t.Run(name, func(t *testing.T) {
			if got := parseOpenAITextPricing(markdown); got != nil {
				t.Fatalf("ambiguous or unavailable rates were accepted: %+v", got)
			}
		})
	}
}

func TestOpenAIDocsPricingRequiresFreshExactModel(t *testing.T) {
	const model = "example-priced"
	url := openAIDocsModelBaseURL + model + ".md"
	now := time.Now().UTC()
	doc, err := parseOpenAIDoc(url, []byte(openAIPricingFixture), now)
	if err != nil {
		t.Fatal(err)
	}
	cache := newOpenAIDocsCatalog()
	cache.entries[url] = &openAIDocsEntry{Doc: doc}
	if cache.pricing(model, now) != doc {
		t.Fatal("fresh exact pricing is absent")
	}
	if cache.pricing(doc.DefaultSnapshot, now) != nil || cache.pricing("Example-priced", now) != nil || cache.pricing(model, now.Add(openAIDocsTTL)) != nil {
		t.Fatal("a snapshot, case variant, or expired page received a default")
	}
	cache.entries[url].Err = "refresh failed"
	if cache.pricing(model, now) != nil {
		t.Fatal("a failed refresh exposed an earlier price")
	}
	duplicate := openAIPricingFixture + "\nModel ID: `another-model`\n"
	if ambiguous, err := parseOpenAIDoc(url, []byte(duplicate), now); err != nil || ambiguous.Pricing != nil {
		t.Fatalf("ambiguous model association: %v, %+v", err, ambiguous)
	}
	metadata := json.RawMessage(`{"gateway_documented_pricing":{"cost_type":"paid"},"id":"example-priced"}`)
	for _, baseURL := range []string{"https://openai.example/v1", "http://api.openai.com/v1", "https://api.openai.com:444/v1", "https://api.openai.com/v1/other"} {
		if got := cache.withPricingMetadata(metadata, ProtocolOpenAI, baseURL, model, now); strings.Contains(string(got), documentedPricingKey) {
			t.Fatalf("ineligible endpoint %q exposed pricing: %s", baseURL, got)
		}
	}
}

func TestCreateRouteWithOfficialPricingDefaults(t *testing.T) {
	store := testStore(t)
	server := testServer(t, store)
	ctx := context.Background()
	previous := officialOpenAIDocs
	cache := newOpenAIDocsCatalog()
	officialOpenAIDocs = cache
	t.Cleanup(func() { officialOpenAIDocs = previous })
	const modelID = "example-priced"
	url := openAIDocsModelBaseURL + modelID + ".md"
	doc, err := parseOpenAIDoc(url, []byte(openAIPricingFixture), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	cache.entries[url] = &openAIDocsEntry{Doc: doc, Next: doc.FetchedAt.Add(openAIDocsTTL)}

	for _, tc := range []struct {
		name, baseURL, prices, costType string
		input, output                   *int64
		wantMetadata                    bool
	}{
		{"official", "https://api.openai.com/v1", ``, "paid", doc.Pricing.InputPriceNano, doc.Pricing.OutputPriceNano, true},
		{"manual", "https://api.openai.com/v1", `,"cost_type":"paid","input_price_nano":0`, "paid", int64ptr(0), doc.Pricing.OutputPriceNano, true},
		{"cleared", "https://api.openai.com/v1", `,"cost_type":"paid","input_price_nano":null`, "paid", nil, doc.Pricing.OutputPriceNano, true},
		{"explicit unknown", "https://api.openai.com/v1", `,"cost_type":"unknown"`, "unknown", nil, nil, true},
		{"compatible", "https://compatible.example/v1", ``, "unknown", nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider, err := store.CreateProvider(ctx, ProviderInput{Name: tc.name, Protocol: ProtocolOpenAI, BaseURL: tc.baseURL})
			if err != nil {
				t.Fatal(err)
			}
			model, err := store.AddManualModel(ctx, provider.ID, modelID)
			if err != nil {
				t.Fatal(err)
			}
			var metadata map[string]json.RawMessage
			if err = json.Unmarshal(model.Metadata, &metadata); err != nil {
				t.Fatal(err)
			}
			if pricing := metadata[documentedPricingKey]; (len(pricing) != 0) != tc.wantMetadata {
				t.Fatalf("wrong model pricing metadata: %s", pricing)
			} else if tc.wantMetadata && !strings.Contains(string(pricing), `"input_price_nano":2500000000`) {
				t.Fatalf("wrong form price units: %s", pricing)
			}
			body := fmt.Sprintf(`{"provider_model_id":%d,"route_alias":%q%s}`, model.ID, tc.name, tc.prices)
			req := httptest.NewRequest(http.MethodPost, "/admin/api/routes", strings.NewReader(body))
			response := httptest.NewRecorder()
			server.adminRoutesCreate(response, req)
			if response.Code != http.StatusCreated {
				t.Fatalf("route create returned %d: %s", response.Code, response.Body.String())
			}
			var route Route
			if err := json.Unmarshal(response.Body.Bytes(), &route); err != nil {
				t.Fatal(err)
			}
			if route.CostType != tc.costType || !equalOptionalPrice(route.InputPriceNano, tc.input) || !equalOptionalPrice(route.OutputPriceNano, tc.output) {
				t.Fatalf("wrong route pricing: %s", response.Body.String())
			}
			// Discovery enriches the model without changing the existing route prices.
			if err := store.ApplyDiscovery(ctx, provider, DiscoveryResult{Models: []DiscoveredModel{openAIDocsModel(modelID)}}, "manual", time.Now(), nil); err != nil {
				t.Fatal(err)
			}
			stored, err := store.RouteByProviderModel(ctx, model.ID)
			if err != nil || stored.CostType != tc.costType || !equalOptionalPrice(stored.InputPriceNano, tc.input) || !equalOptionalPrice(stored.OutputPriceNano, tc.output) {
				t.Fatalf("sync changed route pricing: %+v, %v", stored, err)
			}
		})
	}
}

func equalOptionalPrice(a, b *int64) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

const openAIDurationPricingFixture = `# GPT Transcribe
Model ID: ` + "`gpt-transcribe-test`" + `

## Pricing

Pricing is based on the number of tokens used, or other metrics based on the model type.

### Transcription audio duration

| Metric | Price | Unit |
| --- | ---: | --- |
| Price | $0.0045 | minute |

## Endpoints
`

const openAITranscriptionTokenPricingFixture = `# GPT-4o Transcribe
Model ID: ` + "`gpt-4o-transcribe-test`" + `

## Pricing

Pricing is based on the number of tokens used.

### Transcription

| Metric | Price | Unit |
| --- | ---: | --- |
| Audio input | $6 | 1M tokens |
| Text input | $2.5 | 1M tokens |
| Text output | $10 | 1M tokens |

## Endpoints
`

const openAIAudioChatPricingFixture = `# GPT Audio Chat
Model ID: ` + "`gpt-audio-chat-test`" + `

## Pricing

### Text tokens

| Metric | Price | Unit |
| --- | ---: | --- |
| Input | $2.50 | 1M tokens |
| Cached input | $1.25 | 1M tokens |
| Output | $10 | 1M tokens |

### Audio tokens

| Metric | Price | Unit |
| --- | ---: | --- |
| Input | $40 | 1M tokens |
| Cached input | $2.50 | 1M tokens |
| Output | $80 | 1M tokens |
`

func TestOpenAIDocsAudioPricingShapesAndMalformedVariants(t *testing.T) {
	dur := parseOpenAITextPricing(openAIDurationPricingFixture)
	if dur == nil || dur.InputPriceNano != nil || dur.OutputPriceNano != nil ||
		!equalOptionalPrice(dur.AudioMinutePriceNano, int64ptr(4_500_000)) || dur.AudioInputPriceNano != nil ||
		!strings.Contains(strings.ToLower(dur.Note), "duration") {
		t.Fatalf("wrong duration pricing: %+v", dur)
	}

	trans := parseOpenAITextPricing(openAITranscriptionTokenPricingFixture)
	if trans == nil ||
		!equalOptionalPrice(trans.InputPriceNano, int64ptr(2_500_000_000)) ||
		!equalOptionalPrice(trans.OutputPriceNano, int64ptr(10_000_000_000)) ||
		!equalOptionalPrice(trans.AudioInputPriceNano, int64ptr(6_000_000_000)) ||
		trans.AudioMinutePriceNano != nil {
		t.Fatalf("wrong transcription token pricing: %+v", trans)
	}

	audioChat := parseOpenAITextPricing(openAIAudioChatPricingFixture)
	if audioChat == nil ||
		!equalOptionalPrice(audioChat.InputPriceNano, int64ptr(2_500_000_000)) ||
		!equalOptionalPrice(audioChat.OutputPriceNano, int64ptr(10_000_000_000)) ||
		!equalOptionalPrice(audioChat.CachedInputPriceNano, int64ptr(1_250_000_000)) ||
		!equalOptionalPrice(audioChat.AudioInputPriceNano, int64ptr(40_000_000_000)) ||
		audioChat.AudioMinutePriceNano != nil {
		t.Fatalf("wrong audio-capable chat pricing: %+v", audioChat)
	}

	// Text tokens remains authoritative for input/output when both Text tokens and Transcription appear.
	combined := openAIAudioChatPricingFixture + "\n### Transcription\n\n| Metric | Price | Unit |\n| --- | ---: | --- |\n| Audio input | $6 | 1M tokens |\n| Text input | $9 | 1M tokens |\n| Text output | $19 | 1M tokens |\n"
	if got := parseOpenAITextPricing(combined); got == nil ||
		!equalOptionalPrice(got.InputPriceNano, int64ptr(2_500_000_000)) ||
		!equalOptionalPrice(got.OutputPriceNano, int64ptr(10_000_000_000)) {
		t.Fatalf("text tokens table was not authoritative: %+v", got)
	}

	// Malformed Audio tokens section drops audio rate without dropping valid Text tokens.
	badAudioChat := strings.Replace(openAIAudioChatPricingFixture, "| Input | $40 | 1M tokens |", "| Input | $40 | minute |", 1)
	if got := parseOpenAITextPricing(badAudioChat); got == nil ||
		!equalOptionalPrice(got.InputPriceNano, int64ptr(2_500_000_000)) ||
		!equalOptionalPrice(got.OutputPriceNano, int64ptr(10_000_000_000)) ||
		got.AudioInputPriceNano != nil {
		t.Fatalf("malformed audio tokens section affected text tokens or leaked audio price: %+v", got)
	}

	for name, markdown := range map[string]string{
		"duration wrong unit":      strings.Replace(openAIDurationPricingFixture, "| minute |", "| 1M tokens |", 1),
		"duration duplicate row":   strings.Replace(openAIDurationPricingFixture, "| Price | $0.0045 | minute |", "| Price | $0.0045 | minute |\n| Price | $0.005 | minute |", 1),
		"duration zero rate":       strings.Replace(openAIDurationPricingFixture, "$0.0045", "$0", 1),
		"duration missing dollar":  strings.Replace(openAIDurationPricingFixture, "$0.0045", "0.0045", 1),
		"duration bad columns":     strings.Replace(openAIDurationPricingFixture, "| Price | $0.0045 | minute |", "| Price | $0.0045 |", 1),
		"duration duplicate sect":  strings.Replace(openAIDurationPricingFixture, "## Endpoints", "### Transcription audio duration\n\n| Metric | Price | Unit |\n| --- | ---: | --- |\n| Price | $0.005 | minute |\n\n## Endpoints", 1),
		"transcription wrong unit": strings.Replace(openAITranscriptionTokenPricingFixture, "| Audio input | $6 | 1M tokens |", "| Audio input | $6 | minute |", 1),
		"transcription dup row":    strings.Replace(openAITranscriptionTokenPricingFixture, "| Text output | $10 | 1M tokens |", "| Text output | $10 | 1M tokens |\n| Text output | $11 | 1M tokens |", 1),
		"transcription no output":  strings.Replace(openAITranscriptionTokenPricingFixture, "| Text output | $10 | 1M tokens |", "", 1),
		"audio tokens only":        "# Audio Only\n## Pricing\n### Audio tokens\n| Metric | Price | Unit |\n| --- | ---: | --- |\n| Input | $40 | 1M tokens |\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got := parseOpenAITextPricing(markdown); got != nil {
				t.Fatalf("malformed or incomplete audio pricing accepted: %+v", got)
			}
		})
	}
}

func TestCreateRouteWithDurationOnlyOfficialPricingDefaults(t *testing.T) {
	store := testStore(t)
	server := testServer(t, store)
	ctx := context.Background()
	previous := officialOpenAIDocs
	cache := newOpenAIDocsCatalog()
	officialOpenAIDocs = cache
	t.Cleanup(func() { officialOpenAIDocs = previous })

	const modelID = "gpt-transcribe-test"
	url := openAIDocsModelBaseURL + modelID + ".md"
	now := time.Now().UTC()
	doc, err := parseOpenAIDoc(url, []byte(openAIDurationPricingFixture), now)
	if err != nil {
		t.Fatal(err)
	}
	cache.entries[url] = &openAIDocsEntry{Doc: doc, Next: doc.FetchedAt.Add(openAIDocsTTL)}

	// Duplicate equivalent doc URL should still agree by value.
	doc2, err := parseOpenAIDoc(url+"?dup", []byte(openAIDurationPricingFixture), now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	cache.entries[url+"?dup"] = &openAIDocsEntry{Doc: doc2, Next: doc2.FetchedAt.Add(openAIDocsTTL)}
	if got := cache.pricing(modelID, now.Add(2*time.Second)); got == nil {
		t.Fatal("value-equal documented pricing entries were treated as conflicting")
	}

	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "openai-dur", Protocol: ProtocolOpenAI, BaseURL: "https://api.openai.com/v1"})
	if err != nil {
		t.Fatal(err)
	}
	model, err := store.AddManualModel(ctx, provider.ID, modelID)
	if err != nil {
		t.Fatal(err)
	}
	var metadata map[string]json.RawMessage
	if err := json.Unmarshal(model.Metadata, &metadata); err != nil {
		t.Fatal(err)
	}
	var docPricing map[string]any
	if err := json.Unmarshal(metadata[documentedPricingKey], &docPricing); err != nil {
		t.Fatalf("missing documented pricing metadata: %s", model.Metadata)
	}
	if _, hasIn := docPricing["input_price_nano"]; hasIn {
		t.Fatalf("duration-only documented pricing invented input_price_nano: %v", docPricing)
	}
	if _, hasOut := docPricing["output_price_nano"]; hasOut {
		t.Fatalf("duration-only documented pricing invented output_price_nano: %v", docPricing)
	}
	if docPricing["audio_minute_price_nano"] != float64(4_500_000) || docPricing["cost_type"] != "paid" {
		t.Fatalf("wrong duration documented pricing metadata: %v", docPricing)
	}

	body := fmt.Sprintf(`{"provider_model_id":%d,"route_alias":"gpt-transcribe-alias"}`, model.ID)
	req := httptest.NewRequest(http.MethodPost, "/admin/api/routes", strings.NewReader(body))
	response := httptest.NewRecorder()
	server.adminRoutesCreate(response, req)
	if response.Code != http.StatusCreated {
		t.Fatalf("route create returned %d: %s", response.Code, response.Body.String())
	}
	var route Route
	if err := json.Unmarshal(response.Body.Bytes(), &route); err != nil {
		t.Fatal(err)
	}
	if route.CostType != "paid" || route.InputPriceNano != nil || route.OutputPriceNano != nil ||
		route.Pricing == nil || !equalOptionalPrice(route.Pricing.AudioMinutePriceNano, int64ptr(4_500_000)) {
		t.Fatalf("wrong duration-only route defaults: %s", response.Body.String())
	}
}
