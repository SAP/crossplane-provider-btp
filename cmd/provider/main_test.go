package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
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
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
	"github.com/sap/crossplane-provider-btp/internal/metrics/externaloperation"
	"github.com/sap/crossplane-provider-btp/internal/metrics/referenceresolution"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestAPICallsMetricsScrape(t *testing.T) {
	previousRegistry := metrics.Registry
	metrics.Registry = prometheus.NewPedanticRegistry()
	t.Cleanup(func() { metrics.Registry = previousRegistry })
	previousRecorder := apirequest.SwapCallsRecorder(nil)
	t.Cleanup(func() { apirequest.SwapCallsRecorder(previousRecorder) })

	base := apiCallsTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/login" {
			return &http.Response{StatusCode: http.StatusForbidden}, nil
		}
		return &http.Response{StatusCode: http.StatusOK}, nil
	})
	transport := apirequest.WrapCalls(base, apirequest.BTPCLI, func(req *http.Request) bool { return req.URL.Path == "/login" }, nil)
	request := func(path string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://private.example.test"+path, nil)
		require.NoError(t, err)
		resp, err := transport.RoundTrip(req)
		require.NoError(t, err)
		require.NotNil(t, resp)
	}
	request("/login") // No recorder installed: still delegates without creating a sample.
	require.NoError(t, installAPICallMetrics(metrics.Registry))
	require.NotContains(t, scrapeRuntimeMetrics(t), "btp_api_calls_total", "unused collectors do not emit series")
	var collision prometheus.AlreadyRegisteredError
	require.ErrorAs(t, installAPICallMetrics(metrics.Registry), &collision)
	request("/login") // Failed registration did not replace the first recorder.
	request("/data?id=fixture")
	request("/data?id=other-fixture")

	family := scrapeRuntimeMetrics(t)["btp_api_calls_total"]
	require.NotNil(t, family)
	require.Equal(t, dto.MetricType_COUNTER, family.GetType())
	require.Len(t, family.Metric, 2)
	counts := map[string]float64{}
	for _, metric := range family.Metric {
		labels := map[string]string{}
		for _, label := range metric.Label {
			labels[label.GetName()] = label.GetValue()
		}
		require.Len(t, labels, 3)
		require.Equal(t, "btp-cli", labels["api"])
		counts[labels["type"]+"/"+labels["status"]] = metric.GetCounter().GetValue()
	}
	require.Equal(t, map[string]float64{"login/403": 1, "request/200": 2}, counts)
}

func TestCLIResponseDurationMetricsScrape(t *testing.T) {
	previousRegistry := metrics.Registry
	metrics.Registry = prometheus.NewPedanticRegistry()
	t.Cleanup(func() { metrics.Registry = previousRegistry })
	previousRecorder := apirequest.SwapCLIResponseDurationRecorder(nil)
	t.Cleanup(func() { apirequest.SwapCLIResponseDurationRecorder(previousRecorder) })

	base := apiCallsTestTransport(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK}, nil
	})
	transport := apirequest.WrapCLIResponseDuration(base, func(req *http.Request) bool { return req.URL.Path == "/login" }, nil)
	request := func(path string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://private.example.test"+path, nil)
		require.NoError(t, err)
		_, err = transport.RoundTrip(req)
		require.NoError(t, err)
	}
	require.NoError(t, installCLIResponseDurationMetrics(metrics.Registry))
	require.NotContains(t, scrapeRuntimeMetrics(t), "provider_btp_cli_response_duration_seconds", "unused collectors do not emit series")
	var collision prometheus.AlreadyRegisteredError
	require.ErrorAs(t, installCLIResponseDurationMetrics(metrics.Registry), &collision)
	request("/login") // Failed registration did not replace the first recorder.
	request("/data?id=fixture")
	request("/data?id=other-fixture")

	family := scrapeRuntimeMetrics(t)["provider_btp_cli_response_duration_seconds"]
	require.NotNil(t, family)
	require.Equal(t, dto.MetricType_HISTOGRAM, family.GetType())
	counts := map[string]uint64{}
	for _, metric := range family.Metric {
		labels := map[string]string{}
		for _, label := range metric.Label {
			labels[label.GetName()] = label.GetValue()
		}
		require.Len(t, labels, 2)
		counts[labels["type"]+"/"+labels["status_class"]] = metric.GetHistogram().GetSampleCount()
	}
	require.Equal(t, map[string]uint64{"login/2xx": 1, "request/2xx": 2}, counts)
}

type apiCallsTestTransport func(*http.Request) (*http.Response, error)

