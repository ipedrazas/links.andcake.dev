// Package jobs defines the background jobs and the queue clients that
// enqueue and run them.
package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// CaptureArgs asks for the page of one snapshot to be captured.
type CaptureArgs struct {
	SnapshotID uuid.UUID `json:"snapshot_id"`
}

// Kind names the job in the queue.
func (CaptureArgs) Kind() string { return "capture" }

// InsertOpts makes a capture run once only. A failed capture is shown to the
// owner, who decides whether to try again.
func (CaptureArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

// SnapshotCapturer does the work of a capture job.
type SnapshotCapturer interface {
	Run(ctx context.Context, snapshotID uuid.UUID) error
}

type captureWorker struct {
	river.WorkerDefaults[CaptureArgs]
	capturer SnapshotCapturer
	logger   *slog.Logger
}

func (w *captureWorker) Work(ctx context.Context, job *river.Job[CaptureArgs]) error {
	err := w.capturer.Run(ctx, job.Args.SnapshotID)
	if err != nil {
		w.logger.Error("capture failed", "snapshot_id", job.Args.SnapshotID, "error", err)
	} else {
		w.logger.Info("capture finished", "snapshot_id", job.Args.SnapshotID)
	}
	return err
}

// Queue enqueues jobs. The server uses it; it never runs them.
type Queue struct {
	client *river.Client[pgx.Tx]
}

// NewQueue returns a queue that can enqueue jobs.
func NewQueue(pool *pgxpool.Pool, logger *slog.Logger) (*Queue, error) {
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Logger: logger})
	if err != nil {
		return nil, err
	}
	return &Queue{client: client}, nil
}

// EnqueueCapture schedules a capture inside tx, so it is only scheduled if
// the transaction commits.
func (q *Queue) EnqueueCapture(ctx context.Context, tx pgx.Tx, snapshotID uuid.UUID) error {
	_, err := q.client.InsertTx(ctx, tx, CaptureArgs{SnapshotID: snapshotID}, nil)
	return err
}

// Runner runs jobs. The worker process starts one.
type Runner = river.Client[pgx.Tx]

// NewRunner returns a client that runs jobs once started.
func NewRunner(pool *pgxpool.Pool, capturer SnapshotCapturer, logger *slog.Logger) (*Runner, error) {
	workers := river.NewWorkers()
	river.AddWorker(workers, &captureWorker{capturer: capturer, logger: logger})

	return river.NewClient(riverpgxv5.New(pool), &river.Config{
		Logger: logger,
		// Each capture drives its own browser tab; keep the number modest.
		Queues:  map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 4}},
		Workers: workers,
		// Longer than the capture's own time limit, so the job is not cut
		// off before it has recorded why it failed.
		JobTimeout: 3 * time.Minute,
	})
}
