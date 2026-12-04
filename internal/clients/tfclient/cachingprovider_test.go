package tfclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	fwschema "github.com/hashicorp/terraform-plugin-framework/provider/schema"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"github.com/sap/crossplane-provider-btp/internal/metrics/terraformconfigure"
	"github.com/stretchr/testify/require"

	tfprovider "github.com/SAP/terraform-provider-btp/btp/provider"
)

// stubProvider counts Configure calls and hands back a sentinel client.
type stubProvider struct {
	provider.Provider
	calls atomic.Int64
}

func (s *stubProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = fwschema.Schema{Attributes: map[string]fwschema.Attribute{
		"username":      fwschema.StringAttribute{Optional: true},
		"password":      fwschema.StringAttribute{Optional: true},
		"globalaccount": fwschema.StringAttribute{Optional: true},
	}}
}
func (s *stubProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	n := s.calls.Add(1)
	resp.ResourceData = &struct{ id int64 }{id: n}
}

func cfg(t *testing.T, user string) tfsdk.Config {
	return cfgGA(t, user, "ga")
}

func cfgGA(t *testing.T, user, ga string) tfsdk.Config {
	objType := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"username": tftypes.String, "password": tftypes.String, "globalaccount": tftypes.String,
	}}
	raw := tftypes.NewValue(objType, map[string]tftypes.Value{
		"username":      tftypes.NewValue(tftypes.String, user),
		"password":      tftypes.NewValue(tftypes.String, "pw"),
		"globalaccount": tftypes.NewValue(tftypes.String, ga),
	})
	return tfsdk.Config{Raw: raw, Schema: rschema.Schema{Attributes: map[string]rschema.Attribute{
		"username":      rschema.StringAttribute{Optional: true},
		"password":      rschema.StringAttribute{Optional: true},
		"globalaccount": rschema.StringAttribute{Optional: true},
	}}}
}

func TestCache(t *testing.T) {
	stub := &stubProvider{}
	p := newTerraformProvider(stub)
	ctx := context.Background()

	var r1 provider.ConfigureResponse
	p.Configure(ctx, provider.ConfigureRequest{Config: cfg(t, "alice")}, &r1)
	var r2 provider.ConfigureResponse
	p.Configure(ctx, provider.ConfigureRequest{Config: cfg(t, "alice")}, &r2)
	if stub.calls.Load() != 1 {
		t.Fatalf("same creds must configure once, got %d", stub.calls.Load())
	}
	if r1.ResourceData != r2.ResourceData {
		t.Fatal("cache hit must replay the same client")
	}

	var r3 provider.ConfigureResponse
	p.Configure(ctx, provider.ConfigureRequest{Config: cfg(t, "bob")}, &r3)
	if stub.calls.Load() != 2 {
		t.Fatalf("different creds must reconfigure, got %d", stub.calls.Load())
	}
}

// blockingProvider blocks each Configure until released.
type blockingProvider struct {
	provider.Provider
	calls   atomic.Int64
	release chan struct{}
}

func (s *blockingProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	s.calls.Add(1)
	<-s.release
	resp.ResourceData = &struct{}{}
}

func TestConcurrentSameKeyLogsInOnce(t *testing.T) {
	stub := &stubProvider{}
	p := newTerraformProvider(stub)
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var r provider.ConfigureResponse
			p.Configure(ctx, provider.ConfigureRequest{Config: cfg(t, "alice")}, &r)
		}()
	}
	wg.Wait()

	if got := stub.calls.Load(); got != 1 {
		t.Fatalf("concurrent same-key Configure must log in once, got %d", got)
	}
}

func TestDifferentKeysDoNotSerialize(t *testing.T) {
	stub := &blockingProvider{release: make(chan struct{})}
	p := newTerraformProvider(stub)
	ctx := context.Background()

	// Hold alice's login open; bob must still reach its own Configure.
	var wg sync.WaitGroup
	for _, user := range []string{"alice", "bob"} {
		req := provider.ConfigureRequest{Config: cfg(t, user)}
		wg.Go(func() {
			var r provider.ConfigureResponse
			p.Configure(ctx, req, &r)
		})
	}

	// Wait until both logins are in flight; if different keys serialized, only
	// one would ever start and this hangs (test timeout = failure).
	for stub.calls.Load() != 2 {
		runtime.Gosched()
	}
	close(stub.release)
	// Join both calls so neither records metrics during a later test's scrape.
	wg.Wait()
	if got := stub.calls.Load(); got != 2 {
		t.Fatalf("both keys must configure, got %d", got)
	}
}

