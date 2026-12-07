package servicebinding

import (
	"context"
	"fmt"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv1 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/pkg/errors"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	kubeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	providerv1alpha1 "github.com/sap/crossplane-provider-btp/apis/v1alpha1"
	"github.com/sap/crossplane-provider-btp/internal"
	servicebindingclient "github.com/sap/crossplane-provider-btp/internal/clients/account/servicebinding"
	smClient "github.com/sap/crossplane-provider-btp/internal/clients/servicemanager"
	tfClient "github.com/sap/crossplane-provider-btp/internal/clients/tfclient"
	"github.com/sap/crossplane-provider-btp/internal/controller/providerconfig"
	"github.com/sap/crossplane-provider-btp/internal/reconcilerutil"
	"github.com/sap/crossplane-provider-btp/internal/recovery"
	"github.com/sap/crossplane-provider-btp/internal/tracking"
)

const (
	errNotServiceBinding    = "managed resource is not a ServiceBinding custom resource"
	errCreateBinding        = "cannot create servicebinding"
	errUpdateStatus         = "cannot update status"
	errGetBinding           = "cannot get servicebinding"
	errDeleteDueKeys        = "cannot delete due retired keys"
	errDeleteRetiredKeys    = "cannot delete retired keys"
	errDeleteServiceBinding = "cannot delete servicebinding"
	errFlattenSecret        = "cannot flatten secret"
	errDestroyBinding       = "cannot destroy servicebinding"
	errVerifyBinding        = "cannot verify servicebinding deletion"
	errCommitName           = "cannot persist pending servicebinding name"
	errRemoveAnnotation     = "cannot remove annotation"
)

// Event reasons for force-revocation requests.
const (
	reasonRetiredCredentialsRevoked event.Reason = "RetiredCredentialsRevoked"
	reasonNothingToRevoke           event.Reason = "NothingToRevoke"
	reasonForceRevocationIgnored    event.Reason = "ForceRevocationIgnored"
	reasonForceRotationIgnored      event.Reason = "ForceRotationIgnored"
	reasonForceRevocationBlocked    event.Reason = "ForceRevocationBlocked"
)

const iso8601Date = "2006-01-02T15:04:05Z0700"

var newTfConnectorFn = func(kube kubeclient.Client) servicebindingclient.TfConnector {
	return tfClient.NewInternalTfConnector(
		kube,
		"btp_subaccount_service_binding",
		v1alpha1.SubaccountServiceBinding_GroupVersionKind,
		false,
		nil,
	)
}

// ServiceBindingClientFactory creates ServiceBindingClient instances
type ServiceBindingClientFactory interface {
	CreateClient(ctx context.Context, cr *v1alpha1.ServiceBinding, targetName string, targetExternalName string) (servicebindingclient.ServiceBindingClientInterface, error)
}

// DefaultServiceBindingClientFactory is the production implementation
type DefaultServiceBindingClientFactory struct {
	kube        kubeclient.Client
	tfConnector servicebindingclient.TfConnector
}

func (f *DefaultServiceBindingClientFactory) CreateClient(ctx context.Context, cr *v1alpha1.ServiceBinding, targetName string, targetExternalName string) (servicebindingclient.ServiceBindingClientInterface, error) {
	client, err := servicebindingclient.NewServiceBindingClient(ctx, f.kube, f.tfConnector, cr, targetName, targetExternalName)
	if err != nil {
		return nil, err
	}
	return client, nil
}

func newServiceBindingClientFactory(kube kubeclient.Client, tfConnector servicebindingclient.TfConnector) ServiceBindingClientFactory {
	return &DefaultServiceBindingClientFactory{
		kube:        kube,
		tfConnector: tfConnector,
	}
}

var newSBKeyRotatorFn = func(bindingDeleter servicebindingclient.BindingDeleter) servicebindingclient.KeyRotator {
	return servicebindingclient.NewSBKeyRotator(bindingDeleter)
}

type connector struct {
	kube              kubeclient.Client
	usage             providerconfig.LegacyTracker
	resourcetracker   tracking.ReferenceResolverTracker
	clientFactory     ServiceBindingClientFactory
	newSBKeyRotatorFn func(servicebindingclient.BindingDeleter) servicebindingclient.KeyRotator

	// newAdminLookuperFn builds a SemanticLookuper backed by the subaccount-admin
	// SM binding (via the accounts-service), returning a cleanup func.
	newAdminLookuperFn func(ctx context.Context, cr *v1alpha1.ServiceBinding) (smClient.SemanticLookuper, func(), error)
	// recorder emits Kubernetes events for the heal path. May be nil.
	recorder event.Recorder
}

