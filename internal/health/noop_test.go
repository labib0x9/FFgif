package health

import (
	"context"
	"time"

	"github.com/labib0x9/ffgif/internal/port/queue"
	amqp "github.com/rabbitmq/amqp091-go"
)

type cacheNoop struct{}

func (cacheNoop) Set(context.Context, string, string, time.Duration) error { return nil }
func (cacheNoop) Get(context.Context, string) (string, error)              { return "", nil }

type queueNoop struct{}

func (queueNoop) PublishEmail(context.Context, queue.EmailMessage) error { return nil }
func (queueNoop) PublishVideo(context.Context, queue.VideoMessage) error { return nil }
func (queueNoop) ConsumeEmail(context.Context, string, int) (<-chan amqp.Delivery, error) {
	return nil, nil
}
func (queueNoop) ConsumeVideo(context.Context, string, int) (<-chan amqp.Delivery, error) {
	return nil, nil
}
func (queueNoop) ConsumeRawVideo(context.Context, string, int) (<-chan amqp.Delivery, error) {
	return nil, nil
}
func (queueNoop) Close() error                      { return nil }
func (queueNoop) CloseConsumerChannel(string) error { return nil }
