// Copyright 2025 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
package haproxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/haproxytech/client-native/v6/configuration"
	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/api"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/params"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/process"
	"github.com/haproxytech/haproxy-unified-gateway/hug/reload"
	"github.com/haproxytech/haproxy-unified-gateway/internal/ownercheck"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/constants"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/metrics"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"
)

type AppManager interface {
	Stop()
	Run()
	HaproxyClient() api.HAProxyClient
}

// ApplyIdleWaiter is implemented by AppManager for embedders and in-process
// integration cases: it blocks until the queue is drained and no apply is in
// flight, so a test can read the files the applier writes. The controller never
// calls it.
type ApplyIdleWaiter interface {
	WaitForApplyIdle(ctx context.Context) error
}

var _ ApplyIdleWaiter = &AppManagerImpl{}

type AppManagerImpl struct {
	client      api.HAProxyClient
	process     process.Process
	ctx         context.Context
	mapsStorage storage.MapsMaintenance
	certStorage storage.CertificateMaintenance
	reload      reload.Recorder
	// Runtime clients, fixed at construction: production uses the HAProxy
	// client's runtime socket; a test injects a state machine.
	serverRuntime serverRuntimeOps
	mapRuntime    mapRuntimeOps
	certRuntime   certRuntimeOps
	wg            *sync.WaitGroup
	logger        *slog.Logger
	haproxyCfgCh  chan diffs.HaproxyConfDiffs
	resultsCh     chan diffs.HaproxyConfResult
	applyLoop     *applyLoop
	// frontendsPendingMapsRemoval holds the frontends whose maps directory is
	// waiting to be removed. A frontend is queued when a committed configuration no
	// longer declares it, and stays queued while the removal fails: the diffs that
	// carried the deletion are reset as soon as the next cycle computes, so nothing
	// else would retry it.
	frontendsPendingMapsRemoval map[string]struct{}
	pendingServerRemovals       map[string]map[string]struct{}
	params                      params.Params
	attemptID                   atomic.Uint64
	// certMu serialises certificate runtime transactions: HAProxy accepts one at
	// a time.
	certMu sync.Mutex
	// serverMu guards pendingServerRemovals: servers the committed configuration
	// dropped whose runtime deletion was refused while connections drain.
	serverMu sync.Mutex
	// mapsRemovalMu guards frontendsPendingMapsRemoval: WaitForApplyIdle reads it
	// from another goroutine while the worker mutates it.
	mapsRemovalMu sync.Mutex
}

var _ AppManager = &AppManagerImpl{}

// AppManagerConfig is what the applier needs from its embedding process. The
// channels are the contract with Gate; the rest is local delivery state.
type AppManagerConfig struct {
	Initial            structured.Structured
	HaproxyClient      api.HAProxyClient
	Process            process.Process
	MapsStorage        storage.MapsMaintenance
	CertificateStorage storage.CertificateMaintenance
	// Runtime clients, fixed at construction. Nil means the HAProxy client's
	// runtime socket; tests inject fakes.
	ServerRuntime serverRuntimeOps
	MapRuntime    mapRuntimeOps
	CertRuntime   certRuntimeOps
	HaproxyCfgCh  chan diffs.HaproxyConfDiffs
	ResultsCh     chan diffs.HaproxyConfResult
	Logger        *slog.Logger
	Params        params.Params
}

