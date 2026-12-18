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
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/haproxytech/client-native/v6/configuration"
	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/api"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/params"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/process"
	"github.com/haproxytech/haproxy-unified-gateway/hug/reload"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
)

// fakeMapsStorage records the maps directories removals and fails the ones the
// test asks for.
type fakeMapsStorage struct {
	failFor map[string]bool
	removed []string
}

func (f *fakeMapsStorage) DeleteMapsDirectoryForFrontend(frontendName string) error {
	if f.failFor[frontendName] {
		return fmt.Errorf("cannot remove the maps directory of %s", frontendName)
	}

	f.removed = append(f.removed, frontendName)

	return nil
}

func (*fakeMapsStorage) RemoveOrphanMapsDirectories([]string) error { return nil }

func (*fakeMapsStorage) MapFilePath(frontendName, fileName string) string {
	return fmt.Sprintf("/maps/%s/%s", frontendName, fileName)
}

type testManagerConfig struct {
	client                api.HAProxyClient
	process               process.Process
	logger                *slog.Logger
	mapsStorage           storage.MapsMaintenance
	certStorage           storage.CertificateMaintenance
	reload                reload.Recorder
	params                params.Params
	serverRuntime         serverRuntimeOps
	mapRuntime            mapRuntimeOps
	certRuntime           certRuntimeOps
	pendingServerRemovals map[string]map[string]struct{}
}

// newTestManager builds an applier without going through NewAppManager, for the
// method-level tests. It fills every field an apply path may touch.
func newTestManager(t *testing.T, cfg testManagerConfig) *AppManagerImpl {
	t.Helper()
	if cfg.logger == nil {
		cfg.logger = slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{}))
	}
	if cfg.process == nil {
		cfg.process = &noReloadProcess{}
	}
	if cfg.reload == nil {
		cfg.reload = reload.NewRecorder(cfg.logger)
	}
	if cfg.pendingServerRemovals == nil {
		cfg.pendingServerRemovals = map[string]map[string]struct{}{}
	}
	return &AppManagerImpl{
		client:                      cfg.client,
		process:                     cfg.process,
		logger:                      cfg.logger,
		mapsStorage:                 cfg.mapsStorage,
		certStorage:                 cfg.certStorage,
		reload:                      cfg.reload,
		params:                      cfg.params,
		serverRuntime:               cfg.serverRuntime,
		mapRuntime:                  cfg.mapRuntime,
		certRuntime:                 cfg.certRuntime,
		pendingServerRemovals:       cfg.pendingServerRemovals,
		frontendsPendingMapsRemoval: map[string]struct{}{},
	}
}

func newMapsFlushTestManager(t *testing.T, mapsStorage *fakeMapsStorage) *AppManagerImpl {
	t.Helper()
	return newTestManager(t, testManagerConfig{mapsStorage: mapsStorage})
}

// A result is advisory: a full or unread channel must never block the apply.
func TestEmitResultNeverBlocksAndDropsTheOldest(t *testing.T) {
	results := make(chan diffs.HaproxyConfResult, 1)
	manager := &AppManagerImpl{resultsCh: results}
	results <- diffs.HaproxyConfResult{AttemptID: 1}

	manager.emitResult(diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(), Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
	}, errors.New("refused"))

	got := <-results
	require.Error(t, got.Err, "the newest result replaced the stale one")
	require.Equal(t, uint64(1), got.AttemptID)

	// An unbuffered channel with no reader: the call still returns.
	manager = &AppManagerImpl{resultsCh: make(chan diffs.HaproxyConfResult)}
	manager.emitResult(diffs.HaproxyConfDiffs{}, errors.New("refused"))
}

// The result is queued while the set is still owned by the apply loop, so the
// policy fields must be copied out of the set rather than shared with it.
func TestEmitResultCopiesPolicyFieldsFromTheSet(t *testing.T) {
	results := make(chan diffs.HaproxyConfResult, 1)
	manager := &AppManagerImpl{resultsCh: results}
	policyKey := types.NamespacedName{Namespace: "default", Name: "policy"}
	set := diffs.HaproxyConfDiffs{
		Created:                                structured.NewStructuredConf(),
		Updated:                                structured.NewStructuredConf(),
		Deleted:                                structured.NewStructuredConf(),
		VirtualListenerNamesWithFrontendPolicy: []string{"http_8080"},
		FrontendPolicyGenerations:              map[types.NamespacedName]int64{policyKey: 2},
	}

	manager.emitResult(set, nil)

	set.VirtualListenerNamesWithFrontendPolicy[0] = "mutated"
	set.FrontendPolicyGenerations[policyKey] = 99

	got := <-results
	require.Equal(t, []string{"http_8080"}, got.VirtualListenerNamesWithFrontendPolicy)
	require.Equal(t, int64(2), got.FrontendPolicyGenerations[policyKey])
}

