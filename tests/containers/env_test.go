// Package containers_test holds end-to-end tests that run the real API
// against throwaway Postgres, Redis, RabbitMQ and MinIO containers started
// with testcontainers-go. See tests/EDGE_CASE_TESTS.md.
//
// Requirements: a running Docker daemon. Without one every test is skipped.
//
//	go test ./tests/containers/... -v
//
// The containers are started once per package run and shared by all tests.
// Every test creates its own users (unique emails), so tests do not depend
// on each other's data.
package containers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labib0x9/ffgif/internal/security/jwt"
	"github.com/labib0x9/ffgif/internal/security/password"

	"github.com/labib0x9/ffgif/internal/health"
	"github.com/labib0x9/ffgif/internal/httpx"

	"github.com/labib0x9/ffgif/internal/share"

	"github.com/labib0x9/ffgif/internal/media"

	"github.com/labib0x9/ffgif/internal/account"

	"github.com/labib0x9/ffgif/internal/friend"

	"github.com/go-playground/validator/v10"
	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	miniogo "github.com/minio/minio-go/v7"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/testcontainers/testcontainers-go"
	tcminio "github.com/testcontainers/testcontainers-go/modules/minio"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	tcrabbit "github.com/testcontainers/testcontainers-go/modules/rabbitmq"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/labib0x9/ffgif/config"
	"github.com/labib0x9/ffgif/internal/infra/ffmpeg"
	minioinfra "github.com/labib0x9/ffgif/internal/infra/minio"
	postgresinfra "github.com/labib0x9/ffgif/internal/infra/postgres"
	rabbitinfra "github.com/labib0x9/ffgif/internal/infra/rabbitmq"
	redisinfra "github.com/labib0x9/ffgif/internal/infra/redis"
	"github.com/labib0x9/ffgif/internal/infra/redis/cache"
	ratelimiter "github.com/labib0x9/ffgif/internal/infra/redis/rate_limiter"
	"github.com/labib0x9/ffgif/internal/port/queue"
)

const (
	pgImage     = "postgres:16-alpine"
	redisImage  = "redis:7-alpine"
	rabbitImage = "rabbitmq:3-management-alpine"
	minioImage  = "minio/minio:RELEASE.2024-01-16T16-07-38Z"

	// maxUploadBytes is deliberately small so the size-ceiling test can
	// upload "too much" without moving 100 MB around.
	maxUploadBytes = 1 << 20
)

type env struct {
	cfg    *config.Config
	db     *sqlx.DB
	minio  *miniogo.Client
	amqp   *amqp.Connection
	server *httptest.Server
	pgDSN  string

	mailMu sync.Mutex
	mail   map[string]string // "<to>|<type>" -> latest token
}

var (
	shared     *env
	sharedErr  error
	once       sync.Once
	containers []testcontainers.Container
)

func TestMain(m *testing.M) {
	code := m.Run()
	for _, c := range containers {
		_ = testcontainers.TerminateContainer(c)
	}
	os.Exit(code)
}

// setup returns the shared environment, starting it on first use. It skips
// the test when Docker is unavailable and fails it when startup breaks.
func setup(t *testing.T) *env {
	t.Helper()
	testcontainers.SkipIfProviderIsNotHealthy(t)
	once.Do(func() { shared, sharedErr = start() })
	if sharedErr != nil {
		t.Fatalf("starting containers: %v", sharedErr)
	}
	return shared
}

