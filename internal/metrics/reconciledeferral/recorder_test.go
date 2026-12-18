package reconciledeferral_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/ratelimiter"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/sap/crossplane-provider-btp/internal/metrics/reconciledeferral"
)

const controllerName = "managed/example"

type limiterCall struct {
	method, key string
}

type scriptedLimiter struct {
	t      *testing.T
	delays []time.Duration
	calls  []limiterCall
}

func (l *scriptedLimiter) When(key string) time.Duration {
	l.calls = append(l.calls, limiterCall{"When", key})
	require.NotEmpty(l.t, l.delays, "unexpected When(%q)", key)
	d := l.delays[0]
	l.delays = l.delays[1:]
	return d
}

func (l *scriptedLimiter) Forget(key string) {
	l.calls = append(l.calls, limiterCall{"Forget", key})
}

func (l *scriptedLimiter) NumRequeues(key string) int {
	l.calls = append(l.calls, limiterCall{"NumRequeues", key})
	return 7
}

func newRecorder(t *testing.T) (*prometheus.Registry, *reconciledeferral.Recorder) {
	t.Helper()
	reg := prometheus.NewRegistry()
	rec, err := reconciledeferral.NewRecorder(reg)
	require.NoError(t, err)
	return reg, rec
}

func checkHistogram(t *testing.T, reg *prometheus.Registry, count uint64, sum float64) *dto.Histogram {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	if count == 0 {
		require.Empty(t, families)
		return nil
	}
	require.Len(t, families, 1)
	family := families[0]
	require.Equal(t, "provider_btp_reconcile_rate_limit_deferral_seconds", family.GetName())
	require.Equal(t, dto.MetricType_HISTOGRAM, family.GetType())
	require.Len(t, family.GetMetric(), 1)
	m := family.GetMetric()[0]
	require.Len(t, m.GetLabel(), 1)
	require.Equal(t, "controller", m.GetLabel()[0].GetName())
	require.Equal(t, controllerName, m.GetLabel()[0].GetValue())
	h := m.GetHistogram()
	require.NotNil(t, h)
	require.Equal(t, count, h.GetSampleCount())
	require.Equal(t, sum, h.GetSampleSum())
	return h
}

func TestRecorder(t *testing.T) {
	reg, _ := newRecorder(t)
	duplicate, err := reconciledeferral.NewRecorder(reg)
	require.Nil(t, duplicate)
	var alreadyRegistered prometheus.AlreadyRegisteredError
	require.ErrorAs(t, err, &alreadyRegistered)
	require.ErrorContains(t, err, "register provider_btp_reconcile_rate_limit_deferral_seconds")
	checkHistogram(t, reg, 0, 0)
}

func TestRecordingLimiter(t *testing.T) {
	reg, rec := newRecorder(t)
	delays := []time.Duration{0, -time.Millisecond, 1250 * time.Millisecond}
	limiter := &scriptedLimiter{t: t, delays: delays}
	var disabled *reconciledeferral.Recorder
	require.Same(t, limiter, disabled.Wrap(controllerName, limiter))
	wrapped := rec.Wrap(controllerName, limiter)

	for _, d := range delays[:2] {
		require.Equal(t, d, wrapped.When("sentinel"))
		checkHistogram(t, reg, 0, 0)
	}
	require.Equal(t, delays[2], wrapped.When("sentinel"))
	h := checkHistogram(t, reg, 1, 1.25)
	require.Len(t, h.GetBucket(), 15)
	require.Equal(t, float64(1), h.GetBucket()[6].GetUpperBound())
	require.Zero(t, h.GetBucket()[6].GetCumulativeCount())
	require.Equal(t, float64(2), h.GetBucket()[7].GetUpperBound())
	require.Equal(t, uint64(1), h.GetBucket()[7].GetCumulativeCount())

	wrapped.Forget("sentinel")
	require.Equal(t, 7, wrapped.NumRequeues("sentinel"))
	require.Equal(t, []limiterCall{
		{"When", "sentinel"}, {"When", "sentinel"}, {"When", "sentinel"},
		{"Forget", "sentinel"}, {"NumRequeues", "sentinel"},
	}, limiter.calls)
	checkHistogram(t, reg, 1, 1.25)
}

