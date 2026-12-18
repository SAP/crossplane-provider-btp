package entitlement

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/sap/crossplane-provider-btp/btp"
	entitlementmetrics "github.com/sap/crossplane-provider-btp/internal/metrics/entitlements"
	entclient "github.com/sap/crossplane-provider-btp/internal/openapi_clients/btp-entitlements-service-api-go/pkg"
)

const testAssignmentsPath = "/entitlements/v1/assignments"

type lookupCounts struct {
	hit, miss float64
	get       uint64
}

func newCacheMetricsKey(t *testing.T) ExternalNameKey {
	t.Helper()
	key, err := NewExternalNameKey(newTestCR(testService, testPlan, t.Name()))
	require.NoError(t, err)
	require.False(t, cacheContains(key.CacheKey()))
	t.Cleanup(func() { describeCache.Delete(key.CacheKey()) })
	return key
}

func cacheContains(key string) bool {
	_, found := describeCache.Load(key)
	return found
}

// Collect deltas because the production counter persists between tests.
func newLookupSnapshot(t *testing.T, getCount func() uint64) func() lookupCounts {
	t.Helper()
	reg := prometheus.NewRegistry()
	require.NoError(t, entitlementmetrics.RegisterCacheLookups(reg))
	return func() lookupCounts {
		t.Helper()
		counts := lookupCounts{get: getCount()}
		families, err := reg.Gather()
		require.NoError(t, err)
		for _, family := range families {
			require.Equal(t, "provider_btp_entitlement_assignment_cache_lookups_total", family.GetName())
			for _, sample := range family.GetMetric() {
				for _, label := range sample.GetLabel() {
					switch label.GetValue() {
					case "hit":
						counts.hit = sample.GetCounter().GetValue()
					case "miss":
						counts.miss = sample.GetCounter().GetValue()
					}
				}
			}
		}
		return counts
	}
}

func (after lookupCounts) since(before lookupCounts) lookupCounts {
	return lookupCounts{hit: after.hit - before.hit, miss: after.miss - before.miss, get: after.get - before.get}
}

func TestEntitlementAssignmentCacheMetrics_ColdWarmExpired(t *testing.T) {
	key := newCacheMetricsKey(t)
	client, wire, _ := buildEntitlementsClient(t, assignmentsHandler(new(int), new(sync.Mutex)))
	snapshot := newLookupSnapshot(t, func() uint64 { return wire.CountFor(http.MethodGet, testAssignmentsPath) })

	before := snapshot()
	cold, err := client.DescribeInstance(t.Context(), key)
	require.NoError(t, err)
	require.Equal(t, new(testPlan), cold.EntitledServicePlan.Name)
	require.Equal(t, lookupCounts{miss: 1, get: 1}, snapshot().since(before))

	before = snapshot()
	warm, err := client.DescribeInstance(t.Context(), key)
	require.NoError(t, err)
	require.Equal(t, cold, warm)
	require.Equal(t, lookupCounts{hit: 1}, snapshot().since(before))

	describeCache.Delete(key.CacheKey())
	describeCacheStore(key.CacheKey(), &entclient.EntitledAndAssignedServicesResponseObject{}, time.Now().Add(-describeCacheT-time.Second))
	before = snapshot()
	refetched, err := client.DescribeInstance(t.Context(), key)
	require.NoError(t, err)
	require.Equal(t, cold, refetched)
	require.Equal(t, lookupCounts{miss: 1, get: 1}, snapshot().since(before))
}

func TestEntitlementAssignmentCacheMetrics_NilResponse(t *testing.T) {
	key := newCacheMetricsKey(t).CacheKey()
	snapshot := newLookupSnapshot(t, func() uint64 { return 0 })
	entry := &describeEntry{at: time.Now()}
	describeCache.Store(key, entry)

	before := snapshot()
	require.Nil(t, describeCacheGet(key))
	require.Equal(t, lookupCounts{miss: 1}, snapshot().since(before))
	stillCached, found := describeCache.Load(key)
	require.True(t, found)
	require.Same(t, entry, stillCached)
}

