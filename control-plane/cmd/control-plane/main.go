package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/drblury/remote-controller/control-plane/internal/auth"
	"github.com/drblury/remote-controller/control-plane/internal/grpcserver"
	"github.com/drblury/remote-controller/control-plane/internal/httpapi"
	"github.com/drblury/remote-controller/control-plane/internal/store"
	"github.com/drblury/remote-controller/control-plane/internal/telemetry"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// Build-time defaults (overridable with: go build -ldflags "-X <var>=<value>").
var (
	defaultListenAddr      = ":8443"
	defaultHTTPListenAddr  = ":8080"
	defaultDatabaseURL     = "postgres://postgres:postgres@localhost:5432/remote_controller?sslmode=disable"
	defaultDevToken        = "dev-token"
	defaultMigrationsDir   = "migrations"
	defaultOutputRetention = "168h"
	defaultStaleAfter      = "30s"
	defaultOfflineAfter    = "2m"
)

func main() {
	var (
		listenAddr      = flag.String("listen", envOrDefault("CONTROL_PLANE_LISTEN", defaultListenAddr), "gRPC listen address")
		databaseURL     = flag.String("database-url", envOrDefault("DATABASE_URL", defaultDatabaseURL), "PostgreSQL DSN")
		devToken        = flag.String("dev-token", envOrDefault("DEV_OPERATOR_TOKEN", defaultDevToken), "development operator bearer token")
		oidcIssuer      = flag.String("oidc-issuer-url", envOrDefault("OIDC_ISSUER_URL", ""), "OIDC issuer URL")
		oidcAudience    = flag.String("oidc-audience", envOrDefault("OIDC_AUDIENCE", ""), "OIDC audience/client id")
		caCertFile      = flag.String("ca-cert", envOrDefault("CA_CERT_FILE", ""), "CA certificate for mTLS")
		serverCert      = flag.String("SERVER_CERT_FILE", envOrDefault("SERVER_CERT_FILE", ""), "server TLS certificate file")
		serverKey       = flag.String("SERVER_KEY_FILE", envOrDefault("SERVER_KEY_FILE", ""), "server TLS key file")
		httpListen      = flag.String("http-listen", envOrDefault("CONTROL_PLANE_HTTP_LISTEN", defaultHTTPListenAddr), "HTTP listen address for health/readiness/metrics")
		outputRetention = flag.Duration("output-retention", durationOrDefault("OUTPUT_RETENTION", parseDurationOr(defaultOutputRetention, 7*24*time.Hour)), "retention window for command output chunks")
		staleAfter      = flag.Duration("presence-stale-after", durationOrDefault("AGENT_STALE_AFTER", parseDurationOr(defaultStaleAfter, 30*time.Second)), "duration after last heartbeat before an online agent is marked stale")
		offlineAfter    = flag.Duration("presence-offline-after", durationOrDefault("AGENT_OFFLINE_AFTER", parseDurationOr(defaultOfflineAfter, 2*time.Minute)), "duration after last heartbeat before a stale/online agent is marked offline")
		migrationsDir   = flag.String("migrations-dir", envOrDefault("MIGRATIONS_DIR", defaultMigrationsDir), "directory containing SQL migrations")
		allowInsecure   = flag.Bool("allow-insecure-dev", boolOrDefault("CONTROL_PLANE_ALLOW_INSECURE_DEV", false), "allow development mode without TLS/mTLS (unsafe)")
	)
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := validatePresenceThresholds(*staleAfter, *offlineAfter); err != nil {
		logger.Error("invalid presence thresholds", "error", err)
		os.Exit(1)
	}

	st, err := store.New(*databaseURL)
	if err != nil {
		logger.Error("failed to initialize store", "error", err)
		os.Exit(1)
	}
	defer st.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := store.ApplyMigrationsFromDir(ctx, st.DB(), resolvePath(*migrationsDir)); err != nil {
		cancel()
		logger.Error("failed to apply migrations", "error", err)
		os.Exit(1)
	}
	for _, role := range []string{"viewer", "operator", "admin"} {
		if err := st.EnsureRole(ctx, role); err != nil {
			cancel()
			logger.Error("failed to ensure role", "role", role, "error", err)
			os.Exit(1)
		}
	}
	if err := st.EnsureOperator(ctx, "dev-admin", "Development Admin"); err != nil {
		cancel()
		logger.Error("failed to ensure dev operator", "error", err)
		os.Exit(1)
	}
	if err := st.EnsureRoleBinding(ctx, "dev-admin", "admin"); err != nil {
		cancel()
		logger.Error("failed to ensure dev operator role binding", "error", err)
		os.Exit(1)
	}
	cancel()

	authenticator, err := auth.NewWithConfig(context.Background(), auth.Config{
		DevToken:     *devToken,
		OIDCIssuer:   *oidcIssuer,
		OIDCAudience: *oidcAudience,
	}, st)
	if err != nil {
		logger.Error("failed to initialize authenticator", "error", err)
		os.Exit(1)
	}

	tlsConfig, err := loadTLSConfig(*caCertFile, *serverCert, *serverKey, *allowInsecure)
	if err != nil {
		logger.Error("failed to load TLS configuration", "error", err)
		os.Exit(1)
	}

	metricsRegistry := prometheus.NewRegistry()
	telemetryRecorder := telemetry.NewRecorder(metricsRegistry)

	grpcOptions := []grpc.ServerOption{
		grpc.UnaryInterceptor(telemetryRecorder.UnaryServerInterceptor(logger)),
		grpc.StreamInterceptor(telemetryRecorder.StreamServerInterceptor(logger)),
	}
	if tlsConfig != nil {
		grpcOptions = append(grpcOptions, grpc.Creds(credentials.NewTLS(tlsConfig)))
	} else {
		logger.Warn("INSECURE DEVELOPMENT MODE ENABLED: control plane is running without TLS/mTLS", "allow_insecure_dev", *allowInsecure)
	}

	grpcSrv := grpc.NewServer(grpcOptions...)
	server := grpcserver.NewWithAuthenticator(st, authenticator, logger)
	pb.RegisterAgentChannelServer(grpcSrv, server)
	pb.RegisterControlAPIServer(grpcSrv, server)

	listener, err := net.Listen("tcp", *listenAddr)
	if err != nil {
		logger.Error("failed to listen", "address", *listenAddr, "error", err)
		os.Exit(1)
	}

	httpSrv := httpapi.New(*httpListen, st.DB(), metricsRegistry, logger)
	httpSrv.Start()
	stopMaintenance := make(chan struct{})
	go runOutputRetentionLoop(st, *outputRetention, logger, stopMaintenance)
	go runPresenceReconcilerLoop(st, *staleAfter, *offlineAfter, logger, stopMaintenance)
	go runOperationalMetricsLoop(st, telemetryRecorder, logger, stopMaintenance)

	go func() {
		logger.Info("control-plane listening", "address", *listenAddr)
		if err := grpcSrv.Serve(listener); err != nil {
			logger.Error("grpc server stopped", "error", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	logger.Info("shutdown signal received")
	stopping := make(chan struct{})
	go func() {
		grpcSrv.GracefulStop()
		close(stopping)
	}()

	select {
	case <-stopping:
		logger.Info("grpc server stopped")
	case <-time.After(10 * time.Second):
		logger.Warn("graceful stop timed out; forcing stop")
		grpcSrv.Stop()
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	close(stopMaintenance)
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		logger.Error("http server shutdown failed", "error", err)
	}
}

func loadTLSConfig(caCertFile, serverCertFile, serverKeyFile string, allowInsecure bool) (*tls.Config, error) {
	caCertFile = strings.TrimSpace(caCertFile)
	serverCertFile = strings.TrimSpace(serverCertFile)
	serverKeyFile = strings.TrimSpace(serverKeyFile)

	missing := make([]string, 0, 3)
	if caCertFile == "" {
		missing = append(missing, "CA_CERT_FILE")
	}
	if serverCertFile == "" {
		missing = append(missing, "SERVER_CERT_FILE")
	}
	if serverKeyFile == "" {
		missing = append(missing, "SERVER_KEY_FILE")
	}
	if len(missing) > 0 {
		if allowInsecure {
			return nil, nil
		}
		return nil, fmt.Errorf("TLS is required by default; provide %s or set --allow-insecure-dev for local development only", strings.Join(missing, ", "))
	}

	cert, err := tls.LoadX509KeyPair(serverCertFile, serverKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load server certificate: %w", err)
	}

	caPEM, err := os.ReadFile(caCertFile)
	if err != nil {
		return nil, fmt.Errorf("read CA certificate: %w", err)
	}

	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("append CA certificate")
	}

	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		ClientCAs:    caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}, nil
}

func resolvePath(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	cwd, err := os.Getwd()
	if err != nil {
		return path
	}
	return filepath.Join(cwd, path)
}

func envOrDefault(name, fallback string) string {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	return value
}

func durationOrDefault(name string, fallback time.Duration) time.Duration {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func boolOrDefault(name string, fallback bool) bool {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func parseDurationOr(value string, fallback time.Duration) time.Duration {
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func runOutputRetentionLoop(st *store.Store, retention time.Duration, logger *slog.Logger, stop <-chan struct{}) {
	if retention <= 0 {
		return
	}
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			pruned, err := st.PruneOutputChunksOlderThan(ctx, time.Now().Add(-retention))
			cancel()
			if err != nil {
				logger.Warn("output retention prune failed", "error", err)
				continue
			}
			if pruned > 0 {
				logger.Info("output retention prune complete", "deleted_chunks", pruned, "retention", retention.String())
			}
		}
	}
}

func runPresenceReconcilerLoop(st *store.Store, staleAfter, offlineAfter time.Duration, logger *slog.Logger, stop <-chan struct{}) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	reconcile := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		markedStale, markedOffline, err := st.UpdateAgentLiveness(ctx, staleAfter, offlineAfter)
		if err != nil {
			logger.Warn("presence liveness reconciliation failed", "error", err)
			return
		}
		if markedStale > 0 || markedOffline > 0 {
			logger.Info("presence liveness reconciliation complete", "marked_stale", markedStale, "marked_offline", markedOffline, "stale_after", staleAfter.String(), "offline_after", offlineAfter.String())
		}
	}

	reconcile()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			reconcile()
		}
	}
}

func runOperationalMetricsLoop(st *store.Store, recorder *telemetry.Recorder, logger *slog.Logger, stop <-chan struct{}) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	update := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		agentCounts, err := st.CountAgentsByStatus(ctx)
		if err != nil {
			logger.Warn("metrics agent count query failed", "error", err)
			return
		}
		queueDepth, err := st.CountDispatchQueueDepth(ctx)
		if err != nil {
			logger.Warn("metrics queue depth query failed", "error", err)
			return
		}
		terminalCounts, err := st.CountTerminalCommandTargets(ctx)
		if err != nil {
			logger.Warn("metrics terminal outcome query failed", "error", err)
			return
		}

		recorder.SetOperationalMetrics(agentCounts[store.AgentStatusOnline], queueDepth, terminalCounts)
	}

	update()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			update()
		}
	}
}

func validatePresenceThresholds(staleAfter, offlineAfter time.Duration) error {
	if staleAfter <= 0 {
		return fmt.Errorf("presence stale threshold must be > 0")
	}
	if offlineAfter <= 0 {
		return fmt.Errorf("presence offline threshold must be > 0")
	}
	if offlineAfter <= staleAfter {
		return fmt.Errorf("presence offline threshold must be greater than stale threshold")
	}
	return nil
}
