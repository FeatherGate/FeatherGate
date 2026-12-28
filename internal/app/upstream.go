package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

type Gateway struct {
	store                 *Store
	timeoutUnit           time.Duration // zero uses seconds; tests can scale persisted settings
	adapters              *AdapterRegistry
	allowPrivateUpstreams atomic.Bool
	trustedLoopback       map[netip.AddrPort]struct{}
	lookupNetIP           func(context.Context, string, string) ([]netip.Addr, error)
	clientsMu             sync.Mutex
	clients               map[string]*http.Client
	proxy                 *socks5Proxy
	requireProxy          bool
	logger                *log.Logger
	cooldowns             routeCooldowns
}

func NewGateway(store *Store, adapters *AdapterRegistry, allowPrivate bool, proxyRawURL string, requireProxy bool, logger *log.Logger) (*Gateway, error) {
	proxy, err := parseSOCKS5Proxy(proxyRawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid upstream proxy configuration: %w", err)
	}
	if requireProxy && proxy == nil {
		return nil, errors.New("an upstream proxy is required but GATEWAY_UPSTREAM_PROXY is empty")
	}
	g := &Gateway{
		store:           store,
		adapters:        adapters,
		trustedLoopback: make(map[netip.AddrPort]struct{}),
		lookupNetIP:     net.DefaultResolver.LookupNetIP,
		clients:         make(map[string]*http.Client),
		proxy:           proxy,
		requireProxy:    requireProxy,
		logger:          logger,
	}
	g.allowPrivateUpstreams.Store(allowPrivate)
	if requireProxy {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err = proxy.CheckContext(ctx); err != nil {
			return nil, fmt.Errorf("required upstream proxy is unavailable: %w", err)
		}
	}
	return g, nil
}

func (g *Gateway) httpClient(connect time.Duration) *http.Client {
	allowPrivate := g.allowPrivateUpstreams.Load()
	key := fmt.Sprintf("%d/%t/%t", connect, allowPrivate, g.proxy != nil)
	g.clientsMu.Lock()
	defer g.clientsMu.Unlock()
	if client := g.clients[key]; client != nil {
		return client
	}
	dialer := &net.Dialer{Timeout: connect, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		// Proxying happens in DialContext so IP literals remain subject to the
		// gateway policy and the proxy can apply its own DNS and address checks.
		// http.Transport.Proxy would hide the final destination from this layer.
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			// The connect timeout bounds the whole connect phase. net.Dialer.Timeout
			// only starts once the DNS lookup below has finished, so derive one
			// deadline shared by the lookup and every dial. A non-positive timeout
			// keeps the Dialer's meaning of no explicit bound.
			if connect > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, connect)
				defer cancel()
			}
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			if g.isTrustedLoopback(host, port) {
				return dialer.DialContext(ctx, network, net.JoinHostPort(host, port))
			}
			if g.proxy != nil && !allowPrivate {
				if literal, parseErr := netip.ParseAddr(host); parseErr == nil && blockedUpstreamIP(literal) {
					return nil, errors.New("upstream address is private, local, or otherwise disallowed")
				}
				// The SOCKS5 proxy resolves hostnames. It must reject private
				// results before connecting on behalf of the gateway.
				return g.proxy.DialContext(ctx, dialer, network, net.JoinHostPort(host, port), connect)
			}
			ips, err := g.lookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			if !validUpstreamIPs(ips, allowPrivate) {
				return nil, errors.New("upstream address is private, local, or otherwise disallowed")
			}
			chosen := chooseUpstreamIP(ips, allowPrivate)
			if g.proxy != nil && !blockedUpstreamIP(chosen) {
				return g.proxy.DialContext(ctx, dialer, network, net.JoinHostPort(host, port), connect)
			}
			target := net.JoinHostPort(chosen.String(), port)
			return dialer.DialContext(ctx, network, target)
		},
		ForceAttemptHTTP2: true, MaxIdleConns: 32, MaxIdleConnsPerHost: 8, IdleConnTimeout: 90 * time.Second,
		TLSHandshakeTimeout: connect, ResponseHeaderTimeout: 0, ExpectContinueTimeout: 1 * time.Second,
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	g.clients[key] = client
	return client
}

func (g *Gateway) allowPrivate() bool     { return g.allowPrivateUpstreams.Load() }
func (g *Gateway) setAllowPrivate(v bool) { g.allowPrivateUpstreams.Store(v) }

func (g *Gateway) setTrustedLoopbackUpstreams(raw string) error {
	trusted, err := parseTrustedLoopbackUpstreams(raw)
	if err != nil {
		return err
	}
	g.trustedLoopback = trusted
	return nil
}

func parseTrustedLoopbackUpstreams(raw string) (map[netip.AddrPort]struct{}, error) {
	trusted := make(map[netip.AddrPort]struct{})
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return trusted, nil
	}
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			return nil, errors.New("trusted loopback upstream list contains an empty endpoint")
		}
		endpoint, err := netip.ParseAddrPort(item)
		if err != nil {
			return nil, fmt.Errorf("trusted loopback upstream %q must be an IP address with an explicit port", item)
		}
		address := endpoint.Addr().Unmap()
		if address.Zone() != "" || !address.IsLoopback() || endpoint.Port() == 0 {
			return nil, fmt.Errorf("trusted loopback upstream %q must use a loopback IP and non-zero port", item)
		}
		trusted[netip.AddrPortFrom(address, endpoint.Port())] = struct{}{}
	}
	return trusted, nil
}

func (g *Gateway) isTrustedLoopback(host, port string) bool {
	address, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil || address.Zone() != "" {
		return false
	}
	portNumber, err := strconv.ParseUint(port, 10, 16)
	if err != nil || portNumber == 0 {
		return false
	}
	_, ok := g.trustedLoopback[netip.AddrPortFrom(address.Unmap(), uint16(portNumber))]
	return ok
}

func (g *Gateway) proxyStatus(ctx context.Context) string {
	if g.proxy == nil {
		return "disabled"
	}
	checkCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := g.proxy.CheckContext(checkCtx); err != nil {
		return "unavailable"
	}
	return "ready"
}
func (g *Gateway) CloseUpstreams() {
	g.clientsMu.Lock()
	defer g.clientsMu.Unlock()
	for _, client := range g.clients {
		client.CloseIdleConnections()
	}
	clear(g.clients)
}

var nonPublicUpstreamPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("5f00::/16"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

func blockedUpstreamIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() {
		return true
	}
	for _, prefix := range nonPublicUpstreamPrefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func validUpstreamIPs(ips []netip.Addr, allowPrivate bool) bool {
	if len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if !ip.IsValid() || (!allowPrivate && blockedUpstreamIP(ip)) {
			return false
		}
	}
	return true
}

func chooseUpstreamIP(ips []netip.Addr, allowPrivate bool) netip.Addr {
	var ipv6 netip.Addr
	for _, ip := range ips {
		if !allowPrivate && blockedUpstreamIP(ip) {
			continue
		}
		if ip.Is4() {
			return ip
		}
		if !ipv6.IsValid() {
			ipv6 = ip
		}
	}
	return ipv6
}

type socks5Proxy struct {
	address string
}

