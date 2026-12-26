package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/victor141516/Plarr/internal/playbackgrant"
)

type playbackGrantRequest struct {
	APIKey  string `json:"apiKey"`
	MediaID string `json:"mediaId"`
}

func (s *Server) createPlaybackGrant(w http.ResponseWriter, r *http.Request) {
	if s.Config.APIKey == "" || s.Grants == nil {
		problem(w, http.StatusNotFound, "playback_grants_disabled", "Playback grants are not enabled.")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var request playbackGrantRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || request.APIKey == "" || request.MediaID == "" {
		problem(w, http.StatusBadRequest, "invalid_playback_grant_request", "The playback grant request is invalid.")
		return
	}
	if !s.validAPIKey(request.APIKey) {
		problem(w, http.StatusUnauthorized, "invalid_api_key", "The API key is invalid.")
		return
	}
	_, rel, err := s.Media.ResolveID(request.MediaID)
	if err != nil {
		problem(w, http.StatusBadRequest, "invalid_media", "The requested media path is invalid or unsupported.")
		return
	}
	token, err := s.Grants.Issue(rel)
	if err != nil {
		s.Log.Error("playback grant issuance failed", "operation", "playback_grant.issue", "error", err)
		problem(w, http.StatusServiceUnavailable, "playback_grant_unavailable", "A playback grant could not be created.")
		return
	}
	jsonResponse(w, http.StatusCreated, map[string]any{
		"playbackToken":              token,
		"activationExpiresInSeconds": 60,
	})
}

// validAPIKey compares hashes so that the time it takes reveals neither the
// content nor the length of the key.
func (s *Server) validAPIKey(provided string) bool {
	expected, received := sha256.Sum256([]byte(s.Config.APIKey)), sha256.Sum256([]byte(provided))
	return subtle.ConstantTimeCompare(expected[:], received[:]) == 1
}

func (s *Server) requirePlaybackGrantForMedia(next http.Handler) http.Handler {
	if s.Config.APIKey == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, ok := s.resolve(w, r)
		if !ok {
			return
		}
		release, err := s.Grants.Acquire(r.URL.Query().Get("playback_token"), file.rel)
		if err != nil {
			playbackGrantProblem(w, err)
			return
		}
		defer release()
		w.Header().Set("Cache-Control", "private, no-store")
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), resolvedFileKey{}, file)))
	})
}

func (s *Server) requirePlaybackGrantForSession(next http.Handler) http.Handler {
	if s.Config.APIKey == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		release, err := s.Grants.AcquireAny(r.URL.Query().Get("playback_token"))
		if err != nil {
			playbackGrantProblem(w, err)
			return
		}
		defer release()
		w.Header().Set("Cache-Control", "private, no-store")
		next.ServeHTTP(w, r)
	})
}

func playbackGrantProblem(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, playbackgrant.ErrMissing):
		problem(w, http.StatusUnauthorized, "playback_grant_missing", "A playback grant is required.")
	case errors.Is(err, playbackgrant.ErrExpired):
		problem(w, http.StatusUnauthorized, "playback_grant_expired", "The playback grant has expired.")
	case errors.Is(err, playbackgrant.ErrMismatch):
		problem(w, http.StatusForbidden, "playback_grant_wrong_media", "The playback grant belongs to another media file.")
	default:
		problem(w, http.StatusUnauthorized, "playback_grant_invalid", "A valid playback grant is required.")
	}
}
