// Package reconciledeferral measures delays requested by the shared reconcile limiter.
package reconciledeferral

import (
	"fmt"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/ratelimiter"
	"github.com/prometheus/client_golang/prometheus"
)

const metricName = "provider_btp_reconcile_rate_limit_deferral_seconds"

// Recorder records requested limiter delays across managed controllers.
type Recorder struct {
	delay *prometheus.HistogramVec
}

// NewRecorder registers the histogram. Share one recorder across controllers.
func NewRecorder(reg prometheus.Registerer) (*Recorder, error) {
	delay := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    metricName,
		Help:    "Requested delay in seconds when the shared reconcile limiter defers a managed reconcile.",
		Buckets: []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300, 600},
	}, []string{"controller"})
	if err := reg.Register(delay); err != nil {
		return nil, fmt.Errorf("register %s: %w", metricName, err)
	}
	return &Recorder{delay: delay}, nil
}

// Wrap observes positive When delays on Crossplane's reconcile limiter path.
// A nil recorder leaves the limiter unchanged.
func (r *Recorder) Wrap(controller string, limiter ratelimiter.RateLimiter) ratelimiter.RateLimiter {
	if r == nil {
		return limiter
	}
	return &recordingLimiter{RateLimiter: limiter, delay: r.delay, controller: controller}
}

type recordingLimiter struct {
	ratelimiter.RateLimiter
	delay      *prometheus.HistogramVec
	controller string
}

func (l *recordingLimiter) When(item string) time.Duration {
	d := l.RateLimiter.When(item)
	if d > 0 {
		l.delay.WithLabelValues(l.controller).Observe(d.Seconds())
	}
	return d
}
