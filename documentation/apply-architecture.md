# Apply architecture: workers, flows, routines

This document describes how a Kubernetes change becomes an applied HAProxy
configuration in the current tree, and where status writes fit. It covers the
non-blocking split between the Gate library and the applier:

- **GATE** computes the desired configuration and the diff set. It has no
  HAProxy client, performs no disk write and no runtime command.
- **APPLIER (applier)** — HUG's `AppManager` (`hug/haproxy`) in this
  repository, or another applier process when it embeds the Gate library. It
  receives the diff set, merges/retries it, writes the files, applies the
  configuration and the runtime updates, reloads, and sends status-only results
  back. Everywhere in this document, `APPLIER (applier)` means this
  component, whichever process hosts it.

The CI checks that enforce this document — what they verify, why they fail and
how to fix them — are described in
[applier-compatibility.md](applier-compatibility.md).

### How to read the diagrams

- Each box is a **goroutine**; a box nested in a lane runs on that lane.
- `-->` is a **channel handoff**. The sender resumes when the value has been
  handed to the channel, **not** when the receiver has finished acting on it.
  That is why the GATE lane can return while the APPLIER (applier)
  is still applying.
- `|`/`v` is either within-goroutine progression or a queue-to-worker handoff.
- Time runs top to bottom. The left lane is GATE; the right lane is
  APPLIER (applier).
- "Batch goroutine" means the goroutine currently running `HandleEventBatch`.
  The EventLoop starts a fresh one per batch but serializes them, so only one
  exists at a time.
- There are **two doorbells**, and they wake different components:
  - `resultsReady` (cap 1): result collector or the Gateway Service port retry
    timer → GATE EventLoop, "a result is queued (or a Service port publish must
    be retried), run a batch".
  - `wake` (cap 1): APPLIER (applier) receive loop / timer → APPLIER
    (applier) worker, "re-read the queue".

```
+---------------------------------------------+      +------------------------------------------+
| GATE: EventLoop, one batch at a time        |      | APPLIER (applier)                        |
|                                             |      |                                          |
| HandleEventBatch                            |      | receive loop (enqueue only)              |
|   buildGateTree -> GateTree                 |      |                                          |
|   ComputeDiffs -> diff set                  |      |                                          |
|   PrepareStatusUpdate -> status queue       |      |                                          |
|   send diff --------------------------------+----->| (1) enqueue(d); wake (2)                 |
|                                             |      |                                          |
|   syncServicePortsAndFeedback -> status (4) |      | worker: merge/retry/apply                |
|     ^                                       |      |   files -> cfg -> runtime                |
|     |                                       |      |   emit result (3) -------------------+    |
+-----|---------------------------------------+      +-------------------------------------|----+
      |                                                                                    |
      |   +----------------------------------------------+                                 |
      |   | RESULT COLLECTOR goroutine (Gate)            |<--------------------------------+
      |   |   ApplyResultChannel (64)                    |
      |   |   append pendingResults (3b), ping (5)       |
      |   +----------------------------------------------+
      |                         |
      |                         v
      |   +-----------------------------------+
      +---| pendingResults                    |
          | shared slice, mutex               |
          +-----------------------------------+
```

Separately, in the APPLIER (applier) lane:

```
pending-removal timer (1 min) ---- (6) wakeUp (cap 1) ----> APPLIER (applier) worker
```

The numbered arrows:

1. The batch sends the diff set on `TransferHaproxyConfChannel`; it blocks
   only until the receive loop enqueues it.
2. The receive loop only enqueues; `wake` tells the worker there is a set.
3. The worker emits a status result on `ApplyResultChannel`. The always-on
   collector (a different goroutine) receives it, appends it to
   `pendingResults` (3b), and pings `resultsReady` (5).
4. **Pull, not push.** The EventLoop, running a later batch, swaps
   `pendingResults` under the mutex in `applyBatchFeedback` (after
   `syncServicePortsAndFeedback` reconciles Service ports) and dispatches
   status. The collector never calls into the Gate side. A batch runs on a
   goroutine the EventLoop starts, but the loop serializes batches with the
   `handling` flag and the `handlingDone` handshake: that, not goroutine
   identity, is what keeps the GateTree single-owner.
