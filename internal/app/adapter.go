package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

const maxSSEEventBytes = 2 << 20

// Explicit provider errors are not stream-framing compatibility failures.
type providerStreamError struct {
	protocol, code    string
	message           string // Sanitized administrator-only detail; Error stays static.
	nonstream         bool
	reasoningRejected bool
}

func (e *providerStreamError) Error() string {
	if e.nonstream {
		return e.protocol + " chat response returned an error"
	}
	return e.protocol + " stream returned an error event"
}

// Adapter translates between the gateway's chat API and one upstream protocol.
// Implementations are shared across requests. Treat input maps and slices as
// read-only and keep stream state on individual decoders. See docs/adapter-contract.md.
type Adapter interface {
	Protocol() string
	Discover(context.Context, Provider, *http.Client) (DiscoveryResult, error)
	BuildChatRequest(context.Context, Route, ChatRequest) (*http.Request, []string, error)
	DecodeChatResponse(Route, ChatRequest, []byte) ([]byte, Usage, string, error)
	NewStreamDecoder(Route, ChatRequest, io.Reader) StreamDecoder
}

// ModelDetailDiscoverer is optional because some provider protocols expose
// only a catalog. The admin import flow uses it for one selected model, which
// avoids issuing thousands of detail requests for large provider catalogs.
type ModelDetailDiscoverer interface {
	DiscoverModel(context.Context, Provider, string, *http.Client) (DiscoveredModel, error)
}

type StreamDecoder interface {
	// validOutput allows the executor to select this route. It does not imply
	// model progress. After selection the executor also handles usage and data
	// from events with validOutput=false. done signals the protocol terminal;
	// the executor owns downstream [DONE] and must never retry after committing.
	Next() (data []byte, textDelta string, usage *Usage, validOutput bool, done bool, err error)
}

// StreamProgressReporter optionally reports upstream model progress, including
// reasoning that a decoder does not expose as output. Set the callback before
// the first Next call; it runs synchronously on the decoder's reading goroutine.
type StreamProgressReporter interface {
	SetProgressCallback(func())
}

// Some protocols signal a definitive result before their trailing usage
// and terminal marker. The decoder invokes this callback synchronously,
// once per attempt, independently of generated tokens.
type streamFinishReporter interface {
	setFinishCallback(func())
}

type streamProgressCallback struct {
	callback func()
}

func (p *streamProgressCallback) SetProgressCallback(callback func()) { p.callback = callback }

func (p *streamProgressCallback) reportProgress() {
	if p.callback != nil {
		p.callback()
	}
}

type AdapterRegistry struct{ adapters map[string]Adapter }

func NewAdapterRegistry(adapters ...Adapter) *AdapterRegistry {
	r := &AdapterRegistry{adapters: make(map[string]Adapter, len(adapters))}
	for _, a := range adapters {
		r.adapters[a.Protocol()] = a
	}
	return r
}

func (r *AdapterRegistry) Get(protocol string) (Adapter, error) {
	a, ok := r.adapters[protocol]
	if !ok {
		return nil, fmt.Errorf("unsupported provider protocol %q", protocol)
	}
	return a, nil
}

type SSEReader struct {
	r   *bufio.Reader
	max int
}

func NewSSEReader(r io.Reader) *SSEReader {
	return &SSEReader{r: bufio.NewReaderSize(r, 64*1024), max: maxSSEEventBytes}
}

func (s *SSEReader) Next() (event string, data []byte, err error) {
	// Preserve the original distinction between an event with no data
	// lines and one whose single data line was empty.
	data = []byte{}
	var hasData bool
	size := 0
	for {
		var line []byte
		var readErr error
		for {
			fragment, err := s.r.ReadSlice('\n')
			size += len(fragment)
			if size > s.max {
				return "", nil, protocolError("upstream_event_too_large", "upstream SSE event exceeds size limit")
			}
			line = append(line, fragment...)
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			readErr = err
			break
		}
		if len(line) > 0 {
			line = bytes.TrimRight(line, "\r\n")
			if len(line) == 0 {
				if event != "" || hasData {
					return event, data, nil
				}
				size = 0
				continue
			}
			if line[0] == ':' {
				continue
			}
			name, value, found := bytes.Cut(line, []byte(":"))
			if !found {
				name, value = line, nil
			}
			value = bytes.TrimPrefix(value, []byte(" "))
			switch string(name) {
			case "event":
				event = string(value)
			case "data":
				// line already owns its bytes. Retain a single line directly.
				// Multiple data lines are joined once in wire order, including
				// empty lines, without retaining a slice header per line.
				if hasData {
					data = append(data, '\n')
					data = append(data, value...)
				} else {
					data = nil
					if len(value) != 0 {
						data = value[:len(value):len(value)]
					}
					hasData = true
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) && (event != "" || hasData) {
				return event, data, nil
			}
			return "", nil, readErr
		}
	}
}

func normalizeBaseURL(raw, defaultBase string) (*url.URL, error) {
	if strings.TrimSpace(raw) == "" {
		raw = defaultBase
	}
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("base_url must be an absolute http(s) URL without credentials or fragment")
	}
	return u, nil
}