func NewAppManager(ctx context.Context, wg *sync.WaitGroup, cfg AppManagerConfig) (AppManager, error) {
	switch {
	case cfg.Logger == nil:
		return nil, errors.New("applier: nil logger")
	case cfg.HaproxyClient == nil:
		return nil, errors.New("applier: nil HAProxy client")
	case cfg.Process == nil:
		return nil, errors.New("applier: nil process")
	case cfg.HaproxyCfgCh == nil:
		return nil, errors.New("applier: nil diff channel")
	case cfg.ResultsCh == nil:
		return nil, errors.New("applier: nil result channel")
	}

	serverRuntime := cfg.ServerRuntime
	if serverRuntime == nil {
		serverRuntime = cfg.HaproxyClient.RuntimeClient()
	}
	mapRuntime := cfg.MapRuntime
	if mapRuntime == nil {
		mapRuntime = cfg.HaproxyClient.RuntimeClient()
	}
	certRuntime := cfg.CertRuntime
	if certRuntime == nil {
		certRuntime = cfg.HaproxyClient.RuntimeClient()
	}

	mylogger := cfg.Logger.With(logging.LogAttrCategory(logging.LogCategoryApp))

	manager := &AppManagerImpl{
		client:                      cfg.HaproxyClient,
		process:                     cfg.Process,
		ctx:                         ctx,
		wg:                          wg,
		logger:                      mylogger,
		params:                      cfg.Params,
		haproxyCfgCh:                cfg.HaproxyCfgCh,
		resultsCh:                   cfg.ResultsCh,
		mapsStorage:                 cfg.MapsStorage,
		certStorage:                 cfg.CertificateStorage,
		reload:                      cfg.HaproxyClient.Recorder(),
		serverRuntime:               serverRuntime,
		mapRuntime:                  mapRuntime,
		certRuntime:                 certRuntime,
		frontendsPendingMapsRemoval: map[string]struct{}{},
		pendingServerRemovals:       map[string]map[string]struct{}{},
	}
	manager.applyLoop = newApplyLoop(
		newAppliedSections(cfg.Initial),
		func(_ context.Context, set diffs.HaproxyConfDiffs) error {
			return manager.applyCfgUpdates(set)
		},
		manager.emitResult,
		time.Now,
	)
	// Each attempt owns its reload reasons: a reason recorded by a failed attempt
	// must not make the next one reload.
	manager.applyLoop.beforeAttempt = manager.reload.Reset
	manager.applyLoop.afterIdle = func() {
		if manager.hasPendingServerRemovals() {
			manager.retryPendingServerRemovals(ctx)
		}
		if manager.reload.NeedReload() {
			_ = manager.reloadIfNeeded()
		}
	}

	return manager, nil
}

// emitResult publishes one attempt's outcome. The result is advisory: a full
// channel drops the oldest result rather than blocking the apply or the
// receive loop.
func (h *AppManagerImpl) emitResult(set diffs.HaproxyConfDiffs, err error) {
	result := diffs.HaproxyConfResult{
		AttemptID:                              h.attemptID.Add(1),
		Err:                                    err,
		ObservedGenerationsByOwner:             set.ObservedGenerationsByOwner(),
		ObservedUIDsByOwner:                    set.ObservedUIDsByOwner(),
		VirtualListenerNamesWithFrontendPolicy: slices.Clone(set.VirtualListenerNamesWithFrontendPolicy),
		FrontendPolicyGenerations:              maps.Clone(set.FrontendPolicyGenerations),
	}
	select {
	case h.resultsCh <- result:
		return
	default:
	}
	select {
	case <-h.resultsCh:
	default:
	}
	select {
	case h.resultsCh <- result:
	default:
	}
}

func (h *AppManagerImpl) HaproxyClient() api.HAProxyClient {
	return h.client
}

func (h *AppManagerImpl) Stop() {
	h.process.Service("stop")
}

