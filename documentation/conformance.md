# Gateway API Conformance Testing

HUG includes a conformance test suite based on the official
[Gateway API conformance framework](https://gateway-api.sigs.k8s.io/concepts/conformance/)
from `sigs.k8s.io/gateway-api`. Running these tests validates that HUG correctly
implements the Gateway API specification.

For CI, see [conformance-ci.md](conformance-ci.md).

---

## Architecture — sequential mode (per-Gateway deployer)

`task kind-create` deploys a **default HUG controller** (from
`example/deploy/hug-dev/controller.yaml`) that watches all namespaces. Before the
conformance suite starts, `conformance_test.go` starts a lightweight deployer (from
`test/conformance/deployer/`) that runs a controller-runtime reconciler embedded
inside the test binary itself. The deployer **scales the default controller to 0
replicas** so it does not conflict with the per-Gateway controllers it is about to
create. When the test binary exits (whether the tests pass or fail), the deployer
restores the default controller to 1 replica.

The deployer reconciler watches `Gateway` objects and, for each one matching the
configured `GatewayClass`, creates:

- one HUG controller **Deployment** scoped to that Gateway (`--gateway` flag),
- one **Service** labeled so the controller can report its address in the Gateway
  status.

Every generated controller container gets `GWAPI_COMPAT=1` unconditionally:
conformance expects `500` when a matched rule has no backendRefs (see
[matching.md](matching.md)), so compatibility mode is always on here.

Shared mode generates no controller: the default controller serves every
Gateway, so it must carry the same setting. `conformance-run-shared` applies it
to the deployment, and the CI conformance controller manifest
(`example/deploy/hug-conformance-ci/controller.yaml`) sets it statically.

The Service type used for the per-Gateway Services depends on the environment:

| Environment | `HUG_SERVICE_TYPE` | Service type |
|---|---|---|
| Local (`task conformance-run`) | _(unset, defaults to `LoadBalancer`)_ | `LoadBalancer` |
| CI (inside Kind cluster) | `ClusterIP` | `ClusterIP` |

Locally, [cloud-provider-kind](https://github.com/kubernetes-sigs/cloud-provider-kind)
assigns real IPs to `LoadBalancer` services so the test binary — running on your
machine outside the cluster — can reach them. In CI, the test binary runs as a Pod
inside the cluster and reaches `ClusterIP` services directly.

### Known limitation: a Route whose parents name two Gateways

One controller per Gateway cannot settle such a Route's status reliably. Each
instance sees only its own Gateway, so it resolves only the parentRefs naming that
Gateway and publishes `status.parents` with that single entry; the two instances
carry the same `controllerName`, so the patcher replaces the entry rather than
merging it, and the Route's parents oscillate between them.

`HTTPRouteMultipleGateways` is where this shows: its two subtests run concurrently
whatever `DisableParallelTests` says -- their `t.Parallel()` is inside the test body,
not the suite's own marking -- and both read that Route's status, so one of them can
time out after 60s. Recorded rather than worked around, since the CI uses this same
deployer.

---

## Local development

### How it works

The test binary runs **outside the cluster**, on your machine. It makes HTTP/HTTPS
requests directly to `LoadBalancer` service IPs assigned by
[cloud-provider-kind](https://github.com/kubernetes-sigs/cloud-provider-kind).
In sequential mode those are the per-Gateway services; in shared mode it is the
default controller's single service, which serves every Gateway.
`task kind-create` starts cloud-provider-kind automatically.

### Sequential mode (default)

`task conformance-run` runs the suite the way the per-Gateway CI does: the
deployer gives each test Gateway its own controller, and the suite runs its
tests one at a time.

```bash
task kind-create
task conformance-run
```

That's it. No extra setup needed.

### Shared mode (parallel tests)

`task conformance-run-shared` runs one controller for every Gateway — the
production model — and lets the suite's `Parallel`-marked tests overlap. It is
HTTP only for now: TLS termination and passthrough still need the
mixed-category port dispatch, so the TLS and TCP profiles are not enrolled.

```bash
task conformance-run-shared
```

The shared data plane advertises one address for every Gateway, so
`HTTPRouteMultipleGateways` cannot pass there: its two subtests dial that same
address with the same request and expect different backends. The task skips it
(the merged-data-plane implementations, Traefik and APISIX, skip it too); the
sequential mode still runs it.

The task also sets `GWAPI_COMPAT=1` on the default controller before starting
the run. The per-Gateway deployer sets it on every controller it creates, but
in this mode there is only the default one; without it the tests that expect
`500` for a matched rule with no usable backend get `404`.

The switches behind the task are ordinary environment variables:

| Variable | Effect |
|---|---|
| `HUG_TEST_NO_DEPLOYER=1` | Keep the default controller instead of starting one per Gateway |
| `HUG_TEST_PARALLEL=1` | Let the suite's `Parallel`-marked tests overlap |
| `HUG_TEST_HTTP_ONLY=1` | Enroll only the `GATEWAY-HTTP` profile |

The wrapper is equivalent to:

```bash
HUG_TEST_NO_DEPLOYER=1 HUG_TEST_PARALLEL=1 HUG_TEST_HTTP_ONLY=1 \
CONFORMANCE_SKIP_TESTS=HTTPRouteMultipleGateways \
task conformance-run
```

`HUG_TEST_PARALLEL=1` on its own (parallel tests with the per-Gateway deployer)
is not supported: cross-test pod churn fails the whole-namespace readiness
checks. Local parallel runs use the shared task.

### Running a single test

```bash
task conformance-run CONFORMANCE_RUN_TEST="HTTPRouteServiceTypes"
task conformance-run-shared CONFORMANCE_RUN_TEST="HTTPRouteServiceTypes"
```

### Skipping specific tests

```bash
task conformance-run CONFORMANCE_SKIP_TESTS="HTTPRouteHeaderMatching,HTTPRouteInvalidBackendRefUnknownKind"
```

The shared task always adds `HTTPRouteMultipleGateways` to the list; pass the
raw command above if you need to run it there too.

---

## Output

| File | Description |
|---|---|
| `conformance-report.yaml` | Official Gateway API conformance report. Lists profiles, passed/failed/skipped tests, supported and unsupported features. |
| `conformance-junit.xml` | JUnit XML from gotestsum. |
| `conformance-junit.html` | Human-readable summary generated from the JUnit XML. |

The conformance report is the artifact implementations submit to the upstream
`gateway-api` repository to prove spec compliance.

---

## Environment variables

| Variable | Default | Description |
|---|---|---|
| `CONFORMANCE_RUN_TEST` | _(unset)_ | Run only the named test (shortname) |
| `CONFORMANCE_SKIP_TESTS` | _(unset)_ | Comma-separated list of test shortnames to skip |
| `CONFORMANCE_REPORT_OUTPUT` | `conformance-report.yaml` | Path for the conformance report |
| `HUG_GATEWAY_CLASS` | `haproxy` | GatewayClass name used in tests |
| `HUG_TEST_LISTENERSET` | _(unset)_ | Set to `1` to declare `SupportListenerSet` and enroll the ListenerSet tests |
| `HUG_TEST_NO_DEPLOYER` | _(unset)_ | Set to `1` to keep the default controller and skip the per-Gateway deployer (shared mode) |
| `HUG_TEST_PARALLEL` | _(unset)_ | Set to `1` to let the suite's `Parallel`-marked tests overlap |
| `HUG_TEST_HTTP_ONLY` | _(unset)_ | Set to `1` to enroll only the `GATEWAY-HTTP` profile; TLS and TCP tests self-skip |
| `CONFORMANCE_OUTPUT_DIR` | `conformance-runs/<timestamp>` | Directory a local run writes its three reports to, so a run never overwrites an earlier one |
| `CONFORMANCE_TEST_TIMEOUT` | `60m` | `go test -timeout` for a local run. A campaign with the opt-in profiles can outlast it, and a timeout is reported as if every unfinished test had failed |

---

## Conformance profiles

| Profile | Status |
|---|---|
| `GATEWAY-HTTP` | Enabled by default |
| `GATEWAY-TLS` | Enabled by default |
| `GATEWAY-TCP` | Enabled by default |

Shared mode enrolls only `GATEWAY-HTTP` (`HUG_TEST_HTTP_ONLY=1`); the TLS and
TCP tests then self-skip.

## Supported features declared

- `SupportGateway`
- `SupportHTTPRoute`
- `SupportReferenceGrant`
- `SupportGatewayAddressEmpty`
- `SupportGatewayHTTPListenerIsolation`
- `SupportGatewayPort8080`
- `SupportHTTPRouteMethodMatching` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRouteQueryParamMatching` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRouteResponseHeaderModification` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRoutePathRewrite` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRouteHostRewrite` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRoutePathRedirect` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRoutePortRedirect` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRouteSchemeRedirect` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRoute303RedirectStatusCode` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRoute307RedirectStatusCode` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRoute308RedirectStatusCode` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRouteBackendRequestHeaderModification` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRouteNamedRouteRule` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRouteCORS` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRouteParentRefPort` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRouteDestinationPortMatching` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRouteRetryCodes` (Extended, in `GATEWAY-HTTP`)
- `SupportHTTPRouteRetryConnectionError` (Extended, in `GATEWAY-HTTP`)
- `SupportTLSRoute` (from the `GATEWAY-TLS` profile)
- `SupportTCPRoute` (from the `GATEWAY-TCP` profile)
- `SupportListenerSet` when `HUG_TEST_LISTENERSET=1`

Extended features can be added to `test/conformance/conformance_test.go`
as HUG gains support.

The sequential pipeline conformance jobs set `HUG_TEST_LISTENERSET=1` (see
`.gitlab/.conformance.yml`), so the ListenerSet tests run there and their result
appears in the CI conformance report. The profiles need no switch in that mode:
`GATEWAY-HTTP`, `GATEWAY-TLS` and `GATEWAY-TCP` are enrolled in the suite, so
every sequential job runs them. The shared-mode job clears `HUG_TEST_LISTENERSET`
and sets `HUG_TEST_HTTP_ONLY=1`.

---

## Pre-pulled images

The conformance framework deploys its own echo backends. `task kind-create` pre-pulls
and loads these images into Kind to avoid in-cluster pull timeouts:

- `registry.k8s.io/gateway-api/conformance/echo-basic:v0.1.0`
- `registry.k8s.io/gateway-api/conformance/echo-basic:v0.2.0`

---

## File layout

```
test/conformance/
├── conformance_test.go          # Test entry point
├── helpers_test.go              # Port remapper + Gateway address patcher
└── manifests/
    └── gatewayclass.yaml        # GatewayClass for conformance

taskfile/
└── conformance.yml              # Task definitions

cmd/junit-report/
└── main.go                      # HTML report generator
```
