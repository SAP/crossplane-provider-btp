package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"github.com/sap/crossplane-provider-btp/apis"
	account "github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	accountbeta "github.com/sap/crossplane-provider-btp/apis/account/v1beta1"
	security "github.com/sap/crossplane-provider-btp/apis/security/v1alpha1"
	provider "github.com/sap/crossplane-provider-btp/apis/v1alpha1"
	"github.com/sap/crossplane-provider-btp/internal/controller/account/cloudmanagement"
	"github.com/sap/crossplane-provider-btp/internal/controller/account/servicemanager"
	"github.com/sap/crossplane-provider-btp/internal/controller/account/subaccount"
	internalopts "github.com/sap/crossplane-provider-btp/internal/controller/options"
	controllertest "github.com/sap/crossplane-provider-btp/internal/controller/test"
	"github.com/sap/crossplane-provider-btp/internal/metrics/externaloperation"
	"github.com/sap/crossplane-provider-btp/internal/metrics/referenceresolution"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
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
	native := nativeControllerOptions(log, nil, nil, nil, nil, &rps, &poll, 0, 0, 0, &timeout, &base, &max, &managementPolicies)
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

type admittingLimiter struct{}

func (admittingLimiter) When(string) time.Duration { return 0 }
func (admittingLimiter) Forget(string)             {}
func (admittingLimiter) NumRequeues(string) int    { return 0 }

func TestNativeReferenceResolutionMetrics(t *testing.T) {
	const (
		dependentName = "dependent"
		subName       = "reference-subaccount"
		smName        = "reference-service-manager"
		dirName       = "reference-directory"
	)
	sub := &account.Subaccount{ObjectMeta: metav1.ObjectMeta{Name: subName}}
	sub.Status.AtProvider.SubaccountGuid = ptr.To("resolved-guid")
	sm := &account.ServiceManager{ObjectMeta: metav1.ObjectMeta{Name: smName}}
	sm.Spec.WriteConnectionSecretToReference = &xpv2.SecretReference{Name: "sm-secret", Namespace: "test-ns"}

	serviceManager := &accountbeta.ServiceManager{ObjectMeta: metav1.ObjectMeta{
		Name: dependentName,
		// Skip usage tracking, not Crossplane reference resolution.
		Annotations: map[string]string{provider.AnnotationIgnoreReferences: "true"},
	}}
	serviceManager.Spec.ForProvider.SubaccountRef = &xpv2.Reference{Name: subName}
	cloudManagement := &accountbeta.CloudManagement{ObjectMeta: metav1.ObjectMeta{Name: dependentName}}
	cloudManagement.Spec.ForProvider.SubaccountRef = &xpv2.Reference{Name: subName}
	cloudManagement.Spec.ForProvider.ServiceManagerRef = &xpv2.Reference{Name: smName}

	for _, tc := range []struct {
		kind         string
		setup        func(ctrl.Manager, internalopts.CrossplaneOptions) error
		object       resource.Managed
		available    []client.Object
		prerequisite client.Object
		field        string
		connectError string
	}{
		{
			kind: accountbeta.ServiceManagerKind, setup: servicemanager.Setup, object: serviceManager,
			prerequisite: sub, field: "SubaccountGuid", connectError: "managed resource has no ProviderConfigReference",
		},
		{
			kind: accountbeta.CloudManagementKind, setup: cloudmanagement.Setup, object: cloudManagement,
			available: []client.Object{sub}, prerequisite: sm, field: "ServiceManagerSecret",
			connectError: "managed resource does not reference a ProviderConfig",
		},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			for _, run := range []struct {
				name        string
				availableAt int
				paused      bool
			}{
				{name: "available-upfront", availableAt: 1},
				{name: "available-on-fourth-attempt", availableAt: 4},
				{name: "paused", availableAt: 1, paused: true},
			} {
				t.Run(run.name, func(t *testing.T) {
					obj := tc.object.DeepCopyObject().(resource.Managed)
					if run.paused {
						meta.AddAnnotations(obj, map[string]string{meta.AnnotationKeyReconciliationPaused: "true"})
					}
					kube, reconciler, calls := setupNativeReferenceTest(t, tc.setup, obj, tc.available...)
					ctx := t.Context()
					prerequisite := tc.prerequisite.DeepCopyObject().(client.Object)
					createPrerequisite := func() { require.NoError(t, kube.Create(ctx, prerequisite)) }
					if run.paused {
						createPrerequisite()
						cond := reconcileNativeReferenceTest(t, kube, reconciler, obj, false)
						require.Equal(t, xpv2.ReasonReconcilePaused, cond.Reason)
						require.Empty(t, calls.lookups)
						require.Zero(t, calls.applies)
						assertNativeReferenceScrape(t, scrapeRuntimeMetrics(t), tc.kind, nil)
						return
					}

					want := map[string]uint64{}
					for attempt := 1; attempt <= 4; attempt++ {
						if attempt == run.availableAt {
							createPrerequisite()
						}
						cond := reconcileNativeReferenceTest(t, kube, reconciler, obj, true)
						require.Equal(t, xpv2.ReasonReconcileError, cond.Reason)
						if attempt < run.availableAt {
							want["error"]++
							require.Contains(t, cond.Message, "cannot resolve references")
							require.Contains(t, cond.Message, tc.field)
							require.Contains(t, cond.Message, prerequisite.GetName())
							require.Equal(t, attempt, calls.lookups[prerequisite.GetName()])
							require.Zero(t, calls.applies)
							assertNativeReferenceScrape(t, scrapeRuntimeMetrics(t), tc.kind, want)
							continue
						}

						// No ProviderConfig is supplied; both connectors fail locally
						// before they can read credentials or reach BTP.
						want["success"]++
						require.Contains(t, cond.Message, "connect failed")
						require.Contains(t, cond.Message, tc.connectError)
						require.Equal(t, 1, calls.applies, "only the first successful resolution writes a patch")
					}
					assertNativeReferenceScrape(t, scrapeRuntimeMetrics(t), tc.kind, want)
				})
			}
		})
	}

	t.Run("Subaccount", func(t *testing.T) {
		obj := &account.Subaccount{ObjectMeta: metav1.ObjectMeta{Name: dependentName}}
		obj.Spec.ForProvider.DirectoryRef = &xpv2.Reference{Name: dirName}
		kube, reconciler, calls := setupNativeReferenceTest(t, subaccount.Setup, obj)
		cond := reconcileNativeReferenceTest(t, kube, reconciler, obj, true)
		require.Equal(t, xpv2.ReasonReconcileError, cond.Reason)
		require.Contains(t, cond.Message, "cannot resolve references")
		require.Contains(t, cond.Message, dirName)
		require.Equal(t, map[string]int{dirName: 1}, calls.lookups)
		require.Zero(t, calls.applies)
		assertNativeReferenceScrape(t, scrapeRuntimeMetrics(t), "Subaccount", nil)
	})
}

