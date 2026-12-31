package share_test

// Edge-case tests for the share service. See tests/EDGE_CASE_TESTS.md.
// Several fail on purpose; each failure is a real bug.

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/labib0x9/ffgif/internal/share"

	"github.com/labib0x9/ffgif/internal/account"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"
)

const (
	ownerID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	gifKey  = "g_output.gif"
)

// tokenStore emulates share_tokens: rows are keyed by whatever CreateByToken
// stored (the hash), and GetByToken matches on exactly that column.
type tokenStore map[string]share.GifTokenResponse

func (d *shareDeps) withTokenStore(ts tokenStore) {
	d.shareRepo.EXPECT().CreateByToken(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, s share.ShareByToken) error {
			ts[s.Token] = share.GifTokenResponse{GifKey: s.GifKey, ExpiresAt: s.ExpiresAt}
			return nil
		}).AnyTimes()
	d.shareRepo.EXPECT().GetByToken(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, tok string) (share.GifTokenResponse, error) {
			r, ok := ts[tok]
			if !ok {
				return share.GifTokenResponse{}, sql.ErrNoRows
			}
			return r, nil
		}).AnyTimes()
}

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	p, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The token handed to the recipient must open the share. CreateByToken
// stores sha256(token) but GetByToken compares the raw token, so every
// public share link 404s.
func TestEdge_ShareLink_TokenReturnedByCreateOpensTheShare(t *testing.T) {
	d := newShareDeps(t)
	ts := tokenStore{}
	d.withTokenStore(ts)
	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gifKey).Return(ownerID, nil).AnyTimes()
	d.queue.EXPECT().PublishEmail(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	raw, err := d.svc.CreateByToken(context.Background(), ownerID, gifKey, "friend@example.com", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("CreateByToken: %v", err)
	}
	got, err := d.svc.GetByToken(context.Background(), raw)
	if err != nil {
		t.Fatalf("GetByToken(raw token from create) = %v: the link sent to the recipient does not open", err)
	}
	if got.GifKey != gifKey {
		t.Errorf("gif_key = %q, want %q", got.GifKey, gifKey)
	}
}

func TestEdge_ShareLink_TokenReturnedByCreateDownloads(t *testing.T) {
	d := newShareDeps(t)
	ts := tokenStore{}
	d.withTokenStore(ts)
	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gifKey).Return(ownerID, nil).AnyTimes()
	d.gifRepo.EXPECT().IncrementDownload(gomock.Any(), gifKey).Return(nil).AnyTimes()
	d.queue.EXPECT().PublishEmail(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	d.storage.EXPECT().Download(gomock.Any(), gifKey, gomock.Any()).Return(mustParse(t, "http://minio/d"), nil).AnyTimes()

	raw, _ := d.svc.CreateByToken(context.Background(), ownerID, gifKey, "friend@example.com", time.Now().Add(time.Hour))
	if _, err := d.svc.DownloadByToken(context.Background(), raw); err != nil {
		t.Errorf("DownloadByToken(raw token) = %v", err)
	}
}

// The stored hash must never work as a bearer token. Whoever can read the
// share_tokens table must not be able to open the share with what they read.
func TestEdge_ShareLink_StoredHashIsNotABearerToken(t *testing.T) {
	d := newShareDeps(t)
	ts := tokenStore{}
	d.withTokenStore(ts)
	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gifKey).Return(ownerID, nil).AnyTimes()
	d.queue.EXPECT().PublishEmail(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	_, _ = d.svc.CreateByToken(context.Background(), ownerID, gifKey, "friend@example.com", time.Now().Add(time.Hour))
	for stored := range ts {
		if _, err := d.svc.GetByToken(context.Background(), stored); err == nil {
			t.Error("the value stored in the database opens the share")
		}
	}
}

