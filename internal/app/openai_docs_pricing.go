package app

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const openAIDocsModelBaseURL = "https://developers.openai.com/api/docs/models/"
const documentedPricingKey = "gateway_documented_pricing"

type openAITextPricing struct {
	InputPriceNano  *int64 `json:"input_price_nano,omitempty"`
	OutputPriceNano *int64 `json:"output_price_nano,omitempty"`
	// Cache, audio and long-context rates, present only when the page states them.
	RoutePricing
	Note string `json:"note"`
}

var openAIPricingHeading = regexp.MustCompile(`^(#{1,6})\s+([^#]+?)\s*#*$`)
var openAIPricingSeparator = regexp.MustCompile(`^:?-{3,}:?$`)
var openAIPricingDollars = regexp.MustCompile(`^\$([0-9]+)(?:\.([0-9]{1,9}))?$`)
var openAIPricingLongContext = regexp.MustCompile(`(?i)\b(?:more than|over) ([0-9][0-9,.]*[km]?) input tokens are priced at\b`)
var openAIPricingLongContextRates = regexp.MustCompile(`(?i)\bmore than ([0-9][0-9,.]*[km]?) input tokens are priced at ([0-9]+(?:\.[0-9]{1,3})?)x input and cache rates and ([0-9]+(?:\.[0-9]{1,3})?)x output\b`)

// parseOpenAITokenCount reads counts such as "272K", "1.05M" or "272,000".
func parseOpenAITokenCount(text string) (int64, bool) {
	text = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(text), ",", ""))
	scale := int64(1)
	switch {
	case strings.HasSuffix(text, "K"):
		scale, text = 1_000, strings.TrimSuffix(text, "K")
	case strings.HasSuffix(text, "M"):
		scale, text = 1_000_000, strings.TrimSuffix(text, "M")
	}
	milli, ok := parseOpenAIMilli(text)
	if !ok || milli <= 0 || milli*scale%1000 != 0 {
		return 0, false
	}
	tokens := milli * scale / 1000
	return tokens, tokens <= maxModelTokenLimit
}

// parseOpenAIMilli reads a decimal with at most three fraction digits as thousandths.
func parseOpenAIMilli(text string) (int64, bool) {
	whole, fraction, _ := strings.Cut(text, ".")
	if whole == "" || len(whole) > 9 || len(fraction) > 3 {
		return 0, false
	}
	value, err := strconv.ParseInt(whole+fraction+strings.Repeat("0", 3-len(fraction)), 10, 64)
	return value, err == nil
}

// The Route API stores nano USD per one million tokens. Parse decimal prices
// exactly, without rounding a smaller charge down to zero.
func parseOpenAIPriceNano(price string) (int64, bool) {
	parts := openAIPricingDollars.FindStringSubmatch(price)
	if parts == nil {
		return 0, false
	}
	const nanosPerDollar = 1_000_000_000
	dollars, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return 0, false
	}
	decimal := parts[2] + strings.Repeat("0", 9-len(parts[2]))
	nanos, err := strconv.ParseInt(decimal, 10, 64)
	if err != nil || dollars > (math.MaxInt64-nanos)/nanosPerDollar {
		return 0, false
	}
	return dollars*nanosPerDollar + nanos, true
}

type openAIPricingSectionKind int

const (
	pricingSectionNone openAIPricingSectionKind = iota
	pricingSectionTextTokens
	pricingSectionTranscriptionDuration
	pricingSectionTranscription
	pricingSectionAudioTokens
)

type openAIPricingSection struct {
	headings           int
	headerSeen         bool
	expectingSeparator bool
	inTable            bool
	malformed          bool
	prices             map[string]int64
	seen               map[string]bool
	longContext        string
	threshold          *int64
	inputMult          *int64
	outputMult         *int64
}

func newOpenAIPricingSection() openAIPricingSection {
	return openAIPricingSection{prices: map[string]int64{}, seen: map[string]bool{}}
}

func (s *openAIPricingSection) valid() bool {
	return s.headings == 1 && !s.malformed
}

