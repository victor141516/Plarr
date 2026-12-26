package server

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
)

// maxMediaSeconds bounds times sent by clients.
const maxMediaSeconds = 7 * 24 * 60 * 60

func previewBucket(raw string) (float64, error) {
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(seconds) || seconds < 0 || seconds > maxMediaSeconds {
		return 0, errors.New("invalid preview time")
	}
	return float64(int64(seconds*1000+0.5)) / 1000, nil
}

func (s *Server) preview(w http.ResponseWriter, r *http.Request) {
	file, ok := s.resolve(w, r)
	if !ok {
		return
	}
	second, err := previewBucket(r.URL.Query().Get("time"))
	if err != nil {
		problem(w, 400, "invalid_preview_time", "Invalid preview time.")
		return
	}
	target, err := s.Transcode.PreviewFrame(r.Context(), file.path, second)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		s.Log.Warn("timeline preview failed", "operation", "preview.frame", "mediaPath", file.rel, "second", second, "error", err)
		problem(w, 422, "preview_failed", "The preview could not be generated.")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	if s.Config.APIKey != "" {
		w.Header().Set("Cache-Control", "private, no-store")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	http.ServeFile(w, r, target)
}

type previewBatchRequest struct {
	DurationSeconds float64 `json:"durationSeconds"`
	RefinementDepth int     `json:"refinementDepth"`
	Session         string  `json:"session"`
}

func (s *Server) startPreviews(w http.ResponseWriter, r *http.Request) {
	file, ok := s.resolve(w, r)
	if !ok {
		return
	}
	var request previewBatchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&request); err != nil {
		problem(w, 400, "invalid_preview_batch", "Invalid preview request.")
		return
	}
	request.Session = validSession(request.Session)
	if request.Session == "" || request.DurationSeconds <= 0 || request.DurationSeconds > maxMediaSeconds || request.RefinementDepth < 0 || request.RefinementDepth > 6 {
		problem(w, 400, "invalid_preview_batch", "Invalid preview request.")
		return
	}
	s.Transcode.StartTimelinePreviewBatch(file.path, request.DurationSeconds, request.RefinementDepth, request.Session)
	s.Log.Info("timeline preview batch requested", "operation", "preview.batch", "mediaPath", file.rel, "durationSeconds", request.DurationSeconds, "depth", request.RefinementDepth, "session", request.Session)
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) stopPreviews(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Session string `json:"session"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&request); err != nil {
		problem(w, 400, "invalid_session", "The playback session is invalid.")
		return
	}
	request.Session = validSession(request.Session)
	if request.Session == "" {
		problem(w, 400, "invalid_session", "The playback session is invalid.")
		return
	}
	s.Transcode.CancelTimelinePreviewBatch(request.Session)
	w.WriteHeader(http.StatusNoContent)
}
