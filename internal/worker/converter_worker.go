package worker

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/labib0x9/ffgif/internal/media"

	"github.com/labib0x9/ffgif/internal/port/queue"
	amqp "github.com/rabbitmq/amqp091-go"
)

type VideoWorker struct {
	client     queue.Queue
	srv        media.Service
	maxRetries int
}

func NewVideoWorker(srv media.Service, client queue.Queue) *VideoWorker {
	return &VideoWorker{
		srv:        srv,
		client:     client,
		maxRetries: 2,
	}
}

func (w *VideoWorker) Run(ctx context.Context, name string, concurrency int) error {
	msgs, err := w.client.ConsumeVideo(ctx, name, concurrency)
	if err != nil {
		return err
	}
	defer w.client.CloseConsumerChannel(name)

	slog.Info("Video Processing worker started", "concurrency", concurrency)
	return loop(ctx, msgs, concurrency, w.handle)
}

func (w *VideoWorker) handle(ctx context.Context, d amqp.Delivery) {
	var msg queue.VideoMessage
	if err := json.Unmarshal(d.Body, &msg); err != nil {
		slog.Error("invalid video message", "error", err)
		_ = d.Nack(false, false)
		return
	}

	log := slog.With("job_id", msg.JobId, "user_id", msg.UserID)
	log.Info("converting video", "key", msg.Key)

	msg.Retries = int(retryCount(d.Headers))
	msg.LastAttempt = lastAttempt(d, w.maxRetries)
	settle(ctx, d, w.srv.Process(ctx, msg), w.maxRetries, log)
}
