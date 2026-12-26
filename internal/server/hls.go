package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/victor141516/Plarr/internal/config"
	"github.com/victor141516/Plarr/internal/transcode"
)

const playlistType = "application/vnd.apple.mpegurl"

var (
	audioFailure    = failure{http.StatusUnprocessableEntity, "audio_failed", "The audio track could not be prepared."}
	videoFailure    = failure{http.StatusInternalServerError, "transcode_failed", "This rendition could not be generated."}
	originalFailure = failure{http.StatusInternalServerError, "original_hls_failed", "The original stream could not be packaged for buffered playback."}
	staleGeneration = failure{http.StatusConflict, "stale_playback_generation", "This playback generation has been replaced."}
	interrupted     = failure{http.StatusServiceUnavailable, "generation_interrupted", "This stream was replaced while it was starting."}
	expiredWindow   = failure{http.StatusConflict, "hls_window_expired", "Playback must resume in a new generation window."}
)

// openPlayback reads the client's choices for an HLS request and rejects those
// of sources it has already left. Masters open a source; everything else
// belongs to one that is open.
func (s *Server) openPlayback(w http.ResponseWriter, r *http.Request, master bool) (playback, bool) {
	query := r.URL.Query()
	generation, valid := parseGeneration(query.Get("generation"))
	if !valid {
		problem(w, http.StatusBadRequest, "invalid_playback_generation", "Invalid playback generation.")
		return playback{}, false
	}
	session := validSession(query.Get("session"))
	if generation > 0 && session == "" {
		problem(w, http.StatusBadRequest, "invalid_playback_session", "A playback generation requires a valid session.")
		return playback{}, false
	}
	accept := s.generations.check
	if master {
		accept = s.generations.open
	}
	if accept(session, generation) != nil {
		staleGeneration.write(w)
		return playback{}, false
	}
	file, source, ok := s.inspect(w, r)
	if !ok {
		return playback{}, false
	}
	p := parsePlayback(query, file, source)
	if master && s.generations.switchSource(session, generation, s.Transcode.CancelSession) != nil {
		staleGeneration.write(w)
		return playback{}, false
	}
	return p, true
}

func (s *Server) adaptiveMaster(w http.ResponseWriter, r *http.Request) {
	if p, ok := s.openPlayback(w, r, true); ok {
		renditions := s.offeredRenditions(p.source, strings.TrimSpace(r.URL.Query().Get("quality")))
		w.Header().Set("Content-Type", playlistType)
		_, _ = w.Write([]byte(adaptiveManifest(p, renditions)))
	}
}

func (s *Server) originalMaster(w http.ResponseWriter, r *http.Request) {
	if p, ok := s.openPlayback(w, r, true); ok {
		w.Header().Set("Content-Type", playlistType)
		_, _ = w.Write([]byte(originalManifest(p)))
	}
}

func (s *Server) videoPlaylist(w http.ResponseWriter, r *http.Request) {
	if p, window, ok := s.videoWindow(w, r); ok {
		s.servePlaylist(w, r, p, window, videoFailure)
	}
}

func (s *Server) videoSegment(w http.ResponseWriter, r *http.Request) {
	if p, window, ok := s.videoWindow(w, r); ok {
		s.serveSegment(w, r, p, window, videoFailure)
	}
}

func (s *Server) audioPlaylist(w http.ResponseWriter, r *http.Request) {
	if p, window, ok := s.audioWindow(w, r); ok {
		s.servePlaylist(w, r, p, window, audioFailure)
	}
}

func (s *Server) audioSegment(w http.ResponseWriter, r *http.Request) {
	if p, window, ok := s.audioWindow(w, r); ok {
		s.serveSegment(w, r, p, window, audioFailure)
	}
}

func (s *Server) originalPlaylist(w http.ResponseWriter, r *http.Request) {
	if p, ok := s.openPlayback(w, r, false); ok {
		s.servePlaylist(w, r, p, p.original(), originalFailure)
	}
}

