package worker

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"

	"github.com/labib0x9/ffgif/internal/media"

	"github.com/labib0x9/ffgif/internal/port/queue"
	"github.com/minio/minio-go/v7/pkg/notification"
	amqp "github.com/rabbitmq/amqp091-go"
)

type ProcessingWorker struct {
	client     queue.Queue
	srv        media.Service
	maxRetries int
}

func NewProcessingWorker(srv media.Service, client queue.Queue) *ProcessingWorker {
	return &ProcessingWorker{
		srv:        srv,
		client:     client,
		maxRetries: 2,
	}
}

func (w *ProcessingWorker) Run(ctx context.Context, name string, concurrency int) error {
	msgs, err := w.client.ConsumeRawVideo(ctx, name, concurrency)
	if err != nil {
		return err
	}
	defer w.client.CloseConsumerChannel(name)

	slog.Info("Raw Video Processing worker started", "concurrency", concurrency)
	return loop(ctx, msgs, concurrency, w.handle)
}

func (w *ProcessingWorker) handle(ctx context.Context, d amqp.Delivery) {
	var msg notification.Info
	if err := json.Unmarshal(d.Body, &msg); err != nil {
		slog.Error("invalid notification message", "error", err)
		_ = d.Nack(false, false)
		return
	}

	if msg.Err != nil || len(msg.Records) == 0 {
		slog.Error("invalid notification message: empty records or error", "error", msg.Err)
		_ = d.Nack(false, false)
		return
	}

	key, err := url.QueryUnescape(msg.Records[0].S3.Object.Key)
	if err != nil {
		slog.Error("decode key failed", "key", msg.Records[0].S3.Object.Key, "error", err)
		_ = d.Nack(false, false)
		return
	}
	log := slog.With("key", key)

	if err := w.srv.UpdateUploadingStatus(ctx, key, "processing"); err != nil {
		settle(ctx, d, err, w.maxRetries, log)
		return
	}
	log.Info("processing raw video")

	err = w.srv.ProcessAndSave(ctx, key)
	if err != nil {
		// Tell the client only once no retry is left.
		if lastAttempt(d, w.maxRetries) || media.IsPermanent(err) {
			if serr := w.srv.UpdateUploadingStatus(ctx, key, "failed"); serr != nil {
				log.Error("UpdateUploadingStatus(failed) failed", "error", serr)
			}
		}
		settle(ctx, d, err, w.maxRetries, log)
		return
	}

	if err := w.srv.UpdateUploadingStatus(ctx, key, "ok"); err != nil {
		log.Error("UpdateUploadingStatus(ok) failed", "error", err)
	}
	settle(ctx, d, nil, w.maxRetries, log)
	log.Info("raw video processed successfully")
}
