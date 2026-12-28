package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAllRoutesFailedErrorStatusAndPublicFields(t *testing.T) {
	for _, status := range []int{0, 200, 204, 302, 399, 400, 401, 403, 404, 429, 500, 503, 599, 600} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			attempt := &AttemptLog{HTTPStatus: status, Diagnostics: &AttemptDiagnostics{
				ProviderErrorCode: "rate_limit_exceeded", ProviderErrorMessage: "administrator-only provider detail",
			}}
			api := allRoutesFailedError(attempt, "12")
			w := httptest.NewRecorder()
			writeAPIError(w, api)
			var response struct {
				Error map[string]any `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			actualHTTPError := status >= 400 && status <= 599
			if actualHTTPError {
				if w.Code != status || response.Error["upstream_status"] != float64(status) || response.Error["source"] != "upstream" || response.Error["upstream_code"] != "rate_limit_exceeded" || w.Header().Get("Retry-After") != "12" {
					t.Fatalf("lost upstream error: status=%d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
				}
			} else if w.Code != 502 || response.Error["upstream_status"] != nil || response.Error["source"] != nil || response.Error["upstream_code"] != nil || w.Header().Get("Retry-After") != "" {
				t.Fatalf("invented upstream status: status=%d body=%s", w.Code, w.Body.String())
			}
			if response.Error["code"] != "all_routes_failed" || response.Error["type"] != "upstream_error" || response.Error["message"] != "all upstream routes failed" || strings.Contains(w.Body.String(), "administrator-only") || response.Error["upstream_message"] != nil {
				t.Fatalf("changed generic error or exposed provider detail: %s", w.Body.String())
			}
		})
	}
	if api := allRoutesFailedError(nil, "12"); api.Status != 502 || api.UpstreamStatus != 0 || api.RetryAfter != "" {
		t.Fatalf("error without a dispatch=%+v", api)
	}
	// Gateway authentication must remain distinguishable from upstream auth.
	w := httptest.NewRecorder()
	writeAPIError(w, &APIError{Status: 401, Type: "authentication_error", Code: "invalid_api_key", Message: "invalid API key"})
	if w.Code != 401 || w.Body.String() != "{\"error\":{\"code\":\"invalid_api_key\",\"message\":\"invalid API key\",\"type\":\"authentication_error\"}}\n" {
		t.Fatalf("gateway authentication envelope changed: %s", w.Body.String())
	}
	fields := map[string]any{}
	addUpstreamErrorFields(fields, &APIError{UpstreamStatus: 503, UpstreamCode: "opaque-provider-secret"})
	if fields["upstream_code"] != nil {
		t.Fatalf("uncontrolled provider code exposed: %+v", fields)
	}
}

func TestSafeUpstreamRetryAfter(t *testing.T) {
	now := time.Date(2026, time.October, 21, 1, 2, 3, 0, time.UTC)
	future := now.Add(time.Hour).Format(http.TimeFormat)
	for _, tc := range []struct{ raw, want string }{
		{"", ""}, {"0", "0"}, {" 0012 ", "12"}, {"86400", "86400"},
		{"86401", ""}, {"-1", ""}, {"+1", ""}, {"1.2", ""}, {"12, 14", ""},
		{"9999999999999999999999999999", ""}, {"12\r\nX-Injected: yes", ""},
		{strings.Repeat("0", 129), ""}, {future, future},
		{now.Add(-time.Second).Format(http.TimeFormat), ""},
		{now.Add(25 * time.Hour).Format(http.TimeFormat), ""},
	} {
		if got := safeUpstreamRetryAfter(tc.raw, now); got != tc.want {
			t.Errorf("Retry-After %q=%q want %q", tc.raw, got, tc.want)
		}
	}
}

func TestTerminalSSEErrorCarriesUpstreamStatus(t *testing.T) {
	w := httptest.NewRecorder()
	startSSE(w)
	_, _ = io.WriteString(w, ": keep-alive\n\n")
	api := allRoutesFailedError(&AttemptLog{HTTPStatus: 429, Diagnostics: &AttemptDiagnostics{ProviderErrorCode: "rate_limit_exceeded", ProviderErrorMessage: "never public"}}, "3")
	if err := writeSSEAPIError(w, api); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"upstream_status":429`) || !strings.Contains(w.Body.String(), `"source":"upstream"`) || !strings.Contains(w.Body.String(), `"upstream_code":"rate_limit_exceeded"`) || strings.Contains(w.Body.String(), "never public") || strings.Contains(w.Body.String(), "[DONE]") {
		t.Fatalf("committed SSE lost upstream failure: status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestGatewayFinalDispatchedErrorStatus(t *testing.T) {
	store := testStore(t)
	g := testServer(t, store).gateway
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			name     string
			statuses []int
			want     int
		}{
			{"400", []int{400}, 400}, {"401", []int{401}, 401}, {"403", []int{403}, 403},
			{"404", []int{404}, 404}, {"429", []int{429}, 429}, {"500", []int{500}, 500}, {"503", []int{503}, 503},
			{"mixed final auth", []int{429, 503, 401}, 401},
			{"mixed final rate limit", []int{500, 429}, 429},
			{"final transport", []int{429, 0}, 502},
			{"final malformed success", []int{429, 200}, 502},
			{"final redirect", []int{429, 302}, 502},
			{"truncated error body", []int{503, -429}, 429},
		} {
			t.Run(fmt.Sprintf("stream=%t/%s", stream, tc.name), func(t *testing.T) {
				// Every case reuses route IDs 1..n; start without earlier cooldowns.
				g.cooldowns = routeCooldowns{}
				var calls atomic.Int32
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					i := int(calls.Add(1)) - 1
					if i >= len(tc.statuses) {
						t.Errorf("unexpected extra upstream dispatch %d", i+1)
						return
					}
					status := tc.statuses[i]
					if status <= 0 {
						conn, rw, err := w.(http.Hijacker).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						if status < 0 {
							_, _ = fmt.Fprintf(rw, "HTTP/1.1 %d Error\r\nContent-Length: 4096\r\nContent-Type: application/json\r\nRetry-After: 7\r\n\r\n{\"error\":{\"message\":\"partial credential", -status)
							_ = rw.Flush()
						}
						_ = conn.Close()
						return
					}
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Retry-After", "7")
					w.Header().Set("WWW-Authenticate", "Bearer private-upstream")
					w.WriteHeader(status)
					if status != 200 {
						_, _ = io.WriteString(w, `{"error":{"code":"rate_limit_exceeded","message":"private-provider-detail upstream-secret"}}`)
					} else {
						_, _ = io.WriteString(w, `{"malformed":true}`)
					}
				}))
				t.Cleanup(up.Close)
				routes := make([]Route, len(tc.statuses))
				for i := range routes {
					routes[i] = diagnosticRoute(up.URL)
					routes[i].ID = int64(i + 1)
				}
				req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
				req.Stream = stream
				var attempts []AttemptLog
				var execErr error
				if stream {
					_, _, _, _, attempts, execErr = g.ExecuteStream(context.Background(), httptest.NewRecorder(), req, routes)
				} else {
					_, attempts, execErr = g.ExecuteNonStream(context.Background(), req, routes)
				}
				var api *APIError
				if !errors.As(execErr, &api) || api.Status != tc.want || calls.Load() != int32(len(tc.statuses)) || len(attempts) != len(tc.statuses) {
					t.Fatalf("status=%v want=%d calls=%d attempts=%+v", execErr, tc.want, calls.Load(), attempts)
				}
				w := httptest.NewRecorder()
				writeAPIError(w, execErr)
				finalStatus := tc.statuses[len(tc.statuses)-1]
				if finalStatus == -429 {
					finalStatus = 429
				}
				if finalStatus >= 400 && finalStatus <= 599 {
					if api.UpstreamStatus != finalStatus || w.Header().Get("Retry-After") != "7" {
						t.Fatalf("missing final HTTP metadata: %+v headers=%v", api, w.Header())
					}
				} else if api.UpstreamStatus != 0 || w.Header().Get("Retry-After") != "" {
					t.Fatalf("stale prior attempt metadata: %+v headers=%v", api, w.Header())
				}
				if strings.Contains(w.Body.String(), "private-provider") || strings.Contains(w.Body.String(), "partial credential") || w.Header().Get("WWW-Authenticate") != "" {
					t.Fatalf("upstream body/header exposed: %v %s", w.Header(), w.Body.String())
				}
			})
		}
	}
}

