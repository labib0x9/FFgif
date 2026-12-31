package account

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/labib0x9/ffgif/internal/apperr"

	"github.com/labib0x9/ffgif/internal/httpx"

	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
)

type UserHandler struct {
	srv         UserService
	middlewares *httpx.Middlewares
	validate    *validator.Validate
}

func NewUserHandler(
	srv UserService,
	middlewares *httpx.Middlewares,
	validate *validator.Validate,
) *UserHandler {
	return &UserHandler{
		srv:         srv,
		middlewares: middlewares,
		validate:    validate,
	}
}

func (h *UserHandler) RegisterRoutes(mux *http.ServeMux, manager *httpx.Manager) {
	mux.Handle(
		"GET /v1/users/me/profile",
		manager.With(
			http.HandlerFunc(h.GetProfile),
			h.middlewares.Auth,
		),
	)

	mux.Handle(
		"GET /v1/users/{userId}/profile",
		manager.With(
			http.HandlerFunc(h.GetProfileByID),
			h.middlewares.Auth,
		),
	)

	mux.Handle(
		"GET /v1/users/me/quota",
		manager.With(
			http.HandlerFunc(h.GetQuota),
			h.middlewares.Auth,
		),
	)

	mux.Handle(
		"PATCH /v1/users/me/profile",
		manager.With(
			http.HandlerFunc(h.UpdateProfile),
			h.middlewares.Auth,
		),
	)

	mux.Handle(
		"PATCH /v1/users/me/change-password",
		manager.With(
			http.HandlerFunc(h.ChangePassword),
			h.middlewares.Auth,
		),
	)

	mux.Handle(
		"DELETE /v1/users/me",
		manager.With(
			http.HandlerFunc(h.DeleteUser),
			h.middlewares.Auth,
		),
	)
}

type reqChangePassword struct {
	// The current password is only checked, so any stored password
	// (including older, weaker ones) can be entered.
	CurrentPassword string `json:"current_password" validate:"required,max=128"`
	// Same policy as signup: bcrypt reads at most 72 bytes.
	Password        string `json:"password" validate:"required,min=8,max=72,containsany=!@#$%^&*"`
	ConfirmPassword string `json:"confirm_password" validate:"eqfield=Password"`
}

func (h *UserHandler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	id := httpx.GetUserId(r.Context())
	if id == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, AUTH_INVALID_CREDENTIALS, "user id not found", http.StatusUnauthorized)
		slog.Error("user handler - ChangePassword() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	var req reqChangePassword
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "Bad request", http.StatusBadRequest)
		slog.Warn("user handler - ChangePassword() = bad json body", "request_id", reqId, "error", err)
		return
	}

	if err := h.validate.Struct(req); err != nil {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "field required", http.StatusUnprocessableEntity)
		slog.Warn("user handler - ChangePassword() = struct validation failed", "request_id", reqId, "error", err)
		return
	}

	if err := h.srv.ChangePassword(r.Context(), id, req.CurrentPassword, req.Password, req.ConfirmPassword); err != nil {
		switch {
		case errors.Is(err, ErrUserNotFound):
			httpx.SendError(w, AUTH_USER_NOT_FOUND, "user not found", http.StatusNotFound)
		case errors.Is(err, apperr.ErrPasswordMismatched):
			httpx.SendError(w, httpx.VALIDATION_FAILED, "password not matched", http.StatusUnprocessableEntity)
		case errors.Is(err, apperr.ErrPasswordUnchanged):
			httpx.SendError(w, httpx.VALIDATION_FAILED, "new password must differ from the current one", http.StatusUnprocessableEntity)
		case errors.Is(err, ErrInvalidCredential):
			w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="invalid credentials"`)
			httpx.SendError(w, AUTH_INVALID_CREDENTIALS, "forbidden", http.StatusUnauthorized)
		default:
			httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		}
		slog.Error("user handler - ChangePassword()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, "changed", http.StatusOK)
}

type reqDeletePassword struct {
	// Only checked against the stored hash, so no policy beyond a bound.
	Password string `json:"password" validate:"required,max=128"`
}

func (h *UserHandler) DeleteUser(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	id := httpx.GetUserId(r.Context())
	if id == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, AUTH_INVALID_CREDENTIALS, "user id not found", http.StatusUnauthorized)
		slog.Error("user handler - DeleteUser() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	var req reqDeletePassword
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "Bad request", http.StatusBadRequest)
		slog.Warn("user handler - DeleteUser() = bad json body", "request_id", reqId, "error", err)
		return
	}

	if err := h.validate.Struct(req); err != nil {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "field required", http.StatusUnprocessableEntity)
		slog.Warn("user handler - DeleteUser() = struct validation failed", "request_id", reqId, "error", err)
		return
	}

	if err := h.srv.DeleteUser(r.Context(), id, req.Password); err != nil {
		switch {
		case errors.Is(err, ErrUserNotFound):
			httpx.SendError(w, AUTH_USER_NOT_FOUND, "user not found", http.StatusNotFound)
		case errors.Is(err, ErrInvalidCredential):
			w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="invalid credentials"`)
			httpx.SendError(w, AUTH_INVALID_CREDENTIALS, "invalid credentials", http.StatusUnauthorized)
		default:
			httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		}
		slog.Error("user handler - DeleteUser()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, map[string]string{
		"msg": "user deleted",
	}, http.StatusOK)
}

