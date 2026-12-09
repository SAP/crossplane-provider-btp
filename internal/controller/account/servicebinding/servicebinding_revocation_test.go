package servicebinding

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpv1 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/google/go-cmp/cmp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	kubeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	providerv1alpha1 "github.com/sap/crossplane-provider-btp/apis/v1alpha1"
	"github.com/sap/crossplane-provider-btp/internal"
	servicebindingclient "github.com/sap/crossplane-provider-btp/internal/clients/account/servicebinding"
	tracking_test "github.com/sap/crossplane-provider-btp/internal/tracking/test"
)

const (
	revocationActiveID  = "00000000-0000-4000-8000-0000000000b1"
	revocationRetiredID = "00000000-0000-4000-8000-0000000000b0"
)

// recordingDeleter is a servicebindingclient.BindingDeleter that records the
// external-names it deleted and fails for the IDs in errByID.
type recordingDeleter struct {
	deleted []string
	errByID map[string]error
}

func (d *recordingDeleter) DeleteBinding(_ context.Context, _ *v1alpha1.ServiceBinding, _ string, targetExternalName string) error {
	if err := d.errByID[targetExternalName]; err != nil {
		return err
	}
	d.deleted = append(d.deleted, targetExternalName)
	return nil
}

// revocationCR returns a ServiceBinding whose active binding is
// revocationActiveID and whose scheduled rotation is not due.
func revocationCR(annotations map[string]string) *v1alpha1.ServiceBinding {
	cr := &v1alpha1.ServiceBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "rev-binding", UID: "rev-uid"},
		Status: v1alpha1.ServiceBindingStatus{
			AtProvider: v1alpha1.ServiceBindingObservation{
				ID: revocationActiveID, Name: "rev-binding-abc",
				CreatedDate: internal.Ptr(metav1.NewTime(time.Now().Add(-time.Minute))),
			},
		},
	}
	meta.SetExternalName(cr, revocationActiveID)
	for k, v := range annotations {
		meta.AddAnnotations(cr, map[string]string{k: v})
	}
	return cr
}

type revocationFixture struct {
	e        *external
	kube     kubeclient.Client
	recorder *sbRecorderFake
	deleter  *recordingDeleter
}

// newRevocationFixture stores cr in a fake client, refreshes cr from it, and
// wires an external with the real key rotator.
func newRevocationFixture(t *testing.T, cr *v1alpha1.ServiceBinding, funcs *interceptor.Funcs) *revocationFixture {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	b := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cr).WithObjects(cr)
	if funcs != nil {
		b = b.WithInterceptorFuncs(*funcs)
	}
	kube := b.Build()
	if err := kube.Get(context.Background(), types.NamespacedName{Name: cr.Name}, cr); err != nil {
		t.Fatal(err)
	}
	f := &revocationFixture{kube: kube, recorder: &sbRecorderFake{}, deleter: &recordingDeleter{}}
	f.e = &external{
		kube:       kube,
		client:     &MockServiceBindingClient{observation: managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: true}},
		keyRotator: servicebindingclient.NewSBKeyRotator(f.deleter),
		recorder:   f.recorder,
	}
	return f
}

