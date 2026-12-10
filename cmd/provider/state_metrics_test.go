package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/sap/crossplane-provider-btp/apis"
	account "github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	controllertest "github.com/sap/crossplane-provider-btp/internal/controller/test"
	"github.com/stretchr/testify/require"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

type statePollingTestManager struct {
	manager.Manager
	added manager.Runnable
	err   error
}

func (m *statePollingTestManager) Add(r manager.Runnable) error {
	m.added = r
	return m.err
}

func TestStatePollingManager(t *testing.T) {
	mgr := &statePollingTestManager{err: errors.New("test registration error")}
	log := logging.NewNopLogger()
	o := controller.Options{Logger: log}
	for _, options := range []*controller.MetricOptions{nil, {}} {
		o.MetricOptions = options
		got, err := withResilientStatePolling(mgr, o)
		require.NoError(t, err)
		require.Same(t, mgr, got)
	}

	o.MetricOptions = &controller.MetricOptions{MRStateMetrics: statemetrics.NewMRStateMetrics()}
	for _, interval := range []time.Duration{0, -time.Second} {
		o.MetricOptions.PollStateMetricInterval = interval
		_, err := withResilientStatePolling(mgr, o)
		require.ErrorContains(t, err, "poll interval must be positive")
	}
	require.Nil(t, mgr.added)

	o.MetricOptions.PollStateMetricInterval = time.Minute
	wrapped, err := withResilientStatePolling(mgr, o)
	require.NoError(t, err)
	original := statemetrics.NewMRStateRecorder(nil, log, o.MetricOptions.MRStateMetrics, &account.SubaccountList{}, time.Minute)
	require.ErrorIs(t, wrapped.Add(original), mgr.err)
	poller, ok := mgr.added.(*resilientStatePoller)
	require.True(t, ok)
	require.Same(t, original, poller.MRStateRecorder)
	require.Equal(t, time.Minute, poller.interval)

	other := &statePollingTestRunnable{}
	require.ErrorIs(t, wrapped.Add(other), mgr.err)
	require.Same(t, other, mgr.added)
}

type statePollingTestRunnable struct{}

func (*statePollingTestRunnable) Start(context.Context) error { return nil }

func TestStatePollingRecovers(t *testing.T) {
	previousRegistry := metrics.Registry
	metrics.Registry = prometheus.NewRegistry()
	t.Cleanup(func() { metrics.Registry = previousRegistry })
	metricOptions, err := managedResourceMetricOptions(metrics.Registry)
	require.NoError(t, err)
	metricOptions.PollStateMetricInterval = 10 * time.Millisecond

	scheme := runtime.NewScheme()
	require.NoError(t, apis.AddToScheme(scheme))
	next := make(chan struct{})
	steps := make(chan error)
	nativeSampled := make(chan struct{})
	var nativePolls int
	populated := &account.DirectoryEntitlement{}
	populated.SetConditions(xpv2.Available(), xpv2.ReconcileSuccess())
	targetItems := []runtime.Object{populated, &account.DirectoryEntitlement{}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	mgr := &controllertest.Manager{Manager: fake.Manager{Scheme: scheme, Client: &test.MockClient{
		MockScheme: test.NewMockSchemeFn(scheme),
		MockList: func(ctx context.Context, list client.ObjectList, _ ...client.ListOption) error {
			switch list.(type) {
			case *account.DirectoryEntitlementList:
				// The next List entry proves the previous poll (including gauge
				// updates) has finished. Hold this poll until after the scrape.
				select {
				case next <- struct{}{}:
				case <-ctx.Done():
					return ctx.Err()
				}
				select {
				case err := <-steps:
					if err != nil {
						return err
					}
					err = apimeta.SetList(list, targetItems)
					targetItems = nil // The second successful List is empty.
					return err
				case <-ctx.Done():
					return ctx.Err()
				}
			case *account.SubaccountList:
				nativePolls++
				if nativePolls == 2 {
					close(nativeSampled)
				}
			}
			return apimeta.SetList(list, nil)
		},
	}}}
	log := logging.NewNopLogger()
	rps, poll, base, max, timeout, managementPolicies := 3, time.Minute, time.Second, time.Minute, time.Minute, true
	terraform := terraformControllerOptions(log, nil, nil, &rps, poll, 0, 0, 0, &base, &max, &managementPolicies)
	native := nativeControllerOptions(log, nil, nil, nil, nil, &rps, &poll, 0, 0, 0, &timeout, &base, &max, &managementPolicies)
	terraform.MetricOptions, native.MetricOptions = metricOptions, metricOptions
	require.NoError(t, setupControllers(mgr, terraform, native))
	require.Len(t, mgr.StateRecorders, 23)

	stopped := make(chan error, len(mgr.StateRecorders))
	var running sync.WaitGroup
	for _, recorder := range mgr.StateRecorders {
		running.Go(func() { stopped <- recorder.Start(ctx) })
	}
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})

	awaitPoll := func() {
		t.Helper()
		select {
		case <-next:
		case err := <-stopped:
			t.Fatalf("state poller stopped before recovery: %v", err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for state poll")
		}
	}
	finishPoll := func(err error) {
		t.Helper()
		select {
		case steps <- err:
		case <-ctx.Done():
			t.Fatal("timed out releasing state poll")
		}
		awaitPoll()
	}

	awaitPoll()
	transient := errors.New("test discovery not ready")
	finishPoll(transient)
	upjetGVK := account.DirectoryEntitlement_GroupVersionKind.String()
	nativeGVK := account.SubaccountGroupVersionKind.String()
	// The Upjet GVK's next attempt is held. The native GVK can publish even
	// though the first Upjet attempt failed and it has no gauges yet.
	select {
	case <-nativeSampled:
	case <-ctx.Done():
		t.Fatal("native state poller did not report while Upjet polling was failing")
	}
	families := scrapeRuntimeMetrics(t)
	requireManagedState(t, families, nativeGVK, 0, 0, 0)
	for _, suffix := range []string{"exists", "ready", "synced"} {
		for _, sample := range families["crossplane_managed_resource_"+suffix].GetMetric() {
			require.NotEqual(t, upjetGVK, metricLabels(sample)["gvk"], "failed first poll published %s", suffix)
		}
	}

	finishPoll(nil)
	requireManagedState(t, scrapeRuntimeMetrics(t), upjetGVK, 2, 1, 1)
	finishPoll(transient)
	requireManagedState(t, scrapeRuntimeMetrics(t), upjetGVK, 2, 1, 1)
	finishPoll(nil)
	requireManagedState(t, scrapeRuntimeMetrics(t), upjetGVK, 0, 0, 0)
	cancel()
	for range mgr.StateRecorders {
		select {
		case err := <-stopped:
			require.NoError(t, err)
		case <-time.After(time.Second):
			t.Fatal("state poller did not stop after cancellation")
		}
	}
	for _, recorder := range mgr.StateRecorders {
		leader, ok := recorder.(manager.LeaderElectionRunnable)
		require.True(t, ok, "state poller must declare leader election behavior")
		require.True(t, leader.NeedLeaderElection())
	}
}