const (
	configureCallsMetric  = "provider_btp_terraform_configure_calls_total"
	configureEvictsMetric = "provider_btp_terraform_configure_cache_evictions_total"

	executed = "executed"
	warm     = "warm_reuse"
	shared   = "coalesced"
	targeted = "session_unauthorized"
	fallback = "session_unauthorized_fallback"
)

type configureSamples map[string]float64

// These collectors are process-wide; scrape tests run serially and use deltas.
func configureMetricsEndpoint(t *testing.T) http.Handler {
	t.Helper()
	reg := prometheus.NewRegistry()
	require.NoError(t, terraformconfigure.Register(reg))
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	return mux
}

func scrapeConfigureMetrics(t *testing.T, endpoint http.Handler) configureSamples {
	t.Helper()
	w := httptest.NewRecorder()
	endpoint.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, w.Code)
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(w.Body)
	require.NoError(t, err)

	got := make(configureSamples)
	for name, family := range families {
		var label string
		var values []string
		switch name {
		case configureCallsMetric:
			label, values = "path", []string{executed, warm, shared}
		case configureEvictsMetric:
			label, values = "reason", []string{targeted, fallback}
		default:
			t.Fatalf("unexpected metric family %q", name)
		}
		require.Equal(t, dto.MetricType_COUNTER, family.GetType(), name)
		for _, sample := range family.GetMetric() {
			require.Len(t, sample.GetLabel(), 1, name)
			pair := sample.GetLabel()[0]
			require.Equal(t, label, pair.GetName(), name)
			value := pair.GetValue()
			require.Contains(t, values, value, name)
			require.NotContains(t, got, value, name)
			require.NotNil(t, sample.GetCounter(), name)
			got[value] = sample.GetCounter().GetValue()
		}
	}
	return got
}

// checkConfigureDelta checks all five series, interpreting absence as zero only
// for deltas. A positive expected delta also requires the series to be present.
func checkConfigureDelta(t *testing.T, endpoint http.Handler, before configureSamples, want configureSamples) configureSamples {
	t.Helper()
	after := scrapeConfigureMetrics(t, endpoint)
	for _, label := range []string{executed, warm, shared, targeted, fallback} {
		if want[label] > 0 {
			require.Contains(t, after, label)
		} else if _, present := before[label]; !present {
			require.NotContains(t, after, label, "a no-op must not create a series")
		}
		require.Equal(t, want[label], after[label]-before[label], "delta for %s", label)
	}
	return after
}

