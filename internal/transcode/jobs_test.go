package transcode

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/victor141516/Plarr/internal/cache"
)

var discardLog = slog.New(slog.NewTextHandler(io.Discard, nil))

func testRegistry(t *testing.T, cacheLimit int64) *registry {
	t.Helper()
	r := newRegistry(cache.New(t.TempDir(), cacheLimit), discardLog)
	r.idle = time.Minute
	t.Cleanup(func() {
		r.mu.Lock()
		var running []*job
		for _, j := range r.running {
			if j.cancel != nil {
				j.cancel()
			}
			running = append(running, j)
		}
		r.mu.Unlock()
		for _, j := range running {
			<-j.done
		}
	})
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
	if err := r.watch(context.Background(), session, in, files, func(ctx context.Context) error {
		publish(t, files, "")
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return stopped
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
	err := r.watch(ctx, "viewer", laneAudio, files, func(context.Context) error {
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

func TestSharedWriterStopsWithItsLastViewer(t *testing.T) {
	r := testRegistry(t, 1<<30)
	stopped := startWriter(t, r, "a", laneVideo, "shared")
	files := r.window("shared")
	if err := r.watch(context.Background(), "b", laneVideo, files, func(context.Context) error {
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

func TestNewViewerWaitsForAStoppingWriterAndStartsAgain(t *testing.T) {
	r := testRegistry(t, 1<<30)
	files := r.window("window")
	exit := make(chan struct{})
	if err := r.watch(context.Background(), "a", laneVideo, files, func(ctx context.Context) error {
		publish(t, files, "")
		<-ctx.Done()
		<-exit // still flushing while the next viewer arrives
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	r.cancel("a")
	var restarted atomic.Bool
	joined := make(chan error, 1)
	go func() {
		_, err := r.join(context.Background(), "b", laneVideo, files, func(ctx context.Context) error {
			restarted.Store(true)
			<-ctx.Done()
			return ctx.Err()
		})
		joined <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if restarted.Load() {
		t.Fatal("two writers owned the same window")
	}
	close(exit)
	if err := <-joined; err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for !restarted.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !restarted.Load() {
		t.Fatal("the new viewer never got a writer")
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
		r.pin("viewer", laneVideo, key)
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

func TestOnlyAbandonedPartialWindowsAreRetired(t *testing.T) {
	r := testRegistry(t, 1<<30)
	publish(t, r.window("partial"), "")
	publish(t, r.window("complete"), "#EXT-X-ENDLIST\n")
	startWriter(t, r, "viewer", laneVideo, "active")
	if !r.retireInterrupted(r.window("partial")) || fileExists(r.window("partial").dir) {
		t.Fatal("interrupted window would be continued by another writer")
	}
	if r.retireInterrupted(r.window("complete")) || r.retireInterrupted(r.window("active")) {
		t.Fatal("a usable window was discarded")
	}
}

func TestWaitForFileReportsWhyTheFileNeverCame(t *testing.T) {
	r := testRegistry(t, 1<<30)
	want := errors.New("ffmpeg stopped")
	files := r.window("window")
	fail := make(chan struct{})
	if err := r.watch(context.Background(), "viewer", laneVideo, files, func(context.Context) error {
		publish(t, files, "")
		<-fail
		return want
	}); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		result <- r.waitForFile(context.Background(), "window", filepath.Join(files.dir, "segment-00001.ts"))
	}()
	time.Sleep(30 * time.Millisecond)
	close(fail)
	if err := <-result; !errors.Is(err, want) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestFileIsNeverServedHalfWrittenAndOutlivesACanceledRequest(t *testing.T) {
	r := testRegistry(t, 1<<30)
	started := make(chan struct{})
	first := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, err := r.file(ctx, "subtitle", ".vtt", func(target string) error {
			_ = os.WriteFile(target, []byte("half"), 0o640)
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
		first <- err
	}()
	<-started
	second := make(chan string, 1)
	go func() {
		path, err := r.file(context.Background(), "subtitle", ".vtt", func(target string) error {
			return os.WriteFile(target, []byte("complete"), 0o640)
		})
		if err != nil {
			t.Error(err)
		}
		second <- path
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request returned %v", err)
	}
	contents, err := os.ReadFile(<-second)
	if err != nil || string(contents) != "complete" {
		t.Fatalf("waiting request received %q, %v", contents, err)
	}
}