func (h *AppManagerImpl) WaitForApplyIdle(ctx context.Context) error {
	// The queue first, then the work the worker keeps outside it: a pending
	// server removal or maps directory still being retried is not idle.
	for {
		if err := h.applyLoop.waitForIdle(ctx); err != nil {
			return err
		}
		if !h.hasPendingServerRemovals() && !h.hasPendingMapsRemoval() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (h *AppManagerImpl) Run() {
	// Collect the maps directories the configuration loaded from disk does not
	// reference, before the controller can submit a single diff.
	h.removeOrphanMapsDirectories()

	// The receive loop only enqueues: it must never run an apply, or Gate's
	// send would block for as long as a remote apply takes.
	h.wg.Go(func() {
		for {
			select {
			case <-h.ctx.Done():
				h.logger.LogAttrs(
					context.Background(), slog.LevelInfo,
					"shutting down AppManager Run() goroutine",
				)
				return
			case haproxyCfg := <-h.haproxyCfgCh:
				h.applyLoop.enqueue(haproxyCfg)
			}
		}
	})

	// The worker owns recovery: merge, retry, suspend and promote.
	h.wg.Go(func() {
		h.applyLoop.run(h.ctx)
	})

	// A server removal refused on draining connections has no diff set of its
	// own to retry it: a quiet timer converges it without re-rendering.
	h.wg.Go(func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-h.ctx.Done():
				return
			case <-ticker.C:
				// Run on the worker: the retry reads the runtime and may ask for
				// a reload, both of which the apply path owns.
				h.applyLoop.wakeUp()
			}
		}
	})
}

func (h *AppManagerImpl) applyCfgUpdates(haproxyCfgDiffs diffs.HaproxyConfDiffs) error {
	ownercheck.Check(ownercheck.Applier)
	var err error
	var deletedFrontends map[string]struct{}
	// Process the received HaproxyConfDiffs
	h.logger.LogAttrs(context.Background(), slog.LevelDebug,
		"Starting processing HaproxyConfDiffs",
		slog.String("HaproxyConfDiffs", fmt.Sprintf("%+v", haproxyCfgDiffs.Stats())))

	if haproxyCfgDiffs.IsConfigEmpty() && !haproxyCfgDiffs.ReloadNeed {
		// Should not happen, already checked before
		return nil
	}

	// A transaction left open by an error would poison the next attempt.
	defer h.client.APIDisposeTransaction()

	if err = h.applyFilesBeforeCommit(haproxyCfgDiffs); err != nil {
		return err
	}

	// -----------------
	// Start transaction

	err = h.client.APIStartTransaction()
	if err != nil {
		h.logger.LogAttrs(
			context.Background(), slog.LevelError, "failed to start transaction",
			logging.LogAttrError(err),
		)
		return err
	}

	// BackendEdit decides whether a server-only change still needs a reload by
	// asking whether a runtime update was attempted. Mark it before the backend
	// edits run; applyServers performs the actual reconciliation after the commit.
	h.markServerRuntimeAttempts(haproxyCfgDiffs)

	if err = h.processCreate(haproxyCfgDiffs.Created, haproxyCfgDiffs.MergeStrategies); err != nil {
		return err
	}
	if err = h.processUpdate(haproxyCfgDiffs.Updated, haproxyCfgDiffs.MergeStrategies); err != nil {
		return err
	}
	if deletedFrontends, err = h.processDelete(haproxyCfgDiffs.Deleted); err != nil {
		return err
	}

	// The runtime merge needs the haproxytech default-server. Read it from the
	// still-open transaction: after the commit it is gone.
	var haproxyTechDefaults *models.Defaults
	if h.params.RuntimeUpdateHaproxy {
		var defaultsErr error
		haproxyTechDefaults, defaultsErr = h.client.DefaultsSectionGet(constants.DefaultsSectionName)
		if defaultsErr != nil {
			h.logger.LogAttrs(context.Background(), slog.LevelError,
				"failed to read the defaults section for the runtime server merge",
				logging.LogAttrError(defaultsErr))
			h.reload.SetReload("defaults section read failed before runtime server update")
		}
	}

	// -----------------
	// Commit transaction

	err = h.client.APIFinalCommitTransaction()
	if err != nil {
		h.logger.LogAttrs(
			context.Background(), slog.LevelError, "failed to commit transaction",
			logging.LogAttrError(err),
		)
		return err
	}

	h.cleanupCommittedState(haproxyCfgDiffs, deletedFrontends)

	return h.settleCommittedSet(haproxyCfgDiffs, haproxyTechDefaults)
}

