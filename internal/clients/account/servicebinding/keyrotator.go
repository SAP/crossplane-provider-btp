package servicebindingclient

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv1 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	"github.com/sap/crossplane-provider-btp/internal"
)

const ForceRotationKey = "servicebinding.account.btp.crossplane.io/force-rotation"

// ForceRevocationKey requests revocation of all retired bindings, never the
// active one. Combined with ForceRotationKey, the active binding is retired
// first and then revoked. It counts as requested only if its value is empty or
// true, such as "true" (see AnnotationRequests); any other value requests nothing.
const ForceRevocationKey = "servicebinding.account.btp.crossplane.io/force-revocation"

// PendingBindingNameKey holds the BTP binding name that the current Create
// generation committed to BEFORE calling Service Manager. It makes Create
// idempotent per rotation generation: a retried Create reuses this name instead
// of minting a fresh random one, so a create attempt that lost its result
// (crash/requeue between the SM create and the external-name persist) can find
// and adopt the binding it already made rather than leaking it and creating
// another. It is cleared, atomically with setting external-name, once
// the create result is durably recorded.
const PendingBindingNameKey = "servicebinding.account.btp.crossplane.io/pending-binding-name"

const (
	errDeleteDueKey     = "cannot delete due retired key"
	errDeleteRetiredKey = "cannot delete retired key"
)

// DefaultRetiredBindingRetention is how long a retired binding is kept before
// deletion when spec.rotation.ttl is unset.
const DefaultRetiredBindingRetention = 48 * time.Hour

// ErrVerifyTransient signals that a retired binding's deletion could not be
// verified because the verification read-back itself failed with a transient
// API error, as opposed to the binding provably still existing. Callers
// retry the deletion without recording it as a delete failure: the binding may
// in fact already be gone, so bumping DeletionAttempts / LastDeletionError would
// raise a spurious "overdue leak" alert for a resource that is deleted.
var ErrVerifyTransient = errors.New("servicebinding deletion verification could not be completed")

// Condition types for ServiceBinding
const (
	TypeRotationStatus xpv1.ConditionType = "RotationStatus"
)

// BindingDeleter provides the interface for deleting service bindings
type BindingDeleter interface {
	DeleteBinding(ctx context.Context, cr *v1alpha1.ServiceBinding, targetName string, targetExternalName string) error
}

type KeyRotator interface {
	// RetireBinding retires the active binding (external-name) when NeedRetirement holds, marking retired bindings for an allowed forced revocation, and reports whether retirement is needed.
	RetireBinding(cr *v1alpha1.ServiceBinding) bool

	// NeedRetirement reports whether the active binding must be retired: a pending retirement, an allowed forced rotation (with spec.rotation or a revocation request) or a due schedule not deferred by a revocation request.
	NeedRetirement(cr *v1alpha1.ServiceBinding) bool

	// HasExpiredKeys checks if there are any retired keys, other than the active binding (external-name), that have expired based on the rotation TTL.
	HasExpiredKeys(cr *v1alpha1.ServiceBinding) bool

	// AcceptRevocation marks every unmarked retired key for revocation and returns how many it marked.
	AcceptRevocation(cr *v1alpha1.ServiceBinding) int

	// DeleteDueKeys deletes the retired keys that are marked for revocation or expired, never the active binding (external-name).
	// It returns the new list of retired keys and any error encountered during deletion.
	DeleteDueKeys(ctx context.Context, cr *v1alpha1.ServiceBinding) ([]*v1alpha1.RetiredSBResource, error)

	// DeleteRetiredKeys deletes all retired keys, except the active binding (external-name), from the external system.
	DeleteRetiredKeys(ctx context.Context, cr *v1alpha1.ServiceBinding) error

	// ValidateRotationSettings checks the current rotation configuration and sets
	// the rotation status condition accordingly.
	ValidateRotationSettings(cr *v1alpha1.ServiceBinding)
}

type SBKeyRotator struct {
	bindingDeleter BindingDeleter
}

func NewSBKeyRotator(bindingDeleter BindingDeleter) *SBKeyRotator {
	return &SBKeyRotator{
		bindingDeleter: bindingDeleter,
	}
}

// isRotationConfigured checks if the service binding has valid rotation configuration
// and retired keys to process
func (r *SBKeyRotator) isRotationConfigured(cr *v1alpha1.ServiceBinding) bool {
	return cr.Spec.Rotation != nil
}

// AnnotationRequests reports whether the annotation key is present and its
// value requests the action: the value is empty or strconv.ParseBool reads it
// as true ("true", "True", "TRUE", "t", "T", "1"). Any other value, including
// "yes" or "on", requests nothing (fail safe).
func AnnotationRequests(cr *v1alpha1.ServiceBinding, key string) bool {
	value, ok := cr.GetAnnotations()[key]
	if !ok {
		return false
	}
	if value == "" {
		return true
	}
	b, err := strconv.ParseBool(value)
	return err == nil && b
}

