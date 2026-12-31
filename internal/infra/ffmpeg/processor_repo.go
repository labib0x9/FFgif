package ffmpeg

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	tokenpkg "github.com/labib0x9/ffgif/internal/security/token"

	"github.com/labib0x9/ffgif/internal/media"
)

type fmeg struct {
	minio    media.StorageRepository
	maxInput int64
}

func NewFmeg(minioRepo media.StorageRepository) media.VideoProcessor {
	return &fmeg{minio: minioRepo}
}

// NewFmegWithLimit refuses raw uploads larger than maxInput bytes before
// downloading them, so an oversized upload costs no disk or CPU.
func NewFmegWithLimit(minioRepo media.StorageRepository, maxInput int64) media.VideoProcessor {
	return &fmeg{minio: minioRepo, maxInput: maxInput}
}

// workDir creates a private directory for one job. File names inside it are
// fixed, so no user-supplied key ever becomes part of a path, and concurrent
// jobs on the same source never share files. The caller removes it.
func workDir(prefix string) (string, error) {
	return os.MkdirTemp("", "ffgif-"+prefix+"-")
}

func (f *fmeg) Process(ctx context.Context, JobId string, Key string, Start float32, End float32, Width int, FPS int, Loop bool) (*media.JobResult, error) {
	dir, err := workDir("job")
	if err != nil {
		return nil, fmt.Errorf("create work dir: %w", err)
	}
	defer os.RemoveAll(dir)

	inputPath := filepath.Join(dir, "input.mp4")
	outputPath := filepath.Join(dir, "output.gif")
	palettePath := filepath.Join(dir, "palette.png")
	thumbPath := filepath.Join(dir, "thumb.jpg")

	if err := f.minio.DownloadLocal(ctx, Key, inputPath); err != nil {
		return nil, fmt.Errorf("download failed: %w", err)
	}

	if FPS == 0 {
		FPS = 10
	}
	if Width == 0 {
		Width = 480
	}

	loop := "-1"
	if Loop {
		loop = "0"
	}

	runner := NewGifConverter(ctx, inputPath, outputPath, palettePath, Width, FPS, Start, End, loop)
	if err := runner.Run(); err != nil {
		return nil, fmt.Errorf("gif conversion failed: %w", err)
	}

	videoThumbGenerator := NewThumbGenerator(ctx, inputPath, thumbPath, Start+1.0)
	if err := videoThumbGenerator.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg failed to generate thumbnail from video: %w", err)
	}

	gifKey := tokenpkg.GenerateRandomID().String() + "_output.gif"
	if err := f.minio.Upload(ctx, gifKey, outputPath, "image/gif"); err != nil {
		return nil, fmt.Errorf("gif upload failed: %w", err)
	}

	thumbKey := "thumbnail_" + tokenpkg.GenerateRandomID().String() + ".jpg"
	if err := f.minio.Upload(ctx, thumbKey, thumbPath, "image/jpeg"); err != nil {
		_ = f.minio.Delete(ctx, gifKey)
		return nil, fmt.Errorf("thumbnail upload failed: %w", err)
	}

	return &media.JobResult{
		GifKey:   gifKey,
		ThumbKey: thumbKey,
	}, nil
}

// PreProcess downloads an upload, validates it with ffprobe, remuxes or
// transcodes it to mp4, makes a thumbnail and stores both.
func (f *fmeg) PreProcess(ctx context.Context, key string) (*media.PreProcessResult, error) {
	if f.maxInput > 0 {
		info, err := f.minio.StatRaw(ctx, key)
		if err != nil {
			return nil, fmt.Errorf("stat upload: %w", err)
		}
		if info.Size > f.maxInput {
			// The upload will never be accepted; free the space now.
			_ = f.minio.DeleteRaw(ctx, key)
			return nil, fmt.Errorf("%w: %w: %d bytes, limit %d", media.ErrInvalidMedia, media.ErrTooLarge, info.Size, f.maxInput)
		}
	}

	dir, err := workDir("upload")
	if err != nil {
		return nil, fmt.Errorf("create work dir: %w", err)
	}
	defer os.RemoveAll(dir)

	inputPath := filepath.Join(dir, "raw")
	outputPath := filepath.Join(dir, "converted.mp4")
	thumbPath := filepath.Join(dir, "thumb.jpg")

	if err := f.minio.DownloadLocalRawVideo(ctx, key, inputPath); err != nil {
		return nil, fmt.Errorf("download failed: %w", err)
	}

	result, err := NewProbeExtractor(ctx, inputPath).Run()
	if err != nil {
		return nil, err
	}
	if !result.IsValid() {
		return nil, fmt.Errorf("%w: not a recognised video", media.ErrInvalidMedia)
	}

	mp4Converter := NewMp4Converter(ctx, inputPath, outputPath, result.Stream[0].CodecName)
	if err := mp4Converter.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg failed to convert raw video to mp4: %w", err)
	}

	videoThumbGenerator := NewThumbGenerator(ctx, outputPath, thumbPath, 1.0)
	if err := videoThumbGenerator.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg failed to generate thumbnail from raw video: %w", err)
	}

	result, err = NewProbeExtractor(ctx, outputPath).Run()
	if err != nil {
		return nil, err
	}
	if !result.IsValid() {
		return nil, fmt.Errorf("%w: conversion produced no valid video", media.ErrInvalidMedia)
	}

	videoKey := "converted_" + tokenpkg.GenerateRandomID().String() + ".mp4"
	if err := f.minio.Upload(ctx, videoKey, outputPath, "video/mp4"); err != nil {
		return nil, fmt.Errorf("converted video upload failed: %w", err)
	}

	thumbKey := "thumbnail_" + tokenpkg.GenerateRandomID().String() + ".jpg"
	if err := f.minio.Upload(ctx, thumbKey, thumbPath, "image/jpeg"); err != nil {
		_ = f.minio.Delete(ctx, videoKey)
		return nil, fmt.Errorf("thumbnail upload failed: %w", err)
	}

	return &media.PreProcessResult{
		VideoKey:     videoKey,
		ThumbnailKey: thumbKey,
		ContentType:  "video/mp4",
		Size:         result.Format.Size,
		Duration:     result.Format.Duration,
	}, nil
}
