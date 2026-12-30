# Applier compatibility checks

The `applier-compatibility` CI job enforces the split described in
[apply-architecture.md](apply-architecture.md): Gate computes the desired state
and the diff set; the applier writes files, applies the configuration and talks
to HAProxy. That boundary is easy to break silently — a new import, an
undocumented payload field, a goroutine touching the tree out of turn — so the
job turns those mistakes into red tests with a pointed message.

## When and where it runs

- The job is defined in `.gitlab/applier-compatibility.yml` and included from
  `.gitlab-ci.yml`.
- It runs on merge-request pipelines and on push pipelines outside the
  community namespace.
- It has its own `applier-compatibility` stage with `needs: []`: it starts
  immediately and runs in parallel with the other jobs. It is a gate (no
  `allow_failure`).
- The job's steps run sequentially and the first failing step stops the job.
  The fast checks fail in under a second on a warm cache; the full script is
  about 25–30 seconds locally, plus cold Go compilation on a fresh runner.

## Run it locally

```bash
task applier-compatibility
```

or run the individual commands:

```bash
go test ./internal/archtest/... ./internal/archdoc/...
go run ./cmd/arch-doc-check
go run ./cmd/arch-doc-gen -check
go test ./hug/haproxy/...
go test -tags ownercheck ./hug/haproxy/... ./k8s/gate/handler/... ./k8s/gate/tree/...
go test -race ./hug/haproxy/... ./k8s/gate/handler/...
```

## Checks

<!-- BEGIN GENERATED: applier compatibility checks -->

### Gate isolation

- **Verifies:** Gate (`k8s/gate/...`) has no HAProxy client, runtime socket or reload access: it never imports `hug/haproxy` (including `api` and `process`) or `hug/reload`. The apply queue merge/retry logic stays free of tree, status, handler, store and references code.
- **Fails when:** a Gate file imports an applier package, or `hug/haproxy/applyqueue.go` imports a Gate state package; the error names the file and line.
- **To fix:** Keep Gate data-only. Return results through the diff/result contract (`k8s/gate/haproxy/diffs`) instead of calling the applier.
- **Tests:** `TestGateDoesNotImportApplierPackages`, `TestApplyQueueDoesNotImportGatePackages`
- **Run:** `go test ./internal/archtest/...`

### Applier isolation

- **Verifies:** The applier (`hug/haproxy/...`) consumes the diff/result contract only: it never imports Gate state packages (`k8s/gate/tree`, `status`, `handler`, `store`, `references`, `controller`, `events`, `index`).
- **Fails when:** an applier file imports a Gate state package; the error names the importing file and line.
- **To fix:** Move the shared value type to the leaf contract package (`k8s/gate/haproxy/contract`) or define it in `diffs`, then import that.
- **Tests:** `TestApplierDoesNotImportGateState`
- **Run:** `go test ./internal/archtest/...`

### Diff contract dependencies

- **Verifies:** The leaf `k8s/gate/haproxy/contract` package imports no package of this module, and the `diffs` contract package imports no Gate state or applier package; no `HaproxyConfDiffs`/`HaproxyConfResult` field type or alias in `diffs` resolves to a type from those packages.
- **Fails when:** the contract package imports a module package, `diffs` imports a forbidden package, or a contract field/alias uses a forbidden type; the error names the file, field and package.
- **To fix:** Declare plain data types in `contract` or `diffs` and expose them from `tree` as aliases, as done for `ObservedOwner`.
- **Tests:** `TestContractPackageIsLeaf`, `TestDiffContractDoesNotUseStateOrApplierTypes`
- **Run:** `go test ./internal/archtest/...`

### Gate/applier contract documentation

- **Verifies:** Every exported field of `HaproxyConfDiffs` and `HaproxyConfResult` has a Go doc comment; the generated `Gate/applier contract` section of `documentation/apply-architecture.md` matches those Go docs; every queue state field of `applyLoop` is documented there; source-map paths exist; backticked identifiers resolve; goroutines and channels in the apply path are documented.
- **Fails when:** a contract field lacks a Go doc comment, the generated contract section is stale, a queue state field or goroutine/channel is undocumented, a backticked identifier or source-map path is missing.
- **To fix:** Add the Go doc comment on the field, then run `task generate-arch-doc` (or `task generate`) and commit the result. For queue state and behaviour changes, update `documentation/apply-architecture.md` in the same commit.
- **Tests:** `TestApplyArchitectureDocumentIsCurrent`
- **Run:** `go test ./internal/archtest/... && go run ./cmd/arch-doc-check && go run ./cmd/arch-doc-gen -check`

### Result collector scope

- **Verifies:** `collectApplyResults` in `k8s/gate/handler/batch.go` only receives results, appends them to `pendingResults` under the mutex and rings `resultsReady`.
- **Fails when:** the collector references any selector or calls anything outside the allowed queue operations; the error names the offending reference and line.
- **To fix:** Keep the collector a minimal queueing loop; apply results to the tree on the batch goroutine during `applyBatchFeedback`.
- **Tests:** `TestCollectorCallsOnlyQueueOperations`
- **Run:** `go test ./internal/archtest/...`