func parseSOCKS5Proxy(raw string) (*socks5Proxy, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("proxy URL could not be parsed")
	}
	if !strings.EqualFold(u.Scheme, "socks5") {
		return nil, errors.New("proxy URL scheme must be socks5")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return nil, errors.New("proxy URL must not contain credentials, path, query, or fragment")
	}
	host, port := u.Hostname(), u.Port()
	if host == "" || port == "" {
		return nil, errors.New("proxy URL must contain a host and explicit port")
	}
	portNumber, err := strconv.ParseUint(port, 10, 16)
	if err != nil || portNumber == 0 {
		return nil, errors.New("proxy URL port is invalid")
	}
	ip, parseErr := netip.ParseAddr(host)
	if parseErr != nil || !ip.IsLoopback() {
		return nil, errors.New("proxy must listen on a loopback address")
	}
	return &socks5Proxy{address: net.JoinHostPort(host, port)}, nil
}

func (p *socks5Proxy) CheckContext(ctx context.Context) error {
	dialer := &net.Dialer{}
	conn, stopWatch, err := p.beginHandshake(ctx, dialer, 2*time.Second)
	if err != nil {
		return err
	}
	stopWatch()
	_ = conn.Close()
	return ctx.Err()
}

// Keep the proxy's operational detail private while preserving connection timeout
// and cancellation signals for the public gateway's phase classification.
func proxyHandshakeError(ctx context.Context, err error, message string) error {
	if cause := ctx.Err(); cause != nil {
		return cause
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return context.DeadlineExceeded
	}
	return errors.New(message)
}

func (p *socks5Proxy) beginHandshake(ctx context.Context, dialer *net.Dialer, handshakeTimeout time.Duration) (net.Conn, func(), error) {
	conn, err := dialer.DialContext(ctx, "tcp", p.address)
	if err != nil {
		return nil, nil, proxyHandshakeError(ctx, err, "upstream rule proxy is unavailable")
	}
	stopWatch := interruptConnOnCancel(ctx, conn)
	fail := func(message string) (net.Conn, func(), error) {
		stopWatch()
		_ = conn.Close()
		return nil, nil, proxyHandshakeError(ctx, err, message)
	}
	deadline := time.Now().Add(handshakeTimeout)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	if err = conn.SetDeadline(deadline); err != nil {
		return fail("upstream rule proxy deadline could not be set")
	}
	if err = writeAll(conn, []byte{0x05, 0x01, 0x00}); err != nil {
		return fail("upstream rule proxy greeting failed")
	}
	greeting := make([]byte, 2)
	if _, err = io.ReadFull(conn, greeting); err != nil || greeting[0] != 0x05 || greeting[1] != 0x00 {
		return fail("upstream rule proxy rejected authentication method")
	}
	return conn, stopWatch, nil
}

func interruptConnOnCancel(ctx context.Context, conn net.Conn) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stop:
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done
		})
	}
}

func (p *socks5Proxy) DialContext(ctx context.Context, dialer *net.Dialer, network, target string, handshakeTimeout time.Duration) (net.Conn, error) {
	if !strings.HasPrefix(network, "tcp") {
		return nil, errors.New("upstream proxy supports TCP only")
	}
	targetHost, targetPort, err := net.SplitHostPort(target)
	if err != nil {
		return nil, errors.New("upstream proxy target is invalid")
	}
	targetHost = strings.Trim(targetHost, "[]")
	if targetHost == "" || len(targetHost) > 255 {
		return nil, errors.New("upstream proxy target host is invalid")
	}
	targetIP, ipErr := netip.ParseAddr(targetHost)
	portNumber, err := strconv.ParseUint(targetPort, 10, 16)
	if err != nil || portNumber == 0 {
		return nil, errors.New("upstream proxy target port is invalid")
	}

	conn, stopWatch, err := p.beginHandshake(ctx, dialer, handshakeTimeout)
	if err != nil {
		return nil, err
	}
	defer stopWatch()
	success := false
	defer func() {
		if !success {
			_ = conn.Close()
		}
	}()
	request := []byte{0x05, 0x01, 0x00}
	if ipErr == nil && targetIP.Is4() {
		request = append(request, 0x01)
		request = append(request, targetIP.AsSlice()...)
	} else if ipErr == nil {
		request = append(request, 0x04)
		request = append(request, targetIP.AsSlice()...)
	} else {
		request = append(request, 0x03, byte(len(targetHost)))
		request = append(request, targetHost...)
	}
	request = append(request, byte(portNumber>>8), byte(portNumber))
	if err = writeAll(conn, request); err != nil {
		return nil, proxyHandshakeError(ctx, err, "upstream rule proxy connect request failed")
	}
	reply := make([]byte, 4)
	if _, err = io.ReadFull(conn, reply); err != nil || reply[0] != 0x05 || reply[2] != 0x00 {
		return nil, proxyHandshakeError(ctx, err, "upstream rule proxy returned an invalid response")
	}
	if reply[1] != 0x00 {
		return nil, errors.New("upstream rule proxy could not connect to destination")
	}
	if err = discardSOCKS5Address(conn, reply[3]); err != nil {
		return nil, proxyHandshakeError(ctx, err, "upstream rule proxy returned an invalid bound address")
	}
	stopWatch()
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, contextErr
	}
	if err = conn.SetDeadline(time.Time{}); err != nil {
		return nil, errors.New("upstream rule proxy deadline could not be cleared")
	}
	success = true
	return conn, nil
}