// A maps directory whose removal failed outlives the apply that carried the
// deletion. WaitForApplyIdle must not report the applier idle while it is still
// queued, or a test (or embedding) observes a half-removed frontend.
func TestWaitForApplyIdleWaitsForAPendingMapsRemoval(t *testing.T) {
	manager := newTestManager(t, testManagerConfig{})
	manager.applyLoop = newApplyLoop(appliedSections{},
		func(context.Context, diffs.HaproxyConfDiffs) error { return nil },
		func(diffs.HaproxyConfDiffs, error) {}, time.Now)

	manager.mapsRemovalMu.Lock()
	manager.frontendsPendingMapsRemoval["hug_http_31080"] = struct{}{}
	manager.mapsRemovalMu.Unlock()

	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, manager.WaitForApplyIdle(ctx), context.DeadlineExceeded,
		"the applier is not idle while a maps removal is queued")

	manager.mapsRemovalMu.Lock()
	delete(manager.frontendsPendingMapsRemoval, "hug_http_31080")
	manager.mapsRemovalMu.Unlock()
	require.NoError(t, manager.WaitForApplyIdle(t.Context()))
}

func TestFlushMapsDirectoriesRemovalKeepsFailuresQueued(t *testing.T) {
	mapsStorage := &fakeMapsStorage{failFor: map[string]bool{"hug_http_31080": true}}
	mgr := newMapsFlushTestManager(t, mapsStorage)

	// What processDelete returned for a committed configuration, merged into the
	// pending set the way applyCfgUpdates merges it.
	mgr.frontendsPendingMapsRemoval["hug_http_31080"] = struct{}{}
	mgr.frontendsPendingMapsRemoval["hug_https_31443"] = struct{}{}
	mgr.removePendingMapsDirectoriesFromFrontends()

	// The removal that failed stays queued: the diffs that carried the deletion
	// are reset once applied, so they cannot retry it.
	assert.Equal(t, []string{"hug_https_31443"}, mapsStorage.removed)
	assert.Contains(t, mgr.frontendsPendingMapsRemoval, "hug_http_31080")
	assert.NotContains(t, mgr.frontendsPendingMapsRemoval, "hug_https_31443")

	// The filesystem error is gone: the next successful commit retries it.
	mapsStorage.failFor = map[string]bool{}
	mgr.removePendingMapsDirectoriesFromFrontends()

	assert.Contains(t, mapsStorage.removed, "hug_http_31080")
	assert.Empty(t, mgr.frontendsPendingMapsRemoval)
}

// The haproxytech defaults feed the runtime server merge. If the section cannot
// be read, the servers would be added without default-server options; the
// attempt must fall back to the reload instead of reporting success.
type defaultsFailingClient struct{ api.HAProxyClient }

func (*defaultsFailingClient) APIStartTransaction() error       { return nil }
func (*defaultsFailingClient) APIFinalCommitTransaction() error { return nil }
func (*defaultsFailingClient) APIDisposeTransaction()           {}
func (*defaultsFailingClient) FrontendCreate(models.Frontend) error {
	return nil
}

func (*defaultsFailingClient) DefaultsSectionGet(string) (*models.Defaults, error) {
	return nil, errors.New("transaction gone")
}

func TestDefaultsReadFailureForcesAReload(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	reloadProcess := &reloadRecordingProcess{}
	manager := newTestManager(t, testManagerConfig{
		client: &defaultsFailingClient{}, process: reloadProcess, logger: logger,
		reload: reload.NewRecorder(logger), params: params.Params{RuntimeUpdateHaproxy: true},
	})
	changes := diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(), Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
	}
	changes.Created.Frontends["fe"] = &models.Frontend{Name: "fe"}

	require.NoError(t, manager.applyCfgUpdates(changes))
	require.Equal(t, 1, reloadProcess.reloads,
		"an unreadable defaults section must fall back to the reload")
}

