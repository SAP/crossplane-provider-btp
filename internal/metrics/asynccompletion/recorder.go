// Package asynccompletion measures provider-observed completion of asynchronous operations.
package asynccompletion

import (
	"container/list"
	"fmt"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/types"
)

const (
	metricName  = "provider_btp_async_operation_completion_duration_seconds"
	pendingName = "provider_btp_async_operation_pending"
	droppedName = "provider_btp_async_operation_tracking_dropped_total"
	maxPending  = 4096
	pendingTTL  = time.Hour
	kind        = "Subaccount"
	operation   = "create"
)

type subaccountKey struct {
	uid  types.UID
	guid string
}

type pendingCreate struct {
	key     subaccountKey
	started time.Time
}

// Recorder correlates accepted operations with later terminal polls within one process.
type Recorder struct {
	duration    *prometheus.HistogramVec
	pendingDesc *prometheus.Desc
	droppedDesc *prometheus.Desc
	capacity    int
	ttl         time.Duration

	mu            sync.Mutex
	pending       map[subaccountKey]*list.Element
	order         list.List // Oldest pending start first.
	expiredDrops  uint64
	capacityDrops uint64
}

// NewRecorder registers the completion and tracking metrics. Share the resulting recorder across reconciles.
func NewRecorder(reg prometheus.Registerer) (*Recorder, error) {
	return newRecorder(reg, maxPending, pendingTTL)
}

func newRecorder(reg prometheus.Registerer, capacity int, ttl time.Duration) (*Recorder, error) {
	duration := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    metricName,
		Help:    "Duration from accepted asynchronous operation to the first matching terminal poll in seconds.",
		Buckets: []float64{1, 5, 15, 30, 60, 120, 300, 600, 900, 1800, 3600},
	}, []string{"kind", "operation", "outcome"})
	labels := prometheus.Labels{"kind": kind, "operation": operation}
	r := &Recorder{
		duration: duration,
		pendingDesc: prometheus.NewDesc(pendingName,
			"Accepted asynchronous operations still awaiting a matching terminal poll within the tracking window.", nil, labels),
		droppedDesc: prometheus.NewDesc(droppedName,
			"Accepted asynchronous operation starts discarded without a matching terminal poll.", []string{"reason"}, labels),
		capacity: capacity,
		ttl:      ttl,
		pending:  make(map[subaccountKey]*list.Element),
	}
	if err := reg.Register(r); err != nil {
		return nil, fmt.Errorf("register asynchronous operation metrics: %w", err)
	}
	return r, nil
}

// Describe declares the tracking and completion metric descriptors.
func (r *Recorder) Describe(ch chan<- *prometheus.Desc) {
	ch <- r.pendingDesc
	ch <- r.droppedDesc
	r.duration.Describe(ch)
}

// Collect prunes idle entries and reports pending and drops from the same snapshot.
func (r *Recorder) Collect(ch chan<- prometheus.Metric) {
	r.mu.Lock()
	r.prune(time.Now())
	pending, expired, capacity := len(r.pending), r.expiredDrops, r.capacityDrops
	r.mu.Unlock()

	ch <- prometheus.MustNewConstMetric(r.pendingDesc, prometheus.GaugeValue, float64(pending))
	ch <- prometheus.MustNewConstMetric(r.droppedDesc, prometheus.CounterValue, float64(expired), "expired")
	ch <- prometheus.MustNewConstMetric(r.droppedDesc, prometheus.CounterValue, float64(capacity), "capacity")
	r.duration.Collect(ch)
}

// StartSubaccountCreate tracks the first acceptance for a pending UID/GUID pair.
func (r *Recorder) StartSubaccountCreate(uid types.UID, guid string) {
	if uid == "" || guid == "" {
		return
	}
	key := subaccountKey{uid: uid, guid: guid}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.prune(now)
	if _, ok := r.pending[key]; ok {
		return
	}
	if len(r.pending) == r.capacity {
		r.remove(r.order.Front())
		r.capacityDrops++
	}
	r.pending[key] = r.order.PushBack(pendingCreate{key: key, started: now})
}

// FinishSubaccountCreate records a matching, unexpired start at most once.
func (r *Recorder) FinishSubaccountCreate(uid types.UID, guid, state string) {
	if uid == "" || guid == "" {
		return
	}
	var outcome string
	switch state {
	case "OK":
		outcome = "success"
	case "CREATION_FAILED", "CANCELED":
		outcome = "error"
	default:
		return
	}
	if elapsed, ok := r.consume(subaccountKey{uid: uid, guid: guid}); ok {
		r.duration.WithLabelValues(kind, operation, outcome).Observe(elapsed.Seconds())
	}
}

func (r *Recorder) consume(key subaccountKey) (time.Duration, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.prune(now)
	e, ok := r.pending[key]
	if !ok {
		return 0, false
	}
	elapsed := now.Sub(e.Value.(pendingCreate).started)
	r.remove(e)
	return elapsed, true
}

// prune and remove require the caller to hold mu.
func (r *Recorder) prune(now time.Time) {
	for e := r.order.Front(); e != nil && now.Sub(e.Value.(pendingCreate).started) >= r.ttl; e = r.order.Front() {
		r.remove(e)
		r.expiredDrops++
	}
}

func (r *Recorder) remove(e *list.Element) {
	delete(r.pending, e.Value.(pendingCreate).key)
	r.order.Remove(e)
}
