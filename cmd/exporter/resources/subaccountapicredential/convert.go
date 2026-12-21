package subaccountapicredential

import (
	"context"
	"fmt"
	"strings"

	"github.com/SAP/xp-clifford/cli/export"
	"github.com/SAP/xp-clifford/yaml"
	xpv1 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/sap/crossplane-provider-btp/apis/security/v1alpha1"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/btpcli"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources/subaccount"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

const (
	connectionSecretNamespace = "default"
	todoSecretNameValue       = " # TODO: replace with the name of the connection Secret"
	todoSecretNamespaceValue  = " # TODO: replace with the namespace of the connection Secret"
)

type credentialType int

const (
	credentialTypeUnknown credentialType = iota
	credentialTypeSecret
	credentialTypeCertificate
)

// classifyCredentialType maps the 'credential-type' value reported by the btp CLI.
// The CLI reports "secret" and "client certificate"; "x509" is accepted as an
// alternative certificate value. Any other value, including an empty one, is
// unknown so that it is never silently treated as secret-based.
func classifyCredentialType(value string) credentialType {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "secret":
		return credentialTypeSecret
	case "client certificate", "x509":
		return credentialTypeCertificate
	default:
		return credentialTypeUnknown
	}
}

// convertApiCredentialResource exports metadata only. Secret material is never
// available here and certificatePassed is not set, so the exported resource cannot
// carry credentials. spec.writeConnectionSecretToRef is only a placeholder whose
// values embed a TODO marker, as the YAML output cannot hold inline comments.
func convertApiCredentialResource(ctx context.Context, client *btpcli.BtpCli, credential *apiCredential, resourceName string, handler export.EventHandler, resolveReferences bool) *yaml.ResourceWithComment {
	parameters := v1alpha1.SubaccountApiCredentialParameters{
		SubaccountID: ptr.To(credential.SubaccountID),
	}
	if credential.ReadOnly != nil {
		parameters.ReadOnly = ptr.To(*credential.ReadOnly)
	}
	if credential.Name != "" {
		parameters.Name = ptr.To(credential.Name)
	}
	cr := &v1alpha1.SubaccountApiCredential{
		TypeMeta: metav1.TypeMeta{
			Kind:       v1alpha1.SubaccountApiCredential_Kind,
			APIVersion: v1alpha1.CRDGroupVersion.String(),
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: resourceName,
		},
		Spec: v1alpha1.SubaccountApiCredentialSpec{
			ClusterManagedResourceSpec: xpv1.ClusterManagedResourceSpec{
				ManagementPolicies: []xpv1.ManagementAction{xpv1.ManagementActionObserve},
				WriteConnectionSecretToReference: &xpv1.SecretReference{
					Name:      credential.Name + "-secret" + todoSecretNameValue,
					Namespace: connectionSecretNamespace + todoSecretNamespaceValue,
				},
			},
			ForProvider: parameters,
		},
	}
	result := yaml.NewResourceWithComment(cr)
	result.CloneComment(credential)
	result.AddComment(resources.WarnApiCredentialNotUsable)
	result.AddComment(resources.TodoApiCredentialSecretName)
	result.AddComment(resources.TodoApiCredentialSecretNamespace)
	if credential.ReadOnly == nil {
		result.AddComment(resources.WarnApiCredentialReadOnlyUnknown)
	}
	switch classifyCredentialType(credential.CredentialType) {
	case credentialTypeSecret:
	case credentialTypeCertificate:
		result.AddComment(resources.WarnApiCredentialCertificate)
	default:
		handler.Warn(fmt.Errorf("API credential %s has unknown credential type %q", credential.GetID(), credential.CredentialType))
		result.AddComment(fmt.Sprintf(resources.WarnApiCredentialTypeUnknown, credential.CredentialType))
	}
	if credential.SubaccountID == "" {
		result.AddComment(resources.WarnMissingSubaccountGuid)
	}
	if credential.Name == "" {
		result.AddComment(resources.WarnMissingApiCredentialName)
	}
	if cr.Name == resources.UndefinedName {
		result.AddComment(resources.WarnUndefinedResourceName)
	}
	if credential.GetExternalName() == resources.UndefinedExternalName {
		result.AddComment(resources.WarnUndefinedExternalName)
	}
	if resolveReferences {
		name, err := subaccount.GetK8sResourceNameByID(ctx, client, credential.SubaccountID)
		if err != nil {
			handler.Warn(fmt.Errorf("cannot resolve subaccount reference for API credential %s: %w", credential.GetID(), err))
			result.AddComment(resources.WarnCannotResolveSubaccount + ": " + credential.SubaccountID)
		} else if name == resources.UndefinedName {
			handler.Warn(fmt.Errorf("cannot resolve subaccount reference for API credential %s: resource name is undefined", credential.GetID()))
			result.AddComment(resources.WarnCannotResolveSubaccount + ": " + credential.SubaccountID)
		} else {
			cr.Spec.ForProvider.SubaccountRef = &xpv1.Reference{Name: name}
			cr.Spec.ForProvider.SubaccountID = nil
		}
	}
	return result
}
