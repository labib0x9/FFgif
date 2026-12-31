package friend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/labib0x9/ffgif/internal/infra/postgres"
)

type Service interface {
	SendRequest(ctx context.Context, requesterID, addresseeID string) (Friendship, error)
	Accept(ctx context.Context, id string, actingUserID string) (Friendship, error)
	Reject(ctx context.Context, id string, actingUserID string) error
	Remove(ctx context.Context, id string, actingUserID string) error
	ListFriends(ctx context.Context, userID string) ([]FriendResponse, error)
	ListPendingIncoming(ctx context.Context, userID string) ([]FriendResponse, error)
}

type service struct {
	repo Repository
}

func NewService(repo Repository) Service {
	return &service{repo: repo}
}

func (s *service) SendRequest(ctx context.Context, requesterID, addresseeID string) (Friendship, error) {
	if requesterID == addresseeID {
		return Friendship{}, ErrCannotFriendSelf
	}
	exists, err := s.repo.Exists(ctx, requesterID, addresseeID)
	if err != nil {
		return Friendship{}, fmt.Errorf("repo.Exists: %w", err)
	}
	if exists {
		return Friendship{}, ErrAlreadyExists
	}
	f, err := s.repo.Create(ctx, requesterID, addresseeID)
	switch {
	case err == nil:
		return f, nil
	case postgres.IsForeignKeyViolation(err):
		// The addressee does not exist.
		return Friendship{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	case postgres.IsUniqueViolation(err):
		// Lost a race with an identical or crossed request; the pair index
		// in the database is what makes this exact.
		return Friendship{}, fmt.Errorf("%w: %w", ErrAlreadyExists, err)
	default:
		return Friendship{}, fmt.Errorf("repo.Create: %w", err)
	}
}

// pendingFor loads a friendship that actingUserID may answer: it must exist,
// involve them, be addressed to them and still be pending. Users who are not
// part of it get ErrNotFound, so ids of others' friendships reveal nothing.
func (s *service) pendingFor(ctx context.Context, id, actingUserID string) (Friendship, error) {
	f, err := s.load(ctx, id, actingUserID)
	if err != nil {
		return Friendship{}, err
	}
	if f.AddresseeID != actingUserID {
		return Friendship{}, ErrNotAuthorized
	}
	if f.Status != StatusPending {
		return Friendship{}, ErrNotFound
	}
	return f, nil
}

func (s *service) load(ctx context.Context, id, actingUserID string) (Friendship, error) {
	f, err := s.repo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || postgres.IsInvalidText(err) {
			return Friendship{}, ErrNotFound
		}
		return Friendship{}, fmt.Errorf("repo.GetByID: %w", err)
	}
	if f.RequesterID != actingUserID && f.AddresseeID != actingUserID {
		return Friendship{}, ErrNotFound
	}
	return f, nil
}

func (s *service) Accept(ctx context.Context, id string, actingUserID string) (Friendship, error) {
	if _, err := s.pendingFor(ctx, id, actingUserID); err != nil {
		return Friendship{}, err
	}
	// The repository only moves a pending row, so a concurrent reject or
	// accept makes this ErrNoRows.
	f, err := s.repo.UpdateStatus(ctx, id, StatusAccepted, actingUserID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Friendship{}, ErrNotFound
		}
		return Friendship{}, fmt.Errorf("repo.UpdateStatus: %w", err)
	}
	return f, nil
}

func (s *service) Reject(ctx context.Context, id string, actingUserID string) error {
	if _, err := s.pendingFor(ctx, id, actingUserID); err != nil {
		return err
	}
	return s.delete(ctx, id, actingUserID)
}

// Remove ends a friendship or withdraws a request; either side may do it.
func (s *service) Remove(ctx context.Context, id string, actingUserID string) error {
	if _, err := s.load(ctx, id, actingUserID); err != nil {
		return err
	}
	return s.delete(ctx, id, actingUserID)
}

func (s *service) delete(ctx context.Context, id, actingUserID string) error {
	if err := s.repo.Delete(ctx, id, actingUserID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("repo.Delete: %w", err)
	}
	return nil
}

func (s *service) ListFriends(ctx context.Context, userID string) ([]FriendResponse, error) {
	out, err := s.repo.ListFriends(ctx, userID)
	if out == nil {
		out = []FriendResponse{}
	}
	return out, err
}

func (s *service) ListPendingIncoming(ctx context.Context, userID string) ([]FriendResponse, error) {
	out, err := s.repo.ListPendingIncoming(ctx, userID)
	if out == nil {
		out = []FriendResponse{}
	}
	return out, err
}
