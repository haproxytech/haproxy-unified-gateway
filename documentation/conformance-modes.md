# Conformance Test Modes

The conformance harness supports named **test modes**. A mode is the complete
set of harness choices for a run: here, which storage layout the controller
uses.

Modes are unrelated to Gateway API **conformance profiles** (`GATEWAY-HTTP`,
`GATEWAY-TLS`), which select which conformance test families the suite enrolls.

## Available modes

| Mode | Gateway profiles | Storage |
|---|---|---|
| `sequential` (default) | HTTP, TLS | nested |
| `sequential-flat-storage` | HTTP, TLS | flat |

- **Gateway profiles** — both modes enroll `GATEWAY-HTTP` and `GATEWAY-TLS`.
- **Storage** — `flat` sets `HUG_MAP_STORAGE_TYPE=map-flat` and
  `HUG_CERT_STORAGE_TYPE=cert-flat`.

The mode table lives in `test/conformance/modes_config_test.go`.

## Selecting a mode

### Locally

`task conformance-run` defaults to `sequential`:

```bash
task conformance-run
task conformance-run MODE=sequential-flat-storage
```

`MODE` can also be supplied through the environment as `HUG_TEST_MODE`:

```bash
HUG_TEST_MODE=sequential-flat-storage task conformance-run
```

### In CI

The jobs in `.gitlab/conformance-tests.yml` select a mode with
`HUG_TEST_MODE`:

| Job | Mode | When |
|---|---|---|
| `conformance-MR-GW-API-1_5_0` | `sequential` | merge requests and pushes |
| `conformance-GW-API-1_5_0` | `sequential` | nightly and pushes |
| `conformance-flat-storage-GW-API-1_5_0` | `sequential-flat-storage` | nightly only |

`conformance-run-job` forwards `HUG_TEST_MODE` into the in-cluster conformance
Job, and the test binary resolves the mode. The mode's storage layout is passed
to the per-Gateway controller Deployments by the conformance harness.

## Flat storage and the controller image

The flat storage mode passes `HUG_MAP_STORAGE_TYPE`/`HUG_CERT_STORAGE_TYPE` to
the controller Deployments. Only a controller built with the `teststorage`
build tag honors those variables; production builds always use the nested
layout. For a local flat-storage run, build and deploy the controller with:

```bash
BUILD_TAGS=teststorage task kind-redeploy-controller CLUSTER_NAME=conf
```

The CI conformance image is built with `--build-arg BUILD_TAGS=teststorage`
(`.gitlab/conformance-tests.yml`).

## Explicit overrides

The storage layout of a mode can be overridden for debugging with the
`HUG_MAP_STORAGE_TYPE` / `HUG_CERT_STORAGE_TYPE` environment variables; an unset
or empty variable falls back to the mode value:

| Variable | Effect |
|---|---|
| `HUG_MAP_STORAGE_TYPE=default\|map-flat` | Map storage layout |
| `HUG_CERT_STORAGE_TYPE=default\|cert-flat` | Certificate storage layout |

Test selection remains independent of the mode:

| Variable | Effect |
|---|---|
| `CONFORMANCE_RUN_TEST` | Run only the named test |
| `CONFORMANCE_SKIP_TESTS` | Comma-separated test short names to skip |
| `HUG_SERVICE_TYPE` | Controller Service type (`ClusterIP` in CI, `LoadBalancer` locally) |

## Adding a mode

1. Add an entry to `testModes` in `test/conformance/modes_config_test.go`.
2. Add a case for it in `test/conformance/modes_test.go`.
3. Set `HUG_TEST_MODE` in a job in `.gitlab/conformance-tests.yml` if CI should
   run it.
4. Document it in the table above.
