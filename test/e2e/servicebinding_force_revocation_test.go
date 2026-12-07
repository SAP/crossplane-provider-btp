//go:build e2e_long

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crossplane-contrib/xp-testing/pkg/resources"
	xpmeta "github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/e2e-framework/klient/k8s"
	res "sigs.k8s.io/e2e-framework/klient/k8s/resources"
	"sigs.k8s.io/e2e-framework/klient/wait"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"

	"github.com/sap/crossplane-provider-btp/apis"
	"github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	"github.com/sap/crossplane-provider-btp/apis/account/v1beta1"
	providerv1alpha1 "github.com/sap/crossplane-provider-btp/apis/v1alpha1"
	sbclient "github.com/sap/crossplane-provider-btp/internal/clients/account/servicebinding"
	servicemanager "github.com/sap/crossplane-provider-btp/internal/openapi_clients/btp-service-manager-api-go/pkg"
)

const (
	frvEnvDir       = "servicebinding/force-revocation-env"
	frvBindingsDir  = "servicebinding/force-revocation"
	frvSMName       = "e2e-sm-servicebinding-frv"
	frvRotatingName = "e2e-binding-frv-rotating"
	frvPlainName    = "e2e-binding-frv-plain"

	frvPollTimeout  = 5 * time.Minute
	frvPollInterval = 10 * time.Second

	reasonRetiredCredentialsRevoked = "RetiredCredentialsRevoked"
)