// RevocationRequested reports whether force-revocation is requested: the
// annotation is present and its value requests (see AnnotationRequests).
func RevocationRequested(cr *v1alpha1.ServiceBinding) bool {
	return AnnotationRequests(cr, ForceRevocationKey)
}

// RevocationAloneRequested reports whether revocation is requested without a
// forced rotation. Only such a request is accepted in Update. A combined
// request is accepted at retirement (RetireBinding) and becomes a revocation
// alone once Create removes force-rotation; a blocked combined request is
// never accepted.
func RevocationAloneRequested(cr *v1alpha1.ServiceBinding) bool {
	return RevocationRequested(cr) && !ForceRotationRequested(cr)
}

// ForceRotationRequested reports whether forced rotation is requested. On its
// own, the annotation requests by presence, whatever its value. While
// revocation is requested, it counts only if its value requests (see
// AnnotationRequests).
func ForceRotationRequested(cr *v1alpha1.ServiceBinding) bool {
	if RevocationRequested(cr) {
		return AnnotationRequests(cr, ForceRotationKey)
	}
	_, ok := cr.GetAnnotations()[ForceRotationKey]
	return ok
}

// RetirementPending reports whether the active binding (external-name) is
// already retired, i.e. its replacement does not exist yet.
func RetirementPending(cr *v1alpha1.ServiceBinding) bool {
	active := meta.GetExternalName(cr)
	for _, key := range cr.Status.RetiredKeys {
		if key.ID == active {
			return true
		}
	}
	return false
}

// RevocationPending reports whether a retired binding other than the active
// one (external-name) is marked for revocation.
func RevocationPending(cr *v1alpha1.ServiceBinding) bool {
	active := meta.GetExternalName(cr)
	for _, key := range cr.Status.RetiredKeys {
		if key.RevocationRequestedAt != nil && key.ID != active {
			return true
		}
	}
	return false
}

// MarkedKeyIDs returns the IDs of retired bindings marked for revocation, in
// slice order.
func MarkedKeyIDs(cr *v1alpha1.ServiceBinding) []string {
	var ids []string
	for _, key := range cr.Status.RetiredKeys {
		if key.RevocationRequestedAt != nil {
			ids = append(ids, key.ID)
		}
	}
	return ids
}

// PolicyAllows reports whether the management policies allow the action.
// Empty policies allow everything.
func PolicyAllows(cr *v1alpha1.ServiceBinding, action xpv1.ManagementAction) bool {
	policies := cr.GetManagementPolicies()
	return len(policies) == 0 || slices.Contains(policies, xpv1.ManagementActionAll) || slices.Contains(policies, action)
}

// NeedRetirement reports whether the active binding (external-name) must be
// retired: a started retirement stays pending; a forced rotation retires with
// spec.rotation, or without it when revocation is requested and the policies
// allow Create and Update; a due scheduled rotation retires unless an allowed
// revocation request is to be accepted first.
func (r *SBKeyRotator) NeedRetirement(cr *v1alpha1.ServiceBinding) bool {
	if RetirementPending(cr) {
		return true
	}

	revocation := RevocationRequested(cr)
	if ForceRotationRequested(cr) {
		if revocation {
			return forcedRevocationAllowed(cr)
		}
		// Without spec.rotation a forced rotation alone is ignored.
		if r.isRotationConfigured(cr) {
			return true
		}
	}

	var rotationDue bool
	if r.isRotationConfigured(cr) && !cr.Status.AtProvider.CreatedDate.IsZero() {
		rotationDue = cr.Status.AtProvider.CreatedDate.Add(cr.Spec.Rotation.Frequency.Duration).Before(time.Now())
	}
	if !rotationDue {
		return false
	}
	// Accept the revocation request first; the scheduled rotation follows in
	// the next reconcile with its full overlap.
	return !revocation || !PolicyAllows(cr, xpv1.ManagementActionUpdate)
}

// RetireBinding retires the active binding (external-name) when NeedRetirement
// holds. A forced rotation combined with a revocation request, when the
// policies allow Create and Update, marks every unmarked retired binding,
// including the one just retired, for revocation.
func (r *SBKeyRotator) RetireBinding(cr *v1alpha1.ServiceBinding) bool {
	if !r.NeedRetirement(cr) {
		return false
	}

	now := v1.Now()
	// Idempotency guard: retire the external-name binding only once.
	if !RetirementPending(cr) {
		var createdDate v1.Time
		if cr.Status.AtProvider.CreatedDate != nil {
			createdDate = *cr.Status.AtProvider.CreatedDate
		}
		cr.Status.RetiredKeys = append(cr.Status.RetiredKeys, &v1alpha1.RetiredSBResource{
			ID:           meta.GetExternalName(cr),
			Name:         cr.Status.AtProvider.Name,
			CreatedDate:  createdDate,
			RetiredDate:  now,
			DeletionDate: deletionDate(now.Time, cr.Spec.Rotation),
		})
	}

	if forcedRevocationAllowed(cr) {
		markUnmarked(cr, now)
	}

	return true
}

