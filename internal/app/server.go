package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FeatherGate/FeatherGate/assets/brand"
	"github.com/FeatherGate/FeatherGate/internal/admission"
	webassets "github.com/FeatherGate/FeatherGate/web"
)

const sessionCookie = "gw_admin_session"
const csrfCookie = "gw_admin_csrf"

type Server struct {
	probeMu      sync.Mutex
	memory       *admission.Manager
	cfg          Config
	store        *Store
	gateway      *Gateway
	adapters     *AdapterRegistry
	logger       *log.Logger
	loginLimiter *LoginLimiter
	adminMux     *http.ServeMux
	apiMux       *http.ServeMux
	spaFS        fs.FS
	// Private test seam; zero selects the fixed production keep-alive interval.
	sseKeepAliveInterval time.Duration
}

func NewServer(cfg Config, store *Store, adapters *AdapterRegistry, allowPrivate bool, logger *log.Logger) (*Server, error) {
	dist, err := fs.Sub(webassets.Dist, "dist")
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, store: store, adapters: adapters, logger: logger, loginLimiter: NewLoginLimiter(), adminMux: http.NewServeMux(), apiMux: http.NewServeMux(), spaFS: dist}
	s.gateway, err = NewGateway(store, adapters, allowPrivate, cfg.UpstreamProxy, cfg.RequireProxy, logger)
	if err != nil {
		return nil, err
	}
	if err = s.gateway.setTrustedLoopbackUpstreams(cfg.TrustedLoopbackUpstreams); err != nil {
		return nil, fmt.Errorf("invalid trusted loopback upstream configuration: %w", err)
	}
	if err = store.ensureNativeResponsesSchema(context.Background()); err != nil {
		return nil, err
	}
	indexCtx, cancelIndexes := context.WithTimeout(context.Background(), 5*time.Second)
	indexErr := store.ensureReportIndexes(indexCtx)
	cancelIndexes()
	if indexErr != nil {
		s.logf("optional request log index unavailable; filtering will use existing indexes: %v", indexErr)
	}
	if cfg.Version != "test" {
		if cacheErr := configureOpenAIDocsCache(filepath.Join(filepath.Dir(store.Path()), "openai-model-docs-cache.json")); cacheErr != nil {
			logger.Printf("official model documentation cache unavailable: %v", cacheErr)
		}
	}
	opts := admission.Options{}
	if cfg.ManageGoMemory {
		opts.SetGoLimit = debug.SetMemoryLimit
	}
	s.memory = store.newMemoryController(opts)
	s.routes()
	return s, nil
}

func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serveHTTP) }
func (s *Server) CloseUpstreams() {
	s.store.closeMemoryController(s.memory)
	s.gateway.CloseUpstreams()
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	setCommonHeaders(w)
	host := normalizeHost(r.Host)
	if r.URL.Path == "/health" {
		if isLoopbackRequest(r) && isLoopbackHost(host) {
			s.health(w, r)
			return
		}
		notFound(w)
		return
	}
	switch host {
	case strings.ToLower(s.cfg.APIHost):
		s.apiMux.ServeHTTP(w, r)
	case strings.ToLower(s.cfg.AdminHost):
		s.adminMux.ServeHTTP(w, r)
	default:
		notFound(w)
	}
}

func setCommonHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
}
func normalizeHost(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if h, _, err := net.SplitHostPort(v); err == nil {
		v = h
	}
	return strings.TrimSuffix(strings.Trim(v, "[]"), ".")
}
func isLoopbackHost(v string) bool {
	if v == "localhost" {
		return true
	}
	ip := net.ParseIP(v)
	return ip != nil && ip.IsLoopback()
}
func isLoopbackRequest(r *http.Request) bool {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
func notFound(w http.ResponseWriter) { http.Error(w, "not found", http.StatusNotFound) }

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	status := "ok"
	if err := s.store.db.PingContext(ctx); err != nil {
		status = "degraded"
	}
	proxyStatus := s.gateway.proxyStatus(ctx)
	if proxyStatus == "unavailable" {
		status = "degraded"
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": status, "upstream_proxy": proxyStatus, "version": s.cfg.Version, "time": time.Now().UTC()})
}

func (s *Server) routes() {
	s.registerNativeResponses()
	s.apiMux.HandleFunc("GET /v1/models", s.publicModels)
	s.apiMux.HandleFunc("POST /v1/chat/completions", s.chatCompletions)
	s.apiMux.HandleFunc("POST /v1/images/generations", s.imageGenerations)
	s.apiMux.HandleFunc("POST "+transcriptionEndpoint, s.audioTranscriptions)
	s.apiMux.HandleFunc("POST "+decisionsEndpoint, s.decisions)

	s.adminMux.HandleFunc("POST /admin/api/auth/login", s.adminLogin)
	s.adminMux.HandleFunc("POST /admin/api/auth/logout", s.requireAdmin(s.adminLogout, true))
	s.adminMux.HandleFunc("GET /admin/api/auth/session", s.requireAdmin(s.adminSession, false))
	s.adminMux.HandleFunc("POST /admin/api/auth/change-password", s.requireAdminSession(s.adminChangePassword, true))
	s.adminMux.HandleFunc("POST /admin/api/auth/change-credentials", s.requireAdminSession(s.adminChangeCredentials, true))

	s.adminMux.HandleFunc("GET /admin/api/dashboard", s.requireAdmin(s.adminDashboard, false))
	s.adminMux.HandleFunc("GET /admin/api/providers", s.requireAdmin(s.adminProvidersList, false))
	s.adminMux.HandleFunc("POST /admin/api/providers", s.requireAdmin(s.adminProvidersCreate, true))
	s.adminMux.HandleFunc("GET /admin/api/providers/{id}", s.requireAdmin(s.adminProviderGet, false))
	s.adminMux.HandleFunc("PATCH /admin/api/providers/{id}", s.requireAdmin(s.adminProviderUpdate, true))
	s.adminMux.HandleFunc("DELETE /admin/api/providers/{id}", s.requireAdmin(s.adminProviderDelete, true))
	s.adminMux.HandleFunc("GET /admin/api/providers/{id}/models", s.requireAdmin(s.adminProviderModels, false))
	s.adminMux.HandleFunc("POST /admin/api/providers/{id}/models", s.requireAdmin(s.adminProviderModelManual, true))
	s.adminMux.HandleFunc("DELETE /admin/api/providers/{id}/models/{model_id}", s.requireAdmin(s.adminProviderModelDelete, true))
	s.adminMux.HandleFunc("POST /admin/api/providers/{id}/models/{model_id}/refresh-metadata", s.requireAdmin(s.adminProviderModelRefreshMetadata, true))
	s.adminMux.HandleFunc("POST /admin/api/providers/{id}/sync", s.requireAdmin(s.adminProviderSync, true))
	s.adminMux.HandleFunc("POST /admin/api/providers/sync-all", s.requireAdmin(s.adminProvidersSyncAll, true))
	s.adminMux.HandleFunc("GET /admin/api/provider-model-cleanup", s.requireAdmin(s.adminProviderModelCleanupPreview, false))
	s.adminMux.HandleFunc("POST /admin/api/provider-model-cleanup", s.requireAdmin(s.adminProviderModelCleanup, true))

	s.adminMux.HandleFunc("GET /admin/api/routes", s.requireAdmin(s.adminRoutesList, false))
	s.adminMux.HandleFunc("GET /admin/api/route-health", s.requireAdmin(s.adminRouteHealth, false))
	s.adminMux.HandleFunc("GET /admin/api/route-health/probes", s.requireAdmin(s.adminHealthProbeUsage, false))
	s.adminMux.HandleFunc("POST /admin/api/route-health/acknowledge", s.requireAdmin(s.adminAcknowledgeHealth, true))
	s.adminMux.HandleFunc("POST /admin/api/routes", s.requireAdmin(s.adminRoutesCreate, true))
	s.adminMux.HandleFunc("PATCH /admin/api/routes/{id}", s.requireAdmin(s.adminRouteUpdate, true))
	s.adminMux.HandleFunc("GET /admin/api/routes/{id}/references", s.requireAdmin(s.adminRouteReferences, false))
	s.adminMux.HandleFunc("DELETE /admin/api/routes/{id}", s.requireAdmin(s.adminRouteDelete, true))

	s.adminMux.HandleFunc("GET /admin/api/model-groups", s.requireAdmin(s.adminGroupsList, false))
	s.adminMux.HandleFunc("POST /admin/api/model-groups", s.requireAdmin(s.adminGroupsCreate, true))
	s.adminMux.HandleFunc("PATCH /admin/api/model-groups/{id}", s.requireAdmin(s.adminGroupUpdate, true))
	s.adminMux.HandleFunc("DELETE /admin/api/model-groups/{id}", s.requireAdmin(s.adminGroupDelete, true))
	s.adminMux.HandleFunc("POST /admin/api/model-groups/{id}/suggest-order", s.requireAdmin(s.adminGroupSuggest, true))

	s.adminMux.HandleFunc("GET /admin/api/keys", s.requireAdmin(s.adminKeysList, false))
	s.adminMux.HandleFunc("GET /admin/api/keys/reasoning-models", s.requireAdmin(s.adminKeyReasoningModels, false))
	s.adminMux.HandleFunc("POST /admin/api/keys", s.requireAdmin(s.adminKeysCreate, true))
	s.adminMux.HandleFunc("PATCH /admin/api/keys/{id}", s.requireAdmin(s.adminKeyUpdate, true))
	s.adminMux.HandleFunc("POST /admin/api/keys/{id}/rotate", s.requireAdmin(s.adminKeyRotate, true))
	s.adminMux.HandleFunc("DELETE /admin/api/keys/{id}", s.requireAdmin(s.adminKeyDelete, true))

	s.adminMux.HandleFunc("GET /admin/api/requests", s.requireAdmin(s.adminRequests, false))
	s.adminMux.HandleFunc("GET /admin/api/usage", s.requireAdmin(s.adminUsage, false))
	s.adminMux.HandleFunc("POST /admin/api/tools/probe", s.requireAdmin(s.adminProbe, true))
	s.adminMux.HandleFunc("POST /admin/api/tools/playground", s.requireAdmin(s.adminPlayground, true))
	s.adminMux.HandleFunc("GET /admin/api/settings", s.requireAdmin(s.adminSettingsGet, false))
	s.adminMux.HandleFunc("PATCH /admin/api/settings", s.requireAdmin(s.adminSettingsUpdate, true))
	s.adminMux.HandleFunc("GET /admin/api/config/export", s.requireAdmin(s.adminConfigExport, false))
	s.adminMux.HandleFunc("POST /admin/api/config/import/preview", s.requireAdmin(s.adminConfigImportPreview, true))
	s.adminMux.HandleFunc("POST /admin/api/config/import/apply", s.requireAdmin(s.adminConfigImportApply, true))
	s.adminMux.HandleFunc("GET /admin/api/system/memory", s.requireAdmin(s.adminMemory, false))
	s.adminMux.HandleFunc("GET /admin/api/system/status", s.requireAdmin(s.adminSystemStatus, false))
	s.adminMux.HandleFunc("POST /admin/api/system/cleanup", s.requireAdmin(s.adminCleanup, true))
	s.adminMux.HandleFunc("POST /admin/api/system/sync-all", s.requireAdmin(s.adminProvidersSyncAll, true))
	icons := http.FileServerFS(brand.Icons)
	for name, contentType := range map[string]string{
		"favicon.svg":          "image/svg+xml",
		"favicon.ico":          "image/x-icon",
		"apple-touch-icon.png": "image/png",
	} {
		s.adminMux.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) {
			// Minimal container images may have no system MIME database.
			w.Header().Set("Content-Type", contentType)
			icons.ServeHTTP(w, r)
		})
	}
	s.adminMux.HandleFunc("GET /{path...}", s.serveSPA)
}