func (c *connector) Connect(ctx context.Context, mg resource.Managed) (managed.ExternalClient, error) {
	cr, ok := mg.(*v1alpha1.ServiceBinding)
	if !ok {
		return nil, errors.New(errNotServiceBinding)
	}

	// Track resource references for dependency management
	if err := c.resourcetracker.Track(ctx, cr); err != nil {
		return nil, errors.Wrap(err, "cannot track resource references")
	}

	var targetName string
	if cr.Status.AtProvider.Name != "" {
		targetName = cr.Status.AtProvider.Name
	} else {
		targetName = cr.Spec.ForProvider.Name
	}

	client, err := c.clientFactory.CreateClient(ctx, cr, targetName, meta.GetExternalName(cr))
	if err != nil {
		return nil, errors.Wrap(err, "cannot create client")
	}

	ext := &external{
		kube:          c.kube,
		clientFactory: c.clientFactory,
		tracker:       c.resourcetracker,
		client:        client,
		recorder:      c.recorder,
		nameGenerator: servicebindingclient.GenerateRandomName,
	}

	ext.keyRotator = c.newSBKeyRotatorFn(ext)
	ext.newAdminLookuperFn = c.newAdminLookuperFn

	return ext, nil
}

type external struct {
	kube          kubeclient.Client
	keyRotator    servicebindingclient.KeyRotator
	client        servicebindingclient.ServiceBindingClientInterface
	clientFactory ServiceBindingClientFactory
	tracker       tracking.ReferenceResolverTracker

	// newAdminLookuperFn builds the subaccount-admin-backed SemanticLookuper.
	newAdminLookuperFn func(ctx context.Context, cr *v1alpha1.ServiceBinding) (smClient.SemanticLookuper, func(), error)
	// recorder emits Kubernetes events for the heal path. May be nil.
	recorder event.Recorder
	// nameGenerator produces the BTP binding name for a fresh rotation
	// generation. Injected so tests can make the suffix deterministic; defaults
	// to servicebindingclient.GenerateRandomName in Connect.
	nameGenerator func(base string) string
}

// Disconnect is a no-op for the external client to close its connection.
// Since we dont need this, we only have it to fullfil the interface.
func (c *external) Disconnect(ctx context.Context) error {
	return nil
}

func (e *external) Observe(ctx context.Context, mg resource.Managed) (managed.ExternalObservation, error) {
	cr, ok := mg.(*v1alpha1.ServiceBinding)
	if !ok {
		return managed.ExternalObservation{}, errors.New(errNotServiceBinding)
	}

	// ADR(external-name): reject a non-UUID external-name before it reaches upjet
	// as the TF id. "" (create) and external-name == cr.Name (legacy external name)
	// are skipped as they are handled by the recovery / heal paths.
	//
	// Skip while deleting: an Observe error returns before Delete runs, so a bad
	// external-name would leave the finalizer stuck. The heal path below covers delete.
	externalName := meta.GetExternalName(cr)
	adopting := externalName != "" && externalName != cr.Name
	if cr.GetDeletionTimestamp().IsZero() && adopting && !internal.IsValidUUID(externalName) {
		return managed.ExternalObservation{},
			errors.New("external-name is not a valid UUID. Set it to the ServiceBinding GUID to adopt an existing binding, or remove the annotation to create a new one")
	}

	observation, tfResource, err := e.client.Observe(ctx)
	if err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errGetBinding)
	}

	// Extract and update data from TF resource if available and up-to-date
	if !observation.ResourceExists {
		// Recovery: binding not found in BTP but with a fallback external-name.
		// Semantic lookup + ownership check; also covers the delete leg (heal
		// here so the next reconcile's Delete targets the real binding).
		if recovery.IsFallbackExternalName(cr.Name, meta.GetExternalName(cr)) {
			if healErr := e.healExternalName(ctx, cr); healErr != nil {
				return managed.ExternalObservation{}, healErr
			}
		}
		return observation, nil
	}

	if observation.ResourceUpToDate && tfResource != nil {
		if err := reconcilerutil.UpdateStatusWithRetry(ctx, e.kube, cr, 3, func(cr *v1alpha1.ServiceBinding) error {
			return e.updateServiceBindingFromTfResource(cr, tfResource)
		}); err != nil {
			return managed.ExternalObservation{}, errors.Wrap(err, errUpdateStatus)
		}
	}

	observation.ConnectionDetails, err = processConnectionDetails(cr, observation.ConnectionDetails)
	if err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errFlattenSecret)
	}

	if cr.Spec.SecretFormat == SecretFormatSAPKubernetes && observation.ConnectionDetails != nil {
		observation.ConnectionDetails, err = e.enrichWithSAPMetadata(ctx, cr, observation.ConnectionDetails)
		if err != nil {
			return managed.ExternalObservation{}, errors.Wrap(err, "cannot enrich connection details")
		}
	}

	tfUpToDate := observation.ResourceUpToDate
	observation.ResourceUpToDate = e.upToDate(cr, tfUpToDate)

	if cr.GetDeletionTimestamp().IsZero() {
		e.warnRevocationState(cr)
	}

	// Validate rotation settings and set status condition
	e.keyRotator.ValidateRotationSettings(cr)

	// Retire binding conditionally
	if !e.keyRotator.NeedRetirement(cr) {
		if !cr.GetDeletionTimestamp().IsZero() {
			return managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: true}, nil
		}
		return observation, nil
	}

	if err := reconcilerutil.UpdateStatusWithRetry(ctx, e.kube, cr, 5, func(cr *v1alpha1.ServiceBinding) error {
		e.keyRotator.RetireBinding(cr)
		return nil
	}); err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errUpdateStatus)
	}

	if !cr.GetDeletionTimestamp().IsZero() {
		return managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: true}, nil
	}
	// cr holds the written object: on a conflict UpdateStatusWithRetry
	// re-fetched it, and a trigger removed meanwhile retires nothing.
	if !servicebindingclient.RetirementPending(cr) {
		observation.ResourceUpToDate = e.upToDate(cr, tfUpToDate)
		return observation, nil
	}
	return managed.ExternalObservation{ResourceExists: false}, nil
}

