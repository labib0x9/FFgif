package account_test

// Edge-case tests for the auth service. See tests/EDGE_CASE_TESTS.md.
//
// These tests describe the behaviour the service SHOULD have. Several of them
// fail against the current code on purpose: each failure is a real bug, and
// the failure message names it. The mocks are permissive (AnyTimes) and the
// tests assert on what was recorded, so a failure explains what happened
// rather than reporting a bare "unexpected call".

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labib0x9/ffgif/internal/apperr"
	"github.com/labib0x9/ffgif/internal/security/jwt"
	"github.com/labib0x9/ffgif/internal/security/password"

	pgmocks "github.com/labib0x9/ffgif/internal/infra/postgres/mocks"

	"github.com/labib0x9/ffgif/internal/account"
	accountmocks "github.com/labib0x9/ffgif/internal/account/mocks"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"go.uber.org/mock/gomock"
	"golang.org/x/crypto/bcrypt"

	portcache "github.com/labib0x9/ffgif/internal/port/cache"
	cachemocks "github.com/labib0x9/ffgif/internal/port/cache/mocks"
	"github.com/labib0x9/ffgif/internal/port/queue"
	queuemocks "github.com/labib0x9/ffgif/internal/port/queue/mocks"
)

// ---------------------------------------------------------------------------
// harness: a service whose collaborators accept any call, so tests can assert
// on outcomes instead of tripping over gomock's strict ordering.
// ---------------------------------------------------------------------------

type edgeAuth struct {
	authRepo     *accountmocks.MockAuthRepository
	verifierRepo *accountmocks.MockVerifierRepository
	profileRepo  *accountmocks.MockUserRepository
	reseterRepo  *accountmocks.MockReseterRepository
	quotaRepo    *accountmocks.MockQuotaRepository
	cache        *cachemocks.MockCache
	queue        *queuemocks.MockQueue
	tnx          *pgmocks.MockTxManager
	svc          account.AuthService

	mu        sync.Mutex
	published []queue.EmailMessage
	created   []account.User
}

func newEdgeAuth(t *testing.T, pepper string, cost int) *edgeAuth {
	t.Helper()
	ctrl := gomock.NewController(t)
	e := &edgeAuth{
		authRepo:     accountmocks.NewMockAuthRepository(ctrl),
		verifierRepo: accountmocks.NewMockVerifierRepository(ctrl),
		profileRepo:  accountmocks.NewMockUserRepository(ctrl),
		reseterRepo:  accountmocks.NewMockReseterRepository(ctrl),
		quotaRepo:    accountmocks.NewMockQuotaRepository(ctrl),
		cache:        cachemocks.NewMockCache(ctrl),
		queue:        queuemocks.NewMockQueue(ctrl),
		tnx:          pgmocks.NewMockTxManager(ctrl),
	}
	run := func(ctx context.Context, fn func(context.Context) (any, error)) (any, error) { return fn(ctx) }
	e.tnx.EXPECT().With(gomock.Any(), gomock.Any()).DoAndReturn(run).AnyTimes()
	e.tnx.EXPECT().WithRC(gomock.Any(), gomock.Any()).DoAndReturn(run).AnyTimes()
	e.queue.EXPECT().PublishEmail(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, m queue.EmailMessage) error {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.published = append(e.published, m)
			return nil
		}).AnyTimes()
	e.verifierRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	isSessionKey := gomock.Cond(func(k string) bool { return strings.HasPrefix(k, "session_version:") })
	e.cache.EXPECT().Get(gomock.Any(), isSessionKey).Return("", portcache.ErrCacheMiss).AnyTimes()
	e.cache.EXPECT().Set(gomock.Any(), isSessionKey, gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	e.profileRepo.EXPECT().SetProfile(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	e.quotaRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	hasher := password.NewHasher(pepper, cost)
	e.svc = account.NewAuthService(
		e.authRepo, e.verifierRepo, e.profileRepo, e.reseterRepo, e.quotaRepo,
		e.cache, e.queue, *jwt.NewJwt([]byte(testSecret)), *hasher, e.tnx,
	)
	return e
}

func (e *edgeAuth) acceptCreates() {
	e.authRepo.EXPECT().Create(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, u account.User) (account.User, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.created = append(e.created, u)
			u.Id = uuid.New()
			return u, nil
		}).AnyTimes()
}

// ===========================================================================
// Password reset: token lookup
// ===========================================================================

