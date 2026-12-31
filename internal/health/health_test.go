package health

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labib0x9/ffgif/internal/httpx"
)

// Any unknown path gets a JSON 404 (ZAP: "Unexpected Content-Type"). The
// frontend is deployed separately, so pages such as /studio are 404 here.
func TestUnknownAPIPathIsJSON404(t *testing.T) {
	mux := http.NewServeMux()
	(&Handler{}).RegisterRoutes(mux, httpx.NewManager())

	for _, p := range []string{"/v1/gifs/me/x/nope", "/v1/auth/nope", "/v1/jobs", "/v1/users/me/nope", "/missing.js", "/", "/studio", "/user/abc", "/index.html"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		if w.Code != http.StatusNotFound || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			t.Errorf("GET %s: %d %q, want 404 application/json", p, w.Code, w.Header().Get("Content-Type"))
		}
	}
}

type fakeDep struct{ err error }

func (f fakeDep) Healthy(context.Context) error { return f.err }

type healthyQueue struct {
	fakeDep
	queueNoop
}

func TestHealthReportsEachDependency(t *testing.T) {
	h := &Handler{}
	h.cache = struct {
		fakeDep
		cacheNoop
	}{fakeDep{}, cacheNoop{}}
	h.queue = healthyQueue{fakeDep{errors.New("down")}, queueNoop{}}

	w := httptest.NewRecorder()
	h.Health(w, httptest.NewRequest(http.MethodGet, "/v1/health", nil))
	body := w.Body.String()
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"queue":"down"`) || !strings.Contains(body, `"cache":"ok"`) {
		t.Errorf("got %d %s; want 503 with queue down and cache ok", w.Code, body)
	}
}
