// Command avsm-api is the optional AVSM API server for
// AV-System-Metrics. It serves aggregated and raw (non-sensitive) event data
// to the Metrics Visualizer and to custom reporting apps.
//
// Subcommands:
//
//	avsm-api              run the HTTP API (default)
//	avsm-api healthcheck  GET the local /health endpoint; exit 0 when healthy
//	avsm-api provision    create/repair the database roles, auth schema, grants, and indexes
//	avsm-api user ...     manage dashboard users (add, passwd, disable, enable, list)
//	avsm-api token ...    manage API tokens (create, revoke, list)
package main

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Startup connection retry window for the API server.
var (
	startupDBTimeout  = 60 * time.Second
	startupDBInterval = 2 * time.Second
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	command := ""
	if len(os.Args) > 1 {
		command = os.Args[1]
	}
	switch command {
	case "":
		if err := runServer(); err != nil {
			log.Fatalf("avsm-api: %v", err)
		}
	case "healthcheck":
		if err := runHealthcheck(); err != nil {
			log.Printf("healthcheck failed: %v", err)
			os.Exit(1)
		}
	case "provision":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runProvision(ctx); err != nil {
			stop()
			log.Fatalf("api provisioning failed: %v", err)
		}
	case "user", "token":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		code := runAdminCommand(ctx, os.Args)
		stop()
		os.Exit(code)
	default:
		fmt.Fprintln(os.Stderr, "usage: avsm-api [healthcheck|provision|user|token]")
		os.Exit(2)
	}
}

func runServer() error {
	applyContainerMemoryLimit()
	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("configuration error: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := openDB(ctx, cfg.databaseURL, configurePool)
	if err != nil {
		return fmt.Errorf("database error: %w", err)
	}
	defer db.Close()

	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	result, err := runSelfCheck(checkCtx, db)
	cancel()
	if err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	}
	log.Printf("avsm-api: database role %q passed the read-only self-check", result.User)

	authDB, err := openDB(ctx, cfg.authDatabaseURL, configureAuthPool)
	if err != nil {
		return fmt.Errorf("sign-in database error: %w", err)
	}
	defer authDB.Close()
	checkCtx, cancel = context.WithTimeout(ctx, 10*time.Second)
	authResult, err := runAuthSelfCheck(checkCtx, authDB)
	cancel()
	if err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	}
	log.Printf("avsm-api: database role %q passed the sign-in data self-check", authResult.User)

	certs, err := newCertSource(cfg, time.Now, log.Printf)
	if err != nil {
		return fmt.Errorf("TLS error: %w", err)
	}

	authStore := newPGAuthStore(authDB)
	srv := newServer(cfg, newPGStore(db), authStore)
	srv.setCertSource(certs)
	webDir := strings.TrimSpace(os.Getenv("WEB_DIR"))
	if webDir == "" {
		webDir = defaultWebDir
	}
	web, err := loadWebApp(os.DirFS(webDir))
	if err != nil {
		return err
	}
	if !cfg.dashboard {
		if web.has("/") {
			log.Printf("avsm-api: not serving the Monitoring Dashboard (ENABLE_DASHBOARD is not true)")
		}
		web = web.withoutDashboard()
	}
	if web == nil {
		log.Printf("avsm-api: no web app builds to serve in %s; serving the API only", webDir)
	} else {
		log.Printf("avsm-api: serving the web apps in %s at %s", webDir, strings.Join(web.apps, ", "))
	}
	srv.setWebApp(web)
	go srv.auth.run(ctx)
	go newMonitorRunner(srv.monitor, newPGStore(db), pgListen(cfg.databaseURL)).run(ctx)
	httpServer := newHTTPServer(cfg, srv)
	httpServer.RegisterOnShutdown(srv.stream.close)
	if certs != nil {
		httpServer.TLSConfig.GetCertificate = certs.getCertificate
		go certs.run(ctx)
	}

	errCh := make(chan error, 1)
	go func() {
		if certs != nil {
			log.Printf("avsm-api: listening on %s (HTTPS, TLS_MODE=%s)", cfg.addr, cfg.tlsMode)
			errCh <- httpServer.ListenAndServeTLS("", "")
			return
		}
		log.Printf("avsm-api: listening on %s (plain HTTP, TLS_MODE=off; use a TLS reverse proxy outside trusted networks)", cfg.addr)
		errCh <- httpServer.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("server error: %w", err)
		}
	case <-ctx.Done():
		log.Printf("avsm-api: shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown error: %w", err)
		}
	}
	return nil
}

