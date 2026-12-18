package entitlement

import (
	"errors"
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

func newCoalescedTestKey(t *testing.T) ExternalNameKey {
	t.Helper()
	// Subtest names contain slashes, which aren't valid in an external-name segment.
	subaccount := strings.ReplaceAll(t.Name(), "/", "-")
	key, err := NewExternalNameKey(newTestCR(testService, testPlan, subaccount))
	require.NoError(t, err)
	require.False(t, cacheContains(key.CacheKey()))
	t.Cleanup(func() { describeCache.Delete(key.CacheKey()) })
	return key
}

type coalescedCounts struct{ normal, fresh float64 }

func (after coalescedCounts) since(before coalescedCounts) coalescedCounts {
	return coalescedCounts{normal: after.normal - before.normal, fresh: after.fresh - before.fresh}
}

// The collector is process-wide; a mode with no series yet has a baseline of zero.
func newCoalescedSnapshot(t *testing.T) func() coalescedCounts {
	t.Helper()
	reg := prometheus.NewRegistry()
	require.NoError(t, entitlementmetrics.RegisterFetchCoalesced(reg))
	return func() coalescedCounts {
		t.Helper()
		var counts coalescedCounts
		families, err := reg.Gather()
		require.NoError(t, err)
		for _, family := range families {
			for _, sample := range family.GetMetric() {
				for _, label := range sample.GetLabel() {
					switch label.GetValue() {
					case "normal":
						counts.normal = sample.GetCounter().GetValue()
					case "fresh":
						counts.fresh = sample.GetCounter().GetValue()
					}
				}
			}
		}
		return counts
	}
}

type coalescedReadResult struct {
	instance *Instance
	err      error
}

func assertServerPlan(t *testing.T, result coalescedReadResult) {
	t.Helper()
	require.NoError(t, result.err)
	require.NotNil(t, result.instance)
	require.NotNil(t, result.instance.EntitledServicePlan)
	require.Equal(t, new(testPlan), result.instance.EntitledServicePlan.Name)
	require.Nil(t, result.instance.EntitledServicePlan.UniqueIdentifier, "server plan has no ID, unlike the seeded plan")
}

func TestEntitlementAssignmentFetchCoalesced(t *testing.T) {
	recorder := httptest.NewRecorder()
	assignmentsHandler(new(int), new(sync.Mutex))(recorder, nil)
	payload := recorder.Body.String()

	for _, tc := range []struct {
		name                string
		normal, fresh       int // callers per mode, including the leader
		fail, seedWarmCache bool
		want                coalescedCounts
	}{
		{name: "normal_success", normal: 5, want: coalescedCounts{normal: 4}},
		{name: "fresh_success", fresh: 5, seedWarmCache: true, want: coalescedCounts{fresh: 4}},
		{name: "normal_failure", normal: 5, fail: true, want: coalescedCounts{normal: 4}},
		{name: "fresh_failure", fresh: 5, fail: true, want: coalescedCounts{fresh: 4}},
		{name: "separate_modes", normal: 2, fresh: 3, want: coalescedCounts{normal: 1, fresh: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				key := newCoalescedTestKey(t)
				if tc.seedWarmCache {
					describeCacheStore(key.CacheKey(), &entclient.EntitledAndAssignedServicesResponseObject{
						EntitledServices: []entclient.EntitledServicesResponseObject{{
							Name: new(testService),
							ServicePlans: []entclient.ServicePlanResponseObject{{
								Name: new(testPlan), UniqueIdentifier: new("stale-plan-id"),
							}},
						}},
					}, time.Now().Add(-time.Second))
				}

				results := make(chan coalescedReadResult, tc.normal+tc.fresh)
				requests := make(chan *http.Request, cap(results)+1)
				release := make(chan struct{})
				releaseTransport := sync.OnceFunc(func() { close(release) })
				defer releaseTransport()

				fetchErr := errors.New("assignment transport failed")
				fail := tc.fail
				cfg := entclient.NewConfiguration()
				cfg.Servers = []entclient.ServerConfiguration{{URL: "https://entitlements.invalid"}}
				cfg.HTTPClient = &http.Client{Transport: cacheRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					requests <- req
					<-release
					if fail {
						return nil, fetchErr
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(payload)),
						Request:    req,
					}, nil
				})}
				client := NewEntitlementsClient(btp.Client{EntitlementsServiceClient: entclient.NewAPIClient(cfg).ManageAssignedEntitlementsAPI})
				read := func(fresh bool) coalescedReadResult {
					if fresh {
						instance, err := client.DescribeInstanceFresh(t.Context(), key)
						return coalescedReadResult{instance, err}
					}
					instance, err := client.DescribeInstance(t.Context(), key)
					return coalescedReadResult{instance, err}
				}
				start := func(fresh bool) { go func() { results <- read(fresh) }() }
				snapshot := newCoalescedSnapshot(t)
				before := snapshot()

				leaders := 0
				if tc.normal > 0 {
					start(false)
					leaders++
					synctest.Wait()
					require.Len(t, requests, leaders, "normal leader must enter transport")
				}
				if tc.fresh > 0 {
					start(true)
					leaders++
					synctest.Wait()
					require.Len(t, requests, leaders, "fresh leader must enter transport independently")
				}
				for i := 1; i < tc.normal; i++ {
					start(false)
				}
				for i := 1; i < tc.fresh; i++ {
					start(true)
				}
				// Followers have run until blocked; a late warm-cache read cannot satisfy this check.
				synctest.Wait()
				require.Len(t, requests, leaders, "only leaders should enter transport")
				require.Empty(t, results)
				require.Equal(t, coalescedCounts{}, snapshot().since(before))

				releaseTransport()
				for range cap(results) {
					result := <-results
					if tc.fail {
						require.ErrorIs(t, result.err, fetchErr)
						require.Nil(t, result.instance)
					} else {
						assertServerPlan(t, result)
					}
				}
				require.Len(t, requests, leaders)
				require.Equal(t, tc.want, snapshot().since(before))

				if tc.fail {
					require.False(t, cacheContains(key.CacheKey()))
					fail = false
					assertServerPlan(t, read(tc.fresh > 0))
					leaders++
					require.Len(t, requests, leaders, "a failed fetch must not serve the next read")
				}
				assertServerPlan(t, read(false))
				require.Len(t, requests, leaders, "a warm normal read must use the cached server plan")
				require.Equal(t, tc.want, snapshot().since(before), "lone fetch and warm reads must not count")
				for range leaders {
					req := <-requests
					require.Equal(t, http.MethodGet, req.Method)
					require.Equal(t, testAssignmentsPath, req.URL.Path)
				}
			})
		})
	}

	t.Run("shared_cache_result", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			key := newCoalescedTestKey(t).CacheKey()
			cached := &entclient.EntitledAndAssignedServicesResponseObject{}
			describeCacheStore(key, cached, time.Now())
			lookupSnapshot := newLookupSnapshot(t, func() uint64 { return 0 })
			snapshot := newCoalescedSnapshot(t)
			before, beforeLookup := snapshot(), lookupSnapshot()
			release := make(chan struct{})
			releaseLookup := sync.OnceFunc(func() { close(release) })
			defer releaseLookup()

			var lookups, fetches atomic.Int32
			lookup := func() *entclient.EntitledAndAssignedServicesResponseObject {
				lookups.Add(1)
				resp := describeCacheGet(key)
				<-release
				return resp
			}
			fetch := func() (*entclient.EntitledAndAssignedServicesResponseObject, error) {
				fetches.Add(1)
				return nil, errors.New("unexpected fetch")
			}
			type result struct {
				response *entclient.EntitledAndAssignedServicesResponseObject
				err      error
			}
			results := make(chan result, 5)
			read := func() {
				resp, err := coalesceAssignmentFetch(key, false, lookup, fetch)
				results <- result{resp, err}
			}
			go read()
			synctest.Wait()
			require.EqualValues(t, 1, lookups.Load())
			for i := 1; i < cap(results); i++ {
				go read()
			}
			synctest.Wait()
			require.EqualValues(t, 1, lookups.Load(), "followers must join the blocked cache lookup")
			require.Empty(t, results)
			require.Equal(t, coalescedCounts{}, snapshot().since(before))

			releaseLookup()
			for range cap(results) {
				got := <-results
				require.NoError(t, got.err)
				require.Same(t, cached, got.response)
			}
			require.EqualValues(t, 1, lookups.Load())
			require.Zero(t, fetches.Load())
			require.Equal(t, lookupCounts{hit: 1}, lookupSnapshot().since(beforeLookup))
			require.Equal(t, coalescedCounts{}, snapshot().since(before))
		})
	})
}
