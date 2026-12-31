package account

//go:generate mockgen -source=auth_service.go -destination=mocks/mock_auth_service.go -package=mocks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/labib0x9/ffgif/internal/apperr"
	"github.com/labib0x9/ffgif/internal/security/jwt"
	"github.com/labib0x9/ffgif/internal/security/password"
	tokenpkg "github.com/labib0x9/ffgif/internal/security/token"

	"github.com/labib0x9/ffgif/internal/infra/postgres"

	"github.com/google/uuid"
	"github.com/labib0x9/ffgif/internal/port/cache"
	"github.com/labib0x9/ffgif/internal/port/queue"
)

type AuthService interface {
	Signup(ctx context.Context, email string, username string, fullname string, password string) (*SignupResult, error)
	Login(ctx context.Context, email string, password string) (*Result, error)
	Logout(ctx context.Context, jwt string, claims jwt.Payload) error
	ForgotPassword(ctx context.Context, email string) error
	ResendVerify(ctx context.Context, email string) error
	ResetPasswordGet(ctx context.Context, token string) (string, error)
	ResetPasswordPost(ctx context.Context, token string, pass string, confirmPass string) error
	Verify(ctx context.Context, token string) error
}

type authService struct {
	authRepo     AuthRepository
	verifierRepo VerifierRepository
	profileRepo  UserRepository
	reseterRepo  ReseterRepository
	quotaRepo    QuotaRepository
	cache        cache.Cache
	queue        queue.Queue
	jwt          jwt.Jwt
	hasher       password.Hasher
	tnx          postgres.TxManager
}

func NewAuthService(
	authRepo AuthRepository,
	verifierRepo VerifierRepository,
	profileRepo UserRepository,
	reseterRepo ReseterRepository,
	quotaRepo QuotaRepository,
	cache cache.Cache,
	queue queue.Queue,
	jwt jwt.Jwt,
	hasher password.Hasher,
	tnx postgres.TxManager,
) AuthService {
	return &authService{
		authRepo:     authRepo,
		verifierRepo: verifierRepo,
		profileRepo:  profileRepo,
		reseterRepo:  reseterRepo,
		quotaRepo:    quotaRepo,
		cache:        cache,
		queue:        queue,
		jwt:          jwt,
		hasher:       hasher,
		tnx:          tnx,
	}
}

func (s *authService) ForgotPassword(ctx context.Context, email string) error {
	user, err := s.authRepo.GetByEmail(ctx, NormalizeEmail(email))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		}
		return err
	}

	if !user.IsVerified {
		return ErrUserNotVerified
	}

	// One token per user: Create upserts on user_id, so a new request
	// replaces (and invalidates) the previous link.
	resetToken, resetTokenHash := tokenpkg.GenerateToken()
	reseter := Reseter{
		Token:  resetTokenHash,
		UserId: user.Id,
	}
	if err := s.reseterRepo.Create(ctx, reseter); err != nil {
		return fmt.Errorf("reseterRepo.Create: %w: %w", ErrCreateResetTokenFailed, err)
	}

	mqMsg := queue.EmailMessage{
		To:    user.Email,
		Name:  "forgot-password",
		Token: resetToken,
	}

	if err := s.queue.PublishEmail(ctx, mqMsg); err != nil {
		return fmt.Errorf("queue.PublishEmail: %w: %w", apperr.ErrMessageQueueFailed, err)
	}
	return nil
}

type Result struct {
	Token string
	Id    uuid.UUID
}

func (s *authService) Login(ctx context.Context, email string, password string) (*Result, error) {
	found, err := s.authRepo.GetByEmail(ctx, NormalizeEmail(email))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Spend the same time as a wrong password so response time does
			// not reveal which addresses are registered.
			s.hasher.DummyCompare(password)
			return nil, ErrInvalidCredential
		}
		return nil, fmt.Errorf("authRepo.GetByEmail: %w", err)
	}

	// The password is checked first: only someone who knows it may learn
	// that the account is not verified yet.
	if !s.hasher.CompareHashAndPassword(found.PasswordHash, password) {
		return nil, ErrInvalidCredential
	}

	if !found.IsVerified {
		return nil, ErrUserNotVerified
	}

	if s.hasher.NeedsRehash(found.PasswordHash) {
		if newHash, err := s.hasher.GenerateHash(password); err == nil {
			if err := s.authRepo.UpdatePassword(ctx, found.Id, newHash); err != nil {
				slog.Warn("auth service - Login() = rehash failed", "user_id", found.Id, "err", err)
			}
		}
	}

	ver, err := s.sessionVersion(ctx, found.Id)
	if err != nil {
		return nil, err
	}

	token, err := s.jwt.CreateWithVersion(found.Fullname, found.Id.String(), found.Email, found.Role, ver)
	if err != nil {
		return nil, err
	}

	return &Result{Token: token, Id: found.Id}, nil
}

