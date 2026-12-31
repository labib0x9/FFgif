// Package password hashes user passwords with a server-side pepper.
//
// New hashes are bcrypt(base64(HMAC-SHA256(pepper, password))). The HMAC
// output is always 44 bytes, so bcrypt's 72-byte input limit can never
// truncate the password or the pepper, and any password length or encoding
// works. New hashes carry the "h1$" prefix.
//
// Hashes without the prefix were made by the previous scheme,
// bcrypt(password + pepper). They still verify, so existing users can keep
// logging in. Callers can rehash on the next successful login with
// NeedsRehash.
package password

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

const hmacPrefix = "h1$"

type Hasher struct {
	Pepper string
	Cost   int

	dummy []byte
}

func NewHasher(pepper string, cost int) *Hasher {
	if cost < bcrypt.MinCost {
		cost = bcrypt.DefaultCost
	}
	h := &Hasher{Pepper: pepper, Cost: cost}
	// A hash of a random-looking value, used to spend the same time on
	// logins for unknown accounts as on wrong passwords.
	h.dummy, _ = bcrypt.GenerateFromPassword([]byte(h.prehash("timing-equaliser")), cost)
	return h
}

func (h *Hasher) prehash(pass string) string {
	mac := hmac.New(sha256.New, []byte(h.Pepper))
	mac.Write([]byte(pass))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func (h *Hasher) GenerateHash(pass string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(h.prehash(pass)), h.Cost)
	if err != nil {
		return "", err
	}
	return hmacPrefix + string(hash), nil
}

func (h *Hasher) CompareHashAndPassword(hashedPass string, pass string) bool {
	if rest, ok := strings.CutPrefix(hashedPass, hmacPrefix); ok {
		return bcrypt.CompareHashAndPassword([]byte(rest), []byte(h.prehash(pass))) == nil
	}
	legacy := pass + h.Pepper
	if len(legacy) > 72 {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hashedPass), []byte(legacy)) == nil
}

// NeedsRehash reports whether a stored hash uses the old scheme.
func (h *Hasher) NeedsRehash(hashedPass string) bool {
	return !strings.HasPrefix(hashedPass, hmacPrefix)
}

// DummyCompare costs as much as a real comparison and always fails. Call it
// when the account does not exist so response time does not reveal that.
func (h *Hasher) DummyCompare(pass string) {
	_ = bcrypt.CompareHashAndPassword(h.dummy, []byte(h.prehash(pass)))
}
