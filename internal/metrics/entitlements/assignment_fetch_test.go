package entitlements

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"
)

func TestAssignmentFetchCoalesced_Endpoint(t *testing.T) {
	const name = "provider_btp_entitlement_assignment_fetch_coalesced_total"
	const normalSample = name + `{mode="normal"}`
	const freshSample = name + `{mode="fresh"}`

	reg := prometheus.NewRegistry()
	require.NoError(t, RegisterFetchCoalesced(reg))
	var duplicate prometheus.AlreadyRegisteredError
	require.ErrorAs(t, RegisterFetchCoalesced(reg), &duplicate)
	sentinel := prometheus.NewGauge(prometheus.GaugeOpts{Name: "unrelated_metric", Help: "Sentinel for registry coexistence."})
	require.NoError(t, reg.Register(sentinel))
	sentinel.Set(7)

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	readSamples := func(body string) map[string]float64 {
		t.Helper()
		samples := make(map[string]float64)
		for line := range strings.SplitSeq(body, "\n") {
			if line == "" || strings.HasPrefix(line, "#") || line == "unrelated_metric 7" {
				continue
			}
			sample, value, found := strings.Cut(line, " ")
			require.True(t, found, "missing sample value in %q", line)
			require.Contains(t, []string{normalSample, freshSample}, sample)
			require.NotContains(t, samples, sample)
			count, err := strconv.ParseFloat(value, 64)
			require.NoError(t, err)
			samples[sample] = count
		}
		return samples
	}
	before := readSamples(scrapeMetrics(t, mux))

	RecordFetchCoalesced(false)
	RecordFetchCoalesced(true)
	RecordFetchCoalesced(true)

	after := scrapeMetrics(t, mux)
	require.Contains(t, after, "# TYPE "+name+" counter\n")
	require.Contains(t, after, "\nunrelated_metric 7\n")
	require.Equal(t, map[string]float64{
		normalSample: before[normalSample] + 1,
		freshSample:  before[freshSample] + 2,
	}, readSamples(after))
}
