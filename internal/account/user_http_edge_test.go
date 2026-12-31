package account_test

// Edge-case tests for the user HTTP handlers. See tests/EDGE_CASE_TESTS.md.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labib0x9/ffgif/internal/account"

	"go.uber.org/mock/gomock"
)

// GET /users/{id}/profile returns the full ProfileResponse, including the
// email address, for any user id.
func TestEdge_GetProfileByID_DoesNotLeakAnotherUsersEmail(t *testing.T) {
	h := newUserHarness(t)
	other := "44444444-4444-4444-8444-444444444444"
	h.svc.EXPECT().GetProfile(gomock.Any(), other).
		Return(&account.ProfileResponse{Username: "victim", Fullname: "Vic Tim", Email: "victim@example.com"}, nil).AnyTimes()
	r := request(t, http.MethodGet, "/v1/users/"+other+"/profile", "", true)
	r.SetPathValue("userId", other)
	w := httptest.NewRecorder()
	h.h.GetProfileByID(w, r)
	if strings.Contains(w.Body.String(), "victim@example.com") {
		t.Errorf("another user's email is disclosed: %s", w.Body.String())
	}
}

func TestEdge_GetProfileByID_MalformedIdIs400(t *testing.T) {
	h := newUserHarness(t)
	h.svc.EXPECT().GetProfile(gomock.Any(), gomock.Any()).
		Return(nil, errors.New("pq: invalid input syntax for type uuid")).AnyTimes()
	r := request(t, http.MethodGet, "/v1/users/abc/profile", "", true)
	r.SetPathValue("userId", "abc")
	w := httptest.NewRecorder()
	h.h.GetProfileByID(w, r)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status %d, want 400", w.Code)
	}
}
