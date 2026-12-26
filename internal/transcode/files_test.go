package transcode

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/victor141516/Plarr/internal/cache"
)

func TestFileIsNeverServedHalfWrittenAndOutlivesACanceledRequest(t *testing.T) {
	files := newFileCache(cache.New(t.TempDir(), 1<<30), func() {})
	started := make(chan struct{})
	first := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, err := files.get(ctx, "subtitle", ".vtt", func(target string) error {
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
		path, err := files.get(context.Background(), "subtitle", ".vtt", func(target string) error {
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