// recorderClient exposes a recorder without a real HAProxy runtime.
type recorderClient struct {
	api.HAProxyClient
	rec reload.Recorder
}

func (c *recorderClient) Recorder() reload.Recorder { return c.rec }

// The manager must wire the idle hook: the pending-removal timer only wakes the
// worker, and the worker's afterIdle is what actually retries the removal.
func TestAppManagerWiresThePendingRemovalRetry(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	runtime := newFakeServerRuntime()
	runtime.put("be", "c", "10.0.0.3", 80, "ready")

	applier, err := NewAppManager(t.Context(), &sync.WaitGroup{}, AppManagerConfig{
		HaproxyCfgCh:  make(chan diffs.HaproxyConfDiffs),
		ResultsCh:     make(chan diffs.HaproxyConfResult, 1),
		Initial:       structured.NewStructuredConf(),
		HaproxyClient: &recorderClient{rec: reload.NewRecorder(logger)},
		Process:       &noReloadProcess{},
		Params:        params.Params{RuntimeUpdateHaproxy: true},
		Logger:        logger,
		ServerRuntime: runtime,
		MapRuntime:    &failingMapRuntime{},
		CertRuntime:   newFakeCertRuntime(),
	})
	require.NoError(t, err)
	manager, built := applier.(*AppManagerImpl)
	require.True(t, built, "NewAppManager returns the applier implementation")
	manager.pendingServerRemovals = map[string]map[string]struct{}{"be": {"c": {}}}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go manager.applyLoop.run(ctx)
	manager.applyLoop.wakeUp()

	require.Eventually(t, func() bool { return !manager.hasPendingServerRemovals() },
		time.Second, time.Millisecond, "the idle hook never retried the pending removal")
}

// directionFakeClient records frontend operations and returns the configured
// errors. Embedding the interface keeps the fake to the methods a test uses.
type directionFakeClient struct {
	api.HAProxyClient
	edited  []string
	created []string
	deleted []string

	editErr   error
	createErr error
	deleteErr error
}

func (c *directionFakeClient) FrontendEdit(frontend models.Frontend) error {
	c.edited = append(c.edited, frontend.Name)
	return c.editErr
}

func (c *directionFakeClient) FrontendCreate(frontend models.Frontend) error {
	c.created = append(c.created, frontend.Name)
	return c.createErr
}

func (c *directionFakeClient) FrontendDelete(name string) error {
	c.deleted = append(c.deleted, name)
	return c.deleteErr
}

func TestProcessUpdateCreatesAFrontendTheConfigDoesNotHold(t *testing.T) {
	client := &directionFakeClient{editErr: configuration.ErrObjectDoesNotExist}
	manager := &AppManagerImpl{client: client, logger: slog.New(slog.DiscardHandler)}
	updated := structured.NewStructuredConf()
	updated.Frontends["fe"] = &models.Frontend{Name: "fe"}

	require.NoError(t, manager.processUpdate(updated, diffs.MergeStrategies{}),
		"an update of a frontend absent from the committed config is applied as a create")
	require.Equal(t, []string{"fe"}, client.created)
}

func TestProcessCreateEditsAFrontendThatAlreadyExists(t *testing.T) {
	client := &directionFakeClient{createErr: configuration.ErrObjectAlreadyExists}
	manager := &AppManagerImpl{client: client, logger: slog.New(slog.DiscardHandler)}
	created := structured.NewStructuredConf()
	created.Frontends["fe"] = &models.Frontend{Name: "fe"}

	require.NoError(t, manager.processCreate(created, diffs.MergeStrategies{}),
		"a create of a frontend already in the committed config is applied as an edit")
	require.Equal(t, []string{"fe"}, client.edited)
}

func TestProcessDeleteToleratesAMissingFrontend(t *testing.T) {
	client := &directionFakeClient{deleteErr: configuration.ErrObjectDoesNotExist}
	manager := &AppManagerImpl{client: client, logger: slog.New(slog.DiscardHandler)}
	deleted := structured.NewStructuredConf()
	deleted.Frontends["fe"] = &models.Frontend{Name: "fe"}

	deletedFrontends, err := manager.processDelete(deleted)
	require.NoError(t, err, "deleting a frontend absent from the committed config is a no-op")
	require.Contains(t, deletedFrontends, "fe", "its maps directory still needs removal")
}