func awaitConfigureSignal(t *testing.T, signal <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// configureWorker owns its response; read it only after done closes. Gates are
// released before cleanup joins workers, even when an assertion fails.
type configureWorker struct {
	done chan struct{}
	resp provider.ConfigureResponse
}

func startConfigureWorker(p *terraformProvider, req provider.ConfigureRequest, afterSelection func()) *configureWorker {
	w := &configureWorker{done: make(chan struct{})}
	go func() {
		defer close(w.done)
		if afterSelection == nil {
			p.Configure(context.Background(), req, &w.resp)
		} else {
			p.configure(context.Background(), req, &w.resp, afterSelection)
		}
	}()
	return w
}

func configureGate() (<-chan struct{}, func()) {
	gate := make(chan struct{})
	return gate, sync.OnceFunc(func() { close(gate) })
}

type gatedConfigureProvider struct {
	provider.Provider
	calls     atomic.Int64
	entered   chan struct{}
	release   <-chan struct{}
	failFirst bool
}

func (s *gatedConfigureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	n := s.calls.Add(1)
	if n == 1 {
		close(s.entered)
		<-s.release
		if s.failFirst {
			resp.Diagnostics.AddError("synthetic Configure failure", "first attempt")
			return
		}
	}
	resp.ResourceData = &struct{ id int64 }{id: n}
}

// runColdConfigureBurst holds the underlying attempt until all contenders
// select it, and holds one contender until after the executor returns.
func runColdConfigureBurst(t *testing.T, req provider.ConfigureRequest, failFirst bool, n int) (*terraformProvider, *gatedConfigureProvider, []*configureWorker) {
	t.Helper()
	gate, release := configureGate()
	delayedGate, releaseDelayed := configureGate()
	stub := &gatedConfigureProvider{entered: make(chan struct{}), release: gate, failFirst: failFirst}
	p := newTerraformProvider(stub)
	workers := []*configureWorker{startConfigureWorker(p, req, nil)}
	t.Cleanup(func() {
		release()
		releaseDelayed()
		for _, w := range workers {
			awaitConfigureSignal(t, w.done, "worker cleanup")
		}
	})

	awaitConfigureSignal(t, stub.entered, "underlying Configure")
	for i := 1; i < n; i++ {
		selected := make(chan struct{})
		workers = append(workers, startConfigureWorker(p, req, func() {
			close(selected)
			if i == 1 {
				<-delayedGate
			}
		}))
		awaitConfigureSignal(t, selected, "contender selection")
	}
	release()
	awaitConfigureSignal(t, workers[0].done, "executor return")
	releaseDelayed()
	for _, w := range workers[1:] {
		awaitConfigureSignal(t, w.done, "contender return")
	}
	require.EqualValues(t, 1, stub.calls.Load())
	return p, stub, workers
}

func TestConfigureCacheMetricsPaths(t *testing.T) {
	const n = 5
	endpoint := configureMetricsEndpoint(t)
	before := scrapeConfigureMetrics(t, endpoint)
	req := provider.ConfigureRequest{Config: cfg(t, "cold")}
	p, stub, workers := runColdConfigureBurst(t, req, false, n)
	client := workers[0].resp.ResourceData
	require.NotNil(t, client)
	for _, w := range workers {
		require.Same(t, client, w.resp.ResourceData)
		require.Empty(t, w.resp.Diagnostics)
	}
	before = checkConfigureDelta(t, endpoint, before, configureSamples{executed: 1, shared: n - 1})

	warmWorkers := make([]*configureWorker, 0, n)
	t.Cleanup(func() {
		for _, w := range warmWorkers {
			awaitConfigureSignal(t, w.done, "warm worker cleanup")
		}
	})
	for range n {
		warmWorkers = append(warmWorkers, startConfigureWorker(p, req, nil))
	}
	for _, w := range warmWorkers {
		awaitConfigureSignal(t, w.done, "warm Configure")
		require.Same(t, client, w.resp.ResourceData)
		require.Empty(t, w.resp.Diagnostics)
	}
	require.EqualValues(t, 1, stub.calls.Load())
	before = checkConfigureDelta(t, endpoint, before, configureSamples{warm: n})

	// The map inserter need not win Once.Do. It stays coalesced even though
	// the result has been published by the time it resumes.
	req = provider.ConfigureRequest{Config: cfg(t, "inserter-loses")}
	selected := make(chan struct{})
	gate, release := configureGate()
	inserter := startConfigureWorker(p, req, func() {
		close(selected)
		<-gate
	})
	t.Cleanup(func() {
		release()
		awaitConfigureSignal(t, inserter.done, "inserter cleanup")
	})
	awaitConfigureSignal(t, selected, "inserter selection")
	winner := startConfigureWorker(p, req, nil)
	t.Cleanup(func() { awaitConfigureSignal(t, winner.done, "winner cleanup") })
	awaitConfigureSignal(t, winner.done, "non-inserter execution")
	before = checkConfigureDelta(t, endpoint, before, configureSamples{executed: 1})
	release()
	awaitConfigureSignal(t, inserter.done, "inserter return")
	require.EqualValues(t, 2, stub.calls.Load())
	require.NotNil(t, winner.resp.ResourceData)
	require.Same(t, winner.resp.ResourceData, inserter.resp.ResourceData)
	checkConfigureDelta(t, endpoint, before, configureSamples{shared: 1})
}

func TestConfigureCacheMetricsFailure(t *testing.T) {
	const n = 4
	endpoint := configureMetricsEndpoint(t)
	before := scrapeConfigureMetrics(t, endpoint)
	req := provider.ConfigureRequest{Config: cfg(t, "retry")}
	p, stub, workers := runColdConfigureBurst(t, req, true, n)
	require.True(t, workers[0].resp.Diagnostics.HasError())
	require.Nil(t, workers[0].resp.ResourceData)
	for _, w := range workers[1:] {
		require.Empty(t, w.resp.Diagnostics)
		require.Nil(t, w.resp.ResourceData)
	}
	before = checkConfigureDelta(t, endpoint, before, configureSamples{executed: 1, shared: n - 1})

	var retry, reused provider.ConfigureResponse
	p.Configure(t.Context(), req, &retry)
	require.Empty(t, retry.Diagnostics)
	require.NotNil(t, retry.ResourceData)
	require.EqualValues(t, 2, stub.calls.Load())
	before = checkConfigureDelta(t, endpoint, before, configureSamples{executed: 1})

	p.Configure(t.Context(), req, &reused)
	require.Empty(t, reused.Diagnostics)
	require.Same(t, retry.ResourceData, reused.ResourceData)
	require.EqualValues(t, 2, stub.calls.Load())
	checkConfigureDelta(t, endpoint, before, configureSamples{warm: 1})
}

func sendConfigureUnauthorized(t *testing.T, p *terraformProvider, sessionID, subdomain string) {
	t.Helper()
	tr := &cliTransport{
		base: rtFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
		}),
		evictSub: p.evictBySubdomain,
		evictAll: p.evictAll,
	}
	req := httptest.NewRequest(http.MethodPost, "https://cli.example/command", nil)
	req.Header.Set(headerCLISessionId, sessionID)
	req.Header.Set(headerCLISubdomain, subdomain)
	resp, err := tr.RoundTrip(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	require.NoError(t, resp.Body.Close())
}

