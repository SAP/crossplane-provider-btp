package pollinterval

import (
	"math"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	accountv1alpha1 "github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	environmentv1alpha1 "github.com/sap/crossplane-provider-btp/apis/environment/v1alpha1"
	oidcv1alpha1 "github.com/sap/crossplane-provider-btp/apis/oidc/v1alpha1"
	providerv1alpha1 "github.com/sap/crossplane-provider-btp/apis/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The hook finds Deadliners by a runtime type assertion; these keep a
// signature slip in apis/ from silently disabling the deadline cap.
var (
	_ Deadliner = (*accountv1alpha1.ServiceBinding)(nil)
	_ Deadliner = (*environmentv1alpha1.KymaEnvironmentBinding)(nil)
	_ Deadliner = (*oidcv1alpha1.CertBasedOIDCLogin)(nil)
	_ Deadliner = (*oidcv1alpha1.KubeConfigGenerator)(nil)
)

var t0 = time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)

func nowT0() time.Time { return t0 }

func mr(gen int64, ann string, conds ...xpv2.Condition) *fake.LegacyManaged {
	m := &fake.LegacyManaged{}
	m.SetGeneration(gen)
	if ann != "" {
		meta.AddAnnotations(m, map[string]string{meta.AnnotationKeyPollInterval: ann})
	}
	m.SetConditions(conds...)
	return m
}

func cond(t xpv2.ConditionType, s corev1.ConditionStatus, r xpv2.ConditionReason, ago time.Duration, og int64) xpv2.Condition {
	return xpv2.Condition{Type: t, Status: s, Reason: r, LastTransitionTime: metav1.NewTime(t0.Add(-ago)), ObservedGeneration: og}
}

func synced(ago time.Duration) xpv2.Condition {
	return cond(xpv2.TypeSynced, corev1.ConditionTrue, xpv2.ReasonReconcileSuccess, ago, 1)
}

func ready(ago time.Duration) xpv2.Condition {
	return cond(xpv2.TypeReady, corev1.ConditionTrue, xpv2.ReasonAvailable, ago, 0)
}

type deadlined struct {
	*fake.LegacyManaged
	at time.Time
	ok bool
}

func (d deadlined) NextPollDeadline() (time.Time, bool) { return d.at, d.ok }

// cfg yields T = 30m / log2(8) = 10m exactly.
var cfg = Config{Poll: time.Minute, PollMax: 8 * time.Minute, PollMaxAfter: 30 * time.Minute}

// checkSelection verifies both the selected delay and the observation for a single call.
func checkSelection(t *testing.T, c Config, mg resource.Managed, base time.Duration, draw float64, want time.Duration, wantReason Reason) (count int, sum float64) {
	t.Helper()
	var samples []struct {
		reason  Reason
		seconds float64
	}
	draws := 0
	hook := newHook(c, nowT0, func() float64 { draws++; return draw }, func(reason Reason, delay time.Duration) {
		samples = append(samples, struct {
			reason  Reason
			seconds float64
		}{reason, delay.Seconds()})
	})
	got := hook(mg, base)
	if got != want {
		t.Errorf("selected delay = %v, want %v", got, want)
	}
	if len(samples) != 1 || samples[0].reason != wantReason || samples[0].seconds != got.Seconds() {
		t.Errorf("observations = %v, want exactly one (%s, %v)", samples, wantReason, got.Seconds())
	}
	wantDraws := 0
	if c.JitterPercentage != 0 {
		wantDraws = 1
	}
	if draws != wantDraws {
		t.Errorf("jitter draws = %d, want %d", draws, wantDraws)
	}
	for _, sample := range samples {
		sum += sample.seconds
	}
	return len(samples), sum
}

