package apirequest

import (
	"context"
	"net/http"
	"net/url"

	"golang.org/x/oauth2"
)

// WithOAuthCalls supplies a privately instrumented HTTP client to an independent
// OAuth client. clientcredentials.Config.Client uses its transport both for token
// exchanges and as the base below the authenticated API transport.
func WithOAuthCalls(ctx context.Context, api API, tokenURL string) context.Context {
	base, ok := ctx.Value(oauth2.HTTPClient).(*http.Client)
	if !ok {
		base = http.DefaultClient
	}

	var tokenPath string
	if u, err := url.Parse(tokenURL); err == nil {
		tokenPath = u.Path
		if tokenPath == "" {
			tokenPath = "/"
		}
	}
	client := *base
	client.Transport = WrapCalls(base.Transport, api, func(req *http.Request) bool {
		return req.Method == http.MethodPost && (req.URL.Path == "/oauth/token" || req.URL.Path == tokenPath)
	}, nil)
	return context.WithValue(ctx, oauth2.HTTPClient, &client)
}