func TestEdge_DownloadByToken_MissingTokenIsNotFound(t *testing.T) {
	d := newShareDeps(t)
	d.withTokenStore(tokenStore{})
	_, err := d.svc.DownloadByToken(context.Background(), uuid.NewString())
	if !errors.Is(err, share.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestEdge_DownloadByToken_FailureToMintUrlDoesNotCountADownload(t *testing.T) {
	d := newShareDeps(t)
	d.shareRepo.EXPECT().GetByToken(gomock.Any(), gomock.Any()).
		Return(share.GifTokenResponse{GifKey: gifKey}, nil).AnyTimes()
	d.storage.EXPECT().Download(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, errors.New("minio down")).AnyTimes()
	counted := 0
	d.gifRepo.EXPECT().IncrementDownload(gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, string) error { counted++; return nil }).AnyTimes()

	if _, err := d.svc.DownloadByToken(context.Background(), "tok"); err == nil {
		t.Fatal("download succeeded although storage failed")
	}
	if counted != 0 {
		t.Errorf("download counter incremented %d time(s) for a failed download", counted)
	}
}

func TestEdge_DownloadByToken_HonoursCallerCancellation(t *testing.T) {
	d := newShareDeps(t)
	d.shareRepo.EXPECT().GetByToken(gomock.Any(), gomock.Any()).
		Return(share.GifTokenResponse{GifKey: gifKey}, nil).AnyTimes()
	d.gifRepo.EXPECT().IncrementDownload(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	var sawCancelled bool
	d.storage.EXPECT().Download(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, _ string, _ time.Duration) (*url.URL, error) {
			sawCancelled = ctx.Err() != nil
			return mustParse(t, "http://minio/d"), nil
		}).AnyTimes()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.svc.DownloadByToken(ctx, "tok"); err == nil && !sawCancelled {
		t.Error("storage was called with a live context after the caller cancelled")
	}
}

// A share link that lives for a century is effectively public forever.
func TestEdge_CreateByToken_ExpiryIsBounded(t *testing.T) {
	d := newShareDeps(t)
	d.withTokenStore(tokenStore{})
	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gifKey).Return(ownerID, nil).AnyTimes()
	d.queue.EXPECT().PublishEmail(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	_, err := d.svc.CreateByToken(context.Background(), ownerID, gifKey, "f@example.com", time.Now().AddDate(100, 0, 0))
	if !errors.Is(err, share.ErrInvalidExpiry) {
		t.Errorf("err = %v, want ErrInvalidExpiry for an expiry 100 years out", err)
	}
}

// Once the token row is committed the link exists. A failed notification
// email must not turn that into an error (the handler answers 500 and the
// owner never sees the link).
func TestEdge_CreateByToken_EmailFailureStillReturnsTheLink(t *testing.T) {
	d := newShareDeps(t)
	d.withTokenStore(tokenStore{})
	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gifKey).Return(ownerID, nil).AnyTimes()
	d.queue.EXPECT().PublishEmail(gomock.Any(), gomock.Any()).Return(errors.New("amqp closed")).AnyTimes()

	raw, err := d.svc.CreateByToken(context.Background(), ownerID, gifKey, "f@example.com", time.Now().Add(time.Hour))
	if raw == "" {
		t.Fatal("no token returned")
	}
	if err != nil {
		t.Errorf("err = %v; a committed share link was reported as a failure", err)
	}
}

// Sharing with yourself is a no-op at best and pollutes the "shared with me"
// list at worst.
func TestEdge_Create_CannotShareWithYourself(t *testing.T) {
	d := newShareDeps(t)
	owner := uuid.MustParse(ownerID)
	d.authRepo.EXPECT().GetByEmail(gomock.Any(), "me@example.com").
		Return(account.User{Id: owner, Email: "me@example.com"}, nil).AnyTimes()
	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gifKey).Return(ownerID, nil).AnyTimes()
	created := 0
	d.shareRepo.EXPECT().Create(gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, share.Share) error { created++; return nil }).AnyTimes()

	err := d.svc.Create(context.Background(), ownerID, gifKey, "me@example.com", time.Now().Add(time.Hour))
	if err == nil || created != 0 {
		t.Errorf("self-share accepted (err = %v, rows = %d)", err, created)
	}
}

// Recipient lookup by email must be case-insensitive, like signup should be.
func TestEdge_Create_RecipientEmailIsNormalised(t *testing.T) {
	d := newShareDeps(t)
	var looked string
	d.authRepo.EXPECT().GetByEmail(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, e string) (account.User, error) {
			looked = e
			return account.User{Id: uuid.New()}, nil
		}).AnyTimes()
	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gifKey).Return(ownerID, nil).AnyTimes()
	d.shareRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	_ = d.svc.Create(context.Background(), ownerID, gifKey, " Friend@Example.COM ", time.Now().Add(time.Hour))
	if looked != "friend@example.com" {
		t.Errorf("recipient looked up as %q, want %q", looked, "friend@example.com")
	}
}
