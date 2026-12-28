package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordingSOCKS5Proxy struct {
	listener       net.Listener
	forwardAddress string
	mu             sync.Mutex
	targets        []string
	connections    sync.WaitGroup
}

func startRecordingSOCKS5Proxy(t *testing.T, forwardAddress string) *recordingSOCKS5Proxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxy := &recordingSOCKS5Proxy{listener: listener, forwardAddress: forwardAddress}
	go proxy.accept()
	t.Cleanup(func() {
		_ = proxy.listener.Close()
		proxy.connections.Wait()
	})
	return proxy
}

func (p *recordingSOCKS5Proxy) URL() string {
	return "socks5://" + p.listener.Addr().String()
}

func (p *recordingSOCKS5Proxy) Targets() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.targets...)
}

func (p *recordingSOCKS5Proxy) accept() {
	for {
		conn, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.connections.Add(1)
		go func() {
			defer p.connections.Done()
			p.serveConnection(conn)
		}()
	}
}

func (p *recordingSOCKS5Proxy) serveConnection(client net.Conn) {
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	greeting := make([]byte, 2)
	if _, err := io.ReadFull(client, greeting); err != nil || greeting[0] != 0x05 || greeting[1] == 0 {
		return
	}
	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(client, methods); err != nil {
		return
	}
	if err := writeAll(client, []byte{0x05, 0x00}); err != nil {
		return
	}

	header := make([]byte, 4)
	if _, err := io.ReadFull(client, header); err != nil || header[0] != 0x05 || header[1] != 0x01 {
		return
	}
	host := ""
	switch header[3] {
	case 0x01:
		value := make([]byte, net.IPv4len)
		if _, err := io.ReadFull(client, value); err != nil {
			return
		}
		host = net.IP(value).String()
	case 0x04:
		value := make([]byte, net.IPv6len)
		if _, err := io.ReadFull(client, value); err != nil {
			return
		}
		host = net.IP(value).String()
	case 0x03:
		length := []byte{0}
		if _, err := io.ReadFull(client, length); err != nil {
			return
		}
		value := make([]byte, int(length[0]))
		if _, err := io.ReadFull(client, value); err != nil {
			return
		}
		host = string(value)
	default:
		return
	}
	portBytes := make([]byte, 2)
	if _, err := io.ReadFull(client, portBytes); err != nil {
		return
	}
	port := int(portBytes[0])<<8 | int(portBytes[1])
	p.mu.Lock()
	p.targets = append(p.targets, net.JoinHostPort(host, strconv.Itoa(port)))
	p.mu.Unlock()

	upstream, err := net.DialTimeout("tcp", p.forwardAddress, 5*time.Second)
	if err != nil {
		_ = writeAll(client, []byte{0x05, 0x01, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()
	if err = writeAll(client, []byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0}); err != nil {
		return
	}
	_ = client.SetDeadline(time.Time{})

	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(upstream, client)
		if tcp, ok := upstream.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
		close(done)
	}()
	_, _ = io.Copy(client, upstream)
	<-done
}

func TestRuleProxyCoversProbePlaygroundAndPublicModelRequests(t *testing.T) {
	var modelRequests atomic.Int32
	var chatRequests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			modelRequests.Add(1)
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"foreign-model","object":"model"}]}`)
		case "/v1/chat/completions":
			chatRequests.Add(1)
			var requestBody struct {
				Stream bool `json:"stream"`
			}
			_ = json.NewDecoder(r.Body).Decode(&requestBody)
			if requestBody.Stream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"id\":\"proxy-ok\",\"object\":\"chat.completion.chunk\",\"model\":\"foreign-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"proxy-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				return
			}
			_, _ = io.WriteString(w, `{"id":"proxy-ok","object":"chat.completion","model":"foreign-model","choices":[{"index":0,"message":{"role":"assistant","content":"proxy-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	upstreamURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := startRecordingSOCKS5Proxy(t, upstreamURL.Host)

	store := testStore(t)
	baseURL := "http://foreign-models.example.test/v1"
	key, _ := seedGateway(t, store, baseURL, baseURL)
	cfg := Config{
		ListenAddr:    "127.0.0.1:8080",
		DatabasePath:  store.Path(),
		APIHost:       "api.example.invalid",
		AdminHost:     "admin.example.invalid",
		UpstreamProxy: proxy.URL(),
		RequireProxy:  true,
		Version:       "test",
		StartedAt:     time.Now(),
	}
	server, err := NewServer(cfg, store, NewAdapterRegistry(NewOpenAIAdapter(), NewAnthropicAdapter(), NewGeminiAdapter()), false, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.CloseUpstreams)
	server.gateway.lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		t.Fatal("proxy-routed hostname unexpectedly used local DNS")
		return nil, nil
	}
	healthResponse := request(server.Handler(), http.MethodGet, "/health", "127.0.0.1:8080", "", nil)
	if healthResponse.Code != http.StatusOK || !strings.Contains(healthResponse.Body.String(), `"upstream_proxy":"ready"`) {
		t.Fatalf("proxy-ready health status=%d body=%s", healthResponse.Code, healthResponse.Body.String())
	}

	probeBody, _ := json.Marshal(probeInput{BaseURL: baseURL, APIKey: "probe-key", Protocol: ProtocolOpenAI})
	probeRequest := httptest.NewRequest(http.MethodPost, "/admin/api/tools/probe", strings.NewReader(string(probeBody)))
	probeResponse := httptest.NewRecorder()
	server.adminProbe(probeResponse, probeRequest)
	if probeResponse.Code != http.StatusOK || !strings.Contains(probeResponse.Body.String(), `"success":true`) || !strings.Contains(probeResponse.Body.String(), "foreign-model") {
		t.Fatalf("probe status=%d body=%s", probeResponse.Code, probeResponse.Body.String())
	}

	playgroundBody, _ := json.Marshal(playgroundInput{
		TargetType: "temporary",
		BaseURL:    baseURL,
		APIKey:     "playground-key",
		Protocol:   ProtocolOpenAI,
		Request:    json.RawMessage(`{"model":"foreign-model","messages":[{"role":"user","content":"hello"}]}`),
	})
	playgroundRequest := httptest.NewRequest(http.MethodPost, "/admin/api/tools/playground", strings.NewReader(string(playgroundBody)))
	playgroundResponse := httptest.NewRecorder()
	server.adminPlayground(playgroundResponse, playgroundRequest)
	if playgroundResponse.Code != http.StatusOK || !strings.Contains(playgroundResponse.Body.String(), `"success":true`) || !strings.Contains(playgroundResponse.Body.String(), "proxy-ok") {
		t.Fatalf("playground status=%d body=%s", playgroundResponse.Code, playgroundResponse.Body.String())
	}
	var playgroundSource, playgroundRoute, playgroundProvider string
	var playgroundRouteID, playgroundProviderID sql.NullInt64
	if err = store.DB().QueryRow(`SELECT source,actual_route_id,actual_route_alias,provider_id,provider_name FROM request_logs WHERE source='playground'`).Scan(&playgroundSource, &playgroundRouteID, &playgroundRoute, &playgroundProviderID, &playgroundProvider); err != nil {
		t.Fatal(err)
	}
	if playgroundSource != "playground" || playgroundRouteID.Valid || playgroundProviderID.Valid || playgroundRoute != "foreign-model" || playgroundProvider != "temporary" {
		t.Fatalf("temporary Playground route metadata source=%q route_id=%#v route=%q provider_id=%#v provider=%q", playgroundSource, playgroundRouteID, playgroundRoute, playgroundProviderID, playgroundProvider)
	}

	publicBody := []byte(`{"model":"general-chat","stream":true,"messages":[{"role":"user","content":"hello"}]}`)
	publicResponse := request(server.Handler(), http.MethodPost, "/v1/chat/completions", cfg.APIHost, key.DisplayPrefix, publicBody)
	if publicResponse.Code != http.StatusOK || !strings.Contains(publicResponse.Body.String(), "proxy-ok") {
		t.Fatalf("public request status=%d body=%s", publicResponse.Code, publicResponse.Body.String())
	}

	if got := modelRequests.Load(); got != 1 {
		t.Fatalf("proxied model discovery requests=%d, want 1", got)
	}
	if got := chatRequests.Load(); got != 2 {
		t.Fatalf("proxied chat requests=%d, want 2", got)
	}
	targets := proxy.Targets()
	if len(targets) == 0 {
		t.Fatal("SOCKS5 rule proxy received no connections")
	}
	for _, target := range targets {
		if target != "foreign-models.example.test:80" {
			t.Fatalf("proxy target=%q, want hostname for proxy-side rule DNS", target)
		}
	}
	_ = proxy.listener.Close()
	healthResponse = request(server.Handler(), http.MethodGet, "/health", "127.0.0.1:8080", "", nil)
	if healthResponse.Code != http.StatusOK || !strings.Contains(healthResponse.Body.String(), `"status":"degraded"`) || !strings.Contains(healthResponse.Body.String(), `"upstream_proxy":"unavailable"`) {
		t.Fatalf("proxy-down health status=%d body=%s", healthResponse.Code, healthResponse.Body.String())
	}
}

func TestRuleProxyDoesNotBypassPrivateUpstreamBlock(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(upstream.Close)
	upstreamURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := startRecordingSOCKS5Proxy(t, upstreamURL.Host)
	store := testStore(t)
	cfg := Config{UpstreamProxy: proxy.URL(), StartedAt: time.Now()}
	server, err := NewServer(cfg, store, NewAdapterRegistry(NewOpenAIAdapter()), false, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.CloseUpstreams)

	makeRequest := func() *http.Request {
		request, requestErr := http.NewRequestWithContext(context.Background(), http.MethodGet, upstream.URL+"/v1/models", nil)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		return request
	}
	if _, err = server.gateway.httpClient(time.Second).Do(makeRequest()); err == nil {
		t.Fatal("private upstream was accepted through the rule proxy")
	}
	server.gateway.setAllowPrivate(true)
	response, err := server.gateway.httpClient(time.Second).Do(makeRequest())
	if err != nil {
		t.Fatalf("explicitly allowed private upstream failed: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("allowed private upstream status=%d", response.StatusCode)
	}
	server.gateway.setAllowPrivate(false)
	if _, err = server.gateway.httpClient(time.Second).Do(makeRequest()); err == nil {
		t.Fatal("private upstream stayed allowed after policy was disabled")
	}
	if targets := proxy.Targets(); len(targets) != 0 {
		t.Fatalf("private target reached the proxy: %v", targets)
	}
}

func TestTrustedLoopbackUpstreamBypassesProxyOnlyForExactEndpoint(t *testing.T) {
	trustedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(trustedUpstream.Close)
	trustedURL, err := url.Parse(trustedUpstream.URL)
	if err != nil {
		t.Fatal(err)
	}

	untrustedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(untrustedUpstream.Close)

	proxy := startRecordingSOCKS5Proxy(t, trustedURL.Host)
	store := testStore(t)
	cfg := Config{
		UpstreamProxy:            proxy.URL(),
		TrustedLoopbackUpstreams: trustedURL.Host,
		StartedAt:                time.Now(),
	}
	server, err := NewServer(cfg, store, NewAdapterRegistry(NewOpenAIAdapter()), false, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.CloseUpstreams)

	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, trustedUpstream.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.gateway.httpClient(time.Second).Do(request)
	if err != nil {
		t.Fatalf("trusted loopback upstream failed: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("trusted loopback status=%d", response.StatusCode)
	}

	request, err = http.NewRequestWithContext(context.Background(), http.MethodGet, untrustedUpstream.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = server.gateway.httpClient(time.Second).Do(request); err == nil {
		t.Fatal("untrusted loopback endpoint was accepted")
	}
	if targets := proxy.Targets(); len(targets) != 0 {
		t.Fatalf("loopback target reached the SOCKS5 proxy: %v", targets)
	}
}

func TestTrustedLoopbackUpstreamConfigurationIsStrict(t *testing.T) {
	for _, raw := range []string{
		"localhost:18317",
		"127.0.0.1",
		"127.0.0.1:0",
		"8.8.8.8:53",
		"127.0.0.1:18317,",
		"[fe80::1]:18317",
	} {
		t.Run(raw, func(t *testing.T) {
			store := testStore(t)
			cfg := Config{TrustedLoopbackUpstreams: raw, StartedAt: time.Now()}
			if _, err := NewServer(cfg, store, NewAdapterRegistry(NewOpenAIAdapter()), false, log.New(io.Discard, "", 0)); err == nil {
				t.Fatalf("invalid trusted loopback configuration %q was accepted", raw)
			}
		})
	}
	trusted, err := parseTrustedLoopbackUpstreams("127.0.0.1:18317,[::1]:18318")
	if err != nil {
		t.Fatalf("valid trusted loopback configuration failed: %v", err)
	}
	if len(trusted) != 2 {
		t.Fatalf("trusted loopback endpoint count=%d, want 2", len(trusted))
	}
}

func TestRuleProxyConfigurationIsLoopbackSOCKS5Only(t *testing.T) {
	store := testStore(t)
	for _, raw := range []string{
		"http://127.0.0.1:2080",
		"socks5://localhost:2080",
		"socks5://192.0.2.20:2080",
		"socks5://127.0.0.1:2080/",
		"socks5://127.0.0.1:2080/not-allowed",
		"socks5://user:secret@127.0.0.1:2080",
	} {
		t.Run(raw, func(t *testing.T) {
			cfg := Config{UpstreamProxy: raw, StartedAt: time.Now()}
			if _, err := NewServer(cfg, store, NewAdapterRegistry(NewOpenAIAdapter()), false, log.New(io.Discard, "", 0)); err == nil {
				t.Fatalf("invalid proxy configuration %q was accepted", raw)
			}
		})
	}
}

func TestRequiredRuleProxyRejectsEmptyConfiguration(t *testing.T) {
	store := testStore(t)
	cfg := Config{RequireProxy: true, StartedAt: time.Now()}
	if _, err := NewServer(cfg, store, NewAdapterRegistry(NewOpenAIAdapter()), false, log.New(io.Discard, "", 0)); err == nil {
		t.Fatal("required proxy configuration accepted an empty proxy URL")
	}
}

func TestRuleProxyHandshakeStopsOnContextCancel(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	greetingReceived := make(chan struct{})
	peerClosed := make(chan struct{})
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			close(greetingReceived)
			close(peerClosed)
			return
		}
		defer conn.Close()
		greeting := make([]byte, 3)
		_, _ = io.ReadFull(conn, greeting)
		close(greetingReceived)
		_, _ = io.Copy(io.Discard, conn)
		close(peerClosed)
	}()

	proxy := &socks5Proxy{address: listener.Addr().String()}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, dialErr := proxy.DialContext(ctx, &net.Dialer{Timeout: time.Hour}, "tcp", "foreign.example.test:443", time.Hour)
		result <- dialErr
	}()
	select {
	case <-greetingReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("stalled proxy did not receive greeting")
	}
	cancel()
	select {
	case dialErr := <-result:
		if !errors.Is(dialErr, context.Canceled) {
			t.Fatalf("cancelled handshake error=%v, want context.Canceled", dialErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled SOCKS5 handshake did not return promptly")
	}
	select {
	case <-peerClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled SOCKS5 handshake did not close the proxy connection")
	}
}

func TestBlockedUpstreamIPRejectsSpecialUseRanges(t *testing.T) {
	for _, raw := range []string{"0.1.2.3", "100.100.100.200", "198.18.0.1", "2001:db8::1", "64:ff9b::808:808"} {
		if !blockedUpstreamIP(netip.MustParseAddr(raw)) {
			t.Errorf("special-use address %s was allowed", raw)
		}
	}
	for _, raw := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		if blockedUpstreamIP(netip.MustParseAddr(raw)) {
			t.Errorf("public address %s was blocked", raw)
		}
	}
}

func TestChooseUpstreamIPPrefersIPv4(t *testing.T) {
	addresses := []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111"), netip.MustParseAddr("1.1.1.1")}
	if got := chooseUpstreamIP(addresses, false); got.String() != "1.1.1.1" {
		t.Fatalf("chooseUpstreamIP=%s, want IPv4", got)
	}
}

func TestDirectDialRejectsMixedPublicAndPrivateDNSAnswers(t *testing.T) {
	store := testStore(t)
	server, err := NewServer(Config{StartedAt: time.Now()}, store, NewAdapterRegistry(NewOpenAIAdapter()), false, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.CloseUpstreams)
	server.gateway.lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("192.0.2.10"), netip.MustParseAddr("10.0.0.10")}, nil
	}

	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://rebinding.example.test/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = server.gateway.httpClient(time.Second).Do(request); err == nil {
		t.Fatal("mixed public/private DNS answer was accepted")
	}
}
