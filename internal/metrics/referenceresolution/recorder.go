// Package referenceresolution measures invocations of the managed reconciler's reference resolver.
package referenceresolution

import (
	"context"
	"fmt"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/prometheus/client_golang/prometheus"
)

const metricName = "provider_btp_reference_resolution_duration_seconds"

// Recorder records reference resolution durations for the instrumented managed resource kinds.
type Recorder struct {
	duration *prometheus.HistogramVec
}

// NewRecorder registers the histogram. Share one recorder across controllers.
func NewRecorder(reg prometheus.Registerer) (*Recorder, error) {
	duration := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    metricName,
		Help:    "Duration of managed reference resolver invocations in seconds, including any resulting resource patch.",
		Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60},
	}, []string{"kind", "outcome"})
	if err := reg.Register(duration); err != nil {
		return nil, fmt.Errorf("register %s: %w", metricName, err)
	}
	return &Recorder{duration: duration}, nil
}

// Wrap times the entire resolver call. kind is the public Kubernetes kind from
// the controller setup, not an individual resource's metadata.
func (r *Recorder) Wrap(kind string, next managed.ReferenceResolver) managed.ReferenceResolver {
	return managed.ReferenceResolverFn(func(ctx context.Context, mg resource.Managed) error {
		start := time.Now()
		err := next.ResolveReferences(ctx, mg)
		elapsed := time.Since(start)
		outcome := "success"
		if err != nil {
			outcome = "error"
		}
		r.duration.WithLabelValues(kind, outcome).Observe(elapsed.Seconds())
		return err
	})
}
