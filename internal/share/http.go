package share

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/labib0x9/ffgif/internal/apperr"

	"github.com/labib0x9/ffgif/internal/httpx"

	"github.com/go-playground/validator/v10"
	"github.com/labib0x9/ffgif/internal/account"
	"github.com/labib0x9/ffgif/internal/media"
)

type Handler struct {
	srv         Service
	middlewares *httpx.Middlewares
	validate    *validator.Validate
}

func NewHandler(
	srv Service,
	middlewares *httpx.Middlewares,
	validate *validator.Validate,
) *Handler {
	return &Handler{
		srv:         srv,
		middlewares: middlewares,
		validate:    validate,
	}
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux, manager *httpx.Manager) {
	m := h.middlewares
	body := httpx.MaxBody(16 << 10)

	mux.Handle("POST /v1/gifs/me/{key}/shares", manager.With(http.HandlerFunc(h.Create), m.Auth, body))
	mux.Handle("GET /v1/gifs/me/shares", manager.With(http.HandlerFunc(h.Get), m.Auth))
	mux.Handle("DELETE /v1/gifs/me/{key}/shares/{shareWithId}", manager.With(http.HandlerFunc(h.Delete), m.Auth))
	mux.Handle("POST /v1/s", manager.With(http.HandlerFunc(h.CreateByToken), m.Auth, body, m.AuthLimitIP))

	// Public, addressed by the link token (122 random bits, so the global
	// limiter is enough).
	mux.Handle("GET /v1/s/{token}", manager.With(http.HandlerFunc(h.GetByToken)))
	mux.Handle("GET /v1/s/{token}/download", manager.With(http.HandlerFunc(h.DownloadByToken)))
	mux.Handle("GET /v1/s/{token}/gif", manager.With(h.MediaByToken("gif")))
	mux.Handle("GET /v1/s/{token}/thumbnail", manager.With(h.MediaByToken("thumbnail")))
}

type reqCreate struct {
	SharedWith string    `json:"shared_with" validate:"required,email,max=254"`
	ExpireAt   time.Time `json:"expire_at" validate:"required"`
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	id := httpx.GetUserId(r.Context())
	if id == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, account.AUTH_INVALID_CREDENTIALS, "unauthenticated", http.StatusUnauthorized)
		slog.Error("share handler - Create() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	gifId := r.PathValue("key")
	if gifId == "" {
		httpx.SendError(w, httpx.BAD_REQUEST, "gif key is missing", http.StatusBadRequest)
		slog.Warn("share handler - Create() = gif key missing", "request_id", reqId, "error", "gif key missing")
		return
	}

	var req reqCreate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "bad request", http.StatusBadRequest)
		slog.Warn("share handler - Create() = bad json body", "request_id", reqId, "error", err)
		return
	}

	if err := h.validate.Struct(req); err != nil {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "validation failed", http.StatusUnprocessableEntity)
		slog.Warn("share handler - Create() = struct validation failed", "request_id", reqId, "error", err)
		return
	}

	if req.ExpireAt.IsZero() || req.ExpireAt.Before(time.Now()) {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "expiry must be in the future", http.StatusUnprocessableEntity)
		slog.Warn("share handler - Create() = expiry in past", "request_id", reqId)
		return
	}

	if err := h.srv.Create(r.Context(), id, gifId, req.SharedWith, req.ExpireAt); err != nil {
		sendServiceError(w, err)
		slog.Error("share handler - Create()", "request_id", reqId, "err", err)
		return
	}

	w.Header().Set("Location", "/v1/gifs/me/"+gifId+"/shares/"+req.SharedWith)

	httpx.SendJson(w, "shared", http.StatusCreated)
}

type reqCreateByToken struct {
	GifKey   string    `json:"gif_key" validate:"required,max=200"`
	Email    string    `json:"email" validate:"required,email,max=254"`
	ExpireAt time.Time `json:"expire_at" validate:"required"`
}

func (h *Handler) CreateByToken(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	id := httpx.GetUserId(r.Context())
	if id == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, account.AUTH_INVALID_CREDENTIALS, "unauthenticated", http.StatusUnauthorized)
		slog.Error("share handler - CreateByToken() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	var req reqCreateByToken
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "bad request", http.StatusBadRequest)
		slog.Warn("share handler - CreateByToken() = bad json body", "request_id", reqId, "error", err)
		return
	}

	if h.validate != nil {
		if err := h.validate.Struct(req); err != nil {
			httpx.SendError(w, httpx.VALIDATION_FAILED, "bad request", http.StatusUnprocessableEntity)
			slog.Warn("share handler - CreateByToken() = struct validation failed", "request_id", reqId, "error", err)
			return
		}
	}

	if !req.ExpireAt.After(time.Now()) {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "expiry must be in the future", http.StatusUnprocessableEntity)
		slog.Warn("share handler - CreateByToken() = expiry in past", "request_id", reqId)
		return
	}

	token, err := h.srv.CreateByToken(r.Context(), id, req.GifKey, req.Email, req.ExpireAt)
	switch {
	case err == nil:
	case token != "" && errors.Is(err, apperr.ErrMessageQueueFailed):
		// The link exists; only the notification failed. The owner gets the
		// token and can pass it on.
		slog.Error("share handler - CreateByToken() = notification not queued", "request_id", reqId, "err", err)
	default:
		sendServiceError(w, err)
		slog.Error("share handler - CreateByToken()", "request_id", reqId, "err", err)
		return
	}

	privateResponse(w)
	w.Header().Set("Location", "/v1/s/"+token)

	httpx.SendJson(w, map[string]string{
		"token": token,
	}, http.StatusCreated)
}

