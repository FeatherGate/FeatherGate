package gatewaycmd

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata" // Fall back to embedded IANA rules on minimal hosts.

	"github.com/FeatherGate/FeatherGate/internal/app"
)

// Main starts either command with the build information supplied by the linker.
func Main(version, commit string) {
	syscall.Umask(0o077)
	if err := run(os.Args[1:], version, commit); err != nil {
		log.Printf("fatal: %v", err)
		os.Exit(1)
	}
}

func run(args []string, version, commit string) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
		args = args[1:]
	}
	dbPath := env("GATEWAY_DB", "/opt/ai-gateway/data/gateway.db")
	switch cmd {
	case "serve":
		return serve(dbPath, version, commit)
	case "init":
		if len(args) != 0 {
			return fmt.Errorf("usage: %s init", filepath.Base(os.Args[0]))
		}
		return initAdmin(dbPath)
	case "admin":
		if len(args) == 1 {
			switch args[0] {
			case "reset-password":
				return resetPassword(dbPath)
			case "credentials-path":
				path, err := credentialsPath(dbPath)
				if err != nil {
					return err
				}
				fmt.Println(path)
				return nil
			case "apply-credentials":
				return applyCredentials(dbPath)
			}
		}
		return fmt.Errorf("usage: %s admin reset-password | credentials-path | apply-credentials", filepath.Base(os.Args[0]))
	case "backup":
		if len(args) != 1 {
			return fmt.Errorf("usage: %s backup <path>", filepath.Base(os.Args[0]))
		}
		return backup(dbPath, args[0])
	case "restore":
		if len(args) != 1 {
			return fmt.Errorf("usage: %s restore <path> (stop the gateway first)", filepath.Base(os.Args[0]))
		}
		return restore(dbPath, args[0])
	case "key":
		if len(args) >= 2 && args[0] == "create" {
			return createKey(dbPath, args[1])
		}
		return fmt.Errorf("usage: %s key create <name>", filepath.Base(os.Args[0]))
	case "version":
		fmt.Printf("%s (%s)\n", version, commit)
		return nil
	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func openStore(path string) (*app.Store, error) { return app.OpenStore(path) }
func initAdmin(path string) error {
	username := env("GATEWAY_ADMIN_USERNAME", app.DefaultAdminUsername)
	if err := app.ValidateAdminUsername(username); err != nil {
		return fmt.Errorf("GATEWAY_ADMIN_USERNAME: %w", err)
	}
	s, err := openStore(path)
	if err != nil {
		return err
	}
	defer s.Close()
	password, err := appPassword()
	if err != nil {
		return err
	}
	hash, err := app.HashPassword(password)
	if err != nil {
		return err
	}
	created, err := s.CreateAdminWithUsernameIfMissing(context.Background(), username, hash)
	if err != nil {
		return err
	}
	if !created {
		return errors.New("administrator is already initialized; use admin reset-password")
	}
	admin, err := s.Admin(context.Background())
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"username": admin.Username, "temporary_password": password, "must_change_password": admin.MustChange})
}
func resetPassword(path string) error {
	s, err := openStore(path)
	if err != nil {
		return err
	}
	defer s.Close()
	password, err := appPassword()
	if err != nil {
		return err
	}
	hash, err := app.HashPassword(password)
	if err != nil {
		return err
	}
	if err = s.ReplaceAdminPassword(context.Background(), hash, true); err != nil {
		return err
	}
	admin, err := s.Admin(context.Background())
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"username": admin.Username, "temporary_password": password, "all_sessions_revoked": true})
}
func appPassword() (string, error) { return randomReadablePassword() }
func randomReadablePassword() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789!@#$%^&*"
	for i := range b {
		b[i] = chars[int(b[i])%len(chars)]
	}
	return string(b), nil
}

