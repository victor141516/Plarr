package transcode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/victor141516/Plarr/internal/cache"
)

// fileCache keeps results that are a single file, such as subtitles and
// thumbnails, and produces each of them at most once at a time.
type fileCache struct {
	cache *cache.Manager
	evict func()

	mu        sync.Mutex
	producing map[string]*production
}

type production struct {
	done chan struct{}
	err  error // valid once done is closed
}

func newFileCache(c *cache.Manager, evict func()) *fileCache {
	return &fileCache{cache: c, evict: evict, producing: map[string]*production{}}
}

func (f *fileCache) path(key, extension string) string {
	return filepath.Join(f.cache.Root, key+extension)
}

// get returns the cached file, producing it when needed. Requests share the
// work, and one of them giving up does not fail the others.
func (f *fileCache) get(ctx context.Context, key, extension string, produce func(target string) error) (string, error) {
	target := f.path(key, extension)
	for {
		if fileExists(target) {
			now := time.Now()
			_ = os.Chtimes(target, now, now)
			return target, nil
		}
		f.mu.Lock()
		p := f.producing[key]
		if p == nil {
			p = &production{done: make(chan struct{})}
			f.producing[key] = p
			f.mu.Unlock()
			p.err = f.produce(key, extension, produce)
			f.mu.Lock()
			delete(f.producing, key)
			f.mu.Unlock()
			close(p.done)
			return target, p.err
		}
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-p.done:
			if p.err != nil && !errors.Is(p.err, context.Canceled) {
				return "", p.err
			}
		}
	}
}

func (f *fileCache) produce(key, extension string, produce func(target string) error) error {
	release := f.cache.Acquire(key)
	defer release()
	// Readers must never find a half-written result. The extension stays last
	// because FFmpeg chooses the format from it.
	temporary := f.path(key, ".partial"+extension)
	defer os.Remove(temporary)
	if err := produce(temporary); err != nil {
		return err
	}
	if err := os.Rename(temporary, f.path(key, extension)); err != nil {
		return err
	}
	f.evict()
	return nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
