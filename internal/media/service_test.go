package media_test

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labib0x9/ffgif/internal/apperr"

	pgmocks "github.com/labib0x9/ffgif/internal/infra/postgres/mocks"

	sharemocks "github.com/labib0x9/ffgif/internal/share/mocks"

	"github.com/labib0x9/ffgif/internal/media"
	mediamocks "github.com/labib0x9/ffgif/internal/media/mocks"

	"github.com/labib0x9/ffgif/internal/account"
	accountmocks "github.com/labib0x9/ffgif/internal/account/mocks"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"

	"github.com/labib0x9/ffgif/config"
	portcache "github.com/labib0x9/ffgif/internal/port/cache"
	cachemocks "github.com/labib0x9/ffgif/internal/port/cache/mocks"
	"github.com/labib0x9/ffgif/internal/port/queue"
	queuemocks "github.com/labib0x9/ffgif/internal/port/queue/mocks"
)

type mediaDeps struct {
	authRepo      *accountmocks.MockAuthRepository
	profileRepo   *accountmocks.MockUserRepository
	quotaRepo     *accountmocks.MockQuotaRepository
	gifRepo       *mediamocks.MockGifRepository
	shareRepo     *sharemocks.MockShareRepository
	lastVideoRepo *mediamocks.MockLastVideoRepository
	jobRepo       *mediamocks.MockJobRepository
	storage       *mediamocks.MockStorageRepository
	tnx           *pgmocks.MockTxManager
	queue         *queuemocks.MockQueue
	cache         *cachemocks.MockCache
	processor     *mediamocks.MockVideoProcessor
	svc           media.Service
}

func newMediaDeps(t *testing.T) *mediaDeps {
	t.Helper()
	ctrl := gomock.NewController(t)
	d := &mediaDeps{
		authRepo:      accountmocks.NewMockAuthRepository(ctrl),
		profileRepo:   accountmocks.NewMockUserRepository(ctrl),
		quotaRepo:     accountmocks.NewMockQuotaRepository(ctrl),
		gifRepo:       mediamocks.NewMockGifRepository(ctrl),
		shareRepo:     sharemocks.NewMockShareRepository(ctrl),
		lastVideoRepo: mediamocks.NewMockLastVideoRepository(ctrl),
		jobRepo:       mediamocks.NewMockJobRepository(ctrl),
		storage:       mediamocks.NewMockStorageRepository(ctrl),
		tnx:           pgmocks.NewMockTxManager(ctrl),
		queue:         queuemocks.NewMockQueue(ctrl),
		cache:         cachemocks.NewMockCache(ctrl),
		processor:     mediamocks.NewMockVideoProcessor(ctrl),
	}
	d.svc = media.NewService(
		d.quotaRepo, d.gifRepo, d.shareRepo,
		d.lastVideoRepo, d.jobRepo, d.storage, d.tnx, d.queue, d.cache, d.processor,
		&config.Config{},
	)
	return d
}

func (d *mediaDeps) passthroughRC(times int) {
	d.tnx.EXPECT().
		WithRC(gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, fn func(context.Context) (any, error)) (any, error) {
			return fn(ctx)
		}).
		Times(times)
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", raw, err)
	}
	return u
}

// gifUpdateMatcher asserts the *contents* of the update request reaching the
// repository, so a handler that drops the body cannot pass unnoticed.
type gifUpdateMatcher struct {
	name    *string
	status  *string
	persist *bool
	got     media.GifUpdateRequest
}

func (m *gifUpdateMatcher) Matches(x any) bool {
	r, ok := x.(media.GifUpdateRequest)
	if !ok {
		return false
	}
	m.got = r
	eqStr := func(a, b *string) bool {
		if a == nil || b == nil {
			return a == b
		}
		return *a == *b
	}
	eqBool := func(a, b *bool) bool {
		if a == nil || b == nil {
			return a == b
		}
		return *a == *b
	}
	return eqStr(m.name, r.Name) && eqStr(m.status, r.Status) && eqBool(m.persist, r.Persist)
}

func (m *gifUpdateMatcher) String() string {
	s := "media.GifUpdateRequest{"
	if m.name != nil {
		s += "Name:" + *m.name
	}
	if m.status != nil {
		s += " Status:" + *m.status
	}
	s += "}"
	return s
}

func strptr(s string) *string { return &s }
func boolptr(b bool) *bool    { return &b }

// ===========================================================================
// Update
// ===========================================================================

func TestUpdate_ForwardsEveryRequestedFieldToTheRepository(t *testing.T) {
	d := newMediaDeps(t)
	d.passthroughRC(1)
	now := time.Now().UTC()
	etag := now.Format(time.RFC3339Nano)

	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Eq("gif-1")).Return("user-1", nil).Times(1)
	d.gifRepo.EXPECT().
		GetByKey(gomock.Any(), gomock.Eq("gif-1"), gomock.Eq(true)).
		Return(media.GifResponse{Key: "gif-1", Name: "old.gif", UpdatedAt: now}, nil).
		Times(1)

	// The exact fields the caller asked for must arrive at the repo — not a
	// zero-value struct.
	d.gifRepo.EXPECT().
		Update(gomock.Any(), gomock.Eq("gif-1"), &gifUpdateMatcher{
			name:    strptr("new.gif"),
			status:  strptr("ready"),
			persist: boolptr(true),
		}).
		Return(media.GifResponse{Key: "gif-1", Name: "new.gif", Status: "ready", Persist: true}, nil).
		Times(1)

	req := media.GifUpdateRequest{
		Name: strptr("new.gif"), Status: strptr("ready"), Persist: boolptr(true),
	}
	got, err := d.svc.Update(context.Background(), "user-1", "gif-1", req, etag)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got.Name != "new.gif" {
		t.Errorf("Name = %q, want new.gif", got.Name)
	}
}

