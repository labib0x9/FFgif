package account

import (
	"context"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/labib0x9/ffgif/internal/infra/postgres"
)

type authRepo struct {
	db *sqlx.DB
}

func NewAuthRepository(
	db *sqlx.DB,
) AuthRepository {
	return &authRepo{
		db: db,
	}
}

func (r *authRepo) GetByEmail(ctx context.Context, email string) (User, error) {
	db := postgres.Conn(ctx, r.db)
	query := `select * from users where lower(email) = lower($1)`
	var user User
	if err := sqlx.GetContext(ctx, db, &user, query, email); err != nil {
		return User{}, err
	}
	return user, nil
}

func (r *authRepo) GetById(ctx context.Context, id uuid.UUID) (User, error) {
	db := postgres.Conn(ctx, r.db)
	query := `select * from users where id = $1`
	var user User
	if err := sqlx.GetContext(ctx, db, &user, query, id); err != nil {
		return User{}, err
	}
	return user, nil
}

func (r *authRepo) Create(ctx context.Context, user User) (User, error) {
	db := postgres.Conn(ctx, r.db)
	query := `insert into 
		users(username, fullname, email, password_hash, is_verified, role, deleted_at)
		values(:username, :fullname, :email, :password_hash, :is_verified, :role, :deleted_at)
		returning id, username, fullname, email, is_verified, role, created_at
	`

	rows, err := sqlx.NamedQueryContext(ctx, db, query, user)
	if err != nil {
		return User{}, err
	}
	defer rows.Close()

	var created User
	if rows.Next() {
		if err := rows.StructScan(&created); err != nil {
			return User{}, err
		}
	}
	return created, nil
}

func (r *authRepo) DeleteById(ctx context.Context, id uuid.UUID) error {
	db := postgres.Conn(ctx, r.db)
	query := `delete from users where id = $1`
	_, err := db.ExecContext(ctx, query, id)
	return err
}

func (r *authRepo) DeleteByEmail(ctx context.Context, email string) error {
	db := postgres.Conn(ctx, r.db)
	query := `delete from users where lower(email) = lower($1)`
	_, err := db.ExecContext(ctx, query, email)
	return err
}

func (r *authRepo) UpdatePassword(ctx context.Context, id uuid.UUID, passHash string) error {
	db := postgres.Conn(ctx, r.db)
	query := `update users set password_hash = $1 where id = $2`
	_, err := db.ExecContext(ctx, query, passHash, id)
	return err
}

func (r *authRepo) SetVerified(ctx context.Context, userId uuid.UUID) error {
	db := postgres.Conn(ctx, r.db)
	query := `update users set is_verified = true where id = $1`
	_, err := db.ExecContext(ctx, query, userId)
	return err
}

type verifierRepo struct {
	db *sqlx.DB
}

func NewVerifierRepo(
	db *sqlx.DB,
) VerifierRepository {
	return &verifierRepo{
		db: db,
	}
}

func (r *verifierRepo) Create(ctx context.Context, verifier Verifier) error {
	db := postgres.Conn(ctx, r.db)
	query := `insert into 
		verifier(user_id, token_hash)
		values(:user_id, :token_hash)
	`

	_, err := sqlx.NamedExecContext(ctx, db, query, verifier)
	return err
}

func (r *verifierRepo) GetByHash(ctx context.Context, tokenHash string) (Verifier, error) {
	db := postgres.Conn(ctx, r.db)
	query := `select * from verifier where token_hash = $1 and expire_at > now()`
	var verifier Verifier
	if err := sqlx.GetContext(ctx, db, &verifier, query, tokenHash); err != nil {
		return Verifier{}, err
	}
	return verifier, nil
}

func (r *verifierRepo) GetById(ctx context.Context, userId uuid.UUID) (Verifier, error) {
	db := postgres.Conn(ctx, r.db)
	query := `select * from verifier where user_id = $1`
	var verifier Verifier
	if err := sqlx.GetContext(ctx, db, &verifier, query, userId); err != nil {
		return Verifier{}, err
	}
	return verifier, nil
}

func (r *verifierRepo) Delete(ctx context.Context, id int64) error {
	db := postgres.Conn(ctx, r.db)
	query := `delete from verifier where id = $1`
	_, err := db.ExecContext(ctx, query, id)
	return err
}

type reseterRepo struct {
	db *sqlx.DB
}

func NewReseterRepo(
	db *sqlx.DB,
) ReseterRepository {
	return &reseterRepo{
		db: db,
	}
}

func (r *reseterRepo) GetById(ctx context.Context, id uuid.UUID) (Reseter, error) {
	db := postgres.Conn(ctx, r.db)
	query := `select * from reseter where user_id = $1 and expire_at > now()`
	var reseter Reseter
	if err := sqlx.GetContext(ctx, db, &reseter, query, id); err != nil {
		return Reseter{}, err
	}
	return reseter, nil
}

func (r *reseterRepo) Create(ctx context.Context, reseter Reseter) error {
	db := postgres.Conn(ctx, r.db)
	query := `insert into 
		reseter(user_id, token_hash)
		values(:user_id, :token_hash)
		on conflict (user_id) do update
		set token_hash = EXCLUDED.token_hash,
			used = false,
			created_at = now(),
			expire_at = now() + interval '15 minutes'
	`

	_, err := sqlx.NamedExecContext(ctx, db, query, reseter)
	return err
}

