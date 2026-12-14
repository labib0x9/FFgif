package httpx

import (
	"net/http"
)

// corsAllowHeaders are the request headers the frontend sends from its own
// origin: X-Request-Id on every call, If-Match on updates.
const corsAllowHeaders = "Content-Type, Authorization, If-Match, X-Request-Id"

// corsExposeHeaders are the response headers the frontend reads. Without
// this list a cross-origin page cannot see them.
const corsExposeHeaders = "ETag, Location, Retry-After, X-Request-Id, X-RateLimit-Limit, X-RateLimit-Remaining, X-RateLimit-Reset"

func Cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if CheckOrigin(r) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Expose-Headers", corsExposeHeaders)
		}
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Headers", corsAllowHeaders)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS, PUT, DELETE, PATCH")
		w.Header().Set("Access-Control-Max-Age", "600")
		next.ServeHTTP(w, r)
	})
}
