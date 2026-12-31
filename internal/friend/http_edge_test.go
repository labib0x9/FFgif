package friend_test

// Edge-case tests for the friend HTTP handlers, which had no tests.
// See tests/EDGE_CASE_TESTS.md.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labib0x9/ffgif/internal/security/jwt"

	"github.com/labib0x9/ffgif/internal/httpx"

	"github.com/labib0x9/ffgif/internal/friend"

	"github.com/go-playground/validator/v10"
	gojwt "github.com/golang-jwt/jwt/v5"

	"github.com/labib0x9/ffgif/config"
)

const me = "55555555-5555-4555-8555-555555555555"

// fakeService records calls and returns a fixed error.
type fakeService struct {
	err   error
	calls []string
}

func (f *fakeService) SendRequest(_ context.Context, a, b string) (friend.Friendship, error) {
	f.calls = append(f.calls, "SendRequest:"+b)
	return friend.Friendship{ID: "f1", RequesterID: a, AddresseeID: b, Status: "pending"}, f.err
}
func (f *fakeService) Accept(_ context.Context, id, _ string) (friend.Friendship, error) {
	f.calls = append(f.calls, "Accept:"+id)
	return friend.Friendship{ID: id, Status: "accepted"}, f.err
}
func (f *fakeService) Reject(_ context.Context, id, _ string) error {
	f.calls = append(f.calls, "Reject:"+id)
	return f.err
}
func (f *fakeService) Remove(_ context.Context, id, _ string) error {
	f.calls = append(f.calls, "Remove:"+id)
	return f.err
}
func (f *fakeService) ListFriends(context.Context, string) ([]friend.FriendResponse, error) {
	f.calls = append(f.calls, "ListFriends")
	return nil, f.err
}
func (f *fakeService) ListPendingIncoming(context.Context, string) ([]friend.FriendResponse, error) {
	f.calls = append(f.calls, "ListPendingIncoming")
	return nil, f.err
}

func newH(err error) (*fakeService, *friend.Handler) {
	svc := &fakeService{err: err}
	return svc, friend.NewHandler(svc, httpx.NewMiddlewares(&config.Config{}, nil, jwt.Jwt{}), validator.New())
}

func authedReq(method, target, body string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	claims := jwt.Payload{Role: "user", RegisteredClaims: gojwt.RegisteredClaims{Subject: me, ExpiresAt: gojwt.NewNumericDate(time.Now().Add(time.Hour))}}
	return r.WithContext(httpx.WithAuthContext(r.Context(), claims, "tok"))
}

func hit(h http.HandlerFunc, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func TestEdge_Friend_SendRequestValidation(t *testing.T) {
	for body, want := range map[string]int{
		`{"addressee_id":"not-a-uuid"}`: http.StatusUnprocessableEntity,
		`{}`:                            http.StatusUnprocessableEntity,
		`{`:                             http.StatusBadRequest,
		`[]`:                            http.StatusBadRequest,
	} {
		svc, h := newH(nil)
		w := hit(h.SendRequest, authedReq(http.MethodPost, "/v1/friends/requests", body))
		if w.Code != want {
			t.Errorf("body %s: status %d, want %d", body, w.Code, want)
		}
		if len(svc.calls) != 0 {
			t.Errorf("body %s reached the service", body)
		}
	}
}

func TestEdge_Friend_SendRequestErrorMapping(t *testing.T) {
	for err, want := range map[error]int{
		friend.ErrCannotFriendSelf: http.StatusUnprocessableEntity,
		friend.ErrAlreadyExists:    http.StatusConflict,
		friend.ErrNotFound:         http.StatusNotFound,
	} {
		_, h := newH(err)
		w := hit(h.SendRequest, authedReq(http.MethodPost, "/v1/friends/requests", `{"addressee_id":"66666666-6666-4666-8666-666666666666"}`))
		if w.Code != want {
			t.Errorf("%v: status %d, want %d", err, w.Code, want)
		}
	}
}

func TestEdge_Friend_UnauthenticatedIs401(t *testing.T) {
	_, h := newH(nil)
	for name, fn := range map[string]http.HandlerFunc{
		"SendRequest": h.SendRequest, "Accept": h.Accept, "Reject": h.Reject, "Remove": h.Remove,
	} {
		w := hit(fn, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`)))
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s without auth: status %d, want 401", name, w.Code)
		}
	}
}

// A malformed id is a client error. Passing it on produces a Postgres
// "invalid input syntax for type uuid" error and a 500.
func TestEdge_Friend_MalformedIdIs400AndNeverReachesTheService(t *testing.T) {
	for name, pick := range map[string]func(*friend.Handler) http.HandlerFunc{
		"Accept": func(h *friend.Handler) http.HandlerFunc { return h.Accept },
		"Reject": func(h *friend.Handler) http.HandlerFunc { return h.Reject },
		"Remove": func(h *friend.Handler) http.HandlerFunc { return h.Remove },
	} {
		svc, h := newH(nil)
		r := authedReq(http.MethodPatch, "/v1/friends/requests/abc", "")
		r.SetPathValue("id", "abc")
		w := hit(pick(h), r)
		if w.Code != http.StatusBadRequest || len(svc.calls) != 0 {
			t.Errorf("%s(id=abc): status %d, service calls %v; want 400 and no call", name, w.Code, svc.calls)
		}
	}
}

func TestEdge_Friend_ForbiddenAndNotFoundMapping(t *testing.T) {
	for err, want := range map[error]int{
		friend.ErrNotAuthorized: http.StatusForbidden,
		friend.ErrNotFound:      http.StatusNotFound,
	} {
		_, h := newH(err)
		for name, fn := range map[string]http.HandlerFunc{"Accept": h.Accept, "Reject": h.Reject, "Remove": h.Remove} {
			r := authedReq(http.MethodPatch, "/x", "")
			r.SetPathValue("id", "66666666-6666-4666-8666-666666666666")
			if w := hit(fn, r); w.Code != want {
				t.Errorf("%s with %v: status %d, want %d", name, err, w.Code, want)
			}
		}
	}
}

// The service returns a nil slice for "no friends"; the client must get [].
func TestEdge_Friend_EmptyListsAreJSONArrays(t *testing.T) {
	_, h := newH(nil)
	for name, fn := range map[string]http.HandlerFunc{"ListFriends": h.ListFriends, "ListPending": h.ListPendingIncoming} {
		w := hit(fn, authedReq(http.MethodGet, "/v1/friends", ""))
		if body := strings.TrimSpace(w.Body.String()); body == "null" {
			t.Errorf("%s: body is null, want []", name)
		}
	}
}