// upToDate combines Terraform's up-to-date result with the key rotation state:
// expired retired keys and pending revocation work make cr not up to date.
func (e *external) upToDate(cr *v1alpha1.ServiceBinding, tfUpToDate bool) bool {
	return tfUpToDate && !e.keyRotator.HasExpiredKeys(cr) &&
		!servicebindingclient.RevocationPending(cr) &&
		(!servicebindingclient.RevocationAloneRequested(cr) || servicebindingclient.RetirementPending(cr))
}

// warnRevocationState raises Warning events for force-revocation and
// force-rotation requests that are ignored or blocked by the management
// policies.
func (e *external) warnRevocationState(cr *v1alpha1.ServiceBinding) {
	revocation := servicebindingclient.RevocationRequested(cr)
	if metav1.HasAnnotation(cr.ObjectMeta, servicebindingclient.ForceRevocationKey) && !revocation {
		e.emit(cr, event.Warning(reasonForceRevocationIgnored, errors.Errorf(
			"annotation %s is not a true value; use \"true\". No revocation requested", servicebindingclient.ForceRevocationKey)))
	}
	if revocation && metav1.HasAnnotation(cr.ObjectMeta, servicebindingclient.ForceRotationKey) &&
		!servicebindingclient.AnnotationRequests(cr, servicebindingclient.ForceRotationKey) {
		e.emit(cr, event.Warning(reasonForceRotationIgnored, errors.Errorf(
			"annotation %s is not a true value; no forced rotation while %s is requested. "+
				"To also replace the active binding, set it to \"true\"; otherwise remove it: "+
				"if spec.rotation is set, the annotation on its own still triggers a rotation",
			servicebindingclient.ForceRotationKey, servicebindingclient.ForceRevocationKey)))
	}
	var missing []xpv1.ManagementAction
	if (revocation || servicebindingclient.RevocationPending(cr)) && !servicebindingclient.PolicyAllows(cr, xpv1.ManagementActionUpdate) {
		missing = append(missing, xpv1.ManagementActionUpdate)
	}
	if revocation && servicebindingclient.ForceRotationRequested(cr) && !servicebindingclient.PolicyAllows(cr, xpv1.ManagementActionCreate) {
		missing = append(missing, xpv1.ManagementActionCreate)
	}
	if len(missing) > 0 {
		e.emit(cr, event.Warning(reasonForceRevocationBlocked, errors.Errorf(
			"annotation %s: revocation is blocked, management policies miss %v", servicebindingclient.ForceRevocationKey, missing)))
	}
}

