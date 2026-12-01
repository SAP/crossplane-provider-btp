// Package pollinterval measures selected managed poll delays.
package pollinterval

import (
	"fmt"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const metricName = "provider_btp_poll_interval_seconds"

// Recorder records selected delays across managed resource kinds.
type Recorder struct {
	delay *prometheus.HistogramVec
}

// NewRecorder registers the histogram. Share one recorder across controllers.
func NewRecorder(reg prometheus.Registerer) (*Recorder, error) {
	delay := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    metricName,
		Help:    "Selected delay returned by the managed poll interval hook in seconds.",
		Buckets: []float64{0.1, 0.5, 1, 2, 5, 10, 15, 20, 30, 45, 54, 60, 66, 75, 90, 120, 180, 300, 480, 600, 900, 1800, 3600},
	}, []string{"kind", "reason"})
	if err := reg.Register(delay); err != nil {
		return nil, fmt.Errorf("register %s: %w", metricName, err)
	}
	return &Recorder{delay: delay}, nil
}

// Observe records a final delay under the registered Kubernetes kind and winning policy reason.
func (r *Recorder) Observe(kind, reason string, delay time.Duration) {
	r.delay.WithLabelValues(kind, reason).Observe(delay.Seconds())
}
