package media

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"
	"github.com/labib0x9/ffgif/internal/infra/postgres"
)

type gifRepo struct {
	db *sqlx.DB
}

func NewGifRepository(db *sqlx.DB) GifRepository {
	return &gifRepo{
		db: db,
	}
}

func (r *gifRepo) Create(ctx context.Context, gif Gif) error {
	db := postgres.Conn(ctx, r.db)
	query := `insert into 
		gifs(user_id, key, thumbnail_key, url, name, file_size_bytes, width, height, duration_seconds, is_public)
		values(:user_id, :key, :thumbnail_key, :url, :name, :file_size_bytes, :width, :height, :duration_seconds, :is_public)
	`

	_, err := sqlx.NamedExecContext(ctx, db, query, gif)
	return err
}

func (r *gifRepo) Get(ctx context.Context, user_id string, status string, limit int, offset int) ([]GifResponse, error) {
	db := postgres.Conn(ctx, r.db)
	query := `
		select
			name, thumbnail_key, url, key, status, persist, download, file_size_bytes, width, height, duration_seconds, is_public, created_at, updated_at
		from
			gifs
		where user_id = $1`

	val := []GifResponse{}
	query += statusFilter + ` order by created_at desc limit $3 offset $4`
	if err := sqlx.SelectContext(ctx, db, &val, query, user_id, status, limit, offset); err != nil {
		return []GifResponse{}, err
	}
	return val, nil
}

// statusFilter narrows a query on gifs by the $2 filter: "all", "private" or
// "public". A GIF is public if either flag says so; Update keeps them in step.
const statusFilter = `
		and (
			$2 = 'all'
			or ($2 = 'public' and (status = 'public' or is_public))
			or ($2 = 'private' and status <> 'public' and not is_public)
		)`

// Count returns how many of the user's GIFs match the filter.
func (r *gifRepo) Count(ctx context.Context, user_id string, status string) (int, error) {
	db := postgres.Conn(ctx, r.db)
	query := `select count(*) from gifs where user_id = $1` + statusFilter
	var n int
	if err := sqlx.GetContext(ctx, db, &n, query, user_id, status); err != nil {
		return 0, err
	}
	return n, nil
}

func (r *gifRepo) GetOwner(ctx context.Context, key string) (string, error) {
	db := postgres.Conn(ctx, r.db)
	query := `select user_id from gifs where key = $1`
	var userId string
	if err := sqlx.GetContext(ctx, db, &userId, query, key); err != nil {
		return "", err
	}
	return userId, nil
}

func (r *gifRepo) GetByKey(ctx context.Context, key string, forUpdate bool) (GifResponse, error) {
	db := postgres.Conn(ctx, r.db)
	query := `
		select
			name, thumbnail_key, url, key, status, persist, download, file_size_bytes, width, height, duration_seconds, is_public, created_at, updated_at
		from
			gifs
		where key = $1`
	if forUpdate {
		query += " for update"
	}
	var val GifResponse
	if err := sqlx.GetContext(ctx, db, &val, query, key); err != nil {
		return GifResponse{}, err
	}
	return val, nil
}

func (r *gifRepo) GetRecents(ctx context.Context, user_id string) ([]GifResponse, error) {
	db := postgres.Conn(ctx, r.db)
	query := `
		select
			name, thumbnail_key, url, key, status, persist, download, file_size_bytes, width, height, duration_seconds, is_public, created_at, updated_at
		from
			gifs
		where user_id = $1
		order by created_at desc
        limit 20`

	var val []GifResponse
	if err := sqlx.SelectContext(ctx, db, &val, query, user_id); err != nil {
		return []GifResponse{}, err
	}
	return val, nil
}

func (r *gifRepo) Delete(ctx context.Context, key string) error {
	db := postgres.Conn(ctx, r.db)
	query := `delete from gifs where key = $1`
	_, err := db.ExecContext(ctx, query, key)
	return err
}

func (r *gifRepo) Update(ctx context.Context, key string, req GifUpdateRequest) (GifResponse, error) {
	db := postgres.Conn(ctx, r.db)
	query := `
		update gifs
		set
			name       = COALESCE($1, name),
			status     = COALESCE($2, CASE WHEN $4::boolean THEN 'public' WHEN NOT $4::boolean THEN 'private' END, status),
			persist    = COALESCE($3, persist),
			is_public  = COALESCE($4, $2::text = 'public', is_public),
			updated_at = NOW()
		where key = $5
		returning key, name, status, persist, url, thumbnail_key, download, file_size_bytes, width, height, duration_seconds, is_public, created_at, updated_at
	`

	var resp GifResponse
	if err := sqlx.GetContext(ctx, db, &resp, query, req.Name, req.Status, req.Persist, req.IsPublic, key); err != nil {
		return GifResponse{}, err
	}
	return resp, nil
}

