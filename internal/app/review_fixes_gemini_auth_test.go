package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// rfLoginClock is a settable clock for the login limiter.
type rfLoginClock struct{ now time.Time }

func (c *rfLoginClock) Now() time.Time          { return c.now }
func (c *rfLoginClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func rfClockedLoginLimiter() (*LoginLimiter, *rfLoginClock) {
	clock := &rfLoginClock{now: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)}
	limiter := NewLoginLimiter()
	limiter.now = clock.Now
	return limiter, clock
}

func rfLoginLimiterSize(l *LoginLimiter) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

func rfLoginLimiterHas(l *LoginLimiter, key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.entries[key]
	return ok
}

// The login body limit is 64 KiB, so the username used to be able to put a
// ~64 KiB, never-expiring key into the limiter table with every request.
func TestAdminLoginThrottleKeysOnClientAddressNotUsername(t *testing.T) {
	store := testStore(t)
	server := testServer(t, store)
	handler := server.Handler()
	const adminHost = "admin.example.invalid"
	const attacker, admin = "203.0.113.50", "198.51.100.7"
	const adminPassword = "Correct-Horse-Battery-Staple-9!"
	login := func(clientIP, username, password string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]string{"username": username, "password": password})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", bytes.NewReader(body))
		r.Host = adminHost
		r.RemoteAddr = "127.0.0.1:32123" // loopback proxy: its CF-Connecting-IP is trusted
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("CF-Connecting-IP", clientIP)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	// Every attempt submits a different username just under the body limit.
	longUsername := func(i int) string { return strings.Repeat(string(rune('a'+i)), 60<<10) }

	for i := range loginFailureLimit {
		if w := login(attacker, longUsername(i), "wrong-password"); w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status=%d body=%s", i+1, w.Code, w.Body.String())
		}
	}
	if got := rfLoginLimiterSize(server.loginLimiter); got != 1 {
		t.Fatalf("limiter holds %d entries after %d attempts from one address with distinct usernames, want 1", got, loginFailureLimit)
	}
	if w := login(attacker, longUsername(loginFailureLimit), "wrong-password"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt with a fresh username from a locked address status=%d, want 429; body=%s", w.Code, w.Body.String())
	}
	if w := login(attacker, DefaultAdminUsername, adminPassword); w.Code != http.StatusTooManyRequests {
		t.Fatalf("locked address with correct credentials status=%d, want 429; body=%s", w.Code, w.Body.String())
	}
	if w := login(admin, DefaultAdminUsername, adminPassword); w.Code != http.StatusOK {
		t.Fatalf("unrelated address was throttled: status=%d body=%s", w.Code, w.Body.String())
	}
	if got := rfLoginLimiterSize(server.loginLimiter); got != 1 {
		t.Fatalf("limiter holds %d entries after a successful login from another address, want only the locked one", got)
	}
}

func TestLoginLimiterLocksAfterFiveFailuresInOneMinute(t *testing.T) {
	limiter, clock := rfClockedLoginLimiter()
	const ip = "203.0.113.5"
	for i := 1; i <= loginFailureLimit-1; i++ {
		limiter.Failure(ip)
		if !limiter.Allow(ip) {
			t.Fatalf("locked after only %d failures", i)
		}
		clock.Advance(time.Second)
	}
	limiter.Failure(ip)
	if limiter.Allow(ip) {
		t.Fatal("not locked after five failures within a minute")
	}
	if !limiter.Allow("203.0.113.6") {
		t.Fatal("lockout leaked to another address")
	}
	clock.Advance(5*time.Minute - time.Second)
	if limiter.Allow(ip) {
		t.Fatal("lockout ended before five minutes")
	}
	clock.Advance(2 * time.Second)
	if !limiter.Allow(ip) {
		t.Fatal("lockout did not end after five minutes")
	}
}

func TestLoginLimiterCountsOnlyFailuresInsideTheWindow(t *testing.T) {
	limiter, clock := rfClockedLoginLimiter()
	for i := range 30 { // at most four failures fall into any one minute
		limiter.Failure("slow")
		if !limiter.Allow("slow") {
			t.Fatalf("locked by failures spread over more than a minute (failure %d)", i+1)
		}
		clock.Advance(15 * time.Second)
	}
	for range loginFailureLimit { // five failures inside one minute
		limiter.Failure("fast")
		clock.Advance(12 * time.Second)
	}
	if limiter.Allow("fast") {
		t.Fatal("five failures 12 seconds apart did not lock")
	}
}

