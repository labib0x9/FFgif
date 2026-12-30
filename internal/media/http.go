package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/labib0x9/ffgif/internal/apperr"

	"github.com/labib0x9/ffgif/internal/httpx"

	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"github.com/labib0x9/ffgif/internal/account"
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
	auth := h.middlewares.Auth
	body := httpx.MaxBody(16 << 10)
	route := func(pattern string, fn http.HandlerFunc, mws ...httpx.Middleware) {
		mux.Handle(pattern, manager.With(fn, append([]httpx.Middleware{auth}, mws...)...))
	}

	// Literal segments ("recents") take precedence over {key} in ServeMux.
	route("GET /v1/gifs/me", h.GetGifs)
	route("GET /v1/gifs/me/recents", h.GetRecents)
	route("GET /v1/gifs/user/{userId}", h.GetGifsByUserID)
	route("GET /v1/gifs/me/{key}", h.GetByKey)
	route("GET /v1/gifs/me/{key}/download", h.Download)
	route("GET /v1/gifs/me/{key}/thumbnail", h.GetGifThumbnail)
	route("GET /v1/gifs/me/{key}/media", h.GetGifMedia)
	route("PATCH /v1/gifs/me/{key}", h.Update, body)
	route("DELETE /v1/gifs/me/{key}", h.Delete)
	route("POST /v1/gifs/me/recents/{key}/save", h.Save)

	route("GET /v1/uploads/{key}/status", h.Status)
	route("GET /v1/uploads/{key}/stream", h.Stream)
	route("GET /v1/uploads/last", h.LastVideo)
	route("POST /v1/uploads", h.Upload, body)

	route("GET /v1/jobs/{jobId}/status", h.ConversionStatus)
	route("POST /v1/jobs", h.Convert, body)
}

// requireUser returns the authenticated user id, or answers 401.
func requireUser(w http.ResponseWriter, r *http.Request, op string) (string, bool) {
	id := httpx.GetUserId(r.Context())
	if id == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ffgif", error="invalid_token"`)
		httpx.SendError(w, account.AUTH_INVALID_CREDENTIALS, "unauthenticated", http.StatusUnauthorized)
		slog.Warn("media handler - "+op+"() = no user in context", "request_id", httpx.GetRequestID(r.Context()))
		return "", false
	}
	return id, true
}

// keyParam reads the {key} path value and requires a plain object key.
func keyParam(w http.ResponseWriter, r *http.Request, op string) (string, bool) {
	key := r.PathValue("key")
	if !ValidObjectKey(key) {
		httpx.SendError(w, httpx.BAD_REQUEST, "invalid key", http.StatusBadRequest)
		slog.Warn("media handler - "+op+"() = invalid key", "request_id", httpx.GetRequestID(r.Context()))
		return "", false
	}
	return key, true
}

// decodeJSON decodes exactly one JSON object; trailing data is an error.
// An over-limit body (MaxBody) is answered with 413.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any, op string) bool {
	dec := json.NewDecoder(r.Body)
	err := dec.Decode(v)
	if err == nil {
		if _, extra := dec.Token(); extra != io.EOF {
			err = errors.New("trailing data after JSON object")
		}
	}
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			httpx.SendError(w, httpx.PAYLOAD_TOO_LARGE, "request body too large", http.StatusRequestEntityTooLarge)
		} else {
			httpx.SendError(w, httpx.BAD_REQUEST, "bad request", http.StatusBadRequest)
		}
		slog.Warn("media handler - "+op+"() = bad json body", "request_id", httpx.GetRequestID(r.Context()), "error", err)
		return false
	}
	return true
}

