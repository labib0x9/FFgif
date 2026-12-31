package account

//go:generate mockgen -source=user_service.go -destination=mocks/mock_user_service.go -package=mocks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/labib0x9/ffgif/internal/apperr"
	"github.com/labib0x9/ffgif/internal/security/password"

	"github.com/labib0x9/ffgif/internal/infra/postgres"

	"github.com/google/uuid"
	"github.com/labib0x9/ffgif/internal/port/cache"
)

type UserService interface {
	ChangePassword(ctx context.Context, userId string, currentPass string, pass string, confirmPass string) error
	DeleteUser(ctx context.Context, userId string, pass string) error
	GetProfile(ctx context.Context, userId string) (*ProfileResponse, error)
	GetQuota(ctx context.Context, userId string) (*Quota, error)
	UpdateProfile(ctx context.Context, profile ProfileUpdateRequest, userId, lastUpdatedAt string) (*ProfileResponse, error)
}

// ObjectLister lists the storage keys a user owns (GIFs, thumbnails,
// converted uploads), so they can be removed with the account.
type ObjectLister interface {
	ListObjectKeys(ctx context.Context, userId uuid.UUID) ([]string, error)
}

// ObjectDeleter removes an object from storage.
type ObjectDeleter interface {
	Delete(ctx context.Context, key string) error
}

type userService struct {
	userRepo  UserRepository
	quotaRepo QuotaRepository
	authRepo  AuthRepository
	tnx       postgres.TxManager
	hasher    password.Hasher

	sessions cache.Cache
	objects  ObjectLister
	storage  ObjectDeleter
}

type Option func(*userService)

// WithSessions lets the service revoke a user's tokens on password change
// and account deletion.
func WithSessions(c cache.Cache) Option { return func(s *userService) { s.sessions = c } }

// WithObjectCleanup makes DeleteUser remove the user's stored files.
func WithObjectCleanup(l ObjectLister, d ObjectDeleter) Option {
	return func(s *userService) { s.objects, s.storage = l, d }
}

func NewUserService(
	userRepo UserRepository,
	quotaRepo QuotaRepository,
	authRepo AuthRepository,
	tnx postgres.TxManager,
	hasher password.Hasher,
	opts ...Option,
) UserService {
	s := &userService{
		userRepo:  userRepo,
		quotaRepo: quotaRepo,
		authRepo:  authRepo,
		tnx:       tnx,
		hasher:    hasher,
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

func (s *userService) ChangePassword(ctx context.Context, id string, currentPass string, pass string, confirmPass string) error {
	uid, err := uuid.Parse(id)
	if err != nil {
		return ErrUserNotFound
	}

	if pass != confirmPass {
		return apperr.ErrPasswordMismatched
	}

	if currentPass == pass {
		return apperr.ErrPasswordUnchanged
	}

	found, err := s.authRepo.GetById(ctx, uid)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		}
		return err
	}

	if !s.hasher.CompareHashAndPassword(found.PasswordHash, currentPass) {
		return ErrInvalidCredential
	}

	newPassHash, err := s.hasher.GenerateHash(pass)
	if err != nil {
		return fmt.Errorf("hasher.GenerateHash: %w: %w", apperr.ErrHashGenFailed, err)
	}

	err = s.userRepo.ChangePassword(ctx, id, newPassHash)
	if err != nil {
		return fmt.Errorf("userRepo.ChangePassword: %w: %w", apperr.ErrTableUpdateFailed, err)
	}

	// Every session opened with the old password ends here, including the
	// one making this request: the client logs in again.
	if s.sessions != nil {
		if err := RevokeSessions(ctx, s.sessions, uid); err != nil {
			slog.Error("user service - ChangePassword() = revoking sessions failed", "user_id", uid, "err", err)
		}
	}
	return nil
}

func (s *userService) DeleteUser(ctx context.Context, id string, pass string) error {
	uid, err := uuid.Parse(id)
	if err != nil {
		return ErrUserNotFound
	}

	found, err := s.authRepo.GetById(ctx, uid)
	if err != nil {
		return fmt.Errorf("authRepo.GetById: %w: %w", ErrUserNotFound, err)
	}

	if !s.hasher.CompareHashAndPassword(found.PasswordHash, pass) {
		return ErrInvalidCredential
	}

	// The rows cascade with the user; the files do not. List them first,
	// while the rows that name them still exist.
	var keys []string
	if s.objects != nil {
		if keys, err = s.objects.ListObjectKeys(ctx, uid); err != nil {
			return fmt.Errorf("objects.ListObjectKeys: %w", err)
		}
	}

	if err := s.authRepo.DeleteById(ctx, uid); err != nil {
		return fmt.Errorf("authRepo.DeleteById: %w: %w", apperr.ErrTableUpdateFailed, err)
	}

	if s.sessions != nil {
		if err := RevokeSessions(ctx, s.sessions, uid); err != nil {
			slog.Error("user service - DeleteUser() = revoking sessions failed", "user_id", uid, "err", err)
		}
	}

	// Best effort: the account is gone either way. A failure leaves an
	// orphan object, which is logged so it can be removed by hand.
	for _, k := range keys {
		if err := s.storage.Delete(ctx, k); err != nil {
			slog.Error("user service - DeleteUser() = object not removed", "user_id", uid, "key", k, "err", err)
		}
	}
	return nil
}

func (s *userService) GetProfile(ctx context.Context, id string) (*ProfileResponse, error) {
	profile, err := s.userRepo.GetProfile(ctx, id, false)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("userRepo.GetProfile: %w", err)
	}
	return &profile, nil
}

func (s *userService) GetQuota(ctx context.Context, id string) (*Quota, error) {
	return s.quotaRepo.GetById(ctx, id)
}

func (s *userService) UpdateProfile(ctx context.Context, profile ProfileUpdateRequest, userId, lastUpdatedAt string) (*ProfileResponse, error) {
	resp, err := s.tnx.WithRC(ctx, func(ctx context.Context) (any, error) {
		resp, err := s.userRepo.GetProfile(ctx, userId, true)
		if err != nil {
			return nil, err
		}

		curUpdatedAt := resp.UpdatedAt.Format(time.RFC3339Nano)
		if curUpdatedAt != lastUpdatedAt {
			return nil, apperr.ErrETagMismatch
		}
		return s.userRepo.UpdateProfile(ctx, profile, userId)
	})

	if err != nil {
		return nil, err
	}

	updatedProfile, ok := resp.(ProfileResponse)
	if !ok {
		return nil, fmt.Errorf("gif type assetion failed")
	}

	return &updatedProfile, nil

}