func parseOpenAIPricingRow(kind openAIPricingSectionKind, sec *openAIPricingSection, metric, price, unit string) {
	recordRequired := func(expectedUnit string) {
		value, valid := parseOpenAIPriceNano(price)
		if sec.seen[metric] || !sec.inTable || !valid || !strings.EqualFold(unit, expectedUnit) {
			sec.malformed = true
			return
		}
		sec.seen[metric] = true
		sec.prices[metric] = value
	}
	switch kind {
	case pricingSectionTextTokens:
		switch metric {
		case "input", "output":
			recordRequired("1M tokens")
		case "cached input", "cache writes":
			// Optional rows: a placeholder such as "-" simply leaves the rate unset; duplicates are rejected.
			if sec.seen[metric] {
				sec.malformed = true
				return
			}
			sec.seen[metric] = true
			if value, valid := parseOpenAIPriceNano(price); sec.inTable && valid && strings.EqualFold(unit, "1M tokens") {
				sec.prices[metric] = value
			}
		}
	case pricingSectionTranscriptionDuration:
		if metric == "price" {
			recordRequired("minute")
		}
	case pricingSectionTranscription:
		switch metric {
		case "audio input", "text input", "text output":
			recordRequired("1M tokens")
		}
	case pricingSectionAudioTokens:
		if metric == "input" {
			recordRequired("1M tokens")
		}
	}
}

// Parse documented rates from the official model page's Pricing section:
// Text tokens, Transcription, Transcription audio duration, and Audio tokens
// (input rate only). Image prices do not represent these route fields.
func parseOpenAITextPricing(markdown string) *openAITextPricing {
	var pricingSection bool
	var pricingHeadings int
	activeKind := pricingSectionNone
	textSec := newOpenAIPricingSection()
	durationSec := newOpenAIPricingSection()
	transcriptionSec := newOpenAIPricingSection()
	audioSec := newOpenAIPricingSection()
	var active *openAIPricingSection
	for _, raw := range strings.Split(markdown, "\n") {
		line := strings.TrimSpace(raw)
		if heading := openAIPricingHeading.FindStringSubmatch(line); heading != nil {
			level, title := len(heading[1]), strings.ToLower(strings.TrimSpace(heading[2]))
			if level <= 2 {
				pricingSection = level == 2 && title == "pricing"
				if pricingSection {
					pricingHeadings++
				}
			}
			activeKind, active = pricingSectionNone, nil
			if pricingSection && level == 3 {
				switch title {
				case "text tokens":
					activeKind, active = pricingSectionTextTokens, &textSec
				case "transcription audio duration":
					activeKind, active = pricingSectionTranscriptionDuration, &durationSec
				case "transcription":
					activeKind, active = pricingSectionTranscription, &transcriptionSec
				case "audio tokens":
					activeKind, active = pricingSectionAudioTokens, &audioSec
				}
			}
			if active != nil {
				active.headings++
				active.expectingSeparator, active.inTable = false, false
			}
			continue
		}
		if active == nil {
			continue
		}
		if activeKind == pricingSectionTextTokens {
			if match := openAIPricingLongContext.FindStringSubmatch(line); match != nil {
				active.longContext = strings.ToUpper(match[1])
			}
			if match := openAIPricingLongContextRates.FindStringSubmatch(line); match != nil {
				threshold, okThreshold := parseOpenAITokenCount(match[1])
				inputRate, okInput := parseOpenAIMilli(match[2])
				outputRate, okOutput := parseOpenAIMilli(match[3])
				if okThreshold && okInput && okOutput && inputRate >= 1 && outputRate >= 1 && inputRate <= maxPriceMultiplier && outputRate <= maxPriceMultiplier {
					active.threshold, active.inputMult, active.outputMult = &threshold, &inputRate, &outputRate
				}
			}
		}
		if !strings.HasPrefix(line, "|") || !strings.HasSuffix(line, "|") || len(line) < 2 {
			active.expectingSeparator, active.inTable = false, false
			continue
		}
		fields := strings.Split(line[1:len(line)-1], "|")
		if len(fields) != 3 {
			active.malformed = true
			continue
		}
		metric := strings.ToLower(strings.TrimSpace(fields[0]))
		price, unit := strings.TrimSpace(fields[1]), strings.TrimSpace(fields[2])
		if active.expectingSeparator {
			if !openAIPricingSeparator.MatchString(metric) || !openAIPricingSeparator.MatchString(price) || !openAIPricingSeparator.MatchString(unit) {
				active.malformed = true
				continue
			}
			active.expectingSeparator, active.inTable = false, true
			continue
		}
		switch {
		case metric == "metric" && strings.EqualFold(price, "price") && strings.EqualFold(unit, "unit"):
			if active.headerSeen {
				active.malformed = true
				continue
			}
			active.headerSeen, active.expectingSeparator = true, true
		case openAIPricingSeparator.MatchString(metric) && openAIPricingSeparator.MatchString(price) && openAIPricingSeparator.MatchString(unit):
			active.malformed = true
		default:
			parseOpenAIPricingRow(activeKind, active, metric, price, unit)
		}
	}
	if pricingHeadings != 1 {
		return nil
	}
	var out openAITextPricing
	var hasTextTokens, hasTranscriptionTokens, hasDuration bool
	if textSec.valid() {
		input, hasInput := textSec.prices["input"]
		output, hasOutput := textSec.prices["output"]
		if hasInput && hasOutput && !(input == 0 && output == 0) {
			hasTextTokens = true
			out.InputPriceNano = new(input)
			out.OutputPriceNano = new(output)
			if value, ok := textSec.prices["cached input"]; ok {
				out.CachedInputPriceNano = new(value)
			}
			if value, ok := textSec.prices["cache writes"]; ok {
				out.CacheWritePriceNano = new(value)
			}
			out.LongContextThresholdTokens = textSec.threshold
			out.LongContextInputMultiplierMilli = textSec.inputMult
			out.LongContextOutputMultiplierMilli = textSec.outputMult
		}
	}
	if transcriptionSec.valid() {
		textIn, hasTextIn := transcriptionSec.prices["text input"]
		textOut, hasTextOut := transcriptionSec.prices["text output"]
		audioIn, hasAudioIn := transcriptionSec.prices["audio input"]
		if !hasTextTokens && hasTextIn && hasTextOut && !(textIn == 0 && textOut == 0) {
			hasTranscriptionTokens = true
			out.InputPriceNano = new(textIn)
			out.OutputPriceNano = new(textOut)
		}
		if hasAudioIn {
			out.AudioInputPriceNano = new(audioIn)
		}
	}
	if audioSec.valid() {
		if audioIn, ok := audioSec.prices["input"]; ok && out.AudioInputPriceNano == nil {
			out.AudioInputPriceNano = new(audioIn)
		}
	}
	if durationSec.valid() {
		if perMinute, ok := durationSec.prices["price"]; ok && perMinute > 0 {
			hasDuration = true
			out.AudioMinutePriceNano = new(perMinute)
		}
	}
	hasIO := out.InputPriceNano != nil && out.OutputPriceNano != nil
	if !hasIO && !hasDuration {
		return nil
	}
	switch {
	case hasTextTokens:
		note := "Standard text-token rates."
		if out.AudioInputPriceNano != nil {
			note += " Includes audio input token rate."
		}
		if hasDuration {
			note += " Includes transcription audio duration rate."
		}
		note += " Cached input, tool fees and alternate service tiers can differ."
		if textSec.longContext != "" {
			note += " Requests above " + textSec.longContext + " input tokens use different rates."
		}
		out.Note = note
	case hasTranscriptionTokens:
		note := "Transcription token rates."
		if out.AudioInputPriceNano != nil {
			note = "Transcription text and audio token rates."
		}
		if hasDuration {
			note += " Includes transcription audio duration rate."
		}
		out.Note = note
	default:
		out.Note = "Transcription audio duration rate."
	}
	return &out
}