// IDOR: user B must not be able to rename or unpublish user A's GIF.
func TestUpdate_NonOwnerIsRejectedBeforeAnyWrite(t *testing.T) {
	d := newMediaDeps(t)

	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Eq("victims-gif")).
		Return("victim-user", nil).Times(1)

	// WithRC / GetByKey / Update must not be reached.
	_, err := d.svc.Update(context.Background(), "attacker", "victims-gif",
		media.GifUpdateRequest{Name: strptr("pwned.gif")}, "etag")
	if !errors.Is(err, media.ErrGifOwnerMismatch) {
		t.Errorf("err = %v, want ErrGifOwnerMismatch", err)
	}
}

// Optimistic concurrency: a stale If-Match must abort the write.
func TestUpdate_StaleETagAbortsTheWrite(t *testing.T) {
	d := newMediaDeps(t)
	d.passthroughRC(1)

	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any()).Return("user-1", nil).Times(1)
	d.gifRepo.EXPECT().
		GetByKey(gomock.Any(), gomock.Eq("gif-1"), gomock.Eq(true)).
		Return(media.GifResponse{Key: "gif-1", UpdatedAt: time.Now().UTC()}, nil).
		Times(1)

	// Update must not be called.
	_, err := d.svc.Update(context.Background(), "user-1", "gif-1",
		media.GifUpdateRequest{Name: strptr("x.gif")}, "1999-01-01T00:00:00Z")
	if !errors.Is(err, media.ErrETagValidationFailed) {
		t.Errorf("err = %v, want ErrETagValidationFailed", err)
	}
}

func TestUpdate_MissingGif(t *testing.T) {
	d := newMediaDeps(t)
	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Eq("nope")).Return("", sql.ErrNoRows).Times(1)

	_, err := d.svc.Update(context.Background(), "user-1", "nope",
		media.GifUpdateRequest{}, "etag")
	if !errors.Is(err, media.ErrGifNotFound) {
		t.Errorf("err = %v, want ErrGifNotFound", err)
	}
}

// The row is locked FOR UPDATE inside the transaction, so N concurrent renames
// must all be serialised through it and none may panic. Run with -race.
func TestUpdate_ConcurrentRenamesAreSerialised(t *testing.T) {
	d := newMediaDeps(t)
	const n = 12
	now := time.Now().UTC()
	etag := now.Format(time.RFC3339Nano)

	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any()).Return("user-1", nil).Times(n)
	d.tnx.EXPECT().
		WithRC(gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, fn func(context.Context) (any, error)) (any, error) {
			return fn(ctx)
		}).
		Times(n)

	var mu sync.Mutex
	d.gifRepo.EXPECT().
		GetByKey(gomock.Any(), gomock.Any(), gomock.Eq(true)).
		DoAndReturn(func(_ context.Context, _ string, _ bool) (media.GifResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			return media.GifResponse{Key: "gif-1", UpdatedAt: now}, nil
		}).
		Times(n)

	var updates int64
	d.gifRepo.EXPECT().
		Update(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, r media.GifUpdateRequest) (media.GifResponse, error) {
			atomic.AddInt64(&updates, 1)
			return media.GifResponse{Key: "gif-1", Name: *r.Name}, nil
		}).
		Times(n)

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := "rename.gif"
			if _, err := d.svc.Update(context.Background(), "user-1", "gif-1",
				media.GifUpdateRequest{Name: &name}, etag); err != nil {
				t.Errorf("concurrent Update: %v", err)
			}
		}(i)
	}
	wg.Wait()

	if got := atomic.LoadInt64(&updates); got != n {
		t.Errorf("%d updates reached the repo, want %d", got, n)
	}
}

// ===========================================================================
// Status — cache miss must not look like a backend fault
// ===========================================================================

// Upload keys are "<owner uuid>:<random>.<ext>"; only the owner may poll.
const (
	statusUser = "11111111-1111-4111-8111-111111111111"
	statusKey  = statusUser + ":gif-1.mp4"
)

// A cache miss (unknown or long-finished upload) is a status, not a 500.
func TestStatus_CacheMissIsNotAnInternalError(t *testing.T) {
	d := newMediaDeps(t)
	d.cache.EXPECT().Get(gomock.Any(), gomock.Eq("uploading:"+statusKey)).Return("", portcache.ErrCacheMiss).Times(1)

	_, status, err := d.svc.Status(context.Background(), statusUser, statusKey)
	if err != nil {
		t.Fatalf("a cache miss surfaced as an error (%v)", err)
	}
	if status != "failed" {
		t.Errorf("status = %q, want %q for an unknown upload", status, "failed")
	}
}

func TestStatus_BackendOutageStaysAnError(t *testing.T) {
	d := newMediaDeps(t)
	outage := errors.New("dial tcp 127.0.0.1:6379: connect: connection refused")
	d.cache.EXPECT().Get(gomock.Any(), gomock.Eq("uploading:"+statusKey)).Return("", outage).Times(1)

	_, status, err := d.svc.Status(context.Background(), statusUser, statusKey)
	if err == nil {
		t.Fatal("a Redis outage was reported as a normal status")
	}
	if status == "failed" {
		t.Error("a Redis outage was reported to the user as a failed upload")
	}
}

func TestStatus_OkLooksUpTheLastVideo(t *testing.T) {
	d := newMediaDeps(t)
	d.cache.EXPECT().Get(gomock.Any(), gomock.Eq("uploading:"+statusKey)).Return("ok", nil).Times(1)
	d.lastVideoRepo.EXPECT().GetLastVideo(gomock.Any(), gomock.Eq(statusUser)).
		Return(media.LastUploadResponse{FileKey: "converted_abc.mp4"}, nil).Times(1)

	key, status, err := d.svc.Status(context.Background(), statusUser, statusKey)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status != "ok" || key != "converted_abc.mp4" {
		t.Errorf("got (%q, %q), want (converted_abc.mp4, ok)", key, status)
	}
}