type nativeReferenceCalls struct {
	lookups map[string]int
	applies int
}

func setupNativeReferenceTest(t *testing.T, setup func(ctrl.Manager, internalopts.CrossplaneOptions) error, obj resource.Managed, available ...client.Object) (client.Client, reconcile.Reconciler, *nativeReferenceCalls) {
	t.Helper()
	previousRegistry := metrics.Registry
	metrics.Registry = prometheus.NewRegistry()
	t.Cleanup(func() { metrics.Registry = previousRegistry })
	resolverMetrics, err := referenceresolution.NewRecorder(metrics.Registry)
	require.NoError(t, err)
	externalMetrics, err := externaloperation.NewRecorder(metrics.Registry)
	require.NoError(t, err)

	scheme := runtime.NewScheme()
	require.NoError(t, apis.AddToScheme(scheme))
	// The fake does not apply the CRD's default management policies.
	obj.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
	calls := &nativeReferenceCalls{lookups: map[string]int{}}
	kube := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(obj).WithObjects(available...).WithStatusSubresource(obj).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
				switch o.(type) {
				case *account.Directory, *account.ServiceManager, *account.Subaccount:
					if key.Name != obj.GetName() {
						calls.lookups[key.Name]++
					}
				case *corev1.Secret, *provider.ProviderConfig:
					t.Fatalf("unexpected credential or provider config read for %T", o)
				}
				return c.Get(ctx, key, o, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, o client.Object, p client.Patch, opts ...client.PatchOption) error {
				if p.Type() != types.ApplyPatchType {
					return c.Patch(ctx, o, p, opts...)
				}
				calls.applies++
				require.Equal(t, client.ObjectKeyFromObject(obj), client.ObjectKeyFromObject(o))
				options := (&client.PatchOptions{}).ApplyOptions(opts)
				require.Equal(t, "managed.crossplane.io/api-simple-reference-resolver", options.FieldManager)
				require.NotNil(t, options.Force)
				require.True(t, *options.Force)
				data, err := p.Data(o)
				require.NoError(t, err)
				switch o.(type) {
				case *accountbeta.ServiceManager:
					require.JSONEq(t, `{"spec":{"forProvider":{"subaccountGuid":"resolved-guid"}}}`, string(data))
				case *accountbeta.CloudManagement:
					require.JSONEq(t, `{"spec":{"forProvider":{"subaccountGuid":"resolved-guid","serviceManagerSecret":"sm-secret","serviceManagerSecretNamespace":"test-ns"}}}`, string(data))
				default:
					t.Fatalf("unexpected resolver patch for %T", o)
				}
				// The fake's SSA tracker rejects patches without Kind. Persist
				// the validated field changes without modelling SSA ownership.
				return c.Patch(ctx, o, client.RawPatch(types.MergePatchType, data))
			},
		}).Build()

	mgr := &controllertest.Manager{Manager: fake.Manager{Scheme: scheme, Client: kube}}
	rps, poll, base, max, timeout, managementPolicies := 3, time.Minute, time.Second, time.Minute, time.Minute, true
	o := nativeControllerOptions(logging.NewNopLogger(), externalMetrics, nil, nil, resolverMetrics, &rps, &poll, 0, 0, 0, &timeout, &base, &max, &managementPolicies)
	o.GlobalRateLimiter = admittingLimiter{}
	require.NoError(t, setup(mgr, o))
	require.Len(t, mgr.Controllers, 1)
	return kube, mgr.Controllers[0], calls
}

