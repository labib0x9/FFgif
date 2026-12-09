package media

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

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

// // key is the gif key
func (s *service) GetGifThumbnail(ctx context.Context, userId string, key string) (string, error) {
	ownerId, err := s.gifRepo.GetOwner(ctx, key)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("gifRepo.GetOwner: %w: %w", ErrGifNotFound, err)
		}
		return "", fmt.Errorf("gifRepo.GetOwner: %w", err)
	}

	if ownerId != userId {
		return "", ErrGifOwnerMismatch
	}
	gif, err := s.gifRepo.GetByKey(ctx, key, false)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("gifRepo.GetByKey: %w: %w", ErrGifNotFound, err)
		}
		return "", fmt.Errorf("gifRepo.GetByKey: %w: %w", ErrGifFetchFailed, err)
	}

	if gif.ThumbnailKey == "" {
		return "", ErrThumbnailNotFound
	}

	url, err := s.storage.GetThumbnailURL(ctx, gif.ThumbnailKey)
	if err != nil {
		return "", fmt.Errorf("storage.GetThumbnailURL: %w", err)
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

func (s *service) Download(ctx context.Context, userId, key string) (string, error) {
	ownerId, err := s.gifRepo.GetOwner(ctx, key)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("gifRepo.GetOwner: %w: %w", ErrGifNotFound, err)
		}
		return "", fmt.Errorf("gifRepo.GetOwner: %w", err)
	}

	sharedOwnerId, err := s.shareRepo.GetOwner(ctx, userId, key)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("shareRepo.GetOwner: %w", err)
	}

	if ownerId != userId && sharedOwnerId != ownerId {
		return "", ErrGifOwnerMismatch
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
