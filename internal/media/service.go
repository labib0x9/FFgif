package media

//go:generate mockgen -source=service.go -destination=mocks/mock_media_service.go -package=mocks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/labib0x9/ffgif/config"
	"github.com/labib0x9/ffgif/internal/account"
	"github.com/labib0x9/ffgif/internal/apperr"
	"github.com/labib0x9/ffgif/internal/infra/postgres"
	"github.com/labib0x9/ffgif/internal/port/cache"
	"github.com/labib0x9/ffgif/internal/port/queue"
	tokenpkg "github.com/labib0x9/ffgif/internal/security/token"
	"log/slog"
	neturl "net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Service interface {
	Delete(ctx context.Context, userId string, key string) error
	Download(ctx context.Context, userId, key string) (string, error)
	GetByKey(ctx context.Context, userId string, key string) (*GifResponse, error)
	GetRecents(ctx context.Context, userId string) ([]GifResponse, error)
	GetGifs(ctx context.Context, userId string, filter string, page int, limit int) (*GifResult, error)
	LastVideo(ctx context.Context, userId string) (LastUploadResponse, error)
	Save(ctx context.Context, userId, key string) error
	Stream(ctx context.Context, userId string, key string) (*StreamResult, error)
	Update(ctx context.Context, userId string, key string, _gif GifUpdateRequest, lastUpdatedAt string) (*GifResponse, error)
	Upload(rctx context.Context, filename string, userId string) (*UploadResult, error)
	UploadWithSize(rctx context.Context, filename string, userId string, size int64) (*UploadResult, error)
	ProcessAndSave(ctx context.Context, key string) error
	UpdateUploadingStatus(ctx context.Context, key string, status string) error
	Status(ctx context.Context, userId, key string) (string, string, error)

	Process(ctx context.Context, msg queue.VideoMessage) error
	ConversionStatus(ctx context.Context, userId string, jobId string) (*StatusResult, error)
	Convert(ctx context.Context, userId string, key string, start float32, end float32, fps int, width int, loop bool) (*ConvertResult, error)

	GetGifThumbnail(ctx context.Context, userId string, key string) (string, error)
	GetGifMedia(ctx context.Context, userId string, key string) (string, error)
}

// ShareOwners tells who shared a GIF with a user. Declared here, where it is
// used, so media does not depend on the share feature.
type ShareOwners interface {
	GetOwner(ctx context.Context, userId string, key string) (string, error)
}

type service struct {
	quotaRepo     account.QuotaRepository
	gifRepo       GifRepository
	shareRepo     ShareOwners
	lastVideoRepo LastVideoRepository
	jobRepo       JobRepository
	storage       StorageRepository
	tnx           postgres.TxManager
	queue         queue.Queue
	cache         cache.Cache
	processor     VideoProcessor
	cnf           *config.Config
}

func NewService(
	quotaRepo account.QuotaRepository,
	gifRepo GifRepository,
	shareRepo ShareOwners,
	lastVideoRepo LastVideoRepository,
	jobRepo JobRepository,
	storage StorageRepository,
	tnx postgres.TxManager,
	queue queue.Queue,
	cache cache.Cache,
	processor VideoProcessor,
	cnf *config.Config,
) Service {
	return &service{
		quotaRepo:     quotaRepo,
		gifRepo:       gifRepo,
		shareRepo:     shareRepo,
		lastVideoRepo: lastVideoRepo,
		jobRepo:       jobRepo,
		storage:       storage,
		tnx:           tnx,
		queue:         queue,
		cache:         cache,
		processor:     processor,
		cnf:           cnf,
	}
}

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

type ConvertResult struct {
	Id     string
	Status string
}

