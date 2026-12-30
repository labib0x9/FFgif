package media_test

// Edge-case tests for the media HTTP handlers. See tests/EDGE_CASE_TESTS.md.
//
// Most handlers end in `switch { default: 500 }`, so every domain error
// (forbidden, not found, quota, bad input) comes back as a 500. These tests
// pin down the status code a client should get, and fail where the handler
// gets it wrong.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labib0x9/ffgif/internal/apperr"
	"github.com/labib0x9/ffgif/internal/security/jwt"

	"github.com/labib0x9/ffgif/internal/httpx"

	"github.com/labib0x9/ffgif/internal/media"
	mediamocks "github.com/labib0x9/ffgif/internal/media/mocks"

	"github.com/labib0x9/ffgif/internal/account"

	"github.com/go-playground/validator/v10"
	"go.uber.org/mock/gomock"

	"github.com/labib0x9/ffgif/config"
	portcache "github.com/labib0x9/ffgif/internal/port/cache"
)

func serve(h http.HandlerFunc, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func wantStatus(t *testing.T, w *httptest.ResponseRecorder, want int, what string) {
	t.Helper()
	if w.Code != want {
		t.Errorf("%s: status = %d, want %d (body: %s)", what, w.Code, want, strings.TrimSpace(w.Body.String()))
	}
}

// ===========================================================================
// Upload
// ===========================================================================

func TestEdge_Upload_ErrorMapping(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{account.ErrQuotaExceeded, http.StatusForbidden},
		{media.ErrInvalidExt, http.StatusUnprocessableEntity},
	}
	for _, c := range cases {
		h := newHandlerHarness(t)
		h.svc.EXPECT().Upload(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, c.err).AnyTimes()
		w := serve(h.h.Upload, authed(t, http.MethodPost, "/v1/uploads", map[string]string{"filename": "a.mp4"}))
		wantStatus(t, w, c.want, c.err.Error())
	}
}

func TestEdge_Upload_UnauthenticatedIs401Not500(t *testing.T) {
	h := newHandlerHarness(t)
	w := serve(h.h.Upload, anonymous(http.MethodPost, "/v1/uploads", `{"filename":"a.mp4"}`))
	wantStatus(t, w, http.StatusUnauthorized, "no auth context")
}

func TestEdge_Upload_FilenameWithPathOrControlCharsIsRejected(t *testing.T) {
	for _, name := range []string{"../../etc/passwd.mp4", "a\x00.mp4", "a\n.mp4", strings.Repeat("a", 1000) + ".mp4"} {
		h := newHandlerHarness(t)
		h.svc.EXPECT().Upload(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&media.UploadResult{Key: "k"}, nil).AnyTimes()
		w := serve(h.h.Upload, authed(t, http.MethodPost, "/v1/uploads", map[string]string{"filename": name}))
		if w.Code < 400 || w.Code >= 500 {
			t.Errorf("filename %q: status %d, want 4xx", name[:min(len(name), 30)], w.Code)
		}
	}
}

// ===========================================================================
// Convert
// ===========================================================================

func edgeConvertBody() map[string]any {
	return map[string]any{"upload_key": "converted_x.mp4", "start_time": 0, "end_time": 3, "width": 320, "fps": 10, "loop": true}
}

func TestEdge_Convert_ErrorMapping(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{media.ErrGifOwnerMismatch, http.StatusForbidden},
		{account.ErrQuotaExceeded, http.StatusForbidden},
		{apperr.ErrMessageQueueFailed, http.StatusServiceUnavailable},
	}
	for _, c := range cases {
		h := newHandlerHarness(t)
		h.svc.EXPECT().Convert(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, c.err).AnyTimes()
		w := serve(h.h.Convert, authed(t, http.MethodPost, "/v1/jobs", edgeConvertBody()))
		wantStatus(t, w, c.want, c.err.Error())
	}
}

