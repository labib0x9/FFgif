package media

//go:generate mockgen -source=model.go -destination=mocks/mock_repositories.go -package=mocks

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/labib0x9/ffgif/internal/apperr"

	"github.com/google/uuid"
)

var (
	GIF_NOT_FOUND = "GIF_NOT_FOUND"
	GIF_FORBIDDEN = "GIF_FORBIDDEN"
	JOB_NOT_FOUND = "JOB_NOT_FOUND"
)

var (
	ErrGifNotFound          = errors.New("gif not found")
	ErrGifFetchFailed       = errors.New("gif fetch failed")
	ErrGifOwnerMismatch     = errors.New("Gif Owner mismatch")
	ErrThumbnailNotFound    = errors.New("thumbnail not found")
	ErrETagValidationFailed = apperr.ErrETagMismatch
)

type Gif struct {
	Key             string    `json:"key" db:"key"`
	Name            string    `json:"name" db:"name"`
	UserId          string    `json:"user_id" db:"user_id"`
	Status          string    `json:"status" db:"status"`
	Persist         bool      `json:"persist" db:"persist"`
	Download        int       `json:"download" db:"download"`
	Url             string    `json:"url" db:"url"`
	ThumbnailKey    string    `json:"thumbnail_key" db:"thumbnail_key"`
	FileSizeBytes   int64     `json:"file_size_bytes" db:"file_size_bytes"`
	Width           int       `json:"width" db:"width"`
	Height          int       `json:"height" db:"height"`
	DurationSeconds float64   `json:"duration_seconds" db:"duration_seconds"`
	IsPublic        bool      `json:"is_public" db:"is_public"`
	CreatedAt       time.Time `json:"created_at"    db:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"    db:"updated_at"`
}

type GifResponse struct {
	Key             string    `json:"key" db:"key"`
	Name            string    `json:"name" db:"name"`
	Status          string    `json:"status" db:"status"`
	Persist         bool      `json:"persist" db:"persist"`
	Url             string    `json:"url" db:"url"`
	ThumbnailKey    string    `json:"thumbnail_key" db:"thumbnail_key"`
	Download        int       `json:"download" db:"download"`
	FileSizeBytes   int64     `json:"file_size_bytes" db:"file_size_bytes"`
	Width           int       `json:"width" db:"width"`
	Height          int       `json:"height" db:"height"`
	DurationSeconds float64   `json:"duration_seconds" db:"duration_seconds"`
	IsPublic        bool      `json:"is_public" db:"is_public"`
	CreatedAt       time.Time `json:"created_at"    db:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"    db:"updated_at"`
}

type GifUpdateRequest struct {
	Name     *string `json:"name,omitempty" db:"name"`
	Status   *string `json:"status,omitempty" db:"status"`
	Persist  *bool   `json:"persist,omitempty" db:"persist"`
	IsPublic *bool   `json:"is_public,omitempty" db:"is_public"`
}

type GifRepository interface {
	Create(ctx context.Context, gif Gif) error
	Get(ctx context.Context, user_id string, status string, limit int, offset int) ([]GifResponse, error)
	GetByKey(ctx context.Context, key string, forUpdate bool) (GifResponse, error)
	GetRecents(ctx context.Context, user_id string) ([]GifResponse, error)
	Delete(ctx context.Context, key string) error
	Update(ctx context.Context, key string, req GifUpdateRequest) (GifResponse, error)
	SaveRecent(ctx context.Context, key string) error
	GetOwner(ctx context.Context, key string) (string, error)
	IncrementDownload(ctx context.Context, key string) error
}

var (
	ErrJobNotFound   = errors.New("job not found")
	ErrInvalidUserID = errors.New("invalid user id")

	// ErrPermanent marks a failure that cannot succeed on retry (bad input,
	// ownership, quota). Workers dead-letter such messages at once.
	ErrPermanent = errors.New("permanent failure")
)

const (
	StatusQueued     = "queued"
	StatusProcessing = "processing"
	StatusDone       = "done"
	StatusFailed     = "failed"
)

type Job struct {
	ID           string    `json:"id" db:"id"`
	UserID       string    `json:"user_id" db:"user_id"`
	Type         string    `json:"type" db:"type"`
	Status       string    `json:"status" db:"status"`
	Progress     int       `json:"progress" db:"progress"`
	ErrorMessage string    `json:"error_message" db:"error_message"`
	ResultKey    string    `json:"result_key" db:"result_key"`
	CreatedAt    time.Time `json:"created_at" db:"created_at"`
	UpdatedAt    time.Time `json:"updated_at" db:"updated_at"`
}

type JobRepository interface {
	Create(ctx context.Context, j Job) error
	GetByID(ctx context.Context, id string) (*Job, error)
	UpdateStatus(ctx context.Context, id string, status string, progress int, resultKey string, errMsg string) error
	GetByUserID(ctx context.Context, userID string, limit, offset int) ([]Job, error)
}