func TestStatus_StillUploadingDoesNotTouchTheDatabase(t *testing.T) {
	d := newMediaDeps(t)
	d.cache.EXPECT().Get(gomock.Any(), gomock.Any()).Return("uploading", nil).Times(1)
	// GetLastVideo must not be called.
	_, status, err := d.svc.Status(context.Background(), statusUser, statusKey)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status != "uploading" {
		t.Errorf("status = %q, want uploading", status)
	}
}

func TestStatus_SomeoneElsesUploadIsRejected(t *testing.T) {
	d := newMediaDeps(t)
	// No cache or database call is expected.
	_, _, err := d.svc.Status(context.Background(), uuid.NewString(), statusKey)
	if !errors.Is(err, media.ErrGifOwnerMismatch) {
		t.Errorf("err = %v, want ErrGifOwnerMismatch", err)
	}
}

// ===========================================================================
// ConversionStatus (Postgres is the only record of job state)
// ===========================================================================

func TestConversionStatus_UnknownJobIsDistinguishableFromAnOutage(t *testing.T) {
	t.Run("unknown job id", func(t *testing.T) {
		d := newMediaDeps(t)
		d.jobRepo.EXPECT().GetByID(gomock.Any(), gomock.Eq("no-such-job")).Return(nil, media.ErrJobNotFound).Times(1)
		_, err := d.svc.ConversionStatus(context.Background(), "user-1", "no-such-job")
		if !errors.Is(err, media.ErrJobNotFound) {
			t.Errorf("err = %v, want ErrJobNotFound (404)", err)
		}
	})

	t.Run("backend outage", func(t *testing.T) {
		d := newMediaDeps(t)
		outage := errors.New("connection refused")
		d.jobRepo.EXPECT().GetByID(gomock.Any(), gomock.Eq("job-1")).Return(nil, outage).Times(1)
		_, err := d.svc.ConversionStatus(context.Background(), "user-1", "job-1")
		if err == nil || errors.Is(err, media.ErrJobNotFound) {
			t.Errorf("err = %v; an outage must stay an error distinct from not-found", err)
		}
	})
}

func TestConversionStatus_ReadsTheJobRow(t *testing.T) {
	d := newMediaDeps(t)
	d.jobRepo.EXPECT().GetByID(gomock.Any(), gomock.Eq("job-1")).
		Return(&media.Job{ID: "job-1", UserID: "user-1", Status: "done", ResultKey: "gif-42"}, nil).Times(1)

	res, err := d.svc.ConversionStatus(context.Background(), "user-1", "job-1")
	if err != nil {
		t.Fatalf("ConversionStatus: %v", err)
	}
	if res.Status != "done" || res.GifId != "gif-42" || res.JobId != "job-1" {
		t.Errorf("got %+v, want {JobId:job-1 Status:done GifId:gif-42}", res)
	}
}

func TestConversionStatus_SomeoneElsesJobIsAMismatch(t *testing.T) {
	d := newMediaDeps(t)
	d.jobRepo.EXPECT().GetByID(gomock.Any(), gomock.Eq("job-1")).
		Return(&media.Job{ID: "job-1", UserID: "user-2", Status: "done"}, nil).Times(1)
	if _, err := d.svc.ConversionStatus(context.Background(), "user-1", "job-1"); !errors.Is(err, media.ErrGifOwnerMismatch) {
		t.Errorf("err = %v, want ErrGifOwnerMismatch", err)
	}
}

// ===========================================================================
// Quota enforcement
// ===========================================================================

// EXPECTED TO FAIL: user.QuotaRepository is injected into the media service and
// user.Quota carries UsedBytes/TotalBytes/GifCount/GitCount(gif_limit), but no
// code path in internal/app/media reads any of it. Quota is tracked and shown
// to the user, never enforced — a user at 100% can keep uploading forever.
func TestUpload_IsRejectedWhenTheUserIsOverQuota(t *testing.T) {
	d := newMediaDeps(t)
	userID := uuid.New()

	d.quotaRepo.EXPECT().
		GetById(gomock.Any(), gomock.Eq(userID.String())).
		Return(&account.Quota{
			UserID:     userID,
			UsedBytes:  500 * 1024 * 1024,
			TotalBytes: 500 * 1024 * 1024, // completely full
			GifCount:   50,
			GitLimit:   50,
		}, nil).
		AnyTimes()

	// Handing out a presigned PUT here lets the user write past their quota.
	d.storage.EXPECT().
		Create(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, key string, _ time.Duration) (*url.URL, error) {
			t.Errorf("a presigned upload URL was issued for key %q to a user "+
				"who is at 100%% of their storage quota", key)
			return mustURL(t, "https://storage/put"), nil
		}).
		AnyTimes()
	d.cache.EXPECT().Set(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	_, err := d.svc.Upload(context.Background(), "clip.mp4", userID.String())
	if err == nil {
		t.Error("Upload succeeded for a user who is over quota")
	}
}

// convertUser owns the processed upload "converted_1.mp4". Convert only
// accepts the caller's own last upload.
const (
	convertUser = "22222222-2222-4222-8222-222222222222"
	convertKey  = "converted_1.mp4"
)

func (d *mediaDeps) ownsUpload(userID, key string) {
	d.lastVideoRepo.EXPECT().GetLastVideo(gomock.Any(), gomock.Eq(userID)).
		Return(media.LastUploadResponse{FileKey: key}, nil).AnyTimes()
}