func TestRules(t *testing.T) {
	zeroReady := ready(0)
	zeroReady.LastTransitionTime = metav1.Time{}
	stable := func() *fake.LegacyManaged { return mr(1, "", ready(45*time.Minute), synced(45*time.Minute)) }

	creating := func(age time.Duration) xpv2.Condition {
		return cond(xpv2.TypeReady, corev1.ConditionFalse, xpv2.ReasonCreating, age, 0)
	}

	cases := map[string]struct {
		cfg        *Config
		mg         resource.Managed
		base       time.Duration
		want       time.Duration
		wantReason Reason
	}{
		"AnnotationWins": {
			mg:   mr(1, "5m", cond(xpv2.TypeReady, corev1.ConditionFalse, xpv2.ReasonCreating, time.Minute, 0), synced(time.Hour)),
			base: 5 * time.Minute, want: 5 * time.Minute, wantReason: reasonAnnotation,
		},
		"AnnotationWinsOverDeadline": {
			mg:   deadlined{mr(1, "10m", ready(time.Hour), synced(time.Hour)), t0.Add(time.Minute), true},
			base: 10 * time.Minute, want: 10 * time.Minute, wantReason: reasonAnnotation,
		},
		"NotSyncedUsesPoll": {
			mg:   mr(1, "", ready(time.Hour), cond(xpv2.TypeSynced, corev1.ConditionFalse, xpv2.ReasonReconcileError, time.Hour, 1)),
			want: time.Minute, wantReason: reasonNotSynced,
		},
		"SyncedBehindGenerationUsesPoll": {
			mg:   mr(3, "", ready(time.Hour), cond(xpv2.TypeSynced, corev1.ConditionTrue, xpv2.ReasonReconcileSuccess, time.Hour, 2)),
			want: time.Minute, wantReason: reasonNotSynced,
		},
		"ZeroObservedGenerationNotBehind": {
			mg:   mr(3, "", ready(time.Hour), cond(xpv2.TypeSynced, corev1.ConditionTrue, xpv2.ReasonReconcileSuccess, time.Hour, 0)),
			want: 8 * time.Minute, wantReason: reasonAdaptive,
		},
		"CreatingInWindow": {
			mg:   mr(1, "", synced(time.Hour), cond(xpv2.TypeReady, corev1.ConditionFalse, xpv2.ReasonCreating, 9*time.Minute+59*time.Second, 0)),
			want: 15 * time.Second, wantReason: reasonCreating,
		},
		"CreatingPastWindow": {
			mg:   mr(1, "", synced(time.Hour), cond(xpv2.TypeReady, corev1.ConditionFalse, xpv2.ReasonCreating, 10*time.Minute, 0)),
			want: time.Minute, wantReason: reasonDefault,
		},
		"CreatingNeverSlowerThanPoll": {
			cfg:  &Config{Poll: 10 * time.Second, PollMax: 8 * time.Minute, PollMaxAfter: 30 * time.Minute},
			mg:   mr(1, "", synced(time.Hour), cond(xpv2.TypeReady, corev1.ConditionFalse, xpv2.ReasonCreating, time.Minute, 0)),
			base: 10 * time.Second, want: 10 * time.Second, wantReason: reasonCreating,
		},
		"NotReadyUsesPoll": {
			mg:   mr(1, "", synced(time.Hour), cond(xpv2.TypeReady, corev1.ConditionFalse, xpv2.ReasonUnavailable, time.Hour, 0)),
			want: time.Minute, wantReason: reasonDefault,
		},
		"AdaptivePollOffUsesPoll": {
			cfg:  &Config{Poll: time.Minute},
			mg:   mr(1, "", ready(time.Hour), synced(time.Hour)),
			want: time.Minute, wantReason: reasonDefault,
		},
		"PollMaxEqualsPollUsesPoll": {
			cfg:  &Config{Poll: time.Minute, PollMax: time.Minute, PollMaxAfter: 30 * time.Minute},
			mg:   mr(1, "", ready(time.Hour), synced(time.Hour)),
			want: time.Minute, wantReason: reasonDefault,
		},
		"GrowthStartsAtPoll":         {mg: mr(1, "", ready(0), synced(0)), want: time.Minute, wantReason: reasonAdaptive},
		"GrowthOneDoubling":          {mg: mr(1, "", ready(time.Hour), synced(10*time.Minute)), want: 2 * time.Minute, wantReason: reasonAdaptive},
		"GrowthTwoDoublings":         {mg: mr(1, "", ready(20*time.Minute), synced(20*time.Minute)), want: 4 * time.Minute, wantReason: reasonAdaptive},
		"GrowthCapped":               {mg: stable(), want: 8 * time.Minute, wantReason: reasonAdaptive},
		"ZeroTransitionTimeUsesPoll": {mg: mr(1, "", zeroReady, synced(time.Hour)), want: time.Minute, wantReason: reasonAdaptive},
		"FutureTransitionUsesPoll":   {mg: mr(1, "", ready(-5*time.Minute), synced(time.Hour)), want: time.Minute, wantReason: reasonAdaptive},
		"OverflowClampsToPollMax": {
			cfg:  &Config{Poll: time.Second, PollMax: 24 * time.Hour, PollMaxAfter: time.Second},
			mg:   mr(1, "", ready(8760*time.Hour), synced(8760*time.Hour)),
			base: time.Second, want: 24 * time.Hour, wantReason: reasonAdaptive,
		},
		"PollMaxBarelyAbovePoll": {
			cfg:  &Config{Poll: time.Minute, PollMax: time.Minute + time.Microsecond, PollMaxAfter: 30 * time.Minute},
			mg:   stable(),
			want: time.Minute + time.Microsecond, wantReason: reasonAdaptive,
		},
		"DeadlineCapsInterval":          {mg: deadlined{stable(), t0.Add(3 * time.Minute), true}, want: 3 * time.Minute, wantReason: reasonDeadline},
		"DeadlineWithinPollUsesPoll":    {mg: deadlined{stable(), t0.Add(20 * time.Second), true}, want: time.Minute, wantReason: reasonDeadline},
		"DeadlinePastUsesPoll":          {mg: deadlined{stable(), t0.Add(-time.Minute), true}, want: time.Minute, wantReason: reasonDeadline},
		"DeadlineBeyondPollMaxNoEffect": {mg: deadlined{stable(), t0.Add(time.Hour), true}, want: 8 * time.Minute, wantReason: reasonAdaptive},
		"ShortAnnotationWinsOverStaleSyncedCreatingAndDeadline": {
			mg:   deadlined{mr(2, "100ms", synced(time.Hour), creating(time.Minute)), t0, true},
			base: time.Second, want: time.Second, wantReason: reasonAnnotation,
		},
		"StaleSyncedWinsOverCreating": {
			mg: mr(2, "", synced(time.Hour), creating(time.Minute)), want: time.Minute, wantReason: reasonNotSynced,
		},
		"CreatingAtFifteenSecondPoll": {
			cfg: &Config{Poll: 15 * time.Second}, mg: mr(1, "", synced(time.Hour), creating(10*time.Minute-time.Nanosecond)),
			want: 15 * time.Second, wantReason: reasonCreating,
		},
		"MalformedAnnotation":   {mg: mr(1, "bad", ready(0), synced(0)), want: time.Minute, wantReason: reasonAdaptive},
		"ZeroAnnotation":        {mg: mr(1, "0s", ready(0), synced(0)), want: time.Minute, wantReason: reasonAdaptive},
		"NegativeAnnotation":    {mg: mr(1, "-1s", ready(0), synced(0)), want: time.Minute, wantReason: reasonAdaptive},
		"DeadlineDueNow":        {mg: deadlined{stable(), t0, true}, want: time.Minute, wantReason: reasonDeadline},
		"DeadlineExactlyAtPoll": {mg: deadlined{stable(), t0.Add(time.Minute), true}, want: time.Minute, wantReason: reasonDeadline},
		"NoDeadlineReported":    {mg: deadlined{stable(), time.Time{}, false}, want: 8 * time.Minute, wantReason: reasonAdaptive},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := cfg
			if tc.cfg != nil {
				c = *tc.cfg
			}
			base := tc.base
			if base == 0 {
				base = c.Poll
			}
			checkSelection(t, c, tc.mg, base, 0.5, tc.want, tc.wantReason)
		})
	}
}

