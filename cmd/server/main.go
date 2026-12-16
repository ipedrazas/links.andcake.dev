// Command server serves the app's pages and API.
//
// Run with -healthcheck to query a running server's health endpoint and
// exit 0 or 1; container health checks use this because the image has no
// shell or curl.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ipedrazas/links.andcake.dev/internal/auth"
	"github.com/ipedrazas/links.andcake.dev/internal/config"
	"github.com/ipedrazas/links.andcake.dev/internal/httpserver"
	"github.com/ipedrazas/links.andcake.dev/internal/jobs"
	"github.com/ipedrazas/links.andcake.dev/internal/objectstore"
	"github.com/ipedrazas/links.andcake.dev/internal/reviews"
	"github.com/ipedrazas/links.andcake.dev/internal/snaptoken"
	"github.com/ipedrazas/links.andcake.dev/internal/store"
	"github.com/ipedrazas/links.andcake.dev/internal/store/dbgen"
)

func main() {
	healthcheck := flag.Bool("healthcheck", false, "check a running server's health and exit")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	run := serve
	if *healthcheck {
		run = checkHealth
	}
	if err := run(logger); err != nil {
		logger.Error("server failed", "error", err)
		os.Exit(1)
	}
}

func serve(logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load("database", "server", "objectstore")
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	queue, err := jobs.NewQueue(pool, logger)
	if err != nil {
		return fmt.Errorf("create job queue: %w", err)
	}
	tokens, err := snaptoken.NewSigner(cfg.SnapshotTokenKey)
	if err != nil {
		return err
	}
	objects := objectstore.New(cfg.ObjectStore)
	if cfg.CreateBucket {
		if err := objects.EnsureBucket(ctx); err != nil {
			return err
		}
	}
	limits := auth.DefaultLimits
	if cfg.LinksPerEmail > 0 {
		limits.PerEmail = cfg.LinksPerEmail
	}
	if cfg.LinksPerIP > 0 {
		limits.PerIP = cfg.LinksPerIP
	}

	app := &httpserver.App{
		DB:             pool,
		Reviews:        reviews.NewService(pool, queue),
		Auth:           auth.NewService(pool, auth.Options{Queue: queue, Limits: limits}),
		Tokens:         tokens,
		SnapshotOrigin: cfg.SnapshotOrigin,
		SecureCookies:  strings.HasPrefix(cfg.AppOrigin, "https://"),
		TrustProxy:     cfg.TrustProxy,
		Logger:         logger,
	}
	appHandler, err := app.Handler()
	if err != nil {
		return err
	}
	snapshots := &httpserver.Snapshots{
		Queries:        dbgen.New(pool),
		Store:          objects,
		Tokens:         tokens,
		AppOrigin:      cfg.AppOrigin,
		SnapshotOrigin: cfg.SnapshotOrigin,
		Logger:         logger,
	}

	// Two listeners, one per origin. Snapshots must never be reachable on
	// the app's origin, so they get their own port and their own handler.
	servers := []*http.Server{
		{Addr: cfg.ListenAddr, Handler: appHandler, ReadHeaderTimeout: 10 * time.Second},
		{Addr: cfg.SnapshotListenAddr, Handler: snapshots.Handler(), ReadHeaderTimeout: 10 * time.Second},
	}
	serveErr := make(chan error, len(servers))
	for _, srv := range servers {
		go func() { serveErr <- srv.ListenAndServe() }()
	}
	logger.Info("server started", "app_addr", cfg.ListenAddr, "snapshot_addr", cfg.SnapshotListenAddr)

	select {
	case err := <-serveErr:
		return fmt.Errorf("listen: %w", err)
	case <-ctx.Done():
	}
	logger.Info("server stopping")

	stopCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var stopErr error
	for _, srv := range servers {
		if err := srv.Shutdown(stopCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			stopErr = errors.Join(stopErr, fmt.Errorf("shut down %s: %w", srv.Addr, err))
		}
	}
	return stopErr
}

func checkHealth(*slog.Logger) error {
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("parse LISTEN_ADDR: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	url := "http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil) //nolint:gosec // the host is fixed to loopback; only the port is configurable
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // as above
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // nothing useful to do on a failed close
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health check returned %s", resp.Status)
	}
	return nil
}