// quotaSlots models quotas.gif_count/gif_limit with the atomic conditional
// UPDATE the real repository does.
func (d *mediaDeps) quotaSlots(used, limit int64) *int64 {
	count := used
	var mu sync.Mutex
	d.quotaRepo.EXPECT().GetById(gomock.Any(), gomock.Any()).
		Return(&account.Quota{GifCount: int(used), GitLimit: int(limit), TotalBytes: 1 << 30}, nil).AnyTimes()
	d.quotaRepo.EXPECT().IncrementUsage(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, _ int, n int) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			if n > 0 && count+int64(n) > limit {
				return false, nil
			}
			count += int64(n)
			return true, nil
		}).AnyTimes()
	return &count
}

// A user at their gif_limit cannot enqueue more conversions.
func TestConvert_IsRejectedWhenTheUserIsAtTheirGifLimit(t *testing.T) {
	d := newMediaDeps(t)
	d.ownsUpload(convertUser, convertKey)
	d.quotaSlots(50, 50)
	// PublishVideo and jobRepo.Create must not be called.

	_, err := d.svc.Convert(context.Background(), convertUser, convertKey, 0, 5, 15, 480, false)
	if !errors.Is(err, account.ErrQuotaExceeded) {
		t.Errorf("err = %v, want ErrQuotaExceeded", err)
	}
}

// N concurrent conversions against one remaining slot: exactly one wins.
func TestConvert_ConcurrentJobsCannotDoubleSpendTheLastQuotaSlot(t *testing.T) {
	d := newMediaDeps(t)
	const n = 20
	d.ownsUpload(convertUser, convertKey)
	d.quotaSlots(49, 50)
	d.jobRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	var published int64
	d.queue.EXPECT().PublishVideo(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ queue.VideoMessage) error {
			atomic.AddInt64(&published, 1)
			return nil
		}).AnyTimes()

	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = d.svc.Convert(context.Background(), convertUser, convertKey, 0, 5, 15, 480, false)
		}()
	}
	wg.Wait()

	if got := atomic.LoadInt64(&published); got != 1 {
		t.Errorf("%d conversion jobs were enqueued against a single remaining quota slot", got)
	}
}

// ===========================================================================
// Convert — job bookkeeping
// ===========================================================================

func TestConvert_PublishesTheRequestedParametersVerbatim(t *testing.T) {
	d := newMediaDeps(t)
	d.ownsUpload(convertUser, convertKey)
	d.quotaSlots(0, 100)

	var jobID string
	d.jobRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil).Times(1)
	d.queue.EXPECT().PublishVideo(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, msg queue.VideoMessage) error {
			jobID = msg.JobId
			if msg.UserID != convertUser {
				t.Errorf("UserID = %q, want %s", msg.UserID, convertUser)
			}
			if msg.Key != convertKey {
				t.Errorf("Key = %q, want %s", msg.Key, convertKey)
			}
			if msg.Start != 1.5 || msg.End != 9.25 {
				t.Errorf("trim = [%v,%v], want [1.5,9.25]", msg.Start, msg.End)
			}
			if msg.Width != 640 || msg.FPS != 24 {
				t.Errorf("got width=%d fps=%d, want 640/24", msg.Width, msg.FPS)
			}
			if !msg.Loop {
				t.Error("Loop was dropped on the way to the queue")
			}
			if msg.Retries != 0 {
				t.Errorf("Retries = %d, want 0 on a fresh job", msg.Retries)
			}
			return nil
		}).Times(1)

	res, err := d.svc.Convert(context.Background(), convertUser, convertKey, 1.5, 9.25, 24, 640, true)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if res.Status != "queued" {
		t.Errorf("Status = %q, want queued", res.Status)
	}
	if res.Id != jobID {
		t.Errorf("returned job id %q != published job id %q", res.Id, jobID)
	}
}

// If the job row cannot be written the job must not be enqueued (nobody
// could ever read its status), and the reserved slot goes back.
func TestConvert_JobRowFailureMeansNothingIsEnqueued(t *testing.T) {
	d := newMediaDeps(t)
	d.ownsUpload(convertUser, convertKey)
	slots := d.quotaSlots(0, 100)
	d.jobRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(errors.New("pq: down")).Times(1)
	// PublishVideo must not be called.

	if _, err := d.svc.Convert(context.Background(), convertUser, convertKey, 0, 5, 15, 480, false); err == nil {
		t.Fatal("want an error when the job cannot be recorded")
	}
	if *slots != 0 {
		t.Errorf("quota slot not released: gif_count = %d", *slots)
	}
}

// A publish failure marks the job failed (no phantom "queued" job) and
// releases the slot; the caller gets ErrMessageQueueFailed (503).
func TestConvert_PublishFailureDoesNotLeaveAPhantomQueuedJob(t *testing.T) {
	d := newMediaDeps(t)
	d.ownsUpload(convertUser, convertKey)
	slots := d.quotaSlots(0, 100)
	d.jobRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil).Times(1)
	d.jobRepo.EXPECT().UpdateStatus(gomock.Any(), gomock.Any(), gomock.Eq(media.StatusFailed), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(1)
	d.queue.EXPECT().PublishVideo(gomock.Any(), gomock.Any()).Return(errors.New("rabbitmq unreachable")).Times(1)

	_, err := d.svc.Convert(context.Background(), convertUser, convertKey, 0, 5, 15, 480, false)
	if !errors.Is(err, apperr.ErrMessageQueueFailed) {
		t.Fatalf("err = %v, want ErrMessageQueueFailed", err)
	}
	if *slots != 0 {
		t.Errorf("quota slot not released: gif_count = %d", *slots)
	}
}

func TestConvert_SomeoneElsesUploadIsRejected(t *testing.T) {
	d := newMediaDeps(t)
	d.ownsUpload(convertUser, "converted_other.mp4")
	_, err := d.svc.Convert(context.Background(), convertUser, convertKey, 0, 5, 15, 480, false)
	if !errors.Is(err, media.ErrGifOwnerMismatch) {
		t.Errorf("err = %v, want ErrGifOwnerMismatch", err)
	}
}

