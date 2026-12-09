package queue

import (
	"context"

	amqp "github.com/rabbitmq/amqp091-go"
)

//go:generate mockgen -source=repository.go -destination=mocks/mock_queue.go -package=mocks
type Queue interface {
	PublishEmail(ctx context.Context, msg EmailMessage) error
	PublishVideo(ctx context.Context, msg VideoMessage) error

	ConsumeEmail(ctx context.Context, name string, concurrency int) (<-chan amqp.Delivery, error)
	ConsumeVideo(ctx context.Context, name string, concurrency int) (<-chan amqp.Delivery, error)
	ConsumeRawVideo(ctx context.Context, name string, concurrency int) (<-chan amqp.Delivery, error)

	Close() error
	CloseConsumerChannel(name string) error
}
