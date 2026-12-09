package httpx

import (
	"net/http"

	"github.com/labib0x9/ffgif/internal/security/jwt"

	"github.com/labib0x9/ffgif/config"
	"github.com/labib0x9/ffgif/internal/port/cache"
)

type Middlewares struct {
	Cnf   *config.Config
	cache cache.Cache
	jwt   jwt.Jwt

	authIP    *RateLimiter
	authEmail *RateLimiter
}

func NewMiddlewares(cnf *config.Config, cache cache.Cache, jwt jwt.Jwt) *Middlewares {
	return &Middlewares{
		Cnf:   cnf,
		cache: cache,
		jwt:   jwt,
	}
}

// WithAuthLimits sets the strict limiters for credential and mail-sending
// routes: one keyed on the client IP and one on the email address in the
// body. Without them those routes get only the global limiter.
func (m *Middlewares) WithAuthLimits(perIP, perEmail *RateLimiter) *Middlewares {
	m.authIP, m.authEmail = perIP, perEmail
	return m
}

// AuthLimitIP limits credential routes per client IP.
func (m *Middlewares) AuthLimitIP(next http.Handler) http.Handler {
	if m.authIP == nil {
		return next
	}
	return m.authIP.Limit()(next)
}

// AuthLimitEmail limits credential and mail-sending routes per email address.
func (m *Middlewares) AuthLimitEmail(next http.Handler) http.Handler {
	if m.authEmail == nil {
		return next
	}
	return m.authEmail.LimitByEmail()(next)
}
