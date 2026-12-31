package account

//go:generate mockgen -source=model.go -destination=mocks/mock_repositories.go -package=mocks

import (
	"context"
	"errors"
	"time"

	"github.com/labib0x9/ffgif/internal/httpx"

	"github.com/google/uuid"
)

var (
	ErrUserNotFound      = errors.New("user not found")
	ErrInvalidCredential = errors.New("invalid credential")
	ErrUserNotVerified   = errors.New("user not verified")
	ErrUserExists        = errors.New("user already exists")
	ErrUserCreateFailed  = errors.New("user create failed")
)

// admin = Admin (ROOT), user = Non-admin, anon = Guest user
type User struct {
	Id           uuid.UUID  `json:"id" db:"id"`
	Username     string     `json:"username"      db:"username"`
	Fullname     string     `json:"fullname"      db:"fullname"`
	Email        string     `json:"email"         db:"email"`
	PasswordHash string     `json:"-"             db:"password_hash"`
	IsVerified   bool       `json:"is_verified"   db:"is_verified"`
	Role         string     `json:"role"          db:"role"`
	CreatedAt    time.Time  `json:"created_at"    db:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"    db:"updated_at"`
	DeletedAt    *time.Time `json:"deleted_at"    db:"deleted_at"`
}

type AuthRepository interface {
	GetByEmail(ctx context.Context, email string) (User, error)
	GetById(ctx context.Context, id uuid.UUID) (User, error)
	Create(ctx context.Context, user User) (User, error)
	DeleteById(ctx context.Context, id uuid.UUID) error
	DeleteByEmail(ctx context.Context, email string) error
	UpdatePassword(ctx context.Context, id uuid.UUID, passHash string) error
	SetVerified(ctx context.Context, userId uuid.UUID) error
}

var (
	ErrVerifierTokenCreateFailed = errors.New("verifier token create failed")
	ErrSetProfileFailed          = errors.New("set profile failed")
	ErrQuotaCreateFailed         = errors.New("quota create failed")
	ErrTokenFetchFailed          = errors.New("token fetch failed")
	ErrCreateResetTokenFailed    = errors.New("reset token create failed")
	ErrUserAlreadyVerified       = errors.New("user already verified")
	ErrReseterTokenFatchFailed   = errors.New("reset token fetch failed")
	ErrUserFetchError            = errors.New("user fetch failed")
	ErrInvalidToken              = errors.New("invalid token")
	ErrSetUserVerifiedFailed     = errors.New("set user verified failed")
)

type Verifier struct {
	Id        int64     `json:"id" db:"id"`
	UserId    uuid.UUID `json:"user_id" db:"user_id"`
	Token     string    `json:"token_hash" db:"token_hash"`
	CreatedAt time.Time `json:"created_at"    db:"created_at"`
	ExpireAt  time.Time `json:"expire_at"    db:"expire_at"`
}

type VerifierRepository interface {
	Create(ctx context.Context, verifier Verifier) error
	GetByHash(ctx context.Context, tokenHash string) (Verifier, error)
	Delete(ctx context.Context, id int64) error
	GetById(ctx context.Context, userId uuid.UUID) (Verifier, error)
}

type Reseter struct {
	Id        int64     `json:"id" db:"id"`
	UserId    uuid.UUID `json:"user_id" db:"user_id"`
	Token     string    `json:"token_hash" db:"token_hash"`
	Used      bool      `json:"used" db:"used"`
	CreatedAt time.Time `json:"created_at"    db:"created_at"`
	ExpireAt  time.Time `json:"expire_at"    db:"expire_at"`
}

type ReseterRepository interface {
	GetById(ctx context.Context, id uuid.UUID) (Reseter, error)
	Create(ctx context.Context, reseter Reseter) error
	GetByToken(ctx context.Context, token string) (Reseter, error)
	DeleteById(ctx context.Context, id int64) error
}

const (
	AUTH_INVALID_CREDENTIALS  = httpx.UNAUTHENTICATED
	AUTH_USER_NOT_VERIFIED    = "AUTH_USER_NOT_VERIFIED"
	AUTH_USER_EXISTS          = "AUTH_USER_EXISTS"
	AUTH_USER_NOT_FOUND       = "AUTH_USER_NOT_FOUND"
	AUTH_RESET_TOKEN_INVALID  = "AUTH_RESET_TOKEN_INVALID"
	AUTH_VERIFY_TOKEN_INVALID = "AUTH_VERIFY_TOKEN_INVALID"
)

type Profile struct {
	Id         int64     `json:"id" db:"id"`
	UserId     uuid.UUID `json:"user_id" db:"user_id"`
	ProfilePic string    `json:"profile_pic"   db:"profile_pic"`
	CreatedAt  time.Time `json:"created_at"    db:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"    db:"updated_at"`
}

type ProfileResponse struct {
	ProfilePic string    `json:"avatar_url"   db:"profile_pic"`
	Username   string    `json:"username"      db:"username"`
	Fullname   string    `json:"fullname"      db:"fullname"`
	Email      string    `json:"email"         db:"email"`
	IsVerified bool      `json:"verified"   db:"is_verified"`
	UpdatedAt  time.Time `json:"updated_at"    db:"updated_at"`
}

type ProfileUpdateRequest struct {
	ProfilePic *string `json:"avatar_url"   db:"profile_pic"`
	Username   *string `json:"username"      db:"username"`
	Fullname   *string `json:"fullname"      db:"fullname"`
	Email      *string `json:"email"         db:"email"`
}

type UserRepository interface {
	GetProfile(ctx context.Context, userId string, forUpdate bool) (ProfileResponse, error)
	SetProfile(ctx context.Context, profile Profile) error
	UpdateProfile(ctx context.Context, req ProfileUpdateRequest, userId string) (ProfileResponse, error)
	ChangePassword(ctx context.Context, userId string, hash string) error
}

var (
	ErrQuotaExceeded = errors.New("quota exceeded")
)

type Quota struct {
	ID         int       `json:"id" db:"id"`
	UserID     uuid.UUID `json:"user_id" db:"user_id"`
	UsedBytes  int       `json:"used_bytes" db:"used_bytes"`
	TotalBytes int       `json:"total_bytes" db:"total_bytes"`
	GifCount   int       `json:"gif_count" db:"gif_count"`
	GitLimit   int       `json:"gif_limit" db:"gif_limit"`
}

type QuotaRepository interface {
	Create(ctx context.Context, quota Quota) error
	GetById(ctx context.Context, userId string) (*Quota, error)
	IncrementUsage(ctx context.Context, userId string, addBytes int, addGifCount int) (bool, error)
}
