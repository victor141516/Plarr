// Package server exposes Plarr's HTTP API and its web player.
package server

import (
	"log/slog"
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/victor141516/Plarr/internal/config"
	"github.com/victor141516/Plarr/internal/media"
	"github.com/victor141516/Plarr/internal/playbackgrant"
	"github.com/victor141516/Plarr/internal/probe"
	"github.com/victor141516/Plarr/internal/transcode"
	"github.com/victor141516/Plarr/internal/watchparty"
)

type Server struct {
	Config    config.Config
	Media     media.Resolver
	Probe     *probe.Client
	Transcode *transcode.Manager
	Log       *slog.Logger
	Grants    *playbackgrant.Manager
	Parties   *watchparty.Manager

	generations generations
}

func (s *Server) Handler() http.Handler {
	if s.Parties == nil {
		s.Parties = watchparty.New()
	}
	if s.Config.APIKey != "" && s.Grants == nil {
		s.Grants = playbackgrant.New(playbackgrant.Options{})
	}
	r := chi.NewRouter()
	r.Use(middleware.RequestID, middleware.Recoverer, s.log, s.headers)
	r.Get("/healthz", s.health)
	r.Get("/api/v1/config", s.clientConfig)
	r.Get("/api/v1/capabilities", s.capabilities)
	r.Post("/api/v1/auth/playback-grants", s.createPlaybackGrant)
	r.Post("/api/v1/watch-parties", s.createWatchParty)
	r.Get("/api/v1/watch-parties/{room}/connect", s.connectWatchParty)
	r.Group(func(r chi.Router) {
		r.Use(s.requirePlaybackGrantForSession)
		r.Post("/api/v1/playback/sessions/{session}/heartbeat", s.playbackHeartbeat)
		r.Post("/api/v1/playback/sessions/{session}/close", s.playbackClose)
		r.Get("/api/v1/playback/sessions/{session}/diagnostics", s.playbackDiagnostics)
	})
	r.Route("/api/v1/media/{id}", func(r chi.Router) {
		r.Use(s.requirePlaybackGrantForMedia)
		r.Get("/bandwidth-probe", s.bandwidthProbe)
		r.Get("/probe", s.probe)
		r.Get("/preview.jpg", s.preview)
		r.Post("/previews/start", s.startPreviews)
		r.Post("/previews/stop", s.stopPreviews)
		r.Get("/original", s.original)
		r.Get("/remux.mp4", s.remux)
		r.Get("/download/original", s.originalDownload)
		r.Get("/download/{quality}", s.transcodedDownload)
		r.Get("/hls/master.m3u8", s.adaptiveMaster)
		r.Get("/hls/original/master.m3u8", s.originalMaster)
		r.Get("/hls/original/video/index.m3u8", s.originalPlaylist)
		r.Get("/hls/original/video/{segment}", s.originalSegment)
		r.Get("/hls/audio/{stream}/index.m3u8", s.audioPlaylist)
		r.Get("/hls/audio/{stream}/{segment}", s.audioSegment)
		r.Get("/hls/{quality}/index.m3u8", s.videoPlaylist)
		r.Get("/hls/{quality}/{segment}", s.videoSegment)
		r.Get("/subtitles/{stream}.vtt", s.subtitle)
	})
	r.Handle("/*", s.frontend())
	return r
}

func (s *Server) log(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		s.Log.Info("http request", "method", r.Method, "path", r.URL.Path, "status", ww.Status(), "durationMs", time.Since(start).Milliseconds(), "requestId", middleware.GetReqID(r.Context()))
	})
}
func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Range, Accept-Encoding")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Length, Content-Range, Accept-Ranges")
		w.Header().Set("Timing-Allow-Origin", "*")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; media-src 'self' blob:; connect-src 'self' blob:; style-src 'self' 'unsafe-inline'; script-src 'self' https://www.gstatic.com; img-src 'self' data: blob:; frame-ancestors *")
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	jsonResponse(w, 200, map[string]any{"status": "ok", "service": "plarr"})
}
func (s *Server) clientConfig(w http.ResponseWriter, r *http.Request) {
	origins := make([]string, 0, len(s.Config.AllowedParentOrigins))
	for o := range s.Config.AllowedParentOrigins {
		origins = append(origins, o)
	}
	sort.Strings(origins)
	jsonResponse(w, 200, map[string]any{"version": 1, "publicOrigin": s.Config.PublicOrigin, "allowedParentOrigins": origins, "renditions": s.Config.Renditions})
}
func (s *Server) capabilities(w http.ResponseWriter, r *http.Request) {
	jsonResponse(w, 200, s.Transcode.Capabilities())
}
