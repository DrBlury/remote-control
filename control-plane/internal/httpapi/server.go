package httpapi

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Options configures the HTTP listener that serves operational endpoints, the
// operator web API and the web client.
type Options struct {
	Addr     string
	DB       *sql.DB
	Registry *prometheus.Registry
	Logger   *slog.Logger
	// API serves /api/ (optional).
	API http.Handler
	// UI serves every other path (optional).
	UI http.Handler
	// TLSConfig enables HTTPS when set.
	TLSConfig *tls.Config
}

type Server struct {
	httpServer *http.Server
	logger     *slog.Logger
	listener   net.Listener
}

// New keeps the original constructor for operational endpoints only.
func New(addr string, db *sql.DB, registry *prometheus.Registry, logger *slog.Logger) *Server {
	return NewWithOptions(Options{Addr: addr, DB: db, Registry: registry, Logger: logger})
}

func NewWithOptions(opts Options) *Server {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})

	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := opts.DB.PingContext(ctx); err != nil {
			logger.Warn("readiness check failed", "error", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not_ready"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "ready"})
	})

	if opts.Registry != nil {
		mux.Handle("GET /metrics", promhttp.HandlerFor(opts.Registry, promhttp.HandlerOpts{}))
	} else {
		mux.Handle("GET /metrics", promhttp.Handler())
	}

	if opts.API != nil {
		mux.Handle("/api/", opts.API)
	}
	if opts.UI != nil {
		mux.Handle("/", opts.UI)
	}

	return &Server{
		httpServer: &http.Server{
			Addr:              opts.Addr,
			Handler:           mux,
			TLSConfig:         opts.TLSConfig,
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       30 * time.Second,
			IdleTimeout:       120 * time.Second,
			// No WriteTimeout: Server-Sent Event streams are long-lived.
		},
		logger: logger,
	}
}

// Listen binds the listening socket so startup errors surface immediately.
func (s *Server) Listen() error {
	listener, err := net.Listen("tcp", s.httpServer.Addr)
	if err != nil {
		return fmt.Errorf("listen http: %w", err)
	}
	s.listener = listener
	return nil
}

// Start serves in the background, binding first if Listen was not called.
func (s *Server) Start() {
	go func() {
		if s.listener == nil {
			if err := s.Listen(); err != nil {
				s.logger.Error("http server stopped", "error", err)
				return
			}
		}
		scheme := "http"
		var err error
		if s.httpServer.TLSConfig != nil {
			scheme = "https"
			s.logger.Info("http server listening", "address", s.listener.Addr().String(), "scheme", scheme)
			err = s.httpServer.ServeTLS(s.listener, "", "")
		} else {
			s.logger.Info("http server listening", "address", s.listener.Addr().String(), "scheme", scheme)
			err = s.httpServer.Serve(s.listener)
		}
		if err != nil && err != http.ErrServerClosed {
			s.logger.Error("http server stopped", "error", err)
		}
	}()
}

func (s *Server) Shutdown(ctx context.Context) error {
	if err := s.httpServer.Shutdown(ctx); err != nil {
		return fmt.Errorf("shutdown http server: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, statusCode int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(payload)
}