5. `resultsReady` (cap 1) is the doorbell that makes the EventLoop run that
   later batch; it coalesces.
6. The 1-minute pending-removal timer only rings `wake`; the retry itself runs
   on the APPLIER (applier) worker.

## Goroutines

| Goroutine | Started by | Loop | Owns |
|---|---|---|---|
| controller-runtime reconcilers | manager | informer/workqueue | Enqueue Kubernetes events; no apply |
| EventLoop | `mgr.Add(eventLoop)` | `monitor.go` select | Batch order; tree; GateTree access |
| Status worker | `statusUpdater.Start` once | `status.go` | Executes prepared status writes serially |
| Result collector | `applyResultsOnce.Do` in first batch | `batch.go` | Receives results, queues them, pings `resultsReady` |
| Port retry timer | `schedulePortRetry` in the batch goroutine | one-shot `time.AfterFunc` | Only pings `resultsReady`; the retry itself runs in the next batch |
| APPLIER (applier)                                                                             |
| APPLIER (applier)                                                                             |
| Pending-removal timer | `AppManager.Run` | 1 minute ticker | Only pings `applyLoop.wakeUp`; the retry itself runs on the worker |
| HAProxy master/worker | process manager | - | Serves traffic; reload replaces the worker |

Only the **batch goroutine** touches the GateTree (build + apply feedback).
Only the APPLIER (applier) worker touches the runtime socket, the config transaction
and the process. That is what makes the asynchronous split race-free without
locking the tree.

## Channels and queues

| Channel | Capacity | Producer -> consumer | On full |
|---|---|---|---|
| `eventCh` | 0 | reconcilers -> EventLoop | sender blocks (controller-runtime) |
| `TransferHaproxyConfChannel` | 100 | batch goroutine -> APPLIER (applier) receive loop | batch send blocks until enqueue, selected with `ctx.Done()` |
| `ApplyResultChannel` | 64 | APPLIER (applier) worker -> result collector | it drops the oldest result, never blocks the apply |
| `resultsReady` | 1 | result collector, Gateway Service port retry timer -> EventLoop | ping dropped (coalesced) |
| `pendingResults` | unbounded slice, mutex | collector -> batch goroutine | drained at the end of every batch |
| `applyLoop.wake` | 1 | receive loop / timer -> worker | ping dropped (coalesced) |
| `statusUpdater.updates` | 50 | batch goroutine -> status worker | batch discarded with a warning |

Kubernetes watch events themselves reach the EventLoop through `eventCh` from
the controller-runtime reconcilers; they are not drawn in the APPLIER (applier) diagram.

## The result collector goroutine, and the two doorbells

### Why the collector exists

`ApplyResultChannel` is a Go channel: a value only moves when someone is
receiving. The batch goroutine cannot be that receiver continuously — it spends
most of its time building the tree and computing diffs, and it is also the only
goroutine allowed to touch the GateTree. If nobody received between batches, the
64-slot buffer would fill and the APPLIER (applier) would start dropping results.

So one small goroutine (`collectApplyResults`), started once
(`applyResultsOnce.Do` on the first batch), does only this, forever:

```go
for {
    select {
    case <-ctx.Done():
        return
    case result := <-ApplyResultChannel:
        lock; pendingResults = append(pendingResults, result); unlock
        non-blocking send to resultsReady   // "a result is waiting"
    }
}
```

It touches no tree and never calls into the Gate side. It writes to the shared
`pendingResults` slice under the mutex and rings `resultsReady`. The EventLoop
later **pulls** that slice while running a batch. Batches never overlap — the
loop's `handling` flag and `handlingDone` handshake serialize them — so the
GateTree always has one owner and needs no lock around it.

`resultsReady` is only a doorbell: "there is at least one result to drain or a
Gateway Service port retry is due; run a batch now instead of waiting for the
sync period." It coalesces (capacity 1):
ten results queued while a batch runs still produce one pending ping, and the
batch drains all ten.

### Why `wake` is a separate doorbell

The APPLIER (applier) worker sleeps in a `select` on `ctx.Done()`, its retry/suspension
timer, and `applyLoop.wake`. `wake` carries no data; it only says "re-read the
queue". Two producers ring it:

