package server

import (
	"errors"
	"sync"
	"time"
)

var errStaleGeneration = errors.New("playback generation has been replaced")

// generations orders the sources a player opens. Every seek or source change
// uses a higher number, so late requests of an abandoned source are recognized
// and cannot disturb the current one. Zero means the client does not use them.
type generations struct {
	mu       sync.Mutex
	sessions map[string]*openSource
}

type openSource struct {
	generation uint64
	switched   bool // the previous source has been stopped
	seen       time.Time
}

// Players that vanish never say goodbye. Forgetting one that comes back is
// harmless: its next master opens a source again.
const forgottenAfter = 24 * time.Hour

// open makes a generation current, unless a newer one already is.
func (g *generations) open(session string, generation uint64) error {
	if generation == 0 {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	current := g.sessions[session]
	if current == nil {
		g.forgetOldLocked(now)
		current = &openSource{}
		g.sessions[session] = current
	}
	if generation < current.generation {
		return errStaleGeneration
	}
	if generation > current.generation {
		current.generation, current.switched = generation, false
	}
	current.seen = now
	return nil
}

func (g *generations) forgetOldLocked(now time.Time) {
	if g.sessions == nil {
		g.sessions = map[string]*openSource{}
	}
	for session, source := range g.sessions {
		if now.Sub(source.seen) > forgottenAfter {
			delete(g.sessions, session)
		}
	}
}

func (g *generations) check(session string, generation uint64) error {
	if generation == 0 {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	_, err := g.currentLocked(session, generation)
	return err
}

func (g *generations) currentLocked(session string, generation uint64) (*openSource, error) {
	current := g.sessions[session]
	if current == nil || current.generation != generation {
		return nil, errStaleGeneration
	}
	current.seen = time.Now()
	return current, nil
}

// switchSource stops the previous source of a session, once per generation:
// players may fetch the same master again, which must not stop the encoders
// that already serve it. The lock is held meanwhile so that a slow old request
// cannot stop the work of a newer generation.
func (g *generations) switchSource(session string, generation uint64, stop func(session string)) error {
	if generation == 0 {
		stop(session)
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	current, err := g.currentLocked(session, generation)
	if err != nil || current.switched {
		return err
	}
	current.switched = true
	stop(session)
	return nil
}

func (g *generations) forget(session string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.sessions, session)
}
