package subaccountapicredential

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/SAP/xp-clifford/yaml"
	xpv1 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/sap/crossplane-provider-btp/apis/security/v1alpha1"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/btpcli"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources"
	"github.com/stretchr/testify/require"
	"k8s.io/utils/ptr"
)

const (
	sentinelSecret      = "SENTINEL-CLIENT-SECRET"
	sentinelKey         = "SENTINEL-PRIVATE-KEY"
	sentinelCertificate = "SENTINEL-CERTIFICATE"
	sentinelClientID    = "SENTINEL-CLIENT-ID"
	sentinelTokenURL    = "https://sentinel-token-url.example.com/oauth/token"
	sentinelAPIURL      = "https://sentinel-api-url.example.com"
)

func assertNoSecretMaterial(t *testing.T, cr *v1alpha1.SubaccountApiCredential) {
	t.Helper()
	require.Nil(t, cr.Spec.ForProvider.CertificatePassed)
	require.Nil(t, cr.Spec.InitProvider.CertificatePassed)
	data, err := json.Marshal(cr)
	require.NoError(t, err)
	for _, sentinel := range []string{sentinelSecret, sentinelKey, sentinelCertificate, sentinelClientID, sentinelTokenURL, sentinelAPIURL} {
		require.NotContains(t, string(data), sentinel)
	}
}

func TestUnmarshalDropsSecretMaterial(t *testing.T) {
	t.Parallel()
	raw := `[{"credential-type":"client certificate","tokenurl":"` + sentinelTokenURL + `","clientId":"` + sentinelClientID +
		`","apiurl":"` + sentinelAPIURL + `","clientsecret":"` + sentinelSecret + `","key":"` + sentinelKey +
		`","certificate":"` + sentinelCertificate + `","name":"cred","read-only":true}]`
	var credentials []btpcli.ApiCredential
	require.NoError(t, json.Unmarshal([]byte(raw), &credentials))
	require.Equal(t, []btpcli.ApiCredential{{Name: "cred", ReadOnly: ptr.To(true), CredentialType: "client certificate"}}, credentials)

	credential := &apiCredential{
		ApiCredential:       &credentials[0],
		SubaccountID:        "sa-one",
		ResourceWithComment: yaml.NewResourceWithComment(nil),
	}
	result := convertApiCredentialResource(t.Context(), nil, credential, credential.GenerateK8sResourceName(), &recordingHandler{}, false)
	assertNoSecretMaterial(t, result.Resource().(*v1alpha1.SubaccountApiCredential))
}

func TestConvertApiCredentialResource(t *testing.T) {
	t.Parallel()
	credential := &apiCredential{
		SubaccountID:        "sa-one",
		ApiCredential:       &btpcli.ApiCredential{Name: "cred", CredentialType: "secret", ReadOnly: ptr.To(false)},
		ResourceWithComment: yaml.NewResourceWithComment(nil),
	}
	handler := &recordingHandler{}
	result := convertApiCredentialResource(t.Context(), nil, credential, credential.GenerateK8sResourceName(), handler, false)
	require.Empty(t, handler.warnings)
	cr := result.Resource().(*v1alpha1.SubaccountApiCredential)
	require.Equal(t, "SubaccountApiCredential", cr.Kind)
	require.Equal(t, "security.btp.sap.crossplane.io/v1alpha1", cr.APIVersion)
	require.Equal(t, "cred.sa-one", cr.Name)
	require.Equal(t, xpv1.ManagementPolicies{xpv1.ManagementActionObserve}, cr.Spec.ManagementPolicies)
	require.Equal(t, v1alpha1.SubaccountApiCredentialParameters{
		SubaccountID: ptr.To("sa-one"), Name: ptr.To("cred"), ReadOnly: ptr.To(false),
	}, cr.Spec.ForProvider)
	require.Equal(t, &xpv1.SecretReference{
		Name:      "cred-secret # TODO: replace with the name of the connection Secret",
		Namespace: "default # TODO: replace with the namespace of the connection Secret",
	}, cr.Spec.WriteConnectionSecretToReference)
	assertNoSecretMaterial(t, cr)
	comment, hasComment := result.Comment()
	require.True(t, hasComment)
	require.Contains(t, comment, resources.WarnApiCredentialNotUsable)
	require.Contains(t, comment, resources.TodoApiCredentialSecretName)
	require.Contains(t, comment, resources.TodoApiCredentialSecretNamespace)
	require.NotContains(t, comment, resources.WarnApiCredentialCertificate)
	require.NotContains(t, comment, resources.WarnApiCredentialReadOnlyUnknown)
	require.NotContains(t, comment, "credential type of this API credential is unknown")
}