func request(name string) reconcile.Request {
	return reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "ns", Name: name}}
}

func TestRecordingLimiterDeferrals(t *testing.T) {
	const delay = 1250 * time.Millisecond
	const poll = 30 * time.Second
	sentinel := errors.New("inner failure")
	immediate, deferred, failing := request("immediate"), request("deferred"), request("failing")
	run := func(rec *reconciledeferral.Recorder, reg *prometheus.Registry) []limiterCall {
		limiter := &scriptedLimiter{t: t, delays: []time.Duration{0, delay, 0}}
		var innerCalls []reconcile.Request
		inner := reconcile.Func(func(_ context.Context, req reconcile.Request) (reconcile.Result, error) {
			innerCalls = append(innerCalls, req)
			switch req {
			case deferred:
				return reconcile.Result{RequeueAfter: poll}, nil
			case failing:
				return reconcile.Result{}, sentinel
			default:
				return reconcile.Result{}, nil
			}
		})
		wrapper := ratelimiter.NewReconciler(controllerName, inner, rec.Wrap(controllerName, limiter))
		for _, step := range []struct {
			req        reconcile.Request
			after      time.Duration
			err        error
			innerCount int
			samples    uint64
		}{
			{immediate, 0, nil, 1, 0},
			{deferred, delay, nil, 1, 1},
			{deferred, poll, nil, 2, 1},
			{failing, 0, sentinel, 3, 1},
		} {
			got, err := wrapper.Reconcile(t.Context(), step.req)
			require.Equal(t, step.err, err)
			require.Equal(t, reconcile.Result{RequeueAfter: step.after}, got)
			require.Len(t, innerCalls, step.innerCount)
			if reg != nil {
				checkHistogram(t, reg, step.samples, float64(step.samples)*delay.Seconds())
			}
		}
		require.Equal(t, []reconcile.Request{immediate, deferred, failing}, innerCalls)
		return limiter.calls
	}

	control := run(nil, nil)
	require.Equal(t, []limiterCall{
		{"When", controllerName + immediate.String()}, {"Forget", controllerName + immediate.String()},
		{"When", controllerName + deferred.String()}, {"Forget", controllerName + deferred.String()},
		{"When", controllerName + failing.String()}, {"Forget", controllerName + failing.String()},
	}, control)
	reg, rec := newRecorder(t)
	require.Equal(t, control, run(rec, reg))
}

type fixedTimeLimiter struct {
	*ratelimiter.BucketRateLimiter
	at time.Time
}

// Reserve from Crossplane's configured bucket without advancing real time.
func (l fixedTimeLimiter) When(string) time.Duration {
	return l.Limiter.ReserveN(l.at, 1).DelayFrom(l.at)
}

func TestReconcileRateLimitSyntheticBurst(t *testing.T) {
	for _, tc := range []struct {
		rps, admissions, deferrals int
	}{{1, 10, 20}, {2, 20, 10}} {
		t.Run(fmt.Sprintf("%d_rps", tc.rps), func(t *testing.T) {
			reg, rec := newRecorder(t)
			limiter := fixedTimeLimiter{BucketRateLimiter: ratelimiter.NewGlobal(tc.rps), at: time.Unix(1, 0)}
			var admissions, deferrals int
			var sum float64
			inner := reconcile.Func(func(context.Context, reconcile.Request) (reconcile.Result, error) {
				admissions++
				return reconcile.Result{}, nil
			})
			wrapper := ratelimiter.NewReconciler(controllerName, inner, rec.Wrap(controllerName, limiter))
			for i := range 30 {
				result, err := wrapper.Reconcile(t.Context(), request(fmt.Sprintf("burst-%d", i)))
				require.NoError(t, err)
				if result.RequeueAfter > 0 {
					deferrals++
					sum += result.RequeueAfter.Seconds()
				}
			}
			require.Equal(t, tc.admissions, admissions)
			require.Equal(t, tc.deferrals, deferrals)
			checkHistogram(t, reg, uint64(deferrals), sum)
		})
	}
}
