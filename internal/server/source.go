package server

import (
	"errors"
	"net/http"
	"os"

	"github.com/go-chi/chi/v5"
	"github.com/victor141516/Plarr/internal/probe"
)

// mediaFile is a file of the library that the request may access.
type mediaFile struct {
	path string // on disk
	rel  string // below the media root, for logs and grants
}

type resolvedFileKey struct{}

// resolve finds the requested file. Middleware that already did leaves it in
// the request context.
func (s *Server) resolve(w http.ResponseWriter, r *http.Request) (mediaFile, bool) {
	if file, ok := r.Context().Value(resolvedFileKey{}).(mediaFile); ok {
		return file, true
	}
	path, rel, err := s.Media.ResolveID(chi.URLParam(r, "id"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		problem(w, http.StatusNotFound, "media_not_found", "The requested media does not exist.")
	case err != nil:
		problem(w, http.StatusBadRequest, "invalid_media", "The requested media path is invalid or unsupported.")
	}
	return mediaFile{path: path, rel: rel}, err == nil
}

// inspect resolves the requested file and describes its streams.
func (s *Server) inspect(w http.ResponseWriter, r *http.Request) (mediaFile, probe.Result, bool) {
	file, ok := s.resolve(w, r)
	if !ok {
		return file, probe.Result{}, false
	}
	result, err := s.Probe.Probe(r.Context(), file.path)
	if err != nil {
		if r.Context().Err() == nil {
			s.Log.Error("media probe failed", "operation", "probe", "mediaPath", file.rel, "error", err)
			problem(w, http.StatusUnprocessableEntity, "probe_failed", "The media file could not be inspected.")
		}
		return file, probe.Result{}, false
	}
	return file, result, true
}

func (s *Server) probe(w http.ResponseWriter, r *http.Request) {
	if _, result, ok := s.inspect(w, r); ok {
		jsonResponse(w, http.StatusOK, result)
	}
}
