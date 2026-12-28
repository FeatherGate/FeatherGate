package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const openAIDocsIndex = "https://developers.openai.com/api/docs/models/all.md"
const openAIDocsTTL = 24 * time.Hour
const openAIDocsRetry = 2 * time.Minute
const openAIDocsMaxBytes = 2 << 20
const openAIDocsMaxPagesPerSync = 128

// The public documentation catalog does not create model availability or
// inference-test evidence.
type openAIDoc struct {
	URL, SHA256, ModelID string
	FetchedAt            time.Time
	IDs                  []string
	ObservedIDs          []string
	DefaultSnapshot      string
	Context, Output      *int64
	Efforts              []string
	Caps                 map[string]bool
	Endpoints            map[string]bool
	NativeResponses      map[string]bool
	Pricing              *openAITextPricing
	PricingParsed        bool
}

type openAIDocsEntry struct {
	Doc      *openAIDoc
	Links    []string
	Next     time.Time
	Err      string
	Fetching bool
	done     chan struct{}
}

type openAIDocsCatalog struct {
	mu        sync.Mutex
	entries   map[string]*openAIDocsEntry
	slots     chan struct{}
	cachePath string
}

var officialOpenAIDocs = newOpenAIDocsCatalog()

// Configure once during startup with a file beside the gateway database. Only
// parsed public documentation is persisted; no provider or HTTP data is saved.
func configureOpenAIDocsCache(path string) error {
	return officialOpenAIDocs.configureCache(path)
}

func (c *openAIDocsCatalog) configureCache(path string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cachePath = path
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("cannot open documentation cache")
	}
	defer file.Close()
	var saved map[string]*openAIDocsEntry
	decoder := json.NewDecoder(io.LimitReader(file, 8<<20))
	if decoder.Decode(&saved) != nil {
		return errors.New("cannot decode documentation cache")
	}
	for link, entry := range saved {
		if entry == nil || !allowedOpenAIDocsURL(link) {
			continue
		}
		if entry.Doc != nil && (entry.Doc.URL != link || len(entry.Doc.IDs) == 0 || entry.Doc.FetchedAt.IsZero()) {
			continue
		}
		// Old cache files contain parsed model details but no pricing. Make
		// them eligible for refresh without dropping other documented facts.
		if entry.Doc != nil && !entry.Doc.PricingParsed {
			entry.Next = time.Time{}
		}
		entry.Fetching = false
		entry.done = nil
		c.entries[link] = entry
	}
	return nil
}