func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func start() (*env, error) {
	ctx := context.Background()

	pg, err := tcpostgres.Run(ctx, pgImage,
		tcpostgres.WithDatabase("ffgif"), tcpostgres.WithUsername("ffgif"), tcpostgres.WithPassword("secret"),
		tcpostgres.BasicWaitStrategies())
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", err)
	}
	containers = append(containers, pg)
	rd, err := tcredis.Run(ctx, redisImage)
	if err != nil {
		return nil, fmt.Errorf("redis: %w", err)
	}
	containers = append(containers, rd)
	rmq, err := tcrabbit.Run(ctx, rabbitImage, tcrabbit.WithAdminUsername("guest"), tcrabbit.WithAdminPassword("guest"))
	if err != nil {
		return nil, fmt.Errorf("rabbitmq: %w", err)
	}
	containers = append(containers, rmq)
	mn, err := tcminio.Run(ctx, minioImage, tcminio.WithUsername("minioadmin"), tcminio.WithPassword("minioadmin"))
	if err != nil {
		return nil, fmt.Errorf("minio: %w", err)
	}
	containers = append(containers, mn)

	pgHost, _ := pg.Host(ctx)
	pgPort, _ := pg.MappedPort(ctx, "5432/tcp")
	redisURL, _ := rd.ConnectionString(ctx)
	rmqHost, _ := rmq.Host(ctx)
	rmqPort, _ := rmq.MappedPort(ctx, "5672/tcp")
	minioAddr, _ := mn.ConnectionString(ctx)

	cfg := &config.Config{
		Version: "test", Addr: "127.0.0.1", Port: 0, Service: "ffgif-test",
		JwtSecret: []byte("testcontainers-secret-key-0123456789"), BcryptCost: 4, HashPepper: "test-pepper",
		PostgreSQL: &config.PostgreSQL{
			User: "ffgif", Pass: "secret", Addr: pgHost, Port: pgPort.Port(), DatabaseName: "ffgif",
			SslMode: "disable", SuperUser: "ffgif", SuperDatabase: "postgres",
		},
		Redis: &config.Redis{Addr: strings.TrimPrefix(redisURL, "redis://")},
		Minio: &config.Minio{
			Endpoint: minioAddr, PublicEndpoint: minioAddr, RootUser: "minioadmin", RootPass: "minioadmin",
			PresignedUser: "minioadmin", PresignedPass: "minioadmin",
			TempBucket: "uploads", StorageBucket: "storage", TTL: 1, MaxUploadBytes: maxUploadBytes,
			ExchangeQueue: "notify.upload.exchange", Allowed: []string{"http://localhost:3000"},
		},
		RabbitMq: &config.RabbitMq{Addr: fmt.Sprintf("%s:%s", rmqHost, rmqPort.Port()), User: "guest", Pass: "guest"},
	}

	e := &env{cfg: cfg, mail: map[string]string{}}
	e.pgDSN = fmt.Sprintf("postgres://ffgif:secret@%s:%s/ffgif?sslmode=disable", pgHost, pgPort.Port())

	if err := migrateUp(e.pgDSN); err != nil {
		return nil, fmt.Errorf("migrations: %w", err)
	}
	e.db = postgresinfra.NewPostgresConn(cfg.PostgreSQL)

	minioClient := minioinfra.NewMinio(cfg.Minio)
	for _, b := range []string{cfg.Minio.TempBucket, cfg.Minio.StorageBucket} {
		if err := minioClient.MakeBucket(ctx, b, miniogo.MakeBucketOptions{}); err != nil {
			return nil, fmt.Errorf("make bucket %s: %w", b, err)
		}
	}
	e.minio = minioClient

	rabbit, err := rabbitinfra.NewRabbitMQ(cfg.RabbitMq)
	if err != nil {
		return nil, fmt.Errorf("rabbit connect: %w", err)
	}
	if err := rabbitinfra.Setup(rabbit, cfg.Minio); err != nil {
		return nil, fmt.Errorf("rabbit setup: %w", err)
	}
	e.amqp, err = amqp.Dial(fmt.Sprintf("amqp://guest:guest@%s/", cfg.RabbitMq.Addr))
	if err != nil {
		return nil, fmt.Errorf("amqp dial: %w", err)
	}

	e.server = httptest.NewServer(buildAPI(cfg, e.db, minioClient, rabbit))
	return e, nil
}

func newMigrator(dsn string) (*migrate.Migrate, error) {
	return migrate.New("file://"+filepath.Join(repoRoot(), "migrations"), dsn)
}

func migrateUp(dsn string) error {
	m, err := newMigrator(dsn)
	if err != nil {
		return err
	}
	defer m.Close()
	if err := m.Up(); err != nil && err != migrate.ErrNoChange {
		return err
	}
	return nil
}

