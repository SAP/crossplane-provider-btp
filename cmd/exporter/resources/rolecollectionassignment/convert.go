package rolecollectionassignment

import (
	"github.com/SAP/xp-clifford/yaml"
	xpv1 "github.com/crossplane/crossplane/apis/v2/core/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sap/crossplane-provider-btp/apis/security/v1alpha1"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources"
)

// convertRoleCollectionAssignmentResource builds the RoleCollectionAssignment
// manifest. The resource name is passed in because it has to be unique across
// all exported assignments, which only the caller can ensure.
func convertRoleCollectionAssignmentResource(a *roleCollectionAssignment, resourceName string) *yaml.ResourceWithComment {
	externalName := a.GetExternalName()

	spec := v1alpha1.RoleCollectionAssignmentSpec{
		ClusterManagedResourceSpec: xpv1.ClusterManagedResourceSpec{
			ManagementPolicies: []xpv1.ManagementAction{xpv1.ManagementActionObserve},
		},
		ForProvider: v1alpha1.RoleCollectionAssignmentParameters{
			Origin:             a.origin,
			UserName:           a.userName,
			RoleCollectionName: a.roleCollectionName,
			// GroupName is intentionally left empty: only user assignments are
			// exported. The XValidation rule allows exactly one of userName/groupName.
		},
	}

	// A RoleCollectionAssignment needs xsuaa credentials for its subaccount,
	// supplied either inline via apiCredentials or by reference via
	// subaccountApiCredentialRef. The exporter emits neither; an empty reference
	// placeholder would be resolved by Crossplane and block reconciliation even
	// when apiCredentials are set, so both are omitted and the TODO below tells
	// the user to supply one.

	cr := &v1alpha1.RoleCollectionAssignment{
		TypeMeta: metav1.TypeMeta{
			Kind:       v1alpha1.RoleCollectionAssignmentKind,
			APIVersion: v1alpha1.CRDGroupVersion.String(),
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: resourceName,
			Annotations: map[string]string{
				"crossplane.io/external-name": externalName,
			},
		},
		Spec: spec,
	}

	result := yaml.NewResourceWithComment(cr)
	result.CloneComment(a)

	result.AddComment("TODO: provide xsuaa credentials for this subaccount, either by setting apiCredentials or by adding a subaccountApiCredentialRef to a SubaccountApiCredential (readOnly: false); neither is exported")

	if a.origin == "" {
		result.AddComment(resources.WarnMissingAssignmentOrigin)
	}
	if a.userName == "" {
		result.AddComment(resources.WarnMissingAssignmentUser)
	}
	if a.roleCollectionName == "" {
		result.AddComment(resources.WarnMissingRoleCollectionName)
	}
	if !a.hasMissingSegment() && a.hasInvalidSegment() {
		result.AddComment(resources.WarnInvalidAssignmentSegment)
	}
	if resourceName == resources.UndefinedName {
		result.AddComment(resources.WarnUndefinedResourceName)
	}
	if externalName == resources.UndefinedExternalName {
		result.AddComment(resources.WarnUndefinedExternalName)
	}
	return result
}