func equalOptionalInt64(a, b *int64) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

func equalOpenAIPricing(a, b openAITextPricing) bool {
	return equalOptionalInt64(a.InputPriceNano, b.InputPriceNano) &&
		equalOptionalInt64(a.OutputPriceNano, b.OutputPriceNano) &&
		equalOptionalInt64(a.CachedInputPriceNano, b.CachedInputPriceNano) &&
		equalOptionalInt64(a.CacheWritePriceNano, b.CacheWritePriceNano) &&
		equalOptionalInt64(a.AudioInputPriceNano, b.AudioInputPriceNano) &&
		equalOptionalInt64(a.AudioMinutePriceNano, b.AudioMinutePriceNano) &&
		equalOptionalInt64(a.LongContextThresholdTokens, b.LongContextThresholdTokens) &&
		equalOptionalInt64(a.LongContextInputMultiplierMilli, b.LongContextInputMultiplierMilli) &&
		equalOptionalInt64(a.LongContextOutputMultiplierMilli, b.LongContextOutputMultiplierMilli) &&
		a.Note == b.Note
}

func isDirectOpenAIPricingProvider(protocol, baseURL string) bool {
	if protocol != ProtocolOpenAI || !isOfficialOpenAIBaseURL(baseURL) {
		return false
	}
	base, err := normalizeBaseURL(baseURL, "https://api.openai.com/v1")
	if err != nil || base.RawQuery != "" || base.ForceQuery || base.RawPath != "" {
		return false
	}
	switch base.Path {
	case "/v1", "/v1/chat/completions", "/v1/responses", "/v1/models":
		return true
	}
	return false
}

