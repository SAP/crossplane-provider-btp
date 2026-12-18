package asynccompletion

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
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
		checkPending("A")
		time.Sleep(time.Second)
		r.StartSubaccountCreate("uid", "B")
		checkPending("A", "B")
		time.Sleep(time.Second)
		r.StartSubaccountCreate("uid", "C")
		checkPending("B", "C")
		r.FinishSubaccountCreate("uid", "A", "CREATION_FAILED") // Evicted.
		r.StartSubaccountCreate("uid", "B")                     // Do not reset its start.
		time.Sleep(time.Second)
		r.FinishSubaccountCreate("uid", "B", "OK")
		checkPending("C")
		r.FinishSubaccountCreate("uid", "B", "OK")
		r.FinishSubaccountCreate("uid", "C", "OK")
		checkPending()

		r.StartSubaccountCreate("uid", "D")
		r.StartSubaccountCreate("uid", "E")
		time.Sleep(ttl - time.Nanosecond)
		r.StartSubaccountCreate("uid", "E") // Do not extend its TTL.
		r.FinishSubaccountCreate("uid", "D", "OK")
		time.Sleep(time.Nanosecond)
		r.FinishSubaccountCreate("uid", "E", "CREATION_FAILED") // Exactly TTL.
		checkPending()

		r.StartSubaccountCreate("uid", "F")
		time.Sleep(time.Second)
		r.StartSubaccountCreate("uid", "G")
		time.Sleep(ttl - time.Second)
		r.StartSubaccountCreate("uid", "H") // Prune F, retain G.
		checkPending("G", "H")
		r.FinishSubaccountCreate("uid", "F", "CREATION_FAILED")
		r.FinishSubaccountCreate("uid", "G", "OK")
		r.FinishSubaccountCreate("uid", "H", "OK")
		checkPending()

		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		if len(families) != 1 || len(families[0].GetMetric()) != 1 {
			t.Fatalf("want only the success series, got %v", families)
		}
		h := families[0].GetMetric()[0].GetHistogram()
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

		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		if len(families) != 1 || len(families[0].GetMetric()) != 1 {
			t.Fatalf("want exactly one outcome series, got %v", families)
		}
		h := families[0].GetMetric()[0].GetHistogram()
		if h.GetSampleCount() != 1 || h.GetSampleSum() != 45 || len(r.pending) != 0 || r.order.Len() != 0 {
			t.Errorf("want one 45s sample and no pending entries; got histogram %v and %d/%d pending map/list entries", h, len(r.pending), r.order.Len())
		}
	})
}

func TestRecorderMetricsEndpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, reg := newTestRecorder(t)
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

		const uid, successGUID, failedGUID = "fixture-uid", "fixture-success-guid", "fixture-failed-guid"
		r.StartSubaccountCreate(uid, successGUID)
		r.StartSubaccountCreate(uid, failedGUID)
		if got := scrape(); got != "" {
			t.Fatalf("pending starts must not emit series; got %s", got)
		}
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
		body := scrape()
		for _, id := range []string{uid, successGUID, failedGUID} {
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
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("unexpected /metrics scrape (-want +got):\n%s", diff)
		}
	})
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
