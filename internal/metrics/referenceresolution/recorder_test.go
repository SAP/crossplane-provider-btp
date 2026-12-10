package referenceresolution

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	alpha "github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	beta "github.com/sap/crossplane-provider-btp/apis/account/v1beta1"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestRecorderWrap(t *testing.T) {
	sentinel := errors.New("resolver failure")
	for kind, mg := range map[string]resource.Managed{
		beta.ServiceManagerKind:  &beta.ServiceManager{},
		beta.CloudManagementKind: &beta.CloudManagement{},
	} {
		t.Run(kind, func(t *testing.T) {
			for _, tc := range []struct {
				outcome string
				delay   time.Duration
				err     error
			}{
				{outcome: "success", delay: 25 * time.Millisecond},
				{outcome: "error", delay: 250 * time.Millisecond, err: fmt.Errorf("lookup: %w", sentinel)},
			} {
				t.Run(tc.outcome, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						reg := prometheus.NewRegistry()
						r, err := NewRecorder(reg)
						require.NoError(t, err)
						_, err = NewRecorder(reg)
						var duplicate prometheus.AlreadyRegisteredError
						require.ErrorAs(t, err, &duplicate)
						require.ErrorContains(t, err, metricName)

						ctx := t.Context()
						calls := 0
						wrapped := r.Wrap(kind, managed.ReferenceResolverFn(func(gotCtx context.Context, gotMG resource.Managed) error {
							calls++
							require.True(t, ctx == gotCtx, "resolver must receive the original context")
							require.Same(t, mg, gotMG)
							time.Sleep(tc.delay)
							return tc.err
						}))
						require.Empty(t, resolverHistograms(t, reg, kind))
						require.True(t, tc.err == wrapped.ResolveReferences(ctx, mg), "wrapper must return the original error")
						require.Equal(t, 1, calls)
						histograms := resolverHistograms(t, reg, kind)
						require.Len(t, histograms, 1)
						hist := histograms[tc.outcome]
						require.EqualValues(t, 1, hist.GetSampleCount())
						require.Equal(t, tc.delay.Seconds(), hist.GetSampleSum())
						foundBoundary := false
						for _, bucket := range hist.GetBucket() {
							var count uint64
							if bucket.GetUpperBound() >= tc.delay.Seconds() {
								count = 1
							}
							foundBoundary = foundBoundary || bucket.GetUpperBound() == tc.delay.Seconds()
							require.Equal(t, count, bucket.GetCumulativeCount())
						}
						require.True(t, foundBoundary, "expected a bucket at %s", tc.delay)
					})
				})
			}
		})
	}
}