// TestServiceBinding_ForceRevocation covers the force-revocation annotation:
// revocation of retired bindings alone, and the emergency rotation (both
// annotations) with and without spec.rotation.
func TestServiceBinding_ForceRevocation(t *testing.T) {
	var sm *servicemanager.APIClient

	feature := features.New("ServiceBinding Force Revocation").
		Setup(
			func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
				resources.ImportResources(ctx, t, cfg, crsPath(frvEnvDir))
				resources.ImportResources(ctx, t, cfg, crsPath(frvBindingsDir))
				r, _ := res.New(cfg.Client().RESTConfig())
				_ = apis.AddToScheme(r.GetScheme())

				for _, name := range []string{frvRotatingName, frvPlainName} {
					sb := v1alpha1.ServiceBinding{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: cfg.Namespace()}}
					waitForResource(&sb, cfg, t, wait.WithTimeout(7*time.Minute))
				}

				// Fatal in Setup would skip Teardown and leak the environment:
				// report here, and let the assessments stop on a nil client.
				smCR, err := GetResource(cfg, frvSMName, nil, &v1beta1.ServiceManager{})
				if err != nil {
					t.Errorf("get ServiceManager %s: %v", frvSMName, err)
					return ctx
				}
				ref := smCR.GetWriteConnectionSecretToReference()
				if ref == nil {
					t.Errorf("ServiceManager %s has no writeConnectionSecretToRef", frvSMName)
					return ctx
				}
				if _, err := GetResource(cfg, ref.Name, &ref.Namespace, &corev1.Secret{}); err != nil {
					t.Errorf("get ServiceManager Secret %s/%s: %v", ref.Namespace, ref.Name, err)
					return ctx
				}
				sm = configureServiceManagerAPIClient(t, cfg, smCR)
				return ctx
			},
		).
		Assess(
			"Revocation alone deletes the retired binding and keeps the active one", func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
				requireSMClient(t, sm)
				sb := MustGetResource(t, cfg, frvRotatingName, nil, &v1alpha1.ServiceBinding{})
				b0 := xpmeta.GetExternalName(sb)
				if b0 == "" || len(sb.Status.RetiredKeys) != 0 {
					t.Fatalf("unexpected start state: external-name %q, %d retired keys", b0, len(sb.Status.RetiredKeys))
				}

				annotateServiceBinding(ctx, t, cfg, frvRotatingName, map[string]string{sbclient.ForceRotationKey: "true"})

				var b1 string
				frvPoll(ctx, t, "force-rotation retires "+b0, func(ctx context.Context) (string, error) {
					sb, err := GetResource(cfg, frvRotatingName, nil, &v1alpha1.ServiceBinding{})
					if err != nil {
						return fmt.Sprintf("get binding: %v", err), nil
					}
					b1 = xpmeta.GetExternalName(sb)
					switch {
					case b1 == b0:
						return "external-name not changed yet", nil
					case len(sb.Status.RetiredKeys) != 1 || sb.Status.RetiredKeys[0].ID != b0:
						return fmt.Sprintf("retired keys %v, want only %s", retiredIDs(sb), b0), nil
					case hasAnnotation(sb, sbclient.ForceRotationKey):
						return "force-rotation annotation still present", nil
					}
					return "", nil
				})
				t.Logf("rotated %s -> %s", b0, b1)
				// Without this, a rotation that deletes the retiree at once
				// would let smBindingGone(b0) below pass without revocation.
				if !smBindingExists(ctx, sm, b0) {
					t.Fatalf("retired binding %s no longer exists in Service Manager before force-revocation", b0)
				}

				annotateServiceBinding(ctx, t, cfg, frvRotatingName, map[string]string{sbclient.ForceRevocationKey: "true"})

				frvPoll(ctx, t, "force-revocation revokes "+b0, func(ctx context.Context) (string, error) {
					sb, err := GetResource(cfg, frvRotatingName, nil, &v1alpha1.ServiceBinding{})
					if err != nil {
						return fmt.Sprintf("get binding: %v", err), nil
					}
					if got := xpmeta.GetExternalName(sb); got != b1 {
						return "", fmt.Errorf("revocation alone rotated the active binding: external-name %s, want %s", got, b1)
					}
					switch {
					case len(sb.Status.RetiredKeys) != 0:
						return fmt.Sprintf("retired keys %v, want none", retiredIDs(sb)), nil
					case hasAnnotation(sb, sbclient.ForceRevocationKey):
						return "force-revocation annotation still present", nil
					case !smBindingGone(ctx, sm, b0):
						return b0 + " still exists in Service Manager", nil
					case !hasRevokedEvent(ctx, t, cfg, sb, b0):
						return "no " + reasonRetiredCredentialsRevoked + " event naming " + b0, nil
					}
					return "", nil
				})

				if !smBindingExists(ctx, sm, b1) {
					t.Errorf("active binding %s does not exist in Service Manager after revocation", b1)
				}
				return ctx
			},
		).
		Assess(
			"Emergency rotation with spec.rotation replaces and revokes the active binding", func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
				assessEmergencyRotation(ctx, t, cfg, sm, frvRotatingName)
				return ctx
			},
		).
		Assess(
			"Emergency rotation without spec.rotation replaces and revokes the active binding", func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
				sb := MustGetResource(t, cfg, frvPlainName, nil, &v1alpha1.ServiceBinding{})
				if sb.Spec.Rotation != nil {
					t.Fatalf("%s must not set spec.rotation", frvPlainName)
				}
				assessEmergencyRotation(ctx, t, cfg, sm, frvPlainName)
				return ctx
			},
		).
		Assess(
			"Delete both bindings", func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
				requireSMClient(t, sm)
				for _, name := range []string{frvRotatingName, frvPlainName} {
					sb := MustGetResource(t, cfg, name, nil, &v1alpha1.ServiceBinding{})
					id := xpmeta.GetExternalName(sb)
					AwaitResourceDeletionOrFail(ctx, t, cfg, sb, wait.WithTimeout(frvPollTimeout))
					if !smBindingGone(ctx, sm, id) {
						t.Errorf("binding %s of %s still exists in Service Manager after deletion", id, name)
					}
				}
				return ctx
			},
		).
		Teardown(
			func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
				// Deferred so the environment goes even when deleting the
				// bindings fails (t.Fatal runs deferred calls).
				defer DeleteResourcesIgnoreMissing(ctx, t, cfg, crsPath(frvEnvDir), wait.WithTimeout(15*time.Minute))
				DeleteResourcesIgnoreMissing(ctx, t, cfg, crsPath(frvBindingsDir), wait.WithTimeout(frvPollTimeout))
				return ctx
			},
		).Feature()

	testenv.Test(t, feature)
}

