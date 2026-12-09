package rabbitmq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/labib0x9/ffgif/internal/port/queue"
	amqp "github.com/rabbitmq/amqp091-go"
)

// publisherChannel returns the shared confirm-mode channel, opening it on
// first use or after it was closed (for example by a reconnect). Callers
// hold pubMu.
func (r *rabbitMQ) publisherChannel() (*amqp.Channel, error) {
	if r.pubCh != nil && !r.pubCh.IsClosed() {
		return r.pubCh, nil
	}
	ch, err := r.channel()
	if err != nil {
		return nil, err
	}
	if err := ch.Confirm(false); err != nil {
		_ = ch.Close()
		return nil, fmt.Errorf("enable publisher confirms: %w", err)
	}
	r.pubCh = ch
	return ch, nil
}

// publish sends a persistent message and waits for the broker to confirm it
// was stored. It retries a few times on a closed channel or a nack.
func (r *rabbitMQ) publish(ctx context.Context, queueName string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("%w: %w", queue.ErrMessageEncodingFailed, err)
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var lastErr error
	backoff := 100 * time.Millisecond
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return errors.Join(lastErr, ctx.Err())
			case <-time.After(backoff):
			}
			backoff *= 2
		}
		if lastErr = r.publishOnce(ctx, queueName, body); lastErr == nil {
			return nil
		}
	}
	return fmt.Errorf("%w: %w", queue.ErrPublishMessageFailed, lastErr)
}

func (r *rabbitMQ) publishOnce(ctx context.Context, queueName string, body []byte) error {
	r.pubMu.Lock()
	defer r.pubMu.Unlock()

	ch, err := r.publisherChannel()
	if err != nil {
		return err
	}

	conf, err := ch.PublishWithDeferredConfirmWithContext(ctx, "", queueName, true, false, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Timestamp:    time.Now(),
		Body:         body,
	})
	if err != nil {
		_ = ch.Close()
		r.pubCh = nil
		return fmt.Errorf("publish: %w", err)
	}

	acked, err := conf.WaitContext(ctx)
	if err != nil {
		_ = ch.Close()
		r.pubCh = nil
		return fmt.Errorf("wait for confirm: %w", err)
	}
	if !acked {
		return errors.New("broker refused the message (nack)")
	}
	return nil
}

func (r *rabbitMQ) PublishEmail(ctx context.Context, msg queue.EmailMessage) error {
	return r.publish(ctx, EmailQueue, msg)
}

func (r *rabbitMQ) PublishVideo(ctx context.Context, msg queue.VideoMessage) error {
	return r.publish(ctx, ProcessQueue, msg)
}
