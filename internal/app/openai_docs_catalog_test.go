package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Synthetic names/limits deliberately ensure the parser has no model profiles.
const openAIDocsFixture = `# Example model
Model ID: ` + "`example-current`" + `

## Pricing
500,000 context window
999,999 max output tokens

## Model details
- Input modalities: text, image
- Output modalities: text
- 123,456 context window
- 7,890 max output tokens

` + "`reasoning.effort` supports `low`, `medium` (default), `high`, and `max`." + `

## Endpoints
| Endpoint | Route | Support |
| Chat Completions | ` + "`v1/chat/completions`" + ` | Supported |
| Responses | ` + "`v1/responses`" + ` | Supported |
| Embeddings | ` + "`v1/embeddings`" + ` | Not supported |

## Supported features
- Streaming: Supported
- Function calling: Supported
Function calling is supported only in the Responses API.

## Snapshots
- Default snapshot: ` + "`example-current-2026-11-05`" + `
- Older snapshot: ` + "`example-current-2026-01-01`" + `
`

type openAIDocsRoundTripper func(*http.Request) (*http.Response, error)

func (f openAIDocsRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func openAIDocsResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func openAIDocsModel(id string) DiscoveredModel {
	return DiscoveredModel{ID: id, Metadata: json.RawMessage(`{"id":"` + id + `"}`), Capabilities: unknownCapabilities()}
}

func openAIDocsObject(t *testing.T, model DiscoveredModel) map[string]json.RawMessage {
	t.Helper()
	var root map[string]json.RawMessage
	if err := json.Unmarshal(model.Metadata, &root); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestOpenAIDocsParserUsesExplicitCurrentSpecifications(t *testing.T) {
	doc, err := parseOpenAIDoc("https://developers.openai.com/api/docs/models/example-current.md", []byte(openAIDocsFixture), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if doc.Context == nil || *doc.Context != 123456 || doc.Output == nil || *doc.Output != 7890 {
		t.Fatalf("wrong documented limits: %+v", doc)
	}
	if got := strings.Join(doc.Efforts, ","); got != "low,medium,high,max" {
		t.Fatalf("efforts = %q", got)
	}
	if !doc.Caps["chat"] || !doc.Caps["streaming"] || doc.Caps["tools"] || !doc.NativeResponses["tools"] {
		t.Fatalf("endpoint capabilities: %+v", doc)
	}
	if doc.Caps["input_audio"] || !doc.Caps["input_image"] || doc.Caps["output_image"] {
		t.Fatalf("modalities: %+v", doc.Caps)
	}
	if len(doc.IDs) != 2 || len(doc.ObservedIDs) != 3 || doc.DefaultSnapshot != "example-current-2026-11-05" {
		t.Fatalf("snapshot binding: %+v", doc)
	}
	if len(doc.SHA256) != 64 {
		t.Fatalf("missing content digest: %q", doc.SHA256)
	}
}

func TestOpenAIDocsLiveMarkdownShapes(t *testing.T) {
	fixture := "# Example\nModel ID: `example-current`\n\n" +
		"## Model details\n- Default snapshot: `example-current-2026-11-05`\n- 123,456 context window\n- 7,890 max output tokens\n\n" +
		"`reasoning.effort` supports `low`, `medium` (default), `high`, `xhigh`, and\n`max`.\n\n" +
		"## Supported features\n- streaming\n- function_calling\n\n" +
		"Tool calling requires the Responses API.\n\n" +
		"## Unsupported features\n- fine_tuning\n\n" +
		"## Snapshots\n- `example-current-2026-01-01`\n"
	doc, err := parseOpenAIDoc("https://developers.openai.com/api/docs/models/example-current.md", []byte(fixture), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if doc.DefaultSnapshot != "example-current-2026-11-05" || len(doc.IDs) != 2 {
		t.Fatalf("missed default snapshot in model details: %+v", doc)
	}
	if got := strings.Join(doc.Efforts, ","); got != "low,medium,high,xhigh,max" {
		t.Fatalf("wrapped effort paragraph = %q", got)
	}
	if !doc.Caps["streaming"] || doc.Caps["tools"] || !doc.NativeResponses["tools"] {
		t.Fatalf("bare features / requires Responses note: %+v", doc)
	}
	negative := strings.ReplaceAll(fixture, "## Supported features", "## Unsupported features")
	negative = strings.ReplaceAll(negative, "Tool calling requires the Responses API.", "")
	unsupported, err := parseOpenAIDoc(doc.URL, []byte(negative), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if value, exists := unsupported.Caps["streaming"]; !exists || value {
		t.Fatalf("unsupported feature list lost: %+v", unsupported.Caps)
	}
	if value, exists := unsupported.Caps["tools"]; !exists || value {
		t.Fatalf("unsupported function_calling list lost: %+v", unsupported.Caps)
	}
}

func TestOpenAIDocsMissingExactSpecificationsExplainWhy(t *testing.T) {
	doc, err := parseOpenAIDoc("https://developers.openai.com/api/docs/models/example-current.md", []byte(openAIDocsFixture), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	catalog := newOpenAIDocsCatalog()
	catalog.entries[doc.URL] = &openAIDocsEntry{Doc: doc}
	directURL := "https://developers.openai.com/api/docs/models/unpublished-model.md"
	catalog.entries[directURL] = &openAIDocsEntry{Err: "documentation returned HTTP 404"}
	for _, id := range []string{"example-current-2026-01-01", "unpublished-model", "unknown-model"} {
		result := catalog.apply(openAIDocsModel(id), time.Now())
		root := openAIDocsObject(t, result)
		var status map[string]any
		if err := json.Unmarshal(root["gateway_documentation_status"], &status); err != nil {
			t.Fatal(err)
		}
		if status["reason"] != "no_exact_documented_spec" || status["inference_tested"] != false || root["context_window_tokens"] != nil || root["gateway_documented_profile"] != nil {
			t.Fatalf("unknown specification provenance: %s", result.Metadata)
		}
		if id == "example-current-2026-01-01" && status["historical_snapshot_documents"] == nil {
			t.Fatalf("lost historical document evidence: %v", status)
		}
		if id == "unpublished-model" && (status["error"] != "documentation returned HTTP 404" || status["attempted_url"] != directURL) {
			t.Fatalf("lost direct documentation error: %v", status)
		}
	}
}

func TestOpenAIDocsUnknownPropertiesAndHistoricalSnapshotsStayUnknown(t *testing.T) {
	doc, err := parseOpenAIDoc("https://developers.openai.com/api/docs/models/example-current.md", []byte(openAIDocsFixture), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	catalog := newOpenAIDocsCatalog()
	catalog.entries[doc.URL] = &openAIDocsEntry{Doc: doc}
	for _, id := range []string{"example-current-2026-01-01", "unpublished-model"} {
		root := openAIDocsObject(t, catalog.apply(openAIDocsModel(id), time.Now()))
		if root["context_window_tokens"] != nil || root["gateway_documented_profile"] != nil {
			t.Fatalf("fabricated profile for %s: %s", id, root)
		}
	}
	minimal, err := parseOpenAIDoc("https://developers.openai.com/api/docs/models/minimal.md", []byte("# Minimal\nModel ID: `minimal`\n## Pricing\n1,000 context window\n"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if minimal.Context != nil || minimal.Output != nil || len(minimal.Caps) != 0 {
		t.Fatalf("invented sparse properties: %+v", minimal)
	}
	if _, err := parseOpenAIDoc(doc.URL, []byte("# Arbitrary\n## Snapshots\n- `old-snapshot`\n"), time.Now()); err == nil {
		t.Fatal("snapshot-only document treated as current model profile")
	}
}

func TestOpenAIDocsPreservesUpstreamFieldsAndAnnotatesOnlyInjectedFields(t *testing.T) {
	doc, err := parseOpenAIDoc("https://developers.openai.com/api/docs/models/example-current.md", []byte(openAIDocsFixture), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	catalog := newOpenAIDocsCatalog()
	catalog.entries[doc.URL] = &openAIDocsEntry{Doc: doc}
	model := openAIDocsModel("example-current")
	model.Metadata = json.RawMessage(`{"id":"example-current","context_length":4242,"supports_tools":true,"supported_endpoints":{"custom":true}}`)
	result := catalog.apply(model, time.Now())
	root := openAIDocsObject(t, result)
	if root["context_window_tokens"] != nil || string(root["context_length"]) != "4242" || string(root["supports_tools"]) != "true" {
		t.Fatalf("overwrote upstream metadata: %s", result.Metadata)
	}
	if string(root["supported_endpoints"]) != `{"custom":true}` {
		t.Fatalf("overwrote actual endpoints: %s", result.Metadata)
	}
	var profile struct {
		Source          string          `json:"source"`
		Fields          map[string]bool `json:"fields"`
		InferenceTested bool            `json:"inference_tested"`
		MatchedAs       string          `json:"matched_as"`
	}
	if err := json.Unmarshal(root["gateway_documented_profile"], &profile); err != nil {
		t.Fatal(err)
	}
	if profile.Source != "official_documentation" || profile.Fields["context_window"] || profile.Fields["tools"] || !profile.Fields["max_output"] || profile.Fields["supported_endpoints"] || profile.InferenceTested || profile.MatchedAs != "model_id" {
		t.Fatalf("wrong provenance: %+v", profile)
	}
	alias := catalog.apply(openAIDocsModel(doc.DefaultSnapshot), time.Now())
	var aliasProfile map[string]any
	_ = json.Unmarshal(openAIDocsObject(t, alias)["gateway_documented_profile"], &aliasProfile)
	if aliasProfile["matched_as"] != "default_snapshot" {
		t.Fatalf("alias provenance: %v", aliasProfile)
	}
}

func TestOpenAIDocsIndexStrictOriginAndPaths(t *testing.T) {
	index := `[Example](/api/docs/models/example-current)
[Duplicate](https://developers.openai.com/api/docs/models/example-current.md)
[Other](https://evil.example/api/docs/models/injected.md)
[User](https://user@developers.openai.com/api/docs/models/injected.md)
[Port](https://developers.openai.com:444/api/docs/models/injected.md)
[Query](/api/docs/models/injected.md?secret=x)
[Traversal](/api/docs/models/%2e%2e%2fsecret.md)
[Guide](/api/docs/guides/latest-model)
`
	links := parseOpenAIDocsIndex([]byte(index))
	if len(links) != 1 || links[0] != "https://developers.openai.com/api/docs/models/example-current.md" {
		t.Fatalf("unsafe index links: %v", links)
	}
	for _, raw := range []string{"http://developers.openai.com/api/docs/models/x.md", "https://developers.openai.com.evil/api/docs/models/x.md", "https://developers.openai.com/api/docs/models/x.md#x", "https://developers.openai.com/api/docs/models/x/y.md"} {
		if allowedOpenAIDocsURL(raw) {
			t.Fatalf("allowed %s", raw)
		}
	}
}

func TestOpenAIDocsRefreshCacheAndCredentialIsolation(t *testing.T) {
	catalog := newOpenAIDocsCatalog()
	var mu sync.Mutex
	counts := map[string]int{}
	client := &http.Client{Transport: openAIDocsRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.URL.User != nil {
			t.Error("credentials sent to documentation")
		}
		if req.URL.Host != "developers.openai.com" {
			t.Errorf("unexpected host %s", req.URL.Host)
		}
		mu.Lock()
		counts[req.URL.Path]++
		mu.Unlock()
		if req.URL.String() == openAIDocsIndex {
			return openAIDocsResponse(200, "[Example](/api/docs/models/example-current)"), nil
		}
		return openAIDocsResponse(200, openAIDocsFixture), nil
	})}
	p := Provider{BaseURL: "https://api.openai.com/v1", Protocol: ProtocolOpenAI, APIKey: "never-send-this-to-docs"}
	for i := 0; i < 2; i++ {
		result := catalog.enrich(context.Background(), p, client, DiscoveryResult{Models: []DiscoveredModel{openAIDocsModel("example-current")}})
		if openAIDocsObject(t, result.Models[0])["max_output_tokens"] == nil {
			t.Fatal("missing documentation")
		}
	}
	if counts["/api/docs/models/all.md"] != 1 || counts["/api/docs/models/example-current.md"] != 1 {
		t.Fatalf("cache missed: %v", counts)
	}
	before := len(counts)
	_ = catalog.enrich(context.Background(), Provider{BaseURL: "https://thirdparty.example/v1"}, client, DiscoveryResult{Models: []DiscoveredModel{openAIDocsModel("example-current")}})
	if len(counts) != before {
		t.Fatal("third-party provider caused documentation traffic")
	}
}

func TestOpenAIDocsConcurrentColdDiscoverySharesCompletedFetches(t *testing.T) {
	catalog := newOpenAIDocsCatalog()
	indexStarted, modelStarted := make(chan struct{}), make(chan struct{})
	releaseIndex, releaseModel := make(chan struct{}), make(chan struct{})
	var indexOnce, modelOnce, releaseIndexOnce, releaseModelOnce sync.Once
	defer releaseIndexOnce.Do(func() { close(releaseIndex) })
	defer releaseModelOnce.Do(func() { close(releaseModel) })
	var mu sync.Mutex
	counts := map[string]int{}
	client := &http.Client{Transport: openAIDocsRoundTripper(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		counts[req.URL.Path]++
		mu.Unlock()
		if req.URL.String() == openAIDocsIndex {
			indexOnce.Do(func() { close(indexStarted) })
			select {
			case <-releaseIndex:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
			return openAIDocsResponse(200, "[Example](/api/docs/models/example-current)"), nil
		}
		modelOnce.Do(func() { close(modelStarted) })
		select {
		case <-releaseModel:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
		return openAIDocsResponse(200, openAIDocsFixture), nil
	})}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	p := Provider{BaseURL: "https://api.openai.com/v1", Protocol: ProtocolOpenAI}
	results := make(chan DiscoveryResult, 2)
	discover := func() {
		results <- catalog.enrich(ctx, p, client, DiscoveryResult{Models: []DiscoveredModel{openAIDocsModel("example-current")}})
	}
	go discover()
	select {
	case <-indexStarted:
	case <-ctx.Done():
		t.Fatal("index fetch never started")
	}
	go discover()
	// The index stays blocked so a concurrent discovery must join its flight.
	select {
	case result := <-results:
		t.Fatalf("discovery returned before shared index completed: %+v", result)
	case <-time.After(50 * time.Millisecond):
	}
	releaseIndexOnce.Do(func() { close(releaseIndex) })
	select {
	case <-modelStarted:
	case <-ctx.Done():
		t.Fatal("model fetch never started")
	}
	// Both discoveries must also await the shared model-page fetch.
	select {
	case result := <-results:
		t.Fatalf("discovery returned before shared model completed: %+v", result)
	case <-time.After(50 * time.Millisecond):
	}
	releaseModelOnce.Do(func() { close(releaseModel) })
	for i := 0; i < 2; i++ {
		select {
		case result := <-results:
			if len(result.Models) != 1 || string(openAIDocsObject(t, result.Models[0])["max_output_tokens"]) != "7890" {
				t.Fatalf("concurrent discovery missed shared documentation: %+v", result)
			}
		case <-ctx.Done():
			t.Fatal("shared documentation fetch did not unblock discovery")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if counts["/api/docs/models/all.md"] != 1 || counts["/api/docs/models/example-current.md"] != 1 {
		t.Fatalf("duplicate cold-cache fetches: %v", counts)
	}
}

func TestOpenAIDocsFailureBackoffAndStalePersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "official-model-docs.json")
	catalog := newOpenAIDocsCatalog()
	if err := catalog.configureCache(path); err != nil {
		t.Fatal(err)
	}
	doc, err := parseOpenAIDoc("https://developers.openai.com/api/docs/models/example-current.md", []byte(openAIDocsFixture), time.Now().Add(-25*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	catalog.entries[doc.URL] = &openAIDocsEntry{Doc: doc}
	calls := 0
	client := &http.Client{Transport: openAIDocsRoundTripper(func(*http.Request) (*http.Response, error) {
		calls++
		return openAIDocsResponse(503, "unavailable"), nil
	})}
	catalog.refresh(context.Background(), client, doc.URL)
	catalog.refresh(context.Background(), client, doc.URL)
	if calls != 1 {
		t.Fatalf("negative cache made %d requests", calls)
	}
	reloaded := newOpenAIDocsCatalog()
	if err := reloaded.configureCache(path); err != nil {
		t.Fatal(err)
	}
	result := reloaded.apply(openAIDocsModel("example-current"), time.Now())
	root := openAIDocsObject(t, result)
	if string(root["max_output_tokens"]) != "7890" {
		t.Fatalf("lost last good documentation: %s", result.Metadata)
	}
	var profile struct {
		Stale     bool   `json:"stale"`
		Error     string `json:"error"`
		FetchedAt string `json:"fetched_at"`
	}
	_ = json.Unmarshal(root["gateway_documented_profile"], &profile)
	if !profile.Stale || profile.Error != "documentation returned HTTP 503" || profile.FetchedAt == "" {
		t.Fatalf("lost stale/error evidence: %+v", profile)
	}
	if !reloaded.entries[doc.URL].Next.After(time.Now()) {
		t.Fatal("retry backoff did not survive restart")
	}
}

func TestOpenAIDocsFetchRejectsRedirectAndOversize(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
	}{
		{"redirect", http.StatusFound, ""}, {"oversize", http.StatusOK, strings.Repeat("a", openAIDocsMaxBytes+1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: openAIDocsRoundTripper(func(*http.Request) (*http.Response, error) {
				calls++
				response := openAIDocsResponse(test.status, test.body)
				response.Header.Set("Location", "https://evil.example/steal")
				return response, nil
			})}
			if _, err := fetchOpenAIDocs(context.Background(), client, openAIDocsIndex); err == nil {
				t.Fatal("accepted unsafe response")
			}
			if calls != 1 {
				t.Fatalf("followed redirect: %d requests", calls)
			}
		})
	}
}
