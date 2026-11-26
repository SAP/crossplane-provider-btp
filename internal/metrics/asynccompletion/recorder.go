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
	metricName = "provider_btp_async_operation_completion_duration_seconds"
	maxPending = 4096
	pendingTTL = time.Hour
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
	duration *prometheus.HistogramVec
	capacity int
	ttl      time.Duration

	mu      sync.Mutex
	pending map[subaccountKey]*list.Element
	order   list.List // Oldest pending start first.
}

// NewRecorder registers the histogram. Share the resulting recorder across reconciles.
func NewRecorder(reg prometheus.Registerer) (*Recorder, error) {
	return newRecorder(reg, maxPending, pendingTTL)
}

func newRecorder(reg prometheus.Registerer, capacity int, ttl time.Duration) (*Recorder, error) {
	duration := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    metricName,
		Help:    "Duration from accepted asynchronous operation to the first matching terminal poll in seconds.",
		Buckets: []float64{1, 5, 15, 30, 60, 120, 300, 600, 900, 1800, 3600},
	}, []string{"kind", "operation", "outcome"})
	if err := reg.Register(duration); err != nil {
		return nil, fmt.Errorf("register %s: %w", metricName, err)
	}
	return &Recorder{
		duration: duration,
		capacity: capacity,
		ttl:      ttl,
		pending:  make(map[subaccountKey]*list.Element),
	}, nil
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
		r.duration.WithLabelValues("Subaccount", "create", outcome).Observe(elapsed.Seconds())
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
	}
}

func (r *Recorder) remove(e *list.Element) {
	delete(r.pending, e.Value.(pendingCreate).key)
	r.order.Remove(e)
}