func endpointURL(base *url.URL, suffix string) string {
	p := strings.TrimRight(base.Path, "/")
	cleanSuffix := "/" + strings.TrimLeft(suffix, "/")
	if strings.HasSuffix(p, "/v1") && strings.HasPrefix(cleanSuffix, "/v1/") {
		cleanSuffix = strings.TrimPrefix(cleanSuffix, "/v1")
	}
	if strings.HasSuffix(p, "/v1beta") && strings.HasPrefix(cleanSuffix, "/v1beta/") {
		cleanSuffix = strings.TrimPrefix(cleanSuffix, "/v1beta")
	}
	c := *base
	c.Path = p + cleanSuffix
	c.RawQuery = ""
	return c.String()
}

// openAIEndpointURL accepts the forms commonly pasted into OpenAI-compatible
// clients: an SDK base URL, a versioned base URL, or a complete models/chat
// endpoint. A base URL is used as-is (the resource is appended without
// inventing /v1); the OpenAI default already includes /v1, while providers
// such as DeepSeek document an unversioned API base.
func openAIEndpointURL(base *url.URL, resource string) string {
	resource = strings.Trim(strings.TrimSpace(resource), "/")
	path := strings.TrimRight(base.Path, "/")
	for _, terminal := range []string{"/chat/completions", "/models", "/responses"} {
		if path == terminal || strings.HasSuffix(path, terminal) {
			path = strings.TrimSuffix(path, terminal) + "/" + resource
			c := *base
			c.Path = path
			c.RawPath = ""
			c.RawQuery = ""
			return c.String()
		}
	}
	return endpointURL(base, "/"+resource)
}

// openAIModelSearchURL derives the non-standard model catalog endpoint used by
// providers such as Cloudflare Workers AI. Its OpenAI-compatible inference base
// ends in /v1, while the catalog is the sibling /models/search resource.
func openAIModelSearchURL(base *url.URL, page, perPage int) string {
	path := strings.TrimRight(base.Path, "/")
	for _, terminal := range []string{"/models/search", "/chat/completions", "/models"} {
		if path == terminal || strings.HasSuffix(path, terminal) {
			path = strings.TrimSuffix(path, terminal)
			break
		}
	}
	if path == "/v1" || strings.HasSuffix(path, "/v1") {
		path = strings.TrimSuffix(path, "/v1")
	}
	c := *base
	c.Path = strings.TrimRight(path, "/") + "/models/search"
	c.RawPath = ""
	query := url.Values{}
	if page > 0 {
		query.Set("page", fmt.Sprintf("%d", page))
	}
	if perPage > 0 {
		query.Set("per_page", fmt.Sprintf("%d", perPage))
	}
	c.RawQuery = query.Encode()
	return c.String()
}

func jsonRequest(ctx context.Context, method, urlValue string, body any) (*http.Request, error) {
	// Check the original root keys before a nested Marshaler can run.
	emptyAudit := knownEmptyReasoning(body)
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, urlValue, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	admission.Encoded(ctx, cap(b))
	if len(b) >= 32<<10 && emptyAudit {
		req.GetBody = func() (io.ReadCloser, error) {
			return noReasoningReplay{bytes.NewReader(b)}, nil
		}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	return req, nil
}

func int64ptr(v int64) *int64 { return &v }

func compactRaw(raw json.RawMessage, limit int) string {
	_ = limit
	var out bytes.Buffer
	if json.Compact(&out, raw) == nil {
		return out.String()
	}
	return string(raw)
}
