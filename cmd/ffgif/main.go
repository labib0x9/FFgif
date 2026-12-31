package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/labib0x9/ffgif/internal/security/jwt"
	"github.com/labib0x9/ffgif/internal/security/password"

	"github.com/labib0x9/ffgif/internal/health"
	"github.com/labib0x9/ffgif/internal/httpx"
	"github.com/labib0x9/ffgif/internal/server"

	"github.com/labib0x9/ffgif/internal/share"

	"github.com/labib0x9/ffgif/internal/media"

	"github.com/labib0x9/ffgif/internal/account"

	"github.com/labib0x9/ffgif/internal/friend"

	"github.com/go-playground/validator/v10"
	"github.com/labib0x9/ffgif/config"
	"github.com/labib0x9/ffgif/internal/infra/ffmpeg"
	"github.com/labib0x9/ffgif/internal/infra/minio"
	"github.com/labib0x9/ffgif/internal/infra/postgres"
	"github.com/labib0x9/ffgif/internal/infra/rabbitmq"
	"github.com/labib0x9/ffgif/internal/infra/redis"
	"github.com/labib0x9/ffgif/internal/infra/redis/cache"
	ratelimitter "github.com/labib0x9/ffgif/internal/infra/redis/rate_limiter"
)

func main() {
	run()
	os.Exit(exitCode)
}

var exitCode int

func run() {
	cnf := config.GetConfig()
	if err := cnf.ValidateAPI(); err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}

	dbConn := postgres.NewPostgresConn(cnf.PostgreSQL)
	defer dbConn.Close()

	redisClient := redis.Client(cnf.Redis)
	defer redisClient.Close()

	minioClient := minio.NewMinio(cnf.Minio)
	minioPresignedClient := minio.NewPublicMinio(cnf.Minio)
	rabbitMq, err := rabbitmq.NewRabbitMQ(cnf.RabbitMq)
	if err != nil {
		slog.Error("rabbitmq", "err", err)
		os.Exit(1)
	}
	defer rabbitMq.Close()

	cacheRepo := cache.NewCache(redisClient)
	limiterRepo := ratelimitter.NewRateLimiter(redisClient)

	storageRepo := minio.NewStorageRepository(minioClient, minioPresignedClient, cnf.Minio)

	authRepo := account.NewAuthRepository(dbConn)
	userRepo := account.NewUserRepository(dbConn)
	verifierRepo := account.NewVerifierRepo(dbConn)
	reseterRepo := account.NewReseterRepo(dbConn)
	quotaRepo := account.NewQuotaRepository(dbConn)

	lastUploadRepo := media.NewLastVideoRepository(dbConn)
	gifRepo := media.NewGifRepository(dbConn)
	shareRepo := share.NewShareRepository(dbConn)
	friendRepo := friend.NewPostgresRepository(dbConn)
	jobRepo := media.NewJobRepository(dbConn)

	jwtProvider := jwt.NewJwt(cnf.JwtSecret)
	hasher := password.NewHasher(cnf.HashPepper, cnf.BcryptCost)
	middlewares := httpx.NewMiddlewares(cnf, cacheRepo, *jwtProvider).WithAuthLimits(
		// Credential and mail-sending routes: 10 per minute per IP, 5 per
		// 15 minutes per email address.
		httpx.NewRateLimiterPer(limiterRepo, "auth_ip", 10, time.Minute).WithTrustProxy(cnf.TrustProxy),
		httpx.NewRateLimiterPer(limiterRepo, "auth_email", 5, 15*time.Minute),
	)
	validate := validator.New()
	ffmpeg := ffmpeg.NewFmegWithLimit(storageRepo, cnf.Minio.MaxUploadBytes)

	tnx := postgres.NewTxManager(dbConn)

	authService := account.NewAuthService(authRepo, verifierRepo, userRepo, reseterRepo, quotaRepo, cacheRepo, rabbitMq, *jwtProvider, *hasher, tnx)
	mediaService := media.NewService(quotaRepo, gifRepo, shareRepo, lastUploadRepo, jobRepo, storageRepo, tnx, rabbitMq, cacheRepo, ffmpeg, cnf)
	shareService := share.NewService(authRepo, gifRepo, shareRepo, storageRepo, rabbitMq)
	friendService := friend.NewService(friendRepo)
	userService := account.NewUserService(userRepo, quotaRepo, authRepo, tnx, *hasher,
		account.WithSessions(cacheRepo),
		account.WithObjectCleanup(account.NewObjectLister(dbConn), storageRepo),
	)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	authHandler := account.NewAuthHandler(authService, middlewares, validate)
	mediaHandler := media.NewHandler(mediaService, middlewares, validate)
	shareHandler := share.NewHandler(shareService, middlewares, validate)
	friendHandler := friend.NewHandler(friendService, middlewares, validate)
	userHandler := account.NewUserHandler(userService, middlewares, validate)
	healthHandler := health.NewHandler(storageRepo, dbConn, rabbitMq, cacheRepo)

	server := server.NewServer(
		authHandler,
		mediaHandler,
		shareHandler,
		friendHandler,
		userHandler,
		healthHandler,
	)

	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Start(limiterRepo, cnf) }()

	select {
	case err := <-serveErr:
		if err != nil {
			slog.Error("http server stopped", "err", err)
			exitCode = 1
			return
		}
	case <-ctx.Done():
	}

	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil {
		slog.Error("http server shutdown", "err", err)
		exitCode = 1
	}
}
