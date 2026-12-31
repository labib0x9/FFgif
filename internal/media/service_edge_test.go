package media_test

// Edge-case tests for the media service. See tests/EDGE_CASE_TESTS.md.
//
// These tests describe the behaviour the service SHOULD have, and many fail
// against the current code on purpose. Cache, quota and job state use small
// in-memory fakes, so the tests check what ends up stored, not just which
// calls were made.

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	pgmocks "github.com/labib0x9/ffgif/internal/infra/postgres/mocks"

	sharemocks "github.com/labib0x9/ffgif/internal/share/mocks"

	"github.com/labib0x9/ffgif/internal/media"
	mediamocks "github.com/labib0x9/ffgif/internal/media/mocks"

	"github.com/labib0x9/ffgif/internal/account"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"

	"github.com/labib0x9/ffgif/config"
	portcache "github.com/labib0x9/ffgif/internal/port/cache"
	"github.com/labib0x9/ffgif/internal/port/queue"
	queuemocks "github.com/labib0x9/ffgif/internal/port/queue/mocks"
)

// ---------------------------------------------------------------------------
// fakes
// ---------------------------------------------------------------------------

type memCache struct {
	mu sync.Mutex
	m  map[string]string
}

func newMemCache() *memCache { return &memCache{m: map[string]string{}} }

func (c *memCache) Set(_ context.Context, k, v string, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[k] = v
	return nil
}

func (c *memCache) Get(_ context.Context, k string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[k]
	if !ok {
		return "", portcache.ErrCacheMiss
	}
	return v, nil
}

// memQuota mirrors the SQL in quota_repo.go: IncrementUsage is a conditional
// update that refuses to cross either limit.
type memQuota struct {
	mu        sync.Mutex
	q         map[string]*account.Quota
	getErr    error
	incCalls  []int // addBytes per call
	incResult *bool
}

func newMemQuota() *memQuota { return &memQuota{q: map[string]*account.Quota{}} }

func (m *memQuota) set(user string, count, limit, used, total int) {
	m.q[user] = &account.Quota{GifCount: count, GitLimit: limit, UsedBytes: used, TotalBytes: total}
}

func (m *memQuota) Create(context.Context, account.Quota) error { return nil }

func (m *memQuota) GetById(_ context.Context, user string) (*account.Quota, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getErr != nil {
		return nil, m.getErr
	}
	q, ok := m.q[user]
	if !ok {
		return nil, sql.ErrNoRows
	}
	cp := *q
	return &cp, nil
}

func (m *memQuota) IncrementUsage(_ context.Context, user string, addBytes, addGifs int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.incCalls = append(m.incCalls, addBytes)
	if m.incResult != nil {
		return *m.incResult, nil
	}
	q, ok := m.q[user]
	if !ok || q.UsedBytes+addBytes > q.TotalBytes || q.GifCount+addGifs > q.GitLimit {
		return false, nil
	}
	q.UsedBytes += addBytes
	q.GifCount += addGifs
	return true, nil
}

type memJobs struct {
	mu        sync.Mutex
	jobs      map[string]media.Job
	history   map[string][]string
	updateErr error
}

func newMemJobs() *memJobs {
	return &memJobs{jobs: map[string]media.Job{}, history: map[string][]string{}}
}

func (j *memJobs) Create(_ context.Context, job media.Job) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.jobs[job.ID] = job
	j.history[job.ID] = append(j.history[job.ID], job.Status)
	return nil
}

func (j *memJobs) GetByID(_ context.Context, id string) (*media.Job, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, ok := j.jobs[id]
	if !ok {
		return nil, media.ErrJobNotFound
	}
	return &job, nil
}

func (j *memJobs) UpdateStatus(_ context.Context, id, status string, progress int, resultKey, errMsg string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.updateErr != nil {
		return j.updateErr
	}
	job := j.jobs[id]
	job.ID, job.Status, job.Progress, job.ResultKey, job.ErrorMessage = id, status, progress, resultKey, errMsg
	j.jobs[id] = job
	j.history[id] = append(j.history[id], status)
	return nil
}

