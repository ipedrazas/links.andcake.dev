//go:build integration

package jobs_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/ipedrazas/links.andcake.dev/internal/jobs"
	"github.com/ipedrazas/links.andcake.dev/internal/testdb"
)

// A job enqueued through the server's insert-only client is completed by the
// worker's client.
func TestPingJobIsCompletedByWorker(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	logger := slog.New(slog.DiscardHandler)

	inserter, err := jobs.NewInsertClient(pool, logger)
	if err != nil {
		t.Fatalf("NewInsertClient: %v", err)
	}
	worker, err := jobs.NewWorkerClient(pool, logger)
	if err != nil {
		t.Fatalf("NewWorkerClient: %v", err)
	}

	events, cancel := worker.Subscribe(river.EventKindJobCompleted, river.EventKindJobFailed)
	defer cancel()

	if err := worker.Start(ctx); err != nil {
		t.Fatalf("start worker: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := worker.Stop(stopCtx); err != nil {
			t.Errorf("stop worker: %v", err)
		}
	})

	inserted, err := inserter.Insert(ctx, jobs.PingArgs{}, nil)
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}

	select {
	case event := <-events:
		if event.Kind != river.EventKindJobCompleted {
			t.Fatalf("event kind = %s, want %s", event.Kind, river.EventKindJobCompleted)
		}
		if event.Job.ID != inserted.Job.ID {
			t.Errorf("completed job id = %d, want %d", event.Job.ID, inserted.Job.ID)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("job was not completed within 15s")
	}
}