func (f *revocationFixture) stored(t *testing.T) *v1alpha1.ServiceBinding {
	t.Helper()
	got := &v1alpha1.ServiceBinding{}
	if err := f.kube.Get(context.Background(), types.NamespacedName{Name: "rev-binding"}, got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestObserve_Revocation(t *testing.T) {
	both := map[string]string{
		servicebindingclient.ForceRotationKey:   "true",
		servicebindingclient.ForceRevocationKey: "true",
	}
	revocationOnly := map[string]string{servicebindingclient.ForceRevocationKey: "true"}

	t.Run("RevocationAlone_NotUpToDate", func(t *testing.T) {
		cr := revocationCR(revocationOnly)
		f := newRevocationFixture(t, cr, nil)
		original := cr.DeepCopy()
		got, err := f.e.Observe(context.Background(), cr)
		if err != nil {
			t.Fatal(err)
		}
		if !got.ResourceExists || got.ResourceUpToDate {
			t.Errorf("got exists=%v upToDate=%v, want exists=true upToDate=false", got.ResourceExists, got.ResourceUpToDate)
		}
		if diff := cmp.Diff(original.Status, f.stored(t).Status); diff != "" {
			t.Errorf("stored status changed (-want +got):\n%s", diff)
		}
		if len(f.recorder.events) != 0 {
			t.Errorf("events %v, want none", f.recorder.events)
		}
	})

	t.Run("RevocationFalse_Warns", func(t *testing.T) {
		cr := revocationCR(map[string]string{servicebindingclient.ForceRevocationKey: "false"})
		f := newRevocationFixture(t, cr, nil)
		original := cr.DeepCopy()
		got, err := f.e.Observe(context.Background(), cr)
		if err != nil {
			t.Fatal(err)
		}
		if !got.ResourceExists || !got.ResourceUpToDate {
			t.Errorf("got exists=%v upToDate=%v, want both true", got.ResourceExists, got.ResourceUpToDate)
		}
		if !f.recorder.hasWarning(string(reasonForceRevocationIgnored)) {
			t.Errorf("events %v, want Warning %s", f.recorder.events, reasonForceRevocationIgnored)
		}
		if diff := cmp.Diff(original.Status, f.stored(t).Status); diff != "" {
			t.Errorf("stored status changed (-want +got):\n%s", diff)
		}
	})

	t.Run("ForceRotationFalse_Warns", func(t *testing.T) {
		cr := revocationCR(map[string]string{
			servicebindingclient.ForceRotationKey:   "false",
			servicebindingclient.ForceRevocationKey: "true",
		})
		f := newRevocationFixture(t, cr, nil)
		got, err := f.e.Observe(context.Background(), cr)
		if err != nil {
			t.Fatal(err)
		}
		if !got.ResourceExists {
			t.Error("got exists=false, want true")
		}
		if !f.recorder.hasWarning(string(reasonForceRotationIgnored)) {
			t.Errorf("events %v, want Warning %s", f.recorder.events, reasonForceRotationIgnored)
		}
		if keys := f.stored(t).Status.RetiredKeys; len(keys) != 0 {
			t.Errorf("stored retired keys %v, want none", keys)
		}
	})

	t.Run("RevocationNo_WarnsAndLeavesRetiredKey", func(t *testing.T) {
		cr := revocationCR(map[string]string{servicebindingclient.ForceRevocationKey: "no"})
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB9, time.Hour)}
		f := newRevocationFixture(t, cr, nil)
		original := cr.DeepCopy()
		got, err := f.e.Observe(context.Background(), cr)
		if err != nil {
			t.Fatal(err)
		}
		if !got.ResourceExists || !got.ResourceUpToDate {
			t.Errorf("got exists=%v upToDate=%v, want both true", got.ResourceExists, got.ResourceUpToDate)
		}
		ignored := string(reasonForceRevocationIgnored)
		if !f.recorder.hasWarning(ignored) {
			t.Errorf("events %v, want Warning %s", f.recorder.events, ignored)
		}
		if msg := f.recorder.message(ignored); !strings.Contains(msg, `is not a true value; use "true"`) || strings.Contains(msg, `"no"`) {
			t.Errorf("message %q, want the rule without the value", msg)
		}
		if diff := cmp.Diff(original.Status, f.stored(t).Status); diff != "" {
			t.Errorf("stored status changed (-want +got):\n%s", diff)
		}
	})

	t.Run("ForceRotationYes_IgnoredTreatedAsRevocationAlone", func(t *testing.T) {
		cr := revocationCR(map[string]string{
			servicebindingclient.ForceRotationKey:   "yes",
			servicebindingclient.ForceRevocationKey: "true",
		})
		cr.Spec.Rotation = &v1alpha1.RotationParameters{
			Frequency: &providerv1alpha1.Duration{Duration: 24 * time.Hour},
			TTL:       &providerv1alpha1.Duration{Duration: 48 * time.Hour},
		}
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB9, time.Hour)}
		f := newRevocationFixture(t, cr, nil)
		got, err := f.e.Observe(context.Background(), cr)
		if err != nil {
			t.Fatal(err)
		}
		if !got.ResourceExists || got.ResourceUpToDate {
			t.Errorf("got exists=%v upToDate=%v, want exists=true upToDate=false", got.ResourceExists, got.ResourceUpToDate)
		}
		ignored := string(reasonForceRotationIgnored)
		if diff := cmp.Diff([]string{ignored}, f.recorder.events); diff != "" || !f.recorder.hasWarning(ignored) {
			t.Errorf("events %v, want only Warning %s", f.recorder.events, ignored)
		}
		msg := f.recorder.message(ignored)
		for _, want := range []string{"is not a true value", `set it to "true"`, "remove it", "if spec.rotation is set"} {
			if !strings.Contains(msg, want) {
				t.Errorf("message %q, want it to contain %q", msg, want)
			}
		}
		if strings.Contains(msg, `use "true"`) || strings.Contains(msg, `"yes"`) {
			t.Errorf("message %q, want no %q and no value", msg, `use "true"`)
		}
		if keys := f.stored(t).Status.RetiredKeys; len(keys) != 1 || keys[0].ID != revocationB9 {
			t.Errorf("stored retired keys %+v, want only %s (active binding not retired)", keys, revocationB9)
		}
		if _, err := f.e.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{revocationB9}, f.deleter.deleted); diff != "" {
			t.Errorf("deleted bindings (-want +got):\n%s", diff)
		}
		if stored := f.stored(t); len(stored.Status.RetiredKeys) != 0 || hasRevocationAnnotation(stored) {
			t.Errorf("stored keys %+v annotations %v, want no keys and no force-revocation", stored.Status.RetiredKeys, stored.GetAnnotations())
		}
	})

	t.Run("Blocked_NoUpdatePolicy", func(t *testing.T) {
		cr := revocationCR(revocationOnly)
		cr.SetManagementPolicies(xpv1.ManagementPolicies{xpv1.ManagementActionObserve})
		f := newRevocationFixture(t, cr, nil)
		original := cr.DeepCopy()
		if _, err := f.e.Observe(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if !f.recorder.hasWarning(string(reasonForceRevocationBlocked)) {
			t.Errorf("events %v, want Warning %s", f.recorder.events, reasonForceRevocationBlocked)
		}
		if diff := cmp.Diff(original.Status, f.stored(t).Status); diff != "" {
			t.Errorf("stored status changed (-want +got):\n%s", diff)
		}
	})

	t.Run("Blocked_NoCreatePolicy", func(t *testing.T) {
		cr := revocationCR(both)
		cr.Spec.Rotation = &v1alpha1.RotationParameters{
			Frequency: &providerv1alpha1.Duration{Duration: 24 * time.Hour},
			TTL:       &providerv1alpha1.Duration{Duration: 48 * time.Hour},
		}
		cr.SetManagementPolicies(xpv1.ManagementPolicies{xpv1.ManagementActionObserve, xpv1.ManagementActionUpdate})
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB9, time.Hour)}
		f := newRevocationFixture(t, cr, nil)
		original := cr.DeepCopy()
		got, err := f.e.Observe(context.Background(), cr)
		if err != nil {
			t.Fatal(err)
		}
		// A blocked combined request is not accepted as revocation alone.
		if !got.ResourceExists || !got.ResourceUpToDate {
			t.Errorf("got exists=%v upToDate=%v, want both true", got.ResourceExists, got.ResourceUpToDate)
		}
		if !f.recorder.hasWarning(string(reasonForceRevocationBlocked)) {
			t.Errorf("events %v, want Warning %s", f.recorder.events, reasonForceRevocationBlocked)
		}
		if diff := cmp.Diff(original.Status, f.stored(t).Status); diff != "" {
			t.Errorf("stored status changed (-want +got):\n%s", diff)
		}
	})

	t.Run("Blocked_MarkPendingWithoutRequest", func(t *testing.T) {
		cr := revocationCR(nil)
		cr.SetManagementPolicies(xpv1.ManagementPolicies{xpv1.ManagementActionObserve})
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{{
			ID: revocationRetiredID, Name: "rev-binding-old",
			RetiredDate:           metav1.NewTime(time.Now().Add(-time.Hour)),
			DeletionDate:          internal.Ptr(metav1.NewTime(time.Now().Add(time.Hour))),
			RevocationRequestedAt: internal.Ptr(metav1.NewTime(time.Now().Add(-time.Minute))),
		}}
		f := newRevocationFixture(t, cr, nil)
		if _, err := f.e.Observe(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if !f.recorder.hasWarning(string(reasonForceRevocationBlocked)) {
			t.Errorf("events %v, want Warning %s", f.recorder.events, reasonForceRevocationBlocked)
		}
	})

	t.Run("Combined_RetiresAndMarks", func(t *testing.T) {
		cr := revocationCR(both)
		cr.Spec.Rotation = &v1alpha1.RotationParameters{
			Frequency: &providerv1alpha1.Duration{Duration: 24 * time.Hour},
			TTL:       &providerv1alpha1.Duration{Duration: 48 * time.Hour},
		}
		f := newRevocationFixture(t, cr, nil)
		got, err := f.e.Observe(context.Background(), cr)
		if err != nil {
			t.Fatal(err)
		}
		if got.ResourceExists {
			t.Error("got exists=true, want false")
		}
		keys := f.stored(t).Status.RetiredKeys
		if len(keys) != 1 || keys[0].ID != revocationActiveID || keys[0].RevocationRequestedAt == nil {
			t.Errorf("stored retired keys %+v, want one marked key %s", keys, revocationActiveID)
		}
		if len(f.recorder.events) != 0 {
			t.Errorf("events %v, want none", f.recorder.events)
		}
	})

	t.Run("RetireConflict_TriggerGone", func(t *testing.T) {
		cr := revocationCR(nil)
		conflicts := 0
		funcs := &interceptor.Funcs{SubResourceUpdate: func(ctx context.Context, c kubeclient.Client, sub string, obj kubeclient.Object, opts ...kubeclient.SubResourceUpdateOption) error {
			if conflicts == 0 {
				conflicts++
				return apierrors.NewConflict(schema.GroupResource{Resource: "servicebindings"}, obj.GetName(), nil)
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		}}
		f := newRevocationFixture(t, cr, funcs)
		meta.AddAnnotations(cr, both)
		got, err := f.e.Observe(context.Background(), cr)
		if err != nil {
			t.Fatal(err)
		}
		if conflicts != 1 {
			t.Fatalf("got %d conflicts, want 1", conflicts)
		}
		if !got.ResourceExists || !got.ResourceUpToDate {
			t.Errorf("got exists=%v upToDate=%v, want both true", got.ResourceExists, got.ResourceUpToDate)
		}
		if keys := f.stored(t).Status.RetiredKeys; len(keys) != 0 {
			t.Errorf("stored retired keys %v, want none", keys)
		}
	})

	// The deletion branches are unchanged: a pending forced rotation with
	// revocation still retires and marks the active binding, but Observe
	// reports the resource as existing and up to date so Delete runs, and no
	// warnings are raised.
	t.Run("Observe_DeletingRetiresAndReportsUpToDate", func(t *testing.T) {
		cr := revocationCR(both)
		cr.SetFinalizers([]string{"finalizer.managedresource.crossplane.io"})
		cr.SetDeletionTimestamp(internal.Ptr(metav1.Now()))
		f := newRevocationFixture(t, cr, nil)
		got, err := f.e.Observe(context.Background(), cr)
		if err != nil {
			t.Fatal(err)
		}
		if !got.ResourceExists || !got.ResourceUpToDate {
			t.Errorf("got exists=%v upToDate=%v, want both true", got.ResourceExists, got.ResourceUpToDate)
		}
		keys := f.stored(t).Status.RetiredKeys
		if len(keys) != 1 || keys[0].ID != revocationActiveID || keys[0].RevocationRequestedAt == nil {
			t.Errorf("stored retired keys %+v, want one marked key %s", keys, revocationActiveID)
		}
		if len(f.recorder.events) != 0 {
			t.Errorf("events %v, want none", f.recorder.events)
		}
	})

	t.Run("RevocationDuringPendingRetirement", func(t *testing.T) {
		cr := revocationCR(revocationOnly)
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{{
			ID: revocationActiveID, Name: "rev-binding-abc",
			RetiredDate:  metav1.NewTime(time.Now().Add(-time.Minute)),
			DeletionDate: internal.Ptr(metav1.NewTime(time.Now().Add(time.Hour))),
		}}
		f := newRevocationFixture(t, cr, nil)
		got, err := f.e.Observe(context.Background(), cr)
		if err != nil {
			t.Fatal(err)
		}
		if got.ResourceExists {
			t.Error("got exists=true, want false")
		}
		if keys := f.stored(t).Status.RetiredKeys; len(keys) != 1 || keys[0].ID != revocationActiveID {
			t.Errorf("stored retired keys %+v, want only %s", keys, revocationActiveID)
		}
	})
}

const (
	revocationB8  = "00000000-0000-4000-8000-0000000000b8"
	revocationB9  = "00000000-0000-4000-8000-0000000000b9"
	revocationB10 = "00000000-0000-4000-8000-000000000b10"
)

// retiredKey returns a retired binding deleted by schedule after deleteIn;
// a negative deleteIn makes it expired.
func retiredKey(id string, deleteIn time.Duration) *v1alpha1.RetiredSBResource {
	return &v1alpha1.RetiredSBResource{
		ID: id, Name: "rev-binding-" + id[len(id)-3:],
		RetiredDate:  metav1.NewTime(time.Now().Add(-time.Hour)),
		DeletionDate: internal.Ptr(metav1.NewTime(time.Now().Add(deleteIn))),
	}
}

// message returns the message of the first event with reason.
func (r *sbRecorderFake) message(reason string) string {
	for i, e := range r.events {
		if e == reason {
			return r.messages[i]
		}
	}
	return ""
}

func conflictErr(obj kubeclient.Object) error {
	return apierrors.NewConflict(schema.GroupResource{Resource: "servicebindings"}, obj.GetName(), nil)
}

func hasRevocationAnnotation(cr *v1alpha1.ServiceBinding) bool {
	_, ok := cr.GetAnnotations()[servicebindingclient.ForceRevocationKey]
	return ok
}

func keyByID(keys []*v1alpha1.RetiredSBResource, id string) *v1alpha1.RetiredSBResource {
	for _, k := range keys {
		if k.ID == id {
			return k
		}
	}
	return nil
}

func TestUpdate_Revocation(t *testing.T) {
	revocationOnly := map[string]string{servicebindingclient.ForceRevocationKey: "true"}
	revoked := string(reasonRetiredCredentialsRevoked)
	nothing := string(reasonNothingToRevoke)

	t.Run("RevocationAlone_DeletesAllRetired", func(t *testing.T) {
		cr := revocationCR(revocationOnly)
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB8, time.Hour), retiredKey(revocationB9, time.Hour)}
		f := newRevocationFixture(t, cr, nil)
		if _, err := f.e.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		stored := f.stored(t)
		if len(stored.Status.RetiredKeys) != 0 {
			t.Errorf("stored retired keys %+v, want none", stored.Status.RetiredKeys)
		}
		if hasRevocationAnnotation(stored) {
			t.Error("force-revocation annotation not removed")
		}
		if diff := cmp.Diff([]string{revocationB8, revocationB9}, f.deleter.deleted); diff != "" {
			t.Errorf("deleted bindings (-want +got):\n%s", diff)
		}
		if !f.recorder.has(revoked) || f.recorder.hasWarning(revoked) {
			t.Fatalf("events %v, want Normal %s", f.recorder.events, revoked)
		}
		if msg := f.recorder.message(revoked); !strings.Contains(msg, revocationB8) || !strings.Contains(msg, revocationB9) {
			t.Errorf("message %q, want both revoked IDs", msg)
		}
		if f.recorder.has(nothing) {
			t.Errorf("events %v, want no %s", f.recorder.events, nothing)
		}
	})

	t.Run("NothingRetired", func(t *testing.T) {
		cr := revocationCR(revocationOnly)
		f := newRevocationFixture(t, cr, nil)
		if _, err := f.e.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if hasRevocationAnnotation(f.stored(t)) {
			t.Error("force-revocation annotation not removed")
		}
		if len(f.deleter.deleted) != 0 {
			t.Errorf("deleted %v, want none", f.deleter.deleted)
		}
		if !f.recorder.has(nothing) || f.recorder.hasWarning(nothing) {
			t.Errorf("events %v, want Normal %s", f.recorder.events, nothing)
		}
		if f.recorder.has(revoked) {
			t.Errorf("events %v, want no %s", f.recorder.events, revoked)
		}
	})

	t.Run("RevocationOff_NothingRevoked", func(t *testing.T) {
		cr := revocationCR(map[string]string{servicebindingclient.ForceRevocationKey: "off"})
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB9, time.Hour)}
		f := newRevocationFixture(t, cr, nil)
		if _, err := f.e.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if len(f.deleter.deleted) != 0 {
			t.Errorf("deleted %v, want none", f.deleter.deleted)
		}
		stored := f.stored(t)
		if keys := stored.Status.RetiredKeys; len(keys) != 1 || keys[0].ID != revocationB9 || keys[0].RevocationRequestedAt != nil {
			t.Errorf("stored retired keys %+v, want unmarked %s", keys, revocationB9)
		}
		if !hasRevocationAnnotation(stored) {
			t.Error("force-revocation annotation removed, want it kept")
		}
		if f.recorder.has(revoked) || f.recorder.has(nothing) {
			t.Errorf("events %v, want no revocation events", f.recorder.events)
		}
	})

	t.Run("PartialFailure_RequestStaysPending", func(t *testing.T) {
		cr := revocationCR(revocationOnly)
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB8, time.Hour), retiredKey(revocationB9, time.Hour)}
		f := newRevocationFixture(t, cr, nil)
		f.deleter.errByID = map[string]error{revocationB9: errors.New("boom")}
		if _, err := f.e.Update(context.Background(), cr); err == nil {
			t.Fatal("got nil error, want deletion error")
		}
		stored := f.stored(t)
		if len(stored.Status.RetiredKeys) != 1 {
			t.Fatalf("stored retired keys %+v, want only %s", stored.Status.RetiredKeys, revocationB9)
		}
		b9 := stored.Status.RetiredKeys[0]
		if b9.ID != revocationB9 || b9.RevocationRequestedAt == nil || b9.DeletionAttempts != 1 {
			t.Errorf("stored key %+v, want marked %s with one deletion attempt", b9, revocationB9)
		}
		if hasRevocationAnnotation(stored) {
			t.Error("force-revocation annotation not removed")
		}
		if f.recorder.has(revoked) {
			t.Errorf("events %v, want no %s", f.recorder.events, revoked)
		}

		// A later scheduled retiree is not covered by the accepted request.
		cr.Status.RetiredKeys = append(cr.Status.RetiredKeys, retiredKey(revocationB10, time.Hour))
		if err := f.kube.Status().Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if _, err := f.e.Update(context.Background(), cr); err == nil {
			t.Fatal("got nil error, want deletion error")
		}
		b10 := keyByID(f.stored(t).Status.RetiredKeys, revocationB10)
		if b10 == nil || b10.RevocationRequestedAt != nil {
			t.Errorf("stored key %+v, want unmarked %s", b10, revocationB10)
		}
		if diff := cmp.Diff([]string{revocationB8}, f.deleter.deleted); diff != "" {
			t.Errorf("deleted bindings (-want +got):\n%s", diff)
		}
	})

	t.Run("AnnotationPatchConflict_Retried", func(t *testing.T) {
		cr := revocationCR(revocationOnly)
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB9, time.Hour)}
		patches := 0
		funcs := &interceptor.Funcs{Patch: func(ctx context.Context, c kubeclient.WithWatch, obj kubeclient.Object, patch kubeclient.Patch, opts ...kubeclient.PatchOption) error {
			patches++
			if patches == 1 {
				return conflictErr(obj)
			}
			return c.Patch(ctx, obj, patch, opts...)
		}}
		f := newRevocationFixture(t, cr, funcs)
		if _, err := f.e.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if patches != 2 {
			t.Errorf("got %d patches, want 2", patches)
		}
		if hasRevocationAnnotation(f.stored(t)) {
			t.Error("force-revocation annotation not removed")
		}
		if diff := cmp.Diff([]string{revocationB9}, f.deleter.deleted); diff != "" {
			t.Errorf("deleted bindings (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([]string{revoked}, f.recorder.events); diff != "" || f.recorder.hasWarning(revoked) {
			t.Errorf("events (-want +got):\n%s, want only Normal %s", diff, revoked)
		}
	})

	t.Run("AnnotationPatchConflict_Exhausted", func(t *testing.T) {
		cr := revocationCR(revocationOnly)
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB9, time.Hour)}
		patches := 0
		funcs := &interceptor.Funcs{Patch: func(_ context.Context, _ kubeclient.WithWatch, obj kubeclient.Object, _ kubeclient.Patch, _ ...kubeclient.PatchOption) error {
			patches++
			return conflictErr(obj)
		}}
		f := newRevocationFixture(t, cr, funcs)
		_, err := f.e.Update(context.Background(), cr)
		if !apierrors.IsConflict(err) {
			t.Fatalf("got error %v, want conflict", err)
		}
		if patches != 3 {
			t.Errorf("got %d patches, want 3", patches)
		}
		stored := f.stored(t)
		if len(stored.Status.RetiredKeys) != 1 || stored.Status.RetiredKeys[0].RevocationRequestedAt == nil {
			t.Errorf("stored retired keys %+v, want marked %s", stored.Status.RetiredKeys, revocationB9)
		}
		if !hasRevocationAnnotation(stored) {
			t.Error("force-revocation annotation removed, want kept")
		}
		if len(f.deleter.deleted) != 0 {
			t.Errorf("deleted %v, want none", f.deleter.deleted)
		}
		if f.recorder.has(nothing) || f.recorder.has(revoked) {
			t.Errorf("events %v, want neither %s nor %s", f.recorder.events, nothing, revoked)
		}
	})

	t.Run("AcceptConflict_RequestWithdrawn", func(t *testing.T) {
		cr := revocationCR(revocationOnly)
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB9, time.Hour)}
		statusWrites, patches := 0, 0
		funcs := &interceptor.Funcs{
			SubResourceUpdate: func(ctx context.Context, c kubeclient.Client, sub string, obj kubeclient.Object, opts ...kubeclient.SubResourceUpdateOption) error {
				statusWrites++
				if statusWrites == 1 {
					// The request is withdrawn concurrently.
					current := &v1alpha1.ServiceBinding{}
					if err := c.Get(ctx, types.NamespacedName{Name: obj.GetName()}, current); err != nil {
						return err
					}
					meta.RemoveAnnotations(current, servicebindingclient.ForceRevocationKey)
					if err := c.Update(ctx, current); err != nil {
						return err
					}
					return conflictErr(obj)
				}
				return c.SubResource(sub).Update(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, c kubeclient.WithWatch, obj kubeclient.Object, patch kubeclient.Patch, opts ...kubeclient.PatchOption) error {
				patches++
				return c.Patch(ctx, obj, patch, opts...)
			},
		}
		f := newRevocationFixture(t, cr, funcs)
		if _, err := f.e.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if statusWrites < 2 {
			t.Fatalf("got %d status writes, want the conflicting one retried", statusWrites)
		}
		keys := f.stored(t).Status.RetiredKeys
		if len(keys) != 1 || keys[0].RevocationRequestedAt != nil {
			t.Errorf("stored retired keys %+v, want unmarked %s", keys, revocationB9)
		}
		if patches != 0 {
			t.Errorf("got %d annotation patches, want none", patches)
		}
		if len(f.deleter.deleted) != 0 {
			t.Errorf("deleted %v, want none", f.deleter.deleted)
		}
		if len(f.recorder.events) != 0 {
			t.Errorf("events %v, want none", f.recorder.events)
		}
	})

	t.Run("RoutineExpiry_NoCompletionEvent", func(t *testing.T) {
		cr := revocationCR(nil)
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB9, -time.Minute)}
		f := newRevocationFixture(t, cr, nil)
		if _, err := f.e.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if keys := f.stored(t).Status.RetiredKeys; len(keys) != 0 {
			t.Errorf("stored retired keys %+v, want none", keys)
		}
		if diff := cmp.Diff([]string{revocationB9}, f.deleter.deleted); diff != "" {
			t.Errorf("deleted bindings (-want +got):\n%s", diff)
		}
		if len(f.recorder.events) != 0 {
			t.Errorf("events %v, want none", f.recorder.events)
		}
	})

	t.Run("Update_ReappliedAnnotationRevokesLaterRetiree", func(t *testing.T) {
		cr := revocationCR(revocationOnly)
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB9, time.Hour)}
		f := newRevocationFixture(t, cr, nil)
		if _, err := f.e.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB10, time.Hour)}
		if err := f.kube.Status().Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		meta.AddAnnotations(cr, revocationOnly)
		if err := f.kube.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		f.recorder.events, f.recorder.types, f.recorder.messages = nil, nil, nil
		if _, err := f.e.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		stored := f.stored(t)
		if len(stored.Status.RetiredKeys) != 0 || hasRevocationAnnotation(stored) {
			t.Errorf("stored keys %+v annotations %v, want no keys and no annotation", stored.Status.RetiredKeys, stored.GetAnnotations())
		}
		if diff := cmp.Diff([]string{revocationB9, revocationB10}, f.deleter.deleted); diff != "" {
			t.Errorf("deleted bindings (-want +got):\n%s", diff)
		}
		if msg := f.recorder.message(revoked); !strings.Contains(msg, revocationB10) {
			t.Errorf("events %v message %q, want %s with %s", f.recorder.events, msg, revoked, revocationB10)
		}
	})

	t.Run("Update_RequestDuringPendingRetirementCoversRetiree", func(t *testing.T) {
		cr := revocationCR(revocationOnly)
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationRetiredID, time.Hour)}
		f := newRevocationFixture(t, cr, nil)
		if _, err := f.e.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		stored := f.stored(t)
		if len(stored.Status.RetiredKeys) != 0 {
			t.Errorf("stored retired keys %+v, want none", stored.Status.RetiredKeys)
		}
		if hasRevocationAnnotation(stored) {
			t.Error("force-revocation annotation not removed")
		}
		if diff := cmp.Diff([]string{revocationRetiredID}, f.deleter.deleted); diff != "" {
			t.Errorf("deleted bindings (-want +got):\n%s", diff)
		}
		if !f.recorder.has(revoked) {
			t.Errorf("events %v, want %s", f.recorder.events, revoked)
		}
	})

	t.Run("Update_CombinedWithoutCreate_LeftUntouched", func(t *testing.T) {
		both := map[string]string{
			servicebindingclient.ForceRotationKey:   "true",
			servicebindingclient.ForceRevocationKey: "true",
		}
		cr := revocationCR(both)
		cr.Spec.Rotation = &v1alpha1.RotationParameters{
			Frequency: &providerv1alpha1.Duration{Duration: 24 * time.Hour},
			TTL:       &providerv1alpha1.Duration{Duration: 48 * time.Hour},
		}
		cr.SetManagementPolicies(xpv1.ManagementPolicies{xpv1.ManagementActionObserve, xpv1.ManagementActionUpdate})
		expired := retiredKey(revocationB8, time.Hour)
		expired.RetiredDate = metav1.NewTime(time.Now().Add(-48 * time.Hour)) // past TTL - frequency
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{expired, retiredKey(revocationB9, time.Hour)}
		f := newRevocationFixture(t, cr, nil)
		if _, err := f.e.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{revocationB8}, f.deleter.deleted); diff != "" {
			t.Errorf("deleted bindings (-want +got):\n%s", diff)
		}
		stored := f.stored(t)
		if keys := stored.Status.RetiredKeys; len(keys) != 1 || keys[0].ID != revocationB9 || keys[0].RevocationRequestedAt != nil {
			t.Errorf("stored retired keys %+v, want only unmarked %s", keys, revocationB9)
		}
		for k := range both {
			if _, ok := stored.GetAnnotations()[k]; !ok {
				t.Errorf("annotation %s removed, want kept", k)
			}
		}
		if f.recorder.has(nothing) || f.recorder.has(revoked) {
			t.Errorf("events %v, want neither %s nor %s", f.recorder.events, nothing, revoked)
		}
	})

	// Combined request, allowed: RetireBinding marked the old active binding
	// B0 and Create replaced it and removed force-rotation; the remaining
	// force-revocation is now accepted as revocation alone.
	t.Run("Update_CombinedAfterCreateAccepts", func(t *testing.T) {
		cr := revocationCR(revocationOnly)
		cr.SetManagementPolicies(xpv1.ManagementPolicies{xpv1.ManagementActionObserve, xpv1.ManagementActionCreate, xpv1.ManagementActionUpdate})
		b0 := retiredKey(revocationRetiredID, time.Hour)
		b0.RevocationRequestedAt = internal.Ptr(metav1.NewTime(time.Now().Add(-time.Minute)))
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationB8, time.Hour), b0}
		f := newRevocationFixture(t, cr, nil)
		if _, err := f.e.Update(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		stored := f.stored(t)
		if len(stored.Status.RetiredKeys) != 0 || hasRevocationAnnotation(stored) {
			t.Errorf("stored keys %+v annotations %v, want no keys and no force-revocation", stored.Status.RetiredKeys, stored.GetAnnotations())
		}
		if diff := cmp.Diff([]string{revocationB8, revocationRetiredID}, f.deleter.deleted); diff != "" {
			t.Errorf("deleted bindings (-want +got):\n%s", diff)
		}
		if !f.recorder.has(revoked) || f.recorder.has(nothing) {
			t.Errorf("events %v, want %s only", f.recorder.events, revoked)
		}
	})
}