func (e *external) Create(ctx context.Context, mg resource.Managed) (managed.ExternalCreation, error) {
	cr, ok := mg.(*v1alpha1.ServiceBinding)
	if !ok {
		return managed.ExternalCreation{}, errors.New(errNotServiceBinding)
	}

	cr.SetConditions(xpv1.Creating())

	// Resolve the BTP binding name for this Create attempt and persist it durably.
	// commitCreateName also performs the lookup-before-create: if a binding under the
	// committed name already exists and is ours, it is adopted and adopted=true is
	// returned so we skip the create entirely.
	name, adopted, err := e.commitCreateName(ctx, cr)
	if err != nil {
		return managed.ExternalCreation{}, errors.Wrap(err, errCreateBinding)
	}
	if adopted {
		// external-name is set and persisted; nothing was created this turn.
		return managed.ExternalCreation{}, nil
	}

	client, err := e.clientFactory.CreateClient(ctx, cr, name, name)
	if err != nil {
		return managed.ExternalCreation{}, errors.Wrap(err, errCreateBinding)
	}

	e.client = client

	externalName, creation, err := client.Create(ctx)
	if err != nil {
		return managed.ExternalCreation{}, errors.Wrap(err, errCreateBinding)
	}

	// Persist via a MergeFrom patch rather than Update: the patch can't 409 on a
	// stale resourceVersion, which would otherwise fail Create() and deadlock the
	// resource with "cannot determine creation result".
	base := cr.DeepCopy()
	previousExternalName := meta.GetExternalName(cr)
	meta.SetExternalName(cr, externalName)
	// Clear the pending-name and force-rotation markers atomically with
	// persisting external-name: once external-name is durable the create result
	// is recorded, so the next reconcile must NOT regenerate a name.
	meta.RemoveAnnotations(cr, servicebindingclient.ForceRotationKey, servicebindingclient.PendingBindingNameKey)
	if err := e.kube.Patch(ctx, cr, kubeclient.MergeFrom(base)); err != nil {
		return managed.ExternalCreation{}, errors.Wrap(err, errCreateBinding)
	}
	if err := e.recordActiveBinding(ctx, cr, previousExternalName); err != nil {
		return managed.ExternalCreation{}, err
	}

	creation.ConnectionDetails, err = processConnectionDetails(cr, creation.ConnectionDetails)
	if err != nil {
		return managed.ExternalCreation{}, errors.Wrap(err, errFlattenSecret)
	}

	if cr.Spec.SecretFormat == SecretFormatSAPKubernetes && creation.ConnectionDetails != nil {
		creation.ConnectionDetails, err = e.enrichWithSAPMetadata(ctx, cr, creation.ConnectionDetails)
		if err != nil {
			return managed.ExternalCreation{}, errors.Wrap(err, "cannot enrich connection details")
		}
	}

	return creation, nil
}

// commitCreateName decides the BTP binding name for the current Create attempt
// and makes that decision durable and idempotent across retries.
//
// It returns (name, adopted, err):
//   - adopted=true means an existing binding under the committed name was found
//     to be ours and its GUID has been set as external-name and persisted; the
//     caller must NOT create anything.
//   - adopted=false means the caller should create a binding named `name`.
//
// Flow:
//  1. Non-rotated bindings use the stable spec name directly — no random suffix,
//     nothing to commit, and no lookup needed (a name collision there is the
//     user's own doing, not a rotation artifact).
//  2. Rotated bindings reuse the name previously committed to the
//     PendingBindingNameKey annotation if present; otherwise a fresh name is
//     generated and persisted BEFORE any external call. Persisting first guarantees a
//     retried Create reuses the same name.
//  3. The name is persisted to status.atProvider.name, the durable record
//     Connect and the key rotator read after create.
//  4. With a committed name in hand, a lookup-before-create adopts an existing
//     owned binding of that name (the previous attempt succeeded but lost its
//     result). Lookup errors are propagated so we retry rather than risk a
//     duplicate create.
func (e *external) commitCreateName(ctx context.Context, cr *v1alpha1.ServiceBinding) (string, bool, error) {
	rotation := e.isRotationEnabled(cr)
	name := cr.Spec.ForProvider.Name
	if rotation {
		name = cr.GetAnnotations()[servicebindingclient.PendingBindingNameKey]
	}
	if rotation && name == "" {
		name = e.generateName(cr)
		meta.AddAnnotations(cr, map[string]string{servicebindingclient.PendingBindingNameKey: name})
		// Persist the committed name before creating anything in external system. Failing can return error since no leak happen.
		if err := e.kube.Update(ctx, cr); err != nil {
			return "", false, errors.Wrap(err, errCommitName)
		}
	}

	// Persist the name to status.atProvider.name. For a rotated binding the
	// adoption branch below clears the annotation, so status is the only durable
	// record left for Connect and the key rotator; a plain binding may follow a
	// suffixed one left behind without spec.rotation. Written here, one reconcile
	// before Observe would write it.
	if err := reconcilerutil.UpdateStatusWithRetry(ctx, e.kube, cr, 3, func(cr *v1alpha1.ServiceBinding) error {
		cr.Status.AtProvider.Name = name
		return nil
	}); err != nil {
		return "", false, errors.Wrap(err, errUpdateStatus)
	}
	if !rotation {
		return name, false, nil
	}

	// The committed pending name carries a random suffix we generated and
	// persisted (step 2) before any external call, so a binding found under it
	// is necessarily one of our own prior Create attempts — the name itself is
	// the ownership proof. Pass nameIsOwnershipProof=true so adoption does not
	// hinge on IsOwnedByCR's time window: crossplane-runtime refreshes
	// external-create-pending before every Create, and a retry landing more than
	// ownershipClockSkew after the crashed attempt would push that attempt's own
	// binding below the refreshed window, causing a duplicate create under the
	// committed name.
	guid, found, err := e.lookupOwnedBinding(ctx, cr, name, true)
	if err != nil {
		return "", false, err
	}
	if !found {
		return name, false, nil
	}

	// Adopt the binding a prior attempt already created under this name.
	previousExternalName := meta.GetExternalName(cr)
	meta.SetExternalName(cr, guid)
	meta.RemoveAnnotations(cr, servicebindingclient.ForceRotationKey, servicebindingclient.PendingBindingNameKey)
	if err := e.kube.Update(ctx, cr); err != nil {
		return "", false, errors.Wrap(err, errCreateBinding)
	}
	if err := e.recordActiveBinding(ctx, cr, previousExternalName); err != nil {
		return "", false, err
	}
	log.FromContext(ctx).Info("adopted service binding created by a prior lost Create attempt", "guid", guid, "name", name)
	e.emit(cr, event.Normal(event.Reason(recovery.EventReasonRecovered),
		fmt.Sprintf("Adopted service binding %s created by a prior Create attempt (name=%s)", guid, name)))
	return name, true, nil
}