// buildAPI wires the API like cmd/ffgif/main.go and
// internal/server/server.go, minus the listener, with limits high
// enough that tests do not trip them (except where a test sets its own).
func buildAPI(cnf *config.Config, db *sqlx.DB, minioClient *miniogo.Client, rabbit queue.Queue) http.Handler {
	redisClient := redisinfra.Client(cnf.Redis)
	cacheRepo := cache.NewCache(redisClient)
	limiterRepo := ratelimiter.NewRateLimiter(redisClient)
	storageRepo := minioinfra.NewStorageRepository(minioClient, minioinfra.NewPublicMinio(cnf.Minio), cnf.Minio)

	authRepo := account.NewAuthRepository(db)
	userRepo := account.NewUserRepository(db)
	verifierRepo := account.NewVerifierRepo(db)
	reseterRepo := account.NewReseterRepo(db)
	quotaRepo := account.NewQuotaRepository(db)
	lastUploadRepo := media.NewLastVideoRepository(db)
	gifRepo := media.NewGifRepository(db)
	shareRepo := share.NewShareRepository(db)
	friendRepo := friend.NewPostgresRepository(db)
	jobRepo := media.NewJobRepository(db)

	jwtProvider := jwt.NewJwt(cnf.JwtSecret)
	hasher := password.NewHasher(cnf.HashPepper, cnf.BcryptCost)
	mws := httpx.NewMiddlewares(cnf, cacheRepo, *jwtProvider)
	validate := validator.New()
	tnx := postgresinfra.NewTxManager(db)
	proc := ffmpeg.NewFmegWithLimit(storageRepo, cnf.Minio.MaxUploadBytes)

	authSvc := account.NewAuthService(authRepo, verifierRepo, userRepo, reseterRepo, quotaRepo, cacheRepo, rabbit, *jwtProvider, *hasher, tnx)
	mediaSvc := media.NewService(quotaRepo, gifRepo, shareRepo, lastUploadRepo, jobRepo, storageRepo, tnx, rabbit, cacheRepo, proc, cnf)
	shareSvc := share.NewService(authRepo, gifRepo, shareRepo, storageRepo, rabbit)
	friendSvc := friend.NewService(friendRepo)
	userSvc := account.NewUserService(userRepo, quotaRepo, authRepo, tnx, *hasher,
		account.WithSessions(cacheRepo), account.WithObjectCleanup(account.NewObjectLister(db), storageRepo))

	httpx.InitAllowedOrigins(cnf)
	manager := httpx.NewManager()
	manager.Use(httpx.RequestId, httpx.SecurityHeaders, httpx.Cors, httpx.Preflight, httpx.Logger,
		httpx.NewRateLimiter(limiterRepo, 1000, 1000).Limit(), httpx.MaxBody(httpx.DefaultMaxBody))

	mux := http.NewServeMux()
	account.NewAuthHandler(authSvc, mws, validate).RegisterRoutes(mux, manager)
	media.NewHandler(mediaSvc, mws, validate).RegisterRoutes(mux, manager)
	share.NewHandler(shareSvc, mws, validate).RegisterRoutes(mux, manager)
	friend.NewHandler(friendSvc, mws, validate).RegisterRoutes(mux, manager)
	account.NewUserHandler(userSvc, mws, validate).RegisterRoutes(mux, manager)
	health.NewHandler(storageRepo, db, rabbit, cacheRepo).RegisterRoutes(mux, manager)
	return manager.WrapMux(mux)
}

// ---------------------------------------------------------------------------
// HTTP helpers
// ---------------------------------------------------------------------------

type resp struct {
	code   int
	body   []byte
	header http.Header
}

func (r resp) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatalf("response is not a JSON object (%d): %s", r.code, r.body)
	}
	return m
}

func (r resp) String() string { return fmt.Sprintf("%d %s", r.code, strings.TrimSpace(string(r.body))) }

func (e *env) call(t *testing.T, method, path, token string, body any) resp {
	t.Helper()
	var rdr io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rdr = strings.NewReader(b)
	default:
		buf, _ := json.Marshal(b)
		rdr = bytes.NewReader(buf)
	}
	req, _ := http.NewRequest(method, e.server.URL+path, rdr)
	if rdr != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := e.server.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{code: res.StatusCode, body: b, header: res.Header}
}

