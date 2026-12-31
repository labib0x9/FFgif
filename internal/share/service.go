package share

//go:generate mockgen -source=service.go -destination=mocks/mock_share_service.go -package=mocks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/labib0x9/ffgif/internal/apperr"
	tokenpkg "github.com/labib0x9/ffgif/internal/security/token"

	"github.com/labib0x9/ffgif/internal/account"
	"github.com/labib0x9/ffgif/internal/media"
	"github.com/labib0x9/ffgif/internal/port/queue"
)

type Service interface {
	Create(ctx context.Context, sharedBy string, gifKey string, sharedWith string, expiresAt time.Time) error
	CreateByToken(ctx context.Context, sharedBy string, gifKey string, sharedWithEmail string, expiresAt time.Time) (string, error)
	Delete(ctx context.Context, userId, gifKey, shareId string) error
	Get(ctx context.Context, user string) ([]GifResponse, error)
	GetByToken(ctx context.Context, token string) (GifTokenResponse, error)
	DownloadByToken(ctx context.Context, token string) (string, error)
	MediaURLByToken(ctx context.Context, token string, kind string) (string, error)
}

type service struct {
	authRepo  account.AuthRepository
	gifRepo   media.GifRepository
	shareRepo ShareRepository
	storage   media.StorageRepository
	queue     queue.Queue
}

func NewService(
	authRepo account.AuthRepository,
	gifRepo media.GifRepository,
	shareRepo ShareRepository,
	storage media.StorageRepository,
	queue queue.Queue,
) Service {
	return &service{
		authRepo:  authRepo,
		gifRepo:   gifRepo,
		shareRepo: shareRepo,
		storage:   storage,
		queue:     queue,
	}
}

// shareBy = id of user, sharedWith = email of user
func (s *service) Create(ctx context.Context, sharedBy string, gifKey string, sharedWith string, expiresAt time.Time) error {
	if !validExpiry(expiresAt) {
		return ErrInvalidExpiry
	}

	sharedUser, err := s.authRepo.GetByEmail(ctx, account.NormalizeEmail(sharedWith))
	if err != nil {
		if errors.Is(err, account.ErrInvalidCredential) || errors.Is(err, sql.ErrNoRows) || errors.Is(err, account.ErrUserNotFound) {
			return fmt.Errorf("authRepo.GetByEmail: %w: %w", account.ErrUserNotFound, err)
		}
		return fmt.Errorf("authRepo.GetByEmail: %w", err)
	}

	owner, err := s.gifRepo.GetOwner(ctx, gifKey)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("gifRepo.GetOwner: %w: %w", media.ErrGifNotFound, err)
		}
		return fmt.Errorf("gifRepo.GetOwner: %w", err)
	}

	if owner != sharedBy {
		return media.ErrGifOwnerMismatch
	}

	if sharedUser.Id.String() == sharedBy {
		return ErrSelfShare
	}

	sh := Share{
		GifKey:     gifKey,
		OwnerID:    sharedBy,
		SharedWith: sharedUser.Id.String(),
		ExpiresAt:  &expiresAt,
	}

	return s.shareRepo.Create(ctx, sh)
}

func (s *service) CreateByToken(ctx context.Context, sharedBy string, gifKey string, sharedWithEmail string, expiresAt time.Time) (string, error) {
	if !validExpiry(expiresAt) {
		return "", ErrInvalidExpiry
	}
	sharedWithEmail = account.NormalizeEmail(sharedWithEmail)

	owner, err := s.gifRepo.GetOwner(ctx, gifKey)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("gifRepo.GetOwner: %w: %w", media.ErrGifNotFound, err)
		}
		return "", fmt.Errorf("gifRepo.GetOwner: %w", err)
	}

	if owner != sharedBy {
		return "", media.ErrGifOwnerMismatch
	}

	rawToken, tokenHash := tokenpkg.GenerateToken()

	sh := ShareByToken{
		GifKey:    gifKey,
		Token:     tokenHash,
		Email:     sharedWithEmail,
		ExpiresAt: &expiresAt,
	}

	if err := s.shareRepo.CreateByToken(ctx, sh); err != nil {
		return "", fmt.Errorf("shareRepo.CreateByToken: %w", err)
	}

	smsg := queue.EmailMessage{
		To:    sharedWithEmail,
		Name:  "share",
		Token: rawToken,
	}

	// The link exists and is returned to the owner, who can pass it on;
	// a failed notification does not undo it.
	if err := s.queue.PublishEmail(ctx, smsg); err != nil {
		slog.Error("share service - CreateByToken() = notification not queued", "gif_key", gifKey,
			"err", fmt.Errorf("%w: %w", apperr.ErrMessageQueueFailed, err))
	}

	return rawToken, nil
}

