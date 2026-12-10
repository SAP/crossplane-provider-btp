package options

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	tjcontroller "github.com/crossplane/upjet/v2/pkg/controller"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"github.com/sap/crossplane-provider-btp/apis"
	account "github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	controllertest "github.com/sap/crossplane-provider-btp/internal/controller/test"
	"github.com/sap/crossplane-provider-btp/internal/metrics/externaloperation"
	pollmetrics "github.com/sap/crossplane-provider-btp/internal/metrics/pollinterval"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestWithBackoffDisablesPriorityQueue(t *testing.T) {
	co := CrossplaneOptions{}
	if got := co.ForControllerRuntimeWithBackoff().UsePriorityQueue; got == nil || *got != false {
		t.Errorf("CrossplaneOptions: UsePriorityQueue = %v, want %v", got, ptr.To(false))
	}
	uo := UpjetOptions{}
	if got := uo.ForControllerRuntimeWithBackoff().UsePriorityQueue; got == nil || *got != false {
		t.Errorf("UpjetOptions: UsePriorityQueue = %v, want %v", got, ptr.To(false))
	}
}

// newPollReconciler returns a reconciler for an existing resource that
// carries the given poll-interval annotation ("" for none), with --poll=1m.
// setup (optional) mutates the resource on every Get; onStatus (optional)
// sees every status update. The default external client reports the
// resource up to date; extra options may replace it.
func newPollReconciler(ann string, setup func(*fake.LegacyManaged), onStatus func(client.Object), extra []managed.ReconcilerOption) *managed.Reconciler {
	m := &fake.Manager{
		Client: &test.MockClient{
			MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
				if ann != "" {
					obj.SetAnnotations(map[string]string{meta.AnnotationKeyPollInterval: ann})
				}
				if setup != nil {
					setup(obj.(*fake.LegacyManaged))
				}
				return nil
			},
			MockUpdate: test.NewMockUpdateFn(nil),
			MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil, func(obj client.Object) error {
				if onStatus != nil {
					onStatus(obj)
				}
				return nil
			}),
		},
		Scheme: fake.SchemeWith(&fake.LegacyManaged{}),
	}
	opts := append([]managed.ReconcilerOption{
		managed.WithInitializers(),
		managed.WithReferenceResolver(managed.ReferenceResolverFn(func(context.Context, resource.Managed) error { return nil })),
		managed.WithExternalConnector(externalConnector(true)),
		managed.WithFinalizer(resource.FinalizerFns{AddFinalizerFn: func(context.Context, resource.Object) error { return nil }}),
		managed.WithPollInterval(time.Minute),
	}, extra...)
	return managed.NewReconciler(m, resource.ManagedKind(fake.GVK(&fake.LegacyManaged{})), opts...)
}

// externalConnector connects a client whose Observe reports an existing
// resource and whose Update succeeds.
func externalConnector(upToDate bool) managed.ExternalConnector {
	return managed.ExternalConnectorFn(func(context.Context, resource.Managed) (managed.ExternalClient, error) {
		return &managed.ExternalClientFns{
			ObserveFn: func(context.Context, resource.Managed) (managed.ExternalObservation, error) {
				return managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: upToDate}, nil
			},
			UpdateFn: func(context.Context, resource.Managed) (managed.ExternalUpdate, error) {
				return managed.ExternalUpdate{}, nil
			},
			DisconnectFn: func(context.Context) error { return nil },
		}, nil
	})
}

// stableSince marks the resource Ready and Synced as of ago.
func stableSince(ago time.Duration) func(*fake.LegacyManaged) {
	return func(mg *fake.LegacyManaged) {
		ltt := metav1.NewTime(time.Now().Add(-ago))
		r, s := xpv2.Available(), xpv2.ReconcileSuccess()
		r.LastTransitionTime, s.LastTransitionTime = ltt, ltt
		mg.SetConditions(r, s)
	}
}

type optionsStruct struct {
	pollReconcilerOptions func() []managed.ReconcilerOption
	withExternalConnector func(managed.ExternalConnector) managed.ReconcilerOption
}