func (j *memJobs) GetByUserID(context.Context, string, int, int) ([]media.Job, error) {
	return nil, nil
}

func (j *memJobs) final(id string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	h := j.history[id]
	if len(h) == 0 {
		return ""
	}
	return h[len(h)-1]
}

// ---------------------------------------------------------------------------
// harness
// ---------------------------------------------------------------------------

type edgeMedia struct {
	cache     *memCache
	quota     *memQuota
	jobs      *memJobs
	gifRepo   *mediamocks.MockGifRepository
	shareRepo *sharemocks.MockShareRepository
	lastVideo *mediamocks.MockLastVideoRepository
	storage   *mediamocks.MockStorageRepository
	tnx       *pgmocks.MockTxManager
	queue     *queuemocks.MockQueue
	proc      *mediamocks.MockVideoProcessor
	svc       media.Service

	mu        sync.Mutex
	published []queue.VideoMessage
}

const (
	alice = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	bob   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

func newEdgeMedia(t *testing.T) *edgeMedia {
	t.Helper()
	ctrl := gomock.NewController(t)
	e := &edgeMedia{
		cache:     newMemCache(),
		quota:     newMemQuota(),
		jobs:      newMemJobs(),
		gifRepo:   mediamocks.NewMockGifRepository(ctrl),
		shareRepo: sharemocks.NewMockShareRepository(ctrl),
		lastVideo: mediamocks.NewMockLastVideoRepository(ctrl),
		storage:   mediamocks.NewMockStorageRepository(ctrl),
		tnx:       pgmocks.NewMockTxManager(ctrl),
		queue:     queuemocks.NewMockQueue(ctrl),
		proc:      mediamocks.NewMockVideoProcessor(ctrl),
	}
	run := func(ctx context.Context, fn func(context.Context) (any, error)) (any, error) { return fn(ctx) }
	e.tnx.EXPECT().With(gomock.Any(), gomock.Any()).DoAndReturn(run).AnyTimes()
	e.tnx.EXPECT().WithRC(gomock.Any(), gomock.Any()).DoAndReturn(run).AnyTimes()
	e.queue.EXPECT().PublishVideo(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, m queue.VideoMessage) error {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.published = append(e.published, m)
			return nil
		}).AnyTimes()

	// Each user's last processed upload. Alice owns converted_alice.mp4.
	e.lastVideo.EXPECT().GetLastVideo(gomock.Any(), alice).
		Return(media.LastUploadResponse{FileKey: "converted_alice.mp4"}, nil).AnyTimes()
	e.lastVideo.EXPECT().GetLastVideo(gomock.Any(), bob).
		Return(media.LastUploadResponse{FileKey: "converted_bob.mp4"}, nil).AnyTimes()

	e.quota.set(alice, 0, 100, 0, 1<<30)
	e.quota.set(bob, 0, 100, 0, 1<<30)

	cfg := &config.Config{Minio: &config.Minio{MaxUploadBytes: 100 << 20}}
	e.svc = media.NewService(e.quota, e.gifRepo, e.shareRepo, e.lastVideo, e.jobs,
		e.storage, e.tnx, e.queue, e.cache, e.proc, cfg)
	return e
}

func (e *edgeMedia) publishedCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.published)
}