const (
	revocationCreatedGUID = "12345678-1234-5678-9abc-123456789012" // MockServiceBindingClient.Create
	revocationAdoptGUID   = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	revocationGenName     = "rev-binding-gen1"
)

// newCreateFixture wires a revocation fixture for Create: a mock binding
// client factory and a deterministic name generator.
func newCreateFixture(t *testing.T, cr *v1alpha1.ServiceBinding, funcs ...interceptor.Funcs) (*revocationFixture, *MockServiceBindingClientFactory) {
	t.Helper()
	cr.Spec.ForProvider.Name = "rev-binding"
	var f *revocationFixture
	if len(funcs) > 0 {
		f = newRevocationFixture(t, cr, &funcs[0])
	} else {
		f = newRevocationFixture(t, cr, nil)
	}
	factory := &MockServiceBindingClientFactory{Client: &MockServiceBindingClient{}}
	f.e.clientFactory = factory
	f.e.nameGenerator = func(base string) string { return base + "-gen1" }
	return f, factory
}

// assertSince fails unless got lies between start (truncated to the second,
// the precision of a stored metav1.Time) and now.
func assertSince(t *testing.T, what string, got *metav1.Time, start time.Time) {
	t.Helper()
	if got == nil || got.Time.Before(start.Truncate(time.Second)) || got.After(time.Now()) {
		t.Errorf("%s = %v, want between %v and now", what, got, start)
	}
}