func TestLoginLimiterExpiresStaleEntries(t *testing.T) {
	limiter, clock := rfClockedLoginLimiter()
	for i := range 50 {
		limiter.Failure("198.51.100." + strconv.Itoa(i))
		clock.Advance(time.Millisecond)
	}
	for range loginFailureLimit {
		limiter.Failure("203.0.113.1")
	}
	if got := rfLoginLimiterSize(limiter); got != 51 {
		t.Fatalf("setup: %d entries, want 51", got)
	}

	clock.Advance(loginFailureWindow + time.Second)
	limiter.Allow("203.0.113.99") // any later request expires the stale entries
	if got := rfLoginLimiterSize(limiter); got != 1 {
		t.Fatalf("%d entries after the failure window, want only the locked address", got)
	}
	if limiter.Allow("203.0.113.1") {
		t.Fatal("expiry released an address that is still locked")
	}

	clock.Advance(loginLockDuration)
	limiter.Allow("203.0.113.99")
	if got := rfLoginLimiterSize(limiter); got != 0 {
		t.Fatalf("%d entries after the lockout ended, want 0", got)
	}
	if !limiter.Allow("203.0.113.1") {
		t.Fatal("address stayed locked after the lockout ended")
	}
}

func TestLoginLimiterSuccessClearsOnlyThatAddress(t *testing.T) {
	limiter, _ := rfClockedLoginLimiter()
	for range loginFailureLimit {
		limiter.Failure("a")
		limiter.Failure("b")
	}
	if limiter.Allow("a") || limiter.Allow("b") {
		t.Fatal("setup: both addresses should be locked")
	}
	limiter.Success("a")
	if !limiter.Allow("a") {
		t.Fatal("success did not clear its own address")
	}
	if limiter.Allow("b") {
		t.Fatal("success cleared another address")
	}
	if got := rfLoginLimiterSize(limiter); got != 1 {
		t.Fatalf("%d entries after success, want 1", got)
	}
}

func TestLoginLimiterNeverExceedsEntryCap(t *testing.T) {
	limiter, clock := rfClockedLoginLimiter()
	total := loginMaxEntries + loginMaxEntries/2
	key := func(i int) string { return "2001:db8::" + strconv.Itoa(i) }
	for i := range total {
		limiter.Failure(key(i))
		clock.Advance(time.Millisecond) // the whole flood fits in one window, so nothing is idle
		if got := rfLoginLimiterSize(limiter); got > loginMaxEntries {
			t.Fatalf("limiter holds %d entries after %d distinct addresses, cap is %d", got, i+1, loginMaxEntries)
		}
	}
	if got := rfLoginLimiterSize(limiter); got != loginMaxEntries {
		t.Fatalf("limiter holds %d entries after the flood, want exactly the cap %d", got, loginMaxEntries)
	}
	evicted := total - loginMaxEntries
	if rfLoginLimiterHas(limiter, key(0)) || rfLoginLimiterHas(limiter, key(evicted-1)) {
		t.Fatal("oldest entries were not evicted once the table was full")
	}
	if !rfLoginLimiterHas(limiter, key(evicted)) || !rfLoginLimiterHas(limiter, key(total-1)) {
		t.Fatal("newest entries were evicted instead of the oldest")
	}
}

func TestLoginLimiterDropsExpiredEntriesBeforeEvictingActiveLockout(t *testing.T) {
	limiter, clock := rfClockedLoginLimiter()
	for range loginFailureLimit {
		limiter.Failure("locked") // oldest failure, locked for five minutes
	}
	clock.Advance(30 * time.Second)
	limiter.Failure("stale") // becomes idle before the table fills
	clock.Advance(30 * time.Second)
	limiter.Allow("tick") // periodic expiry runs here and finds both entries still active
	for i := range loginMaxEntries - 2 {
		limiter.Failure("live-" + strconv.Itoa(i))
		clock.Advance(time.Millisecond)
	}
	if got := rfLoginLimiterSize(limiter); got != loginMaxEntries {
		t.Fatalf("setup: %d entries, want a full table of %d", got, loginMaxEntries)
	}

	clock.Advance(40 * time.Second) // "stale" is now idle; the next periodic expiry is 20 s away
	limiter.Failure("newcomer")
	if rfLoginLimiterHas(limiter, "stale") {
		t.Fatal("idle entry survived while the table was full")
	}
	if !rfLoginLimiterHas(limiter, "locked") || limiter.Allow("locked") {
		t.Fatal("active lockout was evicted although an idle entry could have been dropped")
	}
	if !rfLoginLimiterHas(limiter, "live-0") || !rfLoginLimiterHas(limiter, "newcomer") {
		t.Fatal("a live entry was evicted although an idle entry could have been dropped")
	}
	if got := rfLoginLimiterSize(limiter); got != loginMaxEntries {
		t.Fatalf("%d entries, want %d", got, loginMaxEntries)
	}
}