// A one-hour clip at 30 fps is 108,000 frames. The API must bound it.
func TestEdge_Convert_ClipDurationIsBounded(t *testing.T) {
	h := newHandlerHarness(t)
	called := false
	h.svc.EXPECT().Convert(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, string, string, float32, float32, int, int, bool) (*media.ConvertResult, error) {
			called = true
			return &media.ConvertResult{Id: "j", Status: "queued"}, nil
		}).AnyTimes()
	body := edgeConvertBody()
	body["end_time"] = 3600
	w := serve(h.h.Convert, authed(t, http.MethodPost, "/v1/jobs", body))
	wantStatus(t, w, http.StatusUnprocessableEntity, "1 hour clip")
	if called {
		t.Error("an hour-long clip reached the service")
	}
}

func TestEdge_Convert_RejectsKeysWithPathSeparators(t *testing.T) {
	for _, key := range []string{"../../etc/passwd", "a/b.mp4", `a\b.mp4`} {
		h := newHandlerHarness(t)
		h.svc.EXPECT().Convert(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&media.ConvertResult{Id: "j", Status: "queued"}, nil).AnyTimes()
		body := edgeConvertBody()
		body["upload_key"] = key
		w := serve(h.h.Convert, authed(t, http.MethodPost, "/v1/jobs", body))
		wantStatus(t, w, http.StatusUnprocessableEntity, "key "+key)
	}
}

func TestEdge_Convert_TrailingGarbageAfterJSONIsRejected(t *testing.T) {
	h := newHandlerHarness(t)
	h.svc.EXPECT().Convert(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(&media.ConvertResult{Id: "j", Status: "queued"}, nil).AnyTimes()
	body := `{"upload_key":"converted_x.mp4","start_time":0,"end_time":3,"width":320,"fps":10}{"upload_key":"other"}`
	w := serve(h.h.Convert, authed(t, http.MethodPost, "/v1/jobs", body))
	wantStatus(t, w, http.StatusBadRequest, "two JSON objects in one body")
}

// ===========================================================================
// Stream / Status / Save / ConversionStatus / Thumbnail
// ===========================================================================

func TestEdge_Stream_ForbiddenIs403Not500(t *testing.T) {
	h := newHandlerHarness(t)
	h.svc.EXPECT().Stream(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, media.ErrGifOwnerMismatch).AnyTimes()
	r := authed(t, http.MethodGet, "/v1/uploads/k/stream", nil)
	r.SetPathValue("key", "k")
	wantStatus(t, serve(h.h.Stream, r), http.StatusForbidden, "stream someone else's video")
}

func TestEdge_Stream_UnauthenticatedIs401Not500(t *testing.T) {
	h := newHandlerHarness(t)
	r := anonymous(http.MethodGet, "/v1/uploads/k/stream", "")
	r.SetPathValue("key", "k")
	wantStatus(t, serve(h.h.Stream, r), http.StatusUnauthorized, "no auth context")
}

func TestEdge_Status_ForbiddenIs403Not500(t *testing.T) {
	h := newHandlerHarness(t)
	h.svc.EXPECT().Status(gomock.Any(), gomock.Any(), gomock.Any()).Return("", "", media.ErrGifOwnerMismatch).AnyTimes()
	r := authed(t, http.MethodGet, "/v1/uploads/x/status", nil)
	r.SetPathValue("key", "other-user:x.mp4")
	wantStatus(t, serve(h.h.Status, r), http.StatusForbidden, "status of someone else's upload")
}

func TestEdge_Save_ErrorMapping(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{media.ErrGifOwnerMismatch, http.StatusForbidden},
		{media.ErrGifNotFound, http.StatusNotFound},
	}
	for _, c := range cases {
		h := newHandlerHarness(t)
		h.svc.EXPECT().Save(gomock.Any(), gomock.Any(), gomock.Any()).Return(c.err).AnyTimes()
		r := authed(t, http.MethodPost, "/v1/gifs/me/recents/g/save", nil)
		r.SetPathValue("key", "g")
		wantStatus(t, serve(h.h.Save, r), c.want, c.err.Error())
	}
}