// ---------------------------------------------------------------------------
// Email capture: drains email.queue and indexes tokens by recipient and type.
// ---------------------------------------------------------------------------

func (e *env) emailToken(t *testing.T, to, kind string) string {
	t.Helper()
	ch, err := e.amqp.Channel()
	if err != nil {
		t.Fatalf("amqp channel: %v", err)
	}
	defer ch.Close()
	key := to + "|" + kind
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for {
			d, ok, err := ch.Get(rabbitinfra.EmailQueue, true)
			if err != nil {
				t.Fatalf("amqp get: %v", err)
			}
			if !ok {
				break
			}
			var m queue.EmailMessage
			if json.Unmarshal(d.Body, &m) == nil {
				e.mailMu.Lock()
				e.mail[m.To+"|"+m.Name] = m.Token
				e.mailMu.Unlock()
			}
		}
		e.mailMu.Lock()
		tok, ok := e.mail[key]
		e.mailMu.Unlock()
		if ok {
			return tok
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no %q email for %s within 10s", kind, to)
	return ""
}

// ---------------------------------------------------------------------------
// Users and seed data
// ---------------------------------------------------------------------------

type user struct {
	id, email, password, token string
}

const defaultPassword = "Passw0rd!x"

func uniqueEmail(prefix string) string {
	return fmt.Sprintf("%s-%s@example.com", prefix, uuid.NewString()[:8])
}

// newUser signs up, verifies through the emailed link and logs in.
func (e *env) newUser(t *testing.T, prefix string) user {
	t.Helper()
	u := user{email: uniqueEmail(prefix), password: defaultPassword}
	r := e.call(t, "POST", "/v1/auth/signup", "", map[string]string{
		"username": "u" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), "fullname": "Test " + prefix,
		"email": u.email, "password": u.password, "confirm_password": u.password,
	})
	if r.code != http.StatusCreated {
		t.Fatalf("signup %s: %s", u.email, r)
	}
	tok := e.emailToken(t, u.email, "signup")
	if r := e.call(t, "GET", "/v1/auth/verify?token="+tok, "", nil); r.code != http.StatusOK {
		t.Fatalf("verify %s: %s", u.email, r)
	}
	u.token, u.id = e.login(t, u.email, u.password)
	return u
}

func (e *env) login(t *testing.T, email, pw string) (token, id string) {
	t.Helper()
	r := e.call(t, "POST", "/v1/auth/login", "", map[string]string{"email": email, "password": pw})
	if r.code != http.StatusOK {
		t.Fatalf("login %s: %s", email, r)
	}
	m := r.json(t)
	return m["token"].(string), m["id"].(string)
}

// seedGif inserts a GIF row (and optionally a real object) owned by userID.
func (e *env) seedGif(t *testing.T, userID string, public bool, withObject bool) string {
	t.Helper()
	key := uuid.NewString() + "_output.gif"
	status := "private"
	if public {
		status = "public"
	}
	_, err := e.db.Exec(`insert into gifs(user_id, key, url, thumbnail_key, status, is_public, name)
		values ($1, $2, $2, '', $3, $4, $5)`, userID, key, status, public, "seed "+status)
	if err != nil {
		t.Fatalf("seed gif: %v", err)
	}
	if withObject {
		data := []byte("GIF89a")
		if _, err := e.minio.PutObject(context.Background(), e.cfg.Minio.StorageBucket, key,
			bytes.NewReader(data), int64(len(data)), miniogo.PutObjectOptions{ContentType: "image/gif"}); err != nil {
			t.Fatalf("seed object: %v", err)
		}
	}
	return key
}

// seedConvertedVideo records a processed upload for userID, as the
// pre-processing worker would.
func (e *env) seedConvertedVideo(t *testing.T, userID string) string {
	t.Helper()
	key := "converted_" + uuid.NewString() + ".mp4"
	_, err := e.db.Exec(`insert into last_upload(user_id, file_key, content_type, size_bytes)
		values ($1, $2, 'video/mp4', 1024)
		on conflict (user_id) do update set file_key = excluded.file_key`, userID, key)
	if err != nil {
		t.Fatalf("seed last_upload: %v", err)
	}
	return key
}
