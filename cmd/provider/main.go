package main

import (
	"crypto/fips140"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/alecthomas/kingpin/v2"
	tjcontroller "github.com/crossplane/upjet/v2/pkg/controller"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/sap/crossplane-provider-btp/btp"
	"github.com/sap/crossplane-provider-btp/config"
	"github.com/sap/crossplane-provider-btp/internal/clients/tfclient"
	"github.com/sap/crossplane-provider-btp/internal/features"
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
	"github.com/sap/crossplane-provider-btp/internal/metrics/asynccompletion"
	entitlementmetrics "github.com/sap/crossplane-provider-btp/internal/metrics/entitlements"
	"github.com/sap/crossplane-provider-btp/internal/metrics/externaloperation"
	pollmetrics "github.com/sap/crossplane-provider-btp/internal/metrics/pollinterval"
	"github.com/sap/crossplane-provider-btp/internal/metrics/reconciledeferral"
	"github.com/sap/crossplane-provider-btp/internal/metrics/referenceresolution"
	"github.com/sap/crossplane-provider-btp/internal/metrics/terraformconfigure"
	"github.com/sap/crossplane-provider-btp/internal/version"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/ratelimiter"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
	internalopts "github.com/sap/crossplane-provider-btp/internal/controller/options"

	"github.com/sap/crossplane-provider-btp/apis"
	template "github.com/sap/crossplane-provider-btp/internal/controller"
)

