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

func TestAssignmentCacheLookups_Endpoint(t *testing.T) {
	const name = "provider_btp_entitlement_assignment_cache_lookups_total"
	const hitSample = name + `{result="hit"}`
	const missSample = name + `{result="miss"}`

	reg := prometheus.NewRegistry()
	require.NoError(t, RegisterCacheLookups(reg))
	var duplicate prometheus.AlreadyRegisteredError
	require.ErrorAs(t, RegisterCacheLookups(reg), &duplicate)
	sentinel := prometheus.NewGauge(prometheus.GaugeOpts{Name: "unrelated_metric", Help: "Sentinel for registry coexistence."})
	require.NoError(t, reg.Register(sentinel))
	sentinel.Set(7)

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	readSamples := func(body string) map[string]float64 {
		t.Helper()
		samples := make(map[string]float64)
		for line := range strings.SplitSeq(body, "\n") {
			if !strings.HasPrefix(line, name) {
				continue
			}
			sample, value, found := strings.Cut(line, " ")
			require.True(t, found, "missing sample value in %q", line)
			require.Contains(t, []string{hitSample, missSample}, sample)
			require.NotContains(t, samples, sample)
			count, err := strconv.ParseFloat(value, 64)
			require.NoError(t, err)
			samples[sample] = count
		}
		return samples
	}
	before := readSamples(scrapeMetrics(t, mux))

	RecordCacheHit()
	RecordCacheMiss()
	RecordCacheMiss()

	after := scrapeMetrics(t, mux)
	require.Contains(t, after, "# TYPE "+name+" counter\n")
	require.Contains(t, after, "\nunrelated_metric 7\n")
	require.Equal(t, map[string]float64{
		hitSample:  before[hitSample] + 1,
		missSample: before[missSample] + 2,
	}, readSamples(after))
}
