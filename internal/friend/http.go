package friend

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/labib0x9/ffgif/internal/httpx"

	"github.com/labib0x9/ffgif/internal/account"

	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
)

type Handler struct {
	srv         Service
	middlewares *httpx.Middlewares
	validate    *validator.Validate
}

func NewHandler(srv Service, middlewares *httpx.Middlewares, validate *validator.Validate) *Handler {
	return &Handler{srv: srv, middlewares: middlewares, validate: validate}
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux, manager *httpx.Manager) {
	mux.Handle(
		"POST /v1/friends/requests",
		manager.With(
			http.HandlerFunc(h.SendRequest),
			h.middlewares.Auth,
		),
	)

	mux.Handle(
		"GET /v1/friends/requests",
		manager.With(
			http.HandlerFunc(h.ListPendingIncoming),
			h.middlewares.Auth,
		),
	)

	mux.Handle(
		"PATCH /v1/friends/requests/{id}",
		manager.With(
			http.HandlerFunc(h.Accept),
			h.middlewares.Auth,
		),
	)

	mux.Handle(
		"DELETE /v1/friends/requests/{id}",
		manager.With(
			http.HandlerFunc(h.Reject),
			h.middlewares.Auth,
		),
	)

	mux.Handle(
		"GET /v1/friends",
		manager.With(
			http.HandlerFunc(h.ListFriends),
			h.middlewares.Auth,
		),
	)

	mux.Handle(
		"DELETE /v1/friends/{id}",
		manager.With(
			http.HandlerFunc(h.Remove),
			h.middlewares.Auth,
		),
	)
}

// idParam reads the {id} path value and requires a UUID, so malformed ids
// get 400 instead of a database error.
func idParam(w http.ResponseWriter, r *http.Request, op string) (string, bool) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "invalid friendship id", http.StatusBadRequest)
		slog.Warn("friend handler - "+op+"() = invalid id", "request_id", httpx.GetRequestID(r.Context()))
		return "", false
	}
	return id, true
}

func sendServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrCannotFriendSelf):
		httpx.SendError(w, httpx.VALIDATION_FAILED, "cannot send a friend request to yourself", http.StatusUnprocessableEntity)
	case errors.Is(err, ErrAlreadyExists):
		httpx.SendError(w, "FRIENDSHIP_ALREADY_EXISTS", "friendship already exists", http.StatusConflict)
	case errors.Is(err, ErrNotFound):
		httpx.SendError(w, "FRIENDSHIP_NOT_FOUND", "not found", http.StatusNotFound)
	case errors.Is(err, ErrNotAuthorized):
		httpx.SendError(w, "FRIENDSHIP_FORBIDDEN", "forbidden", http.StatusForbidden)
	default:
		httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
	}
}

type reqSendRequest struct {
	AddresseeID string `json:"addressee_id" validate:"required,uuid4"`
}

func (h *Handler) SendRequest(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	userId := httpx.GetUserId(r.Context())
	if userId == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, account.AUTH_INVALID_CREDENTIALS, "unauthenticated", http.StatusUnauthorized)
		slog.Error("friend handler - SendRequest() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	var req reqSendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "bad request", http.StatusBadRequest)
		slog.Warn("friend handler - SendRequest() = bad json body", "request_id", reqId, "error", err)
		return
	}

	if err := h.validate.Struct(req); err != nil {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "field required", http.StatusUnprocessableEntity)
		slog.Warn("friend handler - SendRequest() = struct validation failed", "request_id", reqId, "error", err)
		return
	}

	f, err := h.srv.SendRequest(r.Context(), userId, req.AddresseeID)
	if err != nil {
		sendServiceError(w, err)
		slog.Error("friend handler - SendRequest()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, f, http.StatusCreated)
}

func (h *Handler) Accept(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	userId := httpx.GetUserId(r.Context())
	if userId == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, account.AUTH_INVALID_CREDENTIALS, "unauthenticated", http.StatusUnauthorized)
		slog.Error("friend handler - Accept() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	id, ok := idParam(w, r, "Accept")
	if !ok {
		return
	}

	f, err := h.srv.Accept(r.Context(), id, userId)
	if err != nil {
		sendServiceError(w, err)
		slog.Error("friend handler - Accept()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, f, http.StatusOK)
}

func (h *Handler) Reject(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	userId := httpx.GetUserId(r.Context())
	if userId == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, account.AUTH_INVALID_CREDENTIALS, "unauthenticated", http.StatusUnauthorized)
		slog.Error("friend handler - Reject() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	id, ok := idParam(w, r, "Reject")
	if !ok {
		return
	}

	if err := h.srv.Reject(r.Context(), id, userId); err != nil {
		sendServiceError(w, err)
		slog.Error("friend handler - Reject()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, map[string]string{
		"msg": "rejected",
	}, http.StatusOK)
}

func (h *Handler) Remove(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	userId := httpx.GetUserId(r.Context())
	if userId == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, account.AUTH_INVALID_CREDENTIALS, "unauthenticated", http.StatusUnauthorized)
		slog.Error("friend handler - Remove() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	id, ok := idParam(w, r, "Remove")
	if !ok {
		return
	}

	if err := h.srv.Remove(r.Context(), id, userId); err != nil {
		sendServiceError(w, err)
		slog.Error("friend handler - Remove()", "request_id", reqId, "err", err)
		return
	}

	httpx.SendJson(w, map[string]string{
		"msg": "removed",
	}, http.StatusOK)
}

func (h *Handler) ListFriends(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	userId := httpx.GetUserId(r.Context())
	if userId == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, account.AUTH_INVALID_CREDENTIALS, "unauthenticated", http.StatusUnauthorized)
		slog.Error("friend handler - ListFriends() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	results, err := h.srv.ListFriends(r.Context(), userId)
	if err != nil {
		httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		slog.Error("friend handler - ListFriends()", "request_id", reqId, "err", err)
		return
	}

	if results == nil {
		results = []FriendResponse{}
	}
	httpx.SendJson(w, results, http.StatusOK)
}

func (h *Handler) ListPendingIncoming(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	userId := httpx.GetUserId(r.Context())
	if userId == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token", error_description="user id not found"`)
		httpx.SendError(w, account.AUTH_INVALID_CREDENTIALS, "unauthenticated", http.StatusUnauthorized)
		slog.Error("friend handler - ListPendingIncoming() = user_id not found", "request_id", reqId, "err", "user_id not found")
		return
	}

	results, err := h.srv.ListPendingIncoming(r.Context(), userId)
	if err != nil {
		httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
		slog.Error("friend handler - ListPendingIncoming()", "request_id", reqId, "err", err)
		return
	}

	if results == nil {
		results = []FriendResponse{}
	}
	httpx.SendJson(w, results, http.StatusOK)
}