func u(t *testing.T, raw string) *url.URL {
	t.Helper()
	p, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// ===========================================================================
// Convert: authorization and input
// ===========================================================================

// Convertible keys are "converted_<uuid>.mp4" and contain no ':', so the
// prefix check in Convert never runs. Bob can convert Alice's video.
func TestEdge_Convert_CannotConvertAnotherUsersVideo(t *testing.T) {
	e := newEdgeMedia(t)
	_, err := e.svc.Convert(context.Background(), bob, "converted_alice.mp4", 0, 3, 10, 320, true)
	if !errors.Is(err, media.ErrGifOwnerMismatch) {
		t.Errorf("err = %v, want ErrGifOwnerMismatch", err)
	}
	if n := e.publishedCount(); n != 0 {
		t.Errorf("%d conversion job(s) were queued for someone else's video", n)
	}
}

func TestEdge_Convert_OwnerCanConvertTheirOwnVideo(t *testing.T) {
	e := newEdgeMedia(t)
	res, err := e.svc.Convert(context.Background(), alice, "converted_alice.mp4", 0, 3, 10, 320, true)
	if err != nil || res == nil || res.Id == "" {
		t.Fatalf("owner could not convert their own upload: res=%v err=%v", res, err)
	}
	if e.publishedCount() != 1 {
		t.Errorf("published %d jobs, want 1", e.publishedCount())
	}
}

// The key flows into filepath.Join(os.TempDir(), "input_"+key+".mp4") in the
// worker. Anything that is not a plain object name must be refused.
func TestEdge_Convert_RejectsKeysThatAreNotPlainObjectNames(t *testing.T) {
	for _, key := range []string{
		"",
		"../../etc/passwd",
		"/../../app/worker",
		"converted_alice.mp4/../../x",
		"dir/converted_alice.mp4",
		"converted_alice.mp4\x00",
		strings.Repeat("a", 5000),
	} {
		t.Run(strings.ReplaceAll(key[:min(len(key), 30)], "/", "|"), func(t *testing.T) {
			e := newEdgeMedia(t)
			if _, err := e.svc.Convert(context.Background(), alice, key, 0, 3, 10, 320, true); err == nil {
				t.Errorf("key %q was accepted", short(key))
			}
			if e.publishedCount() != 0 {
				t.Errorf("key %q reached the queue", short(key))
			}
		})
	}
}

// The handler validates parameters, but the service is also called by other
// code. Values that would make ffmpeg misbehave must never reach the queue.
func TestEdge_Convert_RejectsInvalidClipParameters(t *testing.T) {
	cases := []struct {
		name       string
		start, end float32
		fps, width int
	}{
		{"end before start", 5, 2, 10, 320},
		{"zero-length clip", 2, 2, 10, 320},
		{"negative start", -1, 2, 10, 320},
		{"fps above 30", 0, 2, 120, 320},
		{"negative fps", 0, 2, -5, 320},
		{"width above 1920", 0, 2, 10, 8000},
		{"negative width", 0, 2, 10, -320},
		{"clip longer than a minute", 0, 3600, 10, 320},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEdgeMedia(t)
			_, err := e.svc.Convert(context.Background(), alice, "converted_alice.mp4", c.start, c.end, c.fps, c.width, false)
			if err == nil {
				t.Errorf("start=%v end=%v fps=%d width=%d was accepted", c.start, c.end, c.fps, c.width)
			}
			if e.publishedCount() != 0 {
				t.Error("invalid parameters reached the queue")
			}
		})
	}
}

// ===========================================================================
// Convert: quota
// ===========================================================================

func TestEdge_Convert_QuotaLookupFailureFailsClosed(t *testing.T) {
	e := newEdgeMedia(t)
	e.quota.getErr = errors.New("pq: connection reset")
	if _, err := e.svc.Convert(context.Background(), alice, "converted_alice.mp4", 0, 3, 10, 320, true); err == nil {
		t.Error("conversion was accepted while the quota could not be read")
	}
	if e.publishedCount() != 0 {
		t.Error("a job was queued without a quota check")
	}
}

func TestEdge_Convert_ZeroLimitAllowsNoConversions(t *testing.T) {
	e := newEdgeMedia(t)
	e.quota.set(alice, 0, 0, 0, 1<<30)
	_, err := e.svc.Convert(context.Background(), alice, "converted_alice.mp4", 0, 3, 10, 320, true)
	if !errors.Is(err, account.ErrQuotaExceeded) {
		t.Errorf("err = %v, want ErrQuotaExceeded for gif_limit = 0", err)
	}
}