1. the receive loop, after enqueueing a diff (`enqueue` does a non-blocking send
   on `wake`), so the worker does not sleep while a set is waiting;
2. the pending-removal timer, every minute (`wakeUp`), which makes the worker
   run its `afterIdle` hook: retry deferred server removals and honour a forced
   reload — on the worker, serialized with applies.

It is not a Kubernetes event and does not run a Gate batch. `resultsReady`
wakes the GATE EventLoop; `wake` wakes the APPLIER (applier) worker.

### Who wakes whom

| Doorbell | Producer | Consumer | Meaning |
|---|---|---|---|
| `resultsReady` (cap 1) | result collector, Gateway Service port retry timer | Gate EventLoop | "a result is queued or a Service port publish must be retried; run a batch" |
| `applyLoop.wake` (cap 1) | APPLIER (applier) receive loop, pending-removal timer | APPLIER (applier) worker | "state changed; re-read the queue" |

## Flow 1: computing the diff (Gate)

```
EventLoop                eventHandlerImpl        APPLIER (applier)
   |                            |                                |
   | timer/event/result ping    |                                |
   |--------------------------->| HandleEventBatch               |
   |                            | processBatch (store updates)   |
   |                            | buildGateTree                  |
   |                            | ComputeDiffs                   |
   |                            |   virtual listeners            |
   |                            |   frontends / backends         |
   |                            |   global / defaults            |
   |                            |   certs / crt-lists            |
   |                            |   routes -> map snapshots      |
   |                            |   endpoint slices -> desired   |
   |                            |     server sets on backends    |
   |                            | GetDiffs (+ policy names/gens) |
   |                            | PrepareStatusUpdate -> status  |
   |                            |   queue (cycle status)         |
   |                            | send diff -------------------->| enqueue
   |                            | syncServicePortsAndFeedback    |
   |                            |   -> applyBatchFeedback/status |
   |<---------------------------| return                         |
```

The diff set carries everything the APPLIER (applier) needs:

- `Created/Updated/Deleted` structured sections: frontends, backends (including
  the **full desired `Servers` set** and `DefaultServer`), global, defaults.
- `Certs` and `CrtLists` with content/paths.
- `Maps`: per-file entry diffs, keyed by a logical `MapKey` (frontend + file
  name). Only changed keys travel, with their rendered value; a file with no
  entries is the empty placeholder the config references (delivered for missing
  files when `StoreMapsOnDisk` is on). The payload never carries the full map,
  and it has no filesystem paths.
- `VirtualListenerNamesWithFrontendPolicy` and `FrontendPolicyGenerations`.
- `MergeStrategies`, `ReloadNeed`.

Gate comparison is against its own last-computed desired state
(`configuration.structured`), not the running process.

## Flow 2: applying a diff in the APPLIER (applier)

```
receive loop          applyLoop.run (worker)             runtime/process
     |                        |
     | enqueue(d)             |
     |--+ inFlight=d          |
     |  | else pending=merge  |
     |  | else if suspended   |
     |  |   merge into inFlight
     |  +-----> wake          |
     |                        | take inFlight
     |                        | beforeAttempt: reload.Reset()
     |                        | applyCfgUpdates(set)
     |                        |   applyMapsOnDisk        (before commit)
     |                        |   applyCertificatesOnDisk(before commit)
     |                        |   mark server runtime attempts
     |                        |   start transaction
     |                        |   create/update/delete cfg sections
     |                        |   read haproxytech defaults (transaction)
     |                        |   commit ----------------------------> file
     |                        |   delete maps dirs / cert files -----> disk
     |                        |   applyServers (desired vs runtime) -> socket
     |                        |   cert runtime / map runtime --------> socket
     |                        |   reload if needed -----------------> process
     |                        | emit(result) -> ApplyResultChannel
     |                        |
     |                        | success: applied.commit(set)
     |                        |          inFlight = pending
     |                        | failure: retry / suspend / merge pending
     v                        v
```

### Apply order and invariants

1. Map files (new/updated) are written **before** the commit.
2. Certificate and crt-list files (new/updated) are written before the commit.
3. Server runtime attempts are marked before `BackendEdit`, so a server-only
   change does not force a reload by itself.
