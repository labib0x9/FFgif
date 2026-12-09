package httpx

import (
	"context"

	"github.com/labib0x9/ffgif/internal/security/jwt"
)

type contextKey struct{}
type authHeaderKey struct{}

var claimKey = contextKey{}
var jwtKey = authHeaderKey{}

func WithAuthContext(ctx context.Context, claims jwt.Payload, token string) context.Context {
	ctx = context.WithValue(ctx, claimKey, claims)
	return context.WithValue(ctx, jwtKey, token)
}

func GetClaims(ctx context.Context) (jwt.Payload, bool) {
	claims, ok := ctx.Value(claimKey).(jwt.Payload)
	return claims, ok
}

func GetAuthorizationHeader(ctx context.Context) (string, bool) {
	token, ok := ctx.Value(jwtKey).(string)
	return token, ok
}

func GetUserId(ctx context.Context) string {
	claims, ok := GetClaims(ctx)
	if !ok {
		return ""
	}
	return claims.RegisteredClaims.Subject
}
