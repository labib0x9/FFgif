package postgres

import "context"

// TxManager runs a function in a transaction. Stores pick the transaction
// up from the context through Conn.
//
//go:generate mockgen -source=tx.go -destination=mocks/mock_tx_manager.go -package=mocks
type TxManager interface {
	With(ctx context.Context, fn func(ctx context.Context) (any, error)) (any, error)
	WithRC(ctx context.Context, fn func(ctx context.Context) (any, error)) (any, error)
}
