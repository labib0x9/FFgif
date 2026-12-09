package worker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/labib0x9/ffgif/internal/media"

	"github.com/labib0x9/ffgif/internal/port/queue"
	amqp "github.com/rabbitmq/amqp091-go"
)

// DrainTimeout is how long a stopping worker waits for in-flight messages
// before cancelling them. Long enough for one conversion.
var DrainTimeout = 2 * time.Minute

// RetryBackoff is the pause before a failed message is requeued; it grows
// with each attempt so a failing dependency is not hammered.
var RetryBackoff = func(attempt int64) time.Duration {
	return time.Duration(attempt+1) * 500 * time.Millisecond
}

// loop consumes msgs with at most concurrency handlers at a time.
//
// When ctx is cancelled it stops taking messages and waits up to
// DrainTimeout for running handlers, which get a context that survives the
// shutdown signal, so a deploy does not kill a conversion halfway. Unfinished
// handlers are then cancelled; their messages are redelivered.
func loop(ctx context.Context, msgs <-chan amqp.Delivery, concurrency int, handle func(context.Context, amqp.Delivery)) error {
	hctx, hcancel := context.WithCancel(context.WithoutCancel(ctx))
	defer hcancel()

	var wg sync.WaitGroup
	drain := func() {
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(DrainTimeout):
			slog.Warn("worker drain timed out, cancelling in-flight messages")
			hcancel()
			<-done
		}
	}

	sem := make(chan struct{}, max(concurrency, 1))
	for {
		select {
		case <-ctx.Done():
			drain()
			return nil
		case d, ok := <-msgs:
			if !ok {
				drain()
				return queue.ErrConsumerChannelClosed
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				// Not started: the broker redelivers it.
				_ = d.Nack(false, true)
				drain()
				return nil
			}
			wg.Add(1)
			go func(d amqp.Delivery) {
				defer wg.Done()
				defer func() { <-sem }()
				handle(hctx, d)
			}(d)
		}
	}
}

// settle acks a success. A failure is requeued while the retry budget lasts
// and the error is not permanent; otherwise it is dead-lettered.
func settle(ctx context.Context, d amqp.Delivery, err error, maxRetries int, log *slog.Logger) {
	if err == nil {
		if aerr := d.Ack(false); aerr != nil {
			log.Error("ack failed", "error", aerr)
		}
		return
	}

	attempt := retryCount(d.Headers)
	if !errors.Is(err, media.ErrPermanent) && attempt < int64(maxRetries) {
		log.Warn("message failed, will retry", "error", err, "attempt", attempt+1, "max_retries", maxRetries)
		select {
		case <-time.After(RetryBackoff(attempt)):
		case <-ctx.Done():
		}
		_ = d.Nack(false, true)
		return
	}

	log.Error("message failed permanently, dead-lettering", "error", err, "attempt", attempt+1)
	_ = d.Nack(false, false)
}

// lastAttempt reports whether this delivery is the last one the worker
// will retry.
func lastAttempt(d amqp.Delivery, maxRetries int) bool {
	return retryCount(d.Headers) >= int64(maxRetries)
}

// retryCount is how many times the message was delivered before. Quorum
// queues count requeues in x-delivery-count; messages that went through a
// dead-letter cycle carry the count in x-death.
func retryCount(headers amqp.Table) int64 {
	if headers == nil {
		return 0
	}
	if n, ok := toInt64(headers["x-delivery-count"]); ok {
		return n
	}
	raw, ok := headers["x-death"]
	if !ok || raw == nil {
		return 0
	}
	var first any
	switch v := raw.(type) {
	case []any:
		if len(v) > 0 {
			first = v[0]
		}
	case []amqp.Table:
		if len(v) > 0 {
			first = v[0]
		}
	case []map[string]any:
		if len(v) > 0 {
			first = v[0]
		}
	}
	switch entry := first.(type) {
	case amqp.Table:
		n, _ := toInt64(entry["count"])
		return n
	case map[string]any:
		n, _ := toInt64(entry["count"])
		return n
	}
	return 0
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case int:
		return int64(n), true
	case int16:
		return int64(n), true
	case int8:
		return int64(n), true
	}
	return 0, false
}