func (c *openAIDocsCatalog) pricing(model string, now time.Time) *openAIDoc {
	c.mu.Lock()
	defer c.mu.Unlock()
	var match *openAIDoc
	for _, entry := range c.entries {
		doc := entry.Doc
		if doc == nil || doc.ModelID != model || !doc.PricingParsed || doc.Pricing == nil || entry.Err != "" || now.Sub(doc.FetchedAt) >= openAIDocsTTL {
			continue
		}
		if match != nil && !equalOpenAIPricing(*match.Pricing, *doc.Pricing) {
			// Competing official pages for one exact model disagree.
			return nil
		}
		if match == nil || doc.FetchedAt.After(match.FetchedAt) || (doc.FetchedAt.Equal(match.FetchedAt) && doc.URL < match.URL) {
			match = doc
		}
	}
	return match
}

func (c *openAIDocsCatalog) withPricingMetadata(raw json.RawMessage, protocol, baseURL, model string, now time.Time) json.RawMessage {
	var root map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil || root == nil {
		return raw
	}
	// Only a trusted document can populate this gateway-owned API field.
	_, changed := root[documentedPricingKey]
	delete(root, documentedPricingKey)
	if isDirectOpenAIPricingProvider(protocol, baseURL) {
		if doc := c.pricing(model, now); doc != nil {
			unit := "usd_per_million_tokens"
			if doc.Pricing.InputPriceNano == nil && doc.Pricing.OutputPriceNano == nil && doc.Pricing.AudioMinutePriceNano != nil {
				unit = "usd_per_minute"
			}
			putJSON(root, documentedPricingKey, struct {
				openAITextPricing
				Source    string `json:"source"`
				URL       string `json:"url"`
				Model     string `json:"model"`
				FetchedAt string `json:"fetched_at"`
				Unit      string `json:"unit"`
				CostType  string `json:"cost_type"`
			}{
				openAITextPricing: *doc.Pricing,
				Source:            "official_documentation",
				URL:               doc.URL,
				Model:             doc.ModelID,
				FetchedAt:         doc.FetchedAt.Format(time.RFC3339),
				Unit:              unit,
				CostType:          "paid",
			})
			changed = true
		}
	}
	if !changed {
		return raw
	}
	metadata, _ := json.Marshal(root)
	return metadata
}

// A manual addition or route create may precede the next provider sync. Try
// its exact public model page without waiting on a broad catalog refresh.
func (c *openAIDocsCatalog) refreshPricing(ctx context.Context, client *http.Client, model string) bool {
	if ctx.Err() != nil || !openAIDocsIDPattern.MatchString(model) || c.pricing(model, time.Now()) != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c.refresh(ctx, client, openAIDocsModelBaseURL+model+".md")
	return true
}

type optionalRouteCreatePrice struct {
	value   *int64
	present bool
}

func (price *optionalRouteCreatePrice) UnmarshalJSON(raw []byte) error {
	price.present = true
	return json.Unmarshal(raw, &price.value)
}

func wantsRoutePricingDefaults(in RouteInput) bool {
	inputOmitted := in.InputPriceNano == nil && !in.inputPriceSpecified
	outputOmitted := in.OutputPriceNano == nil && !in.outputPriceSpecified
	// A paid route sent with no price at all (e.g. null token prices for a
	// duration-billed model) also takes the documented rates.
	noPrice := in.InputPriceNano == nil && in.OutputPriceNano == nil && in.Pricing == nil
	return in.CostType == "" || (in.CostType == "paid" && (inputOmitted || outputOmitted || noPrice))
}

func routePricingModel(ctx context.Context, db configDB, modelID int64) (model, protocol, baseURL string, err error) {
	err = db.QueryRowContext(ctx, `SELECT pm.upstream_model,p.protocol,p.base_url FROM provider_models pm JOIN providers p ON p.id=pm.provider_id WHERE pm.id=?`, modelID).Scan(&model, &protocol, &baseURL)
	return model, protocol, baseURL, err
}

func (s *Server) refreshRouteModelPricing(ctx context.Context, modelID int64) bool {
	model, protocol, baseURL, err := routePricingModel(ctx, s.store.DB(), modelID)
	if err != nil || !isDirectOpenAIPricingProvider(protocol, baseURL) {
		return false
	}
	return officialOpenAIDocs.refreshPricing(ctx, s.gateway.httpClient(3*time.Second), model)
}