func TestCreate_Revocation(t *testing.T) {
	rotation := &v1alpha1.RotationParameters{
		Frequency: &providerv1alpha1.Duration{Duration: time.Hour},
		TTL:       &providerv1alpha1.Duration{Duration: 2 * time.Hour},
	}

	t.Run("RecordsIDAndCreatedDate", func(t *testing.T) {
		cr := revocationCR(nil)
		f, _ := newCreateFixture(t, cr)
		start := time.Now()
		if _, err := f.e.Create(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		stored := f.stored(t)
		if stored.Status.AtProvider.ID != revocationCreatedGUID {
			t.Errorf("stored atProvider.id = %q, want %q", stored.Status.AtProvider.ID, revocationCreatedGUID)
		}
		assertSince(t, "stored atProvider.createdDate", stored.Status.AtProvider.CreatedDate, start)
	})

	t.Run("ResetsRetiredDateOfPrevious", func(t *testing.T) {
		for _, marked := range []bool{false, true} {
			cr := revocationCR(nil)
			meta.SetExternalName(cr, revocationRetiredID)
			cr.Spec.Rotation = rotation
			retired := metav1.NewTime(time.Now().Add(-72 * time.Hour))
			key := &v1alpha1.RetiredSBResource{
				ID: revocationRetiredID, Name: "rev-binding-0b0",
				RetiredDate:  retired,
				DeletionDate: internal.Ptr(metav1.NewTime(retired.Add(time.Hour))),
			}
			if marked {
				key.RevocationRequestedAt = internal.Ptr(metav1.NewTime(time.Now().Add(-time.Minute)))
			}
			cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{key}
			f, _ := newCreateFixture(t, cr)
			before := cr.Status.RetiredKeys[0].RetiredDate
			start := time.Now()
			if _, err := f.e.Create(context.Background(), cr); err != nil {
				t.Fatal(err)
			}
			got := keyByID(f.stored(t).Status.RetiredKeys, revocationRetiredID)
			if got == nil {
				t.Fatalf("marked=%v: retired key %s missing", marked, revocationRetiredID)
			}
			if marked {
				if !got.RetiredDate.Equal(&before) {
					t.Errorf("marked: stored retiredDate = %v, want unchanged %v", got.RetiredDate, before)
				}
				continue
			}
			assertSince(t, "unmarked: stored retiredDate", &got.RetiredDate, start)
		}
	})

	t.Run("StickyD3_UniqueName", func(t *testing.T) {
		cr := revocationCR(nil)
		meta.SetExternalName(cr, revocationRetiredID)
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationRetiredID, -time.Minute)}
		f, factory := newCreateFixture(t, cr)
		if _, err := f.e.Create(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if len(factory.CreateClientCalls) != 1 {
			t.Fatalf("CreateClient calls = %d, want 1", len(factory.CreateClientCalls))
		}
		if got := factory.CreateClientCalls[0].TargetName; got != revocationGenName {
			t.Errorf("SM create name = %q, want generated %q", got, revocationGenName)
		}
		if got := f.stored(t).Status.AtProvider.Name; got != revocationGenName {
			t.Errorf("stored atProvider.name = %q, want %q", got, revocationGenName)
		}
	})

	t.Run("Adoption_KeepsForceRevocation", func(t *testing.T) {
		cr := revocationCR(map[string]string{
			servicebindingclient.ForceRevocationKey:    "true",
			servicebindingclient.PendingBindingNameKey: "rev-binding-prior",
		})
		cr.Spec.Rotation = rotation
		cr.Spec.ForProvider.ServiceInstanceID = internal.Ptr("si-rev")
		// The pre-adoption external-name was retired, unmarked, an hour ago.
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationActiveID, time.Hour)}
		f, factory := newCreateFixture(t, cr)
		f.e.newAdminLookuperFn = sbFactory(&sbLookuperFake{guid: revocationAdoptGUID, found: true})
		start := time.Now()
		if _, err := f.e.Create(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if len(factory.CreateClientCalls) != 0 {
			t.Errorf("CreateClient calls = %d, want none when adopting", len(factory.CreateClientCalls))
		}
		stored := f.stored(t)
		if !hasRevocationAnnotation(stored) {
			t.Error("force-revocation annotation removed by adoption")
		}
		if stored.Status.AtProvider.ID != revocationAdoptGUID {
			t.Errorf("stored atProvider.id = %q, want %q", stored.Status.AtProvider.ID, revocationAdoptGUID)
		}
		assertSince(t, "stored atProvider.createdDate", stored.Status.AtProvider.CreatedDate, start)
		prev := keyByID(stored.Status.RetiredKeys, revocationActiveID)
		if prev == nil {
			t.Fatalf("retired key %s missing", revocationActiveID)
		}
		assertSince(t, "stored retiredDate of the pre-adoption binding", &prev.RetiredDate, start)
	})

	// failActiveStatusWrite fails the status write that records guid as the
	// active binding; the earlier status.atProvider.name write succeeds.
	failActiveStatusWrite := func(guid string) interceptor.Funcs {
		return interceptor.Funcs{
			SubResourceUpdate: func(ctx context.Context, c kubeclient.Client, sub string, obj kubeclient.Object, opts ...kubeclient.SubResourceUpdateOption) error {
				if sb, ok := obj.(*v1alpha1.ServiceBinding); ok && sb.Status.AtProvider.ID == guid {
					return errors.New("status write refused")
				}
				return c.SubResource(sub).Update(ctx, obj, opts...)
			},
		}
	}

	t.Run("StatusWriteFailsAfterCreate_ExternalNamePersisted", func(t *testing.T) {
		cr := revocationCR(nil)
		f, factory := newCreateFixture(t, cr, failActiveStatusWrite(revocationCreatedGUID))
		_, err := f.e.Create(context.Background(), cr)
		if err == nil || !strings.Contains(err.Error(), errUpdateStatus) {
			t.Fatalf("Create error = %v, want one wrapping %q", err, errUpdateStatus)
		}
		if len(factory.CreateClientCalls) != 1 {
			t.Errorf("CreateClient calls = %d, want 1", len(factory.CreateClientCalls))
		}
		if got := meta.GetExternalName(f.stored(t)); got != revocationCreatedGUID {
			t.Errorf("stored external-name = %q, want %q so a retry observes the binding", got, revocationCreatedGUID)
		}
	})

	t.Run("StatusWriteFailsAfterAdoption_ExternalNamePersisted", func(t *testing.T) {
		cr := revocationCR(map[string]string{servicebindingclient.PendingBindingNameKey: "rev-binding-prior"})
		cr.Spec.Rotation = rotation
		cr.Spec.ForProvider.ServiceInstanceID = internal.Ptr("si-rev")
		f, factory := newCreateFixture(t, cr, failActiveStatusWrite(revocationAdoptGUID))
		f.e.newAdminLookuperFn = sbFactory(&sbLookuperFake{guid: revocationAdoptGUID, found: true})
		_, err := f.e.Create(context.Background(), cr)
		if err == nil || !strings.Contains(err.Error(), errUpdateStatus) {
			t.Fatalf("Create error = %v, want one wrapping %q", err, errUpdateStatus)
		}
		if len(factory.CreateClientCalls) != 0 {
			t.Errorf("CreateClient calls = %d, want none when adopting", len(factory.CreateClientCalls))
		}
		if got := meta.GetExternalName(f.stored(t)); got != revocationAdoptGUID {
			t.Errorf("stored external-name = %q, want %q so a retry observes the binding", got, revocationAdoptGUID)
		}
	})

	t.Run("NonRotation_PersistsName", func(t *testing.T) {
		cr := revocationCR(nil)
		f, _ := newCreateFixture(t, cr)
		if _, err := f.e.Create(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		if got := f.stored(t).Status.AtProvider.Name; got != "rev-binding" {
			t.Errorf("stored atProvider.name = %q, want spec.forProvider.name rev-binding", got)
		}
	})

	t.Run("Create_RecreateAfterExternalDeleteKeepsMarks", func(t *testing.T) {
		cr := revocationCR(nil)
		key := retiredKey(revocationRetiredID, time.Hour)
		key.RevocationRequestedAt = internal.Ptr(metav1.NewTime(time.Now().Add(-time.Minute)))
		cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{key}
		f, _ := newCreateFixture(t, cr)
		before := cr.Status.RetiredKeys[0].RetiredDate
		if _, err := f.e.Create(context.Background(), cr); err != nil {
			t.Fatal(err)
		}
		got := keyByID(f.stored(t).Status.RetiredKeys, revocationRetiredID)
		if got == nil || got.RevocationRequestedAt == nil {
			t.Fatalf("retired key %s = %+v, want it kept and marked", revocationRetiredID, got)
		}
		if !got.RetiredDate.Equal(&before) {
			t.Errorf("stored retiredDate = %v, want unchanged %v", got.RetiredDate, before)
		}
	})
}

