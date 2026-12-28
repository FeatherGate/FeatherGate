// docs-audit validates the real public documentation collector without an API
// key or model inference. Only the availability inventory is a local fixture.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/app"
)

type auditTransport struct{ public http.RoundTripper }

func (t auditTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() == "api.openai.com" && r.URL.Path == "/v1/models" {
		ids := []string{"gpt-6.1-sol", "gpt-6.1-terra", "gpt-6-astra", "gpt-4o", "gpt-4o-2024-08-06", "gpt-4o-2024-05-13", "text-embedding-3-large", "gpt-4.1"}
		models := make([]map[string]string, 0, len(ids))
		for _, id := range ids {
			models = append(models, map[string]string{"id": id, "object": "model"})
		}
		body, _ := json.Marshal(map[string]any{"object": "list", "data": models})
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
	}
	if r.URL.Scheme != "https" || r.URL.Hostname() != "developers.openai.com" || r.Header.Get("Authorization") != "" {
		return nil, fmt.Errorf("audit refused unexpected destination or credentials")
	}
	return t.public.RoundTrip(r)
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	client := &http.Client{Transport: auditTransport{public: &http.Transport{Proxy: nil}}, Timeout: 48 * time.Second}
	result, err := app.NewOpenAIAdapter().Discover(ctx, app.Provider{Protocol: app.ProtocolOpenAI, BaseURL: "https://api.openai.com/v1"}, client)
	if err != nil {
		fmt.Fprintln(os.Stderr, "documentation audit failed")
		os.Exit(1)
	}
	models := make([]map[string]any, 0, len(result.Models))
	for _, model := range result.Models {
		models = append(models, map[string]any{"id": model.ID, "metadata": model.Metadata, "capabilities": model.Capabilities})
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"inventory": "synthetic_fixture", "documentation": "real_public_official_fetch", "real_model_calls": 0, "models": models})
}