// queryInt parses an optional positive integer query parameter strictly:
// "3-2" or "1280/2" are 400, not silently the default.
func queryInt(r *http.Request, name string, def int) (int, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

var statusFilters = map[string]bool{"all": true, "public": true, "private": true}

// listParams parses status, page and limit for a gallery listing.
func listParams(w http.ResponseWriter, r *http.Request, op string) (filter string, page, limit int, ok bool) {
	filter = r.URL.Query().Get("status")
	if filter == "" {
		filter = "all"
	}
	page, okPage := queryInt(r, "page", 1)
	limit, okLimit := queryInt(r, "limit", 20)
	if !statusFilters[filter] || !okPage || !okLimit {
		httpx.SendError(w, httpx.BAD_REQUEST, "invalid status, page or limit", http.StatusBadRequest)
		slog.Warn("media handler - "+op+"() = bad query", "request_id", httpx.GetRequestID(r.Context()))
		return "", 0, 0, false
	}
	return filter, page, min(limit, MaxPageLimit), true
}

// validFilename accepts a plain file name: no path parts, no control
// characters, bounded length.
func validFilename(name string) bool {
	if name == "" || len(name) > 255 || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return false
	}
	for _, c := range name {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

// sendServiceError maps a media service error to a response.
func sendServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrGifNotFound), errors.Is(err, ErrThumbnailNotFound):
		httpx.SendError(w, GIF_NOT_FOUND, "not found", http.StatusNotFound)
	case errors.Is(err, ErrJobNotFound):
		httpx.SendError(w, JOB_NOT_FOUND, "job not found", http.StatusNotFound)
	case errors.Is(err, ErrLastVideoNotFound):
		httpx.SendError(w, GIF_NOT_FOUND, "video not found", http.StatusNotFound)
	case errors.Is(err, ErrGifOwnerMismatch):
		httpx.SendError(w, GIF_FORBIDDEN, "forbidden", http.StatusForbidden)
	case errors.Is(err, account.ErrQuotaExceeded):
		httpx.SendError(w, httpx.FORBIDDEN, "quota exceeded", http.StatusForbidden)
	case errors.Is(err, ErrUploadTooLarge):
		httpx.SendError(w, httpx.PAYLOAD_TOO_LARGE, err.Error(), http.StatusRequestEntityTooLarge)
	case errors.Is(err, ErrInvalidExt), errors.Is(err, ErrInvalidClip), errors.Is(err, ErrEmptyKey):
		httpx.SendError(w, httpx.VALIDATION_FAILED, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, ErrETagValidationFailed):
		httpx.SendError(w, httpx.PRECONDITION_FAILED, "resource changed", http.StatusPreconditionFailed)
	case errors.Is(err, apperr.ErrMessageQueueFailed):
		w.Header().Set("Retry-After", "5")
		httpx.SendError(w, httpx.INTERNAL_ERROR, "service temporarily unavailable", http.StatusServiceUnavailable)
	default:
		httpx.SendError(w, httpx.INTERNAL_ERROR, "internal server error", http.StatusInternalServerError)
	}
}

func fail(w http.ResponseWriter, r *http.Request, op string, err error) {
	sendServiceError(w, err)
	slog.Error("media handler - "+op+"()", "request_id", httpx.GetRequestID(r.Context()), "err", err)
}

func (h *Handler) ConversionStatus(w http.ResponseWriter, r *http.Request) {
	userId, ok := requireUser(w, r, "ConversionStatus")
	if !ok {
		return
	}
	jobId := r.PathValue("jobId")
	if _, err := uuid.Parse(jobId); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "invalid job id", http.StatusBadRequest)
		return
	}

	result, err := h.srv.ConversionStatus(r.Context(), userId, jobId)
	if err != nil {
		// Another user's job looks exactly like a job that does not exist.
		if errors.Is(err, ErrGifOwnerMismatch) {
			err = errors.Join(ErrJobNotFound)
		}
		fail(w, r, "ConversionStatus", err)
		return
	}
	httpx.SendJson(w, result, http.StatusOK)
}

type convertRequ struct {
	Key   string  `json:"upload_key" validate:"required,max=200"`
	Start float32 `json:"start_time" validate:"gte=0"`
	End   float32 `json:"end_time"   validate:"gt=0"`
	Width int     `json:"width"      validate:"gte=100,lte=1920"`
	FPS   int     `json:"fps"        validate:"gte=1,lte=30"`
	Loop  bool    `json:"loop"`
}

func (h *Handler) Convert(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	userId, ok := requireUser(w, r, "Convert")
	if !ok {
		return
	}

	var req convertRequ
	if !decodeJSON(w, r, &req, "Convert") {
		return
	}
	if err := h.validate.Struct(req); err != nil {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "invalid fields", http.StatusUnprocessableEntity)
		slog.Warn("media handler - Convert() = struct validation failed", "request_id", reqId, "error", err)
		return
	}
	if !ValidObjectKey(req.Key) {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "invalid upload_key", http.StatusUnprocessableEntity)
		return
	}
	if !ValidClip(req.Start, req.End, req.FPS, req.Width) {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "end_time must be after start_time, and the clip at most 60 seconds", http.StatusUnprocessableEntity)
		return
	}

	result, err := h.srv.Convert(r.Context(), userId, req.Key, req.Start, req.End, req.FPS, req.Width, req.Loop)
	if err != nil {
		fail(w, r, "Convert", err)
		return
	}

	w.Header().Set("Location", "/v1/jobs/"+result.Id+"/status")
	httpx.SendJson(w, map[string]string{
		"job_id": result.Id,
		"status": result.Status,
	}, http.StatusAccepted)
}

