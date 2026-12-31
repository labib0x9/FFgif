package ffmpeg

// Edge-case tests for the ffmpeg processor's temp-file handling.
// See tests/EDGE_CASE_TESTS.md. These fail on purpose: the processor builds
// temp paths from the object key, and its deferred os.Remove calls run even
// when the download fails. A crafted key deletes files outside the temp dir.

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/labib0x9/ffgif/internal/media"
)

// failingStorage refuses every download, so the processor exits early and
// only its deferred cleanup runs.
type failingStorage struct{}

var errNoObject = errors.New("object does not exist")

func (failingStorage) Create(context.Context, string, time.Duration) (*url.URL, error) {
	return nil, errNoObject
}
func (failingStorage) CreateSized(context.Context, string, time.Duration, int64) (*url.URL, error) {
	return nil, errNoObject
}
func (failingStorage) StatRaw(context.Context, string) (media.Info, error) {
	return media.Info{}, errNoObject
}
func (failingStorage) DeleteRaw(context.Context, string) error { return errNoObject }
func (failingStorage) Download(context.Context, string, time.Duration) (*url.URL, error) {
	return nil, errNoObject
}
func (failingStorage) IsExists(context.Context, string) (bool, error) { return false, errNoObject }
func (failingStorage) Status(context.Context, string) (media.Info, error) {
	return media.Info{}, errNoObject
}
func (failingStorage) DownloadLocal(context.Context, string, string) error {
	return errNoObject
}
func (failingStorage) DownloadLocalRawVideo(context.Context, string, string) error {
	return errNoObject
}
func (failingStorage) Upload(context.Context, string, string, string) error { return errNoObject }
func (failingStorage) Delete(context.Context, string) error                 { return errNoObject }
func (failingStorage) GetStreamURL(context.Context, string, time.Duration) (*url.URL, error) {
	return nil, errNoObject
}
func (failingStorage) GetThumbnailURL(context.Context, string) (*url.URL, error) {
	return nil, errNoObject
}

// sandbox points os.TempDir() at root/tmp and plants victim files in root,
// outside the temp dir. It returns a function reporting which were deleted.
func sandbox(t *testing.T, victims ...string) func() []string {
	t.Helper()
	root := t.TempDir()
	tmp := filepath.Join(root, "tmp")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	for _, v := range victims {
		if err := os.WriteFile(filepath.Join(root, v), []byte("precious"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return func() []string {
		var gone []string
		for _, v := range victims {
			if _, err := os.Stat(filepath.Join(root, v)); errors.Is(err, os.ErrNotExist) {
				gone = append(gone, v)
			}
		}
		return gone
	}
}

func TestEdge_Process_CraftedKeyCannotDeleteFilesOutsideTheTempDir(t *testing.T) {
	deleted := sandbox(t, "victim.mp4", "victim.jpg")

	_, err := NewFmeg(failingStorage{}).Process(context.Background(), "job-1", "/../../victim", 0, 2, 320, 10, true)
	if err == nil {
		t.Fatal("Process succeeded with a storage that has no objects")
	}
	if gone := deleted(); len(gone) > 0 {
		t.Errorf("Process deleted files outside the temp dir: %v (key %q)", gone, "/../../victim")
	}
}

func TestEdge_PreProcess_CraftedKeyCannotDeleteFilesOutsideTheTempDir(t *testing.T) {
	deleted := sandbox(t, "victim", "victim.jpg")

	_, err := NewFmeg(failingStorage{}).PreProcess(context.Background(), "/../../victim")
	if err == nil {
		t.Fatal("PreProcess succeeded with a storage that has no objects")
	}
	if gone := deleted(); len(gone) > 0 {
		t.Errorf("PreProcess deleted files outside the temp dir: %v", gone)
	}
}

// Two jobs on the same source key run concurrently (the worker has
// concurrency 2). They must not share temp file names, or one job deletes or
// overwrites the other's input mid-encode.
func TestEdge_Process_TempPathsAreUniquePerJob(t *testing.T) {
	sandbox(t)
	seen := map[string]string{}
	rec := &recordingStorage{onDownload: func(dest string) {
		if prev, ok := seen[dest]; ok {
			t.Errorf("jobs %s and job-2 both use temp file %s", prev, dest)
		}
		seen[dest] = "job-1"
	}}
	_, _ = NewFmeg(rec).Process(context.Background(), "job-1", "converted_x.mp4", 0, 2, 320, 10, true)
	_, _ = NewFmeg(rec).Process(context.Background(), "job-2", "converted_x.mp4", 0, 2, 320, 10, true)
}

type recordingStorage struct {
	failingStorage
	onDownload func(dest string)
}

func (r *recordingStorage) DownloadLocal(_ context.Context, _ string, dest string) error {
	r.onDownload(dest)
	return errNoObject
}
