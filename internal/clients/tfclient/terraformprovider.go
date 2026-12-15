package tfclient

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	tfprovider "github.com/SAP/terraform-provider-btp/btp/provider"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/list"
	"github.com/hashicorp/terraform-plugin-framework/path"
	fwprovider "github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/sap/crossplane-provider-btp/btp"
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
	"github.com/sap/crossplane-provider-btp/internal/metrics/terraformconfigure"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

// btpcli sets these on every data request once a session exists; eviction reads
// them off a 401'd request. Hard-coded because btpcli is internal/ and unimportable.
const (
	headerCLISessionId     = "X-Cpcli-Sessionid"
	headerCLISubdomain     = "X-Cpcli-Subdomain"
	headerCorrelationID    = "X-Correlationid"
	headerCLIBackendStatus = "X-Cpcli-Backend-Status"
)

// terraformProvider integrates the Terraform BTP provider with Crossplane.
// It caches Configure so upjet's per-reconcile ConfigureProvider RPC does not
// log in to BTP on every reconcile (#702). Its CLI transport provides request
// logging and evicts cached sessions on 401 so a session expiry doesn't get stuck.
type terraformProvider struct {
	fwprovider.Provider // forwards Metadata/Schema/Resources/DataSources

	mu      sync.Mutex
	entries map[string]*cacheEntry
}

// cacheEntry: once.Do collapses concurrent reconciles for the same key to one login.
type cacheEntry struct {
	once      sync.Once
	resp      *fwprovider.ConfigureResponse
	subdomain string // globalaccount from config; eviction index
}

func newTerraformProvider(inner fwprovider.Provider) *terraformProvider {
	return &terraformProvider{
		Provider: inner,
		entries:  map[string]*cacheEntry{},
	}
}

// newBTPFrameworkProvider wraps the BTP provider with the caching wrapper and logging transport.
func newBTPFrameworkProvider() fwprovider.Provider {
	p := newTerraformProvider(nil)
	// Latency sits below the debugger, which drains bodies before returning.
	base := apirequest.WrapCLIResponseDuration(http.DefaultTransport, isCLILogin, cliMetricStatus)
	if btp.IsDebug() {
		base = btp.DebugPrintHTTPClient(btp.WithHttpClient(&http.Client{Transport: base})).Transport
	}
	hc := &http.Client{Transport: &cliTransport{
		base:     apirequest.WrapCalls(base, apirequest.BTPCLI, isCLILogin, cliMetricStatus),
		evictSub: p.evictBySubdomain,
		evictAll: p.evictAll,
		log:      logging.NewLogrLogger(zap.New(zap.UseDevMode(btp.IsDebug())).WithName("crossplane-provider-btp-cli")),
	}}
	p.Provider = tfprovider.NewWithClient(hc)
	return p
}

func (p *terraformProvider) Configure(ctx context.Context, req fwprovider.ConfigureRequest, resp *fwprovider.ConfigureResponse) {
	p.configure(ctx, req, resp, nil)
}

// afterSelection lets tests pause a caller after lookup but before Once.Do.
func (p *terraformProvider) configure(ctx context.Context, req fwprovider.ConfigureRequest, resp *fwprovider.ConfigureResponse, afterSelection func()) {
	// Raw config as key: schema-agnostic, so it can't drift when the provider
	// adds an attribute, and it covers every field a login branches on.
	key := fmt.Sprintf("%v", req.Config.Raw)

	p.mu.Lock()
	e, ok := p.entries[key]
	if !ok {
		e = &cacheEntry{}
		p.entries[key] = e
	}
	// Classify reuse at selection, not after Once.Do has waited for publication.
	warm := e.resp != nil
	p.mu.Unlock()
	if afterSelection != nil {
		afterSelection()
	}

	executed := false
	e.once.Do(func() {
		executed = true
		p.Provider.Configure(withCLILoginPath(ctx, req.Config), req, resp)
		if resp.Diagnostics.HasError() {
			// Drop the entry so the next reconcile retries instead of caching an error.
			p.mu.Lock()
			delete(p.entries, key)
			p.mu.Unlock()
			return
		}
		// Copy without Diagnostics so a later hit doesn't replay stale warnings.
		result := &fwprovider.ConfigureResponse{
			ResourceData:          resp.ResourceData,
			DataSourceData:        resp.DataSourceData,
			ListResourceData:      resp.ListResourceData,
			ActionData:            resp.ActionData,
			EphemeralResourceData: resp.EphemeralResourceData,
		}
		var sd types.String
		req.Config.GetAttribute(ctx, path.Root("globalaccount"), &sd)
		subdomain := sd.ValueString()

		// Publish the result and eviction index together for map readers.
		p.mu.Lock()
		e.resp = result
		e.subdomain = subdomain
		p.mu.Unlock()
	})

	if e.resp != nil {
		resp.ResourceData = e.resp.ResourceData
		resp.DataSourceData = e.resp.DataSourceData
		resp.ListResourceData = e.resp.ListResourceData
		resp.ActionData = e.resp.ActionData
		resp.EphemeralResourceData = e.resp.EphemeralResourceData
	}

	switch {
	case executed:
		terraformconfigure.RecordExecuted()
	case warm:
		terraformconfigure.RecordWarmReuse()
	default:
		terraformconfigure.RecordCoalesced()
	}
}

// Functions forwards to the inner provider
func (p *terraformProvider) Functions(ctx context.Context) []func() function.Function {
	if wf, ok := p.Provider.(fwprovider.ProviderWithFunctions); ok {
		return wf.Functions(ctx)
	}
	return nil
}

// ListResources forwards to the inner provider
func (p *terraformProvider) ListResources(ctx context.Context) []func() list.ListResource {
	if pl, ok := p.Provider.(fwprovider.ProviderWithListResources); ok {
		return pl.ListResources(ctx)
	}
	return nil
}

