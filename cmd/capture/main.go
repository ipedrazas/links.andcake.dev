// Command capture freezes web pages into snapshots from the command line. It
// exists for the capture spike and for debugging the capture pipeline.
//
//	capture snap [-o dir] <url>       capture one page into a folder
//	capture verify <dir|file.html>    open a snapshot and report how it renders
//	capture corpus [-o dir] <file>    capture and verify every URL in a list
//	capture rescore <dir>             recompute visual differences for a corpus run
//
// It needs a Chrome with the DevTools protocol exposed; `docker compose up
// chrome` provides one. CHROME_URL (default ws://127.0.0.1:9222) says where
// it is, and SNAPSHOT_HOST (default host.docker.internal) is the name by
// which that Chrome can reach this machine.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/ipedrazas/links.andcake.dev/internal/capture"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "capture:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: capture <snap|verify|corpus> [flags] <argument>")
	}

	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	out := flags.String("o", "snapshot", "output folder")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return fmt.Errorf("%s takes exactly one argument", args[0])
	}
	target := flags.Arg(0)

	if args[0] == "rescore" {
		return rescore(target)
	}

	browser, err := capture.Connect(ctx, envOr("CHROME_URL", "ws://127.0.0.1:9222"))
	if err != nil {
		return err
	}
	defer browser.Close()

	switch args[0] {
	case "snap":
		return snap(ctx, browser, target, *out)
	case "verify":
		return verify(ctx, browser, target)
	case "corpus":
		return corpus(ctx, browser, target, *out)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func snap(ctx context.Context, browser *capture.Browser, pageURL, dir string) error {
	snapshot, err := browser.Capture(ctx, pageURL, capture.Options{})
	if err != nil {
		return err
	}
	if err := snapshot.Write(dir); err != nil {
		return err
	}
	fmt.Printf("%s\n  %d assets, %d failed, %.1f MB, %.1fs\n  written to %s\n",
		snapshot.Title, len(snapshot.Assets), len(snapshot.Failures),
		float64(snapshot.TotalBytes)/(1<<20), snapshot.Seconds, dir)
	for _, w := range snapshot.Warnings {
		fmt.Println("  warning:", w)
	}
	return nil
}

func verify(ctx context.Context, browser *capture.Browser, path string) error {
	check, err := verifyPath(ctx, browser, path, capture.Options{})
	if err != nil {
		return err
	}
	fmt.Printf("images %d (%d broken), fonts %d loaded (%d failed), scripts %d, handlers %d, external requests %d\n",
		check.Images, check.BrokenImages, check.FontsLoaded, check.FontsFailed,
		check.Scripts, check.Handlers, len(check.ExternalRequests))
	for _, r := range check.ExternalRequests {
		fmt.Println("  external:", r)
	}
	if check.Scripts > 0 || check.Handlers > 0 || len(check.ExternalRequests) > 0 {
		return errors.New("snapshot is not self-contained and script-free")
	}
	return nil
}

// verifyPath serves a snapshot folder (or the folder of a single HTML file)
// over HTTP for as long as the browser needs to check it.
func verifyPath(ctx context.Context, browser *capture.Browser, path string, opts capture.Options) (*capture.Check, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	dir, file := path, "index.html"
	if !info.IsDir() {
		dir, file = filepath.Dir(path), filepath.Base(path)
	}

	// Listen on every interface: Chrome runs in a container and reaches this
	// machine through the Docker host gateway.
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", ":0") //nolint:gosec // a debugging tool, serving one folder briefly
	if err != nil {
		return nil, err
	}
	server := &http.Server{Handler: http.FileServer(http.Dir(dir)), ReadHeaderTimeout: 10 * time.Second}
	go server.Serve(listener) //nolint:errcheck // ends when the server is closed below
	defer server.Close()      //nolint:errcheck // nothing to do if closing fails

	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return nil, err
	}
	host := net.JoinHostPort(envOr("SNAPSHOT_HOST", "host.docker.internal"), port)
	return browser.Verify(ctx, "http://"+host+"/"+file, opts)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