// settleCommittedSet makes the committed configuration live.
//
// The reload comes before the runtime pushes because it loads the committed file
// and the map and certificate files written before the commit: the pushes would
// only repeat that work. Doing them first also puts the runtime socket between
// the commit and the reload, and a socket that stops answering (client-native's
// read loop returns an empty result when its 30s deadline expires) delays the
// configuration the data plane is waiting for.
func (h *AppManagerImpl) settleCommittedSet(
	d diffs.HaproxyConfDiffs, haproxyTechDefaults *models.Defaults,
) error {
	// ReloadNeed carries an embedder's reload intent for this set. The applier's
	// own reasons live in its recorder; a failed reload fails the attempt, and
	// the replay converges through the API client's create-as-edit and
	// absent-delete tolerance.
	if h.reload.NeedReload() || d.ReloadNeed {
		return h.reloadIfNeeded()
	}

	h.applyRuntimeSideEffects(d, haproxyTechDefaults)

	// A runtime push may have forced the reload: the committed file is then the
	// only repair left for the process.
	if h.reload.NeedReload() {
		return h.reloadIfNeeded()
	}

	return nil
}

// markServerRuntimeAttempts tells BackendEdit that the server sets are applied
// through the runtime, so a server-only change does not force a reload by
// itself. applyServers performs the reconciliation after the commit.
func (h *AppManagerImpl) markServerRuntimeAttempts(d diffs.HaproxyConfDiffs) {
	if !h.params.RuntimeUpdateHaproxy {
		return
	}
	for name := range d.Created.Backends {
		h.reload.AttemptDynamicServerStateUpdate("backend %s", name)
	}
	for name := range d.Updated.Backends {
		h.reload.AttemptDynamicServerStateUpdate("backend %s", name)
	}
}

// cleanupCommittedState runs the disk work that may only happen once the
// configuration is committed. The frontends the commit no longer declares lose
// their maps directory now, and only now: doing it during the delete stage would
// drop the maps of a frontend still in the applied configuration when the commit
// is rejected. A frontend the commit declares again keeps its directory.
func (h *AppManagerImpl) cleanupCommittedState(
	d diffs.HaproxyConfDiffs, deletedFrontends map[string]struct{},
) {
	h.queueDeletedFrontendsMapsRemoval(d, deletedFrontends)
	h.removePendingMapsDirectoriesFromFrontends()

	// The commit no longer declares these files: remove them now. A failure only
	// leaves an unreferenced certificate file behind; unlike maps, no startup
	// sweep collects certificates, so it stays until removed by hand.
	if err := h.deleteCertificatesOnDisk(d); err != nil {
		h.logger.LogAttrs(
			context.Background(), slog.LevelWarn, "certificate file removal incomplete",
			logging.LogAttrError(err),
		)
	}
}

// applyRuntimeSideEffects converges the running process without a reload. It only
// runs when the committed set does not already need one: a reload is what applies
// the files this function would otherwise push.
func (h *AppManagerImpl) applyRuntimeSideEffects(
	d diffs.HaproxyConfDiffs, haproxyTechDefaults *models.Defaults,
) {
	ownercheck.Check(ownercheck.Applier)
	if err := h.applyCertificatesToRuntime(d); err != nil {
		h.logger.LogAttrs(
			context.Background(), slog.LevelWarn, "certificate runtime update incomplete",
			logging.LogAttrError(err),
		)
	}

	// Converge the running process's servers with the desired sets the commit
	// wrote. A socket failure only forces the reload.
	if err := h.applyServers(h.ctx, d, haproxyTechDefaults); err != nil {
		h.logger.LogAttrs(
			context.Background(), slog.LevelWarn, "server runtime update incomplete",
			logging.LogAttrError(err),
		)
	}

	// Push the map entries now that the configuration is committed. The file on
	// disk is the source of truth: a failed push only forces the reload.
	if err := h.syncMapsToRuntime(d.Maps); err != nil {
		h.reload.SetReload("runtime map update failed")
		h.logger.LogAttrs(
			context.Background(), slog.LevelWarn, "runtime map update failed, reloading",
			logging.LogAttrError(err),
		)
	}
}