func discardSOCKS5Address(r io.Reader, addressType byte) error {
	size := 0
	switch addressType {
	case 0x01:
		size = 4
	case 0x04:
		size = 16
	case 0x03:
		length := []byte{0}
		if _, err := io.ReadFull(r, length); err != nil {
			return err
		}
		size = int(length[0])
	default:
		return errors.New("unsupported SOCKS5 address type")
	}
	_, err := io.CopyN(io.Discard, r, int64(size+2))
	return err
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

// ValidateChatRequest validates the normalized image-to-chat projection and
// standalone requests. Public wire input is preflighted before typed decode.
func ValidateChatRequest(raw []byte) (ChatRequest, error) {
	if int64(len(raw)) > maxPublicChatRequestBytes {
		return ChatRequest{}, requestBodyAPIError(&http.MaxBytesError{Limit: maxPublicChatRequestBytes})
	}
	return decodeChatRequestWithPolicy(raw, nil)
}

// Public requests have already reserved the parse budget for this server.
func decodeChatRequestWithPolicy(raw []byte, policy *KeyReasoningPolicy) (ChatRequest, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return ChatRequest{}, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_json", Message: "request body is not valid JSON"}
	}
	var req ChatRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return ChatRequest{}, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_request", Message: "request body is invalid"}
	}
	req.Raw = top
	req.Model = strings.TrimSpace(req.Model)
	if req.Model == "" || len(req.Model) > 300 {
		return ChatRequest{}, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_model", Message: "model is required"}
	}
	if outputErr := validateOutputRequest(&req); outputErr != nil {
		return ChatRequest{}, outputErr
	}
	if len(req.Messages) == 0 {
		return ChatRequest{}, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_messages", Message: "messages must be a non-empty array"}
	}
	totalAudioParts := 0
	totalAudioBytes := 0
	totalImageParts := 0
	totalImageBytes := 0
	for i, m := range req.Messages {
		switch m.Role {
		case "system", "developer", "user", "assistant", "tool":
		default:
			return ChatRequest{}, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_messages", Message: fmt.Sprintf("messages[%d].role is unsupported", i)}
		}
		content, stats, contentErr := normalizeChatMessageContent(m.Content, m.Role)
		if contentErr != nil {
			code := "unsupported_content"
			message := contentErr.Error()
			status := http.StatusBadRequest
			var validation *chatContentValidationError
			if errors.As(contentErr, &validation) {
				code = validation.code
				if code == "audio_too_large" || code == "image_too_large" {
					status = http.StatusRequestEntityTooLarge
				}
			}
			return ChatRequest{}, &APIError{Status: status, Type: "invalid_request_error", Code: code, Message: fmt.Sprintf("messages[%d].content: %s", i, message)}
		}
		if m.Content != nil {
			req.Messages[i].Content = content
		}
		req.RequiresText = req.RequiresText || stats.hasText
		req.RequiresImage = req.RequiresImage || stats.hasImage
		req.RequiresAudio = req.RequiresAudio || stats.hasAudio
		totalAudioParts += stats.audioParts
		totalAudioBytes += stats.audioDecodedBytes
		totalImageParts += stats.imageParts
		totalImageBytes += stats.imageDecodedBytes
		if totalAudioParts > maxChatAudioParts {
			return ChatRequest{}, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "too_many_audio_parts", Message: fmt.Sprintf("at most %d input_audio parts are allowed", maxChatAudioParts)}
		}
		if totalAudioBytes > maxChatAudioTotalDecodedBytes {
			return ChatRequest{}, &APIError{Status: http.StatusRequestEntityTooLarge, Type: "invalid_request_error", Code: "audio_too_large", Message: fmt.Sprintf("combined audio input must be at most %d MiB", maxChatAudioTotalDecodedBytes>>20)}
		}
		if totalImageParts > maxChatImageParts {
			return ChatRequest{}, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "too_many_image_parts", Message: fmt.Sprintf("at most %d image_url parts are allowed", maxChatImageParts)}
		}
		if totalImageBytes > maxChatImageTotalDecodedBytes {
			return ChatRequest{}, &APIError{Status: http.StatusRequestEntityTooLarge, Type: "invalid_request_error", Code: "image_too_large", Message: fmt.Sprintf("combined image input must be at most %d MiB", maxChatImageTotalDecodedBytes>>20)}
		}
		if m.Role == "tool" && m.ToolCallID == "" {
			return ChatRequest{}, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_messages", Message: "tool messages require tool_call_id"}
		}
	}
	if req.ReasoningEffort != "" {
		forced := false
		if policy != nil {
			rule, _ := resolveKeyReasoningRule(*policy, req.Model)
			forced = rule.Mode == "force" && rule.Effort != "" && rule.Effort != "default" && validReasoningEffort(rule.Effort)
		}
		if !forced {
			req.ReasoningEffort = strings.ToLower(strings.TrimSpace(req.ReasoningEffort))
		}
		// Unknown strings are handled as an audited upstream-default fallback.
		// JSON types, message structure, ACLs and media validation remain strict.
	}
	if req.RequiresImageOutput && req.RequiresAudio {
		return ChatRequest{}, imageRequestError("image_audio_not_supported", "image generation cannot be combined with audio input")
	}
	return req, nil
}

func filterRoutes(routes []Route, req ChatRequest) []Route {
	out := make([]Route, 0, len(routes))
	needsTools := len(req.Tools) > 0 || hasSemanticValue(req.ToolChoice)
	needsReasoning := req.ReasoningEffort != "" && req.ReasoningEffort != "default"
	for _, r := range routes {
		if !r.Enabled || !r.Available || r.ProviderStatus != "ready" || r.ProviderAPIKey == "" {
			continue
		}
		if req.transcription != nil || req.decisions {
			if r.ProviderProtocol == ProtocolOpenAI {
				out = append(out, r)
			}
			continue
		}
		if r.Capabilities.Chat == CapabilityUnsupported {
			continue
		}
		if req.RequiresImageOutput {
			if r.ProviderProtocol != ProtocolOpenAI || r.Capabilities.OutputImage != CapabilitySupported {
				continue
			}
		}
		if req.RequiresImageOutput && req.RequiresTextOutput && r.Capabilities.OutputText == CapabilityUnsupported {
			continue
		}
		if req.RequiresText && r.Capabilities.InputText == CapabilityUnsupported {
			continue
		}
		// Unknown is deliberately not eligible for image or audio. Sending a multi-MiB
		// payload to an unverified route is expensive and could otherwise trigger
		// fallbacks that silently discard the non-text input.
		if req.RequiresImage && (r.Capabilities.InputImage != CapabilitySupported || (!req.RequiresImageOutput && r.Capabilities.OutputText != CapabilitySupported)) {
			continue
		}
		if req.RequiresAudio && (r.Capabilities.InputAudio != CapabilitySupported || r.Capabilities.OutputText != CapabilitySupported) {
			continue
		}
		if !req.RequiresImageOutput && !req.RequiresImage && !req.RequiresAudio && r.Capabilities.OutputText == CapabilityUnsupported {
			continue
		}
		if req.Stream && r.Capabilities.Streaming == CapabilityUnsupported {
			continue
		}
		if needsTools && r.Capabilities.Tools == CapabilityUnsupported {
			continue
		}
		if needsReasoning && r.Capabilities.Reasoning == CapabilityUnsupported {
			continue
		}
		if needsReasoning && !routeAcceptsReasoningEffort(r, req.ReasoningEffort) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func noEligibleRoutesError(req ChatRequest) error {
	if req.transcription != nil {
		return transcriptionError("unsupported_endpoint", "audio transcriptions require an available OpenAI-compatible route")
	}
	if req.decisions {
		return decisionsError("unsupported_endpoint", "decisions require an available OpenAI-compatible route")
	}
	if req.RequiresImageOutput {
		return imageRequestError("no_compatible_routes", "no enabled OpenAI-compatible route is confirmed to support image output and the requested inputs")
	}
	if req.RequiresImage && req.RequiresAudio {
		return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "no_compatible_routes", Message: "no enabled route is confirmed to support image and audio input with text output"}
	}
	if req.RequiresImage {
		return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "no_compatible_routes", Message: "no enabled route is confirmed to support image input and text output"}
	}
	if req.RequiresAudio {
		return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "no_compatible_routes", Message: "no enabled route is confirmed to support audio input and text output"}
	}
	return &APIError{Status: http.StatusBadGateway, Type: "upstream_error", Code: "all_routes_failed", Message: "all upstream routes failed"}
}

func mapReasoningEffortForRoute(req ChatRequest, route Route) (ChatRequest, string) {
	from := req.ReasoningEffort
	if from == "" || len(route.ReasoningEffortMap) == 0 {
		return req, ""
	}
	to, ok := route.ReasoningEffortMap[from]
	if !ok || to == from {
		return req, ""
	}
	req.ReasoningEffort = to
	if req.Raw != nil {
		req.Raw = cloneRawMap(req.Raw)
		putJSON(req.Raw, "reasoning_effort", to)
	}
	return req, fmt.Sprintf("reasoning_effort mapped %s -> %s", from, to)
}

type attemptResult struct {
	route       Route
	payload     []byte
	contentType []string
	usage       Usage
	text        string
	attempt     AttemptLog
	images      []GeneratedImage
}