func reconcileNativeReferenceTest(t *testing.T, kube client.Client, reconciler reconcile.Reconciler, obj resource.Managed, requeue bool) xpv2.Condition {
	t.Helper()
	ctx := t.Context()
	key := client.ObjectKeyFromObject(obj)
	result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})
	require.NoError(t, err)
	//nolint:staticcheck // Crossplane runtime returns the legacy Requeue field on these error paths.
	require.Equal(t, requeue, result.Requeue)
	require.Zero(t, result.RequeueAfter)
	stored := obj.DeepCopyObject().(resource.Managed)
	require.NoError(t, kube.Get(ctx, key, stored))
	cond := stored.GetCondition(xpv2.TypeSynced)
	require.Equal(t, corev1.ConditionFalse, cond.Status)
	return cond
}

func assertNativeReferenceScrape(t *testing.T, families map[string]*dto.MetricFamily, kind string, want map[string]uint64) {
	t.Helper()
	const resolverMetric = "provider_btp_reference_resolution_duration_seconds"
	const externalMetric = "provider_btp_external_operation_duration_seconds"
	if len(want) == 0 {
		require.NotContains(t, families, resolverMetric)
	} else {
		family := families[resolverMetric]
		require.NotNil(t, family)
		require.Equal(t, dto.MetricType_HISTOGRAM, family.GetType())
		got := map[string]uint64{}
		for _, sample := range family.GetMetric() {
			labels := metricLabels(sample)
			outcome := labels["outcome"]
			require.Equal(t, map[string]string{"kind": kind, "outcome": outcome}, labels)
			require.NotContains(t, got, outcome)
			got[outcome] = sample.GetHistogram().GetSampleCount()
		}
		require.Equal(t, want, got)
	}

	if want["success"] == 0 {
		require.NotContains(t, families, externalMetric)
		return
	}
	external := families[externalMetric]
	require.NotNil(t, external)
	require.Equal(t, dto.MetricType_HISTOGRAM, external.GetType())
	require.Len(t, external.GetMetric(), 1, "only Connect should have run")
	sample := external.GetMetric()[0]
	require.Equal(t, map[string]string{"kind": kind, "operation": "connect", "outcome": "error"}, metricLabels(sample))
	require.Equal(t, want["success"], sample.GetHistogram().GetSampleCount())
}

func metricLabels(sample *dto.Metric) map[string]string {
	labels := map[string]string{}
	for _, label := range sample.GetLabel() {
		labels[label.GetName()] = label.GetValue()
	}
	return labels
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
