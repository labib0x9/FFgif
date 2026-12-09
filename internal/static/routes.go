package static

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/labib0x9/ffgif/internal/httpx"
)

// apiPrefixes are paths served by the API. An unknown path under one of
// them that is not a frontend page gets a JSON 404, never index.html.
var apiPrefixes = []string{"/auth", "/gifs", "/uploads", "/jobs", "/s/", "/friends", "/users", "/me", "/health"}

func isAPIPath(p string) bool {
	for _, pre := range apiPrefixes {
		if p == strings.TrimSuffix(pre, "/") || strings.HasPrefix(p, strings.TrimSuffix(pre, "/")+"/") {
			return true
		}
	}
	return false
}

func notFound(w http.ResponseWriter) {
	httpx.SendError(w, httpx.NOT_FOUND, "not found", http.StatusNotFound)
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux, manager *httpx.Manager) {
	distDir := "./dist"
	fileServer := http.FileServer(http.Dir(distDir))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if isAPIPath(r.URL.Path) {
				w.Header().Set("Allow", "GET, HEAD")
			}
			notFound(w)
			return
		}
		path := filepath.Clean("/" + r.URL.Path)
		fullPath := filepath.Join(distDir, path)

		if info, err := os.Stat(fullPath); err == nil && !info.IsDir() {
			fileServer.ServeHTTP(w, r)
			return
		}
		if _, err := os.Stat(fullPath + ".html"); err == nil {
			r.URL.Path = strings.TrimSuffix(path, "/") + ".html"
			fileServer.ServeHTTP(w, r)
			return
		}
		// Unknown API paths and missing assets are real 404s; everything
		// else falls back to the single-page app.
		if isAPIPath(path) || filepath.Ext(path) != "" {
			notFound(w)
			return
		}
		index := filepath.Join(distDir, "index.html")
		if _, err := os.Stat(index); err == nil {
			http.ServeFile(w, r, index)
			return
		}
		notFound(w)
	})

	mux.HandleFunc("GET /health", h.Health)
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
