package main

import (
	"context"
	"fmt"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// withResilientStatePolling lets native and generated controllers register their
// usual per-GVK recorders, but replaces their fail-fast scheduling at startup.
func withResilientStatePolling(mgr manager.Manager, o controller.Options) (manager.Manager, error) {
	if o.MetricOptions == nil || o.MetricOptions.MRStateMetrics == nil {
		return mgr, nil
	}
	interval := o.MetricOptions.PollStateMetricInterval
	if interval <= 0 {
		return nil, fmt.Errorf("managed resource state metrics poll interval must be positive, got %s", interval)
	}
	return &statePollingManager{Manager: mgr, interval: interval, log: o.Logger}, nil
}

type statePollingManager struct {
	manager.Manager
	interval time.Duration
	log      logging.Logger
}

func (m *statePollingManager) Add(r manager.Runnable) error {
	if recorder, ok := r.(*statemetrics.MRStateRecorder); ok {
		r = &resilientStatePoller{MRStateRecorder: recorder, interval: m.interval, log: m.log}
	}
	return m.Manager.Add(r)
}

type resilientStatePoller struct {
	*statemetrics.MRStateRecorder
	interval time.Duration
	log      logging.Logger
}

// Controller-runtime defaults the original recorder to the leader election group.
func (*resilientStatePoller) NeedLeaderElection() bool { return true }

func (p *resilientStatePoller) Start(ctx context.Context) error {
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			// The tick and cancellation can both be ready.
			if ctx.Err() != nil {
				return nil
			}
			if err := p.Record(ctx); err != nil && ctx.Err() == nil {
				p.log.Info("Cannot record managed resource state metrics; will retry on the next poll", "error", err)
			}
		}
	}
}