func TestUpstreamStatusDoesNotPreventSuccessfulFailover(t *testing.T) {
	store := testStore(t)
	g := testServer(t, store).gateway
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					w.Header().Set("Retry-After", "9")
					w.WriteHeader(429)
					return
				}
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: "+diagnosticFinish+"\n\ndata: [DONE]\n\n")
					return
				}
				_, _ = io.WriteString(w, `{"id":"antigravity-success","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok","tool_calls":[{"id":"call-1","type":"function","function":{"name":"read","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
			}))
			t.Cleanup(up.Close)
			req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]}`)
			req.Stream = stream
			routes := []Route{diagnosticRoute(up.URL), diagnosticRoute(up.URL)}
			w := httptest.NewRecorder()
			var attempts []AttemptLog
			var err error
			if stream {
				_, _, _, _, attempts, err = g.ExecuteStream(context.Background(), w, req, routes)
			} else {
				var result attemptResult
				result, attempts, err = g.ExecuteNonStream(context.Background(), req, routes)
				_, _ = w.Write(result.payload)
			}
			if err != nil || calls.Load() != 2 || len(attempts) != 2 || attempts[1].Status != "success" || !strings.Contains(w.Body.String(), `"id":"call-1"`) || w.Header().Get("Retry-After") != "" {
				t.Fatalf("failover success changed: err=%v calls=%d attempts=%+v headers=%v body=%s", err, calls.Load(), attempts, w.Header(), w.Body.String())
			}
		})
	}
}

