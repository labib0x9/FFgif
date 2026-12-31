package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/labib0x9/ffgif/internal/port/cache"
)

// RateLimiter is a token bucket per key, kept in Redis.
//
// It fails open: if Redis is unreachable the request is let through and the
// failure is logged. The limiter is a guard rail; an outage of it must not
// take every route (static files and /health included) down with it.
type RateLimiter struct {
	Client   cache.RateLimiter
	Rate     float64 // tokens per second
	Capacity int
	// Name separates buckets of different limiters for the same client.
	Name string
	// TrustProxy makes the limiter key on the client address from
	// X-Forwarded-For. Enable it only behind a proxy that sets that header.
	TrustProxy bool
}

type Result struct {
	allowed bool
	wait_ms int64
	token   int
}

// NewRateLimiter allows bursts of capacity requests and refills rate tokens
// per second.
func NewRateLimiter(client cache.RateLimiter, rate int, capacity int) *RateLimiter {
	return &RateLimiter{Client: client, Rate: float64(rate), Capacity: capacity, Name: "ip"}
}

// NewRateLimiterPer allows capacity requests per period, for routes that need
// a much stricter limit than the global one (login, password reset, …).
func NewRateLimiterPer(client cache.RateLimiter, name string, capacity int, per time.Duration) *RateLimiter {
	return &RateLimiter{Client: client, Rate: float64(capacity) / per.Seconds(), Capacity: capacity, Name: name}
}

func (rl *RateLimiter) WithTrustProxy(trust bool) *RateLimiter {
	rl.TrustProxy = trust
	return rl
}

// Limit limits each client IP.
func (rl *RateLimiter) Limit() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := ClientIP(r, rl.TrustProxy)
			if !rl.allow(w, r, "rate_limit:"+rl.Name+":"+ip, true) {
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// LimitByEmail limits each email address found in the JSON body, so one
// address cannot be flooded with reset or verification mails, nor have its
// password guessed from many IPs. Requests without an email are passed on;
// the handler rejects them.
func (rl *RateLimiter) LimitByEmail() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if email := peekEmail(r); email != "" {
				if !rl.allow(w, r, "rate_limit:"+rl.Name+":email:"+email, false) {
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (rl *RateLimiter) allow(w http.ResponseWriter, r *http.Request, key string, headers bool) bool {
	res, err := rl.setLimit(r.Context(), key)
	if err != nil {
		slog.Error("rate limiter unavailable, allowing request",
			"request_id", GetRequestID(r.Context()), "limiter", rl.Name, "err", err)
		return true
	}

	if headers {
		w.Header().Set("X-RateLimit-Limit", strconv.Itoa(rl.Capacity))
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(max(res.token, 0)))
		// Seconds until the bucket is full again.
		missing := float64(rl.Capacity - res.token)
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(int64(math.Ceil(missing/rl.Rate)), 10))
	}

	if !res.allowed {
		retryAfterSecs := max((res.wait_ms+999)/1000, 1)
		w.Header().Set("Retry-After", strconv.FormatInt(retryAfterSecs, 10))
		SendError(w, RATE_LIMITED, "too many request", http.StatusTooManyRequests)
		return false
	}
	return true
}

func (rl *RateLimiter) setLimit(ctx context.Context, key string) (Result, error) {
	now := time.Now().UnixMilli()

	res, err := rl.Client.RunScript(ctx, key, rl.Capacity, rl.Rate, now)
	if err != nil {
		return Result{}, err
	}

	data, ok := res.([]any)
	if !ok {
		return Result{}, errors.New("rate limiter: unexpected response type")
	}
	if len(data) < 3 {
		return Result{}, errors.New("rate limiter: response slice has fewer than 3 elements")
	}

	toInt64 := func(v any) (int64, error) {
		switch n := v.(type) {
		case int64:
			return n, nil
		case int:
			return int64(n), nil
		case float64:
			return int64(n), nil
		default:
			return 0, errors.New("rate limiter: unsupported element type")
		}
	}

	allowed, err := toInt64(data[0])
	if err != nil {
		return Result{}, err
	}
	waitMs, err := toInt64(data[1])
	if err != nil {
		return Result{}, err
	}
	token, err := toInt64(data[2])
	if err != nil {
		return Result{}, err
	}

	return Result{allowed: allowed == 1, wait_ms: waitMs, token: int(token)}, nil
}

// ClientIP returns the caller's IP. RemoteAddr may come without a port. With
// trustProxy, the right-most X-Forwarded-For entry (the one the trusted proxy
// appended) is used instead.
func ClientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); ip != nil {
				return ip.String()
			}
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// peekEmail reads the "email" field from a JSON body and puts the body back
// for the handler. The body is expected to be bounded by MaxBody first.
func peekEmail(r *http.Request) string {
	if r.Body == nil {
		return ""
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		// Replay what was read, then the same error (e.g. body too large),
		// so the handler reports it as it would without this middleware.
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), errReader{err}))
		return ""
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var v struct {
		Email string `json:"email"`
	}
	if json.Unmarshal(body, &v) != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(v.Email))
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