// assessEmergencyRotation requests force-rotation and force-revocation at once
// and waits until the active binding is replaced, the old one is gone in
// Service Manager, the Secret holds the new credentials and both annotations
// are removed.
//
// The order "the Secret holds the new binding before the old one is deleted"
// is guaranteed structurally: Create publishes the new credentials, and the
// deletion happens in a later reconcile's Update. This test checks only the
// final state.
func assessEmergencyRotation(ctx context.Context, t *testing.T, cfg *envconf.Config, sm *servicemanager.APIClient, name string) {
	t.Helper()
	requireSMClient(t, sm)
	sb := MustGetResource(t, cfg, name, nil, &v1alpha1.ServiceBinding{})
	old := xpmeta.GetExternalName(sb)
	if old == "" {
		t.Fatalf("%s has no external-name", name)
	}

	annotateServiceBinding(ctx, t, cfg, name, map[string]string{
		sbclient.ForceRotationKey:   "true",
		sbclient.ForceRevocationKey: "true",
	})

	var active string
	frvPoll(ctx, t, "emergency rotation of "+name, func(ctx context.Context) (string, error) {
		sb, err := GetResource(cfg, name, nil, &v1alpha1.ServiceBinding{})
		if err != nil {
			return fmt.Sprintf("get binding: %v", err), nil
		}
		active = xpmeta.GetExternalName(sb)
		switch {
		case active == old:
			return "external-name not changed yet", nil
		case len(sb.Status.RetiredKeys) != 0:
			return fmt.Sprintf("retired keys %v, want none", retiredIDs(sb)), nil
		case hasAnnotation(sb, sbclient.ForceRotationKey):
			return "force-rotation annotation still present", nil
		case hasAnnotation(sb, sbclient.ForceRevocationKey):
			return "force-revocation annotation still present", nil
		case !smBindingGone(ctx, sm, old):
			return old + " still exists in Service Manager", nil
		}
		match, err := secretMatchesBinding(ctx, t, cfg, sm, sb)
		switch {
		case err != nil:
			return "", err
		case !match:
			return "Secret does not hold the credentials of " + active, nil
		case !hasRevokedEvent(ctx, t, cfg, sb, old):
			return "no " + reasonRetiredCredentialsRevoked + " event naming " + old, nil
		}
		return "", nil
	})
	t.Logf("%s: emergency rotation %s -> %s", name, old, active)
}

// requireSMClient stops the assessment when Setup could not build the
// Service Manager client; Teardown still runs.
func requireSMClient(t *testing.T, sm *servicemanager.APIClient) {
	t.Helper()
	if sm == nil {
		t.Fatalf("no Service Manager client for %s (see Setup errors)", frvSMName)
	}
}

// frvPoll polls cond until it reports no unmet condition, for up to
// frvPollTimeout. cond returns a description of the first unmet condition
// (empty when done), or an error for a state that cannot recover. On timeout
// or error the assessment fails with the last description.
func frvPoll(ctx context.Context, t *testing.T, what string, cond func(ctx context.Context) (string, error)) {
	t.Helper()
	last := "not evaluated"
	err := wait.For(func(ctx context.Context) (bool, error) {
		unmet, err := cond(ctx)
		if err != nil {
			return false, err
		}
		last = unmet
		return unmet == "", nil
	}, wait.WithContext(ctx), wait.WithTimeout(frvPollTimeout), wait.WithInterval(frvPollInterval))
	if err != nil {
		t.Fatalf("%s: %v (last unmet condition: %s)", what, err, last)
	}
}