// AcceptRevocation marks every unmarked retired binding for revocation and
// returns how many it marked.
func (r *SBKeyRotator) AcceptRevocation(cr *v1alpha1.ServiceBinding) int {
	return markUnmarked(cr, v1.Now())
}

// markUnmarked marks every unmarked retired binding for revocation at now and
// returns how many it marked.
func markUnmarked(cr *v1alpha1.ServiceBinding, now v1.Time) int {
	marked := 0
	for _, key := range cr.Status.RetiredKeys {
		if key.RevocationRequestedAt == nil {
			key.RevocationRequestedAt = internal.Ptr(now)
			marked++
		}
	}
	return marked
}

// forcedRevocationAllowed reports whether a forced rotation combined with a
// revocation request is requested and the policies allow Create and Update.
func forcedRevocationAllowed(cr *v1alpha1.ServiceBinding) bool {
	return ForceRotationRequested(cr) && RevocationRequested(cr) &&
		PolicyAllows(cr, xpv1.ManagementActionCreate) && PolicyAllows(cr, xpv1.ManagementActionUpdate)
}

// deletionDate returns when a binding retired at base is due for deletion:
// base without spec.rotation, else after the TTL's overlap or the default
// retention.
func deletionDate(base time.Time, r *v1alpha1.RotationParameters) *v1.Time {
	if r == nil {
		return internal.Ptr(v1.NewTime(base))
	}
	if r.TTL == nil {
		return internal.Ptr(v1.NewTime(base.Add(DefaultRetiredBindingRetention)))
	}
	return internal.Ptr(v1.NewTime(base.Add(r.TTL.Duration - r.Frequency.Duration)))
}

// ValidateRotationSettings checks the current rotation configuration and sets
// the rotation status condition accordingly. This provides visibility into
// whether rotation is enabled, disabled, or has potentially problematic settings,
// and how many retired bindings are pending revocation.
func (r *SBKeyRotator) ValidateRotationSettings(cr *v1alpha1.ServiceBinding) {
	if !r.isRotationConfigured(cr) {
		message := "Key rotation is not configured for this service binding"
		switch {
		case forcedRevocationAllowed(cr):
			message += ". Force rotation with revocation requested: the binding is replaced and the old one deleted immediately"
		case v1.HasAnnotation(cr.ObjectMeta, ForceRotationKey) && !RevocationRequested(cr):
			message += ". Force rotation annotation ignored - rotation parameters required to determine deletion schedule"
		}
		cr.Status.SetConditions(xpv1.Condition{
			Type:               TypeRotationStatus,
			Status:             corev1.ConditionFalse,
			LastTransitionTime: v1.Now(),
			Reason:             "Disabled",
			Message:            withRevocationStatus(cr, message),
		})
		return
	}

	rotation := cr.Spec.Rotation
	frequency := rotation.Frequency.Duration

	// Without a TTL a binding is active for one rotation period and then kept
	// for the default retention after its retirement.
	lifetime := frequency + DefaultRetiredBindingRetention
	ttlDesc := fmt.Sprintf("unset (retired bindings are deleted %s after retirement)", DefaultRetiredBindingRetention.String())
	hint := "Consider setting a TTL or increasing frequency"
	if rotation.TTL != nil {
		hint = "Consider reducing TTL or increasing frequency"
		lifetime = rotation.TTL.Duration
		ttlDesc = lifetime.String()
	}

	// Calculate potential maximum instances: lifetime / frequency
	// We allow some floating point imprecision, so we check if it would result in more than 2 instances
	maxInstances := float64(lifetime) / float64(frequency)

	if maxInstances > 2.0 {
		cr.Status.SetConditions(xpv1.Condition{
			Type:               TypeRotationStatus,
			Status:             corev1.ConditionTrue,
			LastTransitionTime: v1.Now(),
			Reason:             "EnabledWithWarning",
			Message: withRevocationStatus(cr, fmt.Sprintf(
				"Key rotation is enabled but current settings (TTL=%s, frequency=%s) may result in up to %d parallel service binding instances. "+
					"%s to avoid resource overhead.",
				ttlDesc,
				frequency.String(),
				int(maxInstances),
				hint,
			)),
		})
	} else {
		cr.Status.SetConditions(xpv1.Condition{
			Type:               TypeRotationStatus,
			Status:             corev1.ConditionTrue,
			LastTransitionTime: v1.Now(),
			Reason:             "Enabled",
			Message:            withRevocationStatus(cr, ""),
		})
	}
}

