# BTP Provider Metrics

The BTP provider exposes these provider-specific Prometheus metrics on its
existing `/metrics` endpoint alongside the standard runtime and reconcile
metrics, including [managed resource metrics](#managed-resource-state-and-lifecycle).
No additional provider configuration is required to expose them.

| Metric | Type | What it measures |
|---|---|---|
| [`provider_btp_external_operation_duration_seconds`](#external-operation-duration) | Histogram | Duration and count of Crossplane external operation calls. |
| [`provider_btp_api_request_attempts_total`](#entitlements-api-request-attempts) | Counter | Entitlements HTTP request attempts by result, including HTTP 429. |
| [`btp_api_calls_total`](#btp-api-calls-and-logins) | Counter | BTP API HTTP responses by API family, call type and effective status. |
| [`provider_btp_api_request_duration_seconds`](#btp-api-response-latency) | Histogram | Time to receive headers for matching Entitlements and SaaS Provisioning HTTP responses. |
| [`provider_btp_cli_response_duration_seconds`](#btp-cli-response-latency) | Histogram | Time to receive headers for BTP CLI login and request responses, by effective status class. |
| [`provider_btp_entitlement_assignment_cache_lookups_total`](#entitlement-assignment-cache-lookups) | Counter | Assignment cache lookups by hit or miss. |
| [`provider_btp_entitlement_assignment_fetch_coalesced_total`](#entitlement-assignment-fetch-coalescing) | Counter | Callers that joined an in-flight assignment fetch, by read mode. |
| [`provider_btp_async_operation_completion_duration_seconds`](#subaccount-creation-completion) | Histogram | Time from BTP accepting a Subaccount create to the provider observing its terminal state. |
| [`provider_btp_async_operation_pending`](#subaccount-creation-completion) | Gauge | Unexpired accepted Subaccount creates still awaiting a matching terminal poll. |
| [`provider_btp_async_operation_tracking_dropped_total`](#subaccount-creation-completion) | Counter | Accepted Subaccount create starts discarded from tracking, by reason. |
| [`provider_btp_poll_interval_seconds`](#selected-poll-intervals) | Histogram | Selected managed poll delays by Kubernetes Kind and policy reason. |
| [`provider_btp_reconcile_rate_limit_deferral_seconds`](#reconcile-rate-limit-deferrals) | Histogram | Requested delays when the shared reconcile limiter defers a managed controller. |
| [`provider_btp_reference_resolution_duration_seconds`](#reference-resolution-duration) | Histogram | Duration and count of native ServiceManager and CloudManagement reference resolver calls. |
| [`provider_btp_terraform_configure_calls_total`](#terraform-configure-cache) | Counter | Completed Terraform Configure wrapper calls by execution or reuse path. |
| [`provider_btp_terraform_configure_cache_evictions_total`](#terraform-configure-cache) | Counter | Terraform Configure cache entries removed after a session HTTP 401, by reason. |

## Managed resource state and lifecycle

Crossplane runtime metrics cover managed resources reconciled by both native
and Upjet controllers. The `gvk` label is the resource's Kubernetes group,
version and kind. ProviderConfig and ResourceUsage are not managed resources
and do not have these series.

| Metric | Type | What it measures |
|---|---|---|
| `crossplane_managed_resource_exists` | Gauge | Kubernetes managed resource objects, not objects that exist in BTP. |
| `crossplane_managed_resource_ready` | Gauge | Managed resource objects with `Ready=True`. |
| `crossplane_managed_resource_synced` | Gauge | Managed resource objects with `Synced=True`, counted independently of Ready. |
| `crossplane_managed_resource_first_time_to_reconcile_seconds` | Histogram | Time since object creation when the reconciler sees its Synced condition as Unknown. |
| `crossplane_managed_resource_first_time_to_readiness_seconds` | Histogram | Time since object creation when the runtime first records Ready=True on an up-to-date reconcile. |
| `crossplane_managed_resource_drift_seconds` | Histogram | Time since the prior successful observation or drift correction recorded by this process, sampled after a successful external Update. Failed updates and drift with no prior in-process observation are not sampled. |
| `crossplane_managed_resource_deletion_seconds` | Histogram | Time since the Kubernetes deletion timestamp when the reconciler completes managed deletion. |

One recorder per managed GVK reads the manager cache every minute, independently
of the reconcile poll interval, starting one minute after the recorder starts.
Gauges first appear after a successful poll; an empty list produces zeroes. If
polling fails for a GVK, the provider logs the error and retries at the next
scheduled poll without stopping the manager or interrupting other GVKs. Until
then, that GVK's gauges retain their last successful values (which may be stale)
or remain absent if there hasn't been a successful poll. With leader election
enabled, gauges are recorded by the active leader. Without leader election,
replicas can report the same objects: use `max by (gvk)` rather than summing the
replica gauges.

Histograms appear after qualifying reconcile events, not on scrape. Their
buckets and timing history are process-local and reset on restart. Use rates
of buckets, counts or sums before aggregating across instances. The pinned
runtime keys its readiness and drift tracking by object name, so objects with
the same name across GVKs can affect one another's timing attribution.

## External operation duration

The histogram `provider_btp_external_operation_duration_seconds` records one
observation per call from the Crossplane managed reconciler to
`ExternalConnector.Connect` or to the returned external client's `Observe`,
`Create`, `Update`, or `Delete` method. Each observation measures elapsed time in
seconds from method entry until return, including calls that return an error.

| Label | Values |
|---|---|
| `kind` | The public Kubernetes Kind of the managed resource, such as `Subaccount` or `ServiceBinding`. |
| `operation` | `connect`, `observe`, `create`, `update`, or `delete`. |
| `outcome` | `success` if the method returned no error, or `error` if it returned an error. |

The `kind` label is bounded by the instrumented native, hybrid, and Upjet
controllers. Resource names, namespaces, account IDs, URLs, and error messages
are not labels. For a hybrid resource, time spent in internal Upjet or Terraform
calls is included in the public method's duration but is not counted again by
this histogram.

A successful return from an asynchronous method does not mean the operation
has completed in BTP. This metric measures the provider-side method call, not
remote completion time, individual HTTP requests, or the full reconciliation.
Existing reconcile and Upjet metrics are unchanged.

### Example PromQL queries

These queries look back five minutes (`[5m]`) and aggregate across scraped
provider instances. They group by `kind`, `operation`, and `outcome` so that
successful and failed calls can be compared separately. The percentile queries
estimate durations in seconds from histogram buckets and retain `le` (the bucket
upper bound) for `histogram_quantile`.

#### p50 (median) duration

```promql
histogram_quantile(
  0.50,
  sum by (le, kind, operation, outcome) (
    rate(provider_btp_external_operation_duration_seconds_bucket[5m])
  )
)
```

#### p95 duration

```promql
histogram_quantile(
  0.95,
  sum by (le, kind, operation, outcome) (
    rate(provider_btp_external_operation_duration_seconds_bucket[5m])
  )
)
```

#### Number of calls in the last five minutes

```promql
sum by (kind, operation, outcome) (
  increase(provider_btp_external_operation_duration_seconds_count[5m])
)
```

## Entitlements API request attempts

The counter `provider_btp_api_request_attempts_total` tracks request volume and
HTTP 429 responses, not reconciles or external operation duration. The
Entitlements client wraps its base HTTP transport below OAuth. For each matching
request, the wrapper increments the counter once, when the base transport
returns. It matches the exact HTTP method and path, including any path prefix
configured on the Entitlements endpoint. Query parameters don't affect matching.

Assignment cache hits, invalid requests rejected before dispatch (such as a PUT
with no payload), and OAuth token acquisition failures don't reach the wrapper
and don't count. OAuth token requests, other Entitlements routes, and traffic
from Accounts, Provisioning, and Upjet/Terraform clients are excluded.

A caller retry counts separately only if it makes another matching call through
the wrapper. Retries within the base transport aren't individually visible. A
returned redirect counts as `3xx`; the follow-up counts separately only if it
also matches and goes through the wrapper. The counter doesn't change retry or
redirect behavior or require any managed resource migration.

### Labels and results

| Label | Values |
|---|---|
| `service` | `entitlements` |
| `operation` | `get_directory_assignments` for `GET /entitlements/v1/assignments`; `set_service_plans` for `PUT /entitlements/v1/subaccountServicePlans` |
| `result` | `2xx`, `3xx`, `429`, `other_4xx`, `5xx`, `other_http`, `timeout`, `transport_error` |

If the transport returns a response, its HTTP status determines the result, even
if it also returns an error. Status 429 has its own bucket; the remaining 400–499
statuses are `other_4xx`. The `2xx`, `3xx`, and `5xx` buckets cover 200–299,
300–399, and 500–599 respectively. All other statuses, including 1xx, are
`other_http`.

Without a response, `context.DeadlineExceeded` or a `net.Error` reporting a timeout
anywhere in the error chain yields `timeout`. Other outcomes without a response,
including ordinary cancellation, are `transport_error`. The result doesn't change
if reading or decoding the response later fails. A `2xx` does not prove the SDK
decoded the response successfully or that BTP completed the operation.

Hosts, paths, query values, resource identifiers, and error messages are not labels.

### Querying attempt counts

#### Total attempts in the last five minutes

```promql
sum(increase(provider_btp_api_request_attempts_total{service="entitlements"}[5m]))
```

#### HTTP 429s by operation in the last five minutes

```promql
sum by (operation) (increase(provider_btp_api_request_attempts_total{service="entitlements",result="429"}[5m]))
```

## BTP API calls and logins

The counter `btp_api_calls_total{api,type,status}` counts each HTTP response
received by an instrumented client once. Retries and redirects that make another
HTTP exchange can each contribute another response. For OAuth calls, a redirect
keeps the original call type (`login` or `request`), and each hop counts with
its own response status. Socket-level retries inside the base transport may
not be visible.

| `api` | `type="login"` | `type="request"` |
|---|---|---|
| `btp-cli` | CLI login routes, including versioned routes. | Other CLI responses from the Terraform provider's injected client. |
| `cis-accounts` | OAuth token exchanges shared by Accounts, Entitlements, and Provisioning. | CIS Accounts API responses. |
| `cis-entitlements` | Counted under `cis-accounts`. | CIS Entitlements API responses. |
| `cis-provisioning` | Counted under `cis-accounts`. | CIS Provisioning API responses. |
| `cis-saas-provisioning` | Token exchanges for credential-cache entries created by SaaS Provisioning. | SaaS Provisioning API responses. |
| `service-manager` | OAuth token exchanges from the client credentials token source. | Service Manager API responses. |
| `xsuaa` | Token exchanges for credential-cache entries created by XSUAA. | XSUAA role collection and user/group assignment API responses. |
| `destination` | OAuth token exchanges from the client credentials token source. | Destination and certificate API responses. |
| `cf` | UAA token exchanges, including reauthentication. | CF API responses, including discovery and requests replayed after a 401. |

The `status` label is a three-digit HTTP code (100–599). For the CLI proxy a
valid `X-Cpcli-Backend-Status` takes precedence: an outer 200 with backend 403
counts as 403. Missing or invalid headers fall back to the outer HTTP status.
If there is no response or no valid status, no sample is recorded. An HTTP
response can count even if the body later fails to parse; application errors
inside other HTTP 2xx responses are not visible as status failures.

Series appear on the first matching response and counters reset when the
provider restarts. URLs, paths, credentials, IDs and error messages are not labels.
Cached Terraform Configure reuse is not a login. Use the
[Configure cache metrics](#terraform-configure-cache) for reuse itself.
Reusing an OAuth token emits no login sample. A failed token exchange that
prevents an API call emits only the login response. If CF reauthenticates after
an API 401 and replays the call, the 401, UAA response, and replay response
count separately.

### Non-2xx response rate

```promql
sum by (api, type) (rate(btp_api_calls_total{status!~"2[0-9][0-9]"}[5m]))
```

This includes redirects. It is not a count of all errors, because it excludes
failures without an HTTP status.

### Logins per request

```promql
sum by (api) (rate(btp_api_calls_total{type="login"}[5m]))
/
(sum by (api) (rate(btp_api_calls_total{type="request"}[5m])) > 0)
```

The query omits families with no request traffic in the window or no login
series to match. The ratio measures exchanges, not authentication success or
cache hit rate. If multiple families share authentication, interpret the login
rate for the group rather than assuming each consumer must have its own logins.
For Accounts, Entitlements, and Provisioning, divide the `cis-accounts` login
rate by the combined request rate of all three. The per-API query above uses
only Accounts requests in that denominator, and Entitlements and Provisioning
do not have their own login series.

SaaS Provisioning and XSUAA can reuse the same token when their OAuth
configurations match. The family that creates a cache entry owns its login
samples for the lifetime of that entry, including failed exchanges and
refreshes. Data responses still count under the API that sent the request.
An absent or zero login rate under one family does not mean its calls were
unauthenticated. To include shared entries without depending on which family
created them, use the combined ratio:

```promql
sum(rate(btp_api_calls_total{api=~"cis-saas-provisioning|xsuaa",type="login"}[5m]))
/
(sum(rate(btp_api_calls_total{api=~"cis-saas-provisioning|xsuaa",type="request"}[5m])) > 0)
```

## BTP API response latency

The histogram `provider_btp_api_request_duration_seconds` measures seconds from
just before the underlying HTTP transport's `RoundTrip` call until it returns
response headers. Each matching call with a response contributes one
observation, including HTTP 429, 5xx, or a response returned with an error.
Failures without a response don't contribute. A later body-read or decoding
failure doesn't remove the observation.

Matching uses the exact method and escaped path, including any configured
endpoint prefix, and ignores query parameters. The histogram excludes OAuth
token acquisition, response body reads and decoding, debug logging, and work
outside the HTTP call, such as reconciliation or asynchronous completion.
Unmatched operations, cache hits, and calls rejected before dispatch don't
contribute. When callers share an in-flight request, that request contributes
at most once. Retries and redirect follow-ups count separately only if they
reach the wrapper, match a route, and return a response; retries inside the
underlying transport aren't observed individually.

The histogram labels are `service` and `operation`, plus `le` on bucket
series. It doesn't label by status, application, plan, account, URL, or path.
Bucket upper bounds in seconds are `0.005`, `0.01`, `0.025`, `0.05`,
`0.1`, `0.25`, `0.5`, `1`, `2.5`, `5`, `10`, and `+Inf`. Responses slower
than 10 seconds still contribute to `_sum` and `_count`, but bucket-based
percentiles can't resolve how far beyond 10 seconds they took.

No configuration or resource migration is needed. Older versions that expose
only the Entitlements series don't expose the SaaS Provisioning series.
Observations aren't backfilled.

The queries below aggregate across provider instances over five minutes.
Percentiles are bucket-based estimates in seconds; retain `le` for
`histogram_quantile`. The `_count` queries estimate responses observed in the
window, not total attempts or successful operations.

### Entitlements API response latency

For `service="entitlements"`:

| Method and path | `operation` |
|---|---|
| `GET /entitlements/v1/assignments` | `get_directory_assignments` |
| `PUT /entitlements/v1/subaccountServicePlans` | `set_service_plans` |

Failures without a response still count toward
[Entitlements API request attempts](#entitlements-api-request-attempts).

**p50 (median) by operation**

```promql
histogram_quantile(0.50, sum by (le, operation) (rate(provider_btp_api_request_duration_seconds_bucket{service="entitlements"}[5m])))
```

**p95 by operation**

```promql
histogram_quantile(0.95, sum by (le, operation) (rate(provider_btp_api_request_duration_seconds_bucket{service="entitlements"}[5m])))
```

**Measured responses by operation**

```promql
sum by (operation) (increase(provider_btp_api_request_duration_seconds_count{service="entitlements"}[5m]))
```

### SaaS Provisioning API response latency

For `service="saas_provisioning"`, only these native Subscription routes are
measured; subscription updates are excluded:

| Method and path | `operation` |
|---|---|
| `GET /saas-manager/v1/applications/{appName}` | `get_entitled_application` |
| `POST /saas-manager/v1/applications/{appName}/subscription` | `create_subscription` |
| `DELETE /saas-manager/v1/applications/{appName}/subscription` | `delete_subscription` |

A `202 Accepted` only acknowledges the request; it doesn't mean the
subscription is ready or deletion is complete. There is no separate SaaS
Provisioning status or attempt counter here; see
[#1116](https://github.com/SAP/crossplane-provider-btp/issues/1116).

**p95 by operation**

```promql
histogram_quantile(0.95, sum by (le, operation) (rate(provider_btp_api_request_duration_seconds_bucket{service="saas_provisioning"}[5m])))
```

**Measured responses by operation**

```promql
sum by (operation) (increase(provider_btp_api_request_duration_seconds_count{service="saas_provisioning"}[5m]))
```

## BTP CLI response latency

The histogram `provider_btp_cli_response_duration_seconds{type,status_class}`
measures seconds from just before the BTP CLI client's underlying HTTP transport
call until it returns response headers. It instruments the same client as
`btp_api_calls_total{api="btp-cli"}` and classifies each exchange the same way:
`type` is `login` for CLI login routes and `request` for everything else, and
`status_class` (`1xx` to `5xx`) uses a valid `X-Cpcli-Backend-Status` over the
outer HTTP status. An outer 200 with backend 403 counts as `4xx`; missing or
invalid headers fall back to the outer status.

Each response contributes one observation, including retries and redirect
follow-ups that make another HTTP exchange. Attempts that receive no HTTP
response, such as dial or TLS failures and canceled requests, don't
contribute. The histogram excludes response body reads, debug request logging,
retry backoff, and cached Terraform Configure reuse, which makes no HTTP call.

Bucket upper bounds in seconds are `0.005`, `0.01`, `0.025`, `0.05`, `0.1`,
`0.25`, `0.5`, `1`, `2.5`, `5`, `10`, `30`, `60`, and `+Inf`. Up to 10 seconds
they match `provider_btp_api_request_duration_seconds`. The CLI client has no
response-header timeout, so the extra buckets resolve slow responses up to the
default one-minute reconcile timeout. Slower responses still contribute to
`_sum` and `_count`.

**p95 by type**

```promql
histogram_quantile(0.95, sum by (le, type) (rate(provider_btp_cli_response_duration_seconds_bucket[5m])))
```

The query returns one series each for `login` and `request`. When reconciles
slow down, compare the two: a rising `login` p95 points at authentication,
while a rising `request` p95 points at the CLI server or the backends it calls.
Add `status_class` to the `by` clause to see whether failures are slower or
faster than successful responses.

**Measured responses by type and status class**

```promql
sum by (type, status_class) (increase(provider_btp_cli_response_duration_seconds_count[5m]))
```

## Entitlement assignment cache lookups

The counter `provider_btp_entitlement_assignment_cache_lookups_total` increments
once per actual lookup in the native Entitlement client's assignment cache.

| Label | Values |
|---|---|
| `result` | `hit` if the lookup returns an unexpired response; `miss` if the response is absent or expired, even if the subsequent fetch fails. |

An ordinary read performs the lookup inside the shared fetch operation. Callers
joining an in-flight operation do not perform another lookup. Fresh reads
(`DescribeInstanceFresh`) bypass lookup and count neither result, although a
successful fresh read can populate the cache. Cache keys, account IDs, and
service and plan names are not labels.

Use this counter to track cache effectiveness alongside the HTTP attempt
counter. Do not subtract one counter from the other: fresh reads can make HTTP
attempts without a lookup, and a miss need not correspond to exactly one
transport attempt.

No configuration or resource migration is needed. The counters reset on process
restart, and each result series appears only after its first event. During a
mixed-version rollout, only replicas exposing this metric contribute; new
processes do not backfill samples.

### Hit ratio over the last five minutes

Sum the per-series rates across replicas before dividing:

```promql
(sum(rate(provider_btp_entitlement_assignment_cache_lookups_total{result="hit"}[5m])) or vector(0))
/
(sum(rate(provider_btp_entitlement_assignment_cache_lookups_total[5m])) > 0)
```

With a positive total lookup rate, the query reports zero if there is no
computable hit rate. If the total rate is zero or unavailable, there is no
ratio. Missing or insufficient scrape samples can hide activity, so the ratio
describes only the rates Prometheus can calculate.

## Entitlement assignment fetch coalescing

The counter `provider_btp_entitlement_assignment_fetch_coalesced_total` counts
callers that join an in-flight `GetDirectoryAssignments` fetch in the native
Entitlement client. Each joining caller increments it once when the shared
result returns, even if the fetch fails. The caller that started the fetch
never counts, so a lone fetch adds zero and five callers sharing one fetch
add four. Callers sharing a result served from cache don't count.

| Label | Values |
|---|---|
| `mode` | `normal` for `DescribeInstance`, or `fresh` for `DescribeInstanceFresh`. |

This is the only label. Normal and fresh reads use separate flights, so they
never share a fetch. Unlike the HTTP attempt and cache lookup counters, this
counter measures callers, not transport attempts or cache accesses. Use these
metrics together, but don't subtract them: multiple callers can join one fetch,
and fresh fetches don't perform cache lookups.

No configuration or resource migration is needed. Each mode's series appears
after its first qualifying event, resets on process restart, and isn't
backfilled. During a mixed-version rollout, older replicas don't expose this
counter.

### Coalesced callers by mode over the last five minutes

Apply `increase()` before aggregating across replicas:

```promql
sum by (mode) (increase(provider_btp_entitlement_assignment_fetch_coalesced_total[5m]))
```

See [Interpreting counters and histogram counts](#interpreting-counters-and-histogram-counts)
for how missing or insufficient samples affect this query.

## Subaccount creation completion

The histogram `provider_btp_async_operation_completion_duration_seconds` measures
seconds from a successful `CreateSubaccount` response to the first successful
`GetSubaccount` poll that observes a terminal state for the same Subaccount, with
a matching pending start. It includes the delay before and during polling. It
measures neither BTP's internal execution time nor Kubernetes time-to-Ready, and
it excludes the initial create request latency.

| Label | Values |
|---|---|
| `kind` | `Subaccount` |
| `operation` | `create` |
| `outcome` | `success` for `OK`; `error` for `CREATION_FAILED` or `CANCELED` |

Resource identifiers are used only to match a create and poll, never as labels.
Rejected creates, failed polls, nonterminal states, and terminal polls without a
matching start do not emit samples. Repeated terminal polls do not count again.
A series appears only after its first matched sample for that outcome.

Classic histogram buckets add only the `le` label. Bounds in seconds are `1`,
`5`, `15`, `30`, `60`, `120`, `300`, `600`, `900`, `1800`, `3600`, and `+Inf`.

### Pending and discarded tracking

The `provider_btp_async_operation_pending` gauge counts unexpired accepted
creates still awaiting a matching terminal poll. Its only labels are
`kind="Subaccount"` and `operation="create"`. The
`provider_btp_async_operation_tracking_dropped_total` counter uses the same
labels plus `reason` and counts each discarded start once:

| `reason` | When it is counted |
|---|---|
| `expired` | A pending start is pruned at or after the one-hour tracking limit. Scrapes prune expired entries even when the recorder is idle. |
| `capacity` | After pruning expired entries, a new start would exceed the 4,096-entry cap, so the oldest remaining start is evicted. |

Neither tracking metric has an `outcome` label or resource identifiers. The
pending gauge and both drop series are exposed at zero before any creates are
tracked. A matching terminal poll within the tracking window records a completion
(even for a terminal failure) without incrementing the drop counter.

Tracking is in memory per provider process. A restart resets the gauge and
counters without counting lost starts as drops. Imports and polls handled by
another replica cannot recover a missing start, and samples are not backfilled.
During a mixed-version rollout, older replicas may not expose these tracking
series; an absent series is not a zero count. No configuration or resource
migration is needed.

Read pending and drops alongside the completion count and p95. Two batches can
have identical measured success durations and the same success p95 over
comparable scrape windows, even if one batch has an extra pending create. When
that start expires, pending falls and the `expired` counter rises. A later
terminal poll adds no histogram sample. A pending start or tracking drop does
not by itself indicate BTP failure. These signals do not provide a success rate
for accepted creates.

#### Measured completions by outcome in the last five minutes

```promql
sum by (outcome) (
  increase(provider_btp_async_operation_completion_duration_seconds_count[5m])
)
```

#### p95 observed completion duration by outcome

```promql
histogram_quantile(
  0.95,
  sum by (le, outcome) (
    rate(provider_btp_async_operation_completion_duration_seconds_bucket[5m])
  )
)
```

#### Current pending starts across scraped replicas

```promql
sum by (kind, operation) (
  provider_btp_async_operation_pending{kind="Subaccount",operation="create"}
)
```

#### Tracking drops by reason in the last five minutes

```promql
sum by (kind, operation, reason) (
  increase(provider_btp_async_operation_tracking_dropped_total{kind="Subaccount",operation="create"}[5m])
)
```

Apply `increase()` before summing so Prometheus can account for each replica's
counter resets. Pending is a snapshot from the latest scrape of each reporting
replica, and drop counts are estimates over the selected window. Missing or
insufficient scrapes can hide activity; see
[Interpreting counters and histogram counts](#interpreting-counters-and-histogram-counts).

## Selected poll intervals

The histogram `provider_btp_poll_interval_seconds` records one observation per
managed poll-hook invocation: the final selected delay in seconds, after jitter
and deadline handling. It measures a scheduling decision, not elapsed time in
the queue or in reconciliation. Counts are poll decisions, not reconcile starts
or BTP requests. Paths that don't invoke the hook don't emit a sample.

The histogram has two application labels: `kind` (the public Kubernetes Kind,
such as `Subaccount` or `ServiceBinding`) and `reason` (the first matching rule
below).

| `reason` | When it is recorded |
|---|---|
| `annotation` | A valid `crossplane.io/poll-interval` override takes precedence. The observed value reflects the 1s floor applied before jitter. |
| `not_synced` | `Synced` is not True, or its nonzero observed generation trails the resource's generation. |
| `creating` | `Ready` has reason `Creating` and its last transition was less than 10 minutes ago. |
| `default` | Adaptive polling is disabled or `Ready` is not True. |
| `deadline` | An otherwise adaptive resource has a deadline at most `--poll` away, including due or past deadlines. A later deadline counts only if it strictly shortens the jittered adaptive delay. |
| `adaptive` | Adaptive polling applies and no deadline takes precedence. This label can still appear when the delay before jitter is the base interval. |

Use these observations when tuning `--poll` and `--poll-max`. No additional
configuration is needed to expose the metric. Classic histogram buckets add
only the `le` label. Upper bounds in seconds are `0.1`, `0.5`, `1`, `2`, `5`,
`10`, `15`, `20`, `30`, `45`, `54`, `60`, `66`, `75`, `90`, `120`, `180`,
`300`, `480`, `600`, `900`, `1800`, `3600`, and `+Inf`. Delays above 3600s
still contribute to `_count` and `_sum`, but a bucket-based percentile can't
tell how far above 3600s they were.

Each Kind/reason series appears only after its first observation and resets on
provider process restart. During a mixed-version rollout, only replicas with
this metric contribute, and no observations are backfilled. See
[Interpreting counters and histogram counts](#interpreting-counters-and-histogram-counts)
for the effects of resets and missing samples.

### Poll decisions and delays by Kind and reason

Apply `increase()` or `rate()` to each scraped series before summing across
replicas so Prometheus can account for resets. The p95 is a bucket-based
estimate in seconds; keep `le` when aggregating the buckets.

#### Poll decisions in the last five minutes

```promql
sum by (kind, reason) (increase(provider_btp_poll_interval_seconds_count[5m]))
```

#### p95 selected delay over the last five minutes

```promql
histogram_quantile(0.95, sum by (le, kind, reason) (rate(provider_btp_poll_interval_seconds_bucket[5m])))
```

## Reconcile rate-limit deferrals

The histogram `provider_btp_reconcile_rate_limit_deferral_seconds` records one
observation when the shared reconcile limiter returns a positive delay before a
managed reconcile runs. It measures the requested `RequeueAfter` in seconds,
not elapsed time. Immediate admission, readmission after a deferral, and
requeues returned by the managed reconciler do not count. The histogram's
`_count` counts deferrals and `_sum` totals the requested seconds.

The only application label is `controller`, the registered controller name
passed to `.Named(name)`, not the public Kubernetes Kind or the request key.
Native and Upjet managed controllers are covered; ProviderConfig and
ResourceUsage accounting controllers are not. No additional configuration is
needed. `--max-reconcile-rate` sets the rate per second (default 3) for the
existing separate native and Upjet limiter pools, each with a burst size of
ten times that rate. The metric does not change either pool.

Use this signal to see how often the shared reconcile limiter defers work and
for how long it asks the controller to wait. It does not measure selected poll
intervals, workqueue wait, per-item error backoff, Kubernetes REST client
throttling, or BTP throttling (HTTP 429).

Classic histogram buckets add the `le` label for the inclusive upper bound.
Bounds in seconds are `0.01`, `0.025`, `0.05`, `0.1`, `0.25`, `0.5`, `1`,
`2`, `5`, `10`, `30`, `60`, `120`, `300`, `600`, and `+Inf`. Delays above
600s still contribute to `_count` and `_sum`, but bucket-based percentiles cannot
resolve delays beyond that upper bound.

Each controller's series appears after its first deferral and resets when the
provider process restarts. During a mixed-version rollout, only replicas
exposing this metric contribute. Observations are not backfilled.

### Deferrals per second by controller

Apply `rate()` before summing across replicas so Prometheus can detect resets.

```promql
sum by (controller) (rate(provider_btp_reconcile_rate_limit_deferral_seconds_count[5m]))
```

### p95 requested delay by controller

This is a bucket-based estimate in seconds. Keep `le` when summing bucket rates.

```promql
histogram_quantile(0.95, sum by (le, controller) (rate(provider_btp_reconcile_rate_limit_deferral_seconds_bucket[5m])))
```

## Reference resolution duration

The histogram `provider_btp_reference_resolution_duration_seconds` measures
elapsed seconds inside the Crossplane runtime reference resolver for native
v1beta1 ServiceManager and CloudManagement resources. It includes reference
lookups and any resulting patch to apply the resolved values. Each completed
invocation contributes one observation, even if it resolves multiple fields or
returns successfully without doing any work. Paths that skip the resolver, such
as paused or deleting resources, don't count. Other kinds, including Subaccount,
aren't instrumented.

| Label | Values |
|---|---|
| `kind` | `ServiceManager` or `CloudManagement` |
| `outcome` | `success` if the resolver returned nil; `error` otherwise, including lookup and patch errors. |

The histogram's `_count` counts resolver attempts, not individual references
or missing dependencies. Resolution runs before `Connect`, so a resolver error
can cause a retry without a corresponding
[external operation](#external-operation-duration) observation. A successful
resolve doesn't imply that the resource is ready. This metric doesn't measure
how long dependencies take to become ready, overall reconcile duration,
workqueue wait, [rate-limit deferrals](#reconcile-rate-limit-deferrals), or BTP
latency.

Classic histogram buckets add only the `le` label. Upper bounds in seconds are
`0.001`, `0.005`, `0.01`, `0.025`, `0.05`, `0.1`, `0.25`, `0.5`, `1`, `2.5`,
`5`, `10`, `30`, `60`, and `+Inf`. Durations above 60 seconds still contribute
to `_count` and `_sum`, but bucket-based percentiles can't tell how far above
60 seconds they were.

No configuration or resource migration is needed. Each kind/outcome series
appears only after its first observation and resets on provider process restart.
During a mixed-version rollout, only replicas exposing the metric contribute;
observations aren't backfilled. See
[Interpreting counters and histogram counts](#interpreting-counters-and-histogram-counts)
for the effects of resets and missing samples.

### Resolver attempts by kind and outcome over the last five minutes

Apply `increase()` or `rate()` to each replica's series before aggregating so
Prometheus can account for resets. To show only failures, add `{outcome="error"}`
to the `_count` selector.

```promql
sum by (kind, outcome) (increase(provider_btp_reference_resolution_duration_seconds_count[5m]))
```

### p95 resolver duration by kind over the last five minutes

This is a bucket-based estimate in seconds across both outcomes. Keep `le`
when summing bucket rates.

```promql
histogram_quantile(0.95, sum by (le, kind) (rate(provider_btp_reference_resolution_duration_seconds_bucket[5m])))
```

## Terraform Configure cache

The counter `provider_btp_terraform_configure_calls_total` increments once when
a Terraform Configure wrapper call returns. Its only label is `path`:

| `path` | When it is counted |
|---|---|
| `executed` | The caller ran the underlying Configure, even if it failed. |
| `warm_reuse` | The caller selected an already published successful result. |
| `coalesced` | The caller selected an unpublished attempt and shared it without running Configure, even if the attempt failed or finished before the caller had to wait. |

The counter `provider_btp_terraform_configure_cache_evictions_total` counts
entries actually removed, not HTTP responses. The trigger is an HTTP 401 on a
request carrying a session ID. Its only label is `reason`:

| `reason` | Entries counted |
|---|---|
| `session_unauthorized` | Entries removed for the request's subdomain. |
| `session_unauthorized_fallback` | All entries removed when the request lacks a subdomain, including any unpublished entries. |

An unmatched, empty, or repeated eviction that removes nothing adds nothing.
Login 401s without a session ID and cleanup after a failed Configure don't
increment this counter. Neither metric labels by cache key, subdomain, or
session ID. This is separate from the native
[Entitlement assignment cache](#entitlement-assignment-cache-lookups).

No additional configuration is needed. Each label value's series appears after
its first counted event and resets on process restart. During a mixed-version
rollout, only replicas exposing these metrics contribute; no counts are
backfilled.

### Execution fraction over the last five minutes

Divide the rate of calls that ran Configure by the rate of all completed wrapper
calls, including both forms of reuse:

```promql
sum(rate(provider_btp_terraform_configure_calls_total{path="executed"}[5m]))
/
sum(rate(provider_btp_terraform_configure_calls_total[5m]))
```

Absent series or too few samples can leave the fraction unavailable. A
zero-traffic denominator can make it undefined. Neither is a 0% observation.

### Entries evicted per second by reason over the last five minutes

```promql
sum by (reason) (rate(provider_btp_terraform_configure_cache_evictions_total[5m]))
```

Both queries apply `rate()` to each series before aggregating across replicas
so Prometheus can account for per-process resets. See
[Interpreting counters and histogram counts](#interpreting-counters-and-histogram-counts)
for scrape limitations.

### Expected counter changes

These are deltas for completed phases on one provider process, not rates from
a single scrape:

| Phase | Expected change |
|---|---|
| Synchronized cold burst of N calls for one key, with all callers selecting before publication | `executed` +1, `coalesced` +(N−1). |
| N calls reusing that successful result | `warm_reuse` +N, with no new execution. |
| Qualifying session 401 that removes K entries | The matching eviction `reason` increases by K. |
| First Configure for a removed key, without a competing call | `executed` +1. Unaffected keys can still be reused. |

Configure executions are not HTTP logins. Neither a quiet interval nor a cache
eviction proves that a login occurred. See
[#1116](https://github.com/SAP/crossplane-provider-btp/issues/1116) for the HTTP
login-to-request ratio.

## Interpreting counters and histogram counts

These metrics are process-local and reset when the provider restarts. Apply
`increase()` or `rate()` to each scraped series before aggregating across provider
instances so Prometheus can account for resets in each series. `increase()`
estimates counts from scrape samples and can return fractional values because it
extrapolates to the edges of the window. Use `rate()` instead for the average
number per second over the same window.

Unless documented as exposed at zero, a series appears only after its first
matching observation or result. For example, the histogram series for
`kind="Subaccount"`, `operation="delete"`, and `outcome="success"` appears after
the first successful `Subaccount` `Delete` call.
A five-minute query can return no data if a series hasn't appeared or has too few
samples. Without a counter start timestamp, events already included in the first
scraped value can be missed: a one-off `Delete` or HTTP 429 before the first
scrape can leave a raw histogram `_count` or attempt counter at `1` while
`increase()` later reports zero. The duration percentile queries then have no
bucket increases to work with for that series. A missing or zero result doesn't
prove that no events occurred.
