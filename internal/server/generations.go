package server

import (
	"errors"
	"sync"
)

var errStaleGeneration = errors.New("playback generation has been replaced")

// generations orders the sources a player opens. Every seek or source change
// uses a higher number, so late requests of an abandoned source are recognized
// and cannot disturb the current one. Zero means the client does not use them.
type generations struct {
	mu       sync.Mutex
	current  map[string]uint64
	switched map[string]uint64
}

// open makes a generation current, unless a newer one already is.
func (g *generations) open(session string, generation uint64) error {
	if generation == 0 {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if generation < g.current[session] {
		return errStaleGeneration
	}
	if g.current == nil {
		g.current = map[string]uint64{}
	}
	g.current[session] = generation
	return nil
}

func (g *generations) check(session string, generation uint64) error {
	if generation == 0 {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if generation != g.current[session] {
		return errStaleGeneration
	}
	return nil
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
	if generation != g.current[session] {
		return errStaleGeneration
	}
	if g.switched[session] == generation {
		return nil
	}
	if g.switched == nil {
		g.switched = map[string]uint64{}
	}
	g.switched[session] = generation
	stop(session)
	return nil
}

func (g *generations) forget(session string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.current, session)
	delete(g.switched, session)
}
