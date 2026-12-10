package apirequest

import (
	"context"
	"net/http"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// NewClientCredentialsClient instruments token and API exchanges separately so
// redirects retain the type of the exchange regardless of their target path.
func NewClientCredentialsClient(ctx context.Context, cfg *clientcredentials.Config, api API) *http.Client {
	base, ok := ctx.Value(oauth2.HTTPClient).(*http.Client)
	if !ok || base == nil {
		base = http.DefaultClient
	}

	tokenClient := *base
	tokenClient.Transport = WrapCalls(base.Transport, api, func(*http.Request) bool { return true }, nil)
	tokenCtx := context.WithValue(ctx, oauth2.HTTPClient, &tokenClient)

	apiClient := *base
	apiClient.Transport = WrapCalls(base.Transport, api, nil, nil)
	apiCtx := context.WithValue(ctx, oauth2.HTTPClient, &apiClient)
	return oauth2.NewClient(apiCtx, cfg.TokenSource(tokenCtx))
}