// cgroupMemoryFiles are the container memory limit files for cgroup v2 and v1.
var cgroupMemoryFiles = []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"}

// applyContainerMemoryLimit sets a soft Go heap limit (80% of the container's
// memory limit) unless GOMEMLIMIT is set, so the garbage collector works
// harder before the kernel would kill the container for exceeding its limit.
func applyContainerMemoryLimit() {
	if strings.TrimSpace(os.Getenv("GOMEMLIMIT")) != "" {
		return
	}
	limit, ok := cgroupMemoryLimit(cgroupMemoryFiles)
	if !ok {
		return
	}
	soft := limit / 10 * 8
	debug.SetMemoryLimit(soft)
	log.Printf("avsm-api: Go memory limit set to %d MiB (80%% of the container limit)", soft>>20)
}

// cgroupMemoryLimit returns the first finite limit found in paths.
func cgroupMemoryLimit(paths []string) (int64, bool) {
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		value := strings.TrimSpace(string(data))
		limit, err := strconv.ParseInt(value, 10, 64)
		// "max" (v2) and the huge v1 default both mean unlimited.
		if err != nil || limit <= 0 || limit >= 1<<50 {
			return 0, false
		}
		return limit, true
	}
	return 0, false
}

func newHTTPServer(cfg config, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              cfg.addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		// Longer than the 20 s per-request query timeout plus encoding time.
		WriteTimeout:   35 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: maxHeaderBytes,
		TLSConfig:      &tls.Config{MinVersion: tls.VersionTLS12},
		ErrorLog:       log.New(handshakeNoiseFilter{w: os.Stderr}, "avsm-api: ", log.LstdFlags|log.LUTC),
	}
}

// handshakeNoiseFilter drops the TLS handshake errors that internet scanners
// trigger constantly, while keeping every other server error (such as
// recovered handler panics) in the log.
type handshakeNoiseFilter struct{ w io.Writer }

func (f handshakeNoiseFilter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "TLS handshake error") {
		return len(p), nil
	}
	return f.w.Write(p)
}

// openDB opens a pool and waits (bounded) for the database.
func openDB(ctx context.Context, dsn string, configure func(*sql.DB)) (*sql.DB, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, errors.New("could not configure the database connection")
	}
	configure(db)
	deadline := time.Now().Add(startupDBTimeout)
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = db.PingContext(pingCtx)
		cancel()
		if err == nil {
			return db, nil
		}
		if ctx.Err() != nil || time.Now().Add(startupDBInterval).After(deadline) {
			db.Close()
			return nil, err
		}
		log.Printf("avsm-api: waiting for database: %v", err)
		timer := time.NewTimer(startupDBInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			db.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func runHealthcheck() error {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("TLS_MODE")))
	tlsEnabled := mode == tlsModeSelfSigned || mode == tlsModeProvided
	endpoint := strings.TrimSpace(os.Getenv("HEALTHCHECK_URL"))
	if endpoint == "" {
		endpoint = healthcheckURLFromAddr(getenvDefault("ADDR", defaultAddr), tlsEnabled)
	}
	client := &http.Client{Timeout: 2 * time.Second, Transport: healthcheckTransport(endpoint)}
	resp, err := client.Get(endpoint)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %s from %s", resp.Status, endpoint)
	}
	return nil
}

// healthcheckTransport skips certificate verification only for loopback
// HTTPS targets: the certificate names the public host, not 127.0.0.1, and
// the probe never sends credentials.
func healthcheckTransport(endpoint string) http.RoundTripper {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if strings.HasPrefix(endpoint, "https://") && isLoopbackURL(endpoint) {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true} //nolint:gosec // loopback probe only
	}
	return transport
}

func isLoopbackURL(endpoint string) bool {
	rest := strings.TrimPrefix(strings.TrimPrefix(endpoint, "https://"), "http://")
	hostport, _, _ := strings.Cut(rest, "/")
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func healthcheckURLFromAddr(addr string, tlsEnabled bool) string {
	scheme := "http"
	if tlsEnabled {
		scheme = "https"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		_, port, _ = net.SplitHostPort(defaultAddr)
		return scheme + "://" + net.JoinHostPort("127.0.0.1", port) + "/health"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return scheme + "://" + net.JoinHostPort(host, port) + "/health"
}