// sessionVersion is the version new tokens must carry to outlive the last
// password change. No entry means no change in the last token lifetime.
func (s *authService) sessionVersion(ctx context.Context, userID uuid.UUID) (int64, error) {
	val, err := s.cache.Get(ctx, jwt.SessionVersionKey(userID.String()))
	if err != nil {
		if errors.Is(err, cache.ErrCacheMiss) {
			return 0, nil
		}
		return 0, fmt.Errorf("cache.Get session version: %w", err)
	}
	v, _ := strconv.ParseInt(val, 10, 64)
	return v, nil
}

func (s *authService) Logout(ctx context.Context, token string, claims jwt.Payload) error {
	// The verifier requires exp, but never trust that here: a token without
	// one is blocked for the longest lifetime a token can have.
	expire := jwt.Lifetime
	if claims.ExpiresAt != nil {
		expire = time.Until(claims.ExpiresAt.Time)
	}
	if expire <= 0 {
		return nil
	}
	return s.cache.Set(ctx, jwt.BlocklistKey(token), "1", expire)
}

func (s *authService) ResendVerify(ctx context.Context, email string) error {
	user, err := s.authRepo.GetByEmail(ctx, NormalizeEmail(email))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		}
		return err
	}

	if user.IsVerified {
		return ErrUserAlreadyVerified
	}

	oldVerifier, err := s.verifierRepo.GetById(ctx, user.Id)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("verifierRepo.GetById: %w: %w", ErrTokenFetchFailed, err)
		}
	} else {
		if err := s.verifierRepo.Delete(ctx, oldVerifier.Id); err != nil {
			return err
		}
	}

	verifyToken, verifyTokenHash := tokenpkg.GenerateToken()

	newVerifier := Verifier{
		UserId: user.Id,
		Token:  verifyTokenHash,
	}

	if err = s.verifierRepo.Create(ctx, newVerifier); err != nil {
		return fmt.Errorf("verifierRepo.Create: %w: %w", ErrVerifierTokenCreateFailed, err)
	}

	mqMsg := queue.EmailMessage{
		To:    user.Email,
		Name:  "resend-verify",
		Token: verifyToken,
	}

	if err := s.queue.PublishEmail(ctx, mqMsg); err != nil {
		return fmt.Errorf("queue.PublishEmail: %w: %w", apperr.ErrMessageQueueFailed, err)
	}

	return nil
}

// lookupReset finds the reset row for the token the user got by mail. Only
// its sha256 is stored, so the lookup must use the hash.
func (s *authService) lookupReset(ctx context.Context, token string) (Reseter, error) {
	r, err := s.reseterRepo.GetByToken(ctx, tokenpkg.GetTokenHash(token))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Reseter{}, fmt.Errorf("%w: %w", ErrReseterTokenFatchFailed, ErrInvalidToken)
		}
		return Reseter{}, fmt.Errorf("reseterRepo.GetByToken: %w", err)
	}
	return r, nil
}

func (s *authService) ResetPasswordGet(ctx context.Context, token string) (string, error) {
	if _, err := s.lookupReset(ctx, token); err != nil {
		return "", err
	}
	return token, nil
}

func (s *authService) ResetPasswordPost(ctx context.Context, token string, pass string, confirmPass string) error {
	if pass != confirmPass {
		return apperr.ErrPasswordMismatched
	}

	oldToken, err := s.lookupReset(ctx, token)
	if err != nil {
		return err
	}

	user, err := s.authRepo.GetById(ctx, oldToken.UserId)
	if err != nil {
		return err
	}

	passHash, err := s.hasher.GenerateHash(pass)
	if err != nil {
		return fmt.Errorf("hasher.GenerateHash: %w: %w", apperr.ErrHashGenFailed, err)
	}

	_, err = s.tnx.With(ctx, func(ctx context.Context) (any, error) {
		if err := s.authRepo.UpdatePassword(ctx, user.Id, passHash); err != nil {
			return nil, err
		}
		return nil, s.reseterRepo.DeleteById(ctx, oldToken.Id)
	})
	if err != nil {
		return err
	}

	// Whoever had the old password may hold a session; end them all.
	if err := RevokeSessions(ctx, s.cache, user.Id); err != nil {
		slog.Error("auth service - ResetPasswordPost() = revoking sessions failed", "user_id", user.Id, "err", err)
	}

	mqMsg := queue.EmailMessage{
		To:   user.Email,
		Name: "reset-password",
	}

	if err := s.queue.PublishEmail(ctx, mqMsg); err != nil {
		return fmt.Errorf("queue.PublishEmail: %w: %w", apperr.ErrMessageQueueFailed, err)
	}
	return nil
}

