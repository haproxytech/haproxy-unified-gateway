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
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/api"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/params"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/process"
	"github.com/haproxytech/haproxy-unified-gateway/hug/reload"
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
	mapsStorage storage.MapsStorage
	certStorage storage.CertificateStorage
	reload      reload.Recorder
	// serverRuntimeOverride and mapRuntimeOverride let a test provide the
	// runtime client.
	serverRuntimeOverride serverRuntimeOps
	mapRuntimeOverride    mapRuntimeOps
	wg                    *sync.WaitGroup
	logger                *slog.Logger
	haproxyCfgCh          chan diffs.HaproxyConfDiffs
	resultsCh             chan diffs.HaproxyConfResult
	applyLoop             *applyLoop
	// frontendsPendingMapsRemoval holds the frontends whose maps directory is
	// waiting to be removed. A frontend is queued when a committed configuration no
	// longer declares it, and stays queued while the removal fails: the diffs that
	// carried the deletion are reset once applied, so nothing else would retry it.
	frontendsPendingMapsRemoval map[string]struct{}
	pendingServerRemovals       map[string]map[string]struct{}
	params                      params.Params
	submissionID                atomic.Uint64
	// certMu serialises certificate runtime transactions: HAProxy accepts one at
	// a time.
	certMu sync.Mutex
	// serverMu guards pendingServerRemovals: servers the committed configuration
	// dropped whose runtime deletion was refused while connections drain.
	serverMu sync.Mutex
}

var _ AppManager = &AppManagerImpl{}

// AppManagerConfig is what the applier needs from its embedding process. The
// channels are the contract with Gate; the rest is local delivery state.
type AppManagerConfig struct {
	Initial            structured.Structured
	HaproxyClient      api.HAProxyClient
	Process            process.Process
	MapsStorage        storage.MapsStorage
	CertificateStorage storage.CertificateStorage
	HaproxyCfgCh       chan diffs.HaproxyConfDiffs
	ResultsCh          chan diffs.HaproxyConfResult
	Logger             *slog.Logger
	Params             params.Params
}

func NewAppManager(ctx context.Context, wg *sync.WaitGroup, cfg AppManagerConfig) (AppManager, error) {
	mylogger := cfg.Logger.With(logging.LogAttrCategory(logging.LogCategoryApp))

	reload.Instance().SetLogger(cfg.Logger)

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
		frontendsPendingMapsRemoval: map[string]struct{}{},
		pendingServerRemovals:       map[string]map[string]struct{}{},
	}
	manager.applyLoop = newApplyLoop(
		newAppliedSections(cfg.Initial),
		func(_ context.Context, set diffs.HaproxyConfDiffs) error {
			// Each attempt owns its reload reasons: a reason recorded by a failed
			// attempt must not make the next one reload.
			manager.reload.Reset()
			return manager.applyCfgUpdates(set)
		},
		manager.emitResult,
		time.Now,
	)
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
		SubmissionID:                           h.submissionID.Add(1),
		Err:                                    err,
		ObservedGenerationsByOwner:             set.ObservedGenerationsByOwner(),
		VirtualListenerNamesWithFrontendPolicy: set.VirtualListenerNamesWithFrontendPolicy,
		FrontendPolicyGenerations:              set.FrontendPolicyGenerations,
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
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if h.applyLoop.idle() && !h.hasPendingServerRemovals() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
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

	// -----------------
	// Write the map files before the commit: a committed configuration must never
	// reference a file that is absent.

	if err = h.applyMapsOnDisk(haproxyCfgDiffs.Maps); err != nil {
		h.logger.LogAttrs(
			context.Background(), slog.LevelError, "failed to write the map files",
			logging.LogAttrError(err),
		)
		return err
	}
	if err = h.applyCertificatesOnDisk(haproxyCfgDiffs); err != nil {
		h.logger.LogAttrs(
			context.Background(), slog.LevelError, "failed to write the certificate files",
			logging.LogAttrError(err),
		)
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
		haproxyTechDefaults, _ = h.client.DefaultsSectionGet(constants.DefaultsSectionName)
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

	h.applyPostCommitSideEffects(haproxyCfgDiffs, deletedFrontends, haproxyTechDefaults)

	// -----------------
	// Reload ?
	// ReloadNeed carries the controller's intent: a reload that was committed but
	// not applied is retried on the next cycle with an empty diff set, so the
	// flag must be honoured here as well as the reload manager's own.
	if h.reload.NeedReload() || haproxyCfgDiffs.ReloadNeed {
		if err = h.reloadIfNeeded(); err != nil {
			return err
		}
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

// applyPostCommitSideEffects runs the work that may only happen once the
// configuration is committed. The frontends the commit no longer declares lose
// their maps directory now, and only now: doing it during the delete stage would
// drop the maps of a frontend still in the applied configuration when the commit
// is rejected. A frontend the commit declares again keeps its directory.
func (h *AppManagerImpl) applyPostCommitSideEffects(
	d diffs.HaproxyConfDiffs, deletedFrontends map[string]struct{}, haproxyTechDefaults *models.Defaults,
) {
	h.cancelPendingMapsRemovalOfDeclaredFrontends(d)
	maps.Copy(h.frontendsPendingMapsRemoval, deletedFrontends)
	h.removePendingMapsDirectoriesFromFrontends()

	// The commit no longer declares these files: remove them now. A failure only
	// leaves an unreferenced file behind, which the startup sweep collects.
	if err := h.deleteCertificatesOnDisk(d); err != nil {
		h.logger.LogAttrs(
			context.Background(), slog.LevelWarn, "certificate file removal incomplete",
			logging.LogAttrError(err),
		)
	}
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

// reloadIfNeeded reloads the running process. A refused reload is recorded so
// the next attempt retries the reload alone, not the sections already in the
// file.
func (h *AppManagerImpl) reloadIfNeeded() error {
	h.logger.LogAttrs(context.Background(), slog.LevelInfo, "Haproxy reload")
	msg, err := h.process.Service("reload")
	if err != nil {
		h.logger.LogAttrs(
			context.Background(), slog.LevelError, "failed to reload Haproxy",
			slog.String("reason", msg),
			logging.LogAttrError(err),
		)
		h.reload.SetReloadFailure()
		return err
	}
	metrics.HaproxyReloadTotal.Inc()
	// The reasons have been honoured: leaving them set would make the idle hook
	// reload again on the next wake.
	h.reload.Reset()
	h.logger.LogAttrs(context.Background(), slog.LevelInfo, "Haproxy reloaded")
	return nil
}

func (h *AppManagerImpl) processCreate(created structured.Structured, mergeStategies diffs.MergeStrategies) error {
	var errors utils.Errors

	// Frontends
	for _, createdFE := range created.Frontends {
		if createdFE == nil {
			// Should not happend
			h.logger.LogAttrs(context.Background(), slog.LevelError, "nil frontend")
			continue
		}

		err := h.client.FrontendCreate(*createdFE)
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to create frontend",
				logging.LogAttrError(err),
			)
			errors.Add(err)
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
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to create backend",
				logging.LogAttrError(err),
			)
			errors.Add(err)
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
			errors.Add(err)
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
			errors.Add(err)
		}
	}

	return errors.Result()
}