func TestEdge_Save_MissingKeyIs400(t *testing.T) {
	h := newHandlerHarness(t)
	h.svc.EXPECT().Save(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	r := authed(t, http.MethodPost, "/v1/gifs/me/recents//save", nil)
	wantStatus(t, serve(h.h.Save, r), http.StatusBadRequest, "empty key")
}

// Another user's job id must look exactly like a job that does not exist.
func TestEdge_ConversionStatus_ForeignJobLooksLikeAMissingJob(t *testing.T) {
	h := newHandlerHarness(t)
	h.svc.EXPECT().ConversionStatus(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, media.ErrGifOwnerMismatch).AnyTimes()
	r := authed(t, http.MethodGet, "/v1/jobs/j/status", nil)
	r.SetPathValue("jobId", "44444444-4444-4444-8444-444444444444")
	wantStatus(t, serve(h.h.ConversionStatus, r), http.StatusNotFound, "someone else's job")
}

func TestEdge_ConversionStatus_MalformedJobIdIs400(t *testing.T) {
	h := newHandlerHarness(t)
	h.svc.EXPECT().ConversionStatus(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, errors.New("pq: invalid input syntax for type uuid")).AnyTimes()
	r := authed(t, http.MethodGet, "/v1/jobs/x/status", nil)
	r.SetPathValue("jobId", "not-a-uuid")
	wantStatus(t, serve(h.h.ConversionStatus, r), http.StatusBadRequest, "non-uuid job id")
}

func TestEdge_GetGifThumbnail_NoThumbnailIs404(t *testing.T) {
	h := newHandlerHarness(t)
	h.svc.EXPECT().GetGifThumbnail(gomock.Any(), gomock.Any(), gomock.Any()).Return("", media.ErrThumbnailNotFound).AnyTimes()
	r := authed(t, http.MethodGet, "/v1/gifs/me/g/thumbnail", nil)
	r.SetPathValue("key", "g")
	wantStatus(t, serve(h.h.GetGifThumbnail, r), http.StatusNotFound, "gif without thumbnail")
}

// ===========================================================================
// Listing
// ===========================================================================

func TestEdge_GetGifs_LimitIsCappedBeforeTheService(t *testing.T) {
	h := newHandlerHarness(t)
	var gotLimit int
	h.svc.EXPECT().GetGifs(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _, _ string, _ int, limit int) (*media.GifResult, error) {
			gotLimit = limit
			return &media.GifResult{}, nil
		}).AnyTimes()
	_ = serve(h.h.GetGifs, authed(t, http.MethodGet, "/v1/gifs/me?limit=1000000", nil))
	if gotLimit > 100 {
		t.Errorf("service asked for %d gifs in one page", gotLimit)
	}
}