// ForgotPassword stores sha256(token) and emails the raw token. Both reset
// endpoints must therefore hash what the user sends before the lookup.
// Today they pass the raw token, so every reset link is rejected.
func TestEdge_ResetPasswordGet_LooksUpByHashOfTheEmailedToken(t *testing.T) {
	e := newEdgeAuth(t, "pepper", bcrypt.MinCost)
	raw := uuid.NewString()

	var lookedUp string
	e.reseterRepo.EXPECT().GetByToken(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, tok string) (account.Reseter, error) {
			lookedUp = tok
			if tok == hashOf(raw) {
				return account.Reseter{Id: 1, UserId: uuid.New(), Token: tok}, nil
			}
			return account.Reseter{}, sql.ErrNoRows
		}).AnyTimes()

	if _, err := e.svc.ResetPasswordGet(context.Background(), raw); err != nil {
		t.Errorf("a valid reset link was rejected: %v", err)
	}
	if lookedUp != hashOf(raw) {
		t.Errorf("reset token looked up as %q, want its sha256 %q: the raw token is compared against token_hash", lookedUp, hashOf(raw))
	}
}

func TestEdge_ResetPasswordPost_LooksUpByHashOfTheEmailedToken(t *testing.T) {
	e := newEdgeAuth(t, "pepper", bcrypt.MinCost)
	raw := uuid.NewString()
	userID := uuid.New()

	e.reseterRepo.EXPECT().GetByToken(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, tok string) (account.Reseter, error) {
			if tok == hashOf(raw) {
				return account.Reseter{Id: 7, UserId: userID, Token: tok}, nil
			}
			return account.Reseter{}, sql.ErrNoRows
		}).AnyTimes()
	e.authRepo.EXPECT().GetById(gomock.Any(), userID).
		Return(account.User{Id: userID, Email: "u@example.com"}, nil).AnyTimes()
	updated := false
	e.authRepo.EXPECT().UpdatePassword(gomock.Any(), userID, gomock.Any()).
		DoAndReturn(func(context.Context, uuid.UUID, string) error { updated = true; return nil }).AnyTimes()
	e.reseterRepo.EXPECT().DeleteById(gomock.Any(), int64(7)).Return(nil).AnyTimes()

	err := e.svc.ResetPasswordPost(context.Background(), raw, "N3w-pass!", "N3w-pass!")
	if err != nil {
		t.Errorf("reset with the emailed token failed: %v", err)
	}
	if !updated {
		t.Error("password was never updated")
	}
}

// A confirmation mismatch is a client error. It must be a sentinel the
// handler can map to 4xx, and it must not consume or even read the token.
func TestEdge_ResetPasswordPost_MismatchIsASentinelAndTouchesNothing(t *testing.T) {
	e := newEdgeAuth(t, "pepper", bcrypt.MinCost)
	lookups := 0
	e.reseterRepo.EXPECT().GetByToken(gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, string) (account.Reseter, error) {
			lookups++
			return account.Reseter{Id: 1, UserId: uuid.New()}, nil
		}).AnyTimes()

	err := e.svc.ResetPasswordPost(context.Background(), uuid.NewString(), "aaaaa!1", "bbbbb!1")
	if !errors.Is(err, apperr.ErrPasswordMismatched) {
		t.Errorf("err = %v, want apperr.ErrPasswordMismatched (a plain fmt.Errorf becomes a 500)", err)
	}
	if lookups != 0 {
		t.Errorf("token was looked up %d time(s) before validating the input", lookups)
	}
}

// ===========================================================================
// Login
// ===========================================================================

// Reporting "not verified" before checking the password lets anyone learn
// that an address is registered (and unverified) by sending a junk password.
func TestEdge_Login_UnverifiedAccountWithWrongPasswordIsJustInvalidCredentials(t *testing.T) {
	e := newEdgeAuth(t, "pepper", bcrypt.MinCost)
	hash, _ := password.NewHasher("pepper", bcrypt.MinCost).GenerateHash("Correct!1")
	e.authRepo.EXPECT().GetByEmail(gomock.Any(), "new@example.com").
		Return(account.User{Id: uuid.New(), Email: "new@example.com", PasswordHash: hash, IsVerified: false, Role: "user", Fullname: "New"}, nil).AnyTimes()

	_, err := e.svc.Login(context.Background(), "new@example.com", "Wrong!!1")
	if !errors.Is(err, account.ErrInvalidCredential) {
		t.Errorf("err = %v, want ErrInvalidCredential: the verification state leaks to callers who don't know the password", err)
	}
}