func TestEntitlementAssignmentCacheMetrics_FailedFetch(t *testing.T) {
	key := newCacheMetricsKey(t)
	ok := assignmentsHandler(new(int), new(sync.Mutex))
	var attempted atomic.Bool
	client, wire, _ := buildEntitlementsClient(t, func(w http.ResponseWriter, req *http.Request) {
		if !attempted.Swap(true) {
			http.Error(w, "fetch failed", http.StatusInternalServerError)
			return
		}
		ok(w, req)
	})
	snapshot := newLookupSnapshot(t, func() uint64 { return wire.CountFor(http.MethodGet, testAssignmentsPath) })

	before := snapshot()
	failed, err := client.DescribeInstance(t.Context(), key)
	require.Error(t, err)
	require.Nil(t, failed)
	require.Equal(t, lookupCounts{miss: 1, get: 1}, snapshot().since(before))
	require.False(t, cacheContains(key.CacheKey()))

	before = snapshot()
	retried, err := client.DescribeInstance(t.Context(), key)
	require.NoError(t, err)
	require.Equal(t, new(testPlan), retried.EntitledServicePlan.Name)
	require.Equal(t, lookupCounts{miss: 1, get: 1}, snapshot().since(before))
}

func TestEntitlementAssignmentCacheMetrics_Fresh(t *testing.T) {
	key := newCacheMetricsKey(t)
	client, wire, _ := buildEntitlementsClient(t, assignmentsHandler(new(int), new(sync.Mutex)))
	snapshot := newLookupSnapshot(t, func() uint64 { return wire.CountFor(http.MethodGet, testAssignmentsPath) })

	describeCacheStore(key.CacheKey(), &entclient.EntitledAndAssignedServicesResponseObject{
		EntitledServices: []entclient.EntitledServicesResponseObject{{
			Name: new(testService),
			ServicePlans: []entclient.ServicePlanResponseObject{{
				Name:             new(testPlan),
				UniqueIdentifier: new("stale-plan-id"),
			}},
		}},
	}, time.Now())

	before := snapshot()
	fresh, err := client.DescribeInstanceFresh(t.Context(), key)
	require.NoError(t, err)
	require.Equal(t, new(testPlan), fresh.EntitledServicePlan.Name)
	require.Nil(t, fresh.EntitledServicePlan.UniqueIdentifier, "fresh read must return the server plan, not the seeded plan ID")
	require.Equal(t, lookupCounts{get: 1}, snapshot().since(before))

	before = snapshot()
	warm, err := client.DescribeInstance(t.Context(), key)
	require.NoError(t, err)
	require.Equal(t, fresh, warm)
	require.Equal(t, lookupCounts{hit: 1}, snapshot().since(before))
}

type cacheRoundTripFunc func(*http.Request) (*http.Response, error)

func (f cacheRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestEntitlementAssignmentCacheMetrics_JoinedFlight(t *testing.T) {
	recorder := httptest.NewRecorder()
	assignmentsHandler(new(int), new(sync.Mutex))(recorder, nil)
	payload := recorder.Body.String()

	synctest.Test(t, func(t *testing.T) {
		key := newCacheMetricsKey(t)
		entered, release := make(chan struct{}), make(chan struct{})
		releaseTransport := sync.OnceFunc(func() { close(release) })
		defer releaseTransport() // Let workers finish even if an assertion fails.

		var calls atomic.Uint64
		cfg := entclient.NewConfiguration()
		cfg.Servers = []entclient.ServerConfiguration{{URL: "https://entitlements.invalid"}}
		cfg.HTTPClient = &http.Client{Transport: cacheRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(payload)),
				Request:    req,
			}, nil
		})}
		client := NewEntitlementsClient(btp.Client{EntitlementsServiceClient: entclient.NewAPIClient(cfg).ManageAssignedEntitlementsAPI})
		snapshot := newLookupSnapshot(t, calls.Load)

		type describeResult struct {
			instance *Instance
			err      error
		}
		results := make(chan describeResult, 2)
		describe := func() {
			instance, err := client.DescribeInstance(t.Context(), key)
			results <- describeResult{instance, err}
		}

		before := snapshot()
		go describe()
		<-entered
		go describe()
		// The leader cannot leave the transport and the follower has run
		// until blocked, so this cannot pass with a late warm-cache caller.
		synctest.Wait()
		require.Empty(t, results, "neither caller should finish before the transport is released")
		require.Equal(t, lookupCounts{miss: 1, get: 1}, snapshot().since(before))

		releaseTransport()
		first, second := <-results, <-results
		require.NoError(t, first.err)
		require.NoError(t, second.err)
		require.Equal(t, new(testPlan), first.instance.EntitledServicePlan.Name)
		require.Equal(t, first.instance, second.instance)
		require.Equal(t, lookupCounts{miss: 1, get: 1}, snapshot().since(before))
	})
}