func backup(path, destination string) error {
	s, err := openStore(path)
	if err != nil {
		return err
	}
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err = s.Backup(ctx, destination); err != nil {
		return err
	}
	fmt.Printf("backup created: %s\n", destination)
	return nil
}
func restore(path, source string) error {
	lock, err := acquireLock(path+".lock", true)
	if err != nil {
		return errors.New("gateway appears to be running; stop the gateway before restore")
	}
	defer releaseLock(lock)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	before, err := app.RestoreDatabase(ctx, path, source)
	if err != nil {
		return err
	}
	fmt.Printf("database restored; previous database backup: %s\n", before)
	return nil
}
func createKey(path, name string) error {
	s, err := openStore(path)
	if err != nil {
		return err
	}
	defer s.Close()
	plain, err := randomGatewayKey()
	if err != nil {
		return err
	}
	enabled := true
	k, err := s.CreateKey(context.Background(), app.KeyInput{Name: name, Enabled: &enabled, PermissionMode: "all"}, plain)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"id": k.ID, "name": k.Name, "secret": plain, "shown_once": true})
}
func randomGatewayKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "sk-gw-" + fmt.Sprintf("%x", b), nil
}

func serve(path, version, commit string) error {
	lock, err := acquireLock(path+".lock", true)
	if err != nil {
		return fmt.Errorf("another gateway process holds the database lock: %w", err)
	}
	defer releaseLock(lock)
	store, err := openStore(path)
	if err != nil {
		return err
	}
	defer store.Close()
	if err = store.MustHaveAdmin(context.Background()); err != nil {
		return err
	}
	logger := log.New(os.Stdout, "feathergate ", log.LstdFlags|log.LUTC)
	requireProxy, err := strconv.ParseBool(env("GATEWAY_REQUIRE_UPSTREAM_PROXY", "false"))
	if err != nil {
		return fmt.Errorf("GATEWAY_REQUIRE_UPSTREAM_PROXY must be true or false: %w", err)
	}
	warnRetiredAdmissionSettings(os.LookupEnv, logger)
	cfg := app.Config{
		ManageGoMemory:           true,
		ListenAddr:               env("GATEWAY_LISTEN", "127.0.0.1:8080"),
		DatabasePath:             path,
		APIHost:                  env("GATEWAY_API_HOST", "api.example.invalid"),
		AdminHost:                env("GATEWAY_ADMIN_HOST", "admin.example.invalid"),
		UpstreamProxy:            env("GATEWAY_UPSTREAM_PROXY", ""),
		RequireProxy:             requireProxy,
		TrustedLoopbackUpstreams: env("GATEWAY_TRUSTED_LOOPBACK_UPSTREAMS", ""),
		Version:                  version,
		Commit:                   commit,
		StartedAt:                time.Now(),
	}
	adapters := app.NewBuiltinAdapterRegistry()
	allowPrivate, _ := strconv.ParseBool(env("GATEWAY_ALLOW_PRIVATE_UPSTREAMS", "false"))
	server, err := app.NewServer(cfg, store, adapters, allowPrivate, logger)
	if err != nil {
		return err
	}
	defer server.CloseUpstreams()
	// This fallback bounds non-chat endpoints. Chat uploads override it with
	// the live timeouts.request_body setting and clear it before model execution.
	httpServer := &http.Server{Addr: cfg.ListenAddr, Handler: server.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 0, IdleTimeout: 120 * time.Second, MaxHeaderBytes: 1 << 20}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go server.RunJobs(ctx)
	errCh := make(chan error, 1)
	go func() {
		logger.Printf("starting version=%s commit=%s listen=%s", version, commit, cfg.ListenAddr)
		errCh <- httpServer.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return httpServer.Shutdown(shutdownCtx)
	case err = <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func acquireLock(path string, nonblock bool) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if nonblock {
		how |= syscall.LOCK_NB
	}
	if err = syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
func releaseLock(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}
func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// Check presence only. Legacy values, including invalid ones, never affect
// startup or leak into log messages.
func warnRetiredAdmissionSettings(lookup func(string) (string, bool), logger *log.Logger) {
	for _, name := range []string{"GATEWAY_CHAT_READ_PARSE_SLOTS", "GATEWAY_CHAT_ADMISSION_WAITERS", "GATEWAY_CHAT_ADMISSION_WAIT_MS", "GATEWAY_CHAT_REQUEST_RESOURCE_MIB", "GATEWAY_CHAT_AGGREGATE_RESOURCE_MIB"} {
		if _, ok := lookup(name); ok {
			logger.Printf("WARNING: %s is ignored. Use the memory limit in the admin console.", name)
		}
	}
}