func TestApiCredentialTypeWarnings(t *testing.T) {
	t.Parallel()
	const (
		secret = iota
		certificate
		unknown
	)
	for _, tt := range []struct {
		credentialType string
		want           int
	}{
		{credentialType: "secret", want: secret},
		{credentialType: "SECRET", want: secret},
		{credentialType: " secret ", want: secret},
		{credentialType: "client certificate", want: certificate},
		{credentialType: "Client Certificate", want: certificate},
		{credentialType: "x509", want: certificate},
		{credentialType: "X509", want: certificate},
		{credentialType: "", want: unknown},
		{credentialType: "binding-secret", want: unknown},
		{credentialType: "something-new", want: unknown},
	} {
		t.Run(tt.credentialType, func(t *testing.T) {
			t.Parallel()
			credential := &apiCredential{
				SubaccountID:        "sa-one",
				ApiCredential:       &btpcli.ApiCredential{Name: "cred", CredentialType: tt.credentialType, ReadOnly: ptr.To(false)},
				ResourceWithComment: yaml.NewResourceWithComment(nil),
			}
			handler := &recordingHandler{}
			result := convertApiCredentialResource(t.Context(), nil, credential, credential.GenerateK8sResourceName(), handler, false)
			assertNoSecretMaterial(t, result.Resource().(*v1alpha1.SubaccountApiCredential))
			comment, _ := result.Comment()
			unknownWarning := fmt.Sprintf(resources.WarnApiCredentialTypeUnknown, tt.credentialType)

			switch tt.want {
			case secret:
				require.NotContains(t, comment, resources.WarnApiCredentialCertificate)
				require.NotContains(t, comment, unknownWarning)
				require.Empty(t, handler.warnings)
			case certificate:
				require.Contains(t, comment, resources.WarnApiCredentialCertificate)
				require.NotContains(t, comment, unknownWarning)
				require.Empty(t, handler.warnings)
			case unknown:
				require.NotContains(t, comment, resources.WarnApiCredentialCertificate)
				require.Contains(t, comment, unknownWarning)
				require.Len(t, handler.warnings, 1)
				require.ErrorContains(t, handler.warnings[0], fmt.Sprintf("unknown credential type %q", tt.credentialType))
			}
		})
	}
}

func TestReadOnlyFromJSON(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		raw      string
		expected *bool
	}{
		{name: "explicit true", raw: `{"name":"cred","read-only":true}`, expected: ptr.To(true)},
		{name: "explicit false", raw: `{"name":"cred","read-only":false}`, expected: ptr.To(false)},
		{name: "omitted", raw: `{"name":"cred"}`, expected: nil},
		{name: "null", raw: `{"name":"cred","read-only":null}`, expected: nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var credential btpcli.ApiCredential
			require.NoError(t, json.Unmarshal([]byte(tt.raw), &credential))
			require.Equal(t, tt.expected, credential.ReadOnly)

			wrapped := &apiCredential{
				ApiCredential:       &credential,
				SubaccountID:        "sa-one",
				ResourceWithComment: yaml.NewResourceWithComment(nil),
			}
			result := convertApiCredentialResource(t.Context(), nil, wrapped, wrapped.GenerateK8sResourceName(), &recordingHandler{}, false)
			cr := result.Resource().(*v1alpha1.SubaccountApiCredential)
			require.Equal(t, tt.expected, cr.Spec.ForProvider.ReadOnly)

			data, err := json.Marshal(cr.Spec.ForProvider)
			require.NoError(t, err)
			comment, _ := result.Comment()
			if tt.expected == nil {
				require.NotContains(t, string(data), "readOnly")
				require.Contains(t, comment, resources.WarnApiCredentialReadOnlyUnknown)
			} else {
				require.Contains(t, string(data), "readOnly")
				require.NotContains(t, comment, resources.WarnApiCredentialReadOnlyUnknown)
			}
		})
	}
}

func TestConvertCertificateApiCredential(t *testing.T) {
	t.Parallel()
	credential := &apiCredential{
		SubaccountID:        "sa-one",
		ApiCredential:       &btpcli.ApiCredential{Name: "cert-cred", CredentialType: "client certificate", ReadOnly: ptr.To(true)},
		ResourceWithComment: yaml.NewResourceWithComment(nil),
	}
	result := convertApiCredentialResource(t.Context(), nil, credential, credential.GenerateK8sResourceName(), &recordingHandler{}, false)
	cr := result.Resource().(*v1alpha1.SubaccountApiCredential)
	require.Equal(t, ptr.To(true), cr.Spec.ForProvider.ReadOnly)
	assertNoSecretMaterial(t, cr)
	comment, _ := result.Comment()
	require.Contains(t, comment, resources.WarnApiCredentialNotUsable)
	require.Contains(t, comment, resources.WarnApiCredentialCertificate)
}

func TestApiCredentialWarnings(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name         string
		subaccountID string
		credName     string
		warnings     []string
	}{
		{name: "missing subaccount", credName: "cred", warnings: []string{resources.WarnMissingSubaccountGuid, resources.WarnUndefinedResourceName, resources.WarnUndefinedExternalName}},
		{name: "missing name", subaccountID: "sa-one", warnings: []string{resources.WarnMissingApiCredentialName, resources.WarnUndefinedResourceName, resources.WarnUndefinedExternalName}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			credential := &apiCredential{
				SubaccountID:        tt.subaccountID,
				ApiCredential:       &btpcli.ApiCredential{Name: tt.credName},
				ResourceWithComment: yaml.NewResourceWithComment(nil),
			}
			result := convertApiCredentialResource(t.Context(), nil, credential, credential.GenerateK8sResourceName(), &recordingHandler{}, false)
			comment, _ := result.Comment()
			for _, warning := range tt.warnings {
				require.Contains(t, comment, warning)
			}
		})
	}
}

func TestApiCredentialReferenceFailureRetainsSubaccountID(t *testing.T) {
	t.Parallel()
	credential := &apiCredential{
		ApiCredential:       &btpcli.ApiCredential{Name: "cred", CredentialType: "secret"},
		ResourceWithComment: yaml.NewResourceWithComment(nil),
	}
	handler := &recordingHandler{}
	result := convertApiCredentialResource(t.Context(), nil, credential, credential.GenerateK8sResourceName(), handler, true)
	cr := result.Resource().(*v1alpha1.SubaccountApiCredential)
	require.Equal(t, ptr.To(""), cr.Spec.ForProvider.SubaccountID)
	require.Nil(t, cr.Spec.ForProvider.SubaccountRef)
	require.Len(t, handler.warnings, 1)
	require.ErrorContains(t, handler.warnings[0], "cannot resolve subaccount reference")
	comment, _ := result.Comment()
	require.Contains(t, comment, resources.WarnCannotResolveSubaccount)
}
