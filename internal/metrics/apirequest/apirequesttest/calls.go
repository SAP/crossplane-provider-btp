// Package apirequesttest contains assertions for HTTP metrics integration tests.
package apirequesttest

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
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
