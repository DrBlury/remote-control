package telemetry

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type ctxKey string

const correlationCtxKey ctxKey = "correlation_id"

const correlationHeader = "x-correlation-id"

type Recorder struct {
	RequestTotal    *prometheus.CounterVec
	RequestDuration *prometheus.HistogramVec
}

func NewRecorder(registry *prometheus.Registry) *Recorder {
	r := &Recorder{
		RequestTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "remote_controller_grpc_requests_total",
			Help: "Total gRPC requests by method and status",
		}, []string{"method", "code"}),
		RequestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "remote_controller_grpc_request_duration_seconds",
			Help:    "Duration of gRPC requests in seconds",
			Buckets: prometheus.DefBuckets,
		}, []string{"method"}),
	}

	if registry != nil {
		registry.MustRegister(r.RequestTotal, r.RequestDuration)
	}
	return r
}

func (r *Recorder) UnaryServerInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		correlationID := correlationIDFromContext(ctx)
		ctx = context.WithValue(ctx, correlationCtxKey, correlationID)

		start := time.Now()
		resp, err := handler(ctx, req)
		code := status.Code(err)
		duration := time.Since(start)

		r.RequestTotal.WithLabelValues(info.FullMethod, code.String()).Inc()
		r.RequestDuration.WithLabelValues(info.FullMethod).Observe(duration.Seconds())

		logger.Info("grpc unary handled",
			"method", info.FullMethod,
			"code", code.String(),
			"duration_ms", duration.Milliseconds(),
			"correlation_id", correlationID,
		)
		return resp, err
	}
}

func (r *Recorder) StreamServerInterceptor(logger *slog.Logger) grpc.StreamServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx := stream.Context()
		correlationID := correlationIDFromContext(ctx)
		wrappedCtx := context.WithValue(ctx, correlationCtxKey, correlationID)
		wrapped := &wrappedServerStream{ServerStream: stream, ctx: wrappedCtx}

		start := time.Now()
		err := handler(srv, wrapped)
		code := status.Code(err)
		duration := time.Since(start)

		r.RequestTotal.WithLabelValues(info.FullMethod, code.String()).Inc()
		r.RequestDuration.WithLabelValues(info.FullMethod).Observe(duration.Seconds())

		logger.Info("grpc stream handled",
			"method", info.FullMethod,
			"code", code.String(),
			"duration_ms", duration.Milliseconds(),
			"correlation_id", correlationID,
		)
		return err
	}
}

func CorrelationID(ctx context.Context) string {
	value, _ := ctx.Value(correlationCtxKey).(string)
	return value
}

func correlationIDFromContext(ctx context.Context) string {
	md, ok := metadata.FromIncomingContext(ctx)
	if ok {
		if values := md.Get(correlationHeader); len(values) > 0 && values[0] != "" {
			return values[0]
		}
	}
	return uuid.NewString()
}

type wrappedServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (w *wrappedServerStream) Context() context.Context {
	return w.ctx
}

func TerminalCode(err error) codes.Code {
	if err == nil {
		return codes.OK
	}
	return status.Code(err)
}
