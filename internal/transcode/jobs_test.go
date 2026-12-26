package transcode

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/victor141516/Plarr/internal/cache"
)

var discardLog = slog.New(slog.NewTextHandler(io.Discard, nil))

func testRegistry(t *testing.T, cacheLimit int64) *registry {
	t.Helper()
	r := newRegistry(cache.New(t.TempDir(), cacheLimit), discardLog)
	r.idle = time.Minute
	t.Cleanup(r.close)
	return r
}

func (r *registry) window(key string) windowFiles {
	return newWindowFiles(r.cache.Root, key, transportSuffix)
}

func publish(t *testing.T, files windowFiles, trailer string) {
	t.Helper()
	if err := files.reset(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(files.dir, "segment-00000"+files.suffix), []byte("segment"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.playlist, []byte("#EXTM3U\n#EXTINF:2.000,\nsegment-00000"+files.suffix+"\n"+trailer), 0o640); err != nil {
		t.Fatal(err)
	}
}

// startWriter publishes one segment and then keeps writing until canceled.
func startWriter(t *testing.T, r *registry, session string, in lane, key string) (stopped chan struct{}) {
	t.Helper()
	stopped = make(chan struct{})
	files := r.window(key)
	if _, err := r.open(context.Background(), session, in, files, func(ctx context.Context) error {
		publish(t, files, "")
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return stopped
}

func openComplete(t *testing.T, r *registry, session, key string) {
	t.Helper()
	complete, err := r.open(context.Background(), session, laneVideo, r.window(key), func(context.Context) error {
		t.Error("a complete window was written again")
		return nil
	})
	if err != nil || !complete {
		t.Fatalf("complete window: complete=%v err=%v", complete, err)
	}
}

func expectStopped(t *testing.T, stopped <-chan struct{}, message string) {
	t.Helper()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal(message)
	}
}

func expectRunning(t *testing.T, stopped <-chan struct{}, message string) {
	t.Helper()
	select {
	case <-stopped:
		t.Fatal(message)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestWriterSurvivesTheRequestThatStartedIt(t *testing.T) {
	r := testRegistry(t, 1<<30)
	files := r.window("window")
	proceed, finished := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := r.open(ctx, "viewer", laneAudio, files, func(context.Context) error {
		defer close(finished)
		<-proceed
		publish(t, files, "")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the canceled request to return, got %v", err)
	}
	close(proceed)
	expectStopped(t, finished, "background job did not finish")
	if files.state() != windowPlayable {
		t.Fatal("canceled request killed the background job")
	}
}

func TestStartingAnotherVideoWindowStopsOnlyThePreviousVideo(t *testing.T) {
	r := testRegistry(t, 1<<30)
	video := startWriter(t, r, "viewer", laneVideo, "first")
	audio := startWriter(t, r, "viewer", laneAudio, "audio")
	startWriter(t, r, "viewer", laneVideo, "second")
	expectStopped(t, video, "previous video job continued after a source switch")
	expectRunning(t, audio, "switching video stopped the shared audio lane")
	r.cancel("viewer")
	expectStopped(t, audio, "closing the session left its audio running")
}

func TestSwitchingToAFinishedWindowStopsThePreviousWriter(t *testing.T) {
	r := testRegistry(t, 1<<30)
	stopped := startWriter(t, r, "viewer", laneVideo, "first")
	publish(t, r.window("cached"), "#EXT-X-ENDLIST\n")
	openComplete(t, r, "viewer", "cached")
	expectStopped(t, stopped, "an abandoned window kept its encoder")
}

func TestReturningToAWindowKeepsItProtected(t *testing.T) {
	r := testRegistry(t, 0)
	for _, key := range []string{"a", "b", "a", "c"} {
		if !fileExists(r.window(key).playlist) {
			publish(t, r.window(key), "#EXT-X-ENDLIST\n")
		}
		openComplete(t, r, "viewer", key)
	}
	r.evict()
	if !fileExists(r.window("a").playlist) || fileExists(r.window("b").dir) {
		t.Fatal("the previous window was evicted instead of the oldest")
	}
}

func TestSharedWriterStopsWithItsLastViewer(t *testing.T) {
	r := testRegistry(t, 1<<30)
	stopped := startWriter(t, r, "a", laneVideo, "shared")
	files := r.window("shared")
	if _, err := r.open(context.Background(), "b", laneVideo, files, func(context.Context) error {
		t.Error("a second encoder was started for the same window")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.cancel("a")
	expectRunning(t, stopped, "first viewer stopped the encoder that the second is watching")
	r.cancel("b")
	expectStopped(t, stopped, "shared encoder kept running after the final viewer left")
}

func TestStoppingWriterIsNeitherJoinedNorContinued(t *testing.T) {
	r := testRegistry(t, 1<<30)
	files := r.window("window")
	exit := make(chan struct{})
	if _, err := r.open(context.Background(), "a", laneVideo, files, func(ctx context.Context) error {
		publish(t, files, "")
		<-ctx.Done()
		<-exit // still flushing while the next viewer arrives
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	r.cancel("a")
	opened := make(chan error, 1)
	go func() {
		_, err := r.open(context.Background(), "b", laneVideo, files, func(context.Context) error {
			t.Error("another writer took over a partial window")
			return nil
		})
		opened <- err
	}()
	select {
	case err := <-opened:
		t.Fatalf("the window was judged while its writer was changing it: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(exit)
	if err := <-opened; !errors.Is(err, ErrWindowExpired) {
		t.Fatalf("a partial window was not retired: %v", err)
	}
	startWriter(t, r, "b", laneVideo, "window")
}

func TestThumbnailsContinueWhenTheSourceChanges(t *testing.T) {
	r := testRegistry(t, 1<<30)
	video := startWriter(t, r, "viewer", laneVideo, "video")
	thumbnails := make(chan struct{})
	r.follow("viewer", lanePreview, "thumbnails", func(ctx context.Context) error {
		<-ctx.Done()
		close(thumbnails)
		return ctx.Err()
	})
	r.cancelLanes("viewer", laneVideo, laneAudio)
	expectStopped(t, video, "the previous source kept its encoder")
	expectRunning(t, thumbnails, "a source change stopped the thumbnails")
	r.cancel("viewer")
	expectStopped(t, thumbnails, "closing the player left its thumbnails running")
}

func TestWaitingForASlowStartKeepsTheLease(t *testing.T) {
	r := testRegistry(t, 1<<30)
	r.idle = 90 * time.Millisecond
	files := r.window("window")
	if _, err := r.open(context.Background(), "receiver", laneVideo, files, func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(400 * time.Millisecond):
			publish(t, files, "")
			return nil
		}
	}); err != nil {
		t.Fatalf("a slow encoder was abandoned while somebody waited for it: %v", err)
	}
}

func TestAbandonedSessionStopsItsWritersUnlessRenewed(t *testing.T) {
	r := testRegistry(t, 1<<30)
	r.idle = 150 * time.Millisecond
	stopped := startWriter(t, r, "browser", laneVideo, "leased")
	for range 5 {
		time.Sleep(60 * time.Millisecond)
		r.touch("browser")
	}
	select {
	case <-stopped:
		t.Fatal("a renewed lease expired")
	default:
	}
	expectStopped(t, stopped, "job survived after its browser session lease expired")
}

func TestWatchedWindowsAreNotEvicted(t *testing.T) {
	r := testRegistry(t, 0) // everything unprotected is evicted
	exists := func(key string) bool { return fileExists(r.window(key).playlist) }
	for _, key := range []string{"first", "second", "third"} {
		publish(t, r.window(key), "#EXT-X-ENDLIST\n")
		openComplete(t, r, "viewer", key)
	}
	r.evict()
	if exists("first") {
		t.Fatal("windows from earlier seeks stayed pinned")
	}
	if !exists("second") || !exists("third") {
		t.Fatal("the current or previous window was evicted while watched")
	}
	r.touch("viewer")
	r.evict()
	if !exists("third") {
		t.Fatal("renewing the lease dropped its pins")
	}
	r.cancel("viewer")
	r.evict()
	if exists("third") {
		t.Fatal("closed viewer kept its window pinned")
	}
}

func TestWaitForFileReportsWhyTheFileNeverCame(t *testing.T) {
	r := testRegistry(t, 1<<30)
	want := errors.New("ffmpeg stopped")
	files := r.window("window")
	fail := make(chan struct{})
	if _, err := r.open(context.Background(), "viewer", laneVideo, files, func(context.Context) error {
		publish(t, files, "")
		<-fail
		return want
	}); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := r.waitForFile(context.Background(), "viewer", "window", filepath.Join(files.dir, "segment-00001.ts"))
		result <- err
	}()
	time.Sleep(30 * time.Millisecond)
	close(fail)
	if err := <-result; !errors.Is(err, want) {
		t.Fatalf("unexpected error: %v", err)
	}
}