// recordActiveBinding records the binding that just became active (the
// external-name) in status: its ID and createdDate, and restarts the overlap
// of the binding it replaced (previousExternalName) by resetting that retired
// key's retiredDate to now. A key marked for revocation keeps its date; it is
// deleted on the next Update anyway. Create needs its own status write because
// the runtime reverts in-memory status changes made during Create.
func (e *external) recordActiveBinding(ctx context.Context, cr *v1alpha1.ServiceBinding, previousExternalName string) error {
	if err := reconcilerutil.UpdateStatusWithRetry(ctx, e.kube, cr, 3, func(cr *v1alpha1.ServiceBinding) error {
		now := metav1.Now()
		cr.Status.AtProvider.ID = meta.GetExternalName(cr)
		cr.Status.AtProvider.CreatedDate = &now
		for _, key := range cr.Status.RetiredKeys {
			if key.ID == previousExternalName && key.RevocationRequestedAt == nil {
				key.RetiredDate = now
			}
		}
		return nil
	}); err != nil {
		return errors.Wrap(err, errUpdateStatus)
	}
	return nil
}

// Update deletes retired bindings that are due. A force-revocation request is
// accepted first: every retired binding is marked and the marks are persisted
// before the annotation is removed, so the request survives a failed deletion.
func (e *external) Update(ctx context.Context, mg resource.Managed) (managed.ExternalUpdate, error) {
	cr, ok := mg.(*v1alpha1.ServiceBinding)
	if !ok {
		return managed.ExternalUpdate{}, errors.New(errNotServiceBinding)
	}

	if servicebindingclient.RevocationAloneRequested(cr) {
		if err := e.acceptRevocation(ctx, cr); err != nil {
			return managed.ExternalUpdate{}, err
		}
	}

	markedBefore := servicebindingclient.MarkedKeyIDs(cr)

	// Clean up expired keys if there are any retired keys
	newRetiredKeys, deleteErr := e.keyRotator.DeleteDueKeys(ctx, cr)

	// store the result in the status even if errors are returned,
	// to remove keys for those where deletion was successfull
	if err := reconcilerutil.UpdateStatusWithRetry(ctx, e.kube, cr, 3, func(cr *v1alpha1.ServiceBinding) error {
		cr.Status.RetiredKeys = newRetiredKeys
		return nil
	}); err != nil {
		return managed.ExternalUpdate{}, errors.Wrap(err, errUpdateStatus)
	}
	if len(markedBefore) > 0 && len(servicebindingclient.MarkedKeyIDs(cr)) == 0 {
		e.emit(cr, event.Normal(reasonRetiredCredentialsRevoked,
			fmt.Sprintf("revoked retired service bindings %v", markedBefore)))
	}
	if deleteErr != nil {
		return managed.ExternalUpdate{}, errors.Wrap(deleteErr, errDeleteDueKeys)
	}

	return managed.ExternalUpdate{}, nil
}