func TestRecorderWithAPISimpleReferenceResolver(t *testing.T) {
	const guid, secret, namespace = "resolved-guid", "sm-secret", "test-ns"
	const subName, smName = "subaccount", "service-manager"
	sub := &alpha.Subaccount{ObjectMeta: metav1.ObjectMeta{Name: subName}}
	sub.Status.AtProvider.SubaccountGuid = ptr.To(guid)
	sm := &alpha.ServiceManager{ObjectMeta: metav1.ObjectMeta{Name: smName}}
	sm.Spec.WriteConnectionSecretToReference = &xpv2.SecretReference{Name: secret, Namespace: namespace}

	serviceManager := &beta.ServiceManager{ObjectMeta: metav1.ObjectMeta{Name: "test-resource"}}
	serviceManager.Spec.ForProvider.SubaccountRef = &xpv2.Reference{Name: subName}
	cloudManagement := &beta.CloudManagement{ObjectMeta: metav1.ObjectMeta{Name: "test-resource"}}
	cloudManagement.Spec.ForProvider.SubaccountRef = &xpv2.Reference{Name: subName}
	cloudManagement.Spec.ForProvider.ServiceManagerRef = &xpv2.Reference{Name: smName}

	for _, tc := range []struct {
		kind           string
		object         resource.Managed
		available      []client.Object
		missing        client.Object
		failedField    string
		partialValues  []string
		resolvedValues []string
		resolvedPatch  string
	}{
		{
			kind: beta.ServiceManagerKind, object: serviceManager, missing: sub,
			failedField: "SubaccountGuid", partialValues: []string{""}, resolvedValues: []string{guid},
			resolvedPatch: `{"spec":{"forProvider":{"subaccountGuid":"resolved-guid"}}}`,
		},
		{
			kind: beta.CloudManagementKind, object: cloudManagement, available: []client.Object{sub}, missing: sm,
			failedField: "ServiceManagerSecret", partialValues: []string{guid, "", ""}, resolvedValues: []string{guid, secret, namespace},
			resolvedPatch: `{"spec":{"forProvider":{"subaccountGuid":"resolved-guid","serviceManagerSecret":"sm-secret","serviceManagerSecretNamespace":"test-ns"}}}`,
		},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			reg := prometheus.NewRegistry()
			r, err := NewRecorder(reg)
			require.NoError(t, err)
			scheme := runtime.NewScheme()
			require.NoError(t, alpha.AddToScheme(scheme))
			require.NoError(t, beta.AddToScheme(scheme))
			patchFailure := errors.New("forced apply failure")
			var patches, lookups int
			var failPatch bool
			ctx := t.Context()
			kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.object).WithObjects(tc.available...).WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if key == client.ObjectKeyFromObject(tc.missing) {
						lookups++
					}
					return c.Get(ctx, key, obj, opts...)
				},
				Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					patches++
					require.Equal(t, types.ApplyPatchType, patch.Type())
					o := (&client.PatchOptions{}).ApplyOptions(opts)
					require.Equal(t, "managed.crossplane.io/api-simple-reference-resolver", o.FieldManager)
					require.NotNil(t, o.Force)
					require.True(t, *o.Force)
					data, err := patch.Data(obj)
					require.NoError(t, err)
					require.JSONEq(t, tc.resolvedPatch, string(data))
					if failPatch {
						return patchFailure
					}
					// The fake's SSA tracker requires a Kind in the patch. Model
					// persistence of the validated field changes, not SSA ownership.
					return c.Patch(ctx, obj, client.RawPatch(types.MergePatchType, data))
				},
			}).Build()
			resolver := r.Wrap(tc.kind, managed.NewAPISimpleReferenceResolver(kube))
			get := func() resource.Managed {
				obj := tc.object.DeepCopyObject().(resource.Managed)
				require.NoError(t, kube.Get(ctx, client.ObjectKeyFromObject(tc.object), obj))
				return obj
			}
			assertCounts := func(want map[string]uint64) {
				counts := map[string]uint64{}
				for outcome, hist := range resolverHistograms(t, reg, tc.kind) {
					counts[outcome] = hist.GetSampleCount()
				}
				require.Equal(t, want, counts)
			}

			obj := get()
			err = resolver.ResolveReferences(ctx, obj)
			require.ErrorContains(t, err, tc.failedField)
			require.True(t, apierrors.IsNotFound(err), "expected a missing dependency: %v", err)
			require.Equal(t, 1, lookups)
			require.Zero(t, patches)
			require.Equal(t, tc.partialValues, resolvedValues(obj))
			unresolved := resolvedValues(tc.object)
			require.Equal(t, unresolved, resolvedValues(get()))
			assertCounts(map[string]uint64{"error": 1})

			require.NoError(t, kube.Create(ctx, tc.missing.DeepCopyObject().(client.Object)))
			failPatch = true
			err = resolver.ResolveReferences(ctx, get())
			require.ErrorIs(t, err, patchFailure)
			require.ErrorContains(t, err, "cannot patch the managed resource via server-side apply")
			require.Equal(t, 1, patches)
			require.Equal(t, unresolved, resolvedValues(get()))
			assertCounts(map[string]uint64{"error": 2})

			failPatch = false
			obj = get()
			require.NoError(t, resolver.ResolveReferences(ctx, obj))
			require.Equal(t, 2, patches)
			require.Equal(t, tc.resolvedValues, resolvedValues(obj))
			require.Equal(t, tc.resolvedValues, resolvedValues(get()))
			assertCounts(map[string]uint64{"error": 2, "success": 1})

			previousLookups := lookups
			require.NoError(t, resolver.ResolveReferences(ctx, get()))
			require.Equal(t, previousLookups, lookups)
			require.Equal(t, 2, patches)
			assertCounts(map[string]uint64{"error": 2, "success": 2})
		})
	}
}

func resolvedValues(mg resource.Managed) []string {
	switch obj := mg.(type) {
	case *beta.ServiceManager:
		return []string{obj.Spec.ForProvider.SubaccountGuid}
	case *beta.CloudManagement:
		p := obj.Spec.ForProvider
		return []string{p.SubaccountGuid, p.ServiceManagerSecret, p.ServiceManagerSecretNamespace}
	default:
		panic(fmt.Sprintf("unexpected resource %T", mg))
	}
}

func resolverHistograms(t *testing.T, reg *prometheus.Registry, kind string) map[string]*dto.Histogram {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	histograms := map[string]*dto.Histogram{}
	for _, family := range families {
		require.Equal(t, metricName, family.GetName())
		require.Equal(t, dto.MetricType_HISTOGRAM, family.GetType())
		for _, sample := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range sample.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			outcome := labels["outcome"]
			require.Contains(t, []string{"success", "error"}, outcome)
			require.Equal(t, map[string]string{"kind": kind, "outcome": outcome}, labels)
			require.NotContains(t, histograms, outcome)
			histograms[outcome] = sample.GetHistogram()
		}
	}
	return histograms
}