func (f apiCallsTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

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
	require.Empty(t, mgr.StateRecorders, "no state pollers without metric options")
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

func TestManagedResourceMetricsScrape(t *testing.T) {
	previousRegistry := metrics.Registry
	metrics.Registry = prometheus.NewRegistry()
	t.Cleanup(func() { metrics.Registry = previousRegistry })
	metricOptions, err := managedResourceMetricOptions(metrics.Registry)
	require.NoError(t, err)
	require.Equal(t, time.Minute, metricOptions.PollStateMetricInterval)
	_, err = managedResourceMetricOptions(metrics.Registry)
	var collision prometheus.AlreadyRegisteredError
	require.ErrorAs(t, err, &collision)
	require.ErrorContains(t, err, "register managed resource lifecycle metrics")

	stateOnly := prometheus.NewRegistry()
	require.NoError(t, stateOnly.Register(statemetrics.NewMRStateMetrics()))
	_, err = managedResourceMetricOptions(stateOnly)
	require.ErrorAs(t, err, &collision)
	require.ErrorContains(t, err, "register managed resource state metrics")

	scheme := runtime.NewScheme()
	require.NoError(t, apis.AddToScheme(scheme))
	gvks := []schema.GroupVersionKind{account.SubaccountGroupVersionKind, account.DirectoryEntitlement_GroupVersionKind}
	var empty bool
	mgr := &controllertest.Manager{Manager: fake.Manager{Scheme: scheme, Client: &test.MockClient{
		MockScheme: test.NewMockSchemeFn(scheme),
		MockList: func(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
			listGVK, err := apiutil.GVKForObject(list, scheme)
			require.NoError(t, err)
			for _, gvk := range gvks {
				if !empty && listGVK == gvk.GroupVersion().WithKind(gvk.Kind+"List") {
					ready, err := scheme.New(gvk)
					require.NoError(t, err)
					ready.(resource.Managed).SetConditions(xpv2.Available(), xpv2.ReconcileError(errors.New("not synced")))
					synced, err := scheme.New(gvk)
					require.NoError(t, err)
					synced.(resource.Managed).SetConditions(xpv2.Unavailable(), xpv2.ReconcileSuccess())
					return apimeta.SetList(list, []runtime.Object{ready, synced})
				}
			}
			return apimeta.SetList(list, nil)
		},
		MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
			// Only these managed objects exist. Deletion skips reference resolution;
			// missing configuration/usage prevents either connector from calling BTP.
			for _, gvk := range gvks {
				objGVK, err := apiutil.GVKForObject(obj, scheme)
				if err != nil || objGVK != gvk || key.Name != gvk.Kind+"-detected" {
					continue
				}
				mg := obj.(resource.Managed)
				mg.GetObjectKind().SetGroupVersionKind(gvk)
				mg.SetName(key.Name)
				mg.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-time.Minute)))
				now := metav1.Now()
				mg.SetDeletionTimestamp(&now)
				mg.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
				meta.SetExternalName(mg, key.Name)
				return nil
			}
			return apierrors.NewNotFound(schema.GroupResource{}, key.Name)
		},
		MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
	}}}
	log := logging.NewNopLogger()
	rps, poll, base, max, timeout, managementPolicies := 3, time.Minute, time.Second, time.Minute, time.Minute, true
	terraform := terraformControllerOptions(log, nil, nil, &rps, poll, 0, 0, 0, &base, &max, &managementPolicies)
	native := nativeControllerOptions(log, nil, nil, nil, nil, &rps, &poll, 0, 0, 0, &timeout, &base, &max, &managementPolicies)
	terraform.MetricOptions, native.MetricOptions = metricOptions, metricOptions
	terraform.GlobalRateLimiter, native.GlobalRateLimiter = admittingLimiter{}, admittingLimiter{}
	require.NoError(t, setupControllers(mgr, terraform, native))
	require.Len(t, mgr.StateRecorders, 23)

	recordState := func() map[string]*dto.MetricFamily {
		for _, recorder := range mgr.StateRecorders {
			require.NoError(t, recorder.Record(t.Context()))
		}
		families := scrapeRuntimeMetrics(t)
		for _, suffix := range []string{"exists", "ready", "synced"} {
			require.Len(t, families["crossplane_managed_resource_"+suffix].GetMetric(), 23)
		}
		return families
	}
	families := recordState()
	for _, gvk := range gvks {
		requireManagedState(t, families, gvk.String(), 2, 1, 1)
		req := reconcile.Request{NamespacedName: client.ObjectKey{Name: gvk.Kind + "-detected"}}
		for _, c := range mgr.Controllers {
			_, err := c.Reconcile(t.Context(), req)
			require.NoError(t, err)
		}
	}

	empty = true
	families = recordState()
	var detectionLabels []string
	for _, gvk := range gvks {
		requireManagedState(t, families, gvk.String(), 0, 0, 0)
		detectionLabels = append(detectionLabels, gvk.String())
	}
	detection := "crossplane_managed_resource_first_time_to_reconcile_seconds"
	requireManagedTiming(t, families, detection, detectionLabels...)
	requireManagedLifecycleMetrics(t, scheme, metricOptions.MRMetrics)
}