4. The config transaction is committed.
5. Deletions run **after** the commit: maps directories of deleted frontends,
   deleted certificate/crt-list files.
6. Server reconciliation compares `backend.Servers` with the running process:
   add missing, set address/state for changed, MAINT + delete for absent.
7. Certificate and map runtime pushes run after the commit.
8. Reload when the attempt recorder asked for one or the set carries
   `ReloadNeed`.

**Invariant:** a committed configuration never references a file that is absent,
including across a crash. New files precede the commit; removals follow it. A
crash in between leaves unreferenced map files and directories, which the
startup orphan sweep collects. Certificate files are not swept: an unreferenced
one stays until removed by hand. Neither case can leave a configuration HAProxy
refuses to load.

### Queue state machine

```
inFlight == nil   --enqueue-->  inFlight = set
inFlight != nil   --enqueue-->  pending = merge(pending, set)
inFlight failed   --retry-->    attempts++; same fingerprint -> eventually suspend
inFlight failed   --new set in pending--> merge pending into inFlight, fresh budget
suspended         --new set-->  merge into inFlight, resume
suspended         --1 min-->    restart the attempt budget
success           ---------->   applied.commit(set); inFlight = pending; pending = nil
```

Merge rules are resolved against `applied`, the section-key set of the last
committed configuration: absent key becomes a create, present key an update, a
deletion of an absent key is dropped, and map snapshots replace whole files per
path with the newest winning.

The queue state is held in `inFlight`, `pending` and `suspendedUntil`; any new
state field on the loop is part of this state machine and must be described
here.

Retry timing: `1s, 2s`; the third failure of the same input fingerprint suspends
the set, and the suspension restarts the budget once a minute. Gate never waits
for any of this.

### Server removal (MR 1359 pattern)

```
desired server missing from runtime:
   set addr 127.0.0.1:1, state maint
   probe table -> still ready?  yes: serverStateError (attempt fails, replays)
   del server
     absent / ok            -> success
     "Only servers in maintenance mode" -> failure (may serve traffic)
     other command refusal  -> defer: pendingServerRemoval, quiet retry
     transport error        -> force reload
```

Pending removals are retried on the worker (the 1-minute timer only pings
`wakeUp`); a successful retry clears the entry. An unreachable socket sets a
reload reason; `afterIdle` performs the reload and then resets the recorder.

## Flow 3: status results

```
APPLIER (applier) worker             batch goroutine
     | emit(result)                                    |
     |---> ApplyResultChannel (64) ----> collector     |
     |                                    | pending    |
     |                                    | ready ping |
     |                                    +----------->|
     |                                                 | batch end:
     |                                                 | syncServicePortsAndFeedback
     |                                                 |   reconcile Service ports
     |                                                 |   applyBatchFeedback
     |                                                 |   for each result in order:
     |                                                 |     filter live owners, stamp tree
     |                                                 |     conditions, union owners
     |                                                 |   replay remembered outcomes on
     |                                                 |     publication change
     |                                                 |   enforce confirmed port holds
     |                                                 |   one policy status dispatch
     |                                                 |   one feedback dispatch
     |                                                 v
     |                                        statusUpdater.updates (50)
     |                                                 |
     |                                        status worker (serial)
     |                                        GET + StatusEqual -> PATCH (backoff)
```

Results are advisory. Nothing in the diff computation reads them; a late result
can neither replay nor drop a set. Draining happens on the batch goroutine so
the GateTree has a single owner.

