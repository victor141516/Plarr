package server

import (
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/victor141516/Plarr/internal/transcode"
)

// original serves the untouched file. Playing it needs no encoder, so any that
// the session was using stops.
func (s *Server) original(w http.ResponseWriter, r *http.Request) {
	s.Transcode.CancelSession(validSession(r.URL.Query().Get("session")))
	if file, ok := s.resolve(w, r); ok {
		serveMedia(w, r, file.path)
	}
}

func (s *Server) originalDownload(w http.ResponseWriter, r *http.Request) {
	file, ok := s.resolve(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Disposition", attachment(filepath.Base(file.path)))
	if s.Config.APIKey != "" {
		w.Header().Set("Cache-Control", "private, no-store, no-transform")
	} else {
		w.Header().Set("Cache-Control", "private, no-transform")
	}
	serveMedia(w, r, file.path)
}

func serveMedia(w http.ResponseWriter, r *http.Request, path string) {
	f, err := os.Open(path)
	if err != nil {
		problem(w, http.StatusNotFound, "media_not_found", "The requested media does not exist.")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		problem(w, http.StatusInternalServerError, "media_stat_failed", "The media file could not be read.")
		return
	}
	if contentType := mime.TypeByExtension(filepath.Ext(path)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("Accept-Ranges", "bytes")
	http.ServeContent(w, r, filepath.Base(path), info.ModTime(), f)
}

func attachment(name string) string { return fmt.Sprintf("attachment; filename=%q", name) }

// remux streams the source video in a container every browser accepts.
func (s *Server) remux(w http.ResponseWriter, r *http.Request) {
	file, source, ok := s.inspect(w, r)
	if !ok {
		return
	}
	p := parsePlayback(r.URL.Query(), file, source)
	s.Transcode.CancelSession(p.session)
	streamHeaders(w)
	committed, err := s.Transcode.StreamRemux(r.Context(), p.original(), w)
	s.streamProblem(w, r, file, "remux.stream", committed, err,
		failure{http.StatusInternalServerError, "remux_failed", "The original video could not be repackaged for this browser."})
}

func (s *Server) transcodedDownload(w http.ResponseWriter, r *http.Request) {
	rendition, ok := s.requestedRendition(w, r)
	if !ok {
		return
	}
	file, source, ok := s.inspect(w, r)
	if !ok {
		return
	}
	name := strings.TrimSuffix(filepath.Base(file.path), filepath.Ext(file.path))
	w.Header().Set("Content-Disposition", attachment(name+"-"+rendition.Label+".mp4"))
	streamHeaders(w)
	committed, err := s.Transcode.StreamDownload(r.Context(), file.path, transcode.DescribeVideo(source.Video), rendition, w)
	s.streamProblem(w, r, file, "download.stream", committed, err,
		failure{http.StatusInternalServerError, "transcode_failed", "The download could not be generated."})
}

func streamHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
}

func (s *Server) streamProblem(w http.ResponseWriter, r *http.Request, file mediaFile, operation string, committed bool, err error, shown failure) {
	if err == nil || r.Context().Err() != nil {
		return
	}
	s.Log.Error("media stream failed", "operation", operation, "mediaPath", file.rel, "committed", committed, "error", err)
	if !committed {
		w.Header().Del("Content-Disposition")
		shown.write(w)
	}
}

func (s *Server) subtitle(w http.ResponseWriter, r *http.Request) {
	file, ok := s.resolve(w, r)
	if !ok {
		return
	}
	index, err := strconv.Atoi(chi.URLParam(r, "stream"))
	if err != nil || index < 0 {
		problem(w, http.StatusBadRequest, "invalid_stream", "Invalid subtitle stream.")
		return
	}
	target, err := s.Transcode.Subtitle(r.Context(), file.path, index)
	if err != nil {
		if r.Context().Err() == nil {
			s.Log.Error("subtitle conversion failed", "operation", "subtitle", "mediaPath", file.rel, "stream", index, "error", err)
			problem(w, http.StatusUnprocessableEntity, "subtitle_failed", "The subtitle track could not be converted.")
		}
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	http.ServeFile(w, r, target)
}

const bandwidthProbeSize = 256 * 1024

var bandwidthProbePayload = func() []byte {
	payload := make([]byte, bandwidthProbeSize)
	var value uint32 = 0x9e3779b9
	for i := range payload {
		value ^= value << 13
		value ^= value >> 17
		value ^= value << 5
		payload[i] = byte(value)
	}
	return payload
}()

func (s *Server) bandwidthProbe(w http.ResponseWriter, _ *http.Request) {
	if s.Config.APIKey != "" {
		w.Header().Set("Cache-Control", "private, no-store")
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(bandwidthProbePayload)))
	_, _ = w.Write(bandwidthProbePayload)
}

func (s *Server) frontend() http.Handler {
	root := os.DirFS(s.Config.FrontendDir)
	files := http.FileServer(http.FS(root))
	index, indexErr := fs.ReadFile(root, "index.html")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(r.URL.Path)), "/")
		if path != "." {
			if f, err := fs.Stat(root, path); err == nil && !f.IsDir() {
				files.ServeHTTP(w, r)
				return
			}
		}
		if indexErr != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(index)
	})
}
