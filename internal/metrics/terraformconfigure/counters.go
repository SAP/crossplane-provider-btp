package terraformconfigure

import (
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
)

var configureCalls = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "provider_btp_terraform_configure_calls_total",
	Help: "Terraform Configure wrapper calls by execution or cache reuse path.",
}, []string{"path"})

var cacheEvictions = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "provider_btp_terraform_configure_cache_evictions_total",
	Help: "Terraform Configure cache entries removed after a session unauthorized response, by eviction reason.",
}, []string{"reason"})

// Register registers the process-wide Configure cache counters.
func Register(reg prometheus.Registerer) error {
	if err := reg.Register(configureCalls); err != nil {
		return fmt.Errorf("register Terraform Configure calls: %w", err)
	}
	if err := reg.Register(cacheEvictions); err != nil {
		return fmt.Errorf("register Terraform Configure cache evictions: %w", err)
	}
	return nil
}

// RecordExecuted counts a wrapper call that ran the underlying Configure.
func RecordExecuted() {
	configureCalls.WithLabelValues("executed").Inc()
}

// RecordWarmReuse counts a wrapper call that selected a published result.
func RecordWarmReuse() {
	configureCalls.WithLabelValues("warm_reuse").Inc()
}

// RecordCoalesced counts a wrapper call that shared an unpublished attempt.
func RecordCoalesced() {
	configureCalls.WithLabelValues("coalesced").Inc()
}

// RecordSessionUnauthorized counts entries removed by targeted eviction.
func RecordSessionUnauthorized(removed int) {
	if removed > 0 {
		cacheEvictions.WithLabelValues("session_unauthorized").Add(float64(removed))
	}
}

// RecordSessionUnauthorizedFallback counts entries removed by cache-wide eviction.
func RecordSessionUnauthorizedFallback(removed int) {
	if removed > 0 {
		cacheEvictions.WithLabelValues("session_unauthorized_fallback").Add(float64(removed))
	}
}
