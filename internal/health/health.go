package health

import (
	"context"
	"net/http"
	"time"

	"github.com/labib0x9/ffgif/internal/httpx"
)

func notFound(w http.ResponseWriter) {
	httpx.SendError(w, httpx.NOT_FOUND, "not found", http.StatusNotFound)
}

// RegisterRoutes adds GET /v1/health and a catch-all that answers any unknown
// path with a JSON 404. The frontend is deployed on its own; this server
// serves only the API.
func (h *Handler) RegisterRoutes(mux *http.ServeMux, manager *httpx.Manager) {
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		notFound(w)
	})
	mux.HandleFunc("GET /v1/health", h.Health)
}

type healthChecker interface {
	Healthy(ctx context.Context) error
}

// Health reports each dependency; any failure makes it 503.
func (h *Handler) Health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	resp := map[string]string{"status": "ok"}
	check := func(name string, fn func(context.Context) error) {
		if fn == nil {
			return
		}
		if err := fn(ctx); err != nil {
			resp[name] = "down"
			resp["status"] = "down"
			return
		}
		resp[name] = "ok"
	}

	if h.db != nil {
		check("database", h.db.PingContext)
	}
	if c, ok := h.cache.(healthChecker); ok {
		check("cache", c.Healthy)
	}
	if q, ok := h.queue.(healthChecker); ok {
		check("queue", q.Healthy)
	}
	if s, ok := h.storage.(healthChecker); ok {
		check("storage", s.Healthy)
	}

	w.Header().Set("Cache-Control", "no-store")
	code := http.StatusOK
	if resp["status"] != "ok" {
		code = http.StatusServiceUnavailable
	}
	httpx.SendJson(w, resp, code)
}
