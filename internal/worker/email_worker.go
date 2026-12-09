package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/labib0x9/ffgif/internal/media"

	"github.com/labib0x9/ffgif/internal/port/queue"
	amqp "github.com/rabbitmq/amqp091-go"
)

type EmailWorker struct {
	client     queue.Queue
	mailer     EmailSender
	maxRetries int
}

func NewEmailWorker(client queue.Queue, mailer EmailSender) *EmailWorker {
	return &EmailWorker{
		client:     client,
		mailer:     mailer,
		maxRetries: 3,
	}
}

func (w *EmailWorker) Run(ctx context.Context, name string, concurrency int) error {
	msgs, err := w.client.ConsumeEmail(ctx, name, concurrency)
	if err != nil {
		return err
	}
	defer w.client.CloseConsumerChannel(name)
	slog.Info("Email worker started", "concurrency", concurrency)

	return loop(ctx, msgs, concurrency, w.handle)
}

func (w *EmailWorker) handle(ctx context.Context, d amqp.Delivery) {
	var msg queue.EmailMessage
	if err := json.Unmarshal(d.Body, &msg); err != nil {
		slog.Error("invalid email message", "error", err)
		_ = d.Nack(false, false)
		return
	}

	// Addresses are personal data: log the job type, not the recipient.
	log := slog.With("type", msg.Name)
	settle(ctx, d, w.send(msg), w.maxRetries, log)
}

func (w *EmailWorker) send(msg queue.EmailMessage) error {
	switch msg.Name {
	case "signup", "resend-verify":
		return w.mailer.SendVerificationToken(msg.To, msg.Token)
	case "forgot-password":
		return w.mailer.SendResetPassword(msg.To, msg.Token)
	case "reset-password":
		return w.mailer.SendResetNotification(msg.To)
	case "share":
		return w.mailer.SendShareNotification(msg.To, msg.Token)
	default:
		return fmt.Errorf("%w: unknown email job type %q", media.ErrPermanent, msg.Name)
	}
}