// Both forwarding modes rebuild the attempt from the original reservation.
func (plan routeAttempt) beginAttempt(ctx context.Context, req ChatRequest, i int) (time.Time, AttemptLog) {
	if i > 0 {
		admission.Retry(ctx)
	}
	route := plan.route
	started := time.Now()
	aLog := AttemptLog{Ordinal: i + 1, RouteID: route.ID, RouteAlias: route.Alias, ProviderID: route.ProviderID, ProviderName: route.ProviderName, Status: "failed", Diagnostics: &AttemptDiagnostics{Version: 1}}
	aLog.Reasoning = beginReasoningAttempt(req, route)
	aLog.Reasoning.Fallback = plan.fallback
	recordRouteEffort(aLog.Reasoning, plan)
	return started, aLog
}

func (g *Gateway) ExecuteNonStream(ctx context.Context, req ChatRequest, routes []Route) (result attemptResult, resultAttempts []AttemptLog, resultErr error) {
	executeStarted := time.Now()
	ctx, stopRequest := g.requestTimeoutContext(ctx, executeStarted)
	defer stopRequest()
	defer func() {
		resultErr = finishUpstreamError(ctx, resultAttempts, resultErr)
		finalizeDiagnostics(resultAttempts, resultErr)
	}()
	var attempts []AttemptLog
	semanticFailures := 0
	var preparationValidation *APIError
	var lastDispatched *AttemptLog
	var lastRetryAfter string
	planned := initialRouteAttempts(routes, req)
	if len(planned) == 0 {
		return attemptResult{}, attempts, noEligibleRoutesError(req)
	}
	planned, cooldownErr := g.skipCoolingRoutes(ctx, planned)
	if cooldownErr != nil {
		return attemptResult{}, attempts, cooldownErr
	}
	for i := 0; i < len(planned); i++ {
		if ctx.Err() != nil {
			return attemptResult{}, attempts, classifyDiagnostic(ctx, nil, ctx.Err(), "prepare")
		}
		plan := planned[i]
		route := plan.route
		started, aLog := plan.beginAttempt(ctx, req, i)
		adapter, err := g.adapters.Get(route.ProviderProtocol)
		if err != nil {
			failAttempt(&aLog, ctx, nil, err, "prepare")
			attempts = append(attempts, aLog)
			continue
		}
		to := g.routeTimeouts(ctx, route)
		attemptCtx, stopAttempt := attemptTimeoutContext(ctx, started, to, route)
		cancel := stopAttempt
		attemptReq, mappedChange := mapReasoningEffortForRoute(plan.request, route)
		upReq, changes, err := adapter.BuildChatRequest(attemptCtx, route, attemptReq)
		aLog.Reasoning.MappedEffort = safeReasoningEffortAudit(attemptReq.ReasoningEffort)
		if err == nil && req.transcription == nil && !req.decisions {
			captureReasoningAttempt(aLog.Reasoning, upReq)
			if !forcedReasoningMatches(attemptReq, aLog.Reasoning) {
				err = forcedReasoningError()
				queueReasoningFallback(&planned, plan, req.ReasoningEffort, "adapter_wire_mismatch", 0)
			} else if plan.fallback != nil && !fallbackWireMatches(aLog.Reasoning) {
				err = protocolError("reasoning_fallback_wire_mismatch", "adapter could not prepare an auditable request without reasoning controls")
			}
		}
		changes = append(changes, plan.changes...)
		if mappedChange != "" {
			changes = append(changes, mappedChange)
		}
		aLog.ParameterChanges = changes
		if err == nil {
			err = context.Cause(attemptCtx)
		}
		if err != nil {
			var validation *APIError
			if errors.As(err, &validation) && validation.Status == http.StatusBadRequest && validation.Type == "invalid_request_error" {
				preparationValidation = validation
			}
			var semanticErr *adapterSemanticError
			if errors.As(err, &semanticErr) {
				semanticFailures++
				if !plan.degraded && plan.fallback == nil {
					adapted, adaptations := degradeAdapterRequest(plan.request, route)
					if len(adaptations) > 0 {
						planned = append(planned, routeAttempt{route: route, request: adapted, changes: append(append([]string(nil), plan.changes...), adaptations...), degraded: true, nearestFrom: plan.nearestFrom})
					}
				}
			}
			failAttempt(&aLog, ctx, attemptCtx, err, "prepare")
			cancel()
			aLog.DurationMS = time.Since(started).Milliseconds()
			attempts = append(attempts, aLog)
			continue
		}
		if req.transcription != nil {
			if isPlaygroundRun(ctx) {
				aLog.UpstreamRequest = req.transcription.debugRequest(upReq.Method, upReq.URL.String(), route)
			}
		} else {
			captureUpstreamRequest(ctx, &aLog, upReq, route.ProviderAPIKey)
		}
		settleRequest(attemptCtx, attemptReq, plan.degraded || i+1 < len(planned), false)
		// Preparation failures on later routes must not replace the last
		// dispatched attempt, and a new transport failure must clear its status.
		lastDispatched, lastRetryAfter = &aLog, ""
		aLog.Reasoning.DispatchState = "dispatch_attempted"
		dispatched := time.Now()
		attemptCtx.Value(upstreamTimeoutKey{}).(*upstreamTimeoutState).connect.start = dispatched
		if budget := failoverBudget(attemptCtx, to.FailoverAfter, i < len(planned)-1); budget > 0 {
			var stopPhase context.CancelFunc
			cause := &phaseTimeout{errUpstreamFailoverTimeout, timeoutWindow{dispatched, budget}}
			attemptCtx, stopPhase = context.WithDeadlineCause(attemptCtx, dispatched.Add(budget), cause)
			cancel = func() {
				stopPhase()
				stopAttempt()
			}
			upReq = upReq.WithContext(attemptCtx)
		}
		resp, err := g.httpClient(to.Connect).Do(upReq)
		if err != nil {
			err = failAttempt(&aLog, ctx, attemptCtx, err, "headers")
			cancel()
			aLog.DurationMS = time.Since(started).Milliseconds()
			attempts = append(attempts, aLog)
			if ctx.Err() != nil {
				return attemptResult{}, attempts, err
			}
			g.recordRouteFailure(ctx, &aLog, 0, "")
			continue
		}
		aLog.HTTPStatus = resp.StatusCode
		lastRetryAfter = resp.Header.Get("Retry-After")
		captureUpstreamID(&aLog, resp.Header, route.ProviderAPIKey)
		bodyLimit := int64(32 << 20)
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			bodyLimit = maxProviderErrorBodyBytes + 1
		}
		stopClose := closeOnCancel(attemptCtx, resp.Body)
		body, readErr := readProviderBody(attemptCtx, resp, bodyLimit)
		stopClose()
		if readErr != nil {
			// A read cut short by our own timeout or a client cancel reports that cause;
			// a body that arrived complete stays a success even if cancellation follows.
			readErr = streamReadError(attemptCtx, readErr)
		}
		if readErr == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 && int64(len(body)) > bodyLimit {
			readErr = protocolError("upstream_response_too_large", "upstream response exceeds the 32 MiB limit")
		}
		if readErr != nil {
			readErr = failAttempt(&aLog, ctx, attemptCtx, readErr, "response_body")
		}
		resp.Body.Close()
		if readErr != nil {
			cancel()
			aLog.DurationMS = time.Since(started).Milliseconds()
			attempts = append(attempts, aLog)
			if ctx.Err() != nil {
				return attemptResult{}, attempts, readErr
			}
			g.recordRouteFailure(ctx, &aLog, 0, "")
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			cancel()
			failHTTPAttempt(&aLog, resp.StatusCode)
			if req.transcription == nil {
				captureProviderHTTPError(&aLog, resp.Header, body, route.ProviderAPIKey)
			}
			queued := len(planned)
			if req.transcription == nil && !req.decisions && hasReasoningControls(attemptReq) && rejectedReasoningHTTP(resp.StatusCode, body, route.ProviderAPIKey) {
				queueReasoningFallback(&planned, plan, req.ReasoningEffort, "upstream_reasoning_rejected", resp.StatusCode)
			}
			aLog.DurationMS = time.Since(started).Milliseconds()
			attempts = append(attempts, aLog)
			g.recordRouteFailure(ctx, &aLog, resp.StatusCode, lastRetryAfter)
			if isRequestRejection(resp.StatusCode) && len(planned) == queued {
				return attemptResult{}, attempts, allRoutesFailedError(&aLog, lastRetryAfter)
			}
			continue
		}
		var payload []byte
		var usage Usage
		var text string
		if req.transcription != nil {
			payload = body
			usage = transcriptionUsage(resp.Header.Get("Content-Type"), body, route.ProviderAPIKey)
		} else if req.decisions {
			payload = body
			usage = decisionsUsage(resp.Header.Get("Content-Type"), body, route.ProviderAPIKey)
		} else {
			payload, usage, text, err = adapter.DecodeChatResponse(route, req, body)
		}
		var images []GeneratedImage
		if err == nil && req.transcription == nil && !req.decisions && route.ProviderProtocol == ProtocolOpenAI {
			var imageErr error
			images, imageErr = parseGeneratedImages(attemptCtx, payload)
			if req.RequiresImageOutput {
				err = imageErr
				if err == nil && len(images) == 0 {
					err = protocolError("upstream_missing_image", "upstream returned no image for an image generation request")
				}
				if err == nil && req.ExpectedImageCount > 0 && len(images) != req.ExpectedImageCount {
					err = protocolError("upstream_invalid_image", "upstream returned a different image count than requested")
				}
			}
		}
		if err != nil {
			err = streamReadError(attemptCtx, err)
		}
		if err != nil {
			failAttempt(&aLog, ctx, attemptCtx, err, "decode")
			cancel()
			aLog.DurationMS = time.Since(started).Milliseconds()
			attempts = append(attempts, aLog)
			g.recordRouteFailure(ctx, &aLog, 0, "")
			continue
		}
		if req.transcription == nil && !req.decisions && !req.RequiresImageOutput && len(images) == 0 {
			usage = estimateMessageUsage(usage, req.Messages, text, executorEstimate)
		} else if usage.Quality == "estimated" || usage.Quality == "" {
			usage = Usage{Quality: "unknown"}
		}
		cancel()
		if !isPlaygroundRun(ctx) {
			admission.Selected(ctx)
		}
		aLog.Status = "success"
		aLog.DurationMS = time.Since(started).Milliseconds()
		attempts = append(attempts, aLog)
		g.cooldowns.success(route.ID)
		return attemptResult{route: route, payload: payload, contentType: resp.Header.Values("Content-Type"), usage: usage, text: text, attempt: aLog, images: images}, attempts, nil
	}
	if lastDispatched == nil && preparationValidation != nil {
		return attemptResult{}, attempts, preparationValidation
	}
	if semanticFailures == len(planned) {
		return attemptResult{}, attempts, incompatibleRequestError()
	}
	return attemptResult{}, attempts, allRoutesFailedError(lastDispatched, lastRetryAfter)
}