func TestLoginLimiterFailureHistoryStaysBounded(t *testing.T) {
	limiter, _ := rfClockedLoginLimiter()
	for range 10_000 { // e.g. many in-flight attempts recorded before the lockout is seen
		limiter.Failure("burst")
	}
	limiter.mu.Lock()
	kept := len(limiter.entries["burst"].failures)
	limiter.mu.Unlock()
	if kept > loginFailureLimit {
		t.Fatalf("one address keeps %d failure timestamps, want at most %d", kept, loginFailureLimit)
	}
	if limiter.Allow("burst") {
		t.Fatal("burst of failures did not lock the address")
	}
}

func TestLoginLimiterConcurrentUseStaysBounded(t *testing.T) {
	limiter := NewLoginLimiter()
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := range 1600 {
				key := "g" + strconv.Itoa(g) + "." + strconv.Itoa(i)
				limiter.Allow(key)
				limiter.Failure(key)
				if i%5 == 0 {
					limiter.Success(key)
				}
			}
		}(g)
	}
	wg.Wait()
	if got := rfLoginLimiterSize(limiter); got > loginMaxEntries {
		t.Fatalf("limiter holds %d entries after concurrent use, cap is %d", got, loginMaxEntries)
	}
}

type rfGeminiWireContent struct {
	Role  string            `json:"role"`
	Parts []json.RawMessage `json:"parts"`
}