func (r *gifRepo) SaveRecent(ctx context.Context, key string) error {
	db := postgres.Conn(ctx, r.db)
	query := `UPDATE gifs SET persist = TRUE, updated_at = NOW() WHERE key = $1`
	_, err := db.ExecContext(ctx, query, key)
	return err
}

func (r *gifRepo) IncrementDownload(ctx context.Context, key string) error {
	db := postgres.Conn(ctx, r.db)
	query := `UPDATE gifs SET download = download + 1, updated_at = NOW() WHERE key = $1`
	_, err := db.ExecContext(ctx, query, key)
	return err
}

type lastVideoRepo struct {
	db *sqlx.DB
}

func NewLastVideoRepository(db *sqlx.DB) LastVideoRepository {
	return &lastVideoRepo{db: db}
}

func (l *lastVideoRepo) Create(ctx context.Context, upload LastUpload) error {
	db := postgres.Conn(ctx, l.db)
	query := `
        INSERT INTO last_upload
            (user_id, file_key, file_name, content_type, size_bytes, duration_sec, thumbnail_url, uploaded_at, updated_at)
        VALUES
            (:user_id, :file_key, :file_name, :content_type, :size_bytes, :duration_sec, :thumbnail_url, :uploaded_at, NOW())
        ON CONFLICT (user_id) DO UPDATE SET
            file_key      = EXCLUDED.file_key,
            file_name     = EXCLUDED.file_name,
            content_type  = EXCLUDED.content_type,
            size_bytes    = EXCLUDED.size_bytes,
            thumbnail_url = EXCLUDED.thumbnail_url,
            duration_sec  = EXCLUDED.duration_sec,
            uploaded_at   = EXCLUDED.uploaded_at,
            updated_at    = NOW()
    `
	_, err := sqlx.NamedExecContext(ctx, db, query, upload)
	if err != nil {
		return fmt.Errorf("lastVideoRepo.Create: %w", err)
	}
	return nil
}

func (l *lastVideoRepo) GetLastVideo(ctx context.Context, user_id string) (LastUploadResponse, error) {
	db := postgres.Conn(ctx, l.db)
	query := `
		select
			user_id, file_key, file_name, content_type, size_bytes, duration_sec, uploaded_at, thumbnail_url
		from last_upload
		where user_id = $1
	`
	var value LastUploadResponse
	if err := sqlx.GetContext(ctx, db, &value, query, user_id); err != nil {
		return LastUploadResponse{}, err
	}
	return value, nil
}

type jobRepo struct {
	db *sqlx.DB
}

func NewJobRepository(db *sqlx.DB) JobRepository {
	return &jobRepo{db: db}
}

func (r *jobRepo) Create(ctx context.Context, j Job) error {
	db := postgres.Conn(ctx, r.db)
	query := `
		INSERT INTO jobs (id, user_id, type, status, progress, error_message, result_key, created_at, updated_at)
		VALUES (:id, :user_id, :type, :status, :progress, :error_message, :result_key, NOW(), NOW())
		ON CONFLICT (id) DO UPDATE SET
			status = EXCLUDED.status,
			progress = EXCLUDED.progress,
			error_message = EXCLUDED.error_message,
			result_key = EXCLUDED.result_key,
			updated_at = NOW()
	`
	_, err := sqlx.NamedExecContext(ctx, db, query, j)
	return err
}

func (r *jobRepo) GetByID(ctx context.Context, id string) (*Job, error) {
	db := postgres.Conn(ctx, r.db)
	query := `SELECT id, user_id, type, status, progress, error_message, result_key, created_at, updated_at FROM jobs WHERE id = $1`
	var j Job
	if err := sqlx.GetContext(ctx, db, &j, query, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrJobNotFound
		}
		return nil, err
	}
	return &j, nil
}

func (r *jobRepo) UpdateStatus(ctx context.Context, id string, status string, progress int, resultKey string, errMsg string) error {
	db := postgres.Conn(ctx, r.db)
	query := `
		UPDATE jobs
		SET status = $1, progress = $2, result_key = $3, error_message = $4, updated_at = NOW()
		WHERE id = $5
	`
	_, err := db.ExecContext(ctx, query, status, progress, resultKey, errMsg, id)
	return err
}

func (r *jobRepo) GetByUserID(ctx context.Context, userID string, limit, offset int) ([]Job, error) {
	db := postgres.Conn(ctx, r.db)
	query := `
		SELECT id, user_id, type, status, progress, error_message, result_key, created_at, updated_at
		FROM jobs
		WHERE user_id = $1
		ORDER BY created_at DESC
		LIMIT $2 OFFSET $3
	`
	var list []Job
	if err := sqlx.SelectContext(ctx, db, &list, query, userID, limit, offset); err != nil {
		return []Job{}, err
	}
	return list, nil
}
