package transcode

import (
	"strings"
	"sync"
	"time"
	"unicode"
)

const maxPlaybackDiagnosticSessions = 64

type AttemptStatus string

const (
	attemptRunning   AttemptStatus = "running"
	attemptActive    AttemptStatus = "active" // delivering while it encodes
	attemptSucceeded AttemptStatus = "succeeded"
	attemptFailed    AttemptStatus = "failed"
	attemptSkipped   AttemptStatus = "skipped"
	attemptCanceled  AttemptStatus = "canceled"
)

type StrategyAttempt struct {
	Name   string        `json:"name"`
	Status AttemptStatus `json:"status"`
	Error  string        `json:"error,omitempty"`
}

// PlaybackStrategyDiagnostics tells the player's diagnostics panel how its
// video is produced.
type PlaybackStrategyDiagnostics struct {
	Rendition string            `json:"rendition,omitempty"`
	Height    int               `json:"height,omitempty"`
	Color     ColorMode         `json:"color,omitempty"`
	SourceHDR bool              `json:"sourceHDR"`
	Attempts  []StrategyAttempt `json:"attempts"`
	Selected  string            `json:"selected,omitempty"`
}

// strategyTraces keeps the latest trace of each session.
type strategyTraces struct {
	mu        sync.Mutex
	bySession map[string]*strategyTrace
}

func newStrategyTraces() *strategyTraces {
	return &strategyTraces{bySession: map[string]*strategyTrace{}}
}

// strategyTrace records one window's encode. A job that has been replaced keeps
// writing to its own trace, which nobody reads any more. A nil trace ignores
// everything, for work that has no diagnostics.
type strategyTrace struct {
	owner     *strategyTraces
	key       string
	updatedAt time.Time
	value     PlaybackStrategyDiagnostics
}

// begin returns the trace of a window, continuing it if the session already
// follows that window.
func (t *strategyTraces) begin(session, key string, summary *PlaybackStrategyDiagnostics) *strategyTrace {
	if summary == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if current := t.bySession[session]; current != nil && current.key == key {
		current.updatedAt = time.Now()
		return current
	}
	if len(t.bySession) >= maxPlaybackDiagnosticSessions {
		t.dropOldestLocked()
	}
	trace := &strategyTrace{owner: t, key: key, updatedAt: time.Now(), value: *summary}
	t.bySession[session] = trace
	return trace
}

func (t *strategyTraces) dropOldestLocked() {
	oldest := ""
	for session, trace := range t.bySession {
		if oldest == "" || trace.updatedAt.Before(t.bySession[oldest].updatedAt) {
			oldest = session
		}
	}
	delete(t.bySession, oldest)
}

func (t *strategyTraces) snapshot(session string) PlaybackStrategyDiagnostics {
	t.mu.Lock()
	defer t.mu.Unlock()
	result := PlaybackStrategyDiagnostics{}
	if trace := t.bySession[session]; trace != nil {
		result = trace.value
	}
	result.Attempts = append([]StrategyAttempt{}, result.Attempts...)
	return result
}

func (t *strategyTrace) update(change func(*PlaybackStrategyDiagnostics)) {
	if t == nil {
		return
	}
	t.owner.mu.Lock()
	defer t.owner.mu.Unlock()
	t.updatedAt = time.Now()
	change(&t.value)
}

func (t *strategyTrace) add(attempt StrategyAttempt) {
	t.update(func(d *PlaybackStrategyDiagnostics) { d.Attempts = append(d.Attempts, attempt) })
}

// settle changes the attempt in progress. Several viewers can share an encode,
// so a trace may not contain the attempt that is being reported.
func (t *strategyTrace) settle(status AttemptStatus, failure string, selected bool) {
	t.update(func(d *PlaybackStrategyDiagnostics) {
		if len(d.Attempts) == 0 {
			return
		}
		last := &d.Attempts[len(d.Attempts)-1]
		if last.Status != attemptRunning && last.Status != attemptActive {
			return
		}
		last.Status, last.Error = status, failure
		if selected {
			d.Selected = last.Name
		}
	})
}

func (t *strategyTrace) started(name string) {
	t.add(StrategyAttempt{Name: name, Status: attemptRunning})
}

func (t *strategyTrace) skipped(name string) {
	t.add(StrategyAttempt{Name: name, Status: attemptSkipped, Error: "Unavailable after an earlier runtime failure."})
}

func (t *strategyTrace) active()    { t.settle(attemptActive, "", true) }
func (t *strategyTrace) succeeded() { t.settle(attemptSucceeded, "", true) }
func (t *strategyTrace) canceled() {
	t.settle(attemptCanceled, "Playback changed or closed.", false)
}
func (t *strategyTrace) failed(err error) {
	t.settle(attemptFailed, strategyErrorSummary(err), false)
}

// cached records that a finished window was reused.
func (t *strategyTrace) cached() {
	const name = "hls-cache"
	t.update(func(d *PlaybackStrategyDiagnostics) {
		if d.Selected != name {
			d.Attempts = append(d.Attempts, StrategyAttempt{Name: name, Status: attemptSucceeded})
			d.Selected = name
		}
	})
}

func strategyErrorSummary(err error) string {
	if err == nil {
		return ""
	}
	raw := strings.ReplaceAll(err.Error(), "\r", "\n")
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, line))
		if line == "" {
			continue
		}
		const prefix = "FFmpeg failed: "
		line = strings.TrimPrefix(line, prefix)
		if len(line) > 240 {
			line = line[:237] + "..."
		}
		return line
	}
	return "Conversion process failed."
}
