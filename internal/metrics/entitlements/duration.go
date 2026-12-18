package entitlements

import (
	"net/http"

	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
)

// WrapDuration measures matching Entitlements requests until the base transport
// returns a response. Install it below OAuth and body-reading middleware. The
// prefix is the escaped path of the configured server URL.
func WrapDuration(base http.RoundTripper, prefix string) http.RoundTripper {
	return apirequest.WrapDuration(base, "entitlements", newOperationRoutes(prefix).operation)
}
