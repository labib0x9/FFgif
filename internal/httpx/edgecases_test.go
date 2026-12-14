package httpx_test

// Edge-case tests for the HTTP middleware. See tests/EDGE_CASE_TESTS.md.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labib0x9/ffgif/config"
	"github.com/labib0x9/ffgif/internal/security/jwt"

	"github.com/labib0x9/ffgif/internal/httpx"

	gojwt "github.com/golang-jwt/jwt/v5"
	"go.uber.org/mock/gomock"

	portcache "github.com/labib0x9/ffgif/internal/port/cache"
)

// ===========================================================================
// Rate limiter
// ===========================================================================

// The limiter is a guard rail, not a dependency of every page. With Redis
// down, every request (static files and /health included) gets a 500.
func TestEdge_RateLimiter_RedisOutageDoesNotTakeTheSiteDown(t *testing.T) {
	client, handler, reached := newLimiter(t, 20, 35)
	client.EXPECT().RunScript(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(nil, errors.New("dial tcp redis:6379: connect: connection refused")).AnyTimes()

	rec := callFrom(handler, "10.0.0.1:1234")
	if atomic.LoadInt32(reached) != 1 {
		t.Errorf("status %d: request blocked because Redis is down", rec.Code)
	}
}

// Some proxies and test servers set RemoteAddr without a port.
func TestEdge_RateLimiter_RemoteAddrWithoutPortIsNotAServerError(t *testing.T) {
	client, handler, _ := newLimiter(t, 20, 35)
	client.EXPECT().RunScript(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return([]any{int64(1), int64(0), int64(34)}, nil).AnyTimes()
	if rec := callFrom(handler, "10.0.0.1"); rec.Code == http.StatusInternalServerError {
		t.Error("RemoteAddr without a port produced a 500")
	}
}

// X-RateLimit-Reset is conventionally seconds until the bucket refills.
// The middleware sends the current Unix time in milliseconds.
func TestEdge_RateLimiter_ResetHeaderIsSecondsNotAMillisecondTimestamp(t *testing.T) {
	client, handler, _ := newLimiter(t, 20, 35)
	client.EXPECT().RunScript(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return([]any{int64(1), int64(0), int64(10)}, nil).AnyTimes()
	rec := callFrom(handler, "10.0.0.1:1")
	reset, err := strconv.ParseInt(rec.Header().Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		t.Fatalf("X-RateLimit-Reset is not an integer: %q", rec.Header().Get("X-RateLimit-Reset"))
	}
	if reset > 3600 {
		t.Errorf("X-RateLimit-Reset = %d; expected seconds until refill (a small number)", reset)
	}
}

// X-RateLimit-Limit must describe the bucket (capacity), not the refill rate.
func TestEdge_RateLimiter_LimitHeaderIsTheCapacity(t *testing.T) {
	client, handler, _ := newLimiter(t, 20, 35)
	client.EXPECT().RunScript(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return([]any{int64(1), int64(0), int64(34)}, nil).AnyTimes()
	rec := callFrom(handler, "10.0.0.1:1")
	if got := rec.Header().Get("X-RateLimit-Limit"); got != "35" {
		t.Errorf("X-RateLimit-Limit = %s, want 35 (capacity); remaining can exceed the advertised limit", got)
	}
}

// ===========================================================================
// Request ID
// ===========================================================================

func TestEdge_RequestId_HostileClientValuesAreReplaced(t *testing.T) {
	for _, bad := range []string{"a\nlevel=ERROR msg=forged", strings.Repeat("x", 4096), "<script>"} {
		var seen string
		h := httpx.RequestId(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = httpx.GetRequestID(r.Context())
		}))
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Request-Id", bad)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if seen == bad || rec.Header().Get("X-Request-Id") == bad {
			t.Errorf("client-supplied request id %.30q was trusted verbatim", bad)
		}
	}
}

// ===========================================================================
// Auth
// ===========================================================================

func allowAll(h *mwHarness) {
	h.cache.EXPECT().Get(gomock.Any(), gomock.Any()).Return("", portcache.ErrCacheMiss).AnyTimes()
}

func sign(t *testing.T, claims jwt.Payload) string {
	t.Helper()
	tok, err := gojwt.NewWithClaims(gojwt.SigningMethodHS256, claims).SignedString([]byte(mwSecret))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// RFC 7235: the auth scheme is case-insensitive.
func TestEdge_Auth_SchemeIsCaseInsensitive(t *testing.T) {
	h := newMwHarness(t)
	allowAll(h)
	tok, _ := h.jwt.Create("A", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "a@x.com", "user")
	var reached int32
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "bearer "+tok)
	rec := httptest.NewRecorder()
	h.protected(&reached).ServeHTTP(rec, r)
	if reached != 1 {
		t.Errorf("'bearer' (lowercase) rejected with %d", rec.Code)
	}
}

// A token with no exp never expires. The verifier must require it.
func TestEdge_Auth_TokenWithoutExpiryIsRejected(t *testing.T) {
	h := newMwHarness(t)
	allowAll(h)
	tok := sign(t, jwt.Payload{Fullname: "A", Role: "user", RegisteredClaims: gojwt.RegisteredClaims{Subject: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Issuer: "ffgif"}})
	var reached int32
	if rec := doAuth(h.protected(&reached), tok); reached != 0 {
		t.Errorf("token without exp accepted (status %d)", rec.Code)
	}
}

func TestEdge_Auth_TokenFromAnotherIssuerIsRejected(t *testing.T) {
	h := newMwHarness(t)
	allowAll(h)
	tok := sign(t, jwt.Payload{Role: "user", RegisteredClaims: gojwt.RegisteredClaims{
		Subject: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Issuer: "someone-else",
		ExpiresAt: gojwt.NewNumericDate(time.Now().Add(time.Hour)),
	}})
	var reached int32
	if doAuth(h.protected(&reached), tok); reached != 0 {
		t.Error("token with iss=someone-else accepted")
	}
}

func TestEdge_Auth_TokenWithoutSubjectIsRejected(t *testing.T) {
	h := newMwHarness(t)
	allowAll(h)
	tok := sign(t, jwt.Payload{Role: "user", RegisteredClaims: gojwt.RegisteredClaims{
		Issuer: "ffgif", ExpiresAt: gojwt.NewNumericDate(time.Now().Add(time.Hour)),
	}})
	var reached int32
	if doAuth(h.protected(&reached), tok); reached != 0 {
		t.Error("token without sub accepted; handlers then see an empty user id")
	}
}

func TestEdge_Auth_TokenIssuedInTheFutureIsRejected(t *testing.T) {
	h := newMwHarness(t)
	allowAll(h)
	tok := sign(t, jwt.Payload{Role: "user", RegisteredClaims: gojwt.RegisteredClaims{
		Subject: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Issuer: "ffgif",
		NotBefore: gojwt.NewNumericDate(time.Now().Add(time.Hour)),
		ExpiresAt: gojwt.NewNumericDate(time.Now().Add(2 * time.Hour)),
	}})
	var reached int32
	if doAuth(h.protected(&reached), tok); reached != 0 {
		t.Error("token with nbf in the future accepted")
	}
}

func TestEdge_Auth_ExtraWhitespaceAndEmptyBearer(t *testing.T) {
	h := newMwHarness(t)
	allowAll(h)
	for _, hdr := range []string{"Bearer ", "Bearer", "Basic dXNlcjpwYXNz", "Bearer a.b.c d.e.f"} {
		var reached int32
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", hdr)
		rec := httptest.NewRecorder()
		h.protected(&reached).ServeHTTP(rec, r)
		if reached != 0 || rec.Code != http.StatusUnauthorized {
			t.Errorf("Authorization %q: status %d, reached %d; want 401", hdr, rec.Code, reached)
		}
	}
}

// ===========================================================================
// CORS
// ===========================================================================

func TestEdge_Cors_PreflightFromUnknownOriginGetsNoAllowOrigin(t *testing.T) {
	h := httpx.Cors(httpx.Preflight(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
	r := httptest.NewRequest(http.MethodOptions, "/jobs", nil)
	r.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("Access-Control-Allow-Origin = %q for an unknown origin", got)
	}
}

// The frontend runs on its own origin: its preflight must allow the headers
// it sends, and responses must expose the headers it reads.
func TestEdge_Cors_SeparateFrontendOrigin(t *testing.T) {
	httpx.InitAllowedOrigins(&config.Config{Minio: &config.Minio{Allowed: []string{"http://localhost:3000"}}})
	t.Cleanup(func() { httpx.InitAllowedOrigins(&config.Config{Minio: &config.Minio{}}) })

	h := httpx.Cors(httpx.Preflight(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
	r := httptest.NewRequest(http.MethodOptions, "/gifs/me/k", nil)
	r.Header.Set("Origin", "http://localhost:3000")
	r.Header.Set("Access-Control-Request-Method", "PATCH")
	r.Header.Set("Access-Control-Request-Headers", "authorization,content-type,if-match,x-request-id")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:3000" {
		t.Errorf("Access-Control-Allow-Origin = %q", got)
	}
	allow := strings.ToLower(rec.Header().Get("Access-Control-Allow-Headers"))
	for _, h := range []string{"authorization", "content-type", "if-match", "x-request-id"} {
		if !strings.Contains(allow, h) {
			t.Errorf("Access-Control-Allow-Headers %q lacks %s", allow, h)
		}
	}
	expose := rec.Header().Get("Access-Control-Expose-Headers")
	for _, h := range []string{"ETag", "Location", "Retry-After"} {
		if !strings.Contains(expose, h) {
			t.Errorf("Access-Control-Expose-Headers %q lacks %s", expose, h)
		}
	}
}