func main() {
	var (
		app            = kingpin.New(filepath.Base(os.Args[0]), "SAP BTP Account Management support for Crossplane.").DefaultEnvars()
		debug          = app.Flag("debug", "Run with debug logging.").Short('d').Bool()
		leaderElection = app.Flag(
			"leader-election",
			"Use leader election for the controller manager.",
		).Short('l').Default("false").OverrideDefaultFromEnvar("LEADER_ELECTION").Bool()

		syncInterval = app.Flag(
			"sync",
			"How often all resources will be double-checked for drift from the desired state.",
		).Short('s').Default("1h").Duration()
		pollInterval = app.Flag(
			"poll",
			"How often individual resources will be checked for drift from the desired state",
		).Default("1m").Duration()
		pollJitterPercentage = app.Flag(
			"poll-jitter-percentage",
			"Random jitter applied to each resource's poll interval on every poll requeue, as a percentage of that interval. 0 disables jitter; must be below 100.",
		).Default("10").Envar("POLL_JITTER_PERCENTAGE").Uint()
		pollMax = app.Flag(
			"poll-max",
			"Upper bound for the poll interval of resources that stay Ready and Synced; it is also the worst-case drift-detection latency. 0 or a value equal to --poll disables adaptive polling of stable resources.",
		).Default("0").Envar("POLL_MAX").Duration()
		pollMaxAfter = app.Flag(
			"poll-max-after",
			"How long a resource must stay unchanged before its poll interval reaches --poll-max.",
		).Default("30m").Envar("POLL_MAX_AFTER").Duration()
		maxReconcileRate = app.Flag(
			"max-reconcile-rate",
			"The global maximum rate per second at which resources may checked for drift from the desired state.",
		).Default("3").Int()
		backoffBase = app.Flag(
			"backoff-base",
			"Base duration for exponential backoff for reconciling resources in error cases. Default is 1s",
		).Default("1s").Duration()
		backoffMax = app.Flag(
			"backoff-max",
			"Maximum duration for exponential backoff for reconciling resources in error cases. Default is 60s",
		).Default("60s").Duration()
		reconcileTimeout = app.Flag(
			"reconcile-timeout",
			"Timeout for a single reconcile cycle (externalCtx budget). The reconciler adds a 30s grace period on top for status writes. Default is 1m.",
		).Default("1m").Envar("RECONCILE_TIMEOUT").Duration()

		// Deprecated no-op: session reuse is always on again (#1096). Kept so existing
		// deployments passing the flag don't fail kingpin's unknown-flag check.
		deprecatedSessionReuseSet = new(bool)
		_                         = app.Flag("enable-terraform-session-reuse", "Deprecated, no-op.").Hidden().IsSetByUser(deprecatedSessionReuseSet).Bool()

		enableManagementPolicies = app.Flag("enable-management-policies", "Enable support for Management Policies.").Default("true").Envar("ENABLE_MANAGEMENT_POLICIES").Bool()
	)

	kingpin.MustParse(app.Parse(os.Args[1:]))
	if *pollJitterPercentage >= 100 {
		kingpin.Fatalf("--poll-jitter-percentage must be below 100, got %d", *pollJitterPercentage)
	}
	if *pollMax != 0 && *pollMax < *pollInterval {
		kingpin.Fatalf("--poll-max (%s) must not be below --poll (%s)", *pollMax, *pollInterval)
	}
	if *pollMax > *pollInterval && *pollMaxAfter <= 0 {
		kingpin.Fatalf("--poll-max-after must be positive when --poll-max is above --poll, got %s", *pollMaxAfter)
	}

	zl := zap.New(zap.UseDevMode(*debug))
	log := logging.NewLogrLogger(zl.WithName("crossplane-provider-btp"))
	ctrl.SetLogger(zl)

	// Record FIPS 140-3 status at startup as runtime compliance evidence. When
	// built with GOFIPS140=certified this reports the linked CMVP-validated Go
	// Cryptographic Module version and approved-mode status.
	log.Info("FIPS 140-3 mode", "enabled", fips140.Enabled(), "module", fips140.Version())
	if !fips140.Enabled() {
		kingpin.Fatalf("FIPS 140-3 approved mode is not enabled; this binary must be built with GOFIPS140=certified and must not be run with GODEBUG=fips140=off")
	}

	btp.SetLogger(log)
	btp.SetDebug(*debug)

	if *deprecatedSessionReuseSet {
		log.Info("WARNING: --enable-terraform-session-reuse is deprecated and has no effect; session reuse is always on. Remove the flag. Support for it will be dropped in future versions.")
	}

	cfg, err := ctrl.GetConfig()
	kingpin.FatalIfError(err, "Cannot get API server rest config")

	// Set custom user agent for terraform http calls via env variable
	envErr := os.Setenv("BTP_APPEND_USER_AGENT", fmt.Sprintf("crossplane/%s", version.ProviderVersion))
	kingpin.FatalIfError(envErr, "Cannot set environment variable BTP_APPEND_USER_AGENT")

	mgr, err := ctrl.NewManager(
		ratelimiter.LimitRESTConfig(cfg, *maxReconcileRate), ctrl.Options{
			Cache: cache.Options{SyncPeriod: syncInterval},

			// controller-runtime uses both ConfigMaps and Leases for leader
			// election by default. Leases expire after 15 seconds, with a
			// 10 second renewal deadline. We've observed leader loss due to
			// renewal deadlines being exceeded when under high load - i.e.
			// hundreds of reconciles per second and ~200rps to the API
			// server. Switching to Leases only and longer leases appears to
			// alleviate this.
			LeaderElection:             *leaderElection,
			LeaderElectionID:           "crossplane-leader-election-crossplane-provider-btp",
			LeaderElectionResourceLock: resourcelock.LeasesResourceLock,
			LeaseDuration:              func() *time.Duration { d := 60 * time.Second; return &d }(),
			RenewDeadline:              func() *time.Duration { d := 50 * time.Second; return &d }(),
		},
	)
	kingpin.FatalIfError(err, "Cannot create controller manager")
	kingpin.FatalIfError(apis.AddToScheme(mgr.GetScheme()), "Cannot add Template APIs to scheme")

	externalOperations, err := externaloperation.NewRecorder(metrics.Registry)
	kingpin.FatalIfError(err, "Cannot register external operation duration metrics")
	pollIntervals, err := pollmetrics.NewRecorder(metrics.Registry)
	kingpin.FatalIfError(err, "Cannot register poll interval metrics")
	asyncCompletion, err := asynccompletion.NewRecorder(metrics.Registry)
	kingpin.FatalIfError(err, "Cannot register async operation completion duration metrics")
	referenceResolution, err := referenceresolution.NewRecorder(metrics.Registry)
	kingpin.FatalIfError(err, "Cannot register reference resolution duration metrics")
	kingpin.FatalIfError(entitlementmetrics.Register(metrics.Registry), "Cannot register Entitlements API request attempt metrics")
	kingpin.FatalIfError(apirequest.RegisterDuration(metrics.Registry), "Cannot register BTP API response latency metrics")
	kingpin.FatalIfError(installAPICallMetrics(metrics.Registry), "Cannot register BTP API call metrics")
	kingpin.FatalIfError(installCLIResponseDurationMetrics(metrics.Registry), "Cannot register BTP CLI response latency metrics")
	kingpin.FatalIfError(entitlementmetrics.RegisterCacheLookups(metrics.Registry), "Cannot register Entitlement assignment cache lookup metrics")
	kingpin.FatalIfError(entitlementmetrics.RegisterFetchCoalesced(metrics.Registry), "Cannot register coalesced Entitlement assignment fetch metrics")
	kingpin.FatalIfError(terraformconfigure.Register(metrics.Registry), "Cannot register Terraform Configure cache metrics")

	terraform := terraformControllerOptions(log, externalOperations, pollIntervals, maxReconcileRate, *pollInterval, *pollJitterPercentage, *pollMax, *pollMaxAfter, backoffBase, backoffMax, enableManagementPolicies)
	native := nativeControllerOptions(log, externalOperations, pollIntervals, asyncCompletion, referenceResolution, maxReconcileRate, pollInterval, *pollJitterPercentage, *pollMax, *pollMaxAfter, reconcileTimeout, backoffBase, backoffMax, enableManagementPolicies)
	metricOptions, err := managedResourceMetricOptions(metrics.Registry)
	kingpin.FatalIfError(err, "Cannot register managed resource metrics")
	terraform.MetricOptions = metricOptions
	native.MetricOptions = metricOptions
	kingpin.FatalIfError(setupControllers(mgr, terraform, native), "Cannot setup controllers")

	kingpin.FatalIfError(mgr.Start(ctrl.SetupSignalHandler()), "Cannot start controller manager")
}