// ===========================================================================
// Upload
// ===========================================================================

func TestUpload_KeyLayoutAndStatusSeeding(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		wantExt  string
	}{
		{"ordinary name", "holiday.mp4", ".mp4"},
		{"uppercase extension", "CLIP.MOV", ".mov"},
		{"multiple dots", "my.holiday.clip.webm", ".webm"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newMediaDeps(t)
			var gotKey string

			d.quotaRepo.EXPECT().GetById(gomock.Any(), gomock.Any()).
				Return(&account.Quota{TotalBytes: 100 * 1024 * 1024, GitLimit: 50}, nil).AnyTimes()
			d.storage.EXPECT().Create(gomock.Any(), gomock.Any(), gomock.Eq(5*time.Minute)).
				DoAndReturn(func(_ context.Context, key string, _ time.Duration) (*url.URL, error) {
					gotKey = key
					return mustURL(t, "https://storage/presigned-put"), nil
				}).Times(1)
			d.cache.EXPECT().Set(gomock.Any(), gomock.Any(), gomock.Eq("uploading"), gomock.Eq(5*time.Minute)).
				Return(nil).Times(1)

			res, err := d.svc.Upload(context.Background(), tc.filename, "user-1")
			if err != nil {
				t.Fatalf("Upload: %v", err)
			}
			// key = <userId>:<uuid><ext>
			if len(gotKey) < len("user-1:") || gotKey[:7] != "user-1:" {
				t.Errorf("key %q is not namespaced by the user id", gotKey)
			}
			if !strings.HasSuffix(strings.ToLower(gotKey), tc.wantExt) {
				t.Errorf("key %q does not end in %q", gotKey, tc.wantExt)
			}
			if res.Key != gotKey {
				t.Errorf("returned key %q != storage key %q", res.Key, gotKey)
			}
			if res.ExpireIn != 300 {
				t.Errorf("ExpireIn = %d, want 300", res.ExpireIn)
			}
		})
	}
}

func TestUpload_RejectsFilenameWithNoExtension(t *testing.T) {
	for _, filename := range []string{"", "noextension", "trailingdot.", "notes.txt"} {
		t.Run("filename="+filename, func(t *testing.T) {
			d := newMediaDeps(t)
			// No storage, quota or cache call is expected.
			if _, err := d.svc.Upload(context.Background(), filename, "user-1"); !errors.Is(err, media.ErrInvalidExt) {
				t.Errorf("Upload(%q) err = %v; want media.ErrInvalidExt", filename, err)
			}
		})
	}
}

// If the status entry cannot be seeded the client can never poll the upload, so
// handing back a presigned URL is a dead end.
func TestUpload_StatusSeedFailureIsReported(t *testing.T) {
	d := newMediaDeps(t)
	d.quotaRepo.EXPECT().GetById(gomock.Any(), gomock.Any()).
		Return(&account.Quota{TotalBytes: 100 * 1024 * 1024, GitLimit: 50}, nil).AnyTimes()
	d.storage.EXPECT().Create(gomock.Any(), gomock.Any(), gomock.Any()).
		Return(mustURL(t, "https://storage/put"), nil).Times(1)
	d.cache.EXPECT().Set(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(errors.New("redis down")).Times(1)

	if _, err := d.svc.Upload(context.Background(), "clip.mp4", "user-1"); err == nil {
		t.Error("want an error when the upload status cannot be recorded")
	}
}

// A declared size goes into the signed URL; one over the limit is refused
// before any URL is minted.
func TestUpload_DeclaredSize(t *testing.T) {
	cfg := &config.Config{Minio: &config.Minio{MaxUploadBytes: 1000}}
	newDeps := func(t *testing.T) *mediaDeps {
		d := newMediaDeps(t)
		d.svc = media.NewService(d.quotaRepo, d.gifRepo, d.shareRepo, d.lastVideoRepo, d.jobRepo,
			d.storage, d.tnx, d.queue, d.cache, d.processor, cfg)
		return d
	}

	t.Run("within the limit is signed with that size", func(t *testing.T) {
		d := newDeps(t)
		d.quotaRepo.EXPECT().GetById(gomock.Any(), gomock.Any()).
			Return(&account.Quota{TotalBytes: 1 << 20, GitLimit: 50}, nil).AnyTimes()
		d.storage.EXPECT().CreateSized(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Eq(int64(999))).
			Return(mustURL(t, "https://storage/put"), nil).Times(1)
		d.cache.EXPECT().Set(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(1)
		if _, err := d.svc.UploadWithSize(context.Background(), "a.mp4", "user-1", 999); err != nil {
			t.Fatalf("UploadWithSize: %v", err)
		}
	})

	t.Run("over the limit is refused", func(t *testing.T) {
		d := newDeps(t)
		if _, err := d.svc.UploadWithSize(context.Background(), "a.mp4", "user-1", 1001); !errors.Is(err, media.ErrUploadTooLarge) {
			t.Errorf("err = %v, want ErrUploadTooLarge", err)
		}
	})
}

// ===========================================================================
// Download / Stream / Thumbnail — object-level authorisation
// ===========================================================================

func TestDownload(t *testing.T) {
	tests := []struct {
		name        string
		gifOwner    string
		shareOwner  string
		shareErr    error
		caller      string
		public      bool
		wantAllowed bool
	}{
		{name: "owner downloads their own gif", gifOwner: "user-1", shareErr: sql.ErrNoRows, caller: "user-1", wantAllowed: true},
		{name: "valid share recipient", gifOwner: "user-1", shareOwner: "user-1", caller: "user-2", wantAllowed: true},
		{name: "stranger with no share", gifOwner: "user-1", shareErr: sql.ErrNoRows, caller: "user-3"},
		{name: "expired share is filtered out by the repo", gifOwner: "user-1", shareErr: sql.ErrNoRows, caller: "user-2"},
		{name: "share issued by someone who is not the owner", gifOwner: "user-1", shareOwner: "impostor", caller: "user-2"},
		{name: "anyone may download a public gif", gifOwner: "user-1", shareErr: sql.ErrNoRows, caller: "user-3", public: true, wantAllowed: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newMediaDeps(t)

			d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Eq("gif-1")).
				Return(tc.gifOwner, nil).Times(1)
			isOwner := tc.caller == tc.gifOwner
			isShared := tc.shareErr == nil && tc.shareOwner == tc.gifOwner
			if !isOwner {
				d.shareRepo.EXPECT().
					GetOwner(gomock.Any(), gomock.Eq(tc.caller), gomock.Eq("gif-1")).
					Return(tc.shareOwner, tc.shareErr).
					Times(1)
			}
			if !isOwner && !isShared {
				// Only a stranger needs the GIF loaded, to check is_public.
				d.gifRepo.EXPECT().GetByKey(gomock.Any(), gomock.Eq("gif-1"), gomock.Eq(false)).
					Return(media.GifResponse{Key: "gif-1", IsPublic: tc.public}, nil).Times(1)
			}

			if tc.wantAllowed {
				d.gifRepo.EXPECT().
					IncrementDownload(gomock.Any(), gomock.Eq("gif-1")).
					Return(nil).
					Times(1)
				d.storage.EXPECT().
					Download(gomock.Any(), gomock.Eq("gif-1"), gomock.Eq(5*time.Minute)).
					Return(mustURL(t, "https://storage/get?sig=x"), nil).
					Times(1)
			}
			// when not allowed, storage.Download must not be reached

			got, err := d.svc.Download(context.Background(), tc.caller, "gif-1")
			if tc.wantAllowed {
				if err != nil {
					t.Fatalf("Download: %v", err)
				}
				if got == "" {
					t.Error("no download URL returned")
				}
				return
			}
			if !errors.Is(err, media.ErrGifOwnerMismatch) {
				t.Errorf("err = %v, want ErrGifOwnerMismatch — %s got a download URL", err, tc.caller)
			}
		})
	}
}