// RevokeSessions invalidates every token issued to the user so far. Tokens
// carry the session version they were issued with; the auth middleware
// rejects any below the stored one. The entry outlives the longest token, so
// once it expires every revoked token has expired too.
func RevokeSessions(ctx context.Context, c cache.Cache, userID uuid.UUID) error {
	return c.Set(ctx, jwt.SessionVersionKey(userID.String()),
		strconv.FormatInt(time.Now().UnixNano(), 10), jwt.Lifetime+time.Hour)
}

type SignupResult struct {
	Id uuid.UUID
}

type signupTxResult struct {
	UserID uuid.UUID
	Msg    queue.EmailMessage
}

func (s *authService) Signup(ctx context.Context, email string, username string, fullname string, password string) (*SignupResult, error) {
	email = NormalizeEmail(email)

	// bcrypt is slow on purpose; do it before taking a DB connection.
	passHash, err := s.hasher.GenerateHash(password)
	if err != nil {
		return nil, fmt.Errorf("hasher.GenerateHash: %w: %w", apperr.ErrHashGenFailed, err)
	}

	res, err := s.tnx.With(ctx, func(ctx context.Context) (any, error) {
		_, err := s.authRepo.GetByEmail(ctx, email)
		switch {
		case err == nil:
			return nil, ErrUserExists
		case !errors.Is(err, sql.ErrNoRows):
			return nil, fmt.Errorf("authRepo.GetByEmail: %w", err)
		}

		newUser := User{
			Username:     username,
			Fullname:     fullname,
			Email:        email,
			PasswordHash: passHash,
			Role:         "user",
			IsVerified:   false,
		}

		createdUser, err := s.authRepo.Create(ctx, newUser)
		if err != nil {
			// A concurrent signup won the race to the UNIQUE constraint.
			if postgres.IsUniqueViolation(err) {
				return nil, ErrUserExists
			}
			return nil, fmt.Errorf("authRepo.Create: %w: %w", ErrUserCreateFailed, err)
		}

		verifyToken, verifyTokenHash := tokenpkg.GenerateToken()

		newVerifier := Verifier{
			UserId: createdUser.Id,
			Token:  verifyTokenHash,
		}

		if err = s.verifierRepo.Create(ctx, newVerifier); err != nil {
			return nil, fmt.Errorf("verifierRepo.Create: %w: %w", ErrVerifierTokenCreateFailed, err)
		}

		profile := Profile{
			UserId:     createdUser.Id,
			ProfilePic: "",
		}

		if err = s.profileRepo.SetProfile(ctx, profile); err != nil {
			return nil, fmt.Errorf("profileRepo.SetProfile: %w: %w", ErrSetProfileFailed, err)
		}

		quota := Quota{
			UserID: createdUser.Id,
		}

		if err := s.quotaRepo.Create(ctx, quota); err != nil {
			return nil, fmt.Errorf("quotaRepo.Create: %w: %w", ErrQuotaCreateFailed, err)
		}

		return signupTxResult{
			UserID: createdUser.Id,
			Msg: queue.EmailMessage{
				To:    newUser.Email,
				Name:  "signup",
				Token: verifyToken,
			},
		}, nil
	})

	if err != nil {
		return nil, err
	}

	txRes, ok := res.(signupTxResult)
	if !ok {
		return nil, fmt.Errorf("msg type assertion failed")
	}

	// The account exists even if the mail cannot be queued; the handler
	// still answers 201 and the user can ask for the mail again.
	if err := s.queue.PublishEmail(ctx, txRes.Msg); err != nil {
		return &SignupResult{Id: txRes.UserID}, fmt.Errorf("queue.PublishEmail: %w: %w", apperr.ErrMessageQueueFailed, err)
	}
	return &SignupResult{Id: txRes.UserID}, nil
}

func (s *authService) Verify(ctx context.Context, token string) error {
	hash := tokenpkg.GetTokenHash(token)
	verifier, err := s.verifierRepo.GetByHash(ctx, hash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidToken
		}
		return fmt.Errorf("verifierRepo.GetByHash: %w: %w", ErrTokenFetchFailed, err)
	}

	_, err = s.tnx.With(ctx, func(ctx context.Context) (any, error) {
		if err := s.authRepo.SetVerified(ctx, verifier.UserId); err != nil {
			return nil, fmt.Errorf("authRepo.SetVerified: %w: %w", ErrSetUserVerifiedFailed, err)
		}

		return nil, s.verifierRepo.Delete(ctx, verifier.Id)
	})
	return err
}
