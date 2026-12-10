// Package cccache reuses OAuth2 client_credentials HTTP clients across reconciles.
//
// Several native clients (security xsuaa role-collection maintainer + user/group
// assigners, subscription saas) build a fresh clientcredentials.Config and call
// config.Client(ctx) on every reconcile. That client's token source is only reused
// within that throwaway instance, so each reconcile fetches a new token — a login
// per reconcile on the client identity. Concurrent per-identity logins are the
// lockout trigger analysed in issue #1036.
//
// HTTPClient caches the *http.Client (and its reused token source) per credential
// bundle, so the token is fetched once per identity and reused across reconciles.
package cccache

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
)

var (
	mu    sync.Mutex
	cache = map[string]*http.Client{}
)

// HTTPClient returns a cached *http.Client for the given client_credentials config,
// keyed by the credential bundle. The underlying oauth2 token source is reused
// across calls, so the client identity logs in once per token lifetime instead of
// once per reconcile. The first caller's family owns login metrics for the entry
// without affecting its key. Callers instrument data on private transport copies.
func HTTPClient(ctx context.Context, cfg *clientcredentials.Config, api apirequest.API) *http.Client {
	b, _ := json.Marshal(cfg)
	key := string(b)

	mu.Lock()
	defer mu.Unlock()
	if c, ok := cache[key]; ok {
		return c
	}
	// The client outlives this call; a reconcile ctx would be cancelled and break
	// every later token refresh. WithoutCancel keeps values (oauth2.HTTPClient) but
	// also drops the deadline, so add a client with timeout for token fetches unless
	// a client was already provided in the context
	base := context.WithoutCancel(ctx)
	client, ok := base.Value(oauth2.HTTPClient).(*http.Client)
	if !ok {
		client = &http.Client{Timeout: 30 * time.Second}
		base = context.WithValue(base, oauth2.HTTPClient, client)
	}

	// Give the token source its own transport; using that context for NewClient
	// would also classify the data exchanges as logins.
	tokenClient := *client
	tokenClient.Transport = apirequest.WrapCalls(client.Transport, api, func(*http.Request) bool { return true }, nil)
	tokenCtx := context.WithValue(base, oauth2.HTTPClient, &tokenClient)
	c := oauth2.NewClient(base, cfg.TokenSource(tokenCtx))
	cache[key] = c
	return c
}
