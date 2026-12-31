package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/labib0x9/ffgif/internal/share"

	"github.com/labib0x9/ffgif/internal/media"

	"github.com/labib0x9/ffgif/internal/account"

	"github.com/labib0x9/ffgif/config"
	"github.com/labib0x9/ffgif/internal/infra/ffmpeg"
	"github.com/labib0x9/ffgif/internal/infra/mailer"
	"github.com/labib0x9/ffgif/internal/infra/minio"
	"github.com/labib0x9/ffgif/internal/infra/postgres"
	"github.com/labib0x9/ffgif/internal/infra/rabbitmq"
	"github.com/labib0x9/ffgif/internal/infra/redis"
	"github.com/labib0x9/ffgif/internal/infra/redis/cache"
	"github.com/labib0x9/ffgif/internal/worker"
)

func main() {
	os.Exit(run())
}

func run() int {
	cnf := config.GetConfig()
	if err := cnf.ValidateWorker(); err != nil {
		slog.Error("config", "err", err)
		return 1
	}

	mailer := mailer.NewSmtpMailer(cnf)

	rabbitMq, err := rabbitmq.NewRabbitMQ(cnf.RabbitMq)
	if err != nil {
		slog.Error("rabbitmq", "err", err)
		return 1
	}
	defer rabbitMq.Close()

	redisClient := redis.Client(cnf.Redis)
	defer redisClient.Close()

	dbConn := postgres.NewPostgresConn(cnf.PostgreSQL)
	defer dbConn.Close()

	minioClient := minio.NewMinio(cnf.Minio)
	minioPresignedClient := minio.NewPublicMinio(cnf.Minio)

	cacheRepo := cache.NewCache(redisClient)
	storageRepo := minio.NewStorageRepository(minioClient, minioPresignedClient, cnf.Minio)

	quotaRepo := account.NewQuotaRepository(dbConn)
	shareRepo := share.NewShareRepository(dbConn)
	lastUploadRepo := media.NewLastVideoRepository(dbConn)
	gifRepo := media.NewGifRepository(dbConn)
	jobRepo := media.NewJobRepository(dbConn)

	ffmpeg := ffmpeg.NewFmegWithLimit(storageRepo, cnf.Minio.MaxUploadBytes)
	tnx := postgres.NewTxManager(dbConn)

	mediaService := media.NewService(quotaRepo, gifRepo, shareRepo, lastUploadRepo, jobRepo, storageRepo, tnx, rabbitMq, cacheRepo, ffmpeg, cnf)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	workers := []struct {
		name        string
		concurrency int
		run         func(context.Context, string, int) error
	}{
		{"email-worker", 10, worker.NewEmailWorker(rabbitMq, mailer).Run},
		{"convert-worker", 2, worker.NewVideoWorker(mediaService, rabbitMq).Run},
		{"processing-worker", 3, worker.NewProcessingWorker(mediaService, rabbitMq).Run},
	}

	var wg sync.WaitGroup
	for _, w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			supervise(ctx, w.name, w.concurrency, w.run)
		}()
	}

	<-ctx.Done()
	slog.Info("shutting down workers...")
	wg.Wait()
	slog.Info("all workers exited cleanly")
	return 0
}

// supervise runs a worker until ctx ends, restarting it with backoff when
// it returns early (for example after its channel closed during a broker
// restart), so one failure does not leave the queue without consumers.
func supervise(ctx context.Context, name string, concurrency int, run func(context.Context, string, int) error) {
	backoff := time.Second
	for {
		started := time.Now()
		err := run(ctx, name, concurrency)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		slog.Error("worker stopped; restarting", "worker", name, "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}
