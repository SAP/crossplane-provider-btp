package subaccountapicredential

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SAP/xp-clifford/cli/export"
	"github.com/SAP/xp-clifford/yaml"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/sap/crossplane-provider-btp/apis/security/v1alpha1"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/btpcli"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestApiCredentialSelection(t *testing.T) {
	viper.Reset()
	t.Cleanup(func() {
		viper.Reset()
		credentialCache = nil
	})
	viper.Set("subaccount", []string{".*"})
	client := btpcli.NewClient(fakeBTPCLI(t))
	for _, tt := range []struct {
		name      string
		selector  []string
		selectAll bool
		wantIDs   []string
	}{
		{name: "all", selectAll: true, wantIDs: []string{"sa-one/cert-cred", "sa-one/cred", "sa-two/cred"}},
		{name: "name regex", selector: []string{"^cred$"}, wantIDs: []string{"sa-one/cred", "sa-two/cred"}},
		{name: "compound ID", selector: []string{"sa-two/cred"}, wantIDs: []string{"sa-two/cred"}},
		{name: "interactive display value", selector: []string{"cert-cred - [sa-one/cert-cred]"}, wantIDs: []string{"sa-one/cert-cred"}},
		{name: "no match", selector: []string{"missing"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			credentialCache = nil
			viper.Set(KindName, tt.selector)
			cache, err := Get(t.Context(), client, resources.Options{SelectAll: tt.selectAll})
			require.NoError(t, err)
			require.ElementsMatch(t, tt.wantIDs, cache.AllIDs())
			cached, err := Get(t.Context(), btpcli.NewClient("nonexistent-btp"), resources.Options{})
			require.NoError(t, err)
			require.Same(t, cache, cached)
		})
	}

	credentialCache = nil
	viper.Set(KindName, []string{"^cred$"})
	handler := &recordingHandler{}
	require.NoError(t, exporter{}.Export(t.Context(), client, handler, resources.Options{ResolveReferences: true}))
	require.Empty(t, handler.warnings)
	require.Len(t, handler.resources, 2)
	names := map[string]bool{}
	for _, cr := range handler.resources {
		require.False(t, names[cr.Name])
		names[cr.Name] = true
		require.Nil(t, cr.Spec.ForProvider.SubaccountID)
		require.NotNil(t, cr.Spec.ForProvider.SubaccountRef)
		require.Contains(t, []string{"first.eu10", "second.eu10"}, cr.Spec.ForProvider.SubaccountRef.Name)
		assertNoSecretMaterial(t, cr)
	}

	credentialCache = nil
	viper.Set(KindName, []string{"missing"})
	handler = &recordingHandler{}
	require.NoError(t, exporter{}.Export(t.Context(), client, handler, resources.Options{}))
	require.Empty(t, handler.resources)
	require.Len(t, handler.warnings, 1)
	require.ErrorContains(t, handler.warnings[0], "no subaccount API credentials found")
}

// The fake CLI output follows the real 'btp --format json list security/api-credential'
// shape and additionally contains sentinel secret fields to verify they are never exported.
func fakeBTPCLI(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "btp")
	require.NoError(t, os.WriteFile(path, []byte(`#!/bin/sh
case "$*" in
  "--format json list accounts/subaccount --authorized")
    echo '{"value":[{"guid":"sa-one","displayName":"First","region":"eu10"},{"guid":"sa-two","displayName":"Second","region":"eu10"}]}'
    ;;
  "--format json list security/api-credential --subaccount sa-one")
    cat <<'JSON'
[
  {"credential-type":"secret", "tokenurl":"`+sentinelTokenURL+`", "clientId":"`+sentinelClientID+`",
   "apiurl":"`+sentinelAPIURL+`", "clientsecret":"`+sentinelSecret+`", "name":"cred", "read-only":false},
  {"credential-type":"x509", "tokenurl":"`+sentinelTokenURL+`", "clientId":"`+sentinelClientID+`",
   "apiurl":"`+sentinelAPIURL+`", "key":"`+sentinelKey+`", "certificate":"`+sentinelCertificate+`",
   "name":"cert-cred", "read-only":true}
]
JSON
    ;;
  "--format json list security/api-credential --subaccount sa-two")
    cat <<'JSON'
[
  {"credential-type":"secret", "tokenurl":"`+sentinelTokenURL+`", "clientId":"`+sentinelClientID+`",
   "apiurl":"`+sentinelAPIURL+`", "name":"cred", "read-only":false}
]
JSON
    ;;
  *) echo "unexpected command: $*" >&2; exit 1 ;;
esac
`), 0o755))
	return path
}

type recordingHandler struct {
	export.EventHandler
	resources []*v1alpha1.SubaccountApiCredential
	warnings  []error
}

func (h *recordingHandler) Resource(value xpresource.Object) {
	wrapped := value.(*yaml.ResourceWithComment)
	h.resources = append(h.resources, wrapped.Resource().(*v1alpha1.SubaccountApiCredential))
}

func (h *recordingHandler) Warn(err error) { h.warnings = append(h.warnings, err) }