func TestConfigureCacheMetricsEvictions(t *testing.T) {
	endpoint := configureMetricsEndpoint(t)
	before := scrapeConfigureMetrics(t, endpoint)
	stub := &stubProvider{}
	p := newTerraformProvider(stub)
	requests := []provider.ConfigureRequest{
		{Config: cfgGA(t, "alice", "acct-A")},
		{Config: cfgGA(t, "alex", "acct-A")},
		{Config: cfgGA(t, "bob", "acct-B")},
		{Config: cfgGA(t, "bill", "acct-B")},
	}
	configure := func(req provider.ConfigureRequest) any {
		var resp provider.ConfigureResponse
		p.Configure(t.Context(), req, &resp)
		require.Empty(t, resp.Diagnostics)
		require.NotNil(t, resp.ResourceData)
		return resp.ResourceData
	}

	clients := make([]any, len(requests))
	for i, req := range requests {
		clients[i] = configure(req)
	}
	before = checkConfigureDelta(t, endpoint, before, configureSamples{executed: 4})

	sendConfigureUnauthorized(t, p, "sess", "unmatched")
	before = checkConfigureDelta(t, endpoint, before, nil)
	sendConfigureUnauthorized(t, p, "sess", "acct-A")
	before = checkConfigureDelta(t, endpoint, before, configureSamples{targeted: 2})
	sendConfigureUnauthorized(t, p, "sess", "acct-A")
	before = checkConfigureDelta(t, endpoint, before, nil)

	for i := 2; i < len(requests); i++ {
		require.Same(t, clients[i], configure(requests[i]))
	}
	before = checkConfigureDelta(t, endpoint, before, configureSamples{warm: 2})
	for i := range 2 {
		fresh := configure(requests[i])
		require.NotSame(t, clients[i], fresh)
		clients[i] = fresh
	}
	before = checkConfigureDelta(t, endpoint, before, configureSamples{executed: 2})

	sendConfigureUnauthorized(t, p, "", "acct-A")
	before = checkConfigureDelta(t, endpoint, before, nil)
	for i := range 2 {
		require.Same(t, clients[i], configure(requests[i]))
	}
	before = checkConfigureDelta(t, endpoint, before, configureSamples{warm: 2})

	sendConfigureUnauthorized(t, p, "sess", "")
	before = checkConfigureDelta(t, endpoint, before, configureSamples{fallback: 4})
	sendConfigureUnauthorized(t, p, "sess", "")
	before = checkConfigureDelta(t, endpoint, before, nil)
	for i, req := range requests {
		require.NotSame(t, clients[i], configure(req))
	}
	checkConfigureDelta(t, endpoint, before, configureSamples{executed: 4})
	require.EqualValues(t, 10, stub.calls.Load())

	t.Run("fallback removes unpublished entry", func(t *testing.T) {
		before := scrapeConfigureMetrics(t, endpoint)
		gate, release := configureGate()
		stub := &gatedConfigureProvider{entered: make(chan struct{}), release: gate}
		p := newTerraformProvider(stub)
		req := requests[0]
		worker := startConfigureWorker(p, req, nil)
		t.Cleanup(func() {
			release()
			awaitConfigureSignal(t, worker.done, "detached worker cleanup")
		})
		awaitConfigureSignal(t, stub.entered, "unpublished Configure")

		sendConfigureUnauthorized(t, p, "sess", "")
		before = checkConfigureDelta(t, endpoint, before, configureSamples{fallback: 1})
		release()
		awaitConfigureSignal(t, worker.done, "detached Configure return")
		require.Empty(t, worker.resp.Diagnostics)
		require.NotNil(t, worker.resp.ResourceData)
		before = checkConfigureDelta(t, endpoint, before, configureSamples{executed: 1})

		var next provider.ConfigureResponse
		p.Configure(t.Context(), req, &next)
		require.Empty(t, next.Diagnostics)
		require.NotNil(t, next.ResourceData)
		require.NotSame(t, worker.resp.ResourceData, next.ResourceData)
		require.EqualValues(t, 2, stub.calls.Load())
		checkConfigureDelta(t, endpoint, before, configureSamples{executed: 1})
	})
}