func (c *openAIDocsCatalog) persistLocked() {
	if c.cachePath == "" {
		return
	}
	body, err := json.Marshal(c.entries)
	if err != nil {
		return
	}
	// The directory already belongs to the application's configured data store.
	file, err := os.CreateTemp(filepath.Dir(c.cachePath), ".openai-docs-*")
	if err != nil {
		return
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if file.Chmod(0600) != nil {
		file.Close()
		return
	}
	_, writeErr := file.Write(body)
	closeErr := file.Close()
	if writeErr == nil && closeErr == nil {
		_ = os.Rename(temporary, c.cachePath)
	}
}

func newOpenAIDocsCatalog() *openAIDocsCatalog {
	return &openAIDocsCatalog{entries: make(map[string]*openAIDocsEntry), slots: make(chan struct{}, 4)}
}

func enrichOpenAIDocumentedCatalog(ctx context.Context, p Provider, client *http.Client, result DiscoveryResult) DiscoveryResult {
	return officialOpenAIDocs.enrich(ctx, p, client, result)
}

func enrichOpenAIDocumentedModel(ctx context.Context, p Provider, client *http.Client, model DiscoveredModel) DiscoveredModel {
	result := enrichOpenAIDocumentedCatalog(ctx, p, client, DiscoveryResult{Models: []DiscoveredModel{model}})
	return result.Models[0]
}

// Merge paths can reapply already fetched evidence without additional I/O.
func enrichCachedOpenAIDocumentedModel(p Provider, model DiscoveredModel) DiscoveredModel {
	if !isOfficialOpenAIBaseURL(p.BaseURL) {
		return model
	}
	return officialOpenAIDocs.apply(model, time.Now())
}

func (c *openAIDocsCatalog) enrich(ctx context.Context, p Provider, client *http.Client, result DiscoveryResult) DiscoveryResult {
	if !isOfficialOpenAIBaseURL(p.BaseURL) || client == nil || len(result.Models) == 0 {
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	c.refresh(ctx, client, openAIDocsIndex)
	c.mu.Lock()
	index := c.entries[openAIDocsIndex]
	var links []string
	if index != nil {
		links = append(links, index.Links...)
	}
	wanted := make(map[string]bool, len(result.Models))
	for _, model := range result.Models {
		wanted[model.ID] = true
	}
	// Prefer exact index slugs. Other canonical pages reveal snapshot aliases;
	// they are fetched incrementally, and successful pages live for 24 hours.
	sort.SliceStable(links, func(i, j int) bool {
		ei, ej := c.entries[links[i]], c.entries[links[j]]
		uncachedI, uncachedJ := ei == nil || ei.Doc == nil, ej == nil || ej.Doc == nil
		if uncachedI != uncachedJ {
			return uncachedI
		}
		a := wanted[openAIDocsSlug(links[i])]
		b := wanted[openAIDocsSlug(links[j])]
		return a && !b
	})
	var pending []string
	now := time.Now()
	for _, link := range links {
		entry := c.entries[link]
		if entry != nil && !entry.Fetching && now.Before(entry.Next) {
			continue
		}
		pending = append(pending, link)
		if len(pending) == openAIDocsMaxPagesPerSync {
			break
		}
	}
	c.mu.Unlock()
	var wg sync.WaitGroup
	for _, link := range pending {
		wg.Add(1)
		go func(link string) { defer wg.Done(); c.refresh(ctx, client, link) }(link)
	}
	wg.Wait()
	for i := range result.Models {
		result.Models[i] = c.apply(result.Models[i], time.Now())
	}
	return result
}

// Reuse the gateway transport (DNS/private-address/proxy protections), but no
// cookie jar, provider headers, credentials, or redirects from its HTTP client.
func fetchOpenAIDocs(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	if !allowedOpenAIDocsURL(rawURL) {
		return nil, errors.New("documentation URL rejected")
	}
	docClient := &http.Client{Transport: client.Transport, Timeout: 12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("documentation request invalid")
	}
	req.Header.Set("Accept", "text/markdown, text/plain;q=0.9")
	resp, err := docClient.Do(req)
	if err != nil {
		return nil, errors.New("documentation request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("documentation returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, openAIDocsMaxBytes+1))
	if err != nil {
		return nil, errors.New("documentation read failed")
	}
	if len(body) > openAIDocsMaxBytes {
		return nil, errors.New("documentation exceeds size limit")
	}
	return body, nil
}

func allowedOpenAIDocsURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "developers.openai.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if u.Path == "/api/docs/models.md" || u.Path == "/api/docs/models/all.md" {
		return true
	}
	const prefix = "/api/docs/models/"
	if !strings.HasPrefix(u.Path, prefix) || !strings.HasSuffix(u.Path, ".md") {
		return false
	}
	slug := strings.TrimSuffix(strings.TrimPrefix(u.Path, prefix), ".md")
	return openAIDocsIDPattern.MatchString(slug)
}

var openAIDocsIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,159}$`)
var openAIDocsLinkPattern = regexp.MustCompile(`\[[^\]]*\]\(([^\s)]+)(?:\s+"[^"]*")?\)`)
var openAIDocsCodePattern = regexp.MustCompile("`([^`]+)`")
var openAIDocsModelPattern = regexp.MustCompile("(?im)^\\s*(?:[-*]\\s*)?(?:\\*\\*)?model id(?:\\*\\*)?\\s*:\\s*`([^`]+)`")
var openAIDocsContextPattern = regexp.MustCompile(`(?i)([0-9][0-9,]*)\s+(?:token\s+)?context window|context window\s*[:|]\s*([0-9][0-9,]*)`)
var openAIDocsOutputPattern = regexp.MustCompile(`(?i)([0-9][0-9,]*)\s+max(?:imum)? output tokens|max(?:imum)? output tokens\s*[:|]\s*([0-9][0-9,]*)`)