func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	id, ok := requireUser(w, r, "Delete")
	if !ok {
		return
	}
	key, ok := keyParam(w, r, "Delete")
	if !ok {
		return
	}
	if err := h.srv.Delete(r.Context(), id, key); err != nil {
		fail(w, r, "Delete", err)
		return
	}
	httpx.SendJson(w, map[string]string{"gif_key": key, "status": "deleted"}, http.StatusOK)
}

func (h *Handler) Download(w http.ResponseWriter, r *http.Request) {
	id, ok := requireUser(w, r, "Download")
	if !ok {
		return
	}
	key, ok := keyParam(w, r, "Download")
	if !ok {
		return
	}
	url, err := h.srv.Download(r.Context(), id, key)
	if err != nil {
		fail(w, r, "Download", err)
		return
	}
	httpx.SendJson(w, map[string]string{"url": url}, http.StatusOK)
}

func (h *Handler) GetGifs(w http.ResponseWriter, r *http.Request) {
	id, ok := requireUser(w, r, "GetGifs")
	if !ok {
		return
	}
	filter, page, limit, ok := listParams(w, r, "GetGifs")
	if !ok {
		return
	}
	result, err := h.srv.GetGifs(r.Context(), id, filter, page, limit)
	if err != nil {
		fail(w, r, "GetGifs", err)
		return
	}
	httpx.SendJson(w, result, http.StatusOK)
}

// GetGifsByUserID lists another user's gallery: public GIFs only, whatever
// status the query asks for.
func (h *Handler) GetGifsByUserID(w http.ResponseWriter, r *http.Request) {
	caller, ok := requireUser(w, r, "GetGifsByUserID")
	if !ok {
		return
	}
	userId := r.PathValue("userId")
	if userId == "" || userId == "me" || userId == caller {
		h.GetGifs(w, r)
		return
	}
	if _, err := uuid.Parse(userId); err != nil {
		httpx.SendError(w, httpx.BAD_REQUEST, "invalid user id", http.StatusBadRequest)
		return
	}
	_, page, limit, ok := listParams(w, r, "GetGifsByUserID")
	if !ok {
		return
	}
	result, err := h.srv.GetGifs(r.Context(), userId, "public", page, limit)
	if err != nil {
		fail(w, r, "GetGifsByUserID", err)
		return
	}
	httpx.SendJson(w, result, http.StatusOK)
}

func (h *Handler) GetByKey(w http.ResponseWriter, r *http.Request) {
	userId, ok := requireUser(w, r, "GetByKey")
	if !ok {
		return
	}
	key, ok := keyParam(w, r, "GetByKey")
	if !ok {
		return
	}
	resp, err := h.srv.GetByKey(r.Context(), userId, key)
	if err != nil {
		fail(w, r, "GetByKey", err)
		return
	}
	w.Header().Set("ETag", fmt.Sprintf(`"%s"`, resp.UpdatedAt.Format(time.RFC3339Nano)))
	httpx.SendJson(w, resp, http.StatusOK)
}

func (h *Handler) GetGifThumbnail(w http.ResponseWriter, r *http.Request) {
	userId, ok := requireUser(w, r, "GetGifThumbnail")
	if !ok {
		return
	}
	key, ok := keyParam(w, r, "GetGifThumbnail")
	if !ok {
		return
	}
	url, err := h.srv.GetGifThumbnail(r.Context(), userId, key)
	if err != nil {
		fail(w, r, "GetGifThumbnail", err)
		return
	}
	httpx.SendJson(w, map[string]any{"thumbnail": url}, http.StatusOK)
}