func installAPICallMetrics(reg prometheus.Registerer) error {
	recorder, err := apirequest.NewCallsRecorder(reg)
	if err != nil {
		return err
	}
	apirequest.SwapCallsRecorder(recorder)
	return nil
}

func installCLIResponseDurationMetrics(reg prometheus.Registerer) error {
	recorder, err := apirequest.NewCLIResponseDurationRecorder(reg)
	if err != nil {
		return err
	}
	apirequest.SwapCLIResponseDurationRecorder(recorder)
	return nil
}

func managedResourceMetricOptions(reg prometheus.Registerer) (*controller.MetricOptions, error) {
	lifecycle := managed.NewMRMetricRecorder()
	state := statemetrics.NewMRStateMetrics()
	if err := reg.Register(lifecycle); err != nil {
		return nil, fmt.Errorf("register managed resource lifecycle metrics: %w", err)
	}
	if err := reg.Register(state); err != nil {
		return nil, fmt.Errorf("register managed resource state metrics: %w", err)
	}
	return &controller.MetricOptions{
		MRMetrics:               lifecycle,
		MRStateMetrics:          state,
		PollStateMetricInterval: time.Minute,
	}, nil
}

func setupControllers(mgr manager.Manager, terraform internalopts.UpjetOptions, native internalopts.CrossplaneOptions) error {
	terraformManager, err := withResilientStatePolling(mgr, terraform.Options.Options)
	if err != nil {
		return fmt.Errorf("setup Terraform controllers: %w", err)
	}
	nativeManager, err := withResilientStatePolling(mgr, native.Options)
	if err != nil {
		return fmt.Errorf("setup native controllers: %w", err)
	}

	deferrals, err := reconciledeferral.NewRecorder(metrics.Registry)
	if err != nil {
		return err
	}
	terraform.ReconcileRateLimitDeferrals = deferrals
	native.ReconcileRateLimitDeferrals = deferrals
	if err := template.Setup(terraformManager, terraform); err != nil {
		return fmt.Errorf("setup Terraform controllers: %w", err)
	}
	if err := template.CustomSetup(nativeManager, native); err != nil {
		return fmt.Errorf("setup native controllers: %w", err)
	}
	return nil
}

