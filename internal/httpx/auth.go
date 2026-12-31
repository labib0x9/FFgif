package httpx

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	jwtpkg "github.com/labib0x9/ffgif/internal/security/jwt"

	"github.com/golang-jwt/jwt/v5"
	"github.com/labib0x9/ffgif/internal/port/cache"
)

func unauthorized(w http.ResponseWriter, errCode, description, msg string) {
	hdr := `Bearer realm="ffgif", error="` + errCode + `"`
	if description != "" {
		hdr += `, error_description="` + description + `"`
	}
	w.Header().Set("WWW-Authenticate", hdr)
	SendError(w, UNAUTHENTICATED, msg, http.StatusUnauthorized)
}

// bearerToken extracts the token from "Bearer <token>". The scheme is
// case-insensitive (RFC 7235); exactly one token must follow it.
func bearerToken(h string) (string, bool) {
	scheme, tok, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	tok = strings.TrimSpace(tok)
	if tok == "" || strings.ContainsAny(tok, " \t") {
		return "", false
	}
	return tok, true
}

func (m *Middlewares) Auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqId := GetRequestID(r.Context())
		tokenStr, ok := bearerToken(r.Header.Get("Authorization"))
		if !ok {
			unauthorized(w, "invalid_request", "", "authorization header missing")
			slog.Warn("Auth Middleware: authorization header missing", "request_id", reqId, "Addr", r.RemoteAddr)
			return
		}

		data, err := m.jwt.Verify(tokenStr)
		if err != nil {
			if errors.Is(err, jwt.ErrTokenExpired) {
				unauthorized(w, "invalid_token", "token expired", "invalid token")
				slog.Warn("Auth Middleware: token expired", "request_id", reqId, "Addr", r.RemoteAddr)
				return
			}
			unauthorized(w, "invalid_token", "invalid token", "invalid token")
			slog.Warn("Auth Middleware: invalid token", "request_id", reqId, "Addr", r.RemoteAddr)
			return
		}

		// Revocation checks fail closed: if the cache cannot say whether the
		// token was revoked, the token is not trusted.
		val, err := m.cache.Get(r.Context(), jwtpkg.BlocklistKey(tokenStr))
		if err == nil && val != "" {
			unauthorized(w, "invalid_token", "token on blocklist", "token on blocklist")
			slog.Warn("Auth Middleware: token on blocklist", "request_id", reqId, "Addr", r.RemoteAddr)
			return
		} else if err != nil && !errors.Is(err, cache.ErrCacheMiss) {
			unauthorized(w, "invalid_token", "unable to verify token status", "unable to verify token status")
			slog.Error("Auth Middleware: blocklist check failed", "request_id", reqId, "Addr", r.RemoteAddr, "err", err)
			return
		}

		ver, err := m.cache.Get(r.Context(), jwtpkg.SessionVersionKey(data.Subject))
		if err != nil && !errors.Is(err, cache.ErrCacheMiss) {
			unauthorized(w, "invalid_token", "unable to verify token status", "unable to verify token status")
			slog.Error("Auth Middleware: session version check failed", "request_id", reqId, "Addr", r.RemoteAddr, "err", err)
			return
		}
		if err == nil {
			if current, perr := strconv.ParseInt(ver, 10, 64); perr == nil && data.Ver < current {
				unauthorized(w, "invalid_token", "session revoked", "session revoked")
				slog.Warn("Auth Middleware: token issued before the last password change", "request_id", reqId, "Addr", r.RemoteAddr)
				return
			}
		}

		ctx := WithAuthContext(r.Context(), data, tokenStr)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