// GetGifMedia returns a short-lived URL the browser can show the GIF from.
func (h *Handler) GetGifMedia(w http.ResponseWriter, r *http.Request) {
	userId, ok := requireUser(w, r, "GetGifMedia")
	if !ok {
		return
	}
	key, ok := keyParam(w, r, "GetGifMedia")
	if !ok {
		return
	}
	url, err := h.srv.GetGifMedia(r.Context(), userId, key)
	if err != nil {
		fail(w, r, "GetGifMedia", err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	httpx.SendJson(w, map[string]string{"url": url}, http.StatusOK)
}

func (h *Handler) GetRecents(w http.ResponseWriter, r *http.Request) {
	id, ok := requireUser(w, r, "GetRecents")
	if !ok {
		return
	}
	gifs, err := h.srv.GetRecents(r.Context(), id)
	if err != nil {
		fail(w, r, "GetRecents", err)
		return
	}
	if gifs == nil {
		gifs = []GifResponse{}
	}
	httpx.SendJson(w, gifs, http.StatusOK)
}

func (h *Handler) LastVideo(w http.ResponseWriter, r *http.Request) {
	userId, ok := requireUser(w, r, "LastVideo")
	if !ok {
		return
	}
	result, err := h.srv.LastVideo(r.Context(), userId)
	if err != nil {
		fail(w, r, "LastVideo", err)
		return
	}
	w.Header().Set("Location", "/v1/uploads/"+url.PathEscape(result.FileKey)+"/stream")
	httpx.SendJson(w, result, http.StatusOK)
}

func (h *Handler) Save(w http.ResponseWriter, r *http.Request) {
	id, ok := requireUser(w, r, "Save")
	if !ok {
		return
	}
	key, ok := keyParam(w, r, "Save")
	if !ok {
		return
	}
	if err := h.srv.Save(r.Context(), id, key); err != nil {
		fail(w, r, "Save", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Status reports an upload's processing state; once done, Location points
// at the stream endpoint.
func (h *Handler) Status(w http.ResponseWriter, r *http.Request) {
	id, ok := requireUser(w, r, "Status")
	if !ok {
		return
	}
	key := r.PathValue("key")
	if key == "" || len(key) > 255 {
		httpx.SendError(w, httpx.BAD_REQUEST, "invalid key", http.StatusBadRequest)
		return
	}
	streamingKey, status, err := h.srv.Status(r.Context(), id, key)
	if err != nil {
		fail(w, r, "Status", err)
		return
	}
	if status == "ok" {
		w.Header().Set("Location", "/v1/uploads/"+url.PathEscape(streamingKey)+"/stream")
	}
	httpx.SendJson(w, map[string]string{"status": status}, http.StatusOK)
}

func (h *Handler) Stream(w http.ResponseWriter, r *http.Request) {
	userId, ok := requireUser(w, r, "Stream")
	if !ok {
		return
	}
	key, ok := keyParam(w, r, "Stream")
	if !ok {
		return
	}
	res, err := h.srv.Stream(r.Context(), userId, key)
	if err != nil {
		fail(w, r, "Stream", err)
		return
	}
	httpx.SendJson(w, res, http.StatusOK)
}

func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	id, ok := requireUser(w, r, "Update")
	if !ok {
		return
	}
	key, ok := keyParam(w, r, "Update")
	if !ok {
		return
	}

	var req GifUpdateRequest
	if !decodeJSON(w, r, &req, "Update") {
		return
	}
	if err := h.validate.Struct(req); err != nil {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "invalid fields", http.StatusUnprocessableEntity)
		slog.Warn("media handler - Update() = struct validation failed", "request_id", reqId, "error", err)
		return
	}

	ifMatch := httpx.IfMatch(r.Header.Get("If-Match"))
	if ifMatch == "" {
		httpx.SendError(w, httpx.PRECONDITION_FAILED, "If-Match header is required", http.StatusPreconditionFailed)
		return
	}

	updatedGif, err := h.srv.Update(r.Context(), id, key, req, ifMatch)
	if err != nil {
		fail(w, r, "Update", err)
		return
	}
	httpx.SendJson(w, updatedGif, http.StatusOK)
}

type uploadRequest struct {
	Filename string `json:"filename" validate:"required,max=255"`
	// Size is optional. When given, the upload URL accepts exactly this
	// many bytes and a size over the limit is refused with 413.
	Size int64 `json:"size" validate:"gte=0"`
}

func (h *Handler) Upload(w http.ResponseWriter, r *http.Request) {
	reqId := httpx.GetRequestID(r.Context())
	userId, ok := requireUser(w, r, "Upload")
	if !ok {
		return
	}

	var req uploadRequest
	if !decodeJSON(w, r, &req, "Upload") {
		return
	}
	if err := h.validate.Struct(req); err != nil || !validFilename(req.Filename) {
		httpx.SendError(w, httpx.VALIDATION_FAILED, "invalid filename or size", http.StatusUnprocessableEntity)
		slog.Warn("media handler - Upload() = validation failed", "request_id", reqId, "error", err)
		return
	}

	var (
		result *UploadResult
		err    error
	)
	if req.Size > 0 {
		result, err = h.srv.UploadWithSize(r.Context(), req.Filename, userId, req.Size)
	} else {
		result, err = h.srv.Upload(r.Context(), req.Filename, userId)
	}
	if err != nil {
		fail(w, r, "Upload", err)
		return
	}

	w.Header().Set("Location", "/v1/uploads/"+url.PathEscape(result.Key))
	httpx.SendJson(w, result, http.StatusCreated)
}