// Quota is only incremented when the worker finishes, so every job queued
// before then is free. With one slot left, the second request must be refused.
func TestEdge_Convert_QueuedJobsCountAgainstTheQuota(t *testing.T) {
	e := newEdgeMedia(t)
	e.quota.set(alice, 9, 10, 0, 1<<30)

	if _, err := e.svc.Convert(context.Background(), alice, "converted_alice.mp4", 0, 3, 10, 320, true); err != nil {
		t.Fatalf("first conversion (last free slot) failed: %v", err)
	}
	_, err := e.svc.Convert(context.Background(), alice, "converted_alice.mp4", 0, 3, 10, 320, true)
	if !errors.Is(err, account.ErrQuotaExceeded) {
		t.Errorf("second conversion err = %v, want ErrQuotaExceeded: queued jobs are not reserved", err)
	}
}

func TestEdge_Convert_ConcurrentRequestsCannotOverspendTheQuota(t *testing.T) {
	e := newEdgeMedia(t)
	e.quota.set(alice, 7, 10, 0, 1<<30) // 3 slots left

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_, _ = e.svc.Convert(context.Background(), alice, "converted_alice.mp4", 0, 3, 10, 320, true)
		})
	}
	wg.Wait()
	if n := e.publishedCount(); n > 3 {
		t.Errorf("%d jobs queued with only 3 quota slots left", n)
	}
}

// ===========================================================================
// Convert -> ConversionStatus
// ===========================================================================

// The gif-id cache key is seeded with the status string, so a client polling
// right after Convert sees gif_id = "queued".
func TestEdge_ConversionStatus_FreshJobHasNoGifId(t *testing.T) {
	e := newEdgeMedia(t)
	res, err := e.svc.Convert(context.Background(), alice, "converted_alice.mp4", 0, 3, 10, 320, true)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	st, err := e.svc.ConversionStatus(context.Background(), alice, res.Id)
	if err != nil {
		t.Fatalf("ConversionStatus: %v", err)
	}
	if st.GifId != "" {
		t.Errorf("gif_id = %q for a job that has not run yet, want empty", st.GifId)
	}
	if st.Status != media.StatusQueued {
		t.Errorf("status = %q, want %q", st.Status, media.StatusQueued)
	}
}

func TestEdge_ConversionStatus_OtherUserCannotReadTheJob(t *testing.T) {
	e := newEdgeMedia(t)
	res, err := e.svc.Convert(context.Background(), alice, "converted_alice.mp4", 0, 3, 10, 320, true)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if _, err := e.svc.ConversionStatus(context.Background(), bob, res.Id); !errors.Is(err, media.ErrGifOwnerMismatch) {
		t.Errorf("err = %v, want ErrGifOwnerMismatch", err)
	}
}

// ===========================================================================
// Process (worker side)
// ===========================================================================

func (e *edgeMedia) seedJob(id, user string) {
	_ = e.jobs.Create(context.Background(), media.Job{ID: id, UserID: user, Status: media.StatusQueued})
}

