package app

import (
	"testing"
	"time"
)

// Historical compatibility assertions now obtain evidence from the same
// Markdown parser/cache as production, rather than numeric runtime defaults.
func seedOfficialDocumentationFixture(t *testing.T) {
	t.Helper()
	previous := officialOpenAIDocs
	cache := newOpenAIDocsCatalog()
	now := time.Now().UTC()
	cache.entries[openAIDocsIndex] = &openAIDocsEntry{Next: now.Add(openAIDocsTTL)}
	for _, model := range []string{"gpt-6.1-sol", "gpt-6.1-terra"} {
		url := "https://developers.openai.com/api/docs/models/" + model + ".md"
		efforts := "`low`, `medium`, `high`, `xhigh`, and `max`"
		if model == "gpt-6.1-terra" {
			efforts = "`none`, " + efforts
		}
		markdown := "Model ID: `" + model + "`\n\n`reasoning.effort` supports " + efforts + ".\n\nTool calling requires the Responses API.\n\n## Model details\n- Input modalities: text, image\n- Output modalities: text\n- 1,050,000 context window\n- 128,000 max output tokens\n\n## Endpoints\n| Chat Completions | `v1/chat/completions` | Supported |\n| Responses | `v1/responses` | Supported |\n\n## Supported features\n- streaming\n- function_calling\n"
		doc, err := parseOpenAIDoc(url, []byte(markdown), now)
		if err != nil {
			t.Fatal(err)
		}
		cache.entries[url] = &openAIDocsEntry{Doc: doc, Next: now.Add(openAIDocsTTL)}
	}
	officialOpenAIDocs = cache
	t.Cleanup(func() { officialOpenAIDocs = previous })
}