// Stream only mints a URL for the caller's own processed upload.
func TestStream_NonOwnerCannotMintAStreamUrl(t *testing.T) {
	d := newMediaDeps(t)
	d.ownsUpload("attacker-user", "converted_attacker.mp4")
	d.storage.EXPECT().GetStreamURL(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, key string, _ time.Duration) (*url.URL, error) {
			t.Errorf("a presigned stream URL was minted for key %q on behalf of attacker-user", key)
			return mustURL(t, "https://storage/stream?sig=x"), nil
		}).AnyTimes()

	if _, err := d.svc.Stream(context.Background(), "attacker-user", "converted_victim.mp4"); !errors.Is(err, media.ErrGifOwnerMismatch) {
		t.Errorf("err = %v, want ErrGifOwnerMismatch", err)
	}
}

func TestGetGifThumbnail(t *testing.T) {
	t.Run("owner with a thumbnail", func(t *testing.T) {
		d := newMediaDeps(t)
		d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Eq("gif-1")).Return("user-1", nil).Times(1)
		d.gifRepo.EXPECT().GetByKey(gomock.Any(), gomock.Eq("gif-1"), gomock.Eq(false)).
			Return(media.GifResponse{Key: "gif-1", ThumbnailKey: "thumb-1.jpg"}, nil).Times(1)
		d.storage.EXPECT().GetThumbnailURL(gomock.Any(), gomock.Eq("thumb-1.jpg")).
			Return(mustURL(t, "https://storage/thumb-1.jpg"), nil).Times(1)

		got, err := d.svc.GetGifThumbnail(context.Background(), "user-1", "gif-1")
		if err != nil {
			t.Fatalf("GetGifThumbnail: %v", err)
		}
		if got == "" {
			t.Error("empty thumbnail URL")
		}
	})

	t.Run("gif exists but has no thumbnail", func(t *testing.T) {
		d := newMediaDeps(t)
		d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any()).Return("user-1", nil).Times(1)
		d.gifRepo.EXPECT().GetByKey(gomock.Any(), gomock.Any(), gomock.Eq(false)).
			Return(media.GifResponse{Key: "gif-1", ThumbnailKey: ""}, nil).Times(1)
		// storage must not be asked for an empty key
		_, err := d.svc.GetGifThumbnail(context.Background(), "user-1", "gif-1")
		if !errors.Is(err, media.ErrThumbnailNotFound) {
			t.Errorf("err = %v, want ErrThumbnailNotFound", err)
		}
	})

	t.Run("gif does not exist", func(t *testing.T) {
		d := newMediaDeps(t)
		d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any()).Return("", sql.ErrNoRows).Times(1)
		_, err := d.svc.GetGifThumbnail(context.Background(), "user-1", "nope")
		if !errors.Is(err, media.ErrGifNotFound) {
			t.Errorf("err = %v, want ErrGifNotFound", err)
		}
		if errors.Is(err, media.ErrThumbnailNotFound) {
			t.Error("a missing gif was reported as a missing thumbnail")
		}
	})

	t.Run("stranger is refused a private gif", func(t *testing.T) {
		d := newMediaDeps(t)
		d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any()).Return("victim", nil).Times(1)
		d.gifRepo.EXPECT().GetByKey(gomock.Any(), gomock.Any(), gomock.Eq(false)).
			Return(media.GifResponse{Key: "gif-1", ThumbnailKey: "t.jpg", IsPublic: false}, nil).Times(1)
		d.shareRepo.EXPECT().GetOwner(gomock.Any(), gomock.Eq("attacker"), gomock.Eq("gif-1")).
			Return("", sql.ErrNoRows).Times(1)
		// storage must not be reached
		_, err := d.svc.GetGifThumbnail(context.Background(), "attacker", "gif-1")
		if !errors.Is(err, media.ErrGifOwnerMismatch) {
			t.Errorf("err = %v, want ErrGifOwnerMismatch", err)
		}
	})

	t.Run("anyone may see a public gif", func(t *testing.T) {
		d := newMediaDeps(t)
		d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any()).Return("owner", nil).Times(1)
		d.shareRepo.EXPECT().GetOwner(gomock.Any(), gomock.Eq("viewer"), gomock.Eq("gif-1")).
			Return("", sql.ErrNoRows).Times(1)
		d.gifRepo.EXPECT().GetByKey(gomock.Any(), gomock.Any(), gomock.Eq(false)).
			Return(media.GifResponse{Key: "gif-1", ThumbnailKey: "t.jpg", IsPublic: true}, nil).Times(1)
		d.storage.EXPECT().GetThumbnailURL(gomock.Any(), gomock.Eq("t.jpg")).
			Return(mustURL(t, "https://storage/t.jpg"), nil).Times(1)
		if _, err := d.svc.GetGifThumbnail(context.Background(), "viewer", "gif-1"); err != nil {
			t.Fatalf("GetGifThumbnail: %v", err)
		}
	})

	t.Run("recipient of a live share may see it", func(t *testing.T) {
		d := newMediaDeps(t)
		d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any()).Return("owner", nil).Times(1)
		d.gifRepo.EXPECT().GetByKey(gomock.Any(), gomock.Any(), gomock.Eq(false)).
			Return(media.GifResponse{Key: "gif-1", ThumbnailKey: "t.jpg"}, nil).Times(1)
		d.shareRepo.EXPECT().GetOwner(gomock.Any(), gomock.Eq("friend"), gomock.Eq("gif-1")).
			Return("owner", nil).Times(1)
		d.storage.EXPECT().GetThumbnailURL(gomock.Any(), gomock.Eq("t.jpg")).
			Return(mustURL(t, "https://storage/t.jpg"), nil).Times(1)
		if _, err := d.svc.GetGifThumbnail(context.Background(), "friend", "gif-1"); err != nil {
			t.Fatalf("GetGifThumbnail: %v", err)
		}
	})
}

