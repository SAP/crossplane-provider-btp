package rolecollectionassignment

import (
	"testing"

	"github.com/SAP/xp-clifford/yaml"
	xpv1 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/stretchr/testify/require"

	"github.com/sap/crossplane-provider-btp/apis/security/v1alpha1"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources"
)

func TestConvertRoleCollectionAssignmentResource(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name               string
		origin             string
		userName           string
		roleCollectionName string
		subaccountGUID     string
		externalName       string
		resourceName       string
		wantComments       []string
	}{
		{
			name:               "complete assignment carries empty api credential reference and todo",
			origin:             "sap.default",
			userName:           "jane.doe@example.com",
			roleCollectionName: "Subaccount Administrator",
			subaccountGUID:     "sa-one",
			externalName:       "sap.default/jane.doe@example.com/Subaccount Administrator",
			resourceName:       "subaccount-administrator.sap.default.jane.doe-at-example.com.sa-one",
			wantComments:       []string{"TODO: provide xsuaa credentials"},
		},
		{
			name:               "same user via another origin yields a distinct resource name",
			origin:             "custom-idp",
			userName:           "jane.doe@example.com",
			roleCollectionName: "Subaccount Administrator",
			subaccountGUID:     "sa-one",
			externalName:       "custom-idp/jane.doe@example.com/Subaccount Administrator",
			resourceName:       "subaccount-administrator.custom-idp.jane.doe-at-example.com.sa-one",
			wantComments:       []string{"TODO: provide xsuaa credentials"},
		},
		{
			name:               "missing origin yields undefined external name and warning",
			userName:           "jane.doe@example.com",
			roleCollectionName: "Subaccount Administrator",
			subaccountGUID:     "sa-one",
			externalName:       resources.UndefinedExternalName,
			resourceName:       "subaccount-administrator.jane.doe-at-example.com.sa-one",
			wantComments: []string{
				resources.WarnMissingAssignmentOrigin,
				resources.WarnUndefinedExternalName,
				"TODO: provide xsuaa credentials",
			},
		},
		{
			name:           "missing user and role collection yields undefined names and warnings",
			origin:         "sap.default",
			subaccountGUID: "sa-one",
			externalName:   resources.UndefinedExternalName,
			resourceName:   resources.UndefinedName,
			wantComments: []string{
				resources.WarnMissingAssignmentUser,
				resources.WarnMissingRoleCollectionName,
				resources.WarnUndefinedResourceName,
				resources.WarnUndefinedExternalName,
				"TODO: provide xsuaa credentials",
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := &roleCollectionAssignment{
				origin:              tt.origin,
				userName:            tt.userName,
				roleCollectionName:  tt.roleCollectionName,
				subaccountGUID:      tt.subaccountGUID,
				ResourceWithComment: yaml.NewResourceWithComment(nil),
			}

			result := convertRoleCollectionAssignmentResource(a)
			cr := result.Resource().(*v1alpha1.RoleCollectionAssignment)

			require.Equal(t, v1alpha1.RoleCollectionAssignmentKind, cr.Kind)
			require.Equal(t, "security.btp.sap.crossplane.io/v1alpha1", cr.APIVersion)
			require.Equal(t, tt.externalName, cr.Annotations["crossplane.io/external-name"])
			require.Equal(t, tt.resourceName, cr.Name)
			require.Equal(t, tt.origin, cr.Spec.ForProvider.Origin)
			require.Equal(t, tt.userName, cr.Spec.ForProvider.UserName)
			require.Equal(t, tt.roleCollectionName, cr.Spec.ForProvider.RoleCollectionName)
			require.Empty(t, cr.Spec.ForProvider.GroupName)
			require.Equal(t, xpv1.ManagementPolicies{xpv1.ManagementActionObserve}, cr.Spec.ManagementPolicies)
			require.Equal(t, &xpv1.Reference{Name: ""}, cr.Spec.SubaccountApiCredentialRef)

			comment, hasComment := result.Comment()
			require.True(t, hasComment)
			for _, want := range tt.wantComments {
				require.Contains(t, comment, want)
			}
		})
	}
}
