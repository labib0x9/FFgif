package account_test

// Edge-case tests for the auth HTTP handlers. See tests/EDGE_CASE_TESTS.md.
// Several fail on purpose: account-existence leaks, weak password rules,
// and domain errors returned as 500.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labib0x9/ffgif/internal/apperr"

	"github.com/labib0x9/ffgif/internal/account"

	"go.uber.org/mock/gomock"
)

func do(h http.HandlerFunc, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

// Resend must answer the same way whether or not the address is registered
// or already verified, or it becomes an account-lookup oracle.
func TestEdge_ResendVerify_ResponseDoesNotRevealAccountState(t *testing.T) {
	cases := map[string]error{
		"unknown address":  account.ErrUserNotFound,
		"already verified": account.ErrUserAlreadyVerified,
		"queue down":       apperr.ErrMessageQueueFailed,
		"normal":           nil,
	}
	codes := map[string]int{}
	for name, err := range cases {
		h := newAuthHarness(t)
		h.svc.EXPECT().ResendVerify(gomock.Any(), gomock.Any()).Return(err).AnyTimes()
		codes[name] = do(h.h.ResendVerify, post("/v1/auth/verify/resend", `{"email":"x@example.com"}`)).Code
	}
	for name, c := range codes {
		if c != http.StatusAccepted {
			t.Errorf("%s: status %d, want 202 like every other case (%v)", name, c, codes)
		}
	}
}

func TestEdge_ForgotPassword_UnverifiedAccountIsIndistinguishable(t *testing.T) {
	h := newAuthHarness(t)
	h.svc.EXPECT().ForgotPassword(gomock.Any(), gomock.Any()).Return(account.ErrUserNotVerified).AnyTimes()
	w := do(h.h.ForgotPassword, post("/v1/auth/forgot-password", `{"email":"x@example.com"}`))
	if w.Code != http.StatusAccepted {
		t.Errorf("status %d for an unverified account, want 202 (same as unknown/known addresses)", w.Code)
	}
}

// Login must not enforce the signup password policy: if the policy ever
// tightens, existing users with older passwords are locked out with a 422.
func TestEdge_Login_DoesNotApplyThePasswordPolicy(t *testing.T) {
	h := newAuthHarness(t)
	h.svc.EXPECT().Login(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, account.ErrInvalidCredential).AnyTimes()
	w := do(h.h.Login, post("/v1/auth/login", `{"email":"x@example.com","password":"legacypassword"}`))
	if w.Code == http.StatusUnprocessableEntity {
		t.Error("login refused a password without a special character before checking it (422)")
	}
}

func TestEdge_Signup_PasswordPolicy(t *testing.T) {
	cases := []struct {
		pw     string
		reason string
	}{
		{"ab!12", "5 characters"},
		{"abcd!12", "7 characters"},
		{"        !", "only whitespace and a symbol"},
		{strings.Repeat("a", 72) + "!", "73 characters: over the 72-character maximum, must be refused at the edge"},
	}
	for _, c := range cases {
		h := newAuthHarness(t)
		h.svc.EXPECT().Signup(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, apperr.ErrHashGenFailed).AnyTimes()
		body := `{"username":"edgeuser","fullname":"Edge User","email":"e@example.com","password":"` + c.pw + `","confirm_password":"` + c.pw + `"}`
		w := do(h.h.Signup, post("/v1/auth/signup", body))
		if w.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status %d, want 422", c.reason, w.Code)
		}
	}
}

// A role in the body must never reach the service.
func TestEdge_Signup_IgnoresPrivilegeFieldsInTheBody(t *testing.T) {
	h := newAuthHarness(t)
	h.svc.EXPECT().Signup(gomock.Any(), "e@example.com", "edgeuser", "Edge User", "Passw0rd!x").Return(nil, nil).Times(1)
	body := `{"username":"edgeuser","fullname":"Edge User","email":"e@example.com","password":"Passw0rd!x","confirm_password":"Passw0rd!x","role":"admin","is_verified":true}`
	_ = do(h.h.Signup, post("/v1/auth/signup", body))
}

func TestEdge_ResetPasswordPost_ServiceMismatchIs422(t *testing.T) {
	h := newAuthHarness(t)
	h.svc.EXPECT().ResetPasswordPost(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(apperr.ErrPasswordMismatched).AnyTimes()
	body := `{"token":"` + strings.Repeat("a", 36) + `","password":"Passw0rd!","confirm_password":"Passw0rd!"}`
	w := do(h.h.ResetPasswordPost, post("/v1/auth/reset", body))
	if w.Code != http.StatusUnprocessableEntity {
		t.Errorf("status %d, want 422", w.Code)
	}
}

// The GET reset endpoint echoes the token back. Responses that contain a
// credential must not be cacheable.
func TestEdge_ResetPasswordGet_ResponseIsNotCacheable(t *testing.T) {
	h := newAuthHarness(t)
	h.svc.EXPECT().ResetPasswordGet(gomock.Any(), gomock.Any()).Return("tok", nil).AnyTimes()
	w := do(h.h.ResetPasswordGet, httptest.NewRequest(http.MethodGet, "/v1/auth/reset?token=tok", nil))
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
}

func TestEdge_Verify_OversizedTokenNeverReachesTheService(t *testing.T) {
	h := newAuthHarness(t)
	called := false
	h.svc.EXPECT().Verify(gomock.Any(), gomock.Any()).DoAndReturn(func(any, any) error { called = true; return account.ErrInvalidToken }).AnyTimes()
	w := do(h.h.Verify, httptest.NewRequest(http.MethodGet, "/v1/auth/verify?token="+strings.Repeat("a", 10000), nil))
	if called {
		t.Error("a 10 KB token was hashed and looked up")
	}
	if w.Code != http.StatusBadRequest {
		t.Errorf("status %d, want 400", w.Code)
	}
}