// A database outage is not "wrong password". Masking it hides incidents and
// makes users think their password changed.
func TestEdge_Login_BackendOutageIsNotReportedAsInvalidCredentials(t *testing.T) {
	e := newEdgeAuth(t, "pepper", bcrypt.MinCost)
	outage := errors.New("pq: connection refused")
	e.authRepo.EXPECT().GetByEmail(gomock.Any(), gomock.Any()).Return(account.User{}, outage).AnyTimes()

	_, err := e.svc.Login(context.Background(), "a@example.com", "Whatever!1")
	if errors.Is(err, account.ErrInvalidCredential) {
		t.Errorf("a database outage was reported as invalid credentials (err = %v)", err)
	}
	if !errors.Is(err, outage) {
		t.Errorf("err = %v, want it to wrap the backend error", err)
	}
}

// Unknown-email logins return without running bcrypt, so response time
// tells an attacker whether the address exists.
func TestEdge_Login_UnknownEmailCostsAsMuchAsAWrongPassword(t *testing.T) {
	const cost = 10
	e := newEdgeAuth(t, "pepper", cost)
	hash, _ := password.NewHasher("pepper", cost).GenerateHash("Correct!1")
	e.authRepo.EXPECT().GetByEmail(gomock.Any(), "known@example.com").
		Return(account.User{Id: uuid.New(), PasswordHash: hash, IsVerified: true, Role: "user", Fullname: "K"}, nil).AnyTimes()
	e.authRepo.EXPECT().GetByEmail(gomock.Any(), "ghost@example.com").
		Return(account.User{}, sql.ErrNoRows).AnyTimes()

	measure := func(email string) time.Duration {
		best := time.Hour
		for range 3 {
			start := time.Now()
			_, _ = e.svc.Login(context.Background(), email, "Wrong!!1")
			if d := time.Since(start); d < best {
				best = d
			}
		}
		return best
	}
	known, ghost := measure("known@example.com"), measure("ghost@example.com")
	if ghost < known/2 {
		t.Errorf("unknown email answered in %v vs %v for a wrong password: timing reveals which accounts exist", ghost, known)
	}
}

// ===========================================================================
// Signup
// ===========================================================================

// bcrypt rejects inputs over 72 bytes, and the pepper is appended to the
// password. With a 14-byte pepper, any password over 58 bytes fails, even
// though the handler allows 70 characters.
func TestEdge_Signup_LongestAllowedPasswordIsAccepted(t *testing.T) {
	e := newEdgeAuth(t, "labib0x0hunter", bcrypt.MinCost) // pepper length from .env.example
	e.authRepo.EXPECT().GetByEmail(gomock.Any(), gomock.Any()).Return(account.User{}, sql.ErrNoRows).AnyTimes()
	e.acceptCreates()

	pw := strings.Repeat("a", 69) + "!" // 70 chars: the handler's max
	if _, err := e.svc.Signup(context.Background(), "long@example.com", "longpw", "Long Password", pw); err != nil {
		t.Errorf("signup with a 70-char password (allowed by validation) failed: %v", err)
	}
}

func TestEdge_Signup_MultiByteMaxLengthPasswordIsAccepted(t *testing.T) {
	e := newEdgeAuth(t, "pepper", bcrypt.MinCost)
	e.authRepo.EXPECT().GetByEmail(gomock.Any(), gomock.Any()).Return(account.User{}, sql.ErrNoRows).AnyTimes()
	e.acceptCreates()

	pw := strings.Repeat("é", 40) + "!" // 41 runes, 81 bytes
	if _, err := e.svc.Signup(context.Background(), "utf8@example.com", "utf8user", "Utf Eight", pw); err != nil {
		t.Errorf("signup with a 41-character non-ASCII password failed: %v", err)
	}
}

// If the email lookup fails for any reason other than "no rows", signup must
// stop. Today any error is treated as "email is free" and a user is created.
func TestEdge_Signup_LookupOutageDoesNotCreateAUser(t *testing.T) {
	e := newEdgeAuth(t, "pepper", bcrypt.MinCost)
	e.authRepo.EXPECT().GetByEmail(gomock.Any(), gomock.Any()).Return(account.User{}, errors.New("pq: timeout")).AnyTimes()
	e.acceptCreates()

	_, err := e.svc.Signup(context.Background(), "x@example.com", "xuser", "X User", "Passw0rd!")
	if err == nil {
		t.Error("signup succeeded while the email lookup was failing")
	}
	if len(e.created) != 0 {
		t.Errorf("a user row was created (%d) although the uniqueness check could not run", len(e.created))
	}
}