// newDeleteFixture wires a revocation fixture for Delete: B0 active
// (external-name) and retired, B9 an older retiree, a non-blocking usage
// tracker and a mock binding client factory for the active binding.
func newDeleteFixture(t *testing.T) (*v1alpha1.ServiceBinding, *revocationFixture, *MockServiceBindingClientFactory) {
	t.Helper()
	cr := revocationCR(nil)
	meta.SetExternalName(cr, revocationRetiredID)
	cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{
		retiredKey(revocationB9, time.Hour),
		retiredKey(revocationRetiredID, time.Hour),
	}
	f, factory := newCreateFixture(t, cr)
	f.e.tracker = tracking_test.NoOpReferenceResolverTracker{}
	return cr, f, factory
}

// deletesActive reports whether a binding client was built for the active
// binding B0, which only e.DeleteBinding does during Delete.
func deletesActive(factory *MockServiceBindingClientFactory) bool {
	for _, call := range factory.CreateClientCalls {
		if call.TargetExternalName == revocationRetiredID {
			return true
		}
	}
	return false
}

// deleteCountingClient counts the Delete calls on the wrapped mock client.
type deleteCountingClient struct {
	*MockServiceBindingClient
	deletes int
}

func (c *deleteCountingClient) Delete(ctx context.Context) (managed.ExternalDelete, error) {
	c.deletes++
	return c.MockServiceBindingClient.Delete(ctx)
}