// reloadIfNeeded reloads the running process. A refused reload returns an error,
// so the attempt is retried; the replay of its set converges because the API
// client edits a section it already created and tolerates an absent deletion.
func (h *AppManagerImpl) reloadIfNeeded() error {
	ownercheck.Check(ownercheck.Applier)
	h.logger.LogAttrs(context.Background(), slog.LevelInfo, "Haproxy reload")
	msg, err := h.process.Service("reload")
	if err != nil {
		h.logger.LogAttrs(
			context.Background(), slog.LevelError, "failed to reload Haproxy",
			slog.String("reason", msg),
			logging.LogAttrError(err),
		)
		return err
	}
	metrics.HaproxyReloadTotal.Inc()
	// The reasons have been honoured: leaving them set would make the idle hook
	// reload again on the next wake.
	h.reload.Reset()
	h.logger.LogAttrs(context.Background(), slog.LevelInfo, "Haproxy reloaded")
	return nil
}

// applyFilesBeforeCommit writes the map and certificate files the commit is
// about to reference: a committed configuration must never name an absent file.
func (h *AppManagerImpl) applyFilesBeforeCommit(d diffs.HaproxyConfDiffs) error {
	if err := h.applyMapsOnDisk(d.Maps); err != nil {
		h.logger.LogAttrs(
			context.Background(), slog.LevelError, "failed to write the map files",
			logging.LogAttrError(err),
		)
		return err
	}
	if err := h.applyCertificatesOnDisk(d); err != nil {
		h.logger.LogAttrs(
			context.Background(), slog.LevelError, "failed to write the certificate files",
			logging.LogAttrError(err),
		)
		return err
	}
	return nil
}

func (h *AppManagerImpl) processCreate(created structured.Structured, mergeStategies diffs.MergeStrategies) error {
	var errs utils.Errors

	// Frontends
	for _, createdFE := range created.Frontends {
		if createdFE == nil {
			// Should not happend
			h.logger.LogAttrs(context.Background(), slog.LevelError, "nil frontend")
			continue
		}

		err := h.client.FrontendCreate(*createdFE)
		// The queue resolves a set's direction against the last committed
		// configuration, which can lag the set being retried. Create-as-edit keeps
		// the attempt converging instead of looping on a section that already
		// exists.
		if errors.Is(err, configuration.ErrObjectAlreadyExists) {
			err = h.client.FrontendEdit(*createdFE)
		}
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to create frontend",
				logging.LogAttrError(err),
			)
			errs.Add(err)
			continue
		}
	}

	// Backends
	for _, createdBE := range created.Backends {
		if createdBE == nil {
			// Should not happend
			h.logger.LogAttrs(context.Background(), slog.LevelError, "nil backend")
			continue
		}

		err := h.client.BackendCreate(*createdBE)
		if errors.Is(err, configuration.ErrObjectAlreadyExists) {
			err = h.client.BackendEdit(*createdBE)
		}
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to create backend",
				logging.LogAttrError(err),
			)
			errs.Add(err)
			continue
		}
	}

	// Global
	for _, global := range created.Globals {
		err := h.client.GlobalEdit(global, mergeStategies.Global)
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to edit global",
				logging.LogAttrError(err),
			)
			errs.Add(err)
		}
	}

	// Defaults
	for _, defaults := range created.Defaults {
		err := h.client.DefaultsSectionEdit(defaults, mergeStategies.Defaults)
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to edit defaults section",
				logging.LogAttrError(err),
			)
			errs.Add(err)
		}
	}

	return errs.Result()
}