// optionStructs builds both option structs with --poll=1m.
var optionStructs = map[string]func(pct uint, pollMax, pollMaxAfter time.Duration, recorder *externaloperation.Recorder) optionsStruct{
	"CrossplaneOptions": func(pct uint, pollMax, pollMaxAfter time.Duration, recorder *externaloperation.Recorder) optionsStruct {
		o := CrossplaneOptions{
			Options:              xpcontroller.Options{PollInterval: time.Minute},
			ExternalOperations:   recorder,
			PollJitterPercentage: pct, PollMax: pollMax, PollMaxAfter: pollMaxAfter,
		}
		return optionsStruct{func() []managed.ReconcilerOption { return o.PollReconcilerOptions("Directory") }, func(c managed.ExternalConnector) managed.ReconcilerOption {
			return o.WithExternalConnector("Directory", c)
		}}
	},
	"UpjetOptions": func(pct uint, pollMax, pollMaxAfter time.Duration, recorder *externaloperation.Recorder) optionsStruct {
		o := UpjetOptions{
			Options:              tjcontroller.Options{Options: xpcontroller.Options{PollInterval: time.Minute}},
			ExternalOperations:   recorder,
			PollJitterPercentage: pct, PollMax: pollMax, PollMaxAfter: pollMaxAfter,
		}
		return optionsStruct{func() []managed.ReconcilerOption { return o.PollReconcilerOptions("Directory") }, func(c managed.ExternalConnector) managed.ReconcilerOption {
			return o.WithExternalConnector("Directory", c)
		}}
	},
}

func TestPollReconcilerOptions(t *testing.T) {
	cases := map[string]struct {
		pct     uint
		ann     string
		pollMax time.Duration
		setup   func(*fake.LegacyManaged)
		base    time.Duration // expected effective interval before jitter
	}{
		"NoJitterUsesPoll":              {pct: 0, ann: "", base: time.Minute},
		"NoJitterFloorsShortAnnotation": {pct: 0, ann: "100ms", base: time.Second},
		"NoJitterUsesLongAnnotation":    {pct: 0, ann: "10m", base: 10 * time.Minute},
		"JitterAroundPoll":              {pct: 10, ann: "", base: time.Minute},
		"JitterAroundFlooredAnnotation": {pct: 10, ann: "100ms", base: time.Second},
		"JitterAroundLongAnnotation":    {pct: 10, ann: "10m", base: 10 * time.Minute},
		"StableGrowsToPollMax":          {pct: 0, pollMax: 8 * time.Minute, setup: stableSince(45 * time.Minute), base: 8 * time.Minute},
	}
	const runs = 20
	for sname, build := range optionStructs {
		for name, tc := range cases {
			t.Run(sname+"/"+name, func(t *testing.T) {
				o := build(tc.pct, tc.pollMax, 30*time.Minute, nil)
				r := newPollReconciler(tc.ann, tc.setup, nil, o.pollReconcilerOptions())
				lo := tc.base * time.Duration(100-tc.pct) / 100
				hi := tc.base * time.Duration(100+tc.pct) / 100
				seen := map[time.Duration]bool{}
				for range runs {
					res, err := r.Reconcile(context.Background(), reconcile.Request{})
					if err != nil {
						t.Fatalf("Reconcile() error = %v", err)
					}
					got := res.RequeueAfter
					if got < lo || got > hi {
						t.Fatalf("RequeueAfter = %v, want in [%v, %v]", got, lo, hi)
					}
					seen[got] = true
				}
				// The band contains base, so a band check alone would also pass
				// if the hook were missing or ignored the percentage.
				if tc.pct == 0 && len(seen) != 1 {
					t.Errorf("pct=0: got %d distinct RequeueAfter values, want exactly 1", len(seen))
				}
				if tc.pct > 0 && len(seen) < 2 {
					t.Errorf("pct=%d: all %d RequeueAfter values were identical; jitter not applied", tc.pct, runs)
				}
			})
		}
	}
}

