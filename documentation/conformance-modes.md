# Conformance Test Modes

The conformance harness supports several named **test modes**. A mode is the
complete set of harness choices for a run: which controller topology is used,
whether parallel tests overlap, which Gateway API profiles are enrolled, whether
ListenerSet is declared, and which storage layout the controller uses.

Modes are unrelated to Gateway API **conformance profiles** (`GATEWAY-HTTP`,
`GATEWAY-TLS`, `GATEWAY-TCP`), which select which conformance test families the
suite enrolls.

## Available modes

| Mode | Deployer | Parallel tests | Gateway profiles | ListenerSet | Storage | Forced skips |
|---|---|---|---|---|---|---|
| `sequential` (default) | per-Gateway controller | no | HTTP, TLS, TCP | yes | nested | none |
| `sequential-flat-storage` | per-Gateway controller | no | HTTP, TLS, TCP | yes | flat | none |
| `shared` | default controller | yes | HTTP only | yes | nested | `HTTPRouteMultipleGateways` |
| `shared-flat-storage` | default controller | yes | HTTP only | yes | flat | `HTTPRouteMultipleGateways` |

- **Deployer** — per-Gateway starts one controller Deployment per Gateway and
  scales the default controller down; shared keeps only the default controller.
- **Parallel tests** — whether tests marked parallel run concurrently.
- **Gateway profiles** — shared mode is HTTP-only because one shared HAProxy
  cannot multiplex TLS termination/passthrough on the same port.
- **ListenerSet** — declares `SupportListenerSet` and enrolls the ListenerSet tests.
- **Storage** — `flat` sets `HUG_MAP_STORAGE_TYPE=map-flat` and
  `HUG_CERT_STORAGE_TYPE=cert-flat`.
- **Forced skips** — tests skipped by the mode itself; `HTTPRouteMultipleGateways`
  needs each Gateway to have its own address, which shared mode does not provide.

The mode table lives in `test/conformance/modes_config_test.go`.

## Selecting a mode

### Locally

`task conformance-run` defaults to `sequential`:

```bash
task conformance-run
task conformance-run MODE=sequential-flat-storage
```

`task conformance-run-shared` defaults to `shared`:

```bash
task conformance-run-shared
task conformance-run-shared MODE=shared-flat-storage
```

`MODE` can also be supplied through the environment as `HUG_TEST_MODE`:

```bash
HUG_TEST_MODE=sequential-flat-storage task conformance-run
```

### In CI

Job sets in `.gitlab/conformance-jobs.yml` select a mode with `mode:`:

```yaml
  - name: conformance-flat-storage-GW-API-1_7_0
    stage: conformance-tests
    mode: sequential-flat-storage
    when: schedule_nightly
    shards: 6
    allow_failure: true
    shard_label: flat-storage
    notify_on_failure: true
```

`cmd/gitlab-conformance-jobs` renders `HUG_TEST_MODE` into every shard job;
`conformance-run-job` forwards it into the in-cluster conformance Job, and the
test binary resolves the mode. The current nightly sets are:

| Job set | Mode |
|---|---|
| `conformance-MR-GW-API-1_7_0` | `sequential` |
| `conformance-GW-API-1_7_0` | `sequential` |
| `conformance-flat-storage-GW-API-1_7_0` | `sequential-flat-storage` |
| `conformance-parallel-GW-API-1_7_0` | `shared` |
| `conformance-parallel-flat-storage-GW-API-1_7_0` | `shared-flat-storage` |

## Flat storage and the controller image

The flat storage modes pass `HUG_MAP_STORAGE_TYPE`/`HUG_CERT_STORAGE_TYPE` to
the controller Deployments. Only a controller built with the `teststorage`
build tag honors those variables; production builds always use the nested
layout. For a local flat-storage run, build and deploy the controller with:

```bash
BUILD_TAGS=teststorage task kind-redeploy-controller CLUSTER_NAME=conf
```

The CI conformance image is built with `--build-arg BUILD_TAGS=teststorage`
(`.gitlab/.conformance.yml`).

## Explicit overrides

Every field of a mode can be overridden for debugging with the original
environment variables; an unset or empty variable falls back to the mode value:

| Variable | Effect |
|---|---|
| `HUG_TEST_NO_DEPLOYER=1` | Use the default controller instead of per-Gateway controllers |
| `HUG_TEST_PARALLEL=1` | Let parallel-marked tests overlap |
| `HUG_TEST_HTTP_ONLY=1` | Enroll only `GATEWAY-HTTP` |
| `HUG_TEST_LISTENERSET=1` | Declare `SupportListenerSet` |
| `HUG_MAP_STORAGE_TYPE=default\|map-flat` | Map storage layout |
| `HUG_CERT_STORAGE_TYPE=default\|cert-flat` | Certificate storage layout |

Test selection remains independent of the mode:

| Variable | Effect |
|---|---|
| `CONFORMANCE_RUN_TEST` | Run only the named test |
| `CONFORMANCE_SKIP_TESTS` | Comma-separated test short names to skip; merged with the mode's forced skips |
| `HUG_SERVICE_TYPE` | Controller Service type (`ClusterIP` in CI, `LoadBalancer` locally) |

## Adding a mode

1. Add an entry to `testModes` in `test/conformance/modes_config_test.go`.
2. Add a case for it in `test/conformance/modes_test.go`.
3. Reference it with `mode:` in `.gitlab/conformance-jobs.yml` if CI should run it.
4. Document it in the table above.
