package worker

// EmailSender delivers the transactional mails queued by the API. The
// SMTP mailer implements it.
//
//go:generate mockgen -source=email_sender.go -destination=mocks/mock_email_sender.go -package=mocks
type EmailSender interface {
	SendVerificationToken(email string, token string) error
	SendResetPassword(email string, token string) error
	SendResetNotification(email string) error
	SendShareNotification(email string, token string) error
}
