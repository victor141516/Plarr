package transcode

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/victor141516/Plarr/internal/cache"
)

const (
	defaultSessionIdle = 15 * time.Second
	publishPoll        = 25 * time.Millisecond
)

// lane groups jobs that replace each other within one session. Adaptive and
// Original video share a lane, so choosing one stops the other.
type lane string

const (
	laneVideo   lane = "video"
	laneAudio   lane = "audio"
	lanePreview lane = "preview"
	laneNone    lane = ""
)

// job is one running writer. It belongs to its cache key, not to whoever asked
// first: any number of viewers can share it, and it stops when the last leaves.
type job struct {
	done     chan struct{}
	err      error // valid once done is closed
	cancel   context.CancelFunc
	lane     lane
	viewers  map[string]struct{}
	stopping bool
}

// lease keeps the work of one session alive while its player is.
type lease struct {
	timer      *time.Timer
	generation uint64
	pins       []windowPin // oldest first
}

type windowPin struct {
	lane    lane
	key     string
	release func()
}

// registry tracks running jobs, session leases and cache pins. They change
// together, so one mutex guards them all. Lock order: registry, then cache.
// Cache.Evict must never run while holding the registry.
type registry struct {
	cache *cache.Manager
	log   *slog.Logger
	idle  time.Duration

	mu      sync.Mutex
	running map[string]*job
	leases  map[string]*lease
}

func newRegistry(c *cache.Manager, log *slog.Logger) *registry {
	return &registry{cache: c, log: log, idle: defaultSessionIdle, running: map[string]*job{}, leases: map[string]*lease{}}
}

func (r *registry) touch(session string) {
	if session == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.touchLocked(session)
}

func (r *registry) touchLocked(session string) *lease {
	l := r.leases[session]
	if l == nil {
		l = &lease{}
		r.leases[session] = l
	} else {
		l.timer.Stop()
	}
	// A timer that already fired waits for the lock; the generation tells it
	// that the lease was renewed meanwhile.
	l.generation++
	generation := l.generation
	l.timer = time.AfterFunc(r.idle, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.leases[session] == l && l.generation == generation {
			r.endSessionLocked(session)
		}
	})
	return l
}

func (r *registry) cancel(session string) {
	if session == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.endSessionLocked(session)
}

func (r *registry) endSessionLocked(session string) {
	if l := r.leases[session]; l != nil {
		l.timer.Stop()
		for _, pin := range l.pins {
			pin.release()
		}
		delete(r.leases, session)
	}
	for _, active := range r.running {
		active.leave(session)
	}
}

// cancelLane stops the session's work in one lane.
func (r *registry) cancelLane(session string, only lane) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.leaveLaneLocked(session, only, "")
}

func (r *registry) leaveLaneLocked(session string, only lane, exceptKey string) {
	for key, active := range r.running {
		if active.lane == only && key != exceptKey {
			active.leave(session)
		}
	}
}

func (j *job) leave(session string) {
	if _, watching := j.viewers[session]; !watching {
		return
	}
	delete(j.viewers, session)
	if len(j.viewers) == 0 {
		j.stopping = true
		j.cancel()
	}
}

// pinLocked protects a window from eviction while the session watches it. The
// current and the previous window of a lane stay, which covers seamless quality
// switches without keeping every seek of the evening.
func (r *registry) pinLocked(session string, in lane, key string) {
	l := r.touchLocked(session)
	oldest, count := -1, 0
	for index, pin := range l.pins {
		if pin.key == key {
			return
		}
		if pin.lane == in {
			if oldest < 0 {
				oldest = index
			}
			count++
		}
	}
	if count >= 2 {
		l.pins[oldest].release()
		l.pins = append(l.pins[:oldest], l.pins[oldest+1:]...)
	}
	l.pins = append(l.pins, windowPin{lane: in, key: key, release: r.cache.Acquire(key)})
}

func (r *registry) pin(session string, in lane, key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pinLocked(session, in, key)
}

// startLocked runs work in the background. Its context deliberately outlives
// the request: only its viewers can stop it.
func (r *registry) startLocked(key string, in lane, work func(context.Context) error) *job {
	ctx, cancel := context.WithCancel(context.Background())
	j := &job{done: make(chan struct{}), cancel: cancel, lane: in, viewers: map[string]struct{}{}}
	r.running[key] = j
	go func() {
		defer cancel()
		release := r.cache.Acquire(key)
		j.err = work(ctx)
		release()
		// The job must be gone before anyone waiting for it looks again.
		r.mu.Lock()
		delete(r.running, key)
		r.mu.Unlock()
		close(j.done)
	}()
	return j
}

