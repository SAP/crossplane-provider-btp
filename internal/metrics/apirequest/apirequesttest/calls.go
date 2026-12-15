// Package apirequesttest contains assertions for HTTP metrics integration tests.
package apirequesttest

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
)

// InstallCalls replaces the process recorder for the lifetime of a non-parallel test.
func InstallCalls(t *testing.T) *prometheus.Registry {
	t.Helper()
	reg := prometheus.NewRegistry()
	recorder, err := apirequest.NewCallsRecorder(reg)
	require.NoError(t, err)
	previous := apirequest.SwapCallsRecorder(recorder)
	t.Cleanup(func() { apirequest.SwapCallsRecorder(previous) })
	return reg
}

// Call identifies a series independently of how the client classifies an exchange.
type Call struct {
	API, Type, Status string
}

// AssertCalls compares all observed series, rejecting extra labels or counters.
func AssertCalls(t *testing.T, reg *prometheus.Registry, want map[Call]int64) {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	got := make(map[Call]float64)
	for _, f := range families {
		require.Equal(t, "btp_api_calls_total", f.GetName())
		require.Equal(t, "COUNTER", f.GetType().String())
		for _, m := range f.Metric {
			labels := make(map[string]string)
			for _, label := range m.Label {
				labels[label.GetName()] = label.GetValue()
			}
			require.Len(t, labels, 3)
			key := Call{labels["api"], labels["type"], labels["status"]}
			require.NotContains(t, got, key)
			got[key] = m.GetCounter().GetValue()
		}
	}
	expected := make(map[Call]float64, len(want))
	for key, count := range want {
		expected[key] = float64(count)
	}
	require.Equal(t, expected, got)
}

// InstallCLIResponseDuration replaces the process CLI latency recorder for the
// lifetime of a non-parallel test.
func InstallCLIResponseDuration(t *testing.T) *prometheus.Registry {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	recorder, err := apirequest.NewCLIResponseDurationRecorder(reg)
	require.NoError(t, err)
	previous := apirequest.SwapCLIResponseDurationRecorder(recorder)
	t.Cleanup(func() { apirequest.SwapCLIResponseDurationRecorder(previous) })
	return reg
}

// CLIResponse identifies a BTP CLI latency series.
type CLIResponse struct {
	Type, StatusClass string
}

// GatherCLIResponseDurations returns every CLI latency series in reg, rejecting
// other families and labels beyond type and status_class.
func GatherCLIResponseDurations(t *testing.T, reg *prometheus.Registry) map[CLIResponse]*dto.Histogram {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	got := make(map[CLIResponse]*dto.Histogram)
	for _, f := range families {
		require.Equal(t, "provider_btp_cli_response_duration_seconds", f.GetName())
		require.Equal(t, dto.MetricType_HISTOGRAM, f.GetType())
		for _, m := range f.Metric {
			labels := make(map[string]string)
			for _, label := range m.Label {
				labels[label.GetName()] = label.GetValue()
			}
			require.Len(t, labels, 2)
			key := CLIResponse{labels["type"], labels["status_class"]}
			require.NotContains(t, got, key)
			got[key] = m.GetHistogram()
		}
	}
	return got
}

// AssertCLIResponseCounts compares the observation count of every CLI latency series.
func AssertCLIResponseCounts(t *testing.T, reg *prometheus.Registry, want map[CLIResponse]uint64) {
	t.Helper()
	got := make(map[CLIResponse]uint64)
	for key, h := range GatherCLIResponseDurations(t, reg) {
		got[key] = h.GetSampleCount()
	}
	if want == nil {
		want = map[CLIResponse]uint64{}
	}
	require.Equal(t, want, got)
}
