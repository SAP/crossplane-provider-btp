package subaccountapicredential

import (
	"context"

	"github.com/SAP/xp-clifford/cli/export"
	"github.com/SAP/xp-clifford/erratt"
	"github.com/SAP/xp-clifford/yaml"
	v2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/sap/crossplane-provider-btp/apis/security/v1alpha1"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/btpcli"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources/subaccount"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

// convert sets only Name, ReadOnly and the subaccount reference. Every other
// field, including CertificatePassed, is left unset, so no credential material
// can reach the output.
func convertSubaccountApiCredentialResource(ctx context.Context, btpClient *btpcli.BtpCli, c *subaccountApiCredential, eventHandler export.EventHandler, resolveReferences bool) *yaml.ResourceWithComment {
	resourceName := c.GenerateK8sResourceName()
	externalName := c.GetExternalName()

	parameters := v1alpha1.SubaccountApiCredentialParameters{
		Name:     ptr.To(c.apiCredential.Name),
		ReadOnly: ptr.To(c.apiCredential.ReadOnly),
	}
	if c.apiCredential.SubaccountID != "" {
		parameters.SubaccountID = ptr.To(c.apiCredential.SubaccountID)
	}

	cr := &v1alpha1.SubaccountApiCredential{
		TypeMeta: metav1.TypeMeta{
			Kind:       v1alpha1.SubaccountApiCredential_Kind,
			APIVersion: v1alpha1.CRDGroupVersion.String(),
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: resourceName,
			Annotations: map[string]string{
				"crossplane.io/external-name": externalName,
			},
		},
		Spec: v1alpha1.SubaccountApiCredentialSpec{
			ClusterManagedResourceSpec: v2.ClusterManagedResourceSpec{
				ManagementPolicies: []v2.ManagementAction{v2.ManagementActionObserve},
			},
			ForProvider: parameters,
		},
	}

	result := yaml.NewResourceWithComment(cr)
	result.CloneComment(c)

	if c.apiCredential.Name == "" {
		result.AddComment(resources.WarnMissingExternalName)
	}
	if c.apiCredential.SubaccountID == "" {
		result.AddComment(resources.WarnMissingSubaccountGuid)
	}
	if resourceName == resources.UndefinedName {
		result.AddComment(resources.WarnUndefinedResourceName)
	}
	if externalName == resources.UndefinedExternalName {
		result.AddComment(resources.WarnUndefinedExternalName)
	}

	if resolveReferences {
		if err := resolveReference(ctx, btpClient, &cr.Spec.ForProvider); err != nil {
			eventHandler.Warn(erratt.Errorf("cannot resolve subaccount reference: %w", err).With("api credential", c.GetID()))
			result.AddComment(resources.WarnCannotResolveSubaccount + ": " + c.apiCredential.SubaccountID)
		}
	}

	return result
}

func resolveReference(ctx context.Context, btpClient *btpcli.BtpCli, spec *v1alpha1.SubaccountApiCredentialParameters) error {
	name, err := subaccount.GetK8sResourceNameByID(ctx, btpClient, ptr.Deref(spec.SubaccountID, ""))
	if err != nil {
		return err
	}
	spec.SubaccountRef = &v2.Reference{Name: name}
	spec.SubaccountID = nil
	return nil
}
