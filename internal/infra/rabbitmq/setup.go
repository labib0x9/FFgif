package rabbitmq

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/labib0x9/ffgif/config"
	"github.com/labib0x9/ffgif/internal/port/queue"
	amqp "github.com/rabbitmq/amqp091-go"
)

var (
	EmailQueue         = "email.queue"
	ProcessQueue       = "process.queue"
	UploadProcessQueue = "process.upload.queue"
)

// MaxDeliveries is how many times a message is delivered before the broker
// dead-letters it. Workers retry within this budget; it is the backstop if
// a worker crashes mid-message over and over.
const MaxDeliveries = 5

type rabbitMQ struct {
	url string

	mu     sync.RWMutex
	conn   *amqp.Connection
	closed bool
	done   chan struct{}

	pubMu sync.Mutex
	pubCh *amqp.Channel
	confs chan amqp.Confirmation

	consumerCh sync.Map // consumer name -> *amqp.Channel
}

// NewRabbitMQ connects to the broker and keeps the connection up: when it
// drops, it is re-dialled in the background with backoff. Publishers and
// new consumers use the current connection.
func NewRabbitMQ(cnf *config.RabbitMq) (queue.Queue, error) {
	r := &rabbitMQ{
		url:  fmt.Sprintf("amqp://%s:%s@%s/", cnf.User, cnf.Pass, cnf.Addr),
		done: make(chan struct{}),
	}
	if err := r.dial(); err != nil {
		// Never include the URL: it carries the credentials.
		return nil, fmt.Errorf("rabbitmq dial %s: %w", cnf.Addr, err)
	}
	slog.Info("rabbitmq connected", "addr", cnf.Addr)
	return r, nil
}

func (r *rabbitMQ) dial() error {
	conn, err := amqp.Dial(r.url)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.conn = conn
	r.mu.Unlock()

	notify := conn.NotifyClose(make(chan *amqp.Error, 1))
	go r.watch(notify)
	return nil
}

// watch re-dials after an unexpected close, backing off up to 30 s.
func (r *rabbitMQ) watch(notify <-chan *amqp.Error) {
	select {
	case <-r.done:
		return
	case amqpErr, ok := <-notify:
		if !ok && amqpErr == nil {
			// Graceful close (Close was called).
			r.mu.RLock()
			closed := r.closed
			r.mu.RUnlock()
			if closed {
				return
			}
		}
		slog.Error("rabbitmq connection lost, reconnecting", "err", amqpErr)
	}

	backoff := time.Second
	for {
		select {
		case <-r.done:
			return
		case <-time.After(backoff):
		}
		if err := r.dial(); err != nil {
			slog.Error("rabbitmq reconnect failed", "err", err, "retry_in", backoff)
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		slog.Info("rabbitmq reconnected")
		return
	}
}

func (r *rabbitMQ) connection() (*amqp.Connection, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.conn == nil || r.conn.IsClosed() {
		return nil, errors.New("rabbitmq: not connected")
	}
	return r.conn, nil
}

// Healthy reports whether the broker connection is open.
func (r *rabbitMQ) Healthy(context.Context) error {
	_, err := r.connection()
	return err
}

func (r *rabbitMQ) channel() (*amqp.Channel, error) {
	conn, err := r.connection()
	if err != nil {
		return nil, err
	}
	return conn.Channel()
}

// workQueueArgs declares a quorum queue: redeliveries are counted in the
// x-delivery-count header, and after MaxDeliveries the broker moves the
// message to the dead-letter queue.
func workQueueArgs(name string) amqp.Table {
	return amqp.Table{
		"x-queue-type":              "quorum",
		"x-delivery-limit":          int32(MaxDeliveries),
		"x-dead-letter-exchange":    "",
		"x-dead-letter-routing-key": getDeadQueue(name),
	}
}

// Setup declares the queues and binds the upload exchange. It is idempotent.
//
// The work queues are quorum queues. A deployment that still has the old
// classic queues of the same names must delete them once (they only hold
// transient work); the declare otherwise fails with PRECONDITION_FAILED.
func Setup(q queue.Queue, cnf *config.Minio) error {
	r, ok := q.(*rabbitMQ)
	if !ok {
		return fmt.Errorf("type not matched")
	}
	ch, err := r.channel()
	if err != nil {
		return fmt.Errorf("setup channel: %w", err)
	}
	defer ch.Close()

	for _, name := range []string{EmailQueue, ProcessQueue, UploadProcessQueue} {
		if _, err := ch.QueueDeclare(getDeadQueue(name), true, false, false, false, nil); err != nil {
			return fmt.Errorf("declare %s: %w", getDeadQueue(name), err)
		}
		if _, err := ch.QueueDeclare(name, true, false, false, false, workQueueArgs(name)); err != nil {
			return fmt.Errorf("declare %s: %w", name, err)
		}
	}

	if err := ch.ExchangeDeclare(cnf.ExchangeQueue, "fanout", true, false, false, false, nil); err != nil {
		return fmt.Errorf("declare exchange %s: %w", cnf.ExchangeQueue, err)
	}
	if err := ch.QueueBind(UploadProcessQueue, "", cnf.ExchangeQueue, false, nil); err != nil {
		return fmt.Errorf("bind %s: %w", UploadProcessQueue, err)
	}

	slog.Info("RabbitMq setup complete")
	return nil
}

func (r *rabbitMQ) CloseConsumerChannel(name string) error {
	val, ok := r.consumerCh.LoadAndDelete(name)
	if !ok {
		return fmt.Errorf("error on fetching consumer")
	}
	ch := val.(*amqp.Channel)
	if ch.IsClosed() {
		return nil
	}
	return ch.Close()
}

func (r *rabbitMQ) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	close(r.done)
	conn := r.conn
	r.mu.Unlock()

	r.consumerCh.Range(func(key, value any) bool {
		if ch, ok := value.(*amqp.Channel); ok && ch != nil && !ch.IsClosed() {
			_ = ch.Close()
		}
		return true
	})

	r.pubMu.Lock()
	if r.pubCh != nil && !r.pubCh.IsClosed() {
		_ = r.pubCh.Close()
	}
	r.pubMu.Unlock()

	if conn != nil && !conn.IsClosed() {
		return conn.Close()
	}
	return nil
}

func getDeadQueue(queue string) string {
	return queue + ".dead"
}
