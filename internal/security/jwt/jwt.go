package jwt

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

var (
	EmptyValueErr = errors.New("field empty")
)

const (
	Issuer   = "ffgif"
	Lifetime = 24 * time.Hour
)

type Payload struct {
	Fullname string `json:"full_name"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	// Ver is the user's session version when the token was issued. Changing
	// or resetting the password bumps the version, which revokes every token
	// issued before it.
	Ver int64 `json:"ver,omitempty"`
	jwt.RegisteredClaims
}

type Jwt struct {
	JwtSecretKey []byte
}

func NewJwt(key []byte) *Jwt {
	return &Jwt{
		JwtSecretKey: key,
	}
}

func (j *Jwt) Create(fullname string, id string, email string, role string) (string, error) {
	return j.CreateWithVersion(fullname, id, email, role, 0)
}

func (j *Jwt) CreateWithVersion(fullname string, id string, email string, role string, ver int64) (string, error) {
	if fullname == "" || role == "" || id == "" {
		return "", EmptyValueErr
	}
	now := time.Now()
	claims := Payload{
		Fullname: fullname,
		Email:    email,
		Role:     role,
		Ver:      ver,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   id,
			Issuer:    Issuer,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(Lifetime)),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(j.JwtSecretKey)
}

func (j *Jwt) Verify(tokenStr string) (Payload, error) {
	token, err := jwt.ParseWithClaims(
		tokenStr,
		&Payload{},
		func(t *jwt.Token) (interface{}, error) {
			if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, fmt.Errorf("wrong signing method: %v", t.Header["alg"])
			}
			return j.JwtSecretKey, nil
		},
		jwt.WithExpirationRequired(),
		jwt.WithIssuer(Issuer),
		jwt.WithValidMethods([]string{"HS256", "HS384", "HS512"}),
	)
	if err != nil {
		return Payload{}, err
	}

	claims, ok := token.Claims.(*Payload)
	if !ok {
		return Payload{}, errors.New("invalid claims")
	}
	if claims.Subject == "" {
		return Payload{}, errors.New("token has no subject")
	}
	return *claims, nil
}

// BlocklistKey is the cache key that marks a token as logged out. It stores
// a hash, not the token itself, so a dump of the cache holds no credentials.
func BlocklistKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "token_blocklist:" + hex.EncodeToString(sum[:])
}

// SessionVersionKey holds a user's current session version. Tokens whose
// Ver is lower were issued before the last password change.
func SessionVersionKey(userID string) string {
	return "session_version:" + userID
}