func TestDelete_PendingRetirement_ActiveLast(t *testing.T) {
	cr, f, factory := newDeleteFixture(t)
	// B0 exists until destroyed; the verify read-back then finds it gone.
	client := &deleteCountingClient{MockServiceBindingClient: &MockServiceBindingClient{
		observations: []managed.ExternalObservation{{ResourceExists: true}, {ResourceExists: false}},
	}}
	factory.Client = client
	if _, err := f.e.Delete(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{revocationB9}, f.deleter.deleted); diff != "" {
		t.Errorf("rotator deleted (-want +got):\n%s", diff)
	}
	if !deletesActive(factory) {
		t.Errorf("CreateClient calls %+v, want one targeting active %s", factory.CreateClientCalls, revocationRetiredID)
	}
	if client.deletes != 1 {
		t.Errorf("active binding Delete calls = %d, want 1", client.deletes)
	}
}

func TestDelete_PendingRetirement_OlderFails(t *testing.T) {
	cr, f, factory := newDeleteFixture(t)
	f.deleter.errByID = map[string]error{revocationB9: errors.New("boom")}
	_, err := f.e.Delete(context.Background(), cr)
	if err == nil || !strings.Contains(err.Error(), errDeleteRetiredKeys) {
		t.Fatalf("Delete error = %v, want one wrapping %q", err, errDeleteRetiredKeys)
	}
	if deletesActive(factory) {
		t.Errorf("CreateClient calls %+v, want none targeting active %s while an older retiree remains", factory.CreateClientCalls, revocationRetiredID)
	}
}

