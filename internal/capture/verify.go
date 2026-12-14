package capture

import (
	"context"
	"net/url"
	"strings"
)

// Check is the result of opening a snapshot in the browser.
type Check struct {
	Metrics
	// ExternalRequests lists every request the snapshot made to a host other
	// than the one serving it. A sound snapshot makes none.
	ExternalRequests []string `json:"external_requests"`
	Warnings         []string `json:"warnings"`
	Shots            Shots    `json:"-"`
}

// Verify opens the snapshot served at snapshotURL and reports how it renders
// and whether it reaches out to the network.
func (b *Browser) Verify(_ context.Context, snapshotURL string, opts Options) (*Check, error) {
	served, err := url.Parse(snapshotURL)
	if err != nil {
		return nil, err
	}

	t, err := b.newTab()
	if err != nil {
		return nil, err
	}
	defer t.close()

	check := &Check{}
	if check.Warnings, err = t.settle(snapshotURL); err != nil {
		return nil, err
	}
	if check.Metrics, err = t.metrics(); err != nil {
		return nil, err
	}
	if opts.Screenshots {
		if check.Shots, err = t.shots(); err != nil {
			return nil, err
		}
	}

	for _, requested := range t.requestURLs() {
		u, err := url.Parse(requested)
		if err != nil || u.Host != served.Host {
			check.ExternalRequests = append(check.ExternalRequests, requested)
		}
	}
	return check, nil
}

// TextCoverage reports what share of the words in want also appear in got,
// counting repeats, from 0 to 1. It measures how much of a live page's text
// survived into its snapshot.
func TextCoverage(want, got string) float64 {
	wantWords := strings.Fields(want)
	if len(wantWords) == 0 {
		return 1
	}
	available := map[string]int{}
	for word := range strings.FieldsSeq(got) {
		available[word]++
	}
	found := 0
	for _, word := range wantWords {
		if available[word] > 0 {
			available[word]--
			found++
		}
	}
	return float64(found) / float64(len(wantWords))
}
