package server

import (
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/victor141516/Plarr/internal/probe"
	"github.com/victor141516/Plarr/internal/transcode"
)

// playback is what a client chose when it opened a source. Everything else is
// derived from the file, so URLs never carry facts the server already knows.
type playback struct {
	file       mediaFile
	source     probe.Result
	session    string
	generation uint64
	start      float64
	color      transcode.ColorMode
	audio      string
	copyMP3    bool
	token      string
}

func parsePlayback(query url.Values, file mediaFile, source probe.Result) playback {
	p := playback{
		file:    file,
		source:  source,
		session: validSession(query.Get("session")),
		start:   startPosition(query.Get("start"), source.DurationSeconds),
		color:   transcode.ColorSDR,
		audio:   query.Get("audio"),
		copyMP3: query.Get("audioMode") == "copy",
		token:   query.Get("playback_token"),
	}
	p.generation, _ = parseGeneration(query.Get("generation"))
	if query.Get("color") == string(transcode.ColorHDR) && probe.IsHDR(source.Video) {
		p.color = transcode.ColorHDR
	}
	return p
}

// query carries the choices to the playlists and segments of this source.
func (p playback) query() string {
	q := url.Values{}
	if p.start > 0 {
		q.Set("start", strconv.FormatFloat(p.start, 'f', 3, 64))
	}
	if p.session != "" {
		q.Set("session", p.session)
	}
	if p.generation > 0 {
		q.Set("generation", strconv.FormatUint(p.generation, 10))
	}
	if p.color == transcode.ColorHDR {
		q.Set("color", string(p.color))
	}
	if p.audio != "" {
		q.Set("audio", p.audio)
	}
	if p.copyMP3 {
		q.Set("audioMode", "copy")
	}
	if p.token != "" {
		q.Set("playback_token", p.token)
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

func (p playback) position() transcode.Position {
	return transcode.Position{Path: p.file.path, Start: p.start}
}

func (p playback) audioPlan() transcode.AudioPlan {
	return transcode.PlanAudio(p.source, p.audio, p.copyMP3)
}

func (p playback) original() transcode.Original {
	window := transcode.Original{Position: p.position(), Audio: p.audioPlan()}
	if p.source.Video != nil {
		window.VideoCodec = p.source.Video.CodecName
	}
	return window
}

func startPosition(raw string, duration float64) float64 {
	start, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(start) || start < 0 {
		return 0
	}
	if duration > 0 && start >= duration {
		return max(0, duration-0.1)
	}
	return start
}

func parseGeneration(raw string) (generation uint64, valid bool) {
	if raw == "" {
		return 0, true
	}
	generation, err := strconv.ParseUint(raw, 10, 64)
	return generation, err == nil && generation > 0
}

var sessionName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

func validSession(session string) string {
	if !sessionName.MatchString(session) {
		return ""
	}
	return session
}

// sessionParam reads the session that a playback control request is about.
func sessionParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	session := validSession(chi.URLParam(r, "session"))
	if session == "" {
		problem(w, http.StatusBadRequest, "invalid_session", "The playback session is invalid.")
	}
	return session, session != ""
}

func (s *Server) playbackHeartbeat(w http.ResponseWriter, r *http.Request) {
	if session, ok := sessionParam(w, r); ok {
		s.Transcode.TouchSession(session)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) playbackClose(w http.ResponseWriter, r *http.Request) {
	if session, ok := sessionParam(w, r); ok {
		s.Transcode.CancelSession(session)
		s.generations.forget(session)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) playbackDiagnostics(w http.ResponseWriter, r *http.Request) {
	if session, ok := sessionParam(w, r); ok {
		jsonResponse(w, http.StatusOK, s.Transcode.StrategyDiagnostics(session))
	}
}
