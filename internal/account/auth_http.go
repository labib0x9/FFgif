package account

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode"

	"github.com/labib0x9/ffgif/internal/apperr"

	"github.com/labib0x9/ffgif/internal/httpx"

	"github.com/go-playground/validator/v10"
)

type AuthHandler struct {
	srv         AuthService
	middlewares *httpx.Middlewares
	validate    *validator.Validate
}

func NewAuthHandler(
	srv AuthService,
	middlewares *httpx.Middlewares,
	validate *validator.Validate,
) *AuthHandler {
	return &AuthHandler{
		middlewares: middlewares,
		validate:    validate,
		srv:         srv,
	}
}

func (h *AuthHandler) RegisterRoutes(
	mux *http.ServeMux,
	manager *httpx.Manager,
) {
	m := h.middlewares
	body := httpx.MaxBody(16 << 10)

	// Credential and mail-sending routes get strict per-IP and per-email
	// limits on top of the global one.
	mux.Handle("POST /v1/auth/signup", manager.With(http.HandlerFunc(h.Signup), body, m.AuthLimitIP, m.AuthLimitEmail))
	mux.Handle("GET /v1/auth/verify", manager.With(http.HandlerFunc(h.Verify), m.AuthLimitIP))
	mux.Handle("POST /v1/auth/verify/resend", manager.With(http.HandlerFunc(h.ResendVerify), body, m.AuthLimitIP, m.AuthLimitEmail))
	mux.Handle("POST /v1/auth/login", manager.With(http.HandlerFunc(h.Login), body, m.AuthLimitIP, m.AuthLimitEmail))
	mux.Handle("POST /v1/auth/forgot-password", manager.With(http.HandlerFunc(h.ForgotPassword), body, m.AuthLimitIP, m.AuthLimitEmail))
	mux.Handle("POST /v1/auth/reset", manager.With(http.HandlerFunc(h.ResetPasswordPost), httpx.NoStore, body, m.AuthLimitIP))
	mux.Handle("GET /v1/auth/reset", manager.With(http.HandlerFunc(h.ResetPasswordGet), httpx.NoStore, m.AuthLimitIP))
	mux.Handle("POST /v1/auth/logout", manager.With(http.HandlerFunc(h.Logout), m.Auth))
}

type reqForgot struct {
	Email string `json:"email" validate:"required,email,max=50"`
}

func (h *AuthHandler) ForgotPassword(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	var req reqForgot
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "Bad request", http.StatusBadRequest)
		slog.Warn("auth handler - ForgotPassword() = bad json body", "request_id", reqId, "error", err)
		return
	}

	if err := h.validate.Struct(req); err != nil {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "field required", http.StatusUnprocessableEntity)
		slog.Warn("auth handler - ForgotPassword() = struct validation failed", "request_id", reqId, "error", err)
		return
	}

	// The answer is the same whether the address is unknown, unverified or
	// fine, so this endpoint cannot be used to probe for accounts.
	err := h.srv.ForgotPassword(r.Context(), req.Email)
	switch {
	case err == nil:
	case errors.Is(err, ErrUserNotFound), errors.Is(err, ErrUserNotVerified):
		slog.Info("auth handler - ForgotPassword() = no mail sent", "request_id", reqId, "reason", err)
	case errors.Is(err, apperr.ErrMessageQueueFailed):
		slog.Error("auth handler - ForgotPassword() = mail not queued", "request_id", reqId, "error", err)
	default:
		httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		slog.Error("auth handler - ForgotPassword() = service failed", "request_id", reqId, "error", err)
		return
	}

	httpx.SendJson(w, map[string]string{
		"msg": "check mail",
	}, http.StatusAccepted)
}

type reqLogin struct {
	Email    string `json:"email" validate:"required,email,max=50"`
	Password string `json:"password" validate:"required,max=128"`
}

