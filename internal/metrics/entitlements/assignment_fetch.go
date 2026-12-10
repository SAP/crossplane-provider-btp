package entitlements

import "github.com/prometheus/client_golang/prometheus"

var fetchCoalesced = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "provider_btp_entitlement_assignment_fetch_coalesced_total",
	Help: "BTP Entitlement callers that joined an in-flight assignment fetch by read mode.",
}, []string{"mode"})

// RegisterFetchCoalesced registers the process-wide coalesced assignment fetch counter.
func RegisterFetchCoalesced(reg prometheus.Registerer) error {
	return reg.Register(fetchCoalesced)
}

// RecordFetchCoalesced counts a caller that shared an assignment fetch started by another caller.
func RecordFetchCoalesced(fresh bool) {
	mode := "normal"
	if fresh {
		mode = "fresh"
	}
	fetchCoalesced.WithLabelValues(mode).Inc()
}
