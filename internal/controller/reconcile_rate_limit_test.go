package controller_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	tjcontroller "github.com/crossplane/upjet/v2/pkg/controller"
	"github.com/go-logr/logr/funcr"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"github.com/sap/crossplane-provider-btp/apis"
	account "github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	oidc "github.com/sap/crossplane-provider-btp/apis/oidc/v1alpha1"
	security "github.com/sap/crossplane-provider-btp/apis/security/v1alpha1"
	"github.com/sap/crossplane-provider-btp/apis/v1alpha1"
	"github.com/sap/crossplane-provider-btp/config"
	"github.com/sap/crossplane-provider-btp/internal/controller/account/resourceusage"
	"github.com/sap/crossplane-provider-btp/internal/controller/account/subaccount"
	"github.com/sap/crossplane-provider-btp/internal/controller/oidc/kubeconfiggenerator"
	"github.com/sap/crossplane-provider-btp/internal/controller/options"
	"github.com/sap/crossplane-provider-btp/internal/controller/providerconfig"
	"github.com/sap/crossplane-provider-btp/internal/controller/security/subaccountapicredential"
	"github.com/sap/crossplane-provider-btp/internal/metrics/reconciledeferral"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimeconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// captureManager collects controllers without starting them or their watches.
type captureManager struct {
	fake.Manager
	recorder    *record.FakeRecorder
	controllers []controller.Controller
}

func (m *captureManager) Add(r manager.Runnable) error {
	c, ok := r.(controller.Controller)
	if !ok {
		return fmt.Errorf("expected a controller, got %T", r)
	}
	m.controllers = append(m.controllers, c)
	return nil
}

func (m *captureManager) GetEventRecorderFor(string) record.EventRecorder { return m.recorder }

func (m *captureManager) GetControllerOptions() runtimeconfig.Controller {
	return runtimeconfig.Controller{SkipNameValidation: ptr.To(true)}
}

type deferringLimiter struct {
	delay time.Duration
	keys  []string
}

func (l *deferringLimiter) When(key string) time.Duration {
	l.keys = append(l.keys, key)
	return l.delay
}

func (*deferringLimiter) Forget(string)          { panic("unexpected admission") }
func (*deferringLimiter) NumRequeues(string) int { panic("unexpected NumRequeues call") }