func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	id := httpx.GetUserId(r.Context())
	if id == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, account.AUTH_INVALID_CREDENTIALS, "unauthenticated", http.StatusUnauthorized)
		slog.Error("share handler - Delete() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	key := r.PathValue("key")
	if key == "" {
		httpx.SendError(w, httpx.BAD_REQUEST, "gif key is missing", http.StatusBadRequest)
		slog.Warn("share handler - Delete() = gif key missing", "request_id", reqId, "error", "gif key not found")
		return
	}

	shareWithId := r.PathValue("shareWithId")
	if shareWithId == "" {
		httpx.SendError(w, httpx.BAD_REQUEST, "share id is missing", http.StatusBadRequest)
		slog.Warn("share handler - Delete() = share id missing", "request_id", reqId, "error", "shared user id not found")
		return
	}

	if err := h.srv.Delete(r.Context(), id, key, shareWithId); err != nil {
		sendServiceError(w, err)
		slog.Error("share handler - Delete()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, map[string]string{
		"msg": "share deleted",
	}, http.StatusOK)
}

func (h *Handler) DownloadByToken(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	privateResponse(w)
	token, ok := tokenParam(w, r, "DownloadByToken")
	if !ok {
		return
	}

	url, err := h.srv.DownloadByToken(r.Context(), token)
	if err != nil {
		sendServiceError(w, err)
		slog.Error("share handler - DownloadByToken()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, map[string]string{"download_url": url}, http.StatusOK)
}

// maxTokenLen bounds a share token (a UUID, 36 chars) before it is hashed.
const maxTokenLen = 64

// sendServiceError maps a share service error to a response.
func sendServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalidExpiry), errors.Is(err, ErrSelfShare):
		httpx.SendError(w, httpx.VALIDATION_FAILED, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, account.ErrUserNotFound):
		httpx.SendError(w, account.AUTH_USER_NOT_FOUND, "recipient not found", http.StatusNotFound)
	case errors.Is(err, media.ErrGifNotFound):
		httpx.SendError(w, media.GIF_NOT_FOUND, "gif not found", http.StatusNotFound)
	case errors.Is(err, media.ErrGifOwnerMismatch):
		httpx.SendError(w, media.GIF_FORBIDDEN, "forbidden", http.StatusForbidden)
	case errors.Is(err, ErrNotAuthorized):
		httpx.SendError(w, SHARE_FORBIDDEN, "forbidden", http.StatusForbidden)
	case errors.Is(err, ErrNotFound), errors.Is(err, sql.ErrNoRows):
		httpx.SendError(w, SHARE_NOT_FOUND, "share not found or expired", http.StatusNotFound)
	default:
		httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
	}
}

// privateResponse marks a response addressed by a secret token: never
// cached, and the token-bearing URL never leaks through Referer.
func privateResponse(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store, private")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	id := httpx.GetUserId(r.Context())
	if id == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, account.AUTH_INVALID_CREDENTIALS, "unauthenticated", http.StatusUnauthorized)
		slog.Error("share handler - Get() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	gifs, err := h.srv.Get(r.Context(), id)
	if err != nil {
		httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		slog.Error("share handler - Get()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, gifs, http.StatusOK)
}

// publicShare is what anyone holding the link sees. Media is reached through
// /s/{token}/gif and /s/{token}/thumbnail, never by storage key.
type publicShare struct {
	Name         string     `json:"name"`
	Url          string     `json:"url"`
	ThumbnailUrl string     `json:"thumbnail_url,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at"`
	CreatedAt    time.Time  `json:"created_at"`
}

func tokenParam(w http.ResponseWriter, r *http.Request, op string) (string, bool) {
	token := r.PathValue("token")
	if token == "" || len(token) > maxTokenLen {
		httpx.SendError(w, httpx.BAD_REQUEST, "invalid token", http.StatusBadRequest)
		slog.Warn("share handler - "+op+"() = invalid token", "request_id", httpx.GetRequestID(r.Context()))
		return "", false
	}
	return token, true
}

func (h *Handler) GetByToken(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	privateResponse(w)
	token, ok := tokenParam(w, r, "GetByToken")
	if !ok {
		return
	}

	resp, err := h.srv.GetByToken(r.Context(), token)
	if err != nil {
		sendServiceError(w, err)
		slog.Error("share handler - GetByToken()", "request_id", reqId, "err", err)
		return
	}

	base := "/v1/s/" + url.PathEscape(token)
	out := publicShare{
		Name:      resp.Name,
		Url:       base + "/gif",
		ExpiresAt: resp.ExpiresAt,
		CreatedAt: resp.CreatedAt,
	}
	if resp.ThumbnailUrl != "" {
		out.ThumbnailUrl = base + "/thumbnail"
	}
	httpx.SendJson(w, out, http.StatusOK)
}

// MediaByToken redirects to a short-lived URL for the shared GIF or its
// thumbnail.
func (h *Handler) MediaByToken(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reqId := httpx.GetRequestID(r.Context())
		privateResponse(w)
		token, ok := tokenParam(w, r, "MediaByToken")
		if !ok {
			return
		}
		u, err := h.srv.MediaURLByToken(r.Context(), token, kind)
		if err != nil {
			sendServiceError(w, err)
			slog.Error("share handler - MediaByToken()", "request_id", reqId, "kind", kind, "err", err)
			return
		}
		http.Redirect(w, r, u, http.StatusFound)
	}
}