// A route can have a billable result even if a deadline prevents the
// first downstream event. The public handler needs to distinguish this
// from a stream already started by the executor or a transport heartbeat.
func startChatSSE(w http.ResponseWriter, delivery *streamDeliveryTiming) {
	startSSE(w)
	if delivery != nil {
		delivery.chatStarted = true
	}
}

type firstStreamEvent struct {
	// Replaying this event must not acknowledge a later finish that the
	// decoder has already read but the client has not received.
	beforeFinish bool
	signals      streamTimingSignals
	data         []byte
	text         string
	valid, done  bool
	err          error
	receivedAt   time.Time
}

func (g *Gateway) ExecuteStream(ctx context.Context, w http.ResponseWriter, req ChatRequest, routes []Route) (*Route, Usage, string, *int64, []AttemptLog, error) {
	return g.executeStream(ctx, w, req, routes, nil, keepAllText)
}

func (g *Gateway) executeStream(ctx context.Context, w http.ResponseWriter, req ChatRequest, routes []Route, delivery *streamDeliveryTiming, retention textRetention) (resultRoute *Route, resultUsage Usage, resultText string, resultTTFT *int64, resultAttempts []AttemptLog, resultErr error) {
	executeStarted := time.Now()
	ctx, stopRequest := g.requestTimeoutContext(ctx, executeStarted)
	defer stopRequest()
	defer func() {
		resultErr = finishUpstreamError(ctx, resultAttempts, resultErr)
		finalizeDiagnostics(resultAttempts, resultErr)
	}()
	var attempts []AttemptLog
	semanticFailures := 0
	var preparationValidation *APIError
	var multimodalRetryRoutes []Route
	networkAttempts := 0
	var lastDispatched *AttemptLog
	var lastRetryAfter string
	inputRunes := messageRunes(req.Messages, executorEstimate)
	planned := initialRouteAttempts(routes, req)
	if len(planned) == 0 {
		return nil, Usage{Quality: "unknown"}, "", nil, attempts, noEligibleRoutesError(req)
	}
	planned, cooldownErr := g.skipCoolingRoutes(ctx, planned)
	if cooldownErr != nil {
		return nil, Usage{Quality: "unknown"}, "", nil, attempts, cooldownErr
	}
	for i := 0; i < len(planned); i++ {
		if ctx.Err() != nil {
			return nil, Usage{Quality: "unknown"}, "", nil, attempts, classifyDiagnostic(ctx, nil, ctx.Err(), "prepare")
		}
		plan := planned[i]
		route := plan.route
		started, aLog := plan.beginAttempt(ctx, req, i)
		adapter, err := g.adapters.Get(route.ProviderProtocol)
		if err != nil {
			failAttempt(&aLog, ctx, nil, err, "prepare")
			attempts = append(attempts, aLog)
			continue
		}
		to := g.routeTimeouts(ctx, route)
		bounded, stopAttempt := attemptTimeoutContext(ctx, started, to, route)
		attemptCtx, cancelCause := context.WithCancelCause(bounded)
		watchdog := newStreamWatchdog(attemptCtx, cancelCause, to.StreamIdle)
		var stopBodyCancel func()
		cancel := func() {
			watchdog.stop(&aLog, started)
			if stopBodyCancel != nil {
				stopBodyCancel()
			}
			cancelCause(context.Canceled)
			stopAttempt()
		}
		attemptReq, mappedChange := mapReasoningEffortForRoute(plan.request, route)
		upReq, changes, err := adapter.BuildChatRequest(attemptCtx, route, attemptReq)
		aLog.Reasoning.MappedEffort = safeReasoningEffortAudit(attemptReq.ReasoningEffort)
		if err == nil {
			captureReasoningAttempt(aLog.Reasoning, upReq)
			if !forcedReasoningMatches(attemptReq, aLog.Reasoning) {
				err = forcedReasoningError()
				queueReasoningFallback(&planned, plan, req.ReasoningEffort, "adapter_wire_mismatch", 0)
			} else if plan.fallback != nil && !fallbackWireMatches(aLog.Reasoning) {
				err = protocolError("reasoning_fallback_wire_mismatch", "adapter could not prepare an auditable request without reasoning controls")
			}
		}
		changes = append(changes, plan.changes...)
		if mappedChange != "" {
			changes = append(changes, mappedChange)
		}
		aLog.ParameterChanges = changes
		if err == nil {
			err = context.Cause(attemptCtx)
		}
		if err != nil {
			var validation *APIError
			if errors.As(err, &validation) && validation.Status == http.StatusBadRequest && validation.Type == "invalid_request_error" {
				preparationValidation = validation
			}
			var semanticErr *adapterSemanticError
			if errors.As(err, &semanticErr) {
				semanticFailures++
				if !plan.degraded && plan.fallback == nil {
					adapted, adaptations := degradeAdapterRequest(plan.request, route)
					if len(adaptations) > 0 {
						planned = append(planned, routeAttempt{route: route, request: adapted, changes: append(append([]string(nil), plan.changes...), adaptations...), degraded: true, nearestFrom: plan.nearestFrom})
					}
				}
			}
			failAttempt(&aLog, ctx, attemptCtx, err, "prepare")
			cancel()
			aLog.DurationMS = time.Since(started).Milliseconds()
			attempts = append(attempts, aLog)
			continue
		}
		captureUpstreamRequest(ctx, &aLog, upReq, route.ProviderAPIKey)
		networkAttempts++
		lastDispatched, lastRetryAfter = &aLog, ""
		var timing streamOutputTiming
		aLog.Reasoning.DispatchState = "dispatch_attempted"
		hasNext := i < len(planned)-1
		settleRequest(attemptCtx, attemptReq, plan.degraded || hasNext, true)
		attemptCtx.Value(upstreamTimeoutKey{}).(*upstreamTimeoutState).connect.start = time.Now()
		watchdog.headersPending(failoverBudget(attemptCtx, to.FailoverAfter, hasNext))
		resp, err := g.httpClient(to.Connect).Do(upReq)
		if err != nil {
			err = failAttempt(&aLog, ctx, attemptCtx, err, "headers")
			cancel()
			aLog.DurationMS = time.Since(started).Milliseconds()
			attempts = append(attempts, aLog)
			if ctx.Err() != nil {
				return nil, Usage{Quality: "unknown"}, "", nil, attempts, err
			}
			g.recordRouteFailure(ctx, &aLog, 0, "")
			if !streamBudgetExpired(attemptCtx) {
				multimodalRetryRoutes = append(multimodalRetryRoutes, route)
			}
			continue
		}
		// Receiving headers does not reset the dispatch-to-output budget.
		stopBodyCancel = closeOnCancel(attemptCtx, resp.Body)
		timing.headers = time.Now()
		aLog.HTTPStatus = resp.StatusCode
		lastRetryAfter = resp.Header.Get("Retry-After")
		captureUpstreamID(&aLog, resp.Header, route.ProviderAPIKey)
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxProviderErrorBodyBytes+1))
			resp.Body.Close()
			if attemptCtx.Err() != nil {
				failAttempt(&aLog, ctx, attemptCtx, context.Cause(attemptCtx), "response_body")
				cancel()
				aLog.DurationMS = time.Since(started).Milliseconds()
				attempts = append(attempts, aLog)
				g.recordRouteFailure(ctx, &aLog, 0, "")
				continue
			}
			cancel()
			failHTTPAttempt(&aLog, resp.StatusCode)
			queued := len(planned)
			if readErr == nil {
				captureProviderHTTPError(&aLog, resp.Header, body, route.ProviderAPIKey)
				if hasReasoningControls(attemptReq) && rejectedReasoningHTTP(resp.StatusCode, body, route.ProviderAPIKey) {
					queueReasoningFallback(&planned, plan, req.ReasoningEffort, "upstream_reasoning_rejected", resp.StatusCode)
				}
			}
			aLog.DurationMS = time.Since(started).Milliseconds()
			attempts = append(attempts, aLog)
			g.recordRouteFailure(ctx, &aLog, resp.StatusCode, lastRetryAfter)
			if isRequestRejection(resp.StatusCode) && len(planned) == queued {
				return nil, Usage{Quality: "unknown"}, "", nil, attempts, allRoutesFailedError(&aLog, lastRetryAfter)
			}
			continue
		}
		decoder := adapter.NewStreamDecoder(route, attemptReq, resp.Body)
		batch := newStreamBatch(attemptCtx, decoder, watchdog)
		first := batch.first(hasNext)
		if first.err != nil || (!first.valid && first.done) {
			if hasReasoningControls(attemptReq) && rejectedReasoningStream(first.err) {
				queueReasoningFallback(&planned, plan, req.ReasoningEffort, "upstream_reasoning_rejected", 0)
			}
			if first.err != nil {
				if aLog.Diagnostics.ErrorCode == "" {
					first.err = failAttempt(&aLog, ctx, attemptCtx, first.err, "first_event")
				}
			} else {
				first.err = failAttempt(&aLog, ctx, attemptCtx, &diagnosticError{code: "upstream_incomplete_response", stage: "first_event", source: "upstream"}, "first_event")
			}
			snapshotStream(&aLog, decoder, false)
			timing.save(&aLog, started)
			resp.Body.Close()
			cancel()
			aLog.DurationMS = time.Since(started).Milliseconds()
			attempts = append(attempts, aLog)
			// A deadline can race the read of a trusted finish. Never
			// replay a completed attempt, even if delivery cannot start.
			if batch.finishReceived {
				return &route, batch.usage, "", nil, attempts, first.err
			}
			if ctx.Err() != nil {
				return nil, Usage{Quality: "unknown"}, "", nil, attempts, first.err
			}
			g.recordRouteFailure(ctx, &aLog, 0, "")
			var providerErr *providerStreamError
			if !errors.As(first.err, &providerErr) && !streamBudgetExpired(attemptCtx) {
				multimodalRetryRoutes = append(multimodalRetryRoutes, route)
			}
			continue
		}
		timing.firstEvent = first.receivedAt
		if delivery != nil {
			delivery.firstEvent = first.receivedAt
		}
		signals := first.outputSignals()
		timing.observeSignals(signals, first.receivedAt)
		ttft := timing.ttft(executeStarted)
		_, ok := w.(http.Flusher)
		if !ok {
			err = failAttempt(&aLog, ctx, attemptCtx, &diagnosticError{code: "gateway_stream_unsupported", stage: "prepare", source: "gateway"}, "prepare")
			timing.save(&aLog, started)
			resp.Body.Close()
			cancel()
			aLog.DurationMS = time.Since(started).Milliseconds()
			attempts = append(attempts, aLog)
			return nil, Usage{Quality: "unknown"}, "", ttft, attempts, err
		}
		if !isPlaygroundRun(ctx) {
			admission.Selected(ctx)
		}
		startChatSSE(w, delivery)
		output := responseTextCollector{mode: retention}
		writeData := func(data []byte) error {
			if len(data) == 0 {
				return nil
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
				return err
			}
			return http.NewResponseController(w).Flush()
		}
		if err := writeData(first.data); err != nil {
			snapshotStream(&aLog, decoder, false)
			timing.save(&aLog, started)
			err = failAttempt(&aLog, ctx, attemptCtx, err, "downstream_write")
			resp.Body.Close()
			cancel()
			aLog.DurationMS = time.Since(started).Milliseconds()
			attempts = append(attempts, aLog)
			return &route, batch.usage, output.body.String(), ttft, attempts, err
		}
		delivery.observeChatVisibility(signals.visible)
		snapshotStream(&aLog, decoder, !first.beforeFinish && len(first.data) != 0)
		output.append(first.text)
		streamErr := error(nil)
		done := first.done
		for !done {
			event := batch.next(output.body.Cap())
			d, t, isDone, e := event.data, event.text, event.done, event.err
			// Timestamp before any downstream write/flush. Role, usage and finish
			// events still forward immediately without advancing output timing.
			if e == nil {
				signals = event.outputSignals()
				timing.observeSignals(signals, event.receivedAt)
				ttft = timing.ttft(executeStarted)
			}
			snapshotStream(&aLog, decoder, false)
			if e != nil {
				streamErr = failAttempt(&aLog, ctx, attemptCtx, e, "stream")
				break
			}
			if len(d) > 0 {
				if e = writeData(d); e != nil {
					streamErr = failAttempt(&aLog, ctx, attemptCtx, e, "downstream_write")
					break
				}
				delivery.observeChatVisibility(signals.visible)
				snapshotStream(&aLog, decoder, !event.beforeFinish)
			}
			output.append(t)
			done = isDone
		}
		if done && attemptCtx.Err() != nil {
			done = false
			streamErr = failAttempt(&aLog, ctx, attemptCtx, context.Cause(attemptCtx), "stream")
		}
		if done {
			if _, err := io.WriteString(w, "data: [DONE]\n\n"); err != nil {
				streamErr = failAttempt(&aLog, ctx, attemptCtx, err, "downstream_write")
			} else if err := http.NewResponseController(w).Flush(); err != nil {
				streamErr = failAttempt(&aLog, ctx, attemptCtx, err, "downstream_write")
			}
		} else if streamErr != nil && (ctx.Err() == nil || errors.Is(context.Cause(ctx), errUpstreamMaxDurationTimeout)) && aLog.Diagnostics.ErrorSource != "downstream" {
			// HTTP status is already committed; expose a terminal error event
			// without DONE so clients cannot confuse a partial answer with success.
			if aLog.Diagnostics.TimeoutStage != "" {
				publicErr := finishUpstreamError(ctx, append(attempts, aLog), streamErr)
				if writeErr := writeCommittedTimeout(w, publicErr, &aLog); writeErr != nil {
					streamErr = failAttempt(&aLog, ctx, attemptCtx, writeErr, "downstream_write")
				}
			} else {
				errorEvent, _ := json.Marshal(map[string]any{"error": map[string]any{
					"type": "upstream_error", "code": "stream_interrupted",
					"message": aLog.SafeError, "reason": aLog.Diagnostics.ErrorCode,
				}})
				_ = writeData(errorEvent)
			}
		}
		resp.Body.Close()
		cancel()
		batch.usage = output.estimate(batch.usage, inputRunes)
		aLog.DurationMS = time.Since(started).Milliseconds()
		if streamErr == nil && done {
			aLog.Status = "success"
			g.cooldowns.success(route.ID)
		} else if aLog.Diagnostics.ErrorSource == "upstream" {
			g.recordRouteFailure(ctx, &aLog, 0, "")
		}
		timing.save(&aLog, started)
		attempts = append(attempts, aLog)
		return &route, batch.usage, output.body.String(), ttft, attempts, streamErr
	}

	if (req.RequiresImage || req.RequiresAudio) && len(multimodalRetryRoutes) > 0 && len(multimodalRetryRoutes) == networkAttempts {
		if replay := unpaidRoutes(multimodalRetryRoutes); len(replay) > 0 {
			admission.Retry(ctx)
			r, u, text, ttft, logs, err := g.executeMultimodalStreamFallback(ctx, w, req, replay, attempts, executeStarted, delivery)
			return r, u, retention.captured(text), ttft, logs, err
		}
	}
	if lastDispatched == nil && preparationValidation != nil {
		return nil, Usage{Quality: "unknown"}, "", nil, attempts, preparationValidation
	}
	if semanticFailures == len(planned) {
		return nil, Usage{Quality: "unknown"}, "", nil, attempts, incompatibleRequestError()
	}
	return nil, Usage{Quality: "unknown"}, "", nil, attempts, allRoutesFailedError(lastDispatched, lastRetryAfter)
}

