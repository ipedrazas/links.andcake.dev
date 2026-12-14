// Command worker runs background jobs: at present, page captures.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ipedrazas/links.andcake.dev/internal/capture"
	"github.com/ipedrazas/links.andcake.dev/internal/config"
	"github.com/ipedrazas/links.andcake.dev/internal/jobs"
	"github.com/ipedrazas/links.andcake.dev/internal/objectstore"
	"github.com/ipedrazas/links.andcake.dev/internal/reviews"
	"github.com/ipedrazas/links.andcake.dev/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("worker failed", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load("database", "worker", "objectstore")
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	objects := objectstore.New(cfg.ObjectStore)
	if cfg.CreateBucket {
		if err := objects.EnsureBucket(ctx); err != nil {
			return err
		}
	}

	// The browser connection must outlive ctx, so jobs that are finishing
	// during shutdown can still use it.
	browser, err := capture.Connect(context.WithoutCancel(ctx), cfg.ChromeURL)
	if err != nil {
		return err
	}
	defer browser.Close()

	capturer := reviews.NewCapturer(pool, browser, objects, logger)
	runner, err := jobs.NewRunner(pool, capturer, logger)
	if err != nil {
		return fmt.Errorf("create job runner: %w", err)
	}
	if err := runner.Start(ctx); err != nil {
		return fmt.Errorf("start job runner: %w", err)
	}
	logger.Info("worker started")

	<-ctx.Done()
	logger.Info("worker stopping")

	// Give running jobs a moment to finish before the process exits.
	stopCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := runner.Stop(stopCtx); err != nil {
		return fmt.Errorf("stop job runner: %w", err)
	}
	return nil
}