func (e *edgeMedia) processorSucceeds() {
	e.proc.EXPECT().Process(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(&media.JobResult{GifKey: "g.gif", ThumbKey: "t.jpg"}, nil).AnyTimes()
	e.storage.EXPECT().Status(gomock.Any(), gomock.Any()).
		Return(media.Info{Size: 4096, ContentType: "image/gif"}, nil).AnyTimes()
	// A job that fails after processing removes the objects it produced.
	e.storage.EXPECT().Delete(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
}

// The job is marked "done" before the GIF row is written. If the insert
// fails, Postgres claims success with a result_key that does not exist.
func TestEdge_Process_GifInsertFailureDoesNotLeaveAJobMarkedDone(t *testing.T) {
	e := newEdgeMedia(t)
	jobID := uuid.NewString()
	e.seedJob(jobID, alice)
	e.processorSucceeds()
	e.gifRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(errors.New("pq: disk full")).AnyTimes()

	err := e.svc.Process(context.Background(), queue.VideoMessage{UserID: alice, JobId: jobID, Key: "converted_alice.mp4", End: 3, FPS: 10, Width: 320})
	if err == nil {
		t.Error("Process reported success although the gif row was not written")
	}
	if got := e.jobs.final(jobID); got == media.StatusDone {
		t.Errorf("job final status = %q after the gif insert failed", got)
	}
}

// When the quota cannot absorb the finished GIF the job must fail; today it
// logs a warning and returns nil, so quota is never enforced.
func TestEdge_Process_QuotaRejectionAtCompletionIsAnError(t *testing.T) {
	e := newEdgeMedia(t)
	jobID := uuid.NewString()
	e.seedJob(jobID, alice)
	e.processorSucceeds()
	e.gifRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	refuse := false
	e.quota.incResult = &refuse

	err := e.svc.Process(context.Background(), queue.VideoMessage{UserID: alice, JobId: jobID, Key: "converted_alice.mp4", End: 3, FPS: 10, Width: 320})
	if err == nil {
		t.Error("Process returned nil although the quota refused the new gif")
	}
}

func TestEdge_Process_RecordsTheGifSizeAgainstTheByteQuota(t *testing.T) {
	e := newEdgeMedia(t)
	jobID := uuid.NewString()
	e.seedJob(jobID, alice)
	e.processorSucceeds()
	e.gifRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	_ = e.svc.Process(context.Background(), queue.VideoMessage{UserID: alice, JobId: jobID, Key: "converted_alice.mp4", End: 3, FPS: 10, Width: 320})
	if len(e.quota.incCalls) == 0 {
		t.Fatal("quota was never incremented")
	}
	if e.quota.incCalls[0] <= 0 {
		t.Errorf("IncrementUsage addBytes = %d; byte quota can never fill up", e.quota.incCalls[0])
	}
}

func TestEdge_Process_JobStatusWriteFailureIsNotSwallowed(t *testing.T) {
	e := newEdgeMedia(t)
	jobID := uuid.NewString()
	e.seedJob(jobID, alice)
	e.processorSucceeds()
	e.gifRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	e.jobs.updateErr = errors.New("pq: connection reset")

	err := e.svc.Process(context.Background(), queue.VideoMessage{UserID: alice, JobId: jobID, Key: "converted_alice.mp4", End: 3, FPS: 10, Width: 320})
	if err == nil {
		t.Error("Process returned nil although the job status could never be persisted")
	}
}

// ===========================================================================
// ProcessAndSave (upload pre-processing)
// ===========================================================================

// A key that does not start with "<uuid>:" cannot belong to anyone. It must be
// rejected before downloading and transcoding the whole file.
func TestEdge_ProcessAndSave_RejectsKeysWithoutAUserBeforeTranscoding(t *testing.T) {
	e := newEdgeMedia(t)
	calls := 0
	e.proc.EXPECT().PreProcess(gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, string) (*media.PreProcessResult, error) {
			calls++
			return &media.PreProcessResult{VideoKey: "converted_x.mp4", ThumbnailKey: "t.jpg", Size: "10"}, nil
		}).AnyTimes()
	e.storage.EXPECT().Delete(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	for _, key := range []string{"orphan.mp4", "not-a-uuid:clip.mp4", ":clip.mp4"} {
		if err := e.svc.ProcessAndSave(context.Background(), key); err == nil {
			t.Errorf("key %q was accepted", key)
		}
	}
	if calls != 0 {
		t.Errorf("PreProcess ran %d time(s) for keys that belong to nobody", calls)
	}
}

// When the converted file is too large, the objects PreProcess already
// uploaded must be deleted, or every rejected upload leaves files behind.
func TestEdge_ProcessAndSave_OversizedResultCleansUpItsUploads(t *testing.T) {
	e := newEdgeMedia(t)
	e.proc.EXPECT().PreProcess(gomock.Any(), gomock.Any()).
		Return(&media.PreProcessResult{VideoKey: "converted_big.mp4", ThumbnailKey: "thumb_big.jpg", Size: "999999999999"}, nil).AnyTimes()
	var deleted []string
	e.storage.EXPECT().Delete(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, k string) error { deleted = append(deleted, k); return nil }).AnyTimes()

	if err := e.svc.ProcessAndSave(context.Background(), alice+":clip.mp4"); err == nil {
		t.Fatal("oversized video was accepted")
	}
	for _, want := range []string{"converted_big.mp4", "thumb_big.jpg"} {
		if !contains(deleted, want) {
			t.Errorf("%s was left in storage after the upload was rejected (deleted: %v)", want, deleted)
		}
	}
}

func contains(xs []string, s string) bool { return slices.Contains(xs, s) }

func short(s string) string {
	if len(s) > 40 {
		return s[:40] + "…"
	}
	return s
}

// ===========================================================================
// Upload
// ===========================================================================

func TestEdge_Upload_QuotaLookupFailureFailsClosed(t *testing.T) {
	e := newEdgeMedia(t)
	e.quota.getErr = errors.New("pq: connection reset")
	e.storage.EXPECT().Create(gomock.Any(), gomock.Any(), gomock.Any()).Return(u(t, "http://minio/put"), nil).AnyTimes()

	if _, err := e.svc.Upload(context.Background(), "clip.mp4", alice); err == nil {
		t.Error("an upload URL was issued while the quota could not be read")
	}
}

func TestEdge_Upload_OnlyVideoExtensionsAreAccepted(t *testing.T) {
	for _, name := range []string{"evil.exe", "page.html", "x.svg", "notes.txt", "clip." + strings.Repeat("m", 300)} {
		t.Run(name[:min(len(name), 20)], func(t *testing.T) {
			e := newEdgeMedia(t)
			e.storage.EXPECT().Create(gomock.Any(), gomock.Any(), gomock.Any()).Return(u(t, "http://minio/put"), nil).AnyTimes()
			_, err := e.svc.Upload(context.Background(), name, alice)
			if !errors.Is(err, media.ErrInvalidExt) {
				t.Errorf("Upload(%q) err = %v, want ErrInvalidExt", short(name), err)
			}
		})
	}
}

func TestEdge_Upload_VideoExtensionsAreCaseInsensitive(t *testing.T) {
	for _, name := range []string{"clip.mp4", "CLIP.MP4", "a.mov", "b.webm", "c.mkv"} {
		e := newEdgeMedia(t)
		e.storage.EXPECT().Create(gomock.Any(), gomock.Any(), gomock.Any()).Return(u(t, "http://minio/put"), nil).AnyTimes()
		if _, err := e.svc.Upload(context.Background(), name, alice); err != nil {
			t.Errorf("Upload(%q) rejected a valid video name: %v", name, err)
		}
	}
}

// ===========================================================================
// Stream / Download
// ===========================================================================

func TestEdge_Stream_OwnerCanStreamTheirLastUpload(t *testing.T) {
	e := newEdgeMedia(t)
	e.storage.EXPECT().GetStreamURL(gomock.Any(), "converted_alice.mp4", gomock.Any()).Return(u(t, "http://minio/s"), nil).AnyTimes()
	res, err := e.svc.Stream(context.Background(), alice, "converted_alice.mp4")
	if err != nil || res.PresignedUrl == "" {
		t.Errorf("owner could not stream their own upload: %v", err)
	}
}

func TestEdge_Stream_ForeignKeyIsRefused(t *testing.T) {
	e := newEdgeMedia(t)
	e.storage.EXPECT().GetStreamURL(gomock.Any(), gomock.Any(), gomock.Any()).Return(u(t, "http://minio/s"), nil).AnyTimes()
	for _, key := range []string{"converted_alice.mp4", "g.gif", "thumb_x.jpg"} {
		if _, err := e.svc.Stream(context.Background(), bob, key); !errors.Is(err, media.ErrGifOwnerMismatch) {
			t.Errorf("Stream(bob, %q) err = %v, want ErrGifOwnerMismatch", key, err)
		}
	}
}

// The download counter must only move when a URL is actually handed out.
func TestEdge_Download_FailureToMintUrlDoesNotCountADownload(t *testing.T) {
	e := newEdgeMedia(t)
	e.gifRepo.EXPECT().GetOwner(gomock.Any(), "g.gif").Return(alice, nil).AnyTimes()
	e.shareRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any(), gomock.Any()).Return("", sql.ErrNoRows).AnyTimes()
	e.storage.EXPECT().Download(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, errors.New("minio down")).AnyTimes()
	counted := 0
	e.gifRepo.EXPECT().IncrementDownload(gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, string) error { counted++; return nil }).AnyTimes()

	if _, err := e.svc.Download(context.Background(), alice, "g.gif"); err == nil {
		t.Fatal("Download succeeded although storage failed")
	}
	if counted != 0 {
		t.Errorf("download counter incremented %d time(s) for a failed download", counted)
	}
}