// acceptRevocation marks every retired binding for revocation, persists the
// marks and then removes the force-revocation annotation.
func (e *external) acceptRevocation(ctx context.Context, cr *v1alpha1.ServiceBinding) error {
	// Mark inside the mutate func: on a conflict it runs again on the
	// re-fetched object, which may no longer carry the request.
	accepted := false
	if err := reconcilerutil.UpdateStatusWithRetry(ctx, e.kube, cr, 3, func(cr *v1alpha1.ServiceBinding) error {
		accepted = servicebindingclient.RevocationAloneRequested(cr)
		if accepted {
			e.keyRotator.AcceptRevocation(cr)
		}
		return nil
	}); err != nil {
		return errors.Wrap(err, errUpdateStatus)
	}
	if !accepted {
		return nil
	}
	nothingRetired := len(cr.Status.RetiredKeys) == 0
	if err := e.removeAnnotation(ctx, cr, servicebindingclient.ForceRevocationKey); err != nil {
		return errors.Wrap(err, errRemoveAnnotation)
	}
	if nothingRetired {
		e.emit(cr, event.Normal(reasonNothingToRevoke, "no retired service bindings to revoke"))
	}
	return nil
}

// removeAnnotation removes the annotation key from cr with an optimistic-lock
// merge patch. On a conflict it re-fetches cr and retries, up to three
// attempts; it is done early once the re-fetched object no longer has key.
func (e *external) removeAnnotation(ctx context.Context, cr *v1alpha1.ServiceBinding, key string) error {
	var err error
	for attempt := range 3 {
		if attempt > 0 {
			if waitErr := reconcilerutil.RetryBackoff(ctx, attempt); waitErr != nil {
				return waitErr
			}
			if getErr := e.kube.Get(ctx, types.NamespacedName{Name: cr.GetName(), Namespace: cr.GetNamespace()}, cr); getErr != nil {
				return getErr
			}
			if _, ok := cr.GetAnnotations()[key]; !ok {
				return nil
			}
		}
		base := cr.DeepCopy()
		meta.RemoveAnnotations(cr, key)
		err = e.kube.Patch(ctx, cr, kubeclient.MergeFromWithOptions(base, kubeclient.MergeFromWithOptimisticLock{}))
		if !kerrors.IsConflict(err) {
			return err
		}
	}
	return err
}

func (e *external) Delete(ctx context.Context, mg resource.Managed) (managed.ExternalDelete, error) {
	cr, ok := mg.(*v1alpha1.ServiceBinding)
	if !ok {
		return managed.ExternalDelete{}, errors.New(errNotServiceBinding)
	}

	cr.SetConditions(xpv1.Deleting())

	// Set resource usage conditions to check dependencies
	e.tracker.SetConditions(ctx, cr)

	// Block deletion if other resources are still using this ServiceBinding
	if blocked := e.tracker.DeleteShouldBeBlocked(mg); blocked {
		return managed.ExternalDelete{}, errors.New(providerv1alpha1.ErrResourceInUse)
	}

	if err := e.keyRotator.DeleteRetiredKeys(ctx, cr); err != nil {
		return managed.ExternalDelete{}, errors.Wrap(err, errDeleteRetiredKeys)
	}

	var targetName string
	if cr.Status.AtProvider.Name != "" {
		targetName = cr.Status.AtProvider.Name
	} else {
		targetName = cr.Spec.ForProvider.Name
	}
	if err := e.DeleteBinding(ctx, cr, targetName, meta.GetExternalName(cr)); err != nil {
		return managed.ExternalDelete{}, errors.Wrap(err, errDeleteServiceBinding)
	}

	return managed.ExternalDelete{}, nil
}

