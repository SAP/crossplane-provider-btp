package subaccountapicredential

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/xp-clifford/cli/export"
	"github.com/SAP/xp-clifford/yaml"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/sap/crossplane-provider-btp/apis/security/v1alpha1"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/btpcli"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources/subaccount"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"k8s.io/utils/ptr"
)

func TestApiCredentialSelection(t *testing.T) {
	viper.Reset()
	t.Cleanup(func() {
		viper.Reset()
		Reset()
		subaccount.Reset()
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
			Reset()
			viper.Set(KindName, tt.selector)
			cache, failures, err := Get(t.Context(), client, resources.Options{SelectAll: tt.selectAll})
			require.NoError(t, err)
			require.Empty(t, failures)
			require.ElementsMatch(t, tt.wantIDs, cache.AllIDs())
			cached, _, err := Get(t.Context(), btpcli.NewClient("nonexistent-btp"), resources.Options{})
			require.NoError(t, err)
			require.Same(t, cache, cached)
		})
	}

	Reset()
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

	Reset()
	viper.Set(KindName, nil)
	handler = &recordingHandler{}
	require.NoError(t, exporter{}.Export(t.Context(), client, handler, resources.Options{SelectAll: true}))
	require.Empty(t, handler.warnings)
	require.Len(t, handler.resources, 3)
	for i, cr := range handler.resources {
		comment := handler.comments[i]
		require.NotContains(t, comment, "credential type of this API credential is unknown")
		if *cr.Spec.ForProvider.Name == "cert-cred" {
			require.Contains(t, comment, resources.WarnApiCredentialCertificate)
		} else {
			require.NotContains(t, comment, resources.WarnApiCredentialCertificate)
		}
	}

	Reset()
	viper.Set(KindName, []string{"missing"})
	handler = &recordingHandler{}
	require.NoError(t, exporter{}.Export(t.Context(), client, handler, resources.Options{}))
	require.Empty(t, handler.resources)
	require.Len(t, handler.warnings, 1)
	require.ErrorContains(t, handler.warnings[0], "no subaccount API credentials found")
}

func TestApiCredentialPartialSubaccountFailure(t *testing.T) {
	viper.Reset()
	t.Cleanup(func() {
		viper.Reset()
		Reset()
		subaccount.Reset()
	})
	viper.Set("subaccount", []string{".*"})

	for _, tt := range []struct {
		name         string
		selector     []string
		selectAll    bool
		wantIDs      []string
		wantWarnings []string
	}{
		{
			name:         "all keeps the credentials of the subaccounts that could be listed",
			selectAll:    true,
			wantIDs:      []string{"sa-one/cert-cred", "sa-one/cred"},
			wantWarnings: []string{"failed to list API credentials for subaccount sa-two"},
		},
		{
			name:         "explicit selection of a credential from a healthy subaccount",
			selector:     []string{"sa-one/cert-cred"},
			wantIDs:      []string{"sa-one/cert-cred"},
			wantWarnings: []string{"failed to list API credentials for subaccount sa-two"},
		},
		{
			name:     "no match reports the incomplete result",
			selector: []string{"missing"},
			wantWarnings: []string{
				"failed to list API credentials for subaccount sa-two",
				"no subaccount API credentials found; the result is incomplete because API credentials of 1 subaccount(s) could not be listed",
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			Reset()
			subaccount.Reset()
			viper.Set(KindName, tt.selector)
			handler := &recordingHandler{}
			err := exporter{}.Export(t.Context(), btpcli.NewClient(fakeBTPCLI(t, "sa-two")), handler, resources.Options{SelectAll: tt.selectAll})
			require.NoError(t, err)

			ids := make([]string, 0, len(handler.resources))
			for _, cr := range handler.resources {
				ids = append(ids, *cr.Spec.ForProvider.SubaccountID+"/"+*cr.Spec.ForProvider.Name)
				assertNoSecretMaterial(t, cr)
			}
			require.ElementsMatch(t, tt.wantIDs, ids)

			require.Len(t, handler.warnings, len(tt.wantWarnings))
			for i, want := range tt.wantWarnings {
				require.ErrorContains(t, handler.warnings[i], want)
				assertSanitized(t, handler.warnings[i].Error())
			}
			require.ErrorContains(t, handler.warnings[0], "btp CLI exited with code 1")
		})
	}
}

func TestApiCredentialAllSubaccountsFail(t *testing.T) {
	viper.Reset()
	t.Cleanup(func() {
		viper.Reset()
		Reset()
		subaccount.Reset()
	})
	viper.Set("subaccount", []string{".*"})
	viper.Set(KindName, []string{".*"})

	cache, failures, err := Get(t.Context(), btpcli.NewClient(fakeBTPCLI(t, "sa-one", "sa-two")), resources.Options{})
	require.Error(t, err)
	require.Nil(t, cache)
	require.Nil(t, failures)
	require.ErrorContains(t, err, "failed to list API credentials for all 2 subaccount(s)")
	require.ErrorContains(t, err, "subaccount sa-one")
	require.ErrorContains(t, err, "subaccount sa-two")
	assertSanitized(t, err.Error())
	require.Nil(t, credentialCache, "a failed discovery must not be memoized")
}