func TestOptionalInterfacePreserved(t *testing.T) {
	w := newTerraformProvider(tfprovider.New())
	if _, ok := interface{}(w).(provider.ProviderWithFunctions); !ok {
		t.Fatal("wrapper lost ProviderWithFunctions")
	}
	if _, ok := interface{}(w).(provider.ProviderWithListResources); !ok {
		t.Fatal("wrapper lost ProviderWithListResources")
	}
	if _, ok := interface{}(w).(provider.ProviderWithActions); !ok {
		t.Fatal("wrapper lost ProviderWithActions")
	}
}

func TestEvictBySubdomain(t *testing.T) {
	stub := &stubProvider{}
	p := newTerraformProvider(stub)
	ctx := context.Background()

	var r provider.ConfigureResponse
	p.Configure(ctx, provider.ConfigureRequest{Config: cfgGA(t, "alice", "acct-A")}, &r)
	p.Configure(ctx, provider.ConfigureRequest{Config: cfgGA(t, "bob", "acct-B")}, &r)
	if len(p.entries) != 2 {
		t.Fatalf("want 2 entries, got %d", len(p.entries))
	}

	p.evictBySubdomain("acct-A")
	if len(p.entries) != 1 {
		t.Fatalf("evict acct-A must leave 1 entry, got %d", len(p.entries))
	}

	// Re-configuring A must miss the cache and log in again; B still cached.
	p.Configure(ctx, provider.ConfigureRequest{Config: cfgGA(t, "alice", "acct-A")}, &r)
	if got := stub.calls.Load(); got != 3 {
		t.Fatalf("want 3 logins (A, B, A-again), got %d", got)
	}
}

func TestEvictAll(t *testing.T) {
	stub := &stubProvider{}
	p := newTerraformProvider(stub)
	ctx := context.Background()

	var r provider.ConfigureResponse
	p.Configure(ctx, provider.ConfigureRequest{Config: cfgGA(t, "alice", "acct-A")}, &r)
	p.Configure(ctx, provider.ConfigureRequest{Config: cfgGA(t, "bob", "acct-B")}, &r)

	p.evictAll()
	if len(p.entries) != 0 {
		t.Fatalf("evictAll must clear entries, got %d", len(p.entries))
	}

	p.Configure(ctx, provider.ConfigureRequest{Config: cfgGA(t, "alice", "acct-A")}, &r)
	if got := stub.calls.Load(); got != 3 {
		t.Fatalf("re-configure after evictAll must log in again, got %d logins", got)
	}
}

// rtFunc adapts a func to http.RoundTripper.
type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEvictTransportOn401(t *testing.T) {
	cases := []struct {
		name             string
		status           int
		sessionID        string
		subdomain        string
		wantSub, wantAll bool
	}{
		{"401 with sessionid+subdomain evicts that subdomain", 401, "sess", "acct-A", true, false},
		{"401 with sessionid, no subdomain evicts all", 401, "sess", "", false, true},
		{"401 without sessionid (login POST) evicts nothing", 401, "", "acct-A", false, false},
		{"200 evicts nothing", 200, "sess", "acct-A", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotSub string
			var subCalled, allCalled bool
			tr := &cliTransport{
				base: rtFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: tc.status, Body: http.NoBody}, nil
				}),
				evictSub: func(sd string) { subCalled = true; gotSub = sd },
				evictAll: func() { allCalled = true },
			}
			req, _ := http.NewRequest("POST", "https://cli.example/command", nil)
			if tc.sessionID != "" {
				req.Header.Set(headerCLISessionId, tc.sessionID)
			}
			if tc.subdomain != "" {
				req.Header.Set(headerCLISubdomain, tc.subdomain)
			}
			if _, err := tr.RoundTrip(req); err != nil {
				t.Fatal(err)
			}
			if subCalled != tc.wantSub || allCalled != tc.wantAll {
				t.Fatalf("evictSub=%v evictAll=%v, want %v/%v", subCalled, allCalled, tc.wantSub, tc.wantAll)
			}
			if tc.wantSub && gotSub != tc.subdomain {
				t.Fatalf("evictSub got %q, want %q", gotSub, tc.subdomain)
			}
		})
	}
}

