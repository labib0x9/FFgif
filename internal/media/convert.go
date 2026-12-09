package media

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/labib0x9/ffgif/internal/apperr"
	tokenpkg "github.com/labib0x9/ffgif/internal/security/token"

	"github.com/labib0x9/ffgif/internal/account"
	"github.com/labib0x9/ffgif/internal/port/queue"
)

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