// Download replaces the request context with context.Background(), so a
// client disconnect cannot cancel the storage call.
func TestEdge_Download_HonoursCallerCancellation(t *testing.T) {
	e := newEdgeMedia(t)
	e.gifRepo.EXPECT().GetOwner(gomock.Any(), "g.gif").Return(alice, nil).AnyTimes()
	e.shareRepo.EXPECT().GetOwner(gomock.Any(), gomock.Any(), gomock.Any()).Return("", sql.ErrNoRows).AnyTimes()
	e.gifRepo.EXPECT().IncrementDownload(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	var sawCancelled bool
	e.storage.EXPECT().Download(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, _ string, _ time.Duration) (*url.URL, error) {
			sawCancelled = ctx.Err() != nil
			return u(t, "http://minio/d"), nil
		}).AnyTimes()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := e.svc.Download(ctx, alice, "g.gif")
	if err == nil && !sawCancelled {
		t.Error("storage was called with a live context after the caller cancelled")
	}
}

func TestEdge_Download_ExpiredShareGivesNoAccess(t *testing.T) {
	e := newEdgeMedia(t)
	e.gifRepo.EXPECT().GetOwner(gomock.Any(), "g.gif").Return(alice, nil).AnyTimes()
	// The repo filters expired shares, so an expired share looks like no share.
	e.shareRepo.EXPECT().GetOwner(gomock.Any(), bob, "g.gif").Return("", sql.ErrNoRows).AnyTimes()
	e.gifRepo.EXPECT().GetByKey(gomock.Any(), "g.gif", false).Return(media.GifResponse{Key: "g.gif"}, nil).AnyTimes()

	if _, err := e.svc.Download(context.Background(), bob, "g.gif"); !errors.Is(err, media.ErrGifOwnerMismatch) {
		t.Errorf("err = %v, want ErrGifOwnerMismatch", err)
	}
}