// healExternalName performs the recovery for a ServiceBinding. The
// serviceInstanceID comes from the (already reference-resolved) parent
// instance's external-name; if the parent hasn't been recovered yet the
// lookup finds nothing and the next reconcile (after the parent recovers)
// succeeds.
func (e *external) healExternalName(ctx context.Context, cr *v1alpha1.ServiceBinding) error {
	if !recovery.HasCreateBeenAttempted(cr) {
		return nil
	}
	name := cr.Spec.ForProvider.Name
	if cr.Status.AtProvider.Name != "" {
		name = cr.Status.AtProvider.Name
	}

	guid, found, err := e.lookupOwnedBinding(ctx, cr, name, false)
	if err != nil {
		// Best-effort: lookupOwnedBinding already logged and emitted an event.
		// Do not block Observe; the next reconcile retries.
		return nil
	}
	if !found {
		return nil
	}

	meta.SetExternalName(cr, guid)
	if uErr := e.kube.Update(ctx, cr); uErr != nil {
		return errors.Wrap(uErr, "cannot persist recovered external-name")
	}

	log.FromContext(ctx).Info("recovered existing BTP service binding by external-name", "guid", guid, "serviceInstanceID", internal.Val(cr.Spec.ForProvider.ServiceInstanceID), "name", name)
	e.emit(cr, event.Normal(event.Reason(recovery.EventReasonRecovered),
		fmt.Sprintf("Recovered existing BTP service binding %s (semantic key: serviceInstanceID=%s name=%s)", guid, internal.Val(cr.Spec.ForProvider.ServiceInstanceID), name)))
	return recovery.ErrRequeueAfterRecovery
}

// lookupOwnedBinding runs the subaccount-admin semantic lookup for a binding
// named `name` under the CR's resolved parent service instance and returns its
// GUID only if it passes the ownership check.
//
// Ownership is established one of two ways:
//   - nameIsOwnershipProof=false (heal/brownfield path): the match must fall
//     inside recovery.IsOwnedByCR's create-attempt time window. This keeps the
//     Observe-time recovery a strict bug-fix rather than a brownfield import.
//   - nameIsOwnershipProof=true (committed-pending-name adoption path): the
//     caller looked up a name carrying a random suffix it generated and
//     persisted before any external call, so a match IS necessarily our own
//     prior attempt. The IsOwnedByCR time window is skipped — it would reject
//     the prior attempt's own binding once external-create-pending is refreshed
//     on retry (>ownershipClockSkew later), causing a duplicate create.
//
// found is true only for an owned match. A (false, nil) return means "no owned
// binding; the caller may safely create one". Lookup/config errors are logged,
// evented, and returned so each caller can decide: heal swallows them
// (best-effort), Create propagates them (retry rather than risk a duplicate).
func (e *external) lookupOwnedBinding(ctx context.Context, cr *v1alpha1.ServiceBinding, name string, nameIsOwnershipProof bool) (string, bool, error) {
	if e.newAdminLookuperFn == nil {
		return "", false, nil
	}
	serviceInstanceID := internal.Val(cr.Spec.ForProvider.ServiceInstanceID)
	if serviceInstanceID == "" {
		return "", false, nil
	}

	lookuper, cleanup, err := e.newAdminLookuperFn(ctx, cr)
	if err != nil {
		log.FromContext(ctx).Info("external-name recovery: cannot obtain admin lookup client", "error", err.Error())
		e.emit(cr, event.Warning(event.Reason(recovery.EventReasonLookupFailed), err))
		return "", false, err
	}
	defer cleanup()

	guid, createdAt, found, err := lookuper.LookupServiceBinding(ctx, serviceInstanceID, name)
	if err != nil {
		log.FromContext(ctx).Info("external-name recovery lookup failed", "serviceInstanceID", serviceInstanceID, "name", name, "error", err.Error())
		e.emit(cr, event.Warning(event.Reason(recovery.EventReasonLookupFailed), err))
		return "", false, err
	}
	if !found {
		return "", false, nil
	}

	if !nameIsOwnershipProof && !recovery.IsOwnedByCR(cr, createdAt) {
		log.FromContext(ctx).Info("external-name recovery refused: BTP service binding is outside our Create-attempt window (brownfield)",
			"serviceInstanceID", serviceInstanceID, "name", name, "guid", guid,
			"crCreatedAt", cr.GetCreationTimestamp().Time, "btpCreatedAt", createdAt)
		e.emit(cr, event.Warning(
			event.Reason(recovery.EventReasonRefusedBrownfield),
			errors.Errorf(
				"refusing to recover existing BTP service binding %s: created_at %s is outside the window where our own Create() attempt for this CR could have produced it (brownfield). Set crossplane.io/external-name explicitly to import it (see external-name ADR)",
				guid, createdAt.Format(time.RFC3339))))
		return "", false, nil
	}

	return guid, true, nil
}

// emit records a Kubernetes event when a recorder is configured.
func (e *external) emit(cr resource.Managed, ev event.Event) {
	if e.recorder != nil {
		e.recorder.Event(cr, ev)
	}
}

