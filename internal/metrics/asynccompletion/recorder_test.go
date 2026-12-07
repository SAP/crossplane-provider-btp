package asynccompletion

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
)

func TestRecorderPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := prometheus.NewRegistry()
		const ttl = time.Minute
		r, err := newRecorder(reg, 2, ttl)
		if err != nil {
			t.Fatal(err)
		}
		checkPending := func(guids ...string) {
			t.Helper()
			if len(r.pending) != len(guids) || r.order.Len() != len(guids) {
				t.Fatalf("pending map/list have %d/%d entries, want %v", len(r.pending), r.order.Len(), guids)
			}
			for _, guid := range guids {
				if _, ok := r.pending[subaccountKey{uid: "uid", guid: guid}]; !ok {
					t.Errorf("pending store missing %s", guid)
				}
			}
		}

		r.StartSubaccountCreate("uid", "A")
		r.StartSubaccountCreate("", "A")
		r.StartSubaccountCreate("uid", "")
		r.FinishSubaccountCreate("", "A", "OK")
		r.FinishSubaccountCreate("uid", "", "OK")
		r.FinishSubaccountCreate("wrong-uid", "A", "OK")
		r.FinishSubaccountCreate("uid", "wrong-guid", "OK")
		r.FinishSubaccountCreate("uid", "A", "CREATING")
		checkPending("A")
		checkTracking(t, gather(t, reg), 1, 0, 0)
		time.Sleep(time.Second)
		r.StartSubaccountCreate("uid", "B")
		checkPending("A", "B")
		r.StartSubaccountCreate("uid", "A") // Must not refresh A or move it after B.
		checkTracking(t, gather(t, reg), 2, 0, 0)
		time.Sleep(time.Second)
		r.StartSubaccountCreate("uid", "C")
		checkPending("B", "C")
		checkTracking(t, gather(t, reg), 2, 0, 1)
		r.FinishSubaccountCreate("uid", "A", "CREATION_FAILED") // Evicted.
		r.StartSubaccountCreate("uid", "B")                     // Do not reset its start.
		time.Sleep(time.Second)
		r.FinishSubaccountCreate("uid", "B", "OK")
		checkPending("C")
		checkTracking(t, gather(t, reg), 1, 0, 1)
		r.FinishSubaccountCreate("uid", "B", "OK")
		r.FinishSubaccountCreate("uid", "C", "OK")
		checkPending()
		checkTracking(t, gather(t, reg), 0, 0, 1)

		r.StartSubaccountCreate("uid", "D")
		r.StartSubaccountCreate("uid", "E")
		time.Sleep(ttl - time.Nanosecond)
		r.StartSubaccountCreate("uid", "E") // Do not extend its TTL.
		r.FinishSubaccountCreate("uid", "D", "OK")
		time.Sleep(time.Nanosecond)
		r.FinishSubaccountCreate("uid", "E", "CREATION_FAILED") // Exactly TTL, without a prior scrape.
		checkPending()
		checkTracking(t, gather(t, reg), 0, 1, 1)

		r.StartSubaccountCreate("uid", "F")
		time.Sleep(time.Second)
		r.StartSubaccountCreate("uid", "G")
		time.Sleep(ttl - time.Second)
		r.StartSubaccountCreate("uid", "H") // Prune F at capacity instead of evicting.
		checkPending("G", "H")
		checkTracking(t, gather(t, reg), 2, 2, 1)
		r.FinishSubaccountCreate("uid", "F", "CREATION_FAILED")
		r.FinishSubaccountCreate("uid", "G", "OK")
		r.FinishSubaccountCreate("uid", "H", "OK")
		checkPending()

		families := gather(t, reg)
		checkTracking(t, families, 0, 2, 1)
		series := family(families, metricName).GetMetric()
		if len(series) != 1 || !slices.ContainsFunc(series[0].GetLabel(), func(l *dto.LabelPair) bool {
			return l.GetName() == "outcome" && l.GetValue() == "success"
		}) {
			t.Fatalf("want only the success series, got %v", series)
		}
		h := series[0].GetHistogram()
		if want := (ttl + 62*time.Second - time.Nanosecond).Seconds(); h.GetSampleCount() != 5 || math.Abs(h.GetSampleSum()-want) > 1e-12 {
			t.Errorf("count/sum = %d/%v; want 5/%v", h.GetSampleCount(), h.GetSampleSum(), want)
		}
	})
}

func TestRecorderConcurrentCompletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, reg := newTestRecorder(t)
		r.StartSubaccountCreate("uid", "guid")
		time.Sleep(45 * time.Second)
		var polls sync.WaitGroup
		start := make(chan struct{})
		for i := range 30 {
			polls.Go(func() {
				<-start
				r.FinishSubaccountCreate("uid", "guid", []string{"OK", "CREATION_FAILED", "CANCELED"}[i%3])
			})
		}
		close(start)
		polls.Wait()

		families := gather(t, reg)
		checkTracking(t, families, 0, 0, 0)
		series := family(families, metricName).GetMetric()
		if len(series) != 1 {
			t.Fatalf("want exactly one outcome series, got %v", series)
		}
		h := series[0].GetHistogram()
		if h.GetSampleCount() != 1 || h.GetSampleSum() != 45 || len(r.pending) != 0 || r.order.Len() != 0 {
			t.Errorf("want one 45s sample and no pending entries; got histogram %v and %d/%d pending map/list entries", h, len(r.pending), r.order.Len())
		}
	})
}

func TestRecorderMetricsEndpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := prometheus.NewRegistry()
		r, err := newRecorder(reg, 2, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NewRecorder(reg); err == nil {
			t.Fatal("duplicate registration succeeded")
		}
		mux := http.NewServeMux()
		mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
		scrape := func() string {
			t.Helper()
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if res.Code != http.StatusOK {
				t.Fatalf("scrape status = %d; want 200", res.Code)
			}
			return res.Body.String()
		}

		const (
			uid         = "fixture-uid"
			successGUID = "fixture-success-guid"
			failedGUID  = "fixture-failed-guid"
			evictedGUID = "fixture-evicted-guid"
			expiredGUID = "fixture-expired-guid"
		)
		checkScrape := func(pending, expired, capacity int, histogram []string) {
			t.Helper()
			const gauge = "provider_btp_async_operation_pending"
			const counter = "provider_btp_async_operation_tracking_dropped_total"
			const labels = `kind="Subaccount",operation="create"`
			want := append([]string{
				"# TYPE " + gauge + " gauge",
				fmt.Sprintf("%s{%s} %d", gauge, labels, pending),
				"# TYPE " + counter + " counter",
				fmt.Sprintf(`%s{%s,reason="capacity"} %d`, counter, labels, capacity),
				fmt.Sprintf(`%s{%s,reason="expired"} %d`, counter, labels, expired),
			}, histogram...)
			body := scrape()
			for _, id := range []string{uid, successGUID, failedGUID, evictedGUID, expiredGUID} {
				if strings.Contains(body, id) {
					t.Errorf("resource identifier %q exposed in scrape", id)
				}
			}
			var got []string
			for line := range strings.SplitSeq(strings.TrimSpace(body), "\n") {
				if !strings.HasPrefix(line, "# HELP ") {
					got = append(got, line)
				}
			}
			slices.Sort(want)
			slices.Sort(got)
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("unexpected /metrics scrape (-want +got):\n%s", diff)
			}
		}
		checkScrape(0, 0, 0, nil)
		r.StartSubaccountCreate(uid, evictedGUID)
		r.StartSubaccountCreate(uid, successGUID)
		checkScrape(2, 0, 0, nil)
		r.StartSubaccountCreate(uid, failedGUID)
		checkScrape(2, 0, 1, nil)
		time.Sleep(45 * time.Second)
		r.FinishSubaccountCreate(uid, successGUID, "OK")
		time.Sleep(75 * time.Second)
		r.FinishSubaccountCreate(uid, failedGUID, "CANCELED")

		// Check every exposed sample (including label sets and cumulative buckets).
		const name = "provider_btp_async_operation_completion_duration_seconds"
		want := []string{"# TYPE " + name + " histogram"}
		for _, sample := range []struct {
			outcome string
			seconds float64
		}{{"error", 120}, {"success", 45}} {
			labels := fmt.Sprintf(",operation=\"create\",outcome=%q", sample.outcome)
			for _, bound := range []string{"1", "5", "15", "30", "60", "120", "300", "600", "900", "1800", "3600", "+Inf"} {
				upper, err := strconv.ParseFloat(bound, 64)
				if err != nil {
					t.Fatal(err)
				}
				count := 0
				if upper >= sample.seconds {
					count = 1
				}
				want = append(want, fmt.Sprintf("%s_bucket{kind=\"Subaccount\"%s,le=%q} %d", name, labels, bound, count))
			}
			want = append(want,
				fmt.Sprintf("%s_sum{kind=\"Subaccount\"%s} %g", name, labels, sample.seconds),
				fmt.Sprintf("%s_count{kind=\"Subaccount\"%s} 1", name, labels),
			)
		}
		checkScrape(0, 0, 1, want)
		r.FinishSubaccountCreate(uid, failedGUID, "CANCELED")
		r.StartSubaccountCreate(uid, expiredGUID)
		checkScrape(1, 0, 1, want)
		time.Sleep(time.Hour)
		checkScrape(0, 1, 1, want)
		r.FinishSubaccountCreate(uid, expiredGUID, "OK")
		checkScrape(0, 1, 1, want)
	})
}

func TestRecorderIdleExpiryAndReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, reg := newTestRecorder(t)
		r.StartSubaccountCreate("uid", "A")
		r.StartSubaccountCreate("uid", "B")
		time.Sleep(time.Hour - time.Nanosecond)
		checkTracking(t, gather(t, reg), 2, 0, 0)
		time.Sleep(time.Nanosecond)
		for range 2 {
			checkTracking(t, gather(t, reg), 0, 2, 0)
		}
		r.FinishSubaccountCreate("uid", "A", "OK")
		r.FinishSubaccountCreate("uid", "B", "CREATION_FAILED")
		r.StartSubaccountCreate("uid", "still-pending")
		families := gather(t, reg)
		checkTracking(t, families, 1, 2, 0)
		if family(families, metricName) != nil {
			t.Fatal("late terminal observations produced completion samples")
		}
		fresh, freshReg := newTestRecorder(t)
		checkTracking(t, gather(t, freshReg), 0, 0, 0)
		fresh.FinishSubaccountCreate("uid", "still-pending", "OK")
		families = gather(t, freshReg)
		checkTracking(t, families, 0, 0, 0)
		if family(families, metricName) != nil {
			t.Fatal("new recorder matched a start from the old recorder")
		}
	})
}

func TestRecorderConcurrentExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, reg := newTestRecorder(t)
		r.StartSubaccountCreate("uid", "guid")
		time.Sleep(time.Hour)
		var workers sync.WaitGroup
		start := make(chan struct{})
		var snapshots [20][]*dto.MetricFamily
		var errs [len(snapshots)]error
		for i := range snapshots {
			workers.Go(func() {
				<-start
				snapshots[i], errs[i] = reg.Gather()
			})
			workers.Go(func() {
				<-start
				r.FinishSubaccountCreate("uid", "guid", "OK")
			})
		}
		close(start)
		workers.Wait()
		for i, families := range snapshots {
			if errs[i] != nil {
				t.Fatal(errs[i])
			}
			checkTracking(t, families, 0, 1, 0)
			if family(families, metricName) != nil {
				t.Fatalf("scrape %d observed a completion at TTL", i)
			}
		}
		checkTracking(t, gather(t, reg), 0, 1, 0)
	})
}