func (s *Server) originalSegment(w http.ResponseWriter, r *http.Request) {
	if p, ok := s.openPlayback(w, r, false); ok {
		s.serveSegment(w, r, p, p.original(), originalFailure)
	}
}

func (s *Server) videoWindow(w http.ResponseWriter, r *http.Request) (playback, transcode.Window, bool) {
	rendition, ok := s.requestedRendition(w, r)
	if !ok {
		return playback{}, nil, false
	}
	p, ok := s.openPlayback(w, r, false)
	return p, transcode.AdaptiveVideo{
		Position:  p.position(),
		Rendition: rendition,
		Color:     p.color,
		Source:    transcode.DescribeVideo(p.source.Video),
	}, ok
}

func (s *Server) audioWindow(w http.ResponseWriter, r *http.Request) (playback, transcode.Window, bool) {
	p, ok := s.openPlayback(w, r, false)
	if !ok {
		return p, nil, false
	}
	index, err := strconv.Atoi(chi.URLParam(r, "stream"))
	plan, exists := transcode.PlanAudioStream(p.source, index, p.copyMP3)
	if err != nil || !exists {
		problem(w, http.StatusBadRequest, "invalid_stream", "Invalid audio stream.")
		return p, nil, false
	}
	return p, transcode.AdaptiveAudio{Position: p.position(), Audio: plan}, true
}

func (s *Server) requestedRendition(w http.ResponseWriter, r *http.Request) (config.Rendition, bool) {
	label := chi.URLParam(r, "quality")
	for _, rendition := range s.Config.Renditions {
		if rendition.Label == label {
			return rendition, true
		}
	}
	problem(w, http.StatusNotFound, "rendition_not_found", "Unknown rendition.")
	return config.Rendition{}, false
}

func (s *Server) servePlaylist(w http.ResponseWriter, r *http.Request, p playback, window transcode.Window, otherwise failure) {
	target, err := s.Transcode.Playlist(r.Context(), p.session, window)
	if err != nil {
		s.windowProblem(w, r, p, err, otherwise)
		return
	}
	contents, err := os.ReadFile(target)
	if err != nil {
		problem(w, http.StatusNotFound, "playlist_not_ready", "The playlist is not ready yet.")
		return
	}
	w.Header().Set("Content-Type", playlistType)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(withQuery(string(contents), p.query())))
}

var segmentName = regexp.MustCompile(`^(?:segment-\d{5}\.(?:ts|m4s|aac)|init\.mp4)$`)

var segmentTypes = map[string]string{
	".ts":  "video/mp2t",
	".m4s": "video/iso.segment",
	".mp4": "video/mp4",
	".aac": "audio/aac",
}

func (s *Server) serveSegment(w http.ResponseWriter, r *http.Request, p playback, window transcode.Window, otherwise failure) {
	name := chi.URLParam(r, "segment")
	if !segmentName.MatchString(name) {
		problem(w, http.StatusBadRequest, "invalid_segment", "Invalid segment name.")
		return
	}
	target, release, err := s.Transcode.Segment(r.Context(), p.session, window, name)
	if err != nil {
		s.windowProblem(w, r, p, err, otherwise)
		return
	}
	defer release()
	w.Header().Set("Content-Type", segmentTypes[path.Ext(name)])
	http.ServeFile(w, r, target)
}

func (s *Server) windowProblem(w http.ResponseWriter, r *http.Request, p playback, err error, otherwise failure) {
	switch {
	case r.Context().Err() != nil:
		return // nobody is waiting for the answer
	case errors.Is(err, context.Canceled):
		interrupted.write(w)
	case errors.Is(err, transcode.ErrWindowExpired):
		expiredWindow.write(w)
	case errors.Is(err, transcode.ErrNoSuchSegment):
		problem(w, http.StatusNotFound, "segment_not_found", "The segment does not exist.")
	default:
		s.Log.Error("HLS generation failed", "operation", "hls.generate", "code", otherwise.code, "mediaPath", p.file.rel, "error", err)
		otherwise.write(w)
	}
}