// annotateServiceBinding sets the given annotations with a merge patch,
// replacing existing values.
func annotateServiceBinding(ctx context.Context, t *testing.T, cfg *envconf.Config, name string, annotations map[string]string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": annotations}})
	if err != nil {
		t.Fatalf("marshal annotation patch: %v", err)
	}
	sb := &v1alpha1.ServiceBinding{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if err := cfg.Client().Resources().Patch(ctx, sb, k8s.Patch{PatchType: types.MergePatchType, Data: data}); err != nil {
		t.Fatalf("annotate %s: %v", name, err)
	}
}

func hasAnnotation(obj k8s.Object, key string) bool {
	_, ok := obj.GetAnnotations()[key]
	return ok
}

func retiredIDs(sb *v1alpha1.ServiceBinding) []string {
	ids := make([]string, 0, len(sb.Status.RetiredKeys))
	for _, k := range sb.Status.RetiredKeys {
		ids = append(ids, k.ID)
	}
	return ids
}

// hasRevokedEvent reports whether obj has a RetiredCredentialsRevoked event
// whose message names the binding id.
func hasRevokedEvent(ctx context.Context, t *testing.T, cfg *envconf.Config, obj k8s.Object, id string) bool {
	for _, e := range eventsFor(ctx, t, cfg, obj) {
		if e.Type == corev1.EventTypeNormal && e.Reason == reasonRetiredCredentialsRevoked && strings.Contains(e.Message, id) {
			return true
		}
	}
	return false
}

// eventsFor lists the events of obj in all namespaces: events of
// cluster-scoped objects are recorded in the default namespace.
func eventsFor(ctx context.Context, t *testing.T, cfg *envconf.Config, obj k8s.Object) []corev1.Event {
	list := &corev1.EventList{}
	selector := fmt.Sprintf("involvedObject.name=%s,involvedObject.kind=%s", obj.GetName(), "ServiceBinding")
	if err := cfg.Client().Resources().List(ctx, list, res.WithFieldSelector(selector)); err != nil {
		t.Logf("list events of %s: %v", obj.GetName(), err)
		return nil
	}
	return list.Items
}

// smBindingGone reports whether Service Manager answers 404 for the binding.
// Any other answer, including errors, counts as not gone.
func smBindingGone(ctx context.Context, sm *servicemanager.APIClient, id string) bool {
	_, resp, err := sm.ServiceBindingsAPI.GetServiceBindingById(ctx, id).Execute()
	return err != nil && resp != nil && resp.StatusCode == http.StatusNotFound
}

func smBindingExists(ctx context.Context, sm *servicemanager.APIClient, id string) bool {
	_, resp, err := sm.ServiceBindingsAPI.GetServiceBindingById(ctx, id).Execute()
	return err == nil && resp != nil && resp.StatusCode == http.StatusOK
}

// secretMatchesBinding reports whether the connection Secret of sb holds the
// credentials Service Manager returns for its external-name. It logs no
// credential values.
func secretMatchesBinding(ctx context.Context, t *testing.T, cfg *envconf.Config, sm *servicemanager.APIClient, sb *v1alpha1.ServiceBinding) (bool, error) {
	id := xpmeta.GetExternalName(sb)
	binding, _, err := sm.ServiceBindingsAPI.GetServiceBindingById(ctx, id).Execute()
	if err != nil {
		t.Logf("get binding %s from Service Manager: %v", id, err)
		return false, nil
	}
	apiCreds, err := jsonRoundTrip(binding.Credentials)
	if err != nil || len(apiCreds) == 0 {
		t.Logf("binding %s: Service Manager returned no usable credentials", id)
		return false, nil
	}

	ref := sb.GetWriteConnectionSecretToReference()
	if ref == nil {
		return false, fmt.Errorf("%s has no writeConnectionSecretToRef", sb.GetName())
	}
	secret, err := GetResource(cfg, ref.Name, &ref.Namespace, &corev1.Secret{})
	if err != nil {
		t.Logf("get Secret %s/%s: %v", ref.Namespace, ref.Name, err)
		return false, nil
	}
	var secretCreds map[string]any
	if err := json.Unmarshal(secret.Data[providerv1alpha1.RawBindingKey], &secretCreds); err != nil {
		t.Logf("Secret %s/%s: key %s is no JSON object", ref.Namespace, ref.Name, providerv1alpha1.RawBindingKey)
		return false, nil
	}
	return reflect.DeepEqual(apiCreds, secretCreds), nil
}

func jsonRoundTrip(in map[string]any) (map[string]any, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, json.Unmarshal(b, &out)
}