// TestExportDisambiguatesCollidingNames guards against API credentials whose
// names only differ in case or in characters replaced by sanitizing being
// exported under the same metadata.name.
func TestExportDisambiguatesCollidingNames(t *testing.T) {
	t.Cleanup(Reset)

	cache := resources.NewResourceCache[*apiCredential]()
	for _, c := range []struct{ subaccountID, name string }{
		{"sa-one", "Admin"},
		{"sa-one", "admin"},
		{"sa-one", "beta"},
		{"sa-two", "Admin"},
	} {
		cache.Set(&apiCredential{
			ApiCredential:       &btpcli.ApiCredential{Name: c.name, CredentialType: "secret", ReadOnly: ptr.To(false)},
			SubaccountID:        c.subaccountID,
			ResourceWithComment: yaml.NewResourceWithComment(nil),
		})
	}
	credentialCache = cache

	handler := &recordingHandler{}
	require.NoError(t, exporter{}.Export(t.Context(), nil, handler, resources.Options{}))
	require.Empty(t, handler.warnings)
	require.Len(t, handler.resources, 4)

	names := map[string]string{}
	for i, cr := range handler.resources {
		id := *cr.Spec.ForProvider.SubaccountID + "/" + *cr.Spec.ForProvider.Name
		_, seen := names[cr.Name]
		require.False(t, seen, "duplicate resource name %q", cr.Name)
		names[cr.Name] = id

		comment := handler.comments[i]
		switch id {
		case "sa-one/Admin", "sa-one/admin":
			require.True(t, strings.HasPrefix(cr.Name, "admin.sa-one.h"), cr.Name)
			require.Contains(t, comment, fmt.Sprintf(resources.WarnK8sResourceNameCollision, "admin.sa-one"))
		case "sa-one/beta":
			require.Equal(t, "beta.sa-one", cr.Name)
			require.NotContains(t, comment, "generated by more than one resource")
		case "sa-two/Admin":
			require.Equal(t, "admin.sa-two", cr.Name)
			require.NotContains(t, comment, "generated by more than one resource")
		default:
			t.Fatalf("unexpected credential %q", id)
		}
	}
}

func assertSanitized(t *testing.T, msg string) {
	t.Helper()
	for _, sentinel := range []string{sentinelSecret, sentinelKey, sentinelCertificate, sentinelClientID, sentinelTokenURL, sentinelAPIURL} {
		require.NotContains(t, msg, sentinel)
	}
}

// The fake CLI output follows the real 'btp --format json list security/api-credential'
// shape and additionally contains sentinel secret fields to verify they are never exported.
// Listing the API credentials of a failing subaccount exits non-zero and prints
// secret material, which must never surface in warnings or errors.
func fakeBTPCLI(t *testing.T, failingSubaccounts ...string) string {
	t.Helper()
	var failures strings.Builder
	for _, id := range failingSubaccounts {
		failures.WriteString(`  "--format json list security/api-credential --subaccount ` + id + `")
    echo '[{"name":"cred","clientsecret":"` + sentinelSecret + `","certificate":"` + sentinelCertificate + `"}]'
    echo 'request failed, clientsecret=` + sentinelSecret + ` key=` + sentinelKey + `' >&2; exit 1 ;;
`)
	}
	path := filepath.Join(t.TempDir(), "btp")
	require.NoError(t, os.WriteFile(path, []byte(`#!/bin/sh
case "$*" in
`+failures.String()+`  "--format json list accounts/subaccount --authorized")
    echo '{"value":[{"guid":"sa-one","displayName":"First","region":"eu10"},{"guid":"sa-two","displayName":"Second","region":"eu10"}]}'
    ;;
  "--format json list security/api-credential --subaccount sa-one")
    cat <<'JSON'
[
  {"credential-type":"secret", "tokenurl":"`+sentinelTokenURL+`", "clientId":"`+sentinelClientID+`",
   "apiurl":"`+sentinelAPIURL+`", "clientsecret":"`+sentinelSecret+`", "name":"cred", "read-only":false},
  {"credential-type":"client certificate", "tokenurl":"`+sentinelTokenURL+`", "clientId":"`+sentinelClientID+`",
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
	comments  []string
	warnings  []error
}

func (h *recordingHandler) Resource(value xpresource.Object) {
	wrapped := value.(*yaml.ResourceWithComment)
	h.resources = append(h.resources, wrapped.Resource().(*v1alpha1.SubaccountApiCredential))
	comment, _ := wrapped.Comment()
	h.comments = append(h.comments, comment)
}

func (h *recordingHandler) Warn(err error) { h.warnings = append(h.warnings, err) }
