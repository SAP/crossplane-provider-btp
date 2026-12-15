package apirequest

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// cliResponseDurationBuckets extends prometheus.DefBuckets past 10s up to the
// default 1m reconcile budget: the CLI client has no response-header timeout,
// so slow responses under load are bounded only by the caller's context.
var cliResponseDurationBuckets = []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60}

var statusClasses = [...]string{"1xx", "2xx", "3xx", "4xx", "5xx"}

// CLIResponseDurationRecorder owns the BTP CLI response latency histogram.
type CLIResponseDurationRecorder struct {
	histogram *prometheus.HistogramVec
}

var defaultCLIResponseDuration atomic.Pointer[CLIResponseDurationRecorder]

// NewCLIResponseDurationRecorder creates and registers an isolated histogram.
func NewCLIResponseDurationRecorder(reg prometheus.Registerer) (*CLIResponseDurationRecorder, error) {
	histogram := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "provider_btp_cli_response_duration_seconds",
		Help:    "BTP CLI response latency in seconds until response headers are available, by call type and effective HTTP status class.",
		Buckets: cliResponseDurationBuckets,
	}, []string{"type", "status_class"})
	if err := reg.Register(histogram); err != nil {
		return nil, fmt.Errorf("register BTP CLI response duration histogram: %w", err)
	}
	return &CLIResponseDurationRecorder{histogram: histogram}, nil
}

// SwapCLIResponseDurationRecorder installs a registered process-wide recorder
// and returns the previous one so tests can restore it. A nil recorder
// disables the histogram.
func SwapCLIResponseDurationRecorder(recorder *CLIResponseDurationRecorder) *CLIResponseDurationRecorder {
	return defaultCLIResponseDuration.Swap(recorder)
}

// WrapCLIResponseDuration instruments base using the process-wide recorder, if
// installed. Install it below middleware that reads or logs response bodies.
func WrapCLIResponseDuration(base http.RoundTripper, isLogin func(*http.Request) bool, effectiveStatus func(*http.Response) int) http.RoundTripper {
	return wrapCLIResponseDuration(base, isLogin, effectiveStatus, defaultCLIResponseDuration.Load)
}

// Wrap instruments base using this recorder, classifying responses like
// [CallsRecorder.Wrap].
func (r *CLIResponseDurationRecorder) Wrap(base http.RoundTripper, isLogin func(*http.Request) bool, effectiveStatus func(*http.Response) int) http.RoundTripper {
	return wrapCLIResponseDuration(base, isLogin, effectiveStatus, func() *CLIResponseDurationRecorder { return r })
}

func wrapCLIResponseDuration(base http.RoundTripper, isLogin func(*http.Request) bool, effectiveStatus func(*http.Response) int, recorder func() *CLIResponseDurationRecorder) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &cliDurationTransport{forwarder: forwarder{base}, classifier: classifier{isLogin: isLogin, effectiveStatus: effectiveStatus}, recorder: recorder}
}

type cliDurationTransport struct {
	forwarder
	classifier
	recorder func() *CLIResponseDurationRecorder
}

func (t *cliDurationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	recorder := t.recorder()
	if recorder == nil {
		return t.base.RoundTrip(req)
	}
	start := time.Now()
	resp, err := t.base.RoundTrip(req)
	elapsed := time.Since(start)
	if resp == nil {
		return resp, err
	}
	if callType, status, ok := t.classify(req, resp); ok {
		recorder.histogram.WithLabelValues(callType, statusClasses[status/100-1]).Observe(elapsed.Seconds())
	}
	return resp, err
}
