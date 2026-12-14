package media

//go:generate mockgen -source=service.go -destination=mocks/mock_media_service.go -package=mocks

import (
	"context"

	"github.com/labib0x9/ffgif/internal/infra/postgres"

	"github.com/labib0x9/ffgif/config"
	"github.com/labib0x9/ffgif/internal/account"
	"github.com/labib0x9/ffgif/internal/port/cache"
	"github.com/labib0x9/ffgif/internal/port/queue"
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