### Apply order and fault injection

- **Verifies:** Panicking recording fakes enforce the documented apply order: map and certificate files are written before the commit; configuration edits stay inside the transaction; deletions, cleanup and process actions happen after the commit; reload is last. A failed file write never starts the transaction, and a refused commit runs no post-commit work.
- **Fails when:** a fake panics with an `order:` message, or the recorded sequence differs from the documented order.
- **To fix:** Restore the order in `applyCfgUpdates`, `applyFilesBeforeCommit` and `cleanupCommittedState`; see `documentation/apply-architecture.md`.
- **Tests:** `TestApplyOrderInvariants`, `TestWriteFailurePreventsCommit`, `TestCommitFailureRunsNoPostCommitWork`
- **Run:** `go test ./hug/haproxy/...`

### Goroutine ownership

- **Verifies:** With the `ownercheck` build tag, the batch goroutine claims the GateTree and the applier worker claims runtime/process access; probing records the touching goroutine and a touch from another goroutine panics.
- **Fails when:** a test panics with `ownership: GateTree touched by goroutine ...` or `ownership: <domain> touched by goroutine ...`.
- **To fix:** Run the work on its owner: tree mutations on the batch goroutine, runtime / config transaction / process calls on the applier worker.
- **Tests:** `TestCollectorDoesNotMutateTree`, `TestOffOwnerTreeCheckPanics`, `TestWorkerOwnsRuntimeCalls`
- **Run:** `go test -tags ownercheck ./hug/haproxy/... ./k8s/gate/handler/... ./k8s/gate/tree/...`

### Race detector

- **Verifies:** The apply-loop, queue, server reconciliation and handler tests run under the Go race detector.
- **Fails when:** the race detector reports a data race between two goroutines.
- **To fix:** Respect the ownership split instead of adding locks: only the batch goroutine touches the GateTree and only the applier worker touches the runtime socket, config transaction and process.
- **Run:** `CGO_ENABLED=1 go test -race ./hug/haproxy/... ./k8s/gate/handler/...`

<!-- END GENERATED: applier compatibility checks -->

## Reading a failure

- **`field ... has no Go doc comment`** (from `archtest` or
  `cmd/arch-doc-gen`): a field of `HaproxyConfDiffs` or `HaproxyConfResult`
  needs a Go doc comment in `k8s/gate/haproxy/diffs`. Add it and run
  `task generate-arch-doc`.
- **`Gate/applier contract section is out of date`** (from `arch-doc-check`,
  `arch-doc-gen -check` or `TestApplyArchitectureDocumentIsCurrent`): the Go
  doc comments and the generated section in `apply-architecture.md` disagree,
  or the section was edited by hand. Run `task generate-arch-doc`.
- **`queue state field ... is not documented`**: a new state field on
  `applyLoop` (a set pointer or a state timestamp) was added without updating
  the queue state machine section of `apply-architecture.md`.
- **`GATE package imports ...` / `applier imports Gate state package ...` /
  `diff contract imports ...`**: a forbidden import was added; the message
  names the file and line. Keep data in `k8s/gate/haproxy/diffs` or the leaf
  `k8s/gate/haproxy/contract` package and return results through the contract.
- **`field ... uses ... from forbidden package ...`**: a contract field or type
  alias names a Gate state or applier type. Define a plain data type in
  `contract` or `diffs` (and alias it from `tree` if the tree uses it too).
- **`collectApplyResults references ...` / `calls ...`**: the result collector
  gained an operation outside its allowlist; move the work to
  `applyBatchFeedback` on the batch goroutine.
- **`order: ...` panic** in `hug/haproxy` tests: the apply order broke one of
  the invariants in `apply-architecture.md` (files before commit, deletions and
  runtime/process work after it, reload last).
- **`ownership: ...` panic** under `-tags ownercheck`: a goroutine touched a
  domain it does not own — GateTree belongs to the batch goroutine, the runtime
  socket / config transaction / process belong to the applier worker.
- **A race report** from `go test -race`: serialize the access through the
  owning goroutine instead of adding a lock.

## Adding or changing a check

1. Add or update the test next to the code it guards (or in
   `internal/archtest`).
2. Register the check in `internal/archdoc/jobdoc.go` (`jobChecks`), naming its
   test functions. The generator verifies every named test exists and renders
   the **Checks** section above.
3. Run `task generate-arch-doc` and commit the regenerated documentation.
   `task ci` runs `check-arch-doc`, and the `diff` job runs `task generate`, so
   a stale section fails the pipeline.

## Scope and limits

- The job covers static boundaries, the generated contract documentation,
  collector scope, apply order, goroutine ownership and races on the apply
  path. The full unit and integration suites remain the functional safety net.
- `diffs` still reaches `tree` indirectly through `metadata`; the contract
  checks enforce that no contract field or type alias names a state or applier
  type and that `contract` stays a leaf package.
- A contract field's producer side is not classified mechanically: the Go doc
  requirement, the generated contract section and the import boundary are what
  force every new field to be described and reviewed.