func (s *service) Convert(ctx context.Context, userId string, key string, start float32, end float32, fps int, width int, loop bool) (*ConvertResult, error) {
	if !ValidObjectKey(key) {
		return nil, fmt.Errorf("%w: %w", ErrInvalidFiletype, ErrEmptyKey)
	}
	if !ValidClip(start, end, fps, width) {
		return nil, ErrInvalidClip
	}

	// Converted keys do not name their owner; the only video a user may
	// convert is the one recorded as their last upload.
	last, err := s.lastVideoRepo.GetLastVideo(ctx, userId)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("lastVideoRepo.GetLastVideo: %w", err)
	}
	if !s.ownsConvertedVideo(key, last, err) {
		return nil, ErrGifOwnerMismatch
	}

	// Reserve one GIF slot now, atomically, so queued jobs count against
	// the quota and concurrent requests cannot overspend it. The slot is
	// released if the job fails.
	if _, err := s.quotaRepo.GetById(ctx, userId); err != nil {
		return nil, fmt.Errorf("quotaRepo.GetById: %w", err)
	}
	ok, err := s.quotaRepo.IncrementUsage(ctx, userId, 0, 1)
	if err != nil {
		return nil, fmt.Errorf("quotaRepo.IncrementUsage: %w", err)
	}
	if !ok {
		return nil, account.ErrQuotaExceeded
	}

	id := tokenpkg.GenerateRandomID().String()
	job := Job{
		ID:        id,
		UserID:    userId,
		Type:      "video_to_gif",
		Status:    StatusQueued,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err := s.jobRepo.Create(ctx, job); err != nil {
		s.releaseSlot(ctx, userId, id)
		return nil, fmt.Errorf("jobRepo.Create: %w", err)
	}

	msg := queue.VideoMessage{
		UserID: userId,
		JobId:  id,
		Key:    key,
		Start:  start,
		End:    end,
		Width:  width,
		FPS:    fps,
		Loop:   loop,
	}
	if err := s.queue.PublishVideo(ctx, msg); err != nil {
		if uerr := s.jobRepo.UpdateStatus(ctx, id, StatusFailed, 0, "", "queue publish failed"); uerr != nil {
			slog.Error("media service - Convert() = marking job failed", "job_id", id, "err", uerr)
		}
		s.releaseSlot(ctx, userId, id)
		return nil, fmt.Errorf("queue.PublishVideo: %w: %w", apperr.ErrMessageQueueFailed, err)
	}

	return &ConvertResult{Id: id, Status: StatusQueued}, nil
}

// releaseSlot gives back the GIF slot reserved for a job that will never
// produce a GIF.
func (s *service) releaseSlot(ctx context.Context, userId, jobId string) {
	if _, err := s.quotaRepo.IncrementUsage(ctx, userId, 0, -1); err != nil {
		slog.Error("media service - quota slot not released", "job_id", jobId, "user_id", userId, "err", err)
	}
}

// Process runs one conversion job. The GIF row, the byte usage and the job's
// "done" status are written in one transaction, so the database never says
// "done" for a GIF that does not exist. If anything fails, the job is marked
// failed, its quota slot released and any produced files removed.
func (s *service) Process(ctx context.Context, msg queue.VideoMessage) error {
	log := slog.With("job_id", msg.JobId, "user_id", msg.UserID)

	if !ValidObjectKey(msg.Key) {
		return s.failJob(ctx, msg, permanent(fmt.Errorf("%w: %q", ErrInvalidFiletype, msg.Key)), nil)
	}

	if err := s.jobRepo.UpdateStatus(ctx, msg.JobId, StatusProcessing, 20, "", ""); err != nil {
		return fmt.Errorf("jobRepo.UpdateStatus(processing): %w", err)
	}

	result, err := s.processor.Process(ctx, msg.JobId, msg.Key, msg.Start, msg.End, msg.Width, msg.FPS, msg.Loop)
	if err != nil {
		return s.failJob(ctx, msg, fmt.Errorf("processor.Process: %w", err), nil)
	}
	produced := []string{result.GifKey, result.ThumbKey}

	info, err := s.storage.Status(ctx, result.GifKey)
	if err != nil {
		return s.failJob(ctx, msg, fmt.Errorf("storage.Status: %w", err), produced)
	}

	_, err = s.tnx.With(ctx, func(ctx context.Context) (any, error) {
		gif := Gif{
			Key:          result.GifKey,
			UserId:       msg.UserID,
			Url:          result.GifKey,
			ThumbnailKey: result.ThumbKey,
		}
		if err := s.gifRepo.Create(ctx, gif); err != nil {
			return nil, fmt.Errorf("gifRepo.Create: %w", err)
		}
		// The GIF slot was reserved when the job was queued; only the bytes
		// are added now.
		ok, err := s.quotaRepo.IncrementUsage(ctx, msg.UserID, int(info.Size), 0)
		if err != nil {
			return nil, fmt.Errorf("quotaRepo.IncrementUsage: %w", err)
		}
		if !ok {
			return nil, permanent(account.ErrQuotaExceeded)
		}
		if err := s.jobRepo.UpdateStatus(ctx, msg.JobId, StatusDone, 100, result.GifKey, ""); err != nil {
			return nil, fmt.Errorf("jobRepo.UpdateStatus(done): %w", err)
		}
		return nil, nil
	})
	if err != nil {
		return s.failJob(ctx, msg, err, produced)
	}

	log.Info("conversion done", "gif_key", result.GifKey, "bytes", info.Size)
	return nil
}

