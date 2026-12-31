package password_test

// Edge-case tests for password hashing. See tests/EDGE_CASE_TESTS.md.
// The pepper is appended to the password before bcrypt, and bcrypt refuses
// inputs over 72 bytes. These tests fail on purpose.

import (
	"strings"
	"testing"

	"github.com/labib0x9/ffgif/internal/security/password"

	"golang.org/x/crypto/bcrypt"
)

// The signup handler allows passwords up to 70 characters.
func TestEdge_Hasher_LongestAllowedPasswordHashes(t *testing.T) {
	h := password.NewHasher("labib0x0hunter", bcrypt.MinCost)
	pw := strings.Repeat("x", 69) + "!"
	hash, err := h.GenerateHash(pw)
	if err != nil {
		t.Fatalf("GenerateHash(70 chars) failed: %v", err)
	}
	if !h.CompareHashAndPassword(hash, pw) {
		t.Error("hash does not verify")
	}
}

func TestEdge_Hasher_NonASCIIPasswordHashes(t *testing.T) {
	h := password.NewHasher("pepper", bcrypt.MinCost)
	pw := strings.Repeat("密", 30) + "!" // 31 runes, 91 bytes
	if _, err := h.GenerateHash(pw); err != nil {
		t.Errorf("GenerateHash(31-character CJK password) failed: %v", err)
	}
}

// Passwords that differ only past byte 72 must not verify against each other.
func TestEdge_Hasher_EveryByteOfThePasswordCounts(t *testing.T) {
	h := password.NewHasher("pepper", bcrypt.MinCost)
	base := strings.Repeat("a", 69)
	hash, err := h.GenerateHash(base + "!")
	if err != nil {
		t.Fatalf("GenerateHash: %v", err)
	}
	if h.CompareHashAndPassword(hash, base+"?") {
		t.Error("a different password verified: input is truncated")
	}
}

// The pepper must change the hash even when the password already fills
// bcrypt's 72-byte window.
func TestEdge_Hasher_PepperStillMattersForLongPasswords(t *testing.T) {
	pw := strings.Repeat("p", 58) + "!"
	a, errA := password.NewHasher("pepper-one", bcrypt.MinCost).GenerateHash(pw)
	if errA != nil {
		t.Fatalf("GenerateHash: %v", errA)
	}
	if password.NewHasher("pepper-two", bcrypt.MinCost).CompareHashAndPassword(a, pw) {
		t.Error("a hash made with one pepper verified under another")
	}
}

func TestEdge_Hasher_EmptyPasswordNeverVerifiesAgainstGarbage(t *testing.T) {
	h := password.NewHasher("pepper", bcrypt.MinCost)
	for _, stored := range []string{"", "not-a-bcrypt-hash", "$2a$04$"} {
		if h.CompareHashAndPassword(stored, "") {
			t.Errorf("empty password verified against stored %q", stored)
		}
	}
}