// watch makes the session follow a window, starting its writer when needed, and
// returns once the window is playable. The writer keeps going afterwards.
func (r *registry) watch(ctx context.Context, session string, in lane, files windowFiles, write func(context.Context) error) error {
	j, err := r.join(ctx, session, in, files, write)
	if err != nil {
		return err
	}
	return r.waitUntil(ctx, j, func() bool { return files.state() != windowEmpty })
}

// follow makes the session share background work without waiting for it.
func (r *registry) follow(session string, in lane, key string, work func(context.Context) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j := r.running[key]
	if j == nil {
		j = r.startLocked(key, in, work)
	}
	if !j.stopping {
		j.viewers[session] = struct{}{}
		r.touchLocked(session)
	}
}

func (r *registry) join(ctx context.Context, session string, in lane, files windowFiles, write func(context.Context) error) (*job, error) {
	for {
		r.mu.Lock()
		r.leaveLaneLocked(session, in, files.key)
		j := r.running[files.key]
		if j != nil && j.stopping {
			// The previous writer is exiting and leaves a partial window. Wait
			// until it is gone, then start over.
			r.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-j.done:
				continue
			}
		}
		if j == nil {
			j = r.startLocked(files.key, in, write)
		}
		j.viewers[session] = struct{}{}
		r.pinLocked(session, in, files.key)
		r.mu.Unlock()
		return j, nil
	}
}

var errNothingProduced = errors.New("generation finished without the expected output")

func (r *registry) waitUntil(ctx context.Context, j *job, ready func() bool) error {
	ticker := time.NewTicker(publishPoll)
	defer ticker.Stop()
	for {
		if ready() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-j.done:
			if ready() {
				return nil
			}
			if j.err != nil {
				return j.err
			}
			return errNothingProduced
		case <-ticker.C:
		}
	}
}

func (r *registry) find(key string) *job {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running[key]
}

// waitForFile waits for a file that the job for key is expected to publish.
func (r *registry) waitForFile(ctx context.Context, key, path string) error {
	j := r.find(key)
	if j == nil {
		if fileExists(path) {
			return nil
		}
		return errNothingProduced
	}
	return r.waitUntil(ctx, j, func() bool { return fileExists(path) })
}

// retireInterrupted discards a partial window that nobody is writing any more.
// Another writer could not continue it: it would begin at a different source
// keyframe and replace the init segment of fragments already delivered.
func (r *registry) retireInterrupted(files windowFiles) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running[files.key] != nil || files.state() != windowPlayable {
		return false
	}
	if err := os.RemoveAll(files.dir); err != nil {
		r.log.Warn("interrupted HLS window could not be retired", "operation", "hls.retire", "cacheKey", files.key, "error", err)
		return false
	}
	return true
}

// file returns a cached single-file result, producing it at most once at a
// time. Requests share the work, and one of them giving up does not fail the
// others.
func (r *registry) file(ctx context.Context, key, extension string, produce func(target string) error) (string, error) {
	target := filepath.Join(r.cache.Root, key+extension)
	for {
		if fileExists(target) {
			now := time.Now()
			_ = os.Chtimes(target, now, now)
			return target, nil
		}
		r.mu.Lock()
		j := r.running[key]
		if j == nil {
			j = &job{done: make(chan struct{}), lane: laneNone}
			r.running[key] = j
			r.mu.Unlock()
			j.err = r.produceFile(key, target, extension, produce)
			r.mu.Lock()
			delete(r.running, key)
			r.mu.Unlock()
			close(j.done)
			return target, j.err
		}
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-j.done:
			if j.err != nil && !errors.Is(j.err, context.Canceled) {
				return "", j.err
			}
		}
	}
}

func (r *registry) produceFile(key, target, extension string, produce func(target string) error) error {
	release := r.cache.Acquire(key)
	defer release()
	// Readers must never find a half-written result. The extension stays last
	// because FFmpeg chooses the format from it.
	temporary := filepath.Join(r.cache.Root, key+".partial"+extension)
	defer os.Remove(temporary)
	if err := produce(temporary); err != nil {
		return err
	}
	if err := os.Rename(temporary, target); err != nil {
		return err
	}
	r.evict()
	return nil
}

func (r *registry) evict() {
	if err := r.cache.Evict(); err != nil {
		r.log.Warn("cache eviction deferred", "operation", "cache.evict", "error", err)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
