// Command egress runs the filtering forward proxy that the capture browser
// uses for all of its traffic.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ipedrazas/links.andcake.dev/internal/egress"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	addr := os.Getenv("EGRESS_LISTEN_ADDR")
	if addr == "" {
		addr = ":3128"
	}
	var allowHosts []string
	for host := range strings.SplitSeq(os.Getenv("EGRESS_ALLOW_HOSTS"), ",") {
		if host = strings.ToLower(strings.TrimSpace(host)); host != "" {
			allowHosts = append(allowHosts, host)
		}
	}
	if len(allowHosts) > 0 {
		logger.Warn("EGRESS_ALLOW_HOSTS is set: these hosts bypass the public-address check; use in tests only", "hosts", allowHosts)
	}

	server := &http.Server{
		Addr:              addr,
		Handler:           egress.New(egress.Options{Logger: logger, AllowHosts: allowHosts}),
		ReadHeaderTimeout: 10 * time.Second,
		// No read or write timeout: tunnels stay open for as long as a page loads.
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()

	logger.Info("egress proxy started", "addr", addr)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("egress proxy failed", "error", err)
		os.Exit(1)
	}
}
