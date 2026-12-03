package providerconfig

import (
	"context"

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/ratelimiter"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	internalopts "github.com/sap/crossplane-provider-btp/internal/controller/options"
	"github.com/sap/crossplane-provider-btp/internal/features"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	providerv1alpha1 "github.com/sap/crossplane-provider-btp/apis/v1alpha1"
	"github.com/sap/crossplane-provider-btp/internal/tracking"
)

// LegacyManaged aliases the legacy Crossplane managed resource interface used by the
// provider's existing cluster-scoped APIs.
//
//nolint:staticcheck // Existing cluster-scoped APIs still use legacy ProviderConfig references.
type LegacyManaged = resource.LegacyManaged

// LegacyTracker tracks usage of a ProviderConfig by a LegacyManaged resource.
type LegacyTracker interface {
	Track(ctx context.Context, mg LegacyManaged) error
}

type ConnectorFn func(
	kube client.Client,
	usage LegacyTracker,
	resourcetracker tracking.ReferenceResolverTracker,
) managed.ExternalConnector

// DefaultSetup supports the creation of a controller for a given managed resource type. Accepts any type that implements the ConnectorFn signature.
// DEPRECATED: use DefaultSetupWithoutDefaultInitializer instead to not have the external-name default initializer added automatically (new external-name handling requires external-name to be empty not defaulted on create).
func DefaultSetup(mgr ctrl.Manager, o internalopts.CrossplaneOptions, object client.Object, kind string, gvk schema.GroupVersionKind, connectorFn ConnectorFn) error {
	name := managed.ControllerName(kind)

	referenceTracker := tracking.NewDefaultReferenceResolverTracker(
		mgr.GetClient(),
	)
	usageTracker :=
		resource.NewLegacyProviderConfigUsageTracker(
			mgr.GetClient(),
			&providerv1alpha1.ProviderConfigUsage{},
		)

	opts := []managed.ReconcilerOption{
		o.WithExternalConnector(gvk.Kind, connectorFn(mgr.GetClient(), usageTracker, referenceTracker)),
		managed.WithLogger(o.Logger.WithValues("controller", name)),
		managed.WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name))), //nolint:staticcheck // NewAPIRecorder requires the legacy event recorder type.
		managed.WithPollInterval(o.PollInterval),
		enableBetaManagementPolicies(o.Features.Enabled(features.EnableBetaManagementPolicies)),
	}
	if o.ReconcileTimeout > 0 {
		opts = append(opts, managed.WithTimeout(o.ReconcileTimeout))
	}
	opts = append(opts, o.PollReconcilerOptions(gvk.Kind)...)

	r := managed.NewReconciler(mgr, resource.ManagedKind(gvk), opts...)

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		WithOptions(o.ForControllerRuntimeWithBackoff()).
		For(object).
		WithEventFilter(resource.DesiredStateChanged()).
		Complete(ratelimiter.NewReconciler(name, r, o.ManagedRateLimiter(name)))
}

// DefaultSetupWithoutDefaultInitializer works like DefaultSetup but without DefaultInitializer (to adhere to new external-name handling). It supports the creation of a controller for a given managed resource type. Accepts any type that implements the ConnectorFn signature.
func DefaultSetupWithoutDefaultInitializer(mgr ctrl.Manager, o internalopts.CrossplaneOptions, object client.Object, kind string, gvk schema.GroupVersionKind, connectorFn ConnectorFn, extraOpts ...managed.ReconcilerOption) error {
	name := managed.ControllerName(kind)

	referenceTracker := tracking.NewDefaultReferenceResolverTracker(
		mgr.GetClient(),
	)
	usageTracker :=
		resource.NewLegacyProviderConfigUsageTracker(
			mgr.GetClient(),
			&providerv1alpha1.ProviderConfigUsage{},
		)

	opts := []managed.ReconcilerOption{
		o.WithExternalConnector(gvk.Kind, connectorFn(mgr.GetClient(), usageTracker, referenceTracker)),
		managed.WithLogger(o.Logger.WithValues("controller", name)),
		managed.WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name))), //nolint:staticcheck // NewAPIRecorder requires the legacy event recorder type.
		managed.WithPollInterval(o.PollInterval),
		managed.WithInitializers(), // No default initializer
		enableBetaManagementPolicies(o.Features.Enabled(features.EnableBetaManagementPolicies)),
	}
	if o.ReconcileTimeout > 0 {
		opts = append(opts, managed.WithTimeout(o.ReconcileTimeout))
	}
	opts = append(opts, o.PollReconcilerOptions(gvk.Kind)...)
	opts = append(opts, extraOpts...)

	r := managed.NewReconciler(mgr, resource.ManagedKind(gvk), opts...)

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		WithOptions(o.ForControllerRuntimeWithBackoff()).
		For(object).
		WithEventFilter(resource.DesiredStateChanged()).
		Complete(ratelimiter.NewReconciler(name, r, o.ManagedRateLimiter(name)))
}

func enableBetaManagementPolicies(enable bool) managed.ReconcilerOption {
	return func(r *managed.Reconciler) {
		if enable {
			managed.WithManagementPolicies()(r)
		}
	}
}