func TestManagedRateLimitDeferralMetricsEndpoint(t *testing.T) {
	reg := prometheus.NewRegistry()
	recorder, err := reconciledeferral.NewRecorder(reg)
	require.NoError(t, err)
	scheme := runtime.NewScheme()
	require.NoError(t, apis.AddToScheme(scheme))

	xpLimiter, tjLimiter := &deferringLimiter{}, &deferringLimiter{}
	log := logging.NewNopLogger()
	xp := options.CrossplaneOptions{
		Options: xpcontroller.Options{
			Logger:            log,
			Features:          &feature.Flags{},
			PollInterval:      time.Minute,
			GlobalRateLimiter: xpLimiter,
		},
		ReconcileRateLimitDeferrals: recorder,
	}
	tj := options.UpjetOptions{
		Options: tjcontroller.Options{
			Options: xpcontroller.Options{
				Logger:            log,
				Features:          &feature.Flags{},
				PollInterval:      time.Minute,
				GlobalRateLimiter: tjLimiter,
			},
			Provider:              config.GetProvider(),
			OperationTrackerStore: tjcontroller.NewOperationStore(log),
		},
		ReconcileRateLimitDeferrals: recorder,
	}

	want := map[string]time.Duration{}
	for _, tc := range []struct {
		resource string
		name     string
		setup    func(manager.Manager) error
		limiter  *deferringLimiter
		delay    time.Duration
		managed  bool
	}{
		{
			resource: "kubeconfig-generator",
			name:     "managed/" + strings.ToLower(oidc.KubeConfigGeneratorGroupKind),
			setup:    func(m manager.Manager) error { return kubeconfiggenerator.Setup(m, xp) },
			limiter:  xpLimiter,
			delay:    125 * time.Millisecond,
			managed:  true,
		},
		{
			resource: "subaccount",
			name:     "managed/" + strings.ToLower(account.SubaccountGroupKind),
			setup:    func(m manager.Manager) error { return subaccount.Setup(m, xp) },
			limiter:  xpLimiter,
			delay:    250 * time.Millisecond,
			managed:  true,
		},
		{
			resource: "api-credential",
			name:     "managed/" + strings.ToLower(security.SubaccountApiCredential_GroupVersionKind.String()),
			setup:    func(m manager.Manager) error { return subaccountapicredential.Setup(m, tj) },
			limiter:  tjLimiter,
			delay:    500 * time.Millisecond,
			managed:  true,
		},
		{
			resource: "provider-config",
			name:     "providerconfig/" + strings.ToLower(v1alpha1.ProviderConfigGroupKind),
			setup:    func(m manager.Manager) error { return providerconfig.Setup(m, tj) },
			limiter:  tjLimiter,
			delay:    time.Second,
		},
		{
			resource: "resource-usage",
			name:     "providerconfig/" + strings.ToLower(v1alpha1.ResourceUsageGroupKind),
			setup:    func(m manager.Manager) error { return resourceusage.Setup(m, xp) },
			limiter:  xpLimiter,
			delay:    2 * time.Second,
		},
	} {
		t.Run(tc.resource, func(t *testing.T) {
			var entry string
			m := &captureManager{
				Manager: fake.Manager{
					Scheme: scheme,
					Logger: funcr.NewJSON(func(obj string) { entry = obj }, funcr.Options{}),
					Client: &test.MockClient{
						MockGet: func(context.Context, client.ObjectKey, client.Object) error {
							t.Fatal("unexpected Get on deferred reconcile")
							return nil
						},
						MockList: func(context.Context, client.ObjectList, ...client.ListOption) error {
							t.Fatal("unexpected List on deferred reconcile")
							return nil
						},
					},
				},
				recorder: record.NewFakeRecorder(1),
			}
			n := len(tc.limiter.keys)
			tc.limiter.delay = tc.delay
			require.NoError(t, tc.setup(m))
			require.Len(t, m.controllers, 1)
			c := m.controllers[0]

			c.GetLogger().Info("registered controller")
			var fields struct {
				Controller string `json:"controller"`
			}
			require.NoError(t, json.Unmarshal([]byte(entry), &fields))
			require.Equal(t, tc.name, fields.Controller)

			req := reconcile.Request{NamespacedName: client.ObjectKey{Name: tc.resource}}
			res, err := c.Reconcile(t.Context(), req)
			require.NoError(t, err)
			require.Equal(t, reconcile.Result{RequeueAfter: tc.delay}, res)
			require.Equal(t, []string{tc.name + req.String()}, tc.limiter.keys[n:])
			if tc.managed {
				want[fields.Controller] = res.RequeueAfter
			}
		})
	}

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, response.Code)
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(response.Body)
	require.NoError(t, err)
	require.Len(t, families, 1)
	family := families["provider_btp_reconcile_rate_limit_deferral_seconds"]
	require.NotNil(t, family)
	require.Equal(t, dto.MetricType_HISTOGRAM, family.GetType())
	require.Len(t, want, 3)
	require.Len(t, family.GetMetric(), len(want))
	for _, metric := range family.GetMetric() {
		require.Len(t, metric.GetLabel(), 1)
		label := metric.GetLabel()[0]
		require.Equal(t, "controller", label.GetName())
		name := label.GetValue()
		delay, ok := want[name]
		require.True(t, ok, "unexpected or duplicate series for %q", name)
		delete(want, name)
		histogram := metric.GetHistogram()
		require.Equal(t, uint64(1), histogram.GetSampleCount(), name)
		require.Equal(t, delay.Seconds(), histogram.GetSampleSum(), name)
	}
}
