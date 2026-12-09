package media

import (
	"context"
	"errors"
)

//go:generate mockgen -source=processor.go -destination=mocks/mock_video_processor.go -package=mocks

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

var (
	// ErrInvalidMedia means the input is not a usable video: retrying the
	// same file cannot help.
	ErrInvalidMedia = errors.New("invalid media file")
	// ErrTooLarge means the upload is over the size limit.
	ErrTooLarge = errors.New("upload too large")
)
