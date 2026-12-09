package media

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	neturl "net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tokenpkg "github.com/labib0x9/ffgif/internal/security/token"

	"github.com/google/uuid"
	"github.com/labib0x9/ffgif/internal/account"
	"github.com/labib0x9/ffgif/internal/port/cache"
)

// Upload issues a presigned URL for a new video of unknown size. The size
// limit is then enforced by the worker before processing.
func (s *service) Upload(rctx context.Context, filename string, userId string) (*UploadResult, error) {
	return s.UploadWithSize(rctx, filename, userId, 0)
}

// UploadWithSize issues a presigned URL for a new video. The key is
// "<userId>:<uuid>.<ext>"; the client's file name is used only for its
// extension. With size > 0 the URL accepts exactly that many bytes, and a
// size over the limit is refused here.
func (s *service) UploadWithSize(rctx context.Context, filename string, userId string, size int64) (*UploadResult, error) {
	ext, ok := videoExt(filename)
	if !ok {
		return nil, ErrInvalidExt
	}
	if limit := s.maxUploadBytes(); size < 0 || (limit > 0 && size > limit) {
		return nil, ErrUploadTooLarge
	}

	quota, err := s.quotaRepo.GetById(rctx, userId)
	if err != nil {
		return nil, fmt.Errorf("quotaRepo.GetById: %w", err)
	}
	if quota.UsedBytes >= quota.TotalBytes || quota.GifCount >= quota.GitLimit {
		return nil, account.ErrQuotaExceeded
	}

	key := userId + ":" + tokenpkg.GenerateRandomID().String() + ext
	expirey := 5 * time.Minute

	ctx, cancel := context.WithTimeout(rctx, 30*time.Second)
	defer cancel()

	var url *neturl.URL
	if size > 0 {
		url, err = s.storage.CreateSized(ctx, key, expirey, size)
	} else {
		url, err = s.storage.Create(ctx, key, expirey)
	}
	if err != nil {
		return nil, err
	}

	if err := s.UpdateUploadingStatus(rctx, key, "uploading"); err != nil {
		return nil, err
	}

	return &UploadResult{
		Url:      url.String(),
		Key:      key,
		ExpireIn: int64(expirey.Seconds()),
	}, nil
}

// ErrUploadTooLarge is returned for a declared size over the limit.
var ErrUploadTooLarge = errors.New("upload exceeds the size limit")

// maxUploadBytes is the configured upload limit, or 0 (no limit) when the
// service runs without storage configuration.
func (s *service) maxUploadBytes() int64 {
	if s.cnf == nil || s.cnf.Minio == nil {
		return 0
	}
	return s.cnf.Minio.MaxUploadBytes
}

// key = filename, lookup key is generated here
func (s *service) UpdateUploadingStatus(ctx context.Context, key string, status string) error {
	lookupKey := "uploading:" + key
	return s.cache.Set(ctx, lookupKey, status, 5*time.Minute)
}

// streaming key, status, error
func (s *service) Status(ctx context.Context, userId, key string) (string, string, error) {
	// Upload keys are "<userId>:<random>.<ext>"; only the owner may poll.
	if owner, ok := uploadOwner(key); !ok || owner != userId {
		return "", "", ErrGifOwnerMismatch
	}

	lookupKey := "uploading:" + key
	status, err := s.cache.Get(ctx, lookupKey)
	if err != nil {
		if errors.Is(err, cache.ErrCacheMiss) {
			status = "failed"
		} else {
			return "", "", err
		}
	}
	if status != "ok" {
		return "", status, nil
	}

	resp, err := s.lastVideoRepo.GetLastVideo(ctx, userId)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", status, fmt.Errorf("lastVideoRepo.GetLastVideo: %w: %w", ErrLastVideoNotFound, err)
		}
		return "", status, fmt.Errorf("lastVideoRepo.GetLastVideo: %w", err)
	}

	return resp.FileKey, status, nil
}

// Stream issues a short-lived URL for the caller's own last upload. Any
// other key is refused.
func (s *service) Stream(ctx context.Context, userId string, key string) (*StreamResult, error) {
	last, err := s.lastVideoRepo.GetLastVideo(ctx, userId)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("lastVideoRepo.GetLastVideo: %w", err)
	}
	if !s.ownsConvertedVideo(key, last, err) {
		return nil, ErrGifOwnerMismatch
	}

	expiry := 1 * time.Minute
	url, err := s.storage.GetStreamURL(ctx, key, expiry)
	if err != nil {
		return nil, fmt.Errorf("storage.GetStreamURL: %w", err)
	}
	return &StreamResult{
		PresignedUrl: url.String(),
		ExpireIn:     int(expiry.Seconds()),
	}, nil
}

func (s *service) LastVideo(ctx context.Context, userId string) (LastUploadResponse, error) {
	videoMetadata, err := s.lastVideoRepo.GetLastVideo(ctx, userId)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return LastUploadResponse{}, fmt.Errorf("lastVideoRepo.GetLastVideo: %w: %w", ErrLastVideoNotFound, err)
		}
		return LastUploadResponse{}, fmt.Errorf("lastVideoRepo.GetLastVideo: %w", err)
	}
	return videoMetadata, nil
}

