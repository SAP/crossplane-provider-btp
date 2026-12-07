// Package apirequest records HTTP response counts and response-header latency for BTP APIs.
package apirequest

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

var duration = NewDurationRecorder()

// DurationRecorder owns a BTP API response latency histogram.
type DurationRecorder struct {
	histogram *prometheus.HistogramVec
}

// NewDurationRecorder constructs an isolated, unregistered recorder.
func NewDurationRecorder() *DurationRecorder {
	return &DurationRecorder{histogram: prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "provider_btp_api_request_duration_seconds",
		Help:    "BTP API request duration in seconds until the underlying HTTP transport returns response headers.",
		Buckets: prometheus.DefBuckets,
	}, []string{"service", "operation"})}
}

// RegisterDuration registers the process-wide latency histogram on the provider's metrics registry.
func RegisterDuration(reg prometheus.Registerer) error {
	return duration.Register(reg)
}

// Register registers the recorder's histogram with reg.
func (r *DurationRecorder) Register(reg prometheus.Registerer) error {
	return reg.Register(r.histogram)
}

// WrapDuration wraps base using the process-wide recorder.
func WrapDuration(base http.RoundTripper, service string, operation func(*http.Request) string) http.RoundTripper {
	return duration.Wrap(base, service, operation)
}

// Wrap records latency through base for requests with a nonempty operation and a
// response. Use fixed service and operation labels, and place the wrapper below
// OAuth and any middleware that reads response bodies.
func (r *DurationRecorder) Wrap(base http.RoundTripper, service string, operation func(*http.Request) string) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &durationTransport{base: base, histogram: r.histogram, service: service, operation: operation}
}

type durationTransport struct {
	base      http.RoundTripper
	histogram *prometheus.HistogramVec
	service   string
	operation func(*http.Request) string
}

func (t *durationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	operation := t.operation(req)
	if operation == "" {
		return t.base.RoundTrip(req)
	}

	start := time.Now()
	resp, err := t.base.RoundTrip(req)
	elapsed := time.Since(start)
	if resp != nil {
		t.histogram.WithLabelValues(t.service, operation).Observe(elapsed.Seconds())
	}
	return resp, err
}