func (s *Server) serveSPA(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/admin/api/") || strings.HasPrefix(r.URL.Path, "/v1/") {
		notFound(w)
		return
	}
	p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if p == "." || p == "" {
		p = "index.html"
	}
	f, err := s.spaFS.Open(p)
	if err != nil {
		p = "index.html"
		f, err = s.spaFS.Open(p)
	}
	if err != nil {
		notFound(w)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		notFound(w)
		return
	}
	seeker, ok := f.(io.ReadSeeker)
	if !ok {
		notFound(w)
		return
	}
	if c := mime.TypeByExtension(path.Ext(p)); c != "" {
		w.Header().Set("Content-Type", c)
	}
	if strings.Contains(p, "/assets/") || strings.HasPrefix(p, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; img-src 'self' data: blob:; media-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	}
	http.ServeContent(w, r, p, st.ModTime(), seeker)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	payload, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(append(payload, '\n'))
}
func writeAPIError(w http.ResponseWriter, err error) {
	if api := timeoutAPIError(err); api != nil {
		fields := map[string]any{"message": api.Message, "type": api.Type, "code": api.Code}
		addUpstreamErrorFields(fields, api)
		if api.UpstreamStatus >= 400 && api.UpstreamStatus <= 599 {
			if retryAfter := safeUpstreamRetryAfter(api.RetryAfter, time.Now()); retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
		}
		writeJSON(w, api.Status, map[string]any{"error": fields})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]any{"message": "internal server error", "type": "server_error", "code": "internal_error"}})
}
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, max int64) bool {
	tooLarge := func(limit int64) {
		if limit > 0 && limit%(1<<20) == 0 {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": fmt.Sprintf("request body is too large (limit %d MiB)", limit>>20)})
			return
		}
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": fmt.Sprintf("request body is too large (limit %d bytes)", limit)})
	}
	if r.ContentLength > max {
		tooLarge(max)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, max)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			tooLarge(maxErr.Limit)
			return false
		}
		writeJSON(w, 400, map[string]any{"error": "invalid request body"})
		return false
	}
	return true
}
func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, 400, map[string]any{"error": "invalid id"})
		return 0, false
	}
	return id, true
}

func remoteIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	peer := net.ParseIP(h)
	if peer != nil && peer.IsLoopback() {
		if forwarded := net.ParseIP(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); forwarded != nil {
			return forwarded.String()
		}
	}
	return h
}

func (s *Server) requireAdmin(next http.HandlerFunc, csrf bool) http.HandlerFunc {
	return s.requireAdminSession(func(w http.ResponseWriter, r *http.Request, _ AdminRecord) {
		next(w, r)
	}, csrf)
}

// Credential changes must use the same account revision that authenticated the request.
func (s *Server) requireAdminSession(next func(http.ResponseWriter, *http.Request, AdminRecord), csrf bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, err := r.Cookie(sessionCookie)
		if err != nil {
			writeJSON(w, 401, map[string]any{"error": "authentication required", "code": "authentication_required"})
			return
		}
		csrfValue := ""
		if csrf {
			if origin := r.Header.Get("Origin"); origin != "https://"+s.cfg.AdminHost {
				writeJSON(w, 403, map[string]any{"error": "invalid origin", "code": "invalid_origin"})
				return
			}
			cookie, err := r.Cookie(csrfCookie)
			if err != nil || cookie.Value == "" || r.Header.Get("X-CSRF-Token") != cookie.Value {
				writeJSON(w, 403, map[string]any{"error": "csrf validation failed", "code": "invalid_csrf"})
				return
			}
			csrfValue = cookie.Value
		}
		admin, err := s.store.ValidateSession(r.Context(), session.Value, csrfValue, csrf)
		if err != nil {
			// A delayed 401 must not clear cookies already replaced by a new login.
			writeJSON(w, 401, map[string]any{"error": "session expired", "code": "session_expired"})
			return
		}
		next(w, r, admin)
	}
}

func clearAdminCookies(w http.ResponseWriter) {
	for _, name := range []string{sessionCookie, csrfCookie} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0), Secure: true, HttpOnly: name == sessionCookie, SameSite: http.SameSiteStrictMode})
	}
}

func (s *Server) systemSnapshot() map[string]any {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	dbSize := int64(0)
	if st, err := os.Stat(s.store.Path()); err == nil {
		dbSize = st.Size()
	}
	return map[string]any{"uptime_seconds": int64(time.Since(s.cfg.StartedAt).Seconds()), "version": s.cfg.Version, "git_commit": s.cfg.Commit, "go_version": runtime.Version(), "memory_alloc_bytes": m.Alloc, "resources": s.resourceSnapshot(&m), "database_path": s.store.Path(), "database_bytes": dbSize}
}

func (s *Server) logf(format string, args ...any) {
	if s.logger != nil {
		s.logger.Printf(format, args...)
	}
}