func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	var req reqLogin
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "Bad request", http.StatusBadRequest)
		slog.Warn("auth handler - Login() = bad json body", "request_id", reqId, "error", err)
		return
	}

	if err := h.validate.Struct(req); err != nil {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "Bad request", http.StatusUnprocessableEntity)
		slog.Warn("auth handler - Login() = struct validation failed", "request_id", reqId, "error", err)
		return
	}

	result, err := h.srv.Login(r.Context(), req.Email, req.Password)
	if err != nil {
		switch {
		case errors.Is(err, ErrUserNotVerified):
			httpx.SendError(w, AUTH_USER_NOT_VERIFIED, "not verified", http.StatusForbidden)
		case errors.Is(err, ErrInvalidCredential):
			w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="invalid credentials"`)
			httpx.SendError(w, AUTH_INVALID_CREDENTIALS, "invalid credentials", http.StatusUnauthorized)
		default:
			httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		}
		slog.Error("auth handler - Login()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, map[string]any{
		"token": result.Token,
		"id":    result.Id,
	}, http.StatusOK)
}

func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	jwt, ok := httpx.GetAuthorizationHeader(r.Context())
	if !ok {
		httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		slog.Error("auth handler - Logout() = failed to get authorization header", "request_id", reqId, "err", "auth header missing")
		return
	}

	claims, ok := httpx.GetClaims(r.Context())
	if !ok {
		httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		slog.Error("auth handler - Logout() = failed to get claims", "request_id", reqId, "err", "claims missing")
		return
	}

	err := h.srv.Logout(r.Context(), jwt, claims)
	if err != nil {
		switch {
		default:
			httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		}
		slog.Error("auth handler - Logout()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, "logout", http.StatusOK)
}

// maxTokenLen bounds verification and reset tokens (UUIDs, 36 chars) before
// they are hashed and looked up.
const maxTokenLen = 64

// StrongEnough applies the rules struct tags cannot express: at least 8
// characters that are not whitespace.
func StrongEnough(pw string) bool {
	n := 0
	for _, r := range pw {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n >= 8 && strings.TrimSpace(pw) != ""
}

type resendRequest struct {
	Email string `json:"email" validate:"required,email,max=50"`
}

func (h *AuthHandler) ResendVerify(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	var req resendRequest
	decoder := json.NewDecoder(r.Body)

	if err := decoder.Decode(&req); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "Bad request", http.StatusBadRequest)
		slog.Warn("auth handler - ResendVerify() = bad json body", "request_id", reqId, "error", err)
		return
	}

	if err := h.validate.Struct(req); err != nil {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "field required", http.StatusUnprocessableEntity)
		slog.Warn("auth handler - ResendVerify() = struct validation failed", "request_id", reqId, "error", err)
		return
	}

	// Same answer for unknown, already-verified and unverified addresses, so
	// this endpoint cannot be used to probe for accounts.
	err := h.srv.ResendVerify(r.Context(), req.Email)
	switch {
	case err == nil:
	case errors.Is(err, ErrUserNotFound), errors.Is(err, ErrUserAlreadyVerified):
		slog.Info("auth handler - ResendVerify() = no mail sent", "request_id", reqId, "reason", err)
	case errors.Is(err, apperr.ErrMessageQueueFailed):
		slog.Error("auth handler - ResendVerify() = mail not queued", "request_id", reqId, "err", err)
	default:
		httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		slog.Error("auth handler - ResendVerify()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, map[string]string{
		"msg": "check mail",
	}, http.StatusAccepted)
}

type reqReset struct {
	Token           string `json:"token" validate:"required,max=64"`
	Password        string `json:"password" validate:"required,min=8,max=72,containsany=!@#$%^&*"`
	ConfirmPassword string `json:"confirm_password" validate:"eqfield=Password"`
}

func (h *AuthHandler) ResetPasswordGet(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	w.Header().Set("Cache-Control", "no-store, private")
	token := r.URL.Query().Get("token")
	if token == "" || len(token) > maxTokenLen {
		slog.Warn("auth handler - ResetPasswordGet() = token query param missing", "request_id", reqId, "error", "token not found")
		httpx.SendError(w, httpx.BAD_REQUEST, "Bad request", http.StatusBadRequest)
		return
	}

	token, err := h.srv.ResetPasswordGet(r.Context(), token)
	if err != nil {
		slog.Error("auth handler - ResetPasswordGet()", "request_id", reqId, "err", err)
		httpx.SendError(w, AUTH_RESET_TOKEN_INVALID, "expired or invalid token", http.StatusGone)
		return
	}

	httpx.SendJson(w, map[string]any{
		"token": token,
	}, http.StatusOK)
}

func (h *AuthHandler) ResetPasswordPost(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	var req reqReset
	decoder := json.NewDecoder(r.Body)

	if err := decoder.Decode(&req); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "Bad request", http.StatusBadRequest)
		slog.Warn("auth handler - ResetPasswordPost() = bad json body", "request_id", reqId, "error", err)
		return
	}

	if err := h.validate.Struct(req); err != nil || !StrongEnough(req.Password) {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "field required", http.StatusUnprocessableEntity)
		slog.Warn("auth handler - ResetPasswordPost() = struct validation failed", "request_id", reqId, "error", err)
		return
	}

	err := h.srv.ResetPasswordPost(r.Context(), req.Token, req.Password, req.ConfirmPassword)
	if err != nil && !errors.Is(err, apperr.ErrMessageQueueFailed) {
		switch {
		case errors.Is(err, apperr.ErrPasswordMismatched):
			httpx.SendError(w, httpx.VALIDATION_FAILED, "passwords do not match", http.StatusUnprocessableEntity)
		case errors.Is(err, ErrReseterTokenFatchFailed):
			httpx.SendError(w, AUTH_RESET_TOKEN_INVALID, "invalid or expired token", http.StatusGone)
		default:
			httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		}
		slog.Error("auth handler - ResetPasswordPost()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, "ok", http.StatusOK)
}

type reqSignup struct {
	Username        string `json:"username" validate:"required,min=4,max=20,alphanum"`
	Fullname        string `json:"fullname" validate:"required,min=4,max=100"`
	Email           string `json:"email" validate:"required,email,max=50"`
	Password        string `json:"password" validate:"required,min=8,max=72,containsany=!@#$%^&*"`
	ConfirmPassword string `json:"confirm_password" validate:"eqfield=Password"`
}

func (h *AuthHandler) Signup(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	var req reqSignup
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&req); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "Bad request", http.StatusBadRequest)
		slog.Warn("auth handler - Signup() = bad json body", "request_id", reqId, "error", err)
		return
	}

	if err := h.validate.Struct(req); err != nil || !StrongEnough(req.Password) {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "field required", http.StatusUnprocessableEntity)
		slog.Warn("auth handler - Signup() = struct validation failed", "request_id", reqId, "error", err)
		return
	}

	res, err := h.srv.Signup(r.Context(), req.Email, req.Username, req.Fullname, req.Password)
	if err != nil && !errors.Is(err, apperr.ErrMessageQueueFailed) {
		switch {
		case errors.Is(err, ErrUserExists):
			httpx.SendError(w, AUTH_USER_EXISTS, "email exists", http.StatusConflict)
		default:
			httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		}
		slog.Error("auth handler - Signup()", "request_id", reqId, "err", err)
		return
	}

	if err != nil {
		// The account exists; only the mail failed. The user can ask for it
		// again with /auth/verify/resend.
		slog.Error("auth handler - Signup() = verification mail not queued", "request_id", reqId, "err", err)
	}

	if res != nil {
		w.Header().Set("Location", "/v1/users/"+res.Id.String())
	}

	httpx.SendJson(w, "user created", http.StatusCreated)
}

func (h *AuthHandler) Verify(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	token := r.URL.Query().Get("token")
	if token == "" || len(token) > maxTokenLen {
		slog.Warn("auth handler - Verify() = token query param missing", "request_id", reqId, "error", "token is empty")
		httpx.SendError(w, httpx.BAD_REQUEST, "token is empty", http.StatusBadRequest)
		return
	}

	if err := h.srv.Verify(r.Context(), token); err != nil {
		switch {
		case errors.Is(err, ErrInvalidToken):
			httpx.SendError(w, AUTH_VERIFY_TOKEN_INVALID, "token expired or invalid", http.StatusGone)
		default:
			httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		}
		slog.Error("auth handler - Verify()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, "account verified", http.StatusOK)
}
