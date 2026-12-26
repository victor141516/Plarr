package transcode

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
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

// registry tracks background jobs, session leases and cache pins. They change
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

// cancelLanes stops the session's work in some lanes.
func (r *registry) cancelLanes(session string, lanes ...lane) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, only := range lanes {
		r.leaveLaneLocked(session, only, "")
	}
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
			l.pins = append(slices.Delete(l.pins, index, index+1), pin) // watched last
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
		l.pins = slices.Delete(l.pins, oldest, oldest+1)
	}
	l.pins = append(l.pins, windowPin{lane: in, key: key, release: r.cache.Acquire(key)})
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

// open makes the session follow a window and returns once it is playable,
// starting its writer when nobody has written it yet. The writer keeps going
// afterwards. It reports whether the window was already complete.
func (r *registry) open(ctx context.Context, session string, in lane, files windowFiles, write func(context.Context) error) (complete bool, err error) {
	j, err := r.join(ctx, session, in, files, write)
	if j == nil || err != nil {
		return err == nil, err
	}
	return false, r.waitUntil(ctx, session, j, func() bool { return files.state() != windowEmpty })
}

// join returns the writer that the session now follows, or nil if the window is
// complete. The state on disk only means something while no writer is changing
// it, so both are looked at under one lock.
func (r *registry) join(ctx context.Context, session string, in lane, files windowFiles, write func(context.Context) error) (*job, error) {
	for {
		r.mu.Lock()
		j := r.running[files.key]
		if j != nil && j.stopping {
			r.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-j.done:
				continue
			}
		}
		defer r.mu.Unlock()
		r.leaveLaneLocked(session, in, files.key)
		r.pinLocked(session, in, files.key)
		if j == nil {
			switch files.state() {
			case windowComplete:
				return nil, nil
			case windowPlayable:
				return nil, r.retireLocked(files)
			}
			j = r.startLocked(files.key, in, write)
		}
		j.viewers[session] = struct{}{}
		return j, nil
	}
}

// retireLocked discards a partial window that nobody is writing any more.
// Another writer could not continue it: it would begin at a different source
// keyframe and replace the init segment of fragments already delivered.
func (r *registry) retireLocked(files windowFiles) error {
	// Deleting a long window takes a while. Renaming it is enough to retire it,
	// so the registry stays available meanwhile.
	retired := files.dir + ".retired-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := os.Rename(files.dir, retired); err != nil {
		return fmt.Errorf("retire interrupted window: %w", err)
	}
	go os.RemoveAll(retired)
	return ErrWindowExpired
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

var errNothingProduced = errors.New("generation finished without the expected output")

// ErrInterrupted means that the work was stopped because its viewers left while
// this request was still waiting for it.
var ErrInterrupted = errors.New("generation was interrupted")

// waitUntil waits for the output of a job. Somebody who waits is watching, so
// the lease of the session cannot expire meanwhile.
func (r *registry) waitUntil(ctx context.Context, session string, j *job, ready func() bool) error {
	ticker := time.NewTicker(publishPoll)
	defer ticker.Stop()
	renewed := time.Now()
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
			if errors.Is(j.err, context.Canceled) {
				return ErrInterrupted
			}
			if j.err != nil {
				return j.err
			}
			return errNothingProduced
		case <-ticker.C:
			if time.Since(renewed) > r.idle/3 {
				r.touch(session)
				renewed = time.Now()
			}
		}
	}
}

func (r *registry) find(key string) *job {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running[key]
}

// waitForFile waits for a file that the job for key should publish. It reports
// whether there was such a job; without one, nobody is going to write the file.
func (r *registry) waitForFile(ctx context.Context, session, key, path string) (writing bool, err error) {
	j := r.find(key)
	if j == nil {
		return false, nil
	}
	return true, r.waitUntil(ctx, session, j, func() bool { return fileExists(path) })
}

// close stops every job and waits until their processes are gone.
func (r *registry) close() {
	r.mu.Lock()
	for session := range r.leases {
		r.endSessionLocked(session)
	}
	running := slices.Collect(maps.Values(r.running))
	for _, j := range running {
		j.stopping = true
		j.cancel()
	}
	r.mu.Unlock()
	for _, j := range running {
		<-j.done
	}
}

func (r *registry) evict() {
	if err := r.cache.Evict(); err != nil {
		r.log.Warn("cache eviction deferred", "operation", "cache.evict", "error", err)
	}
}
