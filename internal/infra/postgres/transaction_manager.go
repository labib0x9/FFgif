package postgres

import (
	"context"
	"database/sql"

	"github.com/jmoiron/sqlx"
)

type txKey struct{}

type txManager struct {
	db *sqlx.DB
}

func NewTxManager(db *sqlx.DB) TxManager {
	return &txManager{
		db: db,
	}
}

func (t *txManager) With(ctx context.Context, fn func(ctx context.Context) (any, error)) (any, error) {
	tx, err := t.db.BeginTxx(ctx, &sql.TxOptions{
		Isolation: sql.LevelRepeatableRead,
	})
	if err != nil {
		return nil, err
	}

	txCtx := context.WithValue(ctx, txKey{}, tx)

	defer func() {
		if p := recover(); p != nil {
			tx.Rollback()
			panic(p)
		}
	}()

	result, err := fn(txCtx)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	return result, tx.Commit()
}

func (t *txManager) WithRC(ctx context.Context, fn func(ctx context.Context) (any, error)) (any, error) {
	tx, err := t.db.BeginTxx(ctx, &sql.TxOptions{
		Isolation: sql.LevelReadCommitted,
	})
	if err != nil {
		return nil, err
	}

	txCtx := context.WithValue(ctx, txKey{}, tx)

	defer func() {
		if p := recover(); p != nil {
			tx.Rollback()
			panic(p)
		}
	}()

	result, err := fn(txCtx)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	return result, tx.Commit()
}

// Get db connection from context, if absent fallback to db
func getDBFromCtx(ctx context.Context, db *sqlx.DB) sqlx.ExtContext {
	if tx, ok := ctx.Value(txKey{}).(*sqlx.Tx); ok {
		return tx
	}
	return db
}

// Conn returns the transaction carried by ctx (see TxManager), or db when
// there is none. Feature stores use it so their queries join the caller's
// transaction.
func Conn(ctx context.Context, db *sqlx.DB) sqlx.ExtContext { return getDBFromCtx(ctx, db) }