func TestGetGifMedia(t *testing.T) {
	t.Run("owner gets an inline URL and no download is counted", func(t *testing.T) {
		d := newMediaDeps(t)
		d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Eq("gif-1")).Return("user-1", nil).Times(1)
		d.storage.EXPECT().GetStreamURL(gomock.Any(), gomock.Eq("gif-1"), gomock.Any()).
			Return(mustURL(t, "https://storage/gif-1"), nil).Times(1)
		// IncrementDownload must not be called
		got, err := d.svc.GetGifMedia(context.Background(), "user-1", "gif-1")
		if err != nil || got == "" {
			t.Fatalf("GetGifMedia = %q, %v", got, err)
		}
	})

	t.Run("stranger is refused a private gif", func(t *testing.T) {
		d := newMediaDeps(t)
		d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any()).Return("victim", nil).Times(1)
		d.gifRepo.EXPECT().GetByKey(gomock.Any(), gomock.Any(), gomock.Eq(false)).
			Return(media.GifResponse{Key: "gif-1"}, nil).Times(1)
		d.shareRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any(), gomock.Any()).
			Return("", sql.ErrNoRows).Times(1)
		_, err := d.svc.GetGifMedia(context.Background(), "attacker", "gif-1")
		if !errors.Is(err, media.ErrGifOwnerMismatch) {
			t.Errorf("err = %v, want ErrGifOwnerMismatch", err)
		}
	})

	t.Run("missing gif", func(t *testing.T) {
		d := newMediaDeps(t)
		d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any()).Return("", sql.ErrNoRows).Times(1)
		_, err := d.svc.GetGifMedia(context.Background(), "user-1", "nope")
		if !errors.Is(err, media.ErrGifNotFound) {
			t.Errorf("err = %v, want ErrGifNotFound", err)
		}
	})
}

// ===========================================================================
// GetByKey / Delete / Save
// ===========================================================================

func TestGetByKey_NonOwnerIsRefused(t *testing.T) {
	d := newMediaDeps(t)
	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Eq("gif-1")).Return("victim", nil).Times(1)
	// GetByKey must not be reached
	_, err := d.svc.GetByKey(context.Background(), "attacker", "gif-1")
	if !errors.Is(err, media.ErrGifOwnerMismatch) {
		t.Errorf("err = %v, want ErrGifOwnerMismatch", err)
	}
}

func TestDelete_NonOwnerIsRefused(t *testing.T) {
	d := newMediaDeps(t)
	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Eq("gif-1")).Return("victim", nil).Times(1)
	// gifRepo.Delete must not be reached
	if err := d.svc.Delete(context.Background(), "attacker", "gif-1"); !errors.Is(err, media.ErrGifOwnerMismatch) {
		t.Errorf("err = %v, want ErrGifOwnerMismatch", err)
	}
}