// ===========================================================================
// GetGifs
// ===========================================================================

func TestEdge_GetGifs_LimitIsCapped(t *testing.T) {
	e := newEdgeMedia(t)
	var gotLimit int
	e.gifRepo.EXPECT().Get(gomock.Any(), alice, "all", gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _, _ string, limit, _ int) ([]media.GifResponse, error) {
			gotLimit = limit
			return nil, nil
		}).AnyTimes()

	res, _ := e.svc.GetGifs(context.Background(), alice, "all", 1, 1_000_000)
	if gotLimit > 100 {
		t.Errorf("repository asked for %d rows; limit must be capped (≤ 100)", gotLimit)
	}
	if res != nil && res.Limit > 100 {
		t.Errorf("response echoes limit %d", res.Limit)
	}
}

func TestEdge_GetGifs_HugePageDoesNotOverflowTheOffset(t *testing.T) {
	e := newEdgeMedia(t)
	var gotOffset int
	e.gifRepo.EXPECT().Get(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _, _ string, _, offset int) ([]media.GifResponse, error) {
			gotOffset = offset
			return nil, nil
		}).AnyTimes()

	_, _ = e.svc.GetGifs(context.Background(), alice, "all", int(^uint(0)>>1), 20)
	if gotOffset < 0 {
		t.Errorf("offset overflowed to %d", gotOffset)
	}
}