func TestEdge_GetGifs_UnknownStatusFilterIs400(t *testing.T) {
	h := newHandlerHarness(t)
	h.svc.EXPECT().GetGifs(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(&media.GifResult{}, nil).AnyTimes()
	w := serve(h.h.GetGifs, authed(t, http.MethodGet, "/v1/gifs/me?status=%27%3B--", nil))
	wantStatus(t, w, http.StatusBadRequest, "status filter that is not a known value")
}

func TestEdge_GetGifsByUserID_MalformedIdIs400(t *testing.T) {
	h := newHandlerHarness(t)
	h.svc.EXPECT().GetGifs(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(nil, errors.New("pq: invalid input syntax for type uuid")).AnyTimes()
	r := authed(t, http.MethodGet, "/v1/gifs/user/abc", nil)
	r.SetPathValue("userId", "abc")
	wantStatus(t, serve(h.h.GetGifsByUserID, r), http.StatusBadRequest, "non-uuid user id")
}

// Another user's gallery may only contain their public GIFs. The handler
// asks for status "all" on their behalf, which includes private ones.
func TestEdge_GetGifsByUserID_OnlyRequestsPublicGifs(t *testing.T) {
	h := newHandlerHarness(t)
	var gotFilter string
	h.svc.EXPECT().GetGifs(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _, filter string, _, _ int) (*media.GifResult, error) {
			gotFilter = filter
			return &media.GifResult{}, nil
		}).AnyTimes()
	other := "33333333-3333-4333-8333-333333333333"
	for _, q := range []string{"", "?status=private", "?status=all"} {
		r := authed(t, http.MethodGet, "/v1/gifs/user/"+other+q, nil)
		r.SetPathValue("userId", other)
		_ = serve(h.h.GetGifsByUserID, r)
		if gotFilter != "public" {
			t.Errorf("query %q: another user's gallery was fetched with filter %q, want %q", q, gotFilter, "public")
		}
	}
}

// ===========================================================================
// Routing: the real mux plus the real Auth middleware
// ===========================================================================

type missCache struct{}

func (missCache) Set(context.Context, string, string, time.Duration) error { return nil }
func (missCache) Get(context.Context, string) (string, error)              { return "", portcache.ErrCacheMiss }

func routed(t *testing.T) (*mediamocks.MockService, http.Handler, string) {
	t.Helper()
	ctrl := gomock.NewController(t)
	svc := mediamocks.NewMockService(ctrl)
	j := jwt.NewJwt([]byte("route-test-secret"))
	mws := httpx.NewMiddlewares(&config.Config{}, missCache{}, *j)
	mux := http.NewServeMux()
	media.NewHandler(svc, mws, validator.New()).RegisterRoutes(mux, httpx.NewManager())
	tok, err := j.Create("Route User", testUserID, "r@example.com", "user")
	if err != nil {
		t.Fatal(err)
	}
	return svc, mux, tok
}

func TestEdge_Routes_RecentsIsNotTreatedAsAGifKey(t *testing.T) {
	svc, mux, tok := routed(t)
	svc.EXPECT().GetRecents(gomock.Any(), testUserID).Return([]media.GifResponse{}, nil).Times(1)
	r := httptest.NewRequest(http.MethodGet, "/v1/gifs/me/recents", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	wantStatus(t, w, http.StatusOK, "GET /v1/gifs/me/recents")
}

func TestEdge_Routes_EveryMediaRouteRequiresAuth(t *testing.T) {
	_, mux, _ := routed(t)
	for _, rt := range []struct{ method, path string }{
		{"GET", "/v1/gifs/me"}, {"GET", "/v1/gifs/user/x"}, {"GET", "/v1/gifs/me/k"}, {"GET", "/v1/gifs/me/k/download"},
		{"GET", "/v1/gifs/me/k/thumbnail"}, {"PATCH", "/v1/gifs/me/k"}, {"GET", "/v1/gifs/me/recents"}, {"DELETE", "/v1/gifs/me/k"},
		{"POST", "/v1/gifs/me/recents/k/save"}, {"GET", "/v1/uploads/k/status"}, {"GET", "/v1/uploads/k/stream"},
		{"GET", "/v1/uploads/last"}, {"POST", "/v1/uploads"}, {"GET", "/v1/jobs/j/status"}, {"POST", "/v1/jobs"},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(rt.method, rt.path, nil))
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a token: status %d, want 401", rt.method, rt.path, w.Code)
		}
	}
}

// JSON endpoints that mutate state must cap the body. Only the auth routes
// have MaxBody1MB, so a 5 MB body is read in full here.
func TestEdge_Routes_OversizedJSONBodyIs413(t *testing.T) {
	for _, path := range []string{"/v1/jobs", "/v1/uploads"} {
		svc, mux, tok := routed(t)
		svc.EXPECT().Convert(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&media.ConvertResult{Id: "j", Status: "queued"}, nil).AnyTimes()
		svc.EXPECT().Upload(gomock.Any(), gomock.Any(), gomock.Any()).Return(&media.UploadResult{Key: "k"}, nil).AnyTimes()

		pad := strings.Repeat(" ", 5<<20)
		body := `{"upload_key":"converted_x.mp4","filename":"a.mp4","start_time":0,"end_time":3,"width":320,"fps":10` + pad + `}`
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		wantStatus(t, w, http.StatusRequestEntityTooLarge, "POST "+path+" with a 5 MB body")
	}
}
