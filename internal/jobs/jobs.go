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

// emailQueue keeps email apart from captures, so that a run of slow captures
// does not hold up a sign-in link someone is waiting for.
const emailQueue = "email"

// LoginLinkArgs asks for a sign-in link to be emailed. The link's secret is
// made when the job runs and is never stored here.
type LoginLinkArgs struct {
	Email string `json:"email"`
	// DisplayName is the name the person gave, if they gave one.
	DisplayName string `json:"display_name,omitempty"`
	// SourceURL is the page to start a review of once they have signed in.
	SourceURL string `json:"source_url,omitempty"`
	// Create says whether to send a link to an address that has no account
	// yet. Someone starting a review gets one; someone asking to sign in
	// only gets one if they have signed up before.
	Create bool `json:"create,omitempty"`
}

// Kind names the job in the queue.
func (LoginLinkArgs) Kind() string { return "login_link" }

// InsertOpts allows a few attempts: mail services have bad moments.
func (LoginLinkArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: emailQueue, MaxAttempts: 3}
}

// LoginLinkSender does the work of a login link job.
type LoginLinkSender interface {
	SendLink(ctx context.Context, request LoginLinkArgs) error
}

type loginLinkWorker struct {
	river.WorkerDefaults[LoginLinkArgs]
	sender LoginLinkSender
	logger *slog.Logger
}

func (w *loginLinkWorker) Work(ctx context.Context, job *river.Job[LoginLinkArgs]) error {
	err := w.sender.SendLink(ctx, job.Args)
	if err != nil {
		w.logger.Error("sending a sign-in link failed", "attempt", job.Attempt, "error", err)
	}
	return err
}

// Give up on a mail service that does not answer; the job is tried again.
func (w *loginLinkWorker) Timeout(*river.Job[LoginLinkArgs]) time.Duration { return 30 * time.Second }

// CleanupArgs asks for expired sign-in data to be deleted.
type CleanupArgs struct{}

// Kind names the job in the queue.
func (CleanupArgs) Kind() string { return "cleanup" }

// Cleaner does the work of a cleanup job.
type Cleaner interface {
	Cleanup(ctx context.Context) error
}

type cleanupWorker struct {
	river.WorkerDefaults[CleanupArgs]
	cleaner Cleaner
}

func (w *cleanupWorker) Work(ctx context.Context, _ *river.Job[CleanupArgs]) error {
	return w.cleaner.Cleanup(ctx)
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

// EnqueueLoginLink schedules the sending of a sign-in link.
func (q *Queue) EnqueueLoginLink(ctx context.Context, request LoginLinkArgs) error {
	_, err := q.client.Insert(ctx, request, nil)
	return err
}

// Runner runs jobs. The worker process starts one.
type Runner = river.Client[pgx.Tx]

// Workers are the things that do each kind of job.
type Workers struct {
	Capturer SnapshotCapturer
	Links    LoginLinkSender
	Cleaner  Cleaner
}

// NewRunner returns a client that runs jobs once started.
func NewRunner(pool *pgxpool.Pool, does Workers, logger *slog.Logger) (*Runner, error) {
	workers := river.NewWorkers()
	river.AddWorker(workers, &captureWorker{capturer: does.Capturer, logger: logger})
	river.AddWorker(workers, &loginLinkWorker{sender: does.Links, logger: logger})
	river.AddWorker(workers, &cleanupWorker{cleaner: does.Cleaner})

	return river.NewClient(riverpgxv5.New(pool), &river.Config{
		Logger: logger,
		Queues: map[string]river.QueueConfig{
			// Each capture drives its own browser tab; keep the number modest.
			river.QueueDefault: {MaxWorkers: 4},
			emailQueue:         {MaxWorkers: 4},
		},
		Workers: workers,
		PeriodicJobs: []*river.PeriodicJob{
			river.NewPeriodicJob(
				river.PeriodicInterval(time.Hour),
				func() (river.JobArgs, *river.InsertOpts) { return CleanupArgs{}, nil },
				&river.PeriodicJobOpts{RunOnStart: true},
			),
		},
		// Longer than the capture's own time limit, so the job is not cut
		// off before it has recorded why it failed.
		JobTimeout: 3 * time.Minute,
	})
}