func openAIDocsSlug(raw string) string {
	u, _ := url.Parse(raw)
	return strings.TrimSuffix(strings.TrimPrefix(u.Path, "/api/docs/models/"), ".md")
}

func parseOpenAIDocsIndex(body []byte) []string {
	seen := map[string]bool{}
	var out []string
	base, _ := url.Parse(openAIDocsIndex)
	for _, match := range openAIDocsLinkPattern.FindAllStringSubmatch(string(body), -1) {
		ref, err := url.Parse(match[1])
		if err != nil {
			continue
		}
		u := base.ResolveReference(ref)
		u.Fragment = ""
		if strings.HasPrefix(u.Path, "/api/docs/models/") && !strings.HasSuffix(u.Path, ".md") {
			u.Path += ".md"
		}
		link := u.String()
		if link == openAIDocsIndex || link == "https://developers.openai.com/api/docs/models.md" || !allowedOpenAIDocsURL(link) || seen[link] {
			continue
		}
		seen[link] = true
		out = append(out, link)
		if len(out) == 256 {
			break
		}
	}
	return out
}

func (c *openAIDocsCatalog) refresh(ctx context.Context, client *http.Client, link string) {
	c.mu.Lock()
	entry := c.entries[link]
	if entry == nil {
		entry = &openAIDocsEntry{}
		c.entries[link] = entry
	}
	if entry.Fetching {
		done := entry.done
		c.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return
	}
	if time.Now().Before(entry.Next) {
		c.mu.Unlock()
		return
	}
	entry.Fetching = true
	entry.done = make(chan struct{})
	c.mu.Unlock()
	var body []byte
	var err error
	select {
	case c.slots <- struct{}{}:
		body, err = fetchOpenAIDocs(ctx, client, link)
		<-c.slots
	case <-ctx.Done():
		err = errors.New("documentation sync deadline reached")
	}
	var doc *openAIDoc
	var links []string
	if err == nil {
		if link == openAIDocsIndex {
			links = parseOpenAIDocsIndex(body)
			if len(links) == 0 {
				err = errors.New("documentation index has no recognized model links")
			}
		} else {
			doc, err = parseOpenAIDoc(link, body, time.Now().UTC())
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.persistLocked()
	defer func() { close(entry.done); entry.done = nil }()
	entry.Fetching = false
	if err != nil {
		entry.Next = time.Now().Add(openAIDocsRetry)
		entry.Err = err.Error()
		return
	}
	entry.Doc, entry.Links, entry.Err = doc, links, ""
	entry.Next = time.Now().Add(openAIDocsTTL)
}

func openAIDocsNumber(pattern *regexp.Regexp, text string) *int64 {
	match := pattern.FindStringSubmatch(text)
	if len(match) < 2 {
		return nil
	}
	for _, raw := range match[1:] {
		if raw == "" {
			continue
		}
		value, err := strconv.ParseInt(strings.ReplaceAll(raw, ",", ""), 10, 64)
		if err == nil && value > 0 {
			return &value
		}
	}
	return nil
}

func parseOpenAIDoc(link string, body []byte, fetched time.Time) (*openAIDoc, error) {
	text := string(body)
	if strings.Contains(strings.ToLower(text), "<!doctype html") || strings.Contains(strings.ToLower(text), "<html") {
		return nil, errors.New("documentation is not markdown")
	}
	doc := &openAIDoc{URL: link, FetchedAt: fetched, Caps: map[string]bool{}, Endpoints: map[string]bool{}, NativeResponses: map[string]bool{}}
	doc.Efforts = parseOpenAIDocsEfforts(text)
	hash := sha256.Sum256(body)
	doc.SHA256 = hex.EncodeToString(hash[:])
	ids := map[string]bool{}
	modelIDs := openAIDocsModelPattern.FindAllStringSubmatch(text, 2)
	if len(modelIDs) > 0 && openAIDocsIDPattern.MatchString(modelIDs[0][1]) {
		doc.ModelID = modelIDs[0][1]
		ids[doc.ModelID] = true
	}
	section := ""
	var details strings.Builder
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(trimmed, "#") {
			section = strings.ToLower(strings.TrimSpace(strings.TrimLeft(trimmed, "#")))
		}
		if section == "model details" {
			details.WriteString(line)
			details.WriteByte('\n')
		}
		defaultSnapshotLine := strings.HasPrefix(strings.TrimLeft(lower, "-* "), "default snapshot:")
		if strings.Contains(section, "snapshot") || defaultSnapshotLine {
			for _, match := range openAIDocsCodePattern.FindAllStringSubmatch(line, -1) {
				if openAIDocsIDPattern.MatchString(match[1]) {
					ids[match[1]] = true
					if strings.Contains(lower, "default snapshot") || strings.Contains(lower, "default:") || strings.Contains(lower, "(default)") {
						doc.DefaultSnapshot = match[1]
					}
				}
			}
		}
		for _, endpoint := range []string{"chat/completions", "responses", "embeddings", "images/generations", "audio/speech", "audio/transcriptions", "realtime"} {
			if strings.Contains(lower, "v1/"+endpoint) {
				if supported, ok := openAIDocsSupport(lower); ok {
					doc.Endpoints[endpoint] = supported
				}
			}
		}
		if strings.Contains(lower, "input modalities:") {
			openAIDocsModalities(doc.Caps, lower, "input")
		}
		if strings.Contains(lower, "output modalities:") {
			openAIDocsModalities(doc.Caps, lower, "output")
		}
		if strings.Contains(section, "feature") {
			for _, feature := range []struct {
				names []string
				field string
			}{
				{[]string{"streaming"}, "streaming"}, {[]string{"function calling", "function_calling", "tool calling"}, "tools"},
			} {
				for _, name := range feature.names {
					if strings.Contains(lower, name) {
						if supported, ok := openAIDocsSupport(lower); ok {
							doc.Caps[feature.field] = supported
						} else if (strings.HasPrefix(lower, "- ") || strings.HasPrefix(lower, "* ")) && strings.Trim(strings.TrimLeft(lower, "-* "), "`* .") == name {
							if strings.Contains(section, "unsupported") || strings.Contains(section, "not supported") {
								doc.Caps[feature.field] = false
							} else if strings.Contains(section, "supported") {
								doc.Caps[feature.field] = true
							}
						}
					}
				}
			}
		}
	}
	if len(ids) == 0 {
		return nil, errors.New("documentation has no explicit model or snapshot ID")
	}
	for id := range ids {
		doc.ObservedIDs = append(doc.ObservedIDs, id)
	}
	sort.Strings(doc.ObservedIDs)
	// Membership in historical snapshots does not give those snapshots the
	// current model's numeric specifications or capabilities.
	if doc.ModelID != "" {
		doc.IDs = append(doc.IDs, doc.ModelID)
	}
	if doc.DefaultSnapshot != "" && doc.DefaultSnapshot != doc.ModelID {
		doc.IDs = append(doc.IDs, doc.DefaultSnapshot)
	}
	if len(doc.IDs) == 0 {
		return nil, errors.New("documentation has no explicit current model ID")
	}
	doc.Context = openAIDocsNumber(openAIDocsContextPattern, details.String())
	doc.Output = openAIDocsNumber(openAIDocsOutputPattern, details.String())
	if len(modelIDs) == 1 && doc.ModelID != "" {
		doc.Pricing = parseOpenAITextPricing(text)
	}
	doc.PricingParsed = true
	if len(doc.Efforts) > 0 {
		doc.Caps["reasoning"] = true
	}
	if supported, ok := doc.Endpoints["chat/completions"]; ok {
		doc.Caps["chat"] = supported
	}
	if doc.Endpoints["responses"] {
		for _, field := range []string{"streaming", "tools", "reasoning"} {
			if value, ok := doc.Caps[field]; ok {
				doc.NativeResponses[field] = value
			}
		}
	}
	// These capability flags describe Chat Completions. Explicit Responses-only
	// tool support remains visible separately without advertising chat tools.
	lower := strings.ToLower(text)
	for _, feature := range []struct{ field, words string }{
		{"tools", `(?:tools?|function calling)`}, {"streaming", `streaming`}, {"reasoning", `reasoning`},
	} {
		// Stay in a single sentence to avoid combining unrelated endpoint notes.
		pattern := `(?i)` + feature.words + `[^.!?\r\n]{0,100}(?:only[^.!?\r\n]{0,40}responses|responses[^.!?\r\n]{0,40}only|requires?[^.!?\r\n]{0,40}responses)|responses[^.!?\r\n]{0,40}only[^.!?\r\n]{0,80}` + feature.words
		if regexp.MustCompile(pattern).MatchString(lower) {
			doc.NativeResponses[feature.field] = true
			doc.Caps[feature.field] = false
		}
	}
	if chat, known := doc.Endpoints["chat/completions"]; known && !chat {
		for _, field := range []string{"streaming", "tools", "reasoning"} {
			doc.Caps[field] = false
		}
	}
	return doc, nil
}

func parseOpenAIDocsEfforts(text string) []string {
	var paragraph strings.Builder
	var efforts []string
	seen := map[string]bool{}
	flush := func() {
		value := paragraph.String()
		paragraph.Reset()
		if !strings.Contains(value, "reasoning.effort") || !strings.Contains(strings.ToLower(value), "supports") {
			return
		}
		for _, match := range openAIDocsCodePattern.FindAllStringSubmatch(value, -1) {
			switch match[1] {
			case "none", "minimal", "low", "medium", "high", "xhigh", "max":
				if !seen[match[1]] {
					efforts = append(efforts, match[1])
					seen[match[1]] = true
				}
			}
		}
	}
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			flush()
			continue
		}
		if paragraph.Len()+len(line) > 8192 {
			flush()
			continue
		}
		paragraph.WriteString(line)
		paragraph.WriteByte('\n')
	}
	flush()
	return efforts
}

