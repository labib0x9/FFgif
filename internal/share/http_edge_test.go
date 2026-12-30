package share_test

// Edge-case tests for the share HTTP handlers. See tests/EDGE_CASE_TESTS.md.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labib0x9/ffgif/internal/apperr"

	"github.com/labib0x9/ffgif/internal/share"

	"github.com/labib0x9/ffgif/internal/account"

	"go.uber.org/mock/gomock"
)

func run(h http.HandlerFunc, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func future() string { return time.Now().Add(time.Hour).UTC().Format(time.RFC3339) }

func TestEdge_CreateByToken_InvalidExpiryIs422(t *testing.T) {
	h := newShareHarness(t)
	h.svc.EXPECT().CreateByToken(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return("", share.ErrInvalidExpiry).AnyTimes()
	body := `{"gif_key":"g","email":"f@example.com","expire_at":"` + future() + `"}`
	w := run(h.h.CreateByToken, req(t, http.MethodPost, "/v1/s", body, true))
	if w.Code != http.StatusUnprocessableEntity {
		t.Errorf("status %d, want 422", w.Code)
	}
}

func TestEdge_CreateByToken_PastExpiryIsRejectedAtTheEdge(t *testing.T) {
	h := newShareHarness(t)
	called := false
	h.svc.EXPECT().CreateByToken(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(any, any, any, any, any) (string, error) { called = true; return "", share.ErrInvalidExpiry }).AnyTimes()
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	w := run(h.h.CreateByToken, req(t, http.MethodPost, "/v1/s", `{"gif_key":"g","email":"f@example.com","expire_at":"`+past+`"}`, true))
	if w.Code != http.StatusUnprocessableEntity || called {
		t.Errorf("status %d, service called = %v; want 422 without calling the service", w.Code, called)
	}
}

// The link row was committed; only the notification email failed. The owner
// must still get the link (201), as Signup does for its email.
func TestEdge_HTTP_CreateByToken_EmailFailureStillReturnsTheLink(t *testing.T) {
	h := newShareHarness(t)
	h.svc.EXPECT().CreateByToken(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return("raw-token", apperr.ErrMessageQueueFailed).AnyTimes()
	w := run(h.h.CreateByToken, req(t, http.MethodPost, "/v1/s", `{"gif_key":"g","email":"f@example.com","expire_at":"`+future()+`"}`, true))
	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), "raw-token") {
		t.Errorf("status %d body %s; want 201 with the token", w.Code, w.Body.String())
	}
}

func TestEdge_Create_UnknownRecipientIs404(t *testing.T) {
	h := newShareHarness(t)
	h.svc.EXPECT().Create(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(errors.Join(account.ErrUserNotFound)).AnyTimes()
	r := req(t, http.MethodPost, "/v1/gifs/me/g/shares", `{"shared_with":"nobody@example.com","expire_at":"`+future()+`"}`, true)
	r.SetPathValue("key", "g")
	w := run(h.h.Create, r)
	if w.Code != http.StatusNotFound {
		t.Errorf("status %d, want 404 for a recipient that does not exist", w.Code)
	}
}

// Bearer links must not leak through caches or Referer headers.
func TestEdge_GetByToken_ResponseIsPrivateAndNotCached(t *testing.T) {
	h := newShareHarness(t)
	h.svc.EXPECT().GetByToken(gomock.Any(), gomock.Any()).Return(share.GifTokenResponse{GifKey: "g"}, nil).AnyTimes()
	r := req(t, http.MethodGet, "/v1/s/tok", "", false)
	r.SetPathValue("token", "tok")
	w := run(h.h.GetByToken, r)
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	if rp := w.Header().Get("Referrer-Policy"); rp != "no-referrer" {
		t.Errorf("Referrer-Policy = %q, want no-referrer", rp)
	}
}

// The public endpoint is unauthenticated: it must not disclose internal
// storage keys that other (authenticated) endpoints accept.
func TestEdge_GetByToken_DoesNotExposeInternalStorageKeys(t *testing.T) {
	h := newShareHarness(t)
	h.svc.EXPECT().GetByToken(gomock.Any(), gomock.Any()).
		Return(share.GifTokenResponse{GifKey: "abc_output.gif", Url: "abc_output.gif", ThumbnailUrl: "thumpnail_x.jpg"}, nil).AnyTimes()
	r := req(t, http.MethodGet, "/v1/s/tok", "", false)
	r.SetPathValue("token", "tok")
	w := run(h.h.GetByToken, r)
	for _, k := range []string{"abc_output.gif", "thumpnail_x.jpg"} {
		if strings.Contains(w.Body.String(), k) {
			t.Errorf("public share response exposes storage key %q: %s", k, w.Body.String())
		}
	}
}