func TestRecorderSyntheticBatches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl = time.Minute
		newBatch := func() (*Recorder, *prometheus.Registry) {
			t.Helper()
			reg := prometheus.NewRegistry()
			r, err := newRecorder(reg, 3, ttl)
			if err != nil {
				t.Fatal(err)
			}
			return r, reg
		}
		baseline, baselineReg := newBatch()
		delayed, delayedReg := newBatch()
		for _, r := range []*Recorder{baseline, delayed} {
			r.StartSubaccountCreate("uid", "A")
			r.StartSubaccountCreate("uid", "B")
		}
		delayed.StartSubaccountCreate("uid", "C")
		time.Sleep(10 * time.Second)
		baseline.FinishSubaccountCreate("uid", "A", "OK")
		delayed.FinishSubaccountCreate("uid", "A", "OK")
		time.Sleep(10 * time.Second)
		baseline.FinishSubaccountCreate("uid", "B", "OK")
		delayed.FinishSubaccountCreate("uid", "B", "OK")

		type bucket struct {
			bound float64
			count uint64
		}
		successBuckets := func(families []*dto.MetricFamily) []bucket {
			t.Helper()
			series := family(families, metricName).GetMetric()
			if len(series) != 1 || !slices.ContainsFunc(series[0].GetLabel(), func(l *dto.LabelPair) bool {
				return l.GetName() == "outcome" && l.GetValue() == "success"
			}) {
				t.Fatalf("want only the success series, got %v", series)
			}
			h := series[0].GetHistogram()
			if h.GetSampleCount() != 2 || h.GetSampleSum() != 30 {
				t.Fatalf("want two measured successes totaling 30s, got %v", h)
			}
			var buckets []bucket
			for _, b := range h.GetBucket() {
				buckets = append(buckets, bucket{b.GetUpperBound(), b.GetCumulativeCount()})
			}
			return buckets
		}
		want := successBuckets(gather(t, baselineReg))
		checkBatches := func(delayedPending, delayedExpired float64) {
			t.Helper()
			for _, batch := range []struct {
				reg              *prometheus.Registry
				pending, expired float64
			}{{baselineReg, 0, 0}, {delayedReg, delayedPending, delayedExpired}} {
				families := gather(t, batch.reg)
				checkTracking(t, families, batch.pending, batch.expired, 0)
				if got := successBuckets(families); !slices.Equal(want, got) {
					t.Errorf("success buckets changed: want %v, got %v", want, got)
				}
			}
		}
		checkBatches(1, 0)
		time.Sleep(ttl - 20*time.Second)
		checkBatches(0, 1)
		time.Sleep(time.Second)
		delayed.FinishSubaccountCreate("uid", "C", "OK")
		checkBatches(0, 1)
	})
}

func gather(t *testing.T, reg *prometheus.Registry) []*dto.MetricFamily {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	return families
}

func family(families []*dto.MetricFamily, name string) *dto.MetricFamily {
	for _, f := range families {
		if f.GetName() == name {
			return f
		}
	}
	return nil
}

func checkTracking(t *testing.T, families []*dto.MetricFamily, pending, expired, capacity float64) {
	t.Helper()
	gauge := family(families, "provider_btp_async_operation_pending").GetMetric()
	if len(gauge) != 1 || gauge[0].GetGauge() == nil || gauge[0].GetGauge().GetValue() != pending {
		t.Errorf("pending series = %v; want %v", gauge, pending)
	}
	drops := make(map[string]float64)
	for _, m := range family(families, "provider_btp_async_operation_tracking_dropped_total").GetMetric() {
		for _, label := range m.GetLabel() {
			if label.GetName() == "reason" {
				drops[label.GetValue()] = m.GetCounter().GetValue()
			}
		}
	}
	if diff := cmp.Diff(map[string]float64{"expired": expired, "capacity": capacity}, drops); diff != "" {
		t.Errorf("tracking drops (-want +got):\n%s", diff)
	}
}

func newTestRecorder(t *testing.T) (*Recorder, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	r, err := NewRecorder(reg)
	if err != nil {
		t.Fatal(err)
	}
	return r, reg
}
