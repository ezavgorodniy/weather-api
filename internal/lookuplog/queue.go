package lookuplog

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// Outcomes of an entry, as reported to a Recorder.
const (
	ResultWritten = "written"
	ResultFailed  = "failed"
	ResultDropped = "dropped"
)

// Store writes one entry. MySQLStore satisfies it.
type Store interface {
	Insert(ctx context.Context, entry Entry) error
}

// Recorder is told what happened to each entry. It must be safe for concurrent use.
type Recorder func(ctx context.Context, result string)

// Queue stores entries in the background, so a slow or unavailable database never delays a
// response or holds requests. When the queue is full, new entries are dropped and counted
// rather than waited for.
type Queue struct {
	entries      chan Entry
	store        Store
	writeTimeout time.Duration
	record       Recorder
	logger       *slog.Logger

	stopOnce sync.Once
	stop     chan struct{}
	stopped  chan struct{}
}

// NewQueue returns a Queue that holds up to size entries and gives each write writeTimeout.
// Call Run to start storing, and Close to stop.
func NewQueue(
	store Store, size int, writeTimeout time.Duration, record Recorder, logger *slog.Logger,
) *Queue {
	return &Queue{
		// A deviation from "channel size is one or none": the buffer is the queue. Its size,
		// from configuration, bounds the memory a database outage can use.
		entries:      make(chan Entry, size),
		store:        store,
		writeTimeout: writeTimeout,
		record:       record,
		logger:       logger,
		stop:         make(chan struct{}),
		stopped:      make(chan struct{}),
	}
}

// Enqueue accepts entry for storage, or drops it when the queue is full or closed.
func (queue *Queue) Enqueue(ctx context.Context, entry Entry) {
	select {
	case <-queue.stop:
		queue.record(ctx, ResultDropped)
		return
	default:
	}
	entry.enqueuedAt = time.Now()
	select {
	case queue.entries <- entry:
	default:
		queue.record(ctx, ResultDropped)
	}
}

// Run stores entries until Close is called, then stores the ones already queued.
func (queue *Queue) Run() {
	defer close(queue.stopped)
	for {
		select {
		case entry := <-queue.entries:
			queue.write(entry)
		case <-queue.stop:
			queue.drain()
			return
		}
	}
}

// drain stores every entry already queued.
func (queue *Queue) drain() {
	for {
		select {
		case entry := <-queue.entries:
			queue.write(entry)
		default:
			return
		}
	}
}

// write stores one entry within the write timeout and logs how long the query took. The
// request that produced it is over, so the write gets a context of its own, without the
// request's deadline or cancellation but joined to its span: the database spans then appear
// in the request's trace, after the response, and the logs carry its trace ID.
func (queue *Queue) write(entry Entry) {
	ctx, cancel := context.WithTimeout(
		trace.ContextWithSpanContext(context.Background(), entry.SpanContext), queue.writeTimeout)
	defer cancel()
	startedAt := time.Now()
	err := queue.store.Insert(ctx, entry.bounded())
	attributes := []any{
		slog.String("request_id", entry.RequestID),
		slog.Float64("duration_ms", milliseconds(time.Since(startedAt))),
		slog.Float64("queue_wait_ms", milliseconds(startedAt.Sub(entry.enqueuedAt))),
	}
	if err != nil {
		queue.record(ctx, ResultFailed)
		queue.logger.WarnContext(ctx, "lookup log write failed",
			append(attributes, slog.String("error", err.Error()))...)
		return
	}
	queue.record(ctx, ResultWritten)
	queue.logger.InfoContext(ctx, "lookup log written", attributes...)
}

// milliseconds converts duration to fractional milliseconds, as the logs report durations.
func milliseconds(duration time.Duration) float64 {
	return float64(duration) / float64(time.Millisecond)
}

// Close stops accepting entries and waits for queued ones to be stored, until ctx ends.
// Entries still queued when ctx ends are lost.
func (queue *Queue) Close(ctx context.Context) error {
	queue.stopOnce.Do(func() { close(queue.stop) })
	select {
	case <-queue.stopped:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