func TestPollIntervalMetricsEndpoint(t *testing.T) {
	reg := prometheus.NewRegistry()
	recorder, err := pollmetrics.NewRecorder(reg)
	require.NoError(t, err)
	xp := CrossplaneOptions{Options: xpcontroller.Options{PollInterval: time.Minute}, PollIntervals: recorder}
	tj := UpjetOptions{Options: tjcontroller.Options{Options: xp.Options}, PollIntervals: recorder}
	scheme := runtime.NewScheme()
	require.NoError(t, apis.AddToScheme(scheme))

	type series struct{ kind, reason string }
	type observation struct {
		count uint64
		delay time.Duration
	}
	want := map[series]observation{
		{"Subaccount", "annotation"}:           {2, time.Second},
		{"ServiceBinding", "default"}:          {1, time.Minute},
		{"SubaccountServiceBroker", "default"}: {1, time.Minute},
	}
	for _, tc := range []struct {
		gvk        schema.GroupVersionKind
		options    func(string) []managed.ReconcilerOption
		annotation string
		series     series
	}{
		{account.SubaccountGroupVersionKind, xp.PollReconcilerOptions, "100ms", series{"Subaccount", "annotation"}},
		{account.ServiceBindingGroupVersionKind, xp.PollReconcilerOptions, "", series{"ServiceBinding", "default"}},
		{account.SubaccountServiceBroker_GroupVersionKind, tj.PollReconcilerOptions, "", series{"SubaccountServiceBroker", "default"}},
	} {
		m := &fake.Manager{
			Scheme: scheme,
			Client: &test.MockClient{
				MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
					if key.Name == "missing" {
						return apierrors.NewNotFound(schema.GroupResource{Group: tc.gvk.Group, Resource: "subaccounts"}, key.Name)
					}
					require.True(t, obj.GetObjectKind().GroupVersionKind().Empty(), "typed object should have blank TypeMeta")
					mg := obj.(resource.Managed)
					mg.SetName(key.Name)
					mg.SetGeneration(1)
					synced := xpv2.ReconcileSuccess()
					synced.ObservedGeneration = 1
					mg.SetConditions(xpv2.Available(), synced)
					if tc.annotation != "" {
						mg.SetAnnotations(map[string]string{meta.AnnotationKeyPollInterval: tc.annotation})
					}
					return nil
				},
				MockUpdate:       test.NewMockUpdateFn(nil),
				MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
			},
		}
		opts := append([]managed.ReconcilerOption{
			managed.WithInitializers(),
			managed.WithReferenceResolver(managed.ReferenceResolverFn(func(context.Context, resource.Managed) error { return nil })),
			managed.WithExternalConnector(externalConnector(true)),
			managed.WithFinalizer(resource.FinalizerFns{AddFinalizerFn: func(context.Context, resource.Object) error { return nil }}),
			managed.WithPollInterval(time.Minute),
		}, tc.options(tc.gvk.Kind)...)
		r := managed.NewReconciler(m, resource.ManagedKind(tc.gvk), opts...)
		for i := range want[tc.series].count {
			res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKey{Name: [2]string{"first", "second"}[i]}})
			require.NoError(t, err)
			require.Equal(t, want[tc.series].delay, res.RequeueAfter)
		}
		if tc.series.kind == "Subaccount" {
			res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKey{Name: "missing"}})
			require.NoError(t, err)
			require.Equal(t, reconcile.Result{}, res)
		}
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
	family := families["provider_btp_poll_interval_seconds"]
	require.NotNil(t, family)
	require.Equal(t, dto.MetricType_HISTOGRAM, family.GetType())
	require.Len(t, family.GetMetric(), len(want))
	for _, metric := range family.GetMetric() {
		labels := make(map[string]string)
		for _, label := range metric.GetLabel() {
			labels[label.GetName()] = label.GetValue()
		}
		require.Len(t, metric.GetLabel(), 2)
		key := series{labels["kind"], labels["reason"]}
		obs, ok := want[key]
		require.True(t, ok, "unexpected or duplicate series: %v", labels)
		delete(want, key)
		h := metric.GetHistogram()
		require.Equal(t, obs.count, h.GetSampleCount())
		require.Equal(t, float64(obs.count)*obs.delay.Seconds(), h.GetSampleSum())
		bounds := []float64{0.1, 0.5, 1, 2, 5, 10, 15, 20, 30, 45, 54, 60, 66, 75, 90, 120, 180, 300, 480, 600, 900, 1800, 3600, math.Inf(1)}
		require.Len(t, h.GetBucket(), len(bounds))
		for i, bucket := range h.GetBucket() {
			require.Equal(t, bounds[i], bucket.GetUpperBound())
			var count uint64
			if bounds[i] >= obs.delay.Seconds() {
				count = obs.count
			}
			require.Equal(t, count, bucket.GetCumulativeCount())
		}
	}
}

