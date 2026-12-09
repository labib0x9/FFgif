package rabbitmq

import (
	"context"
	"fmt"

	queuedomain "github.com/labib0x9/ffgif/internal/port/queue"
	amqp "github.com/rabbitmq/amqp091-go"
)

// consume starts a consumer named name on queueName with its own channel.
// prefetch bounds how many unacked messages it holds.
func (r *rabbitMQ) consume(ctx context.Context, queueName string, name string, prefetch int) (<-chan amqp.Delivery, error) {
	ch, err := r.channel()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", queuedomain.ErrOpeningChannel, err)
	}

	if err := ch.Qos(prefetch, 0, false); err != nil {
		_ = ch.Close()
		return nil, fmt.Errorf("%w: %w", queuedomain.ErrQoSFailed, err)
	}

	msgs, err := ch.ConsumeWithContext(ctx, queueName, name, false, false, false, false, nil)
	if err != nil {
		_ = ch.Close()
		return nil, err
	}
	r.consumerCh.Store(name, ch)
	return msgs, nil
}

func (r *rabbitMQ) ConsumeEmail(ctx context.Context, name string, concurrency int) (<-chan amqp.Delivery, error) {
	return r.consume(ctx, EmailQueue, name, concurrency)
}

func (r *rabbitMQ) ConsumeVideo(ctx context.Context, name string, concurrency int) (<-chan amqp.Delivery, error) {
	return r.consume(ctx, ProcessQueue, name, concurrency)
}

func (r *rabbitMQ) ConsumeRawVideo(ctx context.Context, name string, concurrency int) (<-chan amqp.Delivery, error) {
	return r.consume(ctx, UploadProcessQueue, name, concurrency)
}