func TestDocumentedCurve(t *testing.T) {
	c := Config{Poll: time.Minute, PollMax: 10 * time.Minute, PollMaxAfter: 30 * time.Minute}
	tc := time.Duration(float64(30*time.Minute) / math.Log2(10))
	hook := newHook(c, nowT0, func() float64 { return 0.5 }, nil)
	cases := []struct {
		elapsed, want time.Duration
	}{
		{0, time.Minute},
		{tc, 2 * time.Minute},
		{2 * tc, 4 * time.Minute},
		{3 * tc, 8 * time.Minute},
		{30 * time.Minute, 10 * time.Minute},
		{2 * time.Hour, 10 * time.Minute},
	}
	for _, cs := range cases {
		got := hook(mr(1, "", ready(cs.elapsed), synced(cs.elapsed)), time.Minute)
		if d := got - cs.want; d < -time.Second || d > time.Second {
			t.Errorf("elapsed %v: hook() = %v, want %v ±1s", cs.elapsed, got, cs.want)
		}
	}
}

func TestJitterThenCap(t *testing.T) {
	c := cfg
	c.JitterPercentage = 10
	stable := mr(1, "", ready(45*time.Minute), synced(45*time.Minute))
	for _, tc := range []struct {
		name   string
		mg     resource.Managed
		draw   float64
		want   time.Duration
		reason Reason
	}{
		{"NoDeadline", stable, math.Nextafter(1, 0), 8*time.Minute + 48*time.Second - time.Nanosecond, reasonAdaptive},
		{"EarlierDeadline", deadlined{stable, t0.Add(3 * time.Minute), true}, 0.75, 3 * time.Minute, reasonDeadline},
		{"BetweenUnjitteredAndJittered", deadlined{stable, t0.Add(8*time.Minute + 12*time.Second), true}, 0.75, 8*time.Minute + 12*time.Second, reasonDeadline},
		{"EqualToJittered", deadlined{stable, t0.Add(8*time.Minute + 24*time.Second), true}, 0.75, 8*time.Minute + 24*time.Second, reasonAdaptive},
		{"AfterJittered", deadlined{stable, t0.Add(9 * time.Minute), true}, 0.75, 8*time.Minute + 24*time.Second, reasonAdaptive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkSelection(t, c, tc.mg, c.Poll, tc.draw, tc.want, tc.reason)
		})
	}
}