// processDelete applies the deletions of the given structured configuration.
//
// It returns the frontends it deleted: their maps directory belongs to the
// caller, which removes it once the configuration is committed.
func (h *AppManagerImpl) processDelete(deletedSections structured.Structured) (map[string]struct{}, error) {
	var errs utils.Errors

	deletedFrontends := make(map[string]struct{}, len(deletedSections.Frontends))

	// Frontends
	for feName := range deletedSections.Frontends {
		err := h.client.FrontendDelete(feName)
		// A deletion of a section the committed configuration does not hold is a
		// no-op. Its maps directory still needs removal, so record it.
		if errors.Is(err, configuration.ErrObjectDoesNotExist) {
			deletedFrontends[feName] = struct{}{}
			continue
		}
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to delete frontend",
				logging.LogAttrError(err),
			)
			errs.Add(err)
			continue
		}
		// The maps directory is removed by the caller, once the configuration is
		// committed: until then the frontend is still declared by the applied
		// configuration, which references its maps.
		deletedFrontends[feName] = struct{}{}
	}

	// Backends
	for beName := range deletedSections.Backends {
		err := h.client.BackendDelete(beName)
		if errors.Is(err, configuration.ErrObjectDoesNotExist) {
			continue
		}
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to delete backend",
				logging.LogAttrError(err),
			)
			errs.Add(err)
			continue
		}
	}

	// Global
	for range deletedSections.Globals {
		err := h.client.GlobalEdit(nil, "")
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to reset global to default value",
				logging.LogAttrError(err),
			)
			errs.Add(err)
		}
	}

	// Defaults
	for range deletedSections.Defaults {
		err := h.client.DefaultsSectionEdit(nil, "")
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to reset defaults to default value",
				logging.LogAttrError(err),
			)
			errs.Add(err)
		}
	}

	return deletedFrontends, errs.Result()
}

// queueDeletedFrontendsMapsRemoval records the frontends the committed
// configuration no longer declares, dropping the ones it declares again. Their
// directory was queued by a deletion whose removal failed, and their name is all
// a frontend keeps across a deletion and a re-creation: without the cancellation,
// the removal would target the files the cycle just wrote for the frontend
// HAProxy is about to serve.
func (h *AppManagerImpl) queueDeletedFrontendsMapsRemoval(committedSections diffs.HaproxyConfDiffs, deletedFrontends map[string]struct{}) {
	h.mapsRemovalMu.Lock()
	defer h.mapsRemovalMu.Unlock()
	for _, sectionsOfOneDirection := range []structured.Structured{
		committedSections.Created, committedSections.Updated,
	} {
		for frontendName := range sectionsOfOneDirection.Frontends {
			delete(h.frontendsPendingMapsRemoval, frontendName)
		}
	}
	maps.Copy(h.frontendsPendingMapsRemoval, deletedFrontends)
}

// hasPendingMapsRemoval reports whether a deleted frontend's maps directory still
// waits for its removal.
func (h *AppManagerImpl) hasPendingMapsRemoval() bool {
	h.mapsRemovalMu.Lock()
	defer h.mapsRemovalMu.Unlock()
	return len(h.frontendsPendingMapsRemoval) > 0
}

// removePendingMapsDirectoriesFromFrontends removes the maps directory of every
// frontend whose removal is still pending -- the ones a committed configuration no
// longer declares -- and keeps the ones that fail for the next successful commit to
// retry: once the diffs are applied they are reset, so they cannot carry the
// deletion again.
func (h *AppManagerImpl) removePendingMapsDirectoriesFromFrontends() {
	ownercheck.Check(ownercheck.Applier)
	h.mapsRemovalMu.Lock()
	defer h.mapsRemovalMu.Unlock()
	for frontendName := range h.frontendsPendingMapsRemoval {
		if err := h.mapsStorage.DeleteMapsDirectoryForFrontend(frontendName); err != nil {
			h.logger.LogAttrs(context.Background(), slog.LevelWarn,
				"failed to remove the maps directory of a deleted frontend, the removal is retried after the next successful configuration apply",
				slog.String("frontend", frontendName),
				logging.LogAttrError(err),
			)
			continue
		}

		delete(h.frontendsPendingMapsRemoval, frontendName)
	}
}