func (h *service) Delete(ctx context.Context, userId, gifKey, shareWithId string) error {
	owner, err := h.shareRepo.GetOwner(ctx, shareWithId, gifKey)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if owner != userId {
		return ErrNotAuthorized
	}

	return h.shareRepo.Delete(ctx, gifKey, shareWithId)
}

func (s *service) DownloadByToken(ctx context.Context, token string) (string, error) {
	resp, err := s.shareRepo.GetByToken(ctx, tokenKey(token))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("shareRepo.GetByToken: %w", err)
	}

	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	u, err := s.storage.Download(sctx, resp.GifKey, 5*time.Minute)
	if err != nil {
		return "", fmt.Errorf("storage.Download: %w", err)
	}

	// Count only downloads that were actually handed out.
	if err := s.gifRepo.IncrementDownload(ctx, resp.GifKey); err != nil {
		return "", fmt.Errorf("gifRepo.IncrementDownload: %w", err)
	}
	return u.String(), nil
}

// Get lists the user's shares. The stored GIF and thumbnail keys are
// swapped for short-lived URLs, so storage keys never reach the client.
func (s *service) Get(ctx context.Context, user string) ([]GifResponse, error) {
	shares, err := s.shareRepo.Get(ctx, user)
	if err != nil || s.storage == nil {
		return shares, err
	}
	for i := range shares {
		if u, err := s.storage.GetStreamURL(ctx, shares[i].GifKey, 10*time.Minute); err == nil {
			shares[i].Url = u.String()
		} else {
			shares[i].Url = ""
		}
		if shares[i].ThumbnailUrl == "" {
			continue
		}
		if u, err := s.storage.GetThumbnailURL(ctx, shares[i].ThumbnailUrl); err == nil {
			shares[i].ThumbnailUrl = u.String()
		} else {
			shares[i].ThumbnailUrl = ""
		}
	}
	return shares, nil
}

func (s *service) GetByToken(ctx context.Context, token string) (GifTokenResponse, error) {
	resp, err := s.shareRepo.GetByToken(ctx, tokenKey(token))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return GifTokenResponse{}, ErrNotFound
		}
		return GifTokenResponse{}, fmt.Errorf("shareRepo.GetByToken: %w", err)
	}
	return resp, nil
}

// MediaURLByToken returns a short-lived URL for the shared GIF ("gif") or
// its thumbnail ("thumbnail"). The public share page loads media through
// these, so storage keys are never handed to the public.
func (s *service) MediaURLByToken(ctx context.Context, token string, kind string) (string, error) {
	resp, err := s.GetByToken(ctx, token)
	if err != nil {
		return "", err
	}

	switch kind {
	case "gif":
		u, err := s.storage.GetStreamURL(ctx, resp.GifKey, 10*time.Minute)
		if err != nil {
			return "", fmt.Errorf("storage.GetStreamURL: %w", err)
		}
		return u.String(), nil
	case "thumbnail":
		if resp.ThumbnailUrl == "" {
			return "", ErrNotFound
		}
		u, err := s.storage.GetThumbnailURL(ctx, resp.ThumbnailUrl)
		if err != nil {
			return "", fmt.Errorf("storage.GetThumbnailURL: %w", err)
		}
		return u.String(), nil
	default:
		return "", ErrNotFound
	}
}

// MaxShareLifetime bounds how long a share stays valid.
const MaxShareLifetime = 365 * 24 * time.Hour

func validExpiry(t time.Time) bool {
	now := time.Now()
	return t.After(now) && t.Before(now.Add(MaxShareLifetime))
}

// tokenKey is what share_tokens stores for a link token: its sha256. The
// raw token only ever exists in the link the recipient gets.
func tokenKey(raw string) string { return tokenpkg.GetTokenHash(raw) }