// DeleteBinding implements the BindingDeleter interface for the key rotator.
//
// The no-fork client reconstructs TF state for the target at Connect time.
// Observe first to confirm whether it is already absent and refresh the state
// used by Delete, including after a pod restart. After Delete, verify by
// re-Observe: a positive read-back means the destroy did not take, so we error
// and the caller keeps the key.
func (e *external) DeleteBinding(ctx context.Context, cr *v1alpha1.ServiceBinding, targetName string, targetExternalName string) error {
	client, err := e.clientFactory.CreateClient(ctx, cr, targetName, targetExternalName)
	if err != nil {
		return errors.Wrap(err, errDestroyBinding)
	}
	observation, _, err := client.Observe(ctx)
	if err != nil {
		return errors.Wrap(err, errGetBinding)
	}
	if !observation.ResourceExists {
		return nil
	}
	if _, err = client.Delete(ctx); err != nil {
		return errors.Wrap(err, errDestroyBinding)
	}

	verifyClient, err := e.clientFactory.CreateClient(ctx, cr, targetName, targetExternalName)
	if err != nil {
		return errors.Wrap(err, errVerifyBinding)
	}
	observation, _, err = verifyClient.Observe(ctx)
	if err != nil {
		// The read-back itself failed transiently; this does not prove the
		// binding still exists, so retry.
		return errors.Wrap(
			fmt.Errorf("%s: %w", err.Error(), servicebindingclient.ErrVerifyTransient),
			errVerifyBinding,
		)
	}
	if observation.ResourceExists {
		return errors.Errorf("%s: binding %s still exists after destroy", errVerifyBinding, targetExternalName)
	}

	return nil
}

// isRotationEnabled checks if rotation is currently enabled for the service
// binding. A pending retirement or a committed pending name also count: a
// retirement resumed after its trigger was removed (no spec.rotation) must
// still create a uniquely named binding instead of reusing the old name.
func (e *external) isRotationEnabled(cr *v1alpha1.ServiceBinding) bool {
	if metav1.HasAnnotation(cr.ObjectMeta, servicebindingclient.ForceRotationKey) ||
		metav1.HasAnnotation(cr.ObjectMeta, servicebindingclient.PendingBindingNameKey) {
		return true
	}

	if cr.Spec.Rotation != nil {
		return true
	}

	return servicebindingclient.RetirementPending(cr)
}

// generateName generates the target name for the service binding based on rotation settings
func (e *external) generateName(cr *v1alpha1.ServiceBinding) string {
	if e.isRotationEnabled(cr) {
		gen := e.nameGenerator
		if gen == nil {
			gen = servicebindingclient.GenerateRandomName
		}
		return gen(cr.Spec.ForProvider.Name)
	}
	return cr.Spec.ForProvider.Name
}

// updateServiceBindingFromTfResource extracts data from SubaccountServiceBinding and updates the public ServiceBinding CR
func (e *external) updateServiceBindingFromTfResource(publicCR *v1alpha1.ServiceBinding, tfResource *v1alpha1.SubaccountServiceBinding) error {
	meta.SetExternalName(publicCR, meta.GetExternalName(tfResource))

	var createdDate *metav1.Time = nil
	if tfResource.Status.AtProvider.CreatedDate != nil {
		// The date is in the iso8601 format, which is not the same as the RFC3339 format the parameter claims to have
		cd, err := parseIso8601Date(*tfResource.Status.AtProvider.CreatedDate)
		if err != nil {
			return err
		}

		createdDate = &cd
	}

	var lastModified *metav1.Time = nil
	if tfResource.Status.AtProvider.LastModified != nil {
		// The date is in the iso8601 format, which is not the same as the RFC3339 format the parameter claims to have
		lm, err := parseIso8601Date(*tfResource.Status.AtProvider.LastModified)
		if err != nil {
			return err
		}

		lastModified = &lm
	}

	publicCR.Status.AtProvider.ID = internal.Val(tfResource.Status.AtProvider.ID)
	publicCR.Status.AtProvider.Name = internal.Val(tfResource.Status.AtProvider.Name)
	publicCR.Status.AtProvider.Ready = tfResource.Status.AtProvider.Ready
	publicCR.Status.AtProvider.State = tfResource.Status.AtProvider.State
	publicCR.Status.AtProvider.CreatedDate = createdDate
	publicCR.Status.AtProvider.LastModified = lastModified
	publicCR.Status.AtProvider.Parameters = tfResource.Status.AtProvider.Parameters

	if *tfResource.Status.AtProvider.State == "succeeded" {
		publicCR.SetConditions(xpv1.Available())
	}

	return nil
}

func parseIso8601Date(t string) (metav1.Time, error) {
	iTime, err := time.Parse(iso8601Date, t)
	if err != nil {
		return metav1.Time{}, err
	}

	return metav1.Time{
		Time: iTime,
	}, nil
}