// TestWithExternalConnectorPollReset runs a full reconcile that corrects
// drift with Update, so it also proves the refreshed Synced time survives the
// runtime's own ReconcileSuccess marking.
func TestWithExternalConnectorPollReset(t *testing.T) {
	cases := map[string]struct {
		pollMax   time.Duration
		refreshed bool
	}{
		"AdaptivePollOffKeepsSynced":    {pollMax: 0},
		"AdaptivePollOnRefreshesSynced": {pollMax: 8 * time.Minute, refreshed: true},
	}
	for sname, build := range optionStructs {
		for name, tc := range cases {
			t.Run(sname+"/"+name, func(t *testing.T) {
				reg := prometheus.NewRegistry()
				recorder, err := externaloperation.NewRecorder(reg)
				require.NoError(t, err)
				o := build(0, tc.pollMax, 30*time.Minute, recorder)
				var got xpv2.Condition
				onStatus := func(obj client.Object) { got = obj.(*fake.LegacyManaged).GetCondition(xpv2.TypeSynced) }
				extra := append(o.pollReconcilerOptions(), o.withExternalConnector(externalConnector(false)))
				r := newPollReconciler("", stableSince(time.Hour), onStatus, extra)

				start := time.Now().Add(-time.Second)
				if _, err := r.Reconcile(context.Background(), reconcile.Request{}); err != nil {
					t.Fatalf("Reconcile() error = %v", err)
				}
				if got.Reason != xpv2.ReasonReconcileSuccess {
					t.Fatalf("Synced reason = %q, want %q (Update path not taken?)", got.Reason, xpv2.ReasonReconcileSuccess)
				}
				if refreshed := got.LastTransitionTime.After(start); refreshed != tc.refreshed {
					t.Errorf("Synced LTT = %v; refreshed = %v, want %v", got.LastTransitionTime, refreshed, tc.refreshed)
				}
				controllertest.RequireExternalOperations(t, reg,
					controllertest.ExternalOperation{Kind: "Directory", Operation: "connect", Outcome: "success"},
					controllertest.ExternalOperation{Kind: "Directory", Operation: "observe", Outcome: "success"},
					controllertest.ExternalOperation{Kind: "Directory", Operation: "update", Outcome: "success"},
				)
			})
		}
	}
}

func TestCrossplaneExternalConnectorCreateAndDeleteMetrics(t *testing.T) {
	for _, operation := range []string{"create", "delete"} {
		t.Run(operation, func(t *testing.T) {
			deleting := operation == "delete"
			reg := prometheus.NewRegistry()
			recorder, err := externaloperation.NewRecorder(reg)
			require.NoError(t, err)
			o := CrossplaneOptions{ExternalOperations: recorder}
			setup := func(mg *fake.LegacyManaged) {
				if deleting {
					now := metav1.Now()
					mg.SetDeletionTimestamp(&now)
				}
			}
			c := managed.ExternalConnectorFn(func(context.Context, resource.Managed) (managed.ExternalClient, error) {
				return &managed.ExternalClientFns{
					ObserveFn: func(context.Context, resource.Managed) (managed.ExternalObservation, error) {
						return managed.ExternalObservation{ResourceExists: deleting}, nil
					},
					CreateFn: func(context.Context, resource.Managed) (managed.ExternalCreation, error) {
						return managed.ExternalCreation{}, nil
					},
					DeleteFn: func(context.Context, resource.Managed) (managed.ExternalDelete, error) {
						return managed.ExternalDelete{}, nil
					},
					DisconnectFn: func(context.Context) error { return nil },
				}, nil
			})
			r := newPollReconciler("", setup, nil, []managed.ReconcilerOption{o.WithExternalConnector("Directory", c)})
			_, err = r.Reconcile(t.Context(), reconcile.Request{})
			require.NoError(t, err)
			controllertest.RequireExternalOperations(t, reg,
				controllertest.ExternalOperation{Kind: "Directory", Operation: "connect", Outcome: "success"},
				controllertest.ExternalOperation{Kind: "Directory", Operation: "observe", Outcome: "success"},
				controllertest.ExternalOperation{Kind: "Directory", Operation: operation, Outcome: "success"},
			)
		})
	}
}