func TestPreparationFailureRetainsLastDispatchedStatus(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "4")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(up.Close)
	g := testServer(t, testStore(t)).gateway
	for _, stream := range []bool{false, true} {
		req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
		req.Stream = stream
		bad := diagnosticRoute(up.URL)
		bad.ProviderProtocol = "unsupported-test-protocol"
		routes := []Route{diagnosticRoute(up.URL), bad}
		var attempts []AttemptLog
		var err error
		if stream {
			_, _, _, _, attempts, err = g.ExecuteStream(context.Background(), httptest.NewRecorder(), req, routes)
		} else {
			_, attempts, err = g.ExecuteNonStream(context.Background(), req, routes)
		}
		var api *APIError
		if !errors.As(err, &api) || api.Status != 429 || api.UpstreamStatus != 429 || api.RetryAfter != "4" || len(attempts) != 2 || attempts[1].HTTPStatus != 0 {
			t.Fatalf("stream=%t lost final dispatched status: error=%v attempts=%+v", stream, err, attempts)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("preparation failure dispatched: calls=%d", calls.Load())
	}
}

func TestPublicUpstreamStatusBeforeAndAfterKeepAlive(t *testing.T) {
	for _, committed := range []bool{false, true} {
		for _, status := range []int{400, 401, 403, 404, 429, 500, 503} {
			t.Run(fmt.Sprintf("committed=%t/%d", committed, status), func(t *testing.T) {
				release := make(chan struct{})
				var once sync.Once
				t.Cleanup(func() { once.Do(func() { close(release) }) })
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Retry-After", "11")
					w.Header().Set("WWW-Authenticate", "Bearer private-provider")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `{"error":{"code":"internal_server_error","message":"administrator-only provider message upstream-secret"}}`)
				}))
				t.Cleanup(up.Close)
				interval := time.Hour
				if committed {
					interval = 10 * time.Millisecond
				} else {
					once.Do(func() { close(release) })
				}
				_, key, server, finished := keepAlivePublicFixture(t, up.URL, interval)
				resp, _ := keepAlivePublicRequest(t, server, key, keepAliveChatBody)
				var body string
				if committed {
					frames := keepAliveFrames(resp)
					if initial := nextKeepAliveFrame(t, frames); initial != ": keep-alive\n\n" {
						t.Fatalf("initial SSE frame=%q", initial)
					}
					once.Do(func() { close(release) })
					for body == "" || body == ": keep-alive\n\n" {
						body = nextKeepAliveFrame(t, frames)
					}
					body = strings.TrimSpace(strings.TrimPrefix(body, "data: "))
					if resp.StatusCode != 200 {
						t.Fatalf("committed response status=%d", resp.StatusCode)
					}
				} else {
					raw, err := io.ReadAll(resp.Body)
					if err != nil {
						t.Fatal(err)
					}
					body = string(raw)
					if resp.StatusCode != status || resp.Header.Get("Retry-After") != "11" {
						t.Fatalf("uncommitted response status=%d headers=%v", resp.StatusCode, resp.Header)
					}
				}
				awaitKeepAliveHandler(t, finished)
				var event struct {
					Error map[string]any `json:"error"`
				}
				if err := json.Unmarshal([]byte(body), &event); err != nil || event.Error["upstream_status"] != float64(status) || event.Error["source"] != "upstream" || event.Error["upstream_code"] != "internal_server_error" || event.Error["code"] != "all_routes_failed" {
					t.Fatalf("missing public upstream error: err=%v body=%s", err, body)
				}
				if strings.Contains(body, "administrator-only") || strings.Contains(body, "upstream-secret") || resp.Header.Get("WWW-Authenticate") != "" {
					t.Fatalf("provider detail escaped: headers=%v body=%s", resp.Header, body)
				}
			})
		}
	}
}