// removeOrphanMapsDirectories removes the maps directories of the frontends the
// configuration loaded from disk does not reference. It collects the orphans left
// by a frontend removal that did not complete before the previous stop: a crash
// between the commit and the removal, or a filesystem error that was never
// retried.
//
// It runs once, at startup, before any transaction can change the file: that
// configuration is the one HAProxy is started with, so a directory it does not
// reference is unreachable by the process serving traffic. A frontend the
// controller declares later is written its map files again during the cycle that
// introduces it, before the reload that makes HAProxy read them.
//
// Removing them after the first applied configuration instead, as a way to wait
// for a state the resources own, would miss the case this is meant for: a
// controller restarted on a cluster that did not change receives no diff at all,
// so no apply runs and the orphans stay for good.
func (h *AppManagerImpl) removeOrphanMapsDirectories() {
	frontends, err := h.client.FrontendsGet()
	if err != nil {
		h.logger.LogAttrs(context.Background(), slog.LevelWarn,
			"cannot list the frontends of the applied configuration, orphan maps directories removal skipped",
			logging.LogAttrError(err),
		)
		return
	}

	// The frontends the configuration on disk declares: what the removal has to
	// keep. A frontend that no cluster resource declares any more is part of them,
	// because HAProxy is started with that configuration and still reads its map
	// files; the deletion of the frontend removes them once it is committed.
	configuredFrontends := make([]string, 0, len(frontends))
	for _, frontend := range frontends {
		if frontend == nil {
			continue
		}
		configuredFrontends = append(configuredFrontends, frontend.Name)
	}

	if err = h.mapsStorage.RemoveOrphanMapsDirectories(configuredFrontends); err != nil {
		h.logger.LogAttrs(context.Background(), slog.LevelWarn,
			"orphan maps directories removal incomplete",
			logging.LogAttrError(err),
		)
	}
}

func (h *AppManagerImpl) processUpdate(updated structured.Structured, mergeStrategies diffs.MergeStrategies) error {
	var errs utils.Errors

	// Frontends
	for _, updatedFE := range updated.Frontends {
		if updatedFE == nil {
			// Should not happend
			h.logger.LogAttrs(context.Background(), slog.LevelError, "nil frontend")
			continue
		}
		// TODO: need to check if only the Metadata has changed
		// If so, no need to reload

		err := h.client.FrontendEdit(*updatedFE)
		// The committed configuration can lag the set's resolved direction: the
		// section it carries as an update may not exist yet. Edit-as-create keeps
		// the attempt converging.
		if errors.Is(err, configuration.ErrObjectDoesNotExist) {
			err = h.client.FrontendCreate(*updatedFE)
		}
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to edit frontend",
				logging.LogAttrError(err),
			)
			errs.Add(err)
			continue
		}
	}

	// Backends
	for _, updatedBE := range updated.Backends {
		if updatedBE == nil {
			// Should not happend
			h.logger.LogAttrs(context.Background(), slog.LevelError, "nil backend")
			continue
		}
		// TODO: need to check if only the Metadata has changed
		// If so, no need to reload

		err := h.client.BackendEdit(*updatedBE)
		if errors.Is(err, configuration.ErrObjectDoesNotExist) {
			err = h.client.BackendCreate(*updatedBE)
		}
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to edit backend",
				logging.LogAttrError(err),
			)
			errs.Add(err)
			continue
		}
	}

	// Global
	for _, global := range updated.Globals {
		err := h.client.GlobalEdit(global, mergeStrategies.Global)
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to edit global",
				logging.LogAttrError(err),
			)
			errs.Add(err)
		}
	}

	// Defaults
	for _, defaults := range updated.Defaults {
		err := h.client.DefaultsSectionEdit(defaults, mergeStrategies.Defaults)
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to edit defaults section",
				logging.LogAttrError(err),
			)
			errs.Add(err)
		}
	}

	return errs.Result()
}