// capLogger records the last Info call's message and key/values.
type capLogger struct {
	msg string
	kv  map[string]interface{}
}

func (l *capLogger) Info(msg string, kv ...interface{}) {
	l.msg = msg
	l.kv = map[string]interface{}{}
	for i := 0; i+1 < len(kv); i += 2 {
		l.kv[fmt.Sprint(kv[i])] = kv[i+1]
	}
}
func (l *capLogger) Debug(string, ...interface{})             {}
func (l *capLogger) WithValues(...interface{}) logging.Logger { return l }

func TestEvictTransportLogsFailures(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		backend    string // X-Cpcli-Backend-Status
		rtErr      error
		wantLog    bool
		wantStatus int
		wantCorr   string
	}{
		{name: "200 proxy wrapping backend 429 logs the backend status", status: 200, backend: "429", wantLog: true, wantStatus: 429, wantCorr: "corr-429"},
		{name: "transport 500 logs", status: 500, wantLog: true, wantStatus: 500, wantCorr: "corr-123"},
		{name: "transport error logs", status: 0, rtErr: errors.New("dial fail"), wantLog: true},
		{name: "200 with healthy backend stays silent", status: 200, backend: "200", wantLog: false},
		{name: "plain 200 stays silent", status: 200, wantLog: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			log := &capLogger{}
			tr := &cliTransport{
				base: rtFunc(func(*http.Request) (*http.Response, error) {
					if tc.rtErr != nil {
						return nil, tc.rtErr
					}
					h := http.Header{}
					h.Set(headerCorrelationID, tc.wantCorr)
					if tc.backend != "" {
						h.Set(headerCLIBackendStatus, tc.backend)
					}
					return &http.Response{StatusCode: tc.status, Header: h, Body: http.NoBody}, nil
				}),
				evictSub: func(string) {},
				evictAll: func() {},
				log:      log,
			}
			req, _ := http.NewRequest("POST", "https://cli.example/command", nil)
			tr.RoundTrip(req) //nolint:errcheck

			if tc.wantLog != (log.msg != "") {
				t.Fatalf("logged=%v, want %v", log.msg != "", tc.wantLog)
			}
			if !tc.wantLog {
				return
			}
			if got := log.kv["cliServerURL"]; got != "cli.example" {
				t.Fatalf("cliServerURL=%v, want cli.example", got)
			}
			if tc.rtErr == nil {
				if got := log.kv["status"]; got != tc.wantStatus {
					t.Fatalf("status=%v, want %d", got, tc.wantStatus)
				}
				if got := log.kv["correlationID"]; got != tc.wantCorr {
					t.Fatalf("correlationID=%v, want %q", got, tc.wantCorr)
				}
			}
		})
	}
}

// The CLI server's 500 body carries the real failure reason (#799). Assert we log
// it AND leave the body fully readable for the downstream consumer.
func TestCLITransportPeeksBodyWithoutConsumingIt(t *testing.T) {
	const msg = "The CLI server is currently experiencing difficulties connecting to the BTP"
	log := &capLogger{}
	tr := &cliTransport{
		base: rtFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 500,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(msg)),
			}, nil
		}),
		evictSub: func(string) {},
		evictAll: func() {},
		log:      log,
	}
	req, _ := http.NewRequest("POST", "https://cli.example/command", nil)
	resp, _ := tr.RoundTrip(req)

	if got := log.kv["body"]; got != msg {
		t.Fatalf("logged body=%q, want %q", got, msg)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != msg {
		t.Fatalf("downstream body=%q, want full %q", got, msg)
	}
}