// rfGeminiWireContents returns the contents Gemini would receive on the wire.
func rfGeminiWireContents(t *testing.T, messages []ChatMessage) []rfGeminiWireContent {
	t.Helper()
	built, _, err := NewGeminiAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "gemini-2.5-flash"}, ChatRequest{Model: "m", Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(built.Body)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Contents []rfGeminiWireContent `json:"contents"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("upstream body is not valid JSON: %v: %s", err, body)
	}
	return wire.Contents
}

// rfJSON renders a value for failure messages, with raw JSON parts readable.
func rfJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

func rfToolCall(id, name string) ToolCall {
	return ToolCall{ID: id, Type: "function", Function: ToolFunctionCall{Name: name, Arguments: `{}`}}
}

func TestGeminiParallelToolResultsShareOneUserTurn(t *testing.T) {
	contents := rfGeminiWireContents(t, []ChatMessage{
		{Role: "user", Content: "weather and time?"},
		{Role: "assistant", ToolCalls: []ToolCall{rfToolCall("call_weather", "get_weather"), rfToolCall("call_time", "get_time")}},
		{Role: "tool", ToolCallID: "call_weather", Content: `{"temp":21}`},
		{Role: "tool", ToolCallID: "call_time", Content: "noon"},
	})
	if len(contents) != 3 {
		t.Fatalf("got %d contents, want user, model and ONE tool-result user turn: %s", len(contents), rfJSON(contents))
	}
	if contents[1].Role != "model" || len(contents[1].Parts) != 2 {
		t.Fatalf("model turn changed: %s", rfJSON(contents[1]))
	}
	results := contents[2]
	if results.Role != "user" || len(results.Parts) != 2 {
		t.Fatalf("parallel tool results were not grouped into one user content: %s", rfJSON(results))
	}
	for i, want := range []string{
		`{"functionResponse":{"id":"call_weather","name":"get_weather","response":{"temp":21}}}`,
		`{"functionResponse":{"id":"call_time","name":"get_time","response":{"result":"noon"}}}`,
	} {
		if string(results.Parts[i]) != want {
			t.Fatalf("part %d = %s, want %s", i, results.Parts[i], want)
		}
	}
}

func TestGeminiToolResultsAreNotMergedAcrossOtherMessages(t *testing.T) {
	contents := rfGeminiWireContents(t, []ChatMessage{
		{Role: "user", Content: "go"},
		{Role: "assistant", ToolCalls: []ToolCall{rfToolCall("call_a", "a"), rfToolCall("call_b", "b")}},
		{Role: "tool", ToolCallID: "call_a", Content: `{"a":1}`},
		{Role: "user", Content: "interjection"},
		{Role: "tool", ToolCallID: "call_b", Content: `{"b":2}`},
		{Role: "assistant", ToolCalls: []ToolCall{rfToolCall("call_c", "c")}},
		{Role: "tool", ToolCallID: "call_c", Content: `{"c":3}`},
	})
	wantRoles := []string{"user", "model", "user", "user", "user", "model", "user"}
	wantParts := []int{1, 2, 1, 1, 1, 1, 1}
	if len(contents) != len(wantRoles) {
		t.Fatalf("got %d contents, want %d: %s", len(contents), len(wantRoles), rfJSON(contents))
	}
	for i, content := range contents {
		if content.Role != wantRoles[i] || len(content.Parts) != wantParts[i] {
			t.Fatalf("content %d = role %q with %d parts, want role %q with %d parts", i, content.Role, len(content.Parts), wantRoles[i], wantParts[i])
		}
	}
	for _, i := range []int{2, 4, 6} {
		if !strings.Contains(string(contents[i].Parts[0]), `"functionResponse"`) {
			t.Fatalf("content %d is not a function response: %s", i, contents[i].Parts[0])
		}
	}
}

func rfToolRoundTrip(result string) []ChatMessage {
	return []ChatMessage{
		{Role: "user", Content: "lookup"},
		{Role: "assistant", ToolCalls: []ToolCall{rfToolCall("call_1", "lookup")}},
		{Role: "tool", ToolCallID: "call_1", Content: result},
	}
}

func rfFunctionResponse(t *testing.T, part json.RawMessage) json.RawMessage {
	t.Helper()
	var decoded struct {
		FunctionResponse struct {
			Response json.RawMessage `json:"response"`
		} `json:"functionResponse"`
	}
	if err := json.Unmarshal(part, &decoded); err != nil || len(decoded.FunctionResponse.Response) == 0 {
		t.Fatalf("not a function response: %v: %s", err, part)
	}
	return decoded.FunctionResponse.Response
}

func TestGeminiFunctionResponseKeepsExactNumbers(t *testing.T) {
	const result = `{"big":9007199254740993,"negative":-9007199254740993,"nested":{"ids":[9007199254740993,18446744073709551615]},"precise":0.1234567890123456789,"small":1,"text":"ok"}`
	contents := rfGeminiWireContents(t, rfToolRoundTrip(result))
	if len(contents) != 3 {
		t.Fatalf("got %d contents: %s", len(contents), rfJSON(contents))
	}
	response := rfFunctionResponse(t, contents[2].Parts[0])
	if !geminiJSONEqual(response, []byte(result)) {
		t.Fatalf("tool result numbers changed on the wire:\n got %s\nwant %s", response, result)
	}
	for _, literal := range []string{"9007199254740993", "-9007199254740993", "18446744073709551615", "0.1234567890123456789"} {
		if !strings.Contains(string(response), literal) {
			t.Fatalf("number %s was rewritten: %s", literal, response)
		}
	}
}

// The response keeps its current shape: objects are forwarded as the response
// object, everything else is wrapped as {"result": <original text>}.
func TestGeminiFunctionResponseKeepsOutputShape(t *testing.T) {
	for _, test := range []struct{ name, content, want string }{
		{"plain text", "sunny", `{"result":"sunny"}`},
		{"json array", `[1,2]`, `{"result":"[1,2]"}`},
		{"json string", `"text"`, `{"result":"\"text\""}`},
		{"json number", `42`, `{"result":"42"}`},
		{"trailing data", `{"a":1} extra`, `{"result":"{\"a\":1} extra"}`},
		{"two objects", `{"a":1}{"b":2}`, `{"result":"{\"a\":1}{\"b\":2}"}`},
		{"surrounding whitespace", " {\"a\" : 1}\n", `{"a":1}`},
		{"nested object", `{"b":{"y":2,"x":1},"a":[true,null,"s"]}`, `{"a":[true,null,"s"],"b":{"x":1,"y":2}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			contents := rfGeminiWireContents(t, rfToolRoundTrip(test.content))
			if len(contents) != 3 {
				t.Fatalf("got %d contents: %s", len(contents), rfJSON(contents))
			}
			if got := string(rfFunctionResponse(t, contents[2].Parts[0])); got != test.want {
				t.Fatalf("response = %s, want %s", got, test.want)
			}
		})
	}
}