var (
	ErrDeleteByKeyFailed       = errors.New("storage delete by key failed")
	ErrStatFetchFailed         = errors.New("storage stat fetch failed")
	ErrRangeParserFailed       = errors.New("storage range parser failed")
	ErrObjectFetchFailed       = errors.New("storage object fetch failed")
	ErrContentLengthMismatched = errors.New("content length must be 512 byte")
	ErrInvalidExt              = errors.New("invalid file type")
	ErrEmptyKey                = errors.New("key is empty")
	ErrInvalidFiletype         = errors.New("invalid file")
)

var (
	ContentLength = 512
)

type Info struct {
	Size        int64
	ContentType string
	UploadedAt  time.Time
}

type UploadResult struct {
	Url      string `json:"upload_url"`
	Key      string `json:"key"`
	ExpireIn int64  `json:"expires_in"`
}

type StreamResult struct {
	PresignedUrl string `json:"url"`
	ExpireIn     int    `json:"expires_in"`
}

type StorageRepository interface {
	Create(ctx context.Context, key string, expirey time.Duration) (*url.URL, error)
	// CreateSized is Create for a client that declared the upload's size:
	// the URL only accepts a body of exactly that many bytes.
	CreateSized(ctx context.Context, key string, expirey time.Duration, size int64) (*url.URL, error)
	// StatRaw and DeleteRaw act on the upload (temporary) bucket.
	StatRaw(ctx context.Context, key string) (Info, error)
	DeleteRaw(ctx context.Context, key string) error
	Download(ctx context.Context, key string, expirey time.Duration) (*url.URL, error)
	IsExists(ctx context.Context, key string) (bool, error)
	Status(ctx context.Context, key string) (Info, error)
	DownloadLocal(ctx context.Context, key, destPath string) error
	DownloadLocalRawVideo(ctx context.Context, key, destPath string) error
	Upload(ctx context.Context, key, filePath, contentType string) error
	Delete(ctx context.Context, key string) error
	GetStreamURL(ctx context.Context, key string, expiry time.Duration) (*url.URL, error)
	GetThumbnailURL(ctx context.Context, key string) (*url.URL, error)
}

var ErrLastVideoNotFound = errors.New("last video not found")

// name
// url
// thumbnail_url
// size_bytes
// width
// height
// duration

type LastUpload struct {
	ID           int        `db:"id"            json:"id"`
	UserID       uuid.UUID  `db:"user_id"       json:"user_id"`
	FileKey      string     `db:"file_key"      json:"key"`
	Filename     string     `db:"file_name" json:"filename"`
	ContentType  string     `db:"content_type"  json:"content_type"`
	SizeBytes    *int64     `db:"size_bytes"    json:"size_bytes,omitempty"`
	DurationSec  *float64   `db:"duration_sec"  json:"duration_sec,omitempty"`
	ThumbnailURL *string    `db:"thumbnail_url" json:"thumbnail_url,omitempty"`
	UploadedAt   time.Time  `db:"uploaded_at"   json:"uploaded_at"`
	DeletedAt    *time.Time `db:"deleted_at"    json:"deleted_at,omitempty"`
	UpdatedAt    *time.Time `db:"updated_at"    json:"updated_at,omitempty"`
}

type LastUploadResponse struct {
	UserID       uuid.UUID `db:"user_id"       json:"user_id"`
	FileKey      string    `db:"file_key"      json:"key"`
	Filename     string    `db:"file_name" json:"filename"`
	ContentType  string    `db:"content_type"  json:"content_type"`
	SizeBytes    *int64    `db:"size_bytes"    json:"size_bytes,omitempty"`
	DurationSec  *float64  `db:"duration_sec"  json:"duration_sec,omitempty"`
	UploadedAt   time.Time `db:"uploaded_at"   json:"uploaded_at"`
	ThumbnailURL *string   `db:"thumbnail_url" json:"thumbnail_url,omitempty"`
}

type LastVideoRepository interface {
	Create(ctx context.Context, upload LastUpload) error
	GetLastVideo(ctx context.Context, user_id string) (LastUploadResponse, error)
}

var (
	// ErrInvalidMedia means the input is not a usable video: retrying the
	// same file cannot help.
	ErrInvalidMedia = errors.New("invalid media file")
	// ErrTooLarge means the upload is over the size limit.
	ErrTooLarge = errors.New("upload too large")
)

// VideoProcessor turns raw uploads into playable video and converts video
// into GIFs. The ffmpeg package implements it.
type VideoProcessor interface {
	Process(ctx context.Context, JobId string, Key string, Start float32, End float32, Width int, FPS int, Loop bool) (*JobResult, error)
	PreProcess(ctx context.Context, key string) (*PreProcessResult, error)
}

// PreProcessResult describes a raw upload after it was validated and
// re-encoded.
type PreProcessResult struct {
	VideoKey     string
	ThumbnailKey string
	Size         string
	Duration     string
	ContentType  string
}

// JobResult holds the object keys a conversion produced.
type JobResult struct {
	GifKey   string
	ThumbKey string
}