// failJob handles a failed attempt. Produced files are always removed. If
// the job will be retried (a transient error before the last attempt) it
// goes back to "queued"; otherwise it is marked failed and its quota slot is
// released. It returns cause, joined with any error from recording it.
func (s *service) failJob(ctx context.Context, msg queue.VideoMessage, cause error, produced []string) error {
	for _, k := range produced {
		if k == "" {
			continue
		}
		if err := s.storage.Delete(ctx, k); err != nil {
			slog.Warn("media service - orphan object not removed", "job_id", msg.JobId, "key", k, "err", err)
		}
	}

	if !msg.LastAttempt && !IsPermanent(cause) {
		if err := s.jobRepo.UpdateStatus(ctx, msg.JobId, StatusQueued, 0, "", "retrying: "+cause.Error()); err != nil {
			return errors.Join(cause, fmt.Errorf("jobRepo.UpdateStatus(queued): %w", err))
		}
		return cause
	}

	errs := []error{cause}
	if err := s.jobRepo.UpdateStatus(ctx, msg.JobId, StatusFailed, 0, "", cause.Error()); err != nil {
		errs = append(errs, fmt.Errorf("jobRepo.UpdateStatus(failed): %w", err))
	}
	s.releaseSlot(ctx, msg.UserID, msg.JobId)
	return errors.Join(errs...)
}