func terraformControllerOptions(log logging.Logger, externalOperations *externaloperation.Recorder, pollIntervals *pollmetrics.Recorder, maxReconcileRate *int, pollInterval time.Duration, pollJitterPercentage uint, pollMax, pollMaxAfter time.Duration, backoffBase *time.Duration, backoffMax *time.Duration, enableManagementPolicies *bool) internalopts.UpjetOptions {
	o := internalopts.UpjetOptions{
		Options: tjcontroller.Options{
			Options: controller.Options{
				Logger:                  log,
				GlobalRateLimiter:       ratelimiter.NewGlobal(*maxReconcileRate),
				PollInterval:            pollInterval,
				MaxConcurrentReconciles: 1,
				Features:                &feature.Flags{},
			},
			Provider:              config.GetProvider(),
			OperationTrackerStore: tjcontroller.NewOperationStore(log),
			SetupFn:               tfclient.TerraformSetupBuilder(),
		},
		ExternalOperations:   externalOperations,
		PollIntervals:        pollIntervals,
		BackoffBase:          *backoffBase,
		BackoffMax:           *backoffMax,
		PollJitterPercentage: pollJitterPercentage,
		PollMax:              pollMax,
		PollMaxAfter:         pollMaxAfter,
	}

	if *enableManagementPolicies {
		o.Features.Enable(features.EnableBetaManagementPolicies)
		log.Info("Beta feature enabled", "flag", features.EnableBetaManagementPolicies)
	}

	return o
}

func nativeControllerOptions(log logging.Logger, externalOperations *externaloperation.Recorder, pollIntervals *pollmetrics.Recorder, asyncCompletion *asynccompletion.Recorder, referenceResolution *referenceresolution.Recorder, maxReconcileRate *int, pollInterval *time.Duration, pollJitterPercentage uint, pollMax, pollMaxAfter time.Duration, reconcileTimeout *time.Duration, backoffBase *time.Duration, backoffMax *time.Duration, enableManagementPolicies *bool) internalopts.CrossplaneOptions {
	co := internalopts.CrossplaneOptions{
		Options: controller.Options{
			Logger:                  log,
			MaxConcurrentReconciles: *maxReconcileRate,
			PollInterval:            *pollInterval,
			GlobalRateLimiter:       ratelimiter.NewGlobal(*maxReconcileRate),
			Features:                &feature.Flags{},
		},
		BackoffBase:          *backoffBase,
		BackoffMax:           *backoffMax,
		ExternalOperations:   externalOperations,
		PollIntervals:        pollIntervals,
		AsyncCompletion:      asyncCompletion,
		ReferenceResolution:  referenceResolution,
		ReconcileTimeout:     *reconcileTimeout,
		PollJitterPercentage: pollJitterPercentage,
		PollMax:              pollMax,
		PollMaxAfter:         pollMaxAfter,
	}

	if *enableManagementPolicies {
		co.Features.Enable(features.EnableBetaManagementPolicies)
		log.Info("Beta feature enabled", "flag", features.EnableBetaManagementPolicies)
	}

	return co
}
