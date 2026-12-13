// Package jobs defines the background jobs and the queue clients that
// enqueue and run them.
package jobs

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// Client is the queue client used by both the server and the worker.
type Client = river.Client[pgx.Tx]

// PingArgs is a job that does nothing. It proves that a job enqueued by the
// server is picked up and completed by the worker.
type PingArgs struct{}

// Kind names the job in the queue.
func (PingArgs) Kind() string { return "ping" }

type pingWorker struct {
	river.WorkerDefaults[PingArgs]
	logger *slog.Logger
}

func (w *pingWorker) Work(_ context.Context, job *river.Job[PingArgs]) error {
	w.logger.Info("ping job completed", "job_id", job.ID)
	return nil
}

// NewInsertClient returns a client that can enqueue jobs but never runs them.
func NewInsertClient(pool *pgxpool.Pool, logger *slog.Logger) (*Client, error) {
	return river.NewClient(riverpgxv5.New(pool), &river.Config{Logger: logger})
}

// NewWorkerClient returns a client that runs jobs once started.
func NewWorkerClient(pool *pgxpool.Pool, logger *slog.Logger) (*Client, error) {
	workers := river.NewWorkers()
	river.AddWorker(workers, &pingWorker{logger: logger})

	return river.NewClient(riverpgxv5.New(pool), &river.Config{
		Logger:  logger,
		Queues:  map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 10}},
		Workers: workers,
	})
}