const multimodalStreamFallbackChange = "multimodal stream fallback: native upstream stream failed before output; retried with stream=false and synthesized downstream SSE"

// unpaidRoutes limits the replay to routes without a per-token bill: the first
// attempt may already have been charged even though no output arrived.
func unpaidRoutes(routes []Route) []Route {
	out := make([]Route, 0, len(routes))
	for _, route := range routes {
		if route.CostType != "paid" {
			out = append(out, route)
		}
	}
	return out
}

func (g *Gateway) executeMultimodalStreamFallback(ctx context.Context, w http.ResponseWriter, req ChatRequest, routes []Route, attempts []AttemptLog, executeStarted time.Time, delivery *streamDeliveryTiming) (*Route, Usage, string, *int64, []AttemptLog, error) {
	if err := ctx.Err(); err != nil {
		return nil, Usage{Quality: "unknown"}, "", nil, attempts, classifyDiagnostic(ctx, nil, err, "prepare")
	}
	fallbackReq := req
	fallbackReq.Stream = false
	fallbackReq.Raw = cloneRawMap(req.Raw)
	putJSON(fallbackReq.Raw, "stream", false)
	delete(fallbackReq.Raw, "stream_options")

	result, fallbackAttempts, fallbackErr := g.ExecuteNonStream(ctx, fallbackReq, routes)
	ordinalOffset := len(attempts)
	for i := range fallbackAttempts {
		fallbackAttempts[i].Ordinal = ordinalOffset + i + 1
		fallbackAttempts[i].ParameterChanges = append(fallbackAttempts[i].ParameterChanges, multimodalStreamFallbackChange)
		ensureDiagnostics(&fallbackAttempts[i]).Stream = &StreamEvidence{DeliveryMode: "nonstream_synthesized"}
	}
	attempts = append(attempts, fallbackAttempts...)
	if fallbackErr != nil {
		return nil, Usage{Quality: "unknown"}, "", nil, attempts, fallbackErr
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(context.Cause(ctx), errUpstreamMaxDurationTimeout) {
			return nil, result.usage, "", nil, attempts, context.Cause(ctx)
		}
		return &result.route, result.usage, "", nil, attempts, classifyDiagnostic(ctx, nil, err, "prepare")
	}

	events, err := synthesizeChatCompletionSSE(result.payload, wantsStreamUsage(req.Raw))
	if err != nil {
		if len(attempts) > 0 {
			failAttempt(&attempts[len(attempts)-1], ctx, nil, &diagnosticError{code: "gateway_stream_synthesis_failed", stage: "decode", source: "gateway"}, "decode")
		}
		return nil, Usage{Quality: "unknown"}, "", nil, attempts, &APIError{Status: http.StatusBadGateway, Type: "upstream_error", Code: "all_routes_failed", Message: "all upstream routes failed"}
	}
	_, ok := w.(http.Flusher)
	if !ok {
		err = failAttempt(&attempts[len(attempts)-1], ctx, nil, &diagnosticError{code: "gateway_stream_unsupported", stage: "prepare", source: "gateway"}, "prepare")
		return nil, Usage{Quality: "unknown"}, "", nil, attempts, err
	}
	ttft := time.Since(executeStarted).Milliseconds()
	if len(attempts) > 0 {
		attemptTTFT := attempts[len(attempts)-1].DurationMS
		attempts[len(attempts)-1].TTFTMS = &attemptTTFT
	}
	startChatSSE(w, delivery)
	// These events are synthesized locally from a completed non-stream response.
	// Record their choice/forwarding evidence without inventing an upstream SSE
	// terminal marker.
	synthesizedEvidence := newStreamDiagnosticState(openAIExpectedChoices(req.Raw))
	finalAttempt := &attempts[len(attempts)-1]
	cancelled := func(err error) error {
		if errors.Is(context.Cause(ctx), errUpstreamMaxDurationTimeout) {
			publicErr := finishUpstreamError(ctx, attempts, err)
			_ = writeCommittedTimeout(w, publicErr, nil)
			return publicErr
		}
		return failAttempt(finalAttempt, ctx, nil, err, "downstream_write")
	}
	// Upstream usage is evidence even when the client did not ask for a usage
	// event. It is not evidence of native token arrival or upstream SSE DONE.
	var completion struct {
		Usage json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(result.payload, &completion) == nil {
		synthesizedEvidence.observeUsage(parseOpenAIUsage(completion.Usage))
	}
	for _, event := range events {
		if err := ctx.Err(); err != nil {
			err = cancelled(err)
			return &result.route, result.usage, result.text, &ttft, attempts, err
		}
		if delivery != nil && delivery.firstEvent.IsZero() {
			delivery.firstEvent = time.Now()
		}
		var observation struct {
			Choices []json.RawMessage `json:"choices"`
			Usage   json.RawMessage   `json:"usage"`
		}
		if json.Unmarshal(event, &observation) == nil {
			synthesizedEvidence.observeOpenAIChoices(observation.Choices)
			if u := parseOpenAIUsage(observation.Usage); u.InputTokens != nil || u.OutputTokens != nil {
				synthesizedEvidence.usageReceived = true
			}
		}
		evidence := synthesizedEvidence.snapshot()
		evidence.DeliveryMode = "nonstream_synthesized"
		diagnostic := ensureDiagnostics(finalAttempt)
		diagnostic.Stream = &evidence
		if _, err = fmt.Fprintf(w, "data: %s\n\n", event); err != nil {
			err = failAttempt(&attempts[len(attempts)-1], ctx, nil, err, "downstream_write")
			return &result.route, result.usage, result.text, &ttft, attempts, err
		}
		if err = http.NewResponseController(w).Flush(); err != nil {
			err = failAttempt(&attempts[len(attempts)-1], ctx, nil, err, "downstream_write")
			return &result.route, result.usage, result.text, &ttft, attempts, err
		}
		delivery.observeChatForward(event)
	}
	if err := ctx.Err(); err != nil {
		err = cancelled(err)
		return &result.route, result.usage, result.text, &ttft, attempts, err
	}
	if _, err = io.WriteString(w, "data: [DONE]\n\n"); err != nil {
		err = failAttempt(&attempts[len(attempts)-1], ctx, nil, err, "downstream_write")
		return &result.route, result.usage, result.text, &ttft, attempts, err
	}
	if err = http.NewResponseController(w).Flush(); err != nil {
		err = failAttempt(&attempts[len(attempts)-1], ctx, nil, err, "downstream_write")
		return &result.route, result.usage, result.text, &ttft, attempts, err
	}
	// Completion means every synthesized choice and downstream DONE were
	// written and flushed. The upstream response itself was JSON, not SSE.
	ensureDiagnostics(finalAttempt).Stream.CompletionForwarded = ensureDiagnostics(finalAttempt).Stream.AllChoicesFinished
	return &result.route, result.usage, result.text, &ttft, attempts, nil
}

func synthesizeChatCompletionSSE(payload []byte, includeUsage bool) ([][]byte, error) {
	var completion map[string]any
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	if err := decoder.Decode(&completion); err != nil {
		return nil, errors.New("fallback response is invalid JSON")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("fallback response is invalid JSON")
	}
	rawChoices, ok := completion["choices"].([]any)
	if !ok || len(rawChoices) == 0 {
		return nil, errors.New("fallback response contains no choices")
	}
	base := make(map[string]any, len(completion))
	for key, value := range completion {
		if key != "choices" && key != "usage" {
			base[key] = value
		}
	}
	base["object"] = "chat.completion.chunk"
	contentChoices := make([]any, 0, len(rawChoices))
	finishChoices := make([]any, 0, len(rawChoices))
	for _, rawChoice := range rawChoices {
		choice, ok := rawChoice.(map[string]any)
		if !ok {
			return nil, errors.New("fallback response contains an invalid choice")
		}
		message, ok := choice["message"].(map[string]any)
		if !ok {
			return nil, errors.New("fallback response choice contains no message")
		}
		delta := make(map[string]any, len(message))
		for key, value := range message {
			delta[key] = value
		}
		if rawToolCalls, ok := delta["tool_calls"].([]any); ok {
			indexedToolCalls := make([]any, 0, len(rawToolCalls))
			for index, rawToolCall := range rawToolCalls {
				toolCall, ok := rawToolCall.(map[string]any)
				if !ok {
					indexedToolCalls = append(indexedToolCalls, rawToolCall)
					continue
				}
				indexed := make(map[string]any, len(toolCall)+1)
				for key, value := range toolCall {
					indexed[key] = value
				}
				if _, exists := indexed["index"]; !exists {
					indexed["index"] = index
				}
				indexedToolCalls = append(indexedToolCalls, indexed)
			}
			delta["tool_calls"] = indexedToolCalls
		}
		contentChoice := make(map[string]any, len(choice)+1)
		for key, value := range choice {
			if key != "message" && key != "finish_reason" && key != "native_finish_reason" {
				contentChoice[key] = value
			}
		}
		contentChoice["delta"] = delta
		contentChoice["finish_reason"] = nil
		contentChoices = append(contentChoices, contentChoice)

		finishChoice := make(map[string]any, len(choice)+1)
		for key, value := range choice {
			if key != "message" {
				finishChoice[key] = value
			}
		}
		finishChoice["delta"] = map[string]any{}
		finishChoices = append(finishChoices, finishChoice)
	}

	contentEvent := make(map[string]any, len(base)+1)
	finishEvent := make(map[string]any, len(base)+1)
	for key, value := range base {
		contentEvent[key] = value
		finishEvent[key] = value
	}
	contentEvent["choices"] = contentChoices
	finishEvent["choices"] = finishChoices
	contentData, err := json.Marshal(contentEvent)
	if err != nil {
		return nil, err
	}
	finishData, err := json.Marshal(finishEvent)
	if err != nil {
		return nil, err
	}
	events := [][]byte{contentData, finishData}
	if usage, exists := completion["usage"]; includeUsage && exists && usage != nil {
		usageEvent := make(map[string]any, len(base)+2)
		for key, value := range base {
			usageEvent[key] = value
		}
		usageEvent["choices"] = []any{}
		usageEvent["usage"] = usage
		usageData, err := json.Marshal(usageEvent)
		if err != nil {
			return nil, err
		}
		events = append(events, usageData)
	}
	return events, nil
}

func safeHTTPStatus(status int) string { return fmt.Sprintf("upstream returned HTTP %d", status) }
func safeUpstreamError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "upstream timeout"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "upstream timeout"
	}
	return "upstream connection or protocol error"
}