func TestDelete_OwnerDeletesTheirOwnGif(t *testing.T) {
	d := newMediaDeps(t)
	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Eq("gif-1")).Return("user-1", nil).Times(1)
	d.gifRepo.EXPECT().Delete(gomock.Any(), gomock.Eq("gif-1")).Return(nil).Times(1)
	d.storage.EXPECT().Delete(gomock.Any(), gomock.Eq("gif-1")).Return(nil).Times(1)

	if err := d.svc.Delete(context.Background(), "user-1", "gif-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

// EXPECTED TO FAIL: internal/media/gifs.go is
//
//	// To-do, validate user
//	return s.gifRepo.SaveRecent(ctx, key)
//
// It never checks ownership, so any authenticated user can pin any other user's
// GIF into their recents by key.
func TestSave_NonOwnerCannotSaveSomeoneElsesGif(t *testing.T) {
	d := newMediaDeps(t)

	d.gifRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any()).Return("victim-user", nil).AnyTimes()
	d.gifRepo.EXPECT().
		SaveRecent(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, key string) error {
			t.Errorf("attacker-user saved gif %q, which belongs to victim-user", key)
			return nil
		}).
		AnyTimes()

	if err := d.svc.Save(context.Background(), "attacker-user", "victims-gif"); err == nil {
		t.Error("Save succeeded for a non-owner; want ErrGifOwnerMismatch")
	}
}

// ===========================================================================
// Listing
// ===========================================================================

func TestGetGifs_ScopesToTheCallerAndForwardsTheFilter(t *testing.T) {
	d := newMediaDeps(t)
	rows := []media.GifResponse{{Key: "a"}, {Key: "b"}}

	d.gifRepo.EXPECT().
		Get(gomock.Any(), gomock.Eq("user-1"), gomock.Eq("ready"), gomock.Eq(20), gomock.Eq(0)).
		Return(rows, nil).
		Times(1)

	res, err := d.svc.GetGifs(context.Background(), "user-1", "ready", 1, 20)
	if err != nil {
		t.Fatalf("GetGifs: %v", err)
	}
	if res.Total != 2 {
		t.Errorf("Total = %d, want 2", res.Total)
	}
}

func TestGetRecents_EmptyResultIsNotAnError(t *testing.T) {
	d := newMediaDeps(t)
	d.gifRepo.EXPECT().GetRecents(gomock.Any(), gomock.Eq("user-1")).
		Return([]media.GifResponse{}, nil).Times(1)

	got, err := d.svc.GetRecents(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("GetRecents: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("len = %d, want 0", len(got))
	}
}

func TestLastVideo_MissingRowIsReportedAsNotFound(t *testing.T) {
	d := newMediaDeps(t)
	d.lastVideoRepo.EXPECT().GetLastVideo(gomock.Any(), gomock.Eq("user-1")).
		Return(media.LastUploadResponse{}, sql.ErrNoRows).Times(1)

	_, err := d.svc.LastVideo(context.Background(), "user-1")
	if !errors.Is(err, media.ErrLastVideoNotFound) {
		t.Errorf("err = %v, want ErrLastVideoNotFound", err)
	}
}

func TestConvert_PersistsJobToPostgres(t *testing.T) {
	d := newMediaDeps(t)
	d.ownsUpload(convertUser, convertKey)
	d.quotaSlots(0, 100)
	d.jobRepo.EXPECT().Create(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, j media.Job) error {
			if j.UserID != convertUser {
				t.Errorf("UserID = %q, want %s", j.UserID, convertUser)
			}
			if j.Status != "queued" {
				t.Errorf("Status = %q, want queued", j.Status)
			}
			return nil
		}).Times(1)
	d.queue.EXPECT().PublishVideo(gomock.Any(), gomock.Any()).Return(nil).Times(1)

	res, err := d.svc.Convert(context.Background(), convertUser, convertKey, 0, 5, 24, 640, true)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if res.Status != "queued" {
		t.Errorf("res.Status = %q, want queued", res.Status)
	}
}

func TestConversionStatus_ReportsProgressFromPostgres(t *testing.T) {
	d := newMediaDeps(t)
	now := time.Now()
	d.jobRepo.EXPECT().GetByID(gomock.Any(), gomock.Eq("job-123")).
		Return(&media.Job{ID: "job-123", UserID: "user-1", Status: "done", ResultKey: "gif-123.gif", Progress: 100, UpdatedAt: now}, nil).Times(1)

	res, err := d.svc.ConversionStatus(context.Background(), "user-1", "job-123")
	if err != nil {
		t.Fatalf("ConversionStatus: %v", err)
	}
	if res.Status != "done" || res.GifId != "gif-123.gif" || res.Progress != 100 {
		t.Errorf("got %+v", res)
	}
}

// Process writes the GIF row, the bytes and "done" in one transaction.
func TestProcess_UpdatesJobStatusInPostgres(t *testing.T) {
	d := newMediaDeps(t)
	d.tnx.EXPECT().With(gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, fn func(context.Context) (any, error)) (any, error) { return fn(ctx) }).Times(1)
	d.jobRepo.EXPECT().UpdateStatus(gomock.Any(), gomock.Eq("job-1"), gomock.Eq("processing"), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(nil).Times(1)
	d.processor.EXPECT().Process(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(&media.JobResult{GifKey: "out.gif", ThumbKey: "out.jpg"}, nil).Times(1)
	d.storage.EXPECT().Status(gomock.Any(), gomock.Eq("out.gif")).Return(media.Info{Size: 2048}, nil).Times(1)
	d.gifRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil).Times(1)
	d.quotaRepo.EXPECT().IncrementUsage(gomock.Any(), gomock.Eq("user-1"), gomock.Eq(2048), gomock.Eq(0)).
		Return(true, nil).Times(1)
	d.jobRepo.EXPECT().UpdateStatus(gomock.Any(), gomock.Eq("job-1"), gomock.Eq("done"), gomock.Eq(100), gomock.Eq("out.gif"), gomock.Any()).
		Return(nil).Times(1)

	if err := d.svc.Process(context.Background(), queue.VideoMessage{JobId: "job-1", UserID: "user-1", Key: "raw.mp4"}); err != nil {
		t.Fatalf("Process: %v", err)
	}
}