// Two concurrent signups both see "no such email". The loser hits the UNIQUE
// constraint; that must surface as ErrUserExists (409), not as a 500.
func TestEdge_Signup_UniqueViolationIsUserExists(t *testing.T) {
	e := newEdgeAuth(t, "pepper", bcrypt.MinCost)
	e.authRepo.EXPECT().GetByEmail(gomock.Any(), gomock.Any()).Return(account.User{}, sql.ErrNoRows).AnyTimes()
	e.authRepo.EXPECT().Create(gomock.Any(), gomock.Any()).
		Return(account.User{}, &pq.Error{Code: "23505", Constraint: "users_email_key"}).AnyTimes()

	_, err := e.svc.Signup(context.Background(), "dup@example.com", "dupuser", "Dup User", "Passw0rd!")
	if !errors.Is(err, account.ErrUserExists) {
		t.Errorf("err = %v, want ErrUserExists for a unique-constraint race", err)
	}
}

// Emails are case-insensitive. Storing them verbatim lets "Bob@x.com" and
// "bob@x.com" register as two accounts.
func TestEdge_Signup_EmailIsNormalisedBeforeLookupAndInsert(t *testing.T) {
	e := newEdgeAuth(t, "pepper", bcrypt.MinCost)
	var lookedUp []string
	e.authRepo.EXPECT().GetByEmail(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, email string) (account.User, error) {
			lookedUp = append(lookedUp, email)
			return account.User{}, sql.ErrNoRows
		}).AnyTimes()
	e.acceptCreates()

	_, _ = e.svc.Signup(context.Background(), "  Bob@Example.COM ", "bobuser", "Bob Bobson", "Passw0rd!")
	if len(e.created) == 1 && e.created[0].Email != "bob@example.com" {
		t.Errorf("stored email = %q, want %q", e.created[0].Email, "bob@example.com")
	}
	for _, l := range lookedUp {
		if l != "bob@example.com" {
			t.Errorf("uniqueness lookup used %q, want the normalised address", l)
		}
	}
}

// ===========================================================================
// Logout
// ===========================================================================

// A token without an exp claim (the verifier does not require one) makes
// Logout dereference a nil *NumericDate and panic the request goroutine.
func TestEdge_Logout_TokenWithoutExpiryDoesNotPanic(t *testing.T) {
	e := newEdgeAuth(t, "pepper", bcrypt.MinCost)
	e.cache.EXPECT().Set(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	defer func() {
		if r := recover(); r != nil {
			t.Errorf("Logout panicked on a token without exp: %v", r)
		}
	}()
	_ = e.svc.Logout(context.Background(), "tok", jwt.Payload{Role: "user"})
}

// ===========================================================================
// ForgotPassword / ResendVerify
// ===========================================================================

// Requesting a reset twice must leave only the newest link valid: the repo
// upserts on user_id, so the old hash is overwritten. Asserting it here
// protects that behaviour from regressing to "insert another row".
func TestEdge_ForgotPassword_SecondRequestReplacesTheFirstToken(t *testing.T) {
	e := newEdgeAuth(t, "pepper", bcrypt.MinCost)
	uid := uuid.New()
	e.authRepo.EXPECT().GetByEmail(gomock.Any(), "r@example.com").
		Return(account.User{Id: uid, Email: "r@example.com", IsVerified: true}, nil).AnyTimes()
	e.reseterRepo.EXPECT().GetById(gomock.Any(), uid).Return(account.Reseter{}, sql.ErrNoRows).AnyTimes()
	var stored []string
	e.reseterRepo.EXPECT().Create(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, r account.Reseter) error {
			stored = append(stored, r.Token)
			return nil
		}).AnyTimes()

	_ = e.svc.ForgotPassword(context.Background(), "r@example.com")
	_ = e.svc.ForgotPassword(context.Background(), "r@example.com")

	if len(stored) != 2 || stored[0] == stored[1] {
		t.Fatalf("expected two distinct token hashes, got %v", stored)
	}
	if len(e.published) != 2 || hashOf(e.published[1].Token) != stored[1] {
		t.Error("the second email does not carry the token whose hash was stored last")
	}
}

func TestEdge_ResendVerify_AlreadyVerifiedIsASentinel(t *testing.T) {
	e := newEdgeAuth(t, "pepper", bcrypt.MinCost)
	e.authRepo.EXPECT().GetByEmail(gomock.Any(), gomock.Any()).
		Return(account.User{Id: uuid.New(), IsVerified: true}, nil).AnyTimes()

	err := e.svc.ResendVerify(context.Background(), "v@example.com")
	if !errors.Is(err, account.ErrUserAlreadyVerified) {
		t.Errorf("err = %v, want ErrUserAlreadyVerified", err)
	}
	if len(e.published) != 0 {
		t.Error("an email was sent to an already-verified account")
	}
}