// withRevocationStatus appends the number of retired bindings pending
// revocation to message while marks exist.
func withRevocationStatus(cr *v1alpha1.ServiceBinding, message string) string {
	n := 0
	for _, key := range cr.Status.RetiredKeys {
		if key.RevocationRequestedAt != nil {
			n++
		}
	}
	if n == 0 {
		return message
	}
	status := fmt.Sprintf("%d retired binding(s) pending revocation", n)
	if message == "" {
		return status
	}
	return strings.TrimSuffix(message, ".") + ". " + status
}

func (r *SBKeyRotator) HasExpiredKeys(cr *v1alpha1.ServiceBinding) bool {
	if cr.Status.RetiredKeys == nil {
		return false
	}

	active := meta.GetExternalName(cr)
	for _, key := range cr.Status.RetiredKeys {
		// The active binding is never deleted, so it never counts as expired.
		if key.RetiredDate.IsZero() || key.ID == active {
			continue
		}

		// update DeletionDate in case rotation settings were changed
		if r.isRotationConfigured(cr) {
			key.DeletionDate = deletionDate(key.RetiredDate.Time, cr.Spec.Rotation)
		}

		if key.DeletionDate.Before(internal.Ptr(v1.Now())) {
			return true
		}
	}

	return false
}

func (r *SBKeyRotator) DeleteDueKeys(ctx context.Context, cr *v1alpha1.ServiceBinding) ([]*v1alpha1.RetiredSBResource, error) {
	var newRetiredKeys []*v1alpha1.RetiredSBResource
	var errs []error

	if cr.Status.RetiredKeys == nil {
		return newRetiredKeys, nil
	}

	active := meta.GetExternalName(cr)
	now := v1.Now()
	for _, key := range cr.Status.RetiredKeys {
		// update DeletionDate in case rotation settings were changed
		if r.isRotationConfigured(cr) {
			key.DeletionDate = deletionDate(key.RetiredDate.Time, cr.Spec.Rotation)
		}

		// A key is due when marked for revocation or expired. The active
		// binding (external-name) is kept even when due: its replacement does
		// not exist yet.
		due := key.RevocationRequestedAt != nil || key.DeletionDate.Before(&now)
		if !due || key.ID == active {
			newRetiredKeys = append(newRetiredKeys, key)
			continue
		}

		if err := r.bindingDeleter.DeleteBinding(ctx, cr, key.Name, key.ID); err != nil {
			// A transient failure of the verification read-back does not prove
			// the binding still exists: it may already be deleted. Keep the key
			// so we retry, but skip the failure bookkeeping so we don't raise a
			// spurious leak alert for a resource that is (likely) gone.
			if errors.Is(err, ErrVerifyTransient) {
				newRetiredKeys = append(newRetiredKeys, key)
				errs = append(errs, fmt.Errorf("%s %s: %w", errDeleteDueKey, key.ID, err))
				continue
			}
			// If we cannot delete the key (or deletion could not be verified),
			// keep it in the list and record the failure so the leak is visible
			// and alertable.
			key.DeletionAttempts++
			key.LastDeletionError = err.Error()
			newRetiredKeys = append(newRetiredKeys, key)
			errs = append(errs, fmt.Errorf("%s %s: %w", errDeleteDueKey, key.ID, err))
		}
	}

	return newRetiredKeys, errors.Join(errs...)
}

// DeleteRetiredKeys deletes every retired binding except the active one
// (external-name), which the resource deletion itself removes.
func (r *SBKeyRotator) DeleteRetiredKeys(ctx context.Context, cr *v1alpha1.ServiceBinding) error {
	var errs []error

	active := meta.GetExternalName(cr)
	for _, retiredKey := range cr.Status.RetiredKeys {
		if retiredKey.ID == active {
			continue
		}
		if err := r.bindingDeleter.DeleteBinding(ctx, cr, retiredKey.Name, retiredKey.ID); err != nil {
			// A transient failure of the verification read-back does not prove
			// the binding still exists, retry
			if errors.Is(err, ErrVerifyTransient) {
				errs = append(errs, fmt.Errorf("%s %s: %w", errDeleteRetiredKey, retiredKey.ID, err))
				continue
			}
			// Record the failure so the leak is visible and alertable, and keep
			// going so a single stuck key does not hide the state of the others.
			retiredKey.DeletionAttempts++
			retiredKey.LastDeletionError = err.Error()
			errs = append(errs, fmt.Errorf("%s %s: %w", errDeleteRetiredKey, retiredKey.ID, err))
		}
	}

	return errors.Join(errs...)
}