func (h *UserHandler) GetProfile(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	id := httpx.GetUserId(r.Context())
	if id == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, AUTH_INVALID_CREDENTIALS, "user id not found", http.StatusUnauthorized)
		slog.Error("user handler - GetProfile() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}
	found, err := h.srv.GetProfile(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, ErrUserNotFound):
			httpx.SendError(w, AUTH_USER_NOT_FOUND, "user not found", http.StatusNotFound)
		default:
			httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		}
		slog.Error("user handler - GetProfile()", "request_id", reqId, "err", err)
		return
	}

	etag := fmt.Sprintf(`"%s"`, found.UpdatedAt.Format(time.RFC3339Nano))
	w.Header().Set("ETag", etag)

	httpx.SendJson(w, found, http.StatusOK)
}

// publicProfile is what any signed-in user may see about another user.
type publicProfile struct {
	ProfilePic string `json:"avatar_url"`
	Username   string `json:"username"`
	Fullname   string `json:"fullname"`
}

func (h *UserHandler) GetProfileByID(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	targetID := r.PathValue("userId")
	if targetID == "" || targetID == "me" || targetID == httpx.GetUserId(r.Context()) {
		h.GetProfile(w, r)
		return
	}
	if _, err := uuid.Parse(targetID); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "invalid user id", http.StatusBadRequest)
		return
	}

	found, err := h.srv.GetProfile(r.Context(), targetID)
	if err != nil {
		switch {
		case errors.Is(err, ErrUserNotFound):
			httpx.SendError(w, AUTH_USER_NOT_FOUND, "user not found", http.StatusNotFound)
		default:
			httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		}
		slog.Error("user handler - GetProfileByID()", "request_id", reqId, "err", err)
		return
	}
	httpx.SendJson(w, publicProfile{ProfilePic: found.ProfilePic, Username: found.Username, Fullname: found.Fullname}, http.StatusOK)
}

func (h *UserHandler) GetQuota(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	id := httpx.GetUserId(r.Context())
	if id == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, AUTH_INVALID_CREDENTIALS, "user id not found", http.StatusUnauthorized)
		slog.Error("user handler - GetQuota() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}
	quota, err := h.srv.GetQuota(r.Context(), id)
	if err != nil {
		httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		slog.Error("user handler - GetQuota()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, quota, http.StatusOK)
}

func (h *UserHandler) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	var req ProfileUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "Bad request", http.StatusBadRequest)
		slog.Warn("user handler - UpdateProfile() = bad json body", "request_id", reqId, "error", err)
		return
	}

	if err := h.validate.Struct(req); err != nil {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "field required", http.StatusUnprocessableEntity)
		slog.Warn("user handler - UpdateProfile() = struct validation failed", "request_id", reqId, "error", err)
		return
	}

	id := httpx.GetUserId(r.Context())
	if id == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, AUTH_INVALID_CREDENTIALS, "user id not found", http.StatusUnauthorized)
		slog.Error("user handler - UpdateProfile() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	ifMatch := httpx.IfMatch(r.Header.Get("If-Match"))
	if ifMatch == "" {
		httpx.SendError(w, httpx.PRECONDITION_FAILED, "If-Match header is empty", http.StatusPreconditionFailed)
		slog.Warn("user handler - Update() = update condition required", "request_id", reqId, "error", "empty If-Match header")
		return
	}

	updated, err := h.srv.UpdateProfile(r.Context(), req, id, ifMatch)
	if err != nil {
		switch {
		case errors.Is(err, apperr.ErrETagMismatch):
			httpx.SendError(w, httpx.PRECONDITION_FAILED, "etag not matched", http.StatusPreconditionFailed)
		default:
			httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		}
		slog.Error("user handler - UpdateProfile()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, updated, http.StatusOK)
}