type StatusResult struct {
	JobId     string    `json:"job_id"`
	Status    string    `json:"status"`
	GifId     string    `json:"gif_id"`
	Progress  int       `json:"progress"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ConversionStatus reads the job from Postgres, the only record of job
// state. A job that belongs to someone else is reported as a mismatch; the
// handler answers 404 so its existence is not revealed.
func (s *service) ConversionStatus(ctx context.Context, userId string, jobId string) (*StatusResult, error) {
	job, err := s.jobRepo.GetByID(ctx, jobId)
	if err != nil {
		if errors.Is(err, ErrJobNotFound) {
			return nil, ErrJobNotFound
		}
		return nil, fmt.Errorf("jobRepo.GetByID: %w", err)
	}
	if job == nil {
		return nil, ErrJobNotFound
	}
	if job.UserID != userId {
		return nil, ErrGifOwnerMismatch
	}
	return &StatusResult{
		JobId:     job.ID,
		Status:    job.Status,
		GifId:     job.ResultKey,
		Progress:  job.Progress,
		UpdatedAt: job.UpdatedAt,
	}, nil
}

type GifResult struct {
	Data  []GifResponse `json:"data"`
	Total int           `json:"total"`
	Page  int           `json:"page"`
	Limit int           `json:"limit"`
}

func (s *service) GetGifs(ctx context.Context, userId string, filter string, page int, limit int) (*GifResult, error) {
	page = min(max(page, 1), maxPage)
	if limit < 1 {
		limit = 20
	}
	limit = min(limit, MaxPageLimit)
	offset := (page - 1) * limit

	gifs, err := s.gifRepo.Get(ctx, userId, filter, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("gifRepo.Get: %w: %w", ErrGifFetchFailed, err)
	}
	if gifs == nil {
		gifs = []GifResponse{}
	}

	// Total is the number of matching rows, not the length of this page.
	total := offset + len(gifs)
	if c, ok := s.gifRepo.(gifCounter); ok {
		if total, err = c.Count(ctx, userId, filter); err != nil {
			return nil, fmt.Errorf("gifRepo.Count: %w: %w", ErrGifFetchFailed, err)
		}
	}

	return &GifResult{
		Data:  gifs,
		Page:  page,
		Limit: limit,
		Total: total,
	}, nil
}

// gifCounter is implemented by repositories that can count matching rows.
type gifCounter interface {
	Count(ctx context.Context, userId string, filter string) (int, error)
}

func (s *service) GetByKey(ctx context.Context, userId string, key string) (*GifResponse, error) {
	ownerId, err := s.gifRepo.GetOwner(ctx, key)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("gifRepo.GetOwner: %w: %w", ErrGifNotFound, err)
		}
		return nil, fmt.Errorf("gifRepo.GetOwner: %w", err)
	}

	if ownerId != userId {
		return nil, ErrGifOwnerMismatch
	}

	gif, err := s.gifRepo.GetByKey(ctx, key, false)
	if err != nil {
		return nil, fmt.Errorf("gifRepo.GetByKey: %w: %w", ErrGifFetchFailed, err)
	}
	return &gif, nil
}

func (s *service) GetRecents(ctx context.Context, userId string) ([]GifResponse, error) {
	gifs, err := s.gifRepo.GetRecents(ctx, userId)
	if err != nil {
		return nil, fmt.Errorf("gifRepo.GetRecents: %w: %w", ErrGifFetchFailed, err)
	}
	return gifs, nil
}

// canView reports whether the user may look at a GIF: their own, one
// shared with them that has not expired, or a public one. When it had to
// load the GIF to decide, it returns it so callers need not load it again.
func (s *service) canView(ctx context.Context, userId string, key string) (*GifResponse, error) {
	ownerId, err := s.gifRepo.GetOwner(ctx, key)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("gifRepo.GetOwner: %w: %w", ErrGifNotFound, err)
		}
		return nil, fmt.Errorf("gifRepo.GetOwner: %w", err)
	}
	if ownerId == userId {
		return nil, nil
	}
	if s.shareRepo != nil {
		sharedBy, err := s.shareRepo.GetOwner(ctx, userId, key)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("shareRepo.GetOwner: %w", err)
		}
		if err == nil && sharedBy == ownerId {
			return nil, nil
		}
	}
	gif, err := s.gifRepo.GetByKey(ctx, key, false)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("gifRepo.GetByKey: %w: %w", ErrGifNotFound, err)
		}
		return nil, fmt.Errorf("gifRepo.GetByKey: %w: %w", ErrGifFetchFailed, err)
	}
	if !gif.IsPublic {
		return nil, ErrGifOwnerMismatch
	}
	return &gif, nil
}

// GetGifThumbnail returns a short-lived URL for a GIF's thumbnail.
func (s *service) GetGifThumbnail(ctx context.Context, userId string, key string) (string, error) {
	loaded, err := s.canView(ctx, userId, key)
	if err != nil {
		return "", err
	}
	if loaded == nil {
		gif, err := s.gifRepo.GetByKey(ctx, key, false)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", fmt.Errorf("gifRepo.GetByKey: %w: %w", ErrGifNotFound, err)
			}
			return "", fmt.Errorf("gifRepo.GetByKey: %w: %w", ErrGifFetchFailed, err)
		}
		loaded = &gif
	}
	if loaded.ThumbnailKey == "" {
		return "", ErrThumbnailNotFound
	}

	url, err := s.storage.GetThumbnailURL(ctx, loaded.ThumbnailKey)
	if err != nil {
		return "", fmt.Errorf("storage.GetThumbnailURL: %w", err)
	}

	return url.String(), nil
}

// GetGifMedia returns a short-lived inline URL for showing a GIF. Unlike
// Download it does not count as a download.
func (s *service) GetGifMedia(ctx context.Context, userId string, key string) (string, error) {
	if _, err := s.canView(ctx, userId, key); err != nil {
		return "", err
	}
	url, err := s.storage.GetStreamURL(ctx, key, 10*time.Minute)
	if err != nil {
		return "", fmt.Errorf("storage.GetStreamURL: %w", err)
	}
	return url.String(), nil
}

func (s *service) Update(ctx context.Context, userId string, key string, _gif GifUpdateRequest, lastUpdatedAt string) (*GifResponse, error) {
	ownerId, err := s.gifRepo.GetOwner(ctx, key)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("gifRepo.GetOwner: %w: %w", ErrGifNotFound, err)
		}
		return nil, fmt.Errorf("gifRepo.GetOwner: %w", err)
	}

	if ownerId != userId {
		return nil, ErrGifOwnerMismatch
	}

	resp, err := s.tnx.WithRC(ctx, func(ctx context.Context) (any, error) {
		resp, err := s.gifRepo.GetByKey(ctx, key, true)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("gifRepo.GetByKey: %w: %w", ErrGifNotFound, err)
			}
			return nil, fmt.Errorf("gifRepo.GetByKey: %w: %w", ErrGifFetchFailed, err)
		}

		curUpdatedAt := resp.UpdatedAt.Format(time.RFC3339Nano)
		if curUpdatedAt != lastUpdatedAt {
			return nil, ErrETagValidationFailed
		}
		updated, err := s.gifRepo.Update(ctx, key, _gif)
		if err != nil {
			return nil, fmt.Errorf("gifRepo.Update: %w", err)
		}
		return updated, nil
	})

	if err != nil {
		return nil, err
	}

	updatedGif, ok := resp.(GifResponse)
	if !ok {
		return nil, fmt.Errorf("gif type assertion failed")
	}

	return &updatedGif, nil
}

func (s *service) Delete(ctx context.Context, userId string, key string) error {
	ownerId, err := s.gifRepo.GetOwner(ctx, key)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("gifRepo.GetOwner: %w: %w", ErrGifNotFound, err)
		}
		return fmt.Errorf("gifRepo.GetOwner: %w", err)
	}
	if ownerId != userId {
		return ErrGifOwnerMismatch
	}
	if err := s.gifRepo.Delete(ctx, key); err != nil {
		return fmt.Errorf("gifRepo.Delete: %w: %w", ErrDeleteByKeyFailed, err)
	}
	if err := s.storage.Delete(ctx, key); err != nil {
		slog.Warn("gif deleted from db but storage delete failed", "key", key, "err", err)
	}
	return nil
}

// Download hands out a short-lived attachment URL and counts the download.
// Allowed for the owner, a recipient of a live share, or anyone when the
// GIF is public.
func (s *service) Download(ctx context.Context, userId, key string) (string, error) {
	if _, err := s.canView(ctx, userId, key); err != nil {
		return "", err
	}

	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	url, err := s.storage.Download(sctx, key, 5*time.Minute)
	if err != nil {
		return "", fmt.Errorf("storage.Download: %w", err)
	}

	// Count only downloads that were actually handed out.
	if err := s.gifRepo.IncrementDownload(ctx, key); err != nil {
		return "", fmt.Errorf("gifRepo.IncrementDownload: %w", err)
	}
	return url.String(), nil
}

func (s *service) Save(ctx context.Context, userId, key string) error {
	owner, err := s.gifRepo.GetOwner(ctx, key)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("gifRepo.GetOwner: %w: %w", ErrGifNotFound, err)
		}
		return fmt.Errorf("gifRepo.GetOwner: %w", err)
	}

	if owner != userId {
		return ErrGifOwnerMismatch
	}

	return s.gifRepo.SaveRecent(ctx, key)
}