// Actions forwards to the inner provider
func (p *terraformProvider) Actions(ctx context.Context) []func() action.Action {
	if pa, ok := p.Provider.(fwprovider.ProviderWithActions); ok {
		return pa.Actions(ctx)
	}
	return nil
}

// evictBySubdomain drops cached sessions for a subdomain so the next reconcile re-authenticates.
func (p *terraformProvider) evictBySubdomain(subdomain string) {
	if subdomain == "" {
		return
	}
	p.mu.Lock()
	removed := 0
	for k, e := range p.entries {
		if e.subdomain == subdomain {
			delete(p.entries, k)
			removed++
		}
	}
	p.mu.Unlock()
	terraformconfigure.RecordSessionUnauthorized(removed)
}

// evictAll is the fallback when a 401 carries a session ID but no subdomain header.
func (p *terraformProvider) evictAll() {
	p.mu.Lock()
	removed := len(p.entries)
	p.entries = map[string]*cacheEntry{}
	p.mu.Unlock()
	terraformconfigure.RecordSessionUnauthorizedFallback(removed)
}

// cliLoginPathKey carries the resolved login path only for the Configure call
// that authenticates. The injected client is shared across CLI server URLs.
type cliLoginPathKey struct{}

func withCLILoginPath(ctx context.Context, config tfsdk.Config) context.Context {
	var server types.String
	if config.GetAttribute(ctx, path.Root("cli_server_url"), &server).HasError() || server.IsNull() || server.IsUnknown() {
		return ctx
	}
	u, err := url.Parse(server.ValueString())
	if err != nil {
		return ctx // Let the SDK handle invalid configuration.
	}
	loginPath := u.ResolveReference(&url.URL{Path: "login"}).Path
	return context.WithValue(ctx, cliLoginPathKey{}, loginPath)
}

func isCLILogin(req *http.Request) bool {
	loginPath, _ := req.Context().Value(cliLoginPathKey{}).(string)
	if loginPath == "" {
		loginPath = "/login"
	}
	// The protocol version is private to the pinned terraform-provider-btp SDK.
	versioned := loginPath + "/v2.106.1"
	p := req.URL.Path
	return p == loginPath || p == versioned || p == versioned+"/idtoken" ||
		p == versioned+"/browser" || strings.HasPrefix(p, versioned+"/browser/")
}

// cliMetricStatus reads an optional override without changing logging, session
// eviction or the HTTP response that the SDK receives.
func cliMetricStatus(resp *http.Response) int {
	value := strings.TrimSpace(resp.Header.Get(headerCLIBackendStatus))
	if len(value) != 3 {
		return 0
	}
	status, _ := strconv.Atoi(value)
	return status // The recorder requires 100–599 (which also excludes signs).
}

// cliTransport is the single injection point for all CLI/TF requests. It evicts the session on
// 401 (so a transient auth failure can't permanently poison the cache) and logs failures with
// enough context to diagnose a CLI-server outage
type cliTransport struct {
	base     http.RoundTripper
	evictSub func(subdomain string)
	evictAll func()
	log      logging.Logger
}

func (t *cliTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := t.base.RoundTrip(r)
	t.logResult(r, resp, err, time.Since(start))
	// The session-id check skips login POSTs (no session headers), so a bad-creds
	// login 401 can't evict a valid entry.
	if resp != nil && resp.StatusCode == http.StatusUnauthorized && r.Header.Get(headerCLISessionId) != "" {
		if sd := r.Header.Get(headerCLISubdomain); sd != "" {
			t.evictSub(sd)
		} else {
			t.evictAll()
		}
	}
	return resp, err
}

// logResult logs failed CLI calls at Info; success is silent and allocation-free.
// The CLI proxy almost always returns HTTP 200 - the real status is in X-Cpcli-Backend-Status
// Both transport status and that header are checked.
// The body carries the CLI server's human-readable error, which upjet's newTFError swallows.
func (t *cliTransport) logResult(r *http.Request, resp *http.Response, err error, d time.Duration) {
	if t.log == nil {
		return
	}
	// Backend status wins when present: it's the real result behind the 200 proxy.
	status := 0
	if resp != nil {
		status = resp.StatusCode
		if b, e := strconv.Atoi(resp.Header.Get(headerCLIBackendStatus)); e == nil {
			status = b
		}
	}
	if err == nil && status < 400 {
		return
	}
	kv := []interface{}{
		"method", r.Method,
		"url", r.URL.Host + r.URL.Path,
		"cliServerURL", r.URL.Host,
		"durationMs", d.Milliseconds(),
	}
	if err != nil {
		kv = append(kv, "error", err.Error())
	} else {
		kv = append(kv,
			"status", status,
			"httpStatus", resp.StatusCode,
			"correlationID", resp.Header.Get(headerCorrelationID),
			"body", peekBody(resp))
	}
	t.log.Info("cli request failed", kv...)
}

// peekBody reads up to 1KiB for logging without consuming the stream, so
// downstream still gets the full body. The 500 body is the human-readable CLI error.
func peekBody(resp *http.Response) string {
	if resp.Body == nil {
		return ""
	}
	const max = 1 << 10
	br := bufio.NewReaderSize(resp.Body, max)
	resp.Body = &peekedBody{Reader: br, body: resp.Body}
	peeked, _ := br.Peek(max) // short read (EOF) is fine: we log what we got
	return string(peeked)
}

// peekedBody serves the buffered+unread bytes via the bufio.Reader while
// delegating Close to the original body.
type peekedBody struct {
	io.Reader
	body io.Closer
}

func (b *peekedBody) Close() error { return b.body.Close() }