// A deadline within Poll pins the resource at Poll, and that Poll must still
// be jittered so pinned resources (e.g. every KubeConfigGenerator) don't poll
// in lockstep.
func TestPinnedDeadlineKeepsJitter(t *testing.T) {
	c := cfg
	c.JitterPercentage = 10
	stable := mr(1, "", ready(45*time.Minute), synced(45*time.Minute))
	cases := map[string]struct {
		at   time.Time
		rnd  float64
		want time.Duration
	}{
		"PastLowestDraw":         {at: t0.Add(-time.Hour), rnd: 0, want: 54 * time.Second},
		"PastUpperDraw":          {at: t0.Add(-time.Hour), rnd: 0.75, want: 63 * time.Second},
		"WithinPollLowestDraw":   {at: t0.Add(20 * time.Second), rnd: 0, want: 54 * time.Second},
		"WithinPollUpperDraw":    {at: t0.Add(20 * time.Second), rnd: 0.75, want: 63 * time.Second},
		"JustBeyondPollCapsDraw": {at: t0.Add(61 * time.Second), rnd: 0.75, want: 61 * time.Second},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			checkSelection(t, c, deadlined{stable, tc.at, true}, c.Poll, tc.rnd, tc.want, reasonDeadline)
		})
	}
}

func TestHook(t *testing.T) {
	cases := map[string]struct {
		pct  uint
		rnd  float64
		base time.Duration
		want time.Duration
	}{
		"ZeroPercentReturnsBase":        {pct: 0, rnd: 0, base: time.Minute, want: time.Minute},
		"MidpointReturnsBase":           {pct: 10, rnd: 0.5, base: time.Minute, want: time.Minute},
		"LowestDrawSubtractsFullJitter": {pct: 10, rnd: 0, base: time.Minute, want: 54 * time.Second},
		"UpperDrawAddsJitter":           {pct: 10, rnd: 0.75, base: time.Minute, want: 63 * time.Second},
		"HighestDrawStaysBelowBand":     {pct: 10, rnd: math.Nextafter(1, 0), base: time.Minute, want: 65999999999},
		"MaxPercentStaysPositive":       {pct: 99, rnd: 0, base: time.Minute, want: 600 * time.Millisecond},
		"ScalesWithShortAnnotationBase": {pct: 10, rnd: 0, base: 5 * time.Second, want: 4500 * time.Millisecond},
		"ScalesWithLargerPercentage":    {pct: 50, rnd: 0.25, base: 10 * time.Second, want: 7500 * time.Millisecond},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			checkSelection(t, Config{Poll: time.Minute, JitterPercentage: tc.pct}, mr(1, tc.base.String()), tc.base, tc.rnd, tc.want, reasonAnnotation)
		})
	}
}