// processDelete applies the deletions of the given structured configuration.
//
// It returns the frontends it deleted: their maps directory belongs to the
// caller, which removes it once the configuration is committed.
func (h *AppManagerImpl) processDelete(deletedSections structured.Structured) (map[string]struct{}, error) {
	var errors utils.Errors

	deletedFrontends := make(map[string]struct{}, len(deletedSections.Frontends))

	// Frontends
	for feName := range deletedSections.Frontends {
		err := h.client.FrontendDelete(feName)
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to delete frontend",
				logging.LogAttrError(err),
			)
			errors.Add(err)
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
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to delete backend",
				logging.LogAttrError(err),
			)
			errors.Add(err)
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
			errors.Add(err)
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
			errors.Add(err)
		}
	}

	return deletedFrontends, errors.Result()
}

// cancelPendingMapsRemovalOfDeclaredFrontends drops from the pending removal the
// frontends the committed configuration declares. Their directory was queued by a
// deletion whose removal failed, and their name is all a frontend keeps across a
// deletion and a re-creation: without this, the removal would target the files the
// cycle just wrote for the frontend HAProxy is about to serve.
func (h *AppManagerImpl) cancelPendingMapsRemovalOfDeclaredFrontends(committedSections diffs.HaproxyConfDiffs) {
	for _, sectionsOfOneDirection := range []structured.Structured{
		committedSections.Created, committedSections.Updated,
	} {
		for frontendName := range sectionsOfOneDirection.Frontends {
			delete(h.frontendsPendingMapsRemoval, frontendName)
		}
	}
}

// removePendingMapsDirectoriesFromFrontends removes the maps directory of every
// frontend whose removal is still pending -- the ones a committed configuration no
// longer declares -- and keeps the ones that fail for the next successful commit to
// retry: once the diffs are applied they are reset, so they cannot carry the
// deletion again.
func (h *AppManagerImpl) removePendingMapsDirectoriesFromFrontends() {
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
	var errors utils.Errors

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
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to edit frontend",
				logging.LogAttrError(err),
			)
			errors.Add(err)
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
		if err != nil {
			h.logger.LogAttrs(
				context.Background(), slog.LevelError, "failed to edit backend",
				logging.LogAttrError(err),
			)
			errors.Add(err)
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
			errors.Add(err)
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
			errors.Add(err)
		}
	}

	return errors.Result()
}