func requireManagedState(t *testing.T, families map[string]*dto.MetricFamily, gvk string, exists, ready, synced float64) {
	t.Helper()
	for suffix, want := range map[string]float64{"exists": exists, "ready": ready, "synced": synced} {
		family := families["crossplane_managed_resource_"+suffix]
		require.NotNil(t, family)
		require.Equal(t, dto.MetricType_GAUGE, family.GetType())
		found := false
		for _, metric := range family.GetMetric() {
			if metricLabels(metric)["gvk"] != gvk {
				continue
			}
			require.False(t, found, "duplicate series for %s", gvk)
			require.Equal(t, map[string]string{"gvk": gvk}, metricLabels(metric))
			require.Equal(t, want, metric.GetGauge().GetValue(), "%s %s", gvk, suffix)
			found = true
		}
		require.True(t, found, "missing %s %s", gvk, suffix)
	}
}

func requireManagedTiming(t *testing.T, families map[string]*dto.MetricFamily, name string, gvks ...string) {
	t.Helper()
	family := families[name]
	require.NotNil(t, family, name)
	require.Equal(t, dto.MetricType_HISTOGRAM, family.GetType())
	var got []string
	for _, sample := range family.GetMetric() {
		labels := metricLabels(sample)
		require.Equal(t, map[string]string{"gvk": labels["gvk"]}, labels)
		got = append(got, labels["gvk"])
		require.Equal(t, uint64(1), sample.GetHistogram().GetSampleCount(), name)
		require.Positive(t, sample.GetHistogram().GetSampleSum(), name)
	}
	require.ElementsMatch(t, gvks, got, name)
}

func requireManagedLifecycleMetrics(t *testing.T, scheme *runtime.Scheme, recorder managed.MetricRecorder) {
	t.Helper()
	const readiness = "crossplane_managed_resource_first_time_to_readiness_seconds"
	const drift = "crossplane_managed_resource_drift_seconds"
	gvk := account.SubaccountGroupVersionKind
	obj := &account.Subaccount{ObjectMeta: metav1.ObjectMeta{
		Name: "lifecycle", CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Minute)),
		Finalizers: []string{managed.FinalizerName},
	}}
	meta.SetExternalName(obj, "observed-subaccount")
	kube := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(obj).WithStatusSubresource(obj).
		WithInterceptorFuncs(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := c.Get(ctx, key, obj, opts...); err != nil {
				return err
			}
			obj.GetObjectKind().SetGroupVersionKind(gvk) // Match the manager cache's typed Get behavior.
			return nil
		}}).Build()
	upToDate, updates := true, 0
	external := managed.ExternalClientFns{
		ObserveFn: func(_ context.Context, mg resource.Managed) (managed.ExternalObservation, error) {
			mg.SetConditions(xpv2.Available())
			return managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: upToDate}, nil
		},
		UpdateFn: func(context.Context, resource.Managed) (managed.ExternalUpdate, error) {
			updates++
			if updates == 1 {
				return managed.ExternalUpdate{}, errors.New("test update failed")
			}
			return managed.ExternalUpdate{}, nil
		},
		DisconnectFn: func(context.Context) error { return nil },
	}
	r := managed.NewReconciler(&fake.Manager{Scheme: scheme, Client: kube}, resource.ManagedKind(gvk),
		managed.WithMetricRecorder(recorder), managed.WithInitializers(),
		managed.WithReferenceResolver(managed.ReferenceResolverFn(func(context.Context, resource.Managed) error { return nil })),
		managed.WithExternalConnector(managed.ExternalConnectorFn(func(context.Context, resource.Managed) (managed.ExternalClient, error) {
			return external, nil
		})),
	)
	reconcileOnce := func() {
		_, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(obj)})
		require.NoError(t, err)
	}
	reconcileOnce()
	require.NoError(t, kube.Get(t.Context(), client.ObjectKeyFromObject(obj), obj))
	require.Equal(t, corev1.ConditionTrue, obj.GetCondition(xpv2.TypeReady).Status)
	require.Equal(t, corev1.ConditionTrue, obj.GetCondition(xpv2.TypeSynced).Status)
	reconcileOnce() // Another stable observation must not emit a second readiness sample.
	upToDate = false
	reconcileOnce()
	require.Equal(t, 1, updates)
	families := scrapeRuntimeMetrics(t)
	requireManagedTiming(t, families, readiness, gvk.String())
	require.NotContains(t, families, drift)
	reconcileOnce()
	require.Equal(t, 2, updates)
	families = scrapeRuntimeMetrics(t)
	requireManagedTiming(t, families, readiness, gvk.String())
	requireManagedTiming(t, families, drift, gvk.String())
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
