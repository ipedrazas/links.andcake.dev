package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/ipedrazas/links.andcake.dev/internal/capture"
)

// row is one corpus page's measurements.
type row struct {
	N            int      `json:"n"`
	Platform     string   `json:"platform"`
	URL          string   `json:"url"`
	Dir          string   `json:"dir"`
	Error        string   `json:"error,omitempty"`
	Blocked      bool     `json:"blocked,omitempty"`
	Seconds      float64  `json:"seconds"`
	MB           float64  `json:"mb"`
	Assets       int      `json:"assets"`
	Failures     int      `json:"failures"`
	LiveImages   int      `json:"live_images"`
	LiveBroken   int      `json:"live_broken_images"`
	SnapImages   int      `json:"snap_images"`
	SnapBroken   int      `json:"snap_broken_images"`
	LiveFonts    int      `json:"live_fonts"`
	SnapFonts    int      `json:"snap_fonts"`
	LiveFrames   int      `json:"live_frames"`
	TextCoverage float64  `json:"text_coverage"`
	LiveWords    int      `json:"live_words"`
	Scripts      int      `json:"scripts"`
	External     int      `json:"external_requests"`
	DiffTop      float64  `json:"visual_diff_top"`
	DiffMiddle   float64  `json:"visual_diff_middle"`
	Warnings     []string `json:"warnings,omitempty"`
}

// corpus captures and verifies every page listed in file. Each line is a
// platform name and a URL separated by whitespace; blank lines and lines
// starting with # are skipped.
func corpus(ctx context.Context, browser *capture.Browser, file, out string) error {
	f, err := os.Open(file) //nolint:gosec // the path comes from the person running the tool
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only

	var rows []row
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		r := row{N: len(rows) + 1, Platform: fields[0], URL: fields[1]}
		r.Dir = fmt.Sprintf("%02d-%s", r.N, hostOf(r.URL))
		fmt.Printf("%2d  %s\n", r.N, r.URL)
		if err := captureRow(ctx, browser, &r, filepath.Join(out, r.Dir)); err != nil {
			r.Error = err.Error()
			fmt.Println("    failed:", err)
		}
		rows = append(rows, r)
	}
	if err := scanner.Err(); err != nil {
		return err
	}

	return writeResults(out, rows)
}

func writeResults(out string, rows []row) error {
	data, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "results.json"), data, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "results.md"), []byte(table(rows)), 0o600)
}

func captureRow(ctx context.Context, browser *capture.Browser, r *row, dir string) error {
	opts := capture.Options{Screenshots: true}

	snapshot, err := browser.Capture(ctx, r.URL, opts)
	if err != nil {
		return err
	}
	if err := snapshot.Write(dir); err != nil {
		return err
	}
	r.Seconds = snapshot.Seconds
	r.MB = float64(snapshot.TotalBytes) / (1 << 20)
	r.Assets, r.Failures = len(snapshot.Assets), len(snapshot.Failures)
	r.LiveImages, r.LiveBroken = snapshot.Live.Images, snapshot.Live.BrokenImages
	r.LiveFonts, r.LiveFrames = snapshot.Live.FontsLoaded, snapshot.Live.Frames
	r.LiveWords = len(strings.Fields(snapshot.Live.Text))
	r.Warnings = snapshot.Warnings
	r.Blocked = snapshot.Blocked

	check, err := verifyPath(ctx, browser, dir, opts)
	if err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	if err := check.Shots.Write(dir, "snap"); err != nil {
		return err
	}
	r.SnapImages, r.SnapBroken = check.Images, check.BrokenImages
	r.SnapFonts = check.FontsLoaded
	r.Scripts = check.Scripts + check.Handlers
	r.External = len(check.ExternalRequests)
	r.TextCoverage = capture.TextCoverage(snapshot.Live.Text, check.Text)
	r.DiffTop, r.DiffMiddle = diffDir(dir)
	return nil
}

// diffDir compares the live and snapshot screenshots stored in dir.
func diffDir(dir string) (top, middle float64) {
	top, _ = visualDiff(filepath.Join(dir, "live-top.jpg"), filepath.Join(dir, "snap-top.jpg"))
	middle, _ = visualDiff(filepath.Join(dir, "live-middle.jpg"), filepath.Join(dir, "snap-middle.jpg"))
	return top, middle
}

// visualDiff reports the share of pixels, from 0 to 1, that differ visibly
// between two screenshots of the same size.
func visualDiff(pathA, pathB string) (float64, error) {
	a, err := decodeJPEG(pathA)
	if err != nil {
		return 1, err
	}
	b, err := decodeJPEG(pathB)
	if err != nil {
		return 1, err
	}
	bounds := a.Bounds().Intersect(b.Bounds())
	if bounds.Empty() {
		return 1, nil
	}

	const tolerance = 40 << 8 // per channel, of 65535: ignores JPEG noise and font smoothing
	differing := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			ar, ag, ab, _ := a.At(x, y).RGBA()
			br, bg, bb, _ := b.At(x, y).RGBA()
			if absDiff(ar, br) > tolerance || absDiff(ag, bg) > tolerance || absDiff(ab, bb) > tolerance {
				differing++
			}
		}
	}
	return float64(differing) / float64(bounds.Dx()*bounds.Dy()), nil
}

func absDiff(a, b uint32) uint32 {
	if a > b {
		return a - b
	}
	return b - a
}

func decodeJPEG(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	return jpeg.Decode(f)
}

// rescore recomputes the visual differences of an earlier corpus run from the
// screenshots it left behind, and rewrites its results files.
func rescore(out string) error {
	data, err := os.ReadFile(filepath.Join(out, "results.json"))
	if err != nil {
		return err
	}
	var rows []row
	if err := json.Unmarshal(data, &rows); err != nil {
		return err
	}
	for i := range rows {
		if rows[i].Error == "" && !rows[i].Blocked {
			rows[i].DiffTop, rows[i].DiffMiddle = diffDir(filepath.Join(out, rows[i].Dir))
		}
	}
	return writeResults(out, rows)
}

func table(rows []row) string {
	var b strings.Builder
	b.WriteString("| # | Platform | Page | Time | Size | Assets (failed) | Images live / snapshot (broken) | Fonts live / snapshot | Text kept | Scripts | External requests | Pixels changed, top / middle |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, r := range rows {
		if r.Error != "" {
			fmt.Fprintf(&b, "| %d | %s | %s | failed: %s | | | | | | | | |\n", r.N, r.Platform, hostOf(r.URL), r.Error)
			continue
		}
		if r.Blocked {
			fmt.Fprintf(&b, "| %d | %s | %s | blocked by a bot check | | | | | | | | |\n", r.N, r.Platform, hostOf(r.URL))
			continue
		}
		fmt.Fprintf(&b, "| %d | %s | %s | %.0fs | %.1f MB | %d (%d) | %d / %d (%d) | %d / %d | %.0f%% | %d | %d | %.1f%% / %.1f%% |\n",
			r.N, r.Platform, hostOf(r.URL), r.Seconds, r.MB, r.Assets, r.Failures,
			r.LiveImages, r.SnapImages, r.SnapBroken, r.LiveFonts, r.SnapFonts,
			r.TextCoverage*100, r.Scripts, r.External, r.DiffTop*100, r.DiffMiddle*100)
	}
	return b.String()
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "unknown"
	}
	return strings.TrimPrefix(u.Host, "www.")
}