// Limits for a conversion request. They bound the CPU and memory one job can
// take; the handler applies the same rules for a 422.
const (
	MaxClipSeconds = 60
	MaxFPS         = 30
	MinWidth       = 16
	MaxWidth       = 1920
	MaxKeyLen      = 200
	MaxPageLimit   = 100
	maxPage        = 1_000_000
)

var ErrInvalidClip = errors.New("invalid clip parameters")

// allowedVideoExt lists the upload types ffmpeg is expected to read.
var allowedVideoExt = map[string]bool{
	".mp4": true, ".m4v": true, ".mov": true, ".webm": true,
	".mkv": true, ".avi": true, ".mpeg": true, ".mpg": true, ".3gp": true,
}

// ValidObjectKey reports whether key is a plain object name: no path
// separators, no dot segments, no control characters, bounded length. Keys
// end up in file names on the worker, so anything else is refused.
func ValidObjectKey(key string) bool {
	if key == "" || len(key) > MaxKeyLen || key == "." || key == ".." {
		return false
	}
	if strings.ContainsAny(key, `/\`) || strings.Contains(key, "..") {
		return false
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// ValidClip checks the conversion parameters.
func ValidClip(start, end float32, fps, width int) bool {
	return start >= 0 && end > start && end-start <= MaxClipSeconds &&
		fps >= 1 && fps <= MaxFPS && width >= MinWidth && width <= MaxWidth
}

// videoExt returns the lower-cased extension if it is an allowed video type.
func videoExt(filename string) (string, bool) {
	ext := strings.ToLower(filepath.Ext(filename))
	return ext, allowedVideoExt[ext]
}

// uploadOwner returns the user id an upload key "<uuid>:<random>.<ext>"
// belongs to, or false if the key does not have that shape.
func uploadOwner(key string) (string, bool) {
	owner, rest, ok := strings.Cut(key, ":")
	if !ok || rest == "" {
		return "", false
	}
	if _, err := uuid.Parse(owner); err != nil {
		return "", false
	}
	return owner, true
}

// ownsConvertedVideo checks that key is the caller's current processed
// upload. Converted keys carry no owner, so ownership comes from last_upload.
func (s *service) ownsConvertedVideo(key string, last LastUploadResponse, err error) bool {
	return err == nil && last.FileKey != "" && last.FileKey == key
}

// permanent marks err as not worth retrying.
func permanent(err error) error {
	if err == nil || errors.Is(err, ErrPermanent) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrPermanent, err)
}

// IsPermanent reports whether retrying err cannot help.
func IsPermanent(err error) bool { return errors.Is(err, ErrPermanent) }

// ProcessAndSave pre-processes an upload (key "<userId>:<random>.<ext>") and
// records it as the user's last upload.
func (s *service) ProcessAndSave(ctx context.Context, key string) error {
	if key == "" {
		return permanent(ErrEmptyKey)
	}

	// Refuse keys that belong to nobody before downloading and transcoding.
	owner, ok := uploadOwner(key)
	if !ok || !ValidObjectKey(key) {
		return permanent(fmt.Errorf("%w: key %q has no owner", ErrInvalidUserID, key))
	}
	userID, _ := uuid.Parse(owner)

	res, err := s.processor.PreProcess(ctx, key)
	if err != nil {
		// ffprobe rejecting the file is permanent; a storage hiccup is not.
		if errors.Is(err, ErrInvalidMedia) {
			return permanent(fmt.Errorf("media.PreProcess: %w: %w", ErrInvalidFiletype, err))
		}
		return fmt.Errorf("media.PreProcess: %w", err)
	}
	cleanup := func() {
		for _, k := range []string{res.VideoKey, res.ThumbnailKey} {
			if k == "" {
				continue
			}
			if err := s.storage.Delete(ctx, k); err != nil {
				slog.Warn("media service - rejected upload not removed", "key", k, "err", err)
			}
		}
	}

	size, err := strconv.ParseInt(res.Size, 10, 64)
	if err != nil {
		cleanup()
		return permanent(fmt.Errorf("parse size %q: %w", res.Size, err))
	}

	if limit := s.maxUploadBytes(); limit > 0 && size > limit {
		cleanup()
		return permanent(fmt.Errorf("%w: %d bytes exceeds the %d byte limit", ErrInvalidFiletype, size, limit))
	}

	upload := LastUpload{
		UserID:       userID,
		FileKey:      res.VideoKey,
		ContentType:  res.ContentType,
		SizeBytes:    &size,
		ThumbnailURL: &res.ThumbnailKey,
		UploadedAt:   time.Now(),
	}

	// The previous upload is replaced; remove its files once the new one is
	// recorded.
	prev, prevErr := s.lastVideoRepo.GetLastVideo(ctx, owner)

	if err := s.lastVideoRepo.Create(ctx, upload); err != nil {
		cleanup()
		return fmt.Errorf("lastVideoRepo.Create: %w", err)
	}

	if prevErr == nil && prev.FileKey != "" && prev.FileKey != res.VideoKey {
		if err := s.storage.Delete(ctx, prev.FileKey); err != nil {
			slog.Warn("media service - previous upload not removed", "key", prev.FileKey, "err", err)
		}
	}
	return nil
}