func openAIDocsSupport(line string) (bool, bool) {
	if strings.Contains(line, "not supported") || strings.Contains(line, "unsupported") {
		return false, true
	}
	if strings.Contains(line, "supported") {
		return true, true
	}
	return false, false
}

func openAIDocsModalities(caps map[string]bool, line, direction string) {
	_, values, _ := strings.Cut(line, "modalities:")
	values = strings.Trim(values, " *`|.\r")
	// An explicit complete modalities list gives both positive and negative facts.
	known := map[string]bool{}
	for _, value := range strings.FieldsFunc(values, func(r rune) bool { return r == ',' || r == '/' || r == ' ' || r == '`' }) {
		if value == "text" || value == "image" || value == "audio" || value == "video" {
			known[value] = true
		} else if value != "and" && value != "" {
			return
		}
	}
	if len(known) == 0 {
		return
	}
	for _, modality := range []string{"text", "image", "audio"} {
		caps[direction+"_"+modality] = known[modality]
	}
}

func (c *openAIDocsCatalog) apply(model DiscoveredModel, now time.Time) DiscoveredModel {
	c.mu.Lock()
	var doc *openAIDoc
	var entryErr string
	var indexErr string
	var directErr string
	var historical []map[string]any
	if index := c.entries[openAIDocsIndex]; index != nil {
		indexErr = index.Err
	}
	directURL := "https://developers.openai.com/api/docs/models/" + model.ID + ".md"
	if entry := c.entries[directURL]; entry != nil {
		directErr = entry.Err
	}
	for _, entry := range c.entries {
		if entry.Doc == nil {
			continue
		}
		for _, id := range entry.Doc.IDs {
			if id == model.ID && (doc == nil || (entry.Doc.ModelID == model.ID && doc.ModelID != model.ID) || ((entry.Doc.ModelID == model.ID) == (doc.ModelID == model.ID) && entry.Doc.URL < doc.URL)) {
				doc, entryErr = entry.Doc, entry.Err
			}
		}
		for _, id := range entry.Doc.ObservedIDs {
			if id == model.ID && id != entry.Doc.ModelID && id != entry.Doc.DefaultSnapshot {
				historical = append(historical, map[string]any{"url": entry.Doc.URL, "document_model_id": entry.Doc.ModelID, "matched_as": "historical_snapshot", "fetched_at": entry.Doc.FetchedAt.Format(time.RFC3339), "content_sha256": entry.Doc.SHA256})
			}
		}
	}
	c.mu.Unlock()
	var root map[string]json.RawMessage
	if json.Unmarshal(model.Metadata, &root) != nil || root == nil {
		return model
	}
	if doc == nil {
		var prior map[string]any
		if json.Unmarshal(root["gateway_documented_profile"], &prior) == nil && prior["source"] == "official_documentation" {
			prior["stale"] = true
			prior["error"] = "documentation cache has no current entry"
			putJSON(root, "gateway_documented_profile", prior)
		}
		status := map[string]any{"source": "official_documentation", "url": openAIDocsIndex, "model": model.ID, "reason": "no_exact_documented_spec", "inference_tested": false}
		if indexErr != "" {
			status["index_error"] = indexErr
		}
		if directErr != "" {
			status["error"] = directErr
			status["attempted_url"] = directURL
		}
		if len(historical) > 0 {
			status["historical_snapshot_documents"] = historical
		}
		putJSON(root, "gateway_documentation_status", status)
		model.Metadata, _ = json.Marshal(root)
		return model
	}
	// Clear our prior values so actual upstream aliases always take precedence.
	model.Metadata, model.Capabilities = withoutOfficialOpenAIDocumentedDefaults(model.Metadata, model.Capabilities)
	root = nil
	_ = json.Unmarshal(model.Metadata, &root)
	normalized := normalizeModelMetadata(model.Metadata)
	caps := discoveredCapabilities(ProtocolOpenAI, model.Metadata, model.Capabilities)
	fields := map[string]bool{}
	put := func(key, field string, value any) { putJSON(root, key, value); fields[field] = true }
	if normalized.contextWindow == nil && doc.Context != nil {
		put("context_window_tokens", "context_window", *doc.Context)
	}
	if normalized.maxOutput == nil && doc.Output != nil {
		put("max_output_tokens", "max_output", *doc.Output)
	}
	if normalized.reasoningEfforts == nil && len(doc.Efforts) > 0 {
		put("supported_reasoning_efforts", "reasoning_efforts", doc.Efforts)
	}
	for field, existing := range map[string]string{"chat": caps.Chat, "streaming": caps.Streaming, "tools": caps.Tools, "reasoning": caps.Reasoning,
		"input_text": caps.InputText, "input_image": caps.InputImage, "input_audio": caps.InputAudio, "output_text": caps.OutputText, "output_image": caps.OutputImage} {
		if value, ok := doc.Caps[field]; ok && existing == CapabilityUnknown {
			put(officialOpenAIDocumentedKeys[field], field, value)
		}
	}
	// Preserve actual upstream endpoint metadata as well as canonical fields.
	if _, exists := root["supported_endpoints"]; !exists && len(doc.Endpoints) > 0 {
		put("supported_endpoints", "supported_endpoints", doc.Endpoints)
	}
	if len(doc.NativeResponses) > 0 {
		if _, exists := root["native_responses_capabilities"]; !exists {
			put("native_responses_capabilities", "native_responses_capabilities", doc.NativeResponses)
		}
	}
	matchedAs := "model_id"
	if model.ID != doc.ModelID {
		matchedAs = "default_snapshot"
	}
	putJSON(root, "gateway_documented_profile", map[string]any{
		"source": "official_documentation", "url": doc.URL, "index_url": openAIDocsIndex, "model": model.ID,
		"document_model_id": doc.ModelID, "documented_ids": doc.ObservedIDs, "default_snapshot": doc.DefaultSnapshot, "matched_as": matchedAs, "fetched_at": doc.FetchedAt.Format(time.RFC3339),
		"content_sha256": doc.SHA256, "stale": now.Sub(doc.FetchedAt) >= openAIDocsTTL || entryErr != "", "error": entryErr,
		"index_error": indexErr, "endpoint": "chat/completions", "inference_tested": false, "fields": fields,
	})
	delete(root, "gateway_documentation_status")
	model.Metadata, _ = json.Marshal(root)
	model.Capabilities = discoveredCapabilities(ProtocolOpenAI, model.Metadata, model.Capabilities)
	return model
}
