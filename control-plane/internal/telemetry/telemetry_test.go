package telemetry

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestSetOperationalMetrics(t *testing.T) {
	registry := prometheus.NewRegistry()
	recorder := NewRecorder(registry)

	recorder.SetOperationalMetrics(4, 9, map[string]int64{
		"succeeded": 11,
		"failed":    2,
		"timed_out": 1,
		"cancelled": 5,
	})

	if got := testutil.ToFloat64(recorder.ConnectedAgents); got != 4 {
		t.Fatalf("expected connected agents gauge 4, got %v", got)
	}
	if got := testutil.ToFloat64(recorder.DispatchQueueDepth); got != 9 {
		t.Fatalf("expected queue depth gauge 9, got %v", got)
	}
	if got := testutil.ToFloat64(recorder.CommandTerminalOutcomes.WithLabelValues("succeeded")); got != 11 {
		t.Fatalf("expected succeeded outcomes 11, got %v", got)
	}
	if got := testutil.ToFloat64(recorder.CommandTerminalOutcomes.WithLabelValues("cancelled")); got != 5 {
		t.Fatalf("expected cancelled outcomes 5, got %v", got)
	}
}