The batch also reconciles the ports of the HUG Service(s) against the active
VirtualListeners (`k8s/gate/hugservice`) before draining results. A listener
cannot be newly reported Programmed=True while its Service port is not
published: the feedback reports Programmed=False with Reason PortNotPublished
and the Service error in the message, not Pending. Programmed=Unknown is what asks the frontend builder to reprogram an
unchanged frontend, which would loop while a Service failure persists. A failed
Service patch or list (or a patch failure that leaves no listener port missing,
such as a failed stale-port removal) arms a backoff timer that pings
`resultsReady` (200 ms doubling to a 5 s cap), so the port is retried without
waiting for an unrelated event; a permanent API error (Invalid, BadRequest, or
a reserved-port collision) does not arm a retry, while authorization failures
stay retryable, and repeated retry errors are logged once at Error per failure
class then at Debug. A feedback status write dropped by a full status queue
re-arms the wake-up and is retried on the next batch. A transient list failure keeps an already
Programmed=True listener at the same generation (when applyErr is nil), while a
confirmed missing port downgrades it. Every batch prunes deleted or recreated resources (UID or lower
generation) from the last apply outcomes (`appliedOutcomes`); when the
unpublished-port map changes, the batch re-stamps all remembered outcomes and
republishes feedback, so a port delivered by the retry makes its listener
Programmed without another apply. Replays skip listeners whose condition is
Unknown (Reason Pending) at the outcome's generation (a newer configuration
cycle is waiting for its own apply result); a preserved Programmed=True listener
with no remembered outcome is downgraded by a confirmed missing port and its
preserved success is remembered for recovery. Confirmed holds are re-enforced on every batch and
before the ordinary status snapshot, so a listener rebuild that restores a
preserved Programmed=True cannot outlive an unchanged publication failure.

The result payload carries `AttemptID` (logs only), `Err` (the attempt outcome),
`ObservedGenerationsByOwner`, `ObservedUIDsByOwner`,
`VirtualListenerNamesWithFrontendPolicy` and `FrontendPolicyGenerations`. The
handler filters result owners against the live resource (existence, generation,
and UID when present) before stamping listener conditions, so an in-flight
result for a deleted or recreated resource cannot stamp its replacement. A
valid ListenerSet entry reported PortNotPublished is counted as pending in the
ListenerSet roll-up, not as refused. New fields on `HaproxyConfDiffs` or
`HaproxyConfResult` are changes to the Gate/applier contract and must be
described in this document.

### Ordering and merging

- The APPLIER (applier) has one worker, so attempt order equals channel FIFO.
- Results are applied to the tree in arrival order: for the same owner the
  latest result wins; disjoint owners keep the older result's writes.
- The drain then dispatches **one** policy batch (if any result carried policy
  names) and **one** feedback batch for the union of owners. This matters to the
  API server: every dispatch makes the status worker read each target before it
  can decide nothing changed, so N results no longer cost N walks of the policy
  set and the owners.
- The staleness guards are in the tree, not in the queue: listener conditions
  carry their declaring resource's generation (Gateway or ListenerSet), and the
  policy filter skips a policy whose generation moved since the attempt.

## Blocking, timeouts, backpressure

| What | Blocks? | For how long |
|---|---|---|
| Gate sending a diff | until the APPLIER (applier) enqueues it | microseconds/milliseconds; not the apply |
| Gate waiting for a result | no | the result wait channel and its timeout are gone |
| APPLIER (applier)                                                                             |
| APPLIER (applier)                                                                             |
| Status write | no (queued) | status worker serial; per-write backoff 200ms..3s, 4 steps |
| `WaitForApplyIdle` | yes, the calling test only | polls 10ms; 30s in `BaseSuite`, then test failure |

A full `ApplyResultChannel` drops the oldest result: status is eventual and the
next result carries the newer state. A full status queue discards an ordinary
snapshot batch with a warning and the next cycle republishes; a dropped
feedback or policy-feedback dispatch re-arms the retry wake-up and is retried
on the next batch.

## Shutdown and restart

```
ctx cancelled
  EventLoop: stop timer; wait for the in-flight batch if any
  APPLIER (applier) receive loop: return
  APPLIER (applier) worker: return (a blocked apply observes ctx only at the boundary)
  Pending-removal timer: return
  Status worker: return
```

Pending diffs live in memory. After a restart, the first cycle recomputes desired
state from the loaded configuration and the cluster; the first-sync cleanup
regenerates deletions. Files a failed cycle had written stay on disk and are
overwritten by the next attempt.

## Applier boundary

When another process embeds the Gate library, it gets the same diff set and applies it to
remote nodes. Gate holds no HAProxy client, writes no file and runs no runtime
command; the APPLIER (applier)-side recovery (queue, retries,
maps/certs/server reconciliation, reload) is its responsibility. The flags
`RuntimeUpdateHaproxy`, `StoreMapsOnDisk` and `StoreCertificateOnDisk` are
APPLIER (applier)-side decisions, threaded through
`hug/haproxy/params.Params`.

