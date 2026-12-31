package httpx

import (
	"net/http"
)

// DefaultMaxBody bounds every request body. JSON payloads in this API are a
// few hundred bytes; media never passes through the API (uploads go straight
// to object storage with a presigned URL).
const DefaultMaxBody = 64 << 10

func (m *Middlewares) MaxBody1MB(next http.Handler) http.Handler {
	return MaxBody(1 << 20)(next)
}

// MaxBody rejects bodies over n bytes: reads past the limit fail and the
// handler answers 413.
func MaxBody(n int64) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength > n {
				w.Header().Set("Connection", "close")
				SendError(w, PAYLOAD_TOO_LARGE, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, n)
			}
			next.ServeHTTP(w, r)
		})
	}
}
