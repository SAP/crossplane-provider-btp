package entitlements

import "github.com/prometheus/client_golang/prometheus"

var cacheLookups = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "provider_btp_entitlement_assignment_cache_lookups_total",
	Help: "BTP Entitlement assignment cache lookups by hit or miss.",
}, []string{"result"})

// RegisterCacheLookups registers the process-wide assignment cache counter.
func RegisterCacheLookups(reg prometheus.Registerer) error {
	return reg.Register(cacheLookups)
}

// RecordCacheHit counts a lookup that returned an unexpired assignment response.
func RecordCacheHit() {
	cacheLookups.WithLabelValues("hit").Inc()
}

// RecordCacheMiss counts a lookup without a usable cached assignment response.
func RecordCacheMiss() {
	cacheLookups.WithLabelValues("miss").Inc()
}