func TestObserve_UpgradeStuckRotationResumes(t *testing.T) {
	// Written by an older controller: the active binding B0 is already retired,
	// with no annotations and no spec.rotation.
	cr := revocationCR(nil)
	meta.SetExternalName(cr, revocationRetiredID)
	cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{retiredKey(revocationRetiredID, time.Hour)}
	f, factory := newCreateFixture(t, cr)

	got, err := f.e.Observe(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	if got.ResourceExists {
		t.Fatal("Observe exists=true, want false so the stuck rotation resumes with Create")
	}
	if keys := f.stored(t).Status.RetiredKeys; len(keys) != 1 {
		t.Errorf("stored retired keys after Observe = %v, want only %s", keys, revocationRetiredID)
	}

	if _, err := f.e.Create(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	stored := f.stored(t)
	if got := meta.GetExternalName(stored); got != revocationCreatedGUID {
		t.Errorf("stored external-name = %q, want created %q", got, revocationCreatedGUID)
	}
	if len(stored.Status.RetiredKeys) != 1 || keyByID(stored.Status.RetiredKeys, revocationRetiredID) == nil {
		t.Errorf("stored retired keys %v, want only %s kept", stored.Status.RetiredKeys, revocationRetiredID)
	}
	if len(factory.CreateClientCalls) != 1 || factory.CreateClientCalls[0].TargetName != revocationGenName {
		t.Errorf("CreateClient calls %+v, want one with generated name %q", factory.CreateClientCalls, revocationGenName)
	}
}