func (r *reseterRepo) GetByToken(ctx context.Context, token string) (Reseter, error) {
	db := postgres.Conn(ctx, r.db)
	query := `select * from reseter where token_hash = $1 and expire_at > now()`
	var reseter Reseter
	if err := sqlx.GetContext(ctx, db, &reseter, query, token); err != nil {
		return Reseter{}, err
	}
	return reseter, nil
}

func (r *reseterRepo) DeleteById(ctx context.Context, id int64) error {
	db := postgres.Conn(ctx, r.db)
	query := `delete from reseter where id = $1`
	_, err := db.ExecContext(ctx, query, id)
	return err
}

type userRepo struct {
	db *sqlx.DB
}

func NewUserRepository(db *sqlx.DB) UserRepository {
	return &userRepo{db: db}
}

func (r *userRepo) GetProfile(ctx context.Context, id string, forUpdate bool) (ProfileResponse, error) {
	db := postgres.Conn(ctx, r.db)
	query := `
		select
			u.username, p.profile_pic, u.fullname, u.email, u.is_verified, u.updated_at
		from profiles p
		left join users u
		on
			u.id = p.user_id
		where
		 	u.id = $1
	`
	if forUpdate {
		query += " for update"
	}
	var profile ProfileResponse
	if err := sqlx.GetContext(ctx, db, &profile, query, id); err != nil {
		return ProfileResponse{}, err
	}
	return profile, nil
}

func (r *userRepo) SetProfile(ctx context.Context, profile Profile) error {
	db := postgres.Conn(ctx, r.db)
	query := `insert into 
		profiles(user_id, profile_pic)
		values(:user_id, :profile_pic)
	`

	_, err := sqlx.NamedExecContext(ctx, db, query, profile)
	return err
}

func (r *userRepo) UpdateProfile(ctx context.Context, req ProfileUpdateRequest, userId string) (ProfileResponse, error) {
	db := postgres.Conn(ctx, r.db)
	query := `
		WITH updated_user AS (
			UPDATE users
			SET
				username = COALESCE($1, username),
				fullname = COALESCE($2, fullname),
				updated_at = NOW()
			WHERE id = $3
			RETURNING id, username, fullname, email, is_verified, updated_at
		),
		updated_profile AS (
			UPDATE profiles
			SET
				profile_pic = COALESCE($4, profile_pic),
				updated_at = NOW()
			WHERE user_id = $3
			RETURNING user_id, profile_pic
		)
		SELECT u.username, u.fullname, u.email, u.is_verified, p.profile_pic, u.updated_at
		FROM updated_user u
		LEFT JOIN updated_profile p ON p.user_id = u.id
	`

	var resp ProfileResponse
	err := sqlx.GetContext(ctx, db, &resp, query, req.Username, req.Fullname, userId, req.ProfilePic)
	if err != nil {
		return ProfileResponse{}, err
	}
	return resp, nil
}

func (r *userRepo) ChangePassword(ctx context.Context, userId string, hash string) error {
	db := postgres.Conn(ctx, r.db)
	query1 := `
	update users 
	set
		password_hash = $1,
		updated_at = NOW()
	where id = $2
	`
	_, err := db.ExecContext(ctx, query1, hash, userId)
	if err != nil {
		return err
	}
	return nil
}

// ListObjectKeys returns every storage key the user's rows refer to: GIFs,
// their thumbnails and the last converted upload.
func (r *userRepo) ListObjectKeys(ctx context.Context, userId uuid.UUID) ([]string, error) {
	db := postgres.Conn(ctx, r.db)
	query := `
		select key from gifs where user_id = $1
		union select thumbnail_key from gifs where user_id = $1 and thumbnail_key <> ''
		union select file_key from last_upload where user_id = $1 and file_key <> ''
		union select thumbnail_url from last_upload where user_id = $1 and coalesce(thumbnail_url, '') <> ''
	`
	var keys []string
	if err := sqlx.SelectContext(ctx, db, &keys, query, userId); err != nil {
		return nil, err
	}
	return keys, nil
}

// NewObjectLister returns the repository as the lister account deletion
// uses to find the user's storage objects.
func NewObjectLister(db *sqlx.DB) interface {
	ListObjectKeys(ctx context.Context, userId uuid.UUID) ([]string, error)
} {
	return &userRepo{db: db}
}

type quotaRepo struct {
	db *sqlx.DB
}

func NewQuotaRepository(db *sqlx.DB) QuotaRepository {
	return &quotaRepo{db: db}
}

func (r *quotaRepo) Create(ctx context.Context, quota Quota) error {
	db := postgres.Conn(ctx, r.db)
	query := `insert into 
		quota(user_id)
		values(:user_id)
	`

	_, err := sqlx.NamedExecContext(ctx, db, query, quota)
	return err
}

func (r *quotaRepo) GetById(ctx context.Context, userId string) (*Quota, error) {
	db := postgres.Conn(ctx, r.db)
	query := `select * from quota where user_id = $1`
	var quota Quota
	if err := sqlx.GetContext(ctx, db, &quota, query, userId); err != nil {
		return nil, err
	}
	return &quota, nil
}

func (r *quotaRepo) IncrementUsage(ctx context.Context, userId string, addBytes int, addGifCount int) (bool, error) {
	db := postgres.Conn(ctx, r.db)
	query := `
		UPDATE quota
		SET used_bytes = used_bytes + $1, gif_count = gif_count + $2
		WHERE user_id = $3
		  AND used_bytes + $1 <= total_bytes
		  AND gif_count + $2 <= gif_limit
	`
	res, err := db.ExecContext(ctx, query, addBytes, addGifCount, userId)
	if err != nil {
		return false, err
	}
	rowsAffected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return rowsAffected > 0, nil
}