func TestHookStaysWithinBand(t *testing.T) {
	const pct = 10
	hook := NewHook(Config{Poll: time.Minute, JitterPercentage: pct}, nil)
	base := time.Minute
	lo, hi := base*(100-pct)/100, base*(100+pct)/100
	for range 1000 {
		if got := hook(mr(1, ""), base); got < lo || got >= hi {
			t.Fatalf("hook(%v) = %v, want in [%v, %v)", base, got, lo, hi)
		}
	}
}

func TestPollIntervalCohorts(t *testing.T) {
	var stable, creating []*fake.LegacyManaged
	for _, age := range []time.Duration{0, 10 * time.Minute, 20 * time.Minute, 45 * time.Minute} {
		stable = append(stable, mr(1, "", ready(age), synced(age)))
	}
	for _, age := range []time.Duration{time.Minute, 9 * time.Minute} {
		creating = append(creating, mr(1, "", synced(age), cond(xpv2.TypeReady, corev1.ConditionFalse, xpv2.ReasonCreating, age, 0)))
	}

	for _, tc := range []struct {
		name          string
		max           time.Duration
		reason        Reason
		stableSeconds [4]int
		stableSum     time.Duration
	}{
		{"Off", 0, reasonDefault, [4]int{63, 63, 63, 63}, 252 * time.Second},
		{"On", 8 * time.Minute, reasonAdaptive, [4]int{63, 126, 252, 504}, 945 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Config{Poll: time.Minute, PollMax: tc.max, PollMaxAfter: 30 * time.Minute, JitterPercentage: 10}
			var stableCount, creatingCount int
			var stableSum, creatingSum float64
			for i, mg := range stable {
				count, sum := checkSelection(t, c, mg, c.Poll, 0.75, time.Duration(tc.stableSeconds[i])*time.Second, tc.reason)
				stableCount += count
				stableSum += sum
			}
			for _, mg := range creating {
				count, sum := checkSelection(t, c, mg, c.Poll, 0.75, 15750*time.Millisecond, reasonCreating)
				creatingCount += count
				creatingSum += sum
			}
			if stableCount != 4 || stableSum != tc.stableSum.Seconds() {
				t.Errorf("stable count/sum = %d/%gs, want 4/%v", stableCount, stableSum, tc.stableSum)
			}
			if creatingCount != 2 || creatingSum != 31.5 {
				t.Errorf("creating count/sum = %d/%gs, want 2/31.5s", creatingCount, creatingSum)
			}
		})
	}
}

func TestRealTypeCapsAdaptivePoll(t *testing.T) {
	sb := &accountv1alpha1.ServiceBinding{}
	sb.SetGeneration(1)
	sb.SetConditions(ready(45*time.Minute), synced(45*time.Minute))
	sb.Spec.Rotation = &accountv1alpha1.RotationParameters{Frequency: &providerv1alpha1.Duration{Duration: time.Hour}}
	sb.Status.AtProvider.CreatedDate = &metav1.Time{Time: t0.Add(-57 * time.Minute)}

	hook := newHook(cfg, nowT0, func() float64 { return 0.5 }, nil)
	if got := hook(sb, time.Minute); got != 3*time.Minute {
		t.Errorf("hook() = %v, want 3m", got)
	}
}