## Gate/applier contract

The payload and result fields below are generated from the Go doc comments of
`k8s/gate/haproxy/diffs` by `cmd/arch-doc-gen`; do not edit this section by hand.

<!-- BEGIN GENERATED: Gate/applier contract -->

### `HaproxyConfDiffs`

- `Created` (`structured.Structured`): Created holds the structured sections (frontends, backends, global, defaults, certs, crt-lists) to create.
- `Updated` (`structured.Structured`): Updated holds the structured sections to update.
- `Deleted` (`structured.Structured`): Deleted holds the structured sections to delete.
- `FrontendPolicyGenerations` (`map[types.NamespacedName]int64`): FrontendPolicyGenerations is the policy generation each policy configuration decision of this set was taken at.
- `Maps` (`map[MapKey]MapFileDiff`): Maps carries the changed entries of each delivered map file. It never carries the full map content: an ordinary update is proportional to what changed.
- `MergeStrategies` (`MergeStrategies`): MergeStrategies tells the applier how to merge each section kind ("override" or "append").
- `VirtualListenerNamesWithFrontendPolicy` (`[]string`): VirtualListenerNamesWithFrontendPolicy names the VirtualListeners whose outcome this set decides, echoed in the result of the attempt that carries it.
- `ReloadNeed` (`bool`): ReloadNeed asks the applier for a reload even when the configuration sections themselves are empty.

### `HaproxyConfResult`

- `Err` (`error`): Err is the attempt outcome: nil means the configuration was applied.
- `ObservedGenerationsByOwner` (`ObservedGenerationsByOwner`): ObservedGenerationsByOwner is the declaring resource -> generation the attempt carried, so status can skip a spec that moved since.
- `ObservedUIDsByOwner` (`map[ObservedOwner]types.UID`): ObservedUIDsByOwner is the declaring resource -> UID the attempt carried, so a result from a deleted and recreated resource is not applied to its replacement.
- `FrontendPolicyGenerations` (`map[types.NamespacedName]int64`): FrontendPolicyGenerations is the policy generation each policy configuration decision was taken at, echoed for status staleness checks.
- `VirtualListenerNamesWithFrontendPolicy` (`[]string`): VirtualListenerNamesWithFrontendPolicy names the VirtualListeners whose outcome this attempt decided, and the generations of the policies that selected them. A reload-only retry carries every policy-configured VirtualListener, because the reload re-checks the whole configuration.
- `AttemptID` (`uint64`): AttemptID identifies the attempt in logs only.

<!-- END GENERATED: Gate/applier contract -->

## Test synchronization

`ApplyIdleWaiter.WaitForApplyIdle(ctx)` (implemented by `AppManagerImpl`,
exposed to the in-process integration harness) waits for:

```
applyLoop.inFlight == nil && applyLoop.pending == nil && !hasPendingServerRemovals()
```

It is not a production path and not a "wait for my resource" primitive: if the
controller has not run the batch yet, the APPLIER (applier) is
idle and the call returns. Use it after a condition/`Eventually` proves the
controller observed the change,
before directly reading a file it writes. Do not use it for a set that
is designed to fail and stay failed (it never reaches idle), nor for traffic
assertions (keep `Eventually`).

## Source map

| Concern | File |
|---|---|
| Event loop, batch order | `k8s/gate/handler/monitor.go` |
| Batch: tree, diffs, send, result drain | `k8s/gate/handler/batch.go` |
| Diff payload | `k8s/gate/haproxy/diffs/diffs.go` |
| Queue, merge, retry, result emission | `hug/haproxy/applyqueue.go` |
| APPLIER (applier)                                                                             |
| Maps delivery | `hug/haproxy/maps.go` |
| Certificates / crt-lists delivery | `hug/haproxy/certificates.go` |
| Server reconciliation and pending removals | `hug/haproxy/servers.go` |
| Reload recorder | `hug/reload/reload-mgr.go` |
| Status preparation and patching | `k8s/gate/status/` |
| Apply feedback and Programmed conditions | `k8s/gate/tree/gateway_feedback.go` |
| Gateway Service port reconciliation | `k8s/gate/hugservice/hugservice.go` |
