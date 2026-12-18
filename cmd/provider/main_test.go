package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"github.com/sap/crossplane-provider-btp/apis"
	account "github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	security "github.com/sap/crossplane-provider-btp/apis/security/v1alpha1"
	controllertest "github.com/sap/crossplane-provider-btp/internal/controller/test"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

type deferringLimiter time.Duration

func (l deferringLimiter) When(string) time.Duration { return time.Duration(l) }
func (deferringLimiter) Forget(string)               { panic("unexpected admission") }
func (deferringLimiter) NumRequeues(string) int      { panic("unexpected NumRequeues call") }

func TestSetupControllersExposesReconcileDeferrals(t *testing.T) {
	// Use the runtime registry that the real server scrapes, isolated for repeat runs.
	previousRegistry := metrics.Registry
	metrics.Registry = prometheus.NewRegistry()
	t.Cleanup(func() { metrics.Registry = previousRegistry })

	scheme := runtime.NewScheme()
	require.NoError(t, apis.AddToScheme(scheme))
	mgr := &controllertest.Manager{Manager: fake.Manager{Scheme: scheme, Client: &test.MockClient{}}}
	log := logging.NewNopLogger()
	rps, poll, base, max, timeout, managementPolicies := 3, time.Minute, time.Second, time.Minute, time.Minute, true
	terraform := terraformControllerOptions(log, nil, nil, &rps, poll, 0, 0, 0, &base, &max, &managementPolicies)
	native := nativeControllerOptions(log, nil, nil, nil, &rps, &poll, 0, 0, 0, &timeout, &base, &max, &managementPolicies)
	const terraformDelay, nativeDelay = 500 * time.Millisecond, 125 * time.Millisecond
	terraform.GlobalRateLimiter = deferringLimiter(terraformDelay)
	native.GlobalRateLimiter = deferringLimiter(nativeDelay)
	require.NoError(t, setupControllers(mgr, terraform, native))
	for _, c := range mgr.Controllers {
		result, err := c.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKey{Name: "test-resource"}})
		require.NoError(t, err)
		require.Contains(t, []time.Duration{terraformDelay, nativeDelay}, result.RequeueAfter)
	}

	families := scrapeRuntimeMetrics(t)
	family := families["provider_btp_reconcile_rate_limit_deferral_seconds"]
	require.NotNil(t, family)
	require.Equal(t, dto.MetricType_HISTOGRAM, family.GetType())
	want := map[string]time.Duration{
		"managed/" + strings.ToLower(account.SubaccountGroupKind):                                nativeDelay,
		"managed/" + strings.ToLower(security.SubaccountApiCredential_GroupVersionKind.String()): terraformDelay,
	}
	for _, sample := range family.GetMetric() {
		require.Len(t, sample.GetLabel(), 1)
		label := sample.GetLabel()[0]
		require.Equal(t, "controller", label.GetName())
		name := label.GetValue()
		if delay, ok := want[name]; ok {
			require.Equal(t, uint64(1), sample.GetHistogram().GetSampleCount(), name)
			require.Equal(t, delay.Seconds(), sample.GetHistogram().GetSampleSum(), name)
			delete(want, name)
		}
	}
	require.Empty(t, want, "missing managed controller series")
}

// Start only the real metrics server, never the controller manager or its watches.
func scrapeRuntimeMetrics(t *testing.T) map[string]*dto.MetricFamily {
	t.Helper()
	server, err := metricsserver.NewServer(metricsserver.Options{BindAddress: "127.0.0.1:0"}, nil, nil)
	require.NoError(t, err)
	listener, ok := server.(interface{ GetBindAddr() string })
	require.True(t, ok, "metrics server must report its bound address")
	done := make(chan error, 1)
	go func() { done <- server.Start(t.Context()) }()
	t.Cleanup(func() {
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Error("metrics server did not stop")
		}
	})
	require.Eventually(t, func() bool { return listener.GetBindAddr() != "" }, 5*time.Second, 10*time.Millisecond)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+listener.GetBindAddr()+"/metrics", nil)
	require.NoError(t, err)
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	require.NoError(t, err)
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("close metrics response: %v", err)
		}
	}()
	require.Equal(t, http.StatusOK, response.StatusCode)
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(response.Body)
	require.NoError(t, err)
	return families
}
