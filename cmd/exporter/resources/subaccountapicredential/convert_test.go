package subaccountapicredential

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/SAP/xp-clifford/yaml"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	v2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/sap/crossplane-provider-btp/apis/security/v1alpha1"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/btpcli"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources"
	"github.com/stretchr/testify/require"
	"k8s.io/utils/ptr"
	sigsyaml "sigs.k8s.io/yaml"
)

const (
	testSubaccountID = "85575cf9-c9a1-4a4d-8e4e-b0bb14551aab"
	testCredName     = "export-probe"
)

type stubEventHandler struct{ warnings []error }

func (s *stubEventHandler) Warn(err error)           { s.warnings = append(s.warnings, err) }
func (s *stubEventHandler) Resource(resource.Object) {}
func (s *stubEventHandler) Stop()                    {}

func newCredential(c *btpcli.ApiCredential) *subaccountApiCredential {
	return &subaccountApiCredential{
		apiCredential:       c,
		ResourceWithComment: yaml.NewResourceWithComment(nil),
	}
}

// requireNoSecretMaterial fails if any secret value or secret-bearing field name
// appears in the emitted YAML.
func requireNoSecretMaterial(t *testing.T, obj resource.Object) {
	t.Helper()
	out, err := sigsyaml.Marshal(obj)
	require.NoError(t, err)
	rendered := strings.ToLower(string(out))
	for _, secret := range []string{
		"export-probe$2f8i-secretsecretsecret=",
		"-----begin rsa private key-----",
		"clientsecret", "privatekey", "tokenurl", "apiurl",
	} {
		require.NotContains(t, rendered, strings.ToLower(secret),
			"emitted YAML must never contain secret material or secret-bearing field names")
	}
}

func TestConvertSubaccountApiCredentialResource(t *testing.T) {
	t.Parallel()

	t.Run("all required fields present", func(t *testing.T) {
		c := newCredential(&btpcli.ApiCredential{
			SubaccountID:   testSubaccountID,
			Name:           testCredName,
			ReadOnly:       true,
			CredentialType: "secret",
		})
		result := convertSubaccountApiCredentialResource(t.Context(), nil, c, nil, false)
		cr := result.Resource().(*v1alpha1.SubaccountApiCredential)

		require.Equal(t, v1alpha1.SubaccountApiCredential_Kind, cr.Kind)
		require.Equal(t, testSubaccountID+"/"+testCredName, cr.Annotations["crossplane.io/external-name"])
		require.Equal(t, testCredName, ptr.Deref(cr.Spec.ForProvider.Name, ""))
		require.Equal(t, true, ptr.Deref(cr.Spec.ForProvider.ReadOnly, false))
		require.Equal(t, testSubaccountID, ptr.Deref(cr.Spec.ForProvider.SubaccountID, ""))
		require.Equal(t, v2.ManagementPolicies{v2.ManagementActionObserve}, cr.Spec.ManagementPolicies)
		require.Nil(t, cr.Spec.ForProvider.SubaccountRef)
	})

	t.Run("missing name warns", func(t *testing.T) {
		c := newCredential(&btpcli.ApiCredential{SubaccountID: testSubaccountID})
		result := convertSubaccountApiCredentialResource(t.Context(), nil, c, nil, false)
		comment, has := result.Comment()
		require.True(t, has)
		require.Contains(t, comment, resources.WarnMissingExternalName)
	})

	t.Run("missing subaccount id warns", func(t *testing.T) {
		c := newCredential(&btpcli.ApiCredential{Name: testCredName})
		result := convertSubaccountApiCredentialResource(t.Context(), nil, c, nil, false)
		comment, has := result.Comment()
		require.True(t, has)
		require.Contains(t, comment, resources.WarnMissingSubaccountGuid)
	})
}

// The emitted YAML must never contain secret material, on either emission path
// (reference resolution off, and on where resolution fails and the inline ID is
// kept).
func TestConvertNeverEmitsSecretMaterial(t *testing.T) {
	t.Parallel()

	t.Run("resolveReferences=false", func(t *testing.T) {
		c := newCredential(&btpcli.ApiCredential{
			SubaccountID:   testSubaccountID,
			Name:           testCredName,
			ReadOnly:       false,
			CredentialType: "secret",
		})
		result := convertSubaccountApiCredentialResource(t.Context(), nil, c, nil, false)
		requireNoSecretMaterial(t, result.Resource())
	})

	t.Run("resolveReferences=true, resolution fails", func(t *testing.T) {
		// Empty SubaccountID makes GetK8sResourceNameByID return a deterministic
		// error, exercising the resolve-failure warning branch without a BTP session.
		c := newCredential(&btpcli.ApiCredential{
			Name:           testCredName,
			ReadOnly:       false,
			CredentialType: "secret",
		})
		eh := &stubEventHandler{}
		result := convertSubaccountApiCredentialResource(t.Context(), nil, c, eh, true)
		requireNoSecretMaterial(t, result.Resource())
		require.NotEmpty(t, eh.warnings)
	})
}

// Secret keys in a CLI list response must be dropped at the unmarshal boundary.
// ApiCredential has no field for them and json.Unmarshal discards unknown keys.
func TestApiCredentialUnmarshalDropsSecretKeys(t *testing.T) {
	t.Parallel()

	raw := `[{
		"name": "export-probe",
		"read-only": false,
		"credential-type": "secret",
		"client-secret": "export-probe$2f8I-SECRETSECRETSECRET=",
		"clientId": "sb-read-only!a123",
		"key": "-----BEGIN RSA PRIVATE KEY-----LEAKED-----END RSA PRIVATE KEY-----",
		"tokenurl": "https://leak.example/oauth/token",
		"apiurl": "https://leak.example"
	}]`

	var creds []btpcli.ApiCredential
	require.NoError(t, json.Unmarshal([]byte(raw), &creds))
	require.Len(t, creds, 1)

	require.Equal(t, testCredName, creds[0].Name)
	require.False(t, creds[0].ReadOnly)

	c := newCredential(&creds[0])
	c.apiCredential.SubaccountID = testSubaccountID
	result := convertSubaccountApiCredentialResource(t.Context(), nil, c, nil, false)
	requireNoSecretMaterial(t, result.Resource())
}
