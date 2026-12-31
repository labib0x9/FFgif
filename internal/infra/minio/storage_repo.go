package minio

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/labib0x9/ffgif/internal/media"

	"github.com/labib0x9/ffgif/config"
	"github.com/minio/minio-go/v7"
	minio_go "github.com/minio/minio-go/v7"
)

type storageRepo struct {
	client          *minio.Client
	presignedClient *minio.Client
	cnf             *config.Minio
}

func NewStorageRepository(client *minio.Client, presignedClient *minio.Client, cnf *config.Minio) media.StorageRepository {
	return &storageRepo{
		client:          client,
		presignedClient: presignedClient,
		cnf:             cnf,
	}
}

// create url, directly upload on temporary bucket
func (u *storageRepo) Create(ctx context.Context, key string, expirey time.Duration) (*url.URL, error) {
	return u.presignedClient.PresignedPutObject(ctx, u.cnf.TempBucket, key, expirey)
}

// CreateSized signs Content-Length into the URL, so the storage server
// rejects a body of any other size.
func (u *storageRepo) CreateSized(ctx context.Context, key string, expirey time.Duration, size int64) (*url.URL, error) {
	hdr := http.Header{}
	hdr.Set("Content-Length", strconv.FormatInt(size, 10))
	return u.presignedClient.PresignHeader(ctx, http.MethodPut, u.cnf.TempBucket, key, expirey, nil, hdr)
}

func (u *storageRepo) StatRaw(ctx context.Context, key string) (media.Info, error) {
	info, err := u.client.StatObject(ctx, u.cnf.TempBucket, key, minio_go.StatObjectOptions{})
	return media.Info{Size: info.Size, ContentType: info.ContentType, UploadedAt: info.LastModified}, err
}

func (u *storageRepo) DeleteRaw(ctx context.Context, key string) error {
	return u.client.RemoveObject(ctx, u.cnf.TempBucket, key, minio_go.RemoveObjectOptions{})
}

// contentDisposition quotes the file name (RFC 6266) so a key can never
// inject extra header parameters.
func contentDisposition(kind, key string) string {
	return kind + `; filename="` + strings.NewReplacer(`"`, "", `\`, "", "\r", "", "\n", "").Replace(key) + `"`
}

func (u *storageRepo) Download(ctx context.Context, key string, expirey time.Duration) (*url.URL, error) {
	values := url.Values{}
	values.Add("response-content-disposition", contentDisposition("attachment", key))
	return u.presignedClient.PresignedGetObject(ctx, u.cnf.StorageBucket, key, expirey, values)
}

func (u *storageRepo) GetStreamURL(ctx context.Context, key string, expiry time.Duration) (*url.URL, error) {
	values := url.Values{}
	values.Set("response-content-disposition", contentDisposition("inline", key))
	return u.presignedClient.PresignedGetObject(ctx, u.cnf.StorageBucket, key, expiry, values)
}

func (u *storageRepo) GetThumbnailURL(ctx context.Context, key string) (*url.URL, error) {
	values := url.Values{}
	values.Set("response-content-type", "image/jpeg")
	values.Set("response-cache-control", "public, max-age=604800, immutable")
	return u.presignedClient.PresignedGetObject(ctx, u.cnf.StorageBucket, key, 30*time.Second, values)
}

func (u *storageRepo) IsExists(ctx context.Context, key string) (bool, error) {
	info, err := u.client.StatObject(ctx, u.cnf.StorageBucket, key, minio_go.StatObjectOptions{})
	if err != nil {
		return false, err
	}
	if info.Size == 0 {
		return false, err
	}
	return true, nil
}

func (u *storageRepo) Delete(ctx context.Context, key string) error {
	return u.client.RemoveObject(ctx, u.cnf.StorageBucket, key, minio_go.RemoveObjectOptions{})
}

func (u *storageRepo) Status(ctx context.Context, key string) (media.Info, error) {
	info, err := u.client.StatObject(ctx, u.cnf.StorageBucket, key, minio_go.StatObjectOptions{})

	return media.Info{
		Size:        info.Size,
		ContentType: info.ContentType,
		UploadedAt:  info.LastModified,
	}, err
}

func (u *storageRepo) DownloadLocalRawVideo(ctx context.Context, key, destPath string) error {
	return u.client.FGetObject(ctx, u.cnf.TempBucket, key, destPath, minio_go.GetObjectOptions{})
}

func (u *storageRepo) DownloadLocal(ctx context.Context, key, destPath string) error {
	return u.client.FGetObject(ctx, u.cnf.StorageBucket, key, destPath, minio_go.GetObjectOptions{})
}

func (u *storageRepo) Upload(ctx context.Context, key, filePath, contentType string) error {
	var err error
	backoff := 100 * time.Millisecond
	for attempt := range 3 {
		_, err = u.client.FPutObject(ctx, u.cnf.StorageBucket, key, filePath,
			minio_go.PutObjectOptions{
				ContentType: contentType,
			},
		)
		if err == nil {
			return nil
		}
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
			backoff *= 2
		}
	}
	return err
}

// Healthy checks that the storage bucket is reachable.
func (u *storageRepo) Healthy(ctx context.Context) error {
	ok, err := u.client.BucketExists(ctx, u.cnf.StorageBucket)
	if err == nil && !ok {
		err = fmt.Errorf("bucket %q does not exist", u.cnf.StorageBucket)
	}
	return err
}
