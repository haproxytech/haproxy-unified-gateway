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
package handler

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/internal/ownercheck"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/caps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/events"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/hugservice"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/metrics"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/mgmtports"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/status"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	utilsk8s "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils-k8s"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// EventHandler handles a batch of events.
// Its builds a ClusterStore of k8s resources.
type EventHandler interface {
	// HandleEventBatch handles a batch of events.
	// EventBatch can include duplicated events.
	HandleEventBatch(ctx context.Context, batch events.EventBatch)
	// ResultsReady is pinged when an apply result is queued or a Gateway
	// Service port retry is due. It lets the event loop run a batch that
	// carries no event so statuses are patched and retries run without waiting
	// for the sync period.
	ResultsReady() <-chan struct{}
}

type GateTreeConfig struct {
	// k8sClient is a Kubernetes API client.
	K8sClient client.Client
	// k8sReader is a Kubernets API reader.
	K8sReader                  client.Reader
	CertificateStorage         storage.CertificateStorage
	MapsStorage                storage.MapsStorage
	BaseLogger                 *slog.Logger
	LogCategoryFilterHandler   *logging.CategoryFilterHandler
	ExtractGVK                 utilsk8s.ExtractGVK
	TransferHaproxyConfChannel chan diffs.HaproxyConfDiffs
	ApplyResultChannel         <-chan diffs.HaproxyConfResult
	// RegexValidator checks a map_reg pattern against the dialect the HAProxy
	// that will load the map compiles it with. nil keeps the Go-only checks.
	RegexValidator maps.RegexValidator
	// PortUnavailabilityReasons tells, per port, why no listener can be served on
	// it because the instance already holds it: the controller metrics port and the
	// HAProxy stats port. The Ingress frontend ports stay out of it, since a Gateway
	// listener may share one of those frontends.
	PortUnavailabilityReasons mgmtports.UnavailabilityReasons
	//  Namespace and name of the controller conf CRD
	ControllerConfNsName types.NamespacedName
	// ControllerName
	ControllerName string
	// IngressClass is the value of --ingress.class used to select managed Ingresses.
	IngressClass string
	// HugServiceLabelKey is the label key used to identify the HUG Kubernetes service.
	HugServiceLabelKey string
	// HugServiceLabelVal is the label value used to identify the HUG Kubernetes service.
	HugServiceLabelVal string
	// HTTPIngressFrontendPort is the listening port of the HTTP listener of the
	// synthetic Ingress gateway.
	HTTPIngressFrontendPort int
	// HTTPSIngressFrontendPort is the listening port of the HTTPS listener of the
	// synthetic Ingress gateway.
	HTTPSIngressFrontendPort int
	// EmptyIngressClass, when IngressClass is set, also selects classless Ingresses.
	EmptyIngressClass bool
	// EnableIngress turns on the Ingress and synthetic-gateway tree builders.
	EnableIngress bool
	// DisableIngressStatusUpdate turns off writing the LoadBalancer status
	// (status.loadBalancer.ingress) back onto managed Ingresses.
	DisableIngressStatusUpdate bool
	// StoreCertificatesOnDisk is a flag that indicates to the gate library to store certificates on disk
	StoreCertificateOnDisk bool
	// StoreMapsOnDisk is a flag that indicates to the gate library to store maps on disk
	StoreMapsOnDisk bool
	// RuntimeUpdateHaproxy
	RuntimeUpdateHaproxy bool
	// DisableIPv4 indicates whether IPv4 is disabled.
	DisableIPv4 bool
	// DisableIPv6 indicates whether IPv6 is disabled.
	DisableIPv6 bool
}

// appliedOwnerOutcome is the latest apply outcome drained for one declaring
// resource, kept so a listener held from Programmed for an unpublished Gateway
// Service port can be re-stamped once the port is published, without waiting
// for another apply. The generation feeds the staleness guard, and uid keeps
// an outcome from a deleted and recreated resource out of the new instance.
type appliedOwnerOutcome struct {
	err        error
	uid        types.UID
	generation int64
}

const (
	portRetryInitialDelay = 200 * time.Millisecond
	portRetryMaxDelay     = 5 * time.Second
)

// portRetryState holds the wake-up timer for retrying a failed Gateway Service
// port publication.
// portRetryState holds the retry wake-up timer and backoff. initialDelay and
// maxDelay are test overrides for the package defaults; they are set before
// the first schedule.
type portRetryState struct {
	timer        *time.Timer
	delay        time.Duration
	initialDelay time.Duration
	maxDelay     time.Duration
	mu           sync.Mutex
}

func (r *portRetryState) initial() time.Duration {
	if r.initialDelay > 0 {
		return r.initialDelay
	}
	return portRetryInitialDelay
}

func (r *portRetryState) max() time.Duration {
	if r.maxDelay > 0 {
		return r.maxDelay
	}
	return portRetryMaxDelay
}

// eventHandlerImpl implements EventHandler.
// eventHandlerImpl is responsible for:
// - Reconciling the Gateway API and Kubernetes built-in resources with the HAProxy configuration.
// - building the GateTree
type eventHandlerImpl struct {
	clusterStoreUpdater  store.ClusterStoreUpdater
	haproxyConfBuilder   haproxy.HaproxyConfMgr
	statusUpdater        status.StatusUpdater
	hugServiceReconciler *hugservice.ServiceReconciler
	logger               *slog.Logger
	resultsReady         chan struct{}
	// appliedOutcomes remembers the latest apply result per declaring resource.
	appliedOutcomes map[tree.ObservedOwner]appliedOwnerOutcome
	// portPublication holds the ports the latest reconcile of the HUG Services
	// could not confirm, with the reason reported on their listeners. It is
	// replaced, never mutated, so tree readers can use it without a copy.
	portPublication       tree.UnpublishedPorts
	pendingResults        []diffs.HaproxyConfResult
	treeBuilder           GateTreeBuilder
	config                GateTreeConfig
	portRetry             portRetryState
	portRetryWatch        sync.Once
	statusOnce            sync.Once
	applyResultsOnce      sync.Once
	resultsMu             sync.Mutex
	feedbackPending       bool
	policyFeedbackPending bool
	portRetryNeeded       bool
}

// NewEventHandlerImpl creates a new eventHandlerImpl.
func NewEventHandlerImpl(
	clusterStore *store.ClusterStore,
	gateTreeConfig GateTreeConfig,
	haproxyCfgManagerParams haproxy.HaproxyConfMgrParams,
	initialStructuredConf structured.Structured,
) EventHandler {
	clusterStoreUpdater := store.NewClusterStoreUpdaterImpl(
		clusterStore,
		gateTreeConfig.ExtractGVK,
		gateTreeConfig.BaseLogger,
	)

	gateTree := tree.NewGateTree()
	unmanagedGateTree := tree.NewGateTree()
	referencedObjects := tree.NewReferencedObjects()

	capsLogger := gateTreeConfig.BaseLogger.With(logging.LogAttrCategory(logging.LogCategoryGate))
	controllerStore := tree.ControllerStore{
		ClusterStore:      clusterStore,
		GateTree:          gateTree,
		ReferencedObjects: referencedObjects,
		UnmanagedGateTree: unmanagedGateTree,
		ExtractGVK:        gateTreeConfig.ExtractGVK,
		Logger:            capsLogger,
		InstalledGwAPIVersions: &tree.InstalledVersions{
			Versions: make(map[string]int),
		},
		CertUpdates: &tree.CertUpdates{
			Created: make(map[string]certificate.CertificateData),
			Updated: make(map[string]certificate.CertificateData),
			Deleted: make(map[string]certificate.CertificateData),
		},
		CrtListUpdates: &tree.CrtListUpdates{
			Created: make(map[string]certificate.CrtListData),
			Updated: make(map[string]certificate.CrtListData),
			Deleted: make(map[string]certificate.CrtListData),
		},
		PortBinder:                caps.Detect(context.Background(), capsLogger),
		PortUnavailabilityReasons: gateTreeConfig.PortUnavailabilityReasons,
		ControllerName:            gateTreeConfig.ControllerName,
		IngressClass:              gateTreeConfig.IngressClass,
		EmptyIngressClass:         gateTreeConfig.EmptyIngressClass,
		HTTPIngressFrontendPort:   gateTreeConfig.HTTPIngressFrontendPort,
		HTTPSIngressFrontendPort:  gateTreeConfig.HTTPSIngressFrontendPort,
	}

	treeBuilder := NewGateTreeBuilder(&controllerStore, gateTreeConfig)

	haproxyConfMgr := haproxy.NewHaproxyConfMgr(gateTreeConfig.BaseLogger, &controllerStore, initialStructuredConf,
		haproxyCfgManagerParams, gateTreeConfig.K8sClient)

	handler := &eventHandlerImpl{
		treeBuilder:          treeBuilder,
		config:               gateTreeConfig,
		clusterStoreUpdater:  clusterStoreUpdater,
		haproxyConfBuilder:   haproxyConfMgr,
		hugServiceReconciler: hugservice.New(gateTreeConfig.K8sClient, gateTreeConfig.HugServiceLabelKey, gateTreeConfig.HugServiceLabelVal, gateTreeConfig.BaseLogger),
		statusUpdater: status.NewStatusUpdater(status.NewStatusUpdaterConf(
			gateTreeConfig.K8sClient,
			gateTreeConfig.ExtractGVK,
			gateTreeConfig.ControllerName,
			gateTreeConfig.HugServiceLabelKey,
			gateTreeConfig.HugServiceLabelVal,
			gateTreeConfig.BaseLogger,
			gateTreeConfig.DisableIPv4,
			gateTreeConfig.DisableIPv6,
			gateTreeConfig.DisableIngressStatusUpdate,
		)),
		logger:       gateTreeConfig.BaseLogger.With(logging.LogAttrCategory(logging.LogCategoryBatch)),
		resultsReady: make(chan struct{}, 1),
	}

	return handler
}

// ResultsReady is pinged when an apply result is queued or a Gateway Service
// port retry is due. The event loop runs a batch on it so statuses are patched
// and retries run without waiting for the sync period.
func (h *eventHandlerImpl) ResultsReady() <-chan struct{} {
	return h.resultsReady
}

// collectApplyResults owns the receive side of the apply result channel. It
// queues results for the batch goroutine, which is the only consumer of the
// GateTree; the collector itself touches no tree state.
func (h *eventHandlerImpl) collectApplyResults(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case result := <-h.config.ApplyResultChannel:
			h.resultsMu.Lock()
			h.pendingResults = append(h.pendingResults, result)
			h.resultsMu.Unlock()
			select {
			case h.resultsReady <- struct{}{}:
			default:
			}
		}
	}
}

// drainApplyResults applies every result already queued, in arrival order, and
// dispatches one status update per kind (policy status, feedback) for the whole
// drain. It never waits: a result that arrives later is picked up by the next
// batch.
func (h *eventHandlerImpl) drainApplyResults(ctx context.Context) {
	h.applyBatchFeedback(ctx, false)
}

// applyBatchFeedback drains arrived apply results and enforces confirmed
// Service port holds on every non-early-return call. When publicationChanged
// (or a previous feedback dispatch was dropped) it also re-stamps remembered
// outcomes. Both paths share one policy and one feedback status dispatch.
//
// Applying each result to the tree in order keeps the latest outcome per owner
// and preserves owners only an older result named. Dispatching once matters to
// the API server: every dispatch makes the status worker read each target before
// it can decide nothing changed.
func (h *eventHandlerImpl) applyBatchFeedback(ctx context.Context, publicationChanged bool) {
	ownercheck.Check(ownercheck.GateTree)
	h.resultsMu.Lock()
	results := h.pendingResults
	h.pendingResults = nil
	h.resultsMu.Unlock()
	if len(results) == 0 && !publicationChanged && len(h.portPublication) == 0 && !h.policyFeedbackPending {
		return
	}

	gatetree := h.treeBuilder.GetTree()
	observedOwners := make(diffs.ObservedGenerationsByOwner)
	policyTouched := h.policyFeedbackPending
	for _, result := range results {
		h.logger.LogAttrs(ctx, slog.LevelInfo, "[received] HUG => CONTROLLER: haproxy conf update result", slog.Any("result", result))
		accepted := h.filterObservedOwners(ctx, gatetree, result)
		gatetree.UpdateListenerProgrammedConditions(h.logger, accepted, result.Err, h.portPublication, tree.ListenerFeedbackApply)
		gatetree.PrepareFrontendPolicyProgrammedConditionsAfterApply(
			result.VirtualListenerNamesWithFrontendPolicy, result.FrontendPolicyGenerations, result.Err)
		for owner, generation := range accepted {
			if !h.recordAppliedOutcome(ctx, gatetree, owner, generation, result.Err) {
				continue
			}
			if previous, recorded := observedOwners[owner]; !recorded || generation > previous {
				observedOwners[owner] = generation
			}
		}
		if len(result.VirtualListenerNamesWithFrontendPolicy) > 0 {
			policyTouched = true
		}
	}

	if publicationChanged {
		for owner, outcome := range h.appliedOutcomes {
			if _, already := observedOwners[owner]; already {
				continue
			}
			gatetree.UpdateListenerProgrammedConditions(h.logger,
				diffs.ObservedGenerationsByOwner{owner: outcome.generation}, outcome.err, h.portPublication, tree.ListenerFeedbackReplay)
			observedOwners[owner] = outcome.generation
		}
	}
	held := gatetree.ApplyConfirmedPortHolds(ctx, h.logger, h.portPublication)
	h.recordPreservedOutcomes(gatetree, held)
	for owner, generation := range held {
		if _, recorded := observedOwners[owner]; !recorded {
			observedOwners[owner] = generation
		}
	}

	if policyTouched {
		if err := h.statusUpdater.UpdateStatus(ctx, h.statusUpdater.PrepareFrontendPolicyStatusUpdate(gatetree.FrontendPolicies)); err != nil {
			h.policyFeedbackPending = true
		} else {
			h.policyFeedbackPending = false
		}
	}
	if len(observedOwners) > 0 || policyTouched {
		gateways, listenerSets := gatetree.RLockFeedbackView()
		updates := h.statusUpdater.PrepareFeedbackStatusUpdate(ctx,
			diffs.HaproxyConfResult{ObservedGenerationsByOwner: observedOwners}, gateways, listenerSets)
		gatetree.RUnlockFeedbackView()
		if err := h.statusUpdater.UpdateStatus(ctx, updates); err != nil {
			h.feedbackPending = true
		} else {
			h.feedbackPending = false
		}
	}
	h.updateRetryState(ctx)
}

func (h *eventHandlerImpl) HandleEventBatch(ctx context.Context, batch events.EventBatch) {
	ownercheck.Claim(ownercheck.GateTree)
	defer ownercheck.Release(ownercheck.GateTree)
	start := time.Now()

	h.logger.LogAttrs(
		context.Background(), slog.LevelInfo,
		"Started processing event batch",
		logging.LogAttrBatch(batch.BatchID, len(batch.Events)),
	)

	defer func() {
		duration := time.Since(start)
		metrics.EventBatchDuration.Observe(duration.Seconds())
		metrics.EventBatchSize.Observe(float64(len(batch.Events)))
		metrics.EventBatchTotal.Inc()
		h.logger.LogAttrs(
			context.Background(), slog.LevelInfo,
			"Finished processing event batch",
			logging.LogAttrBatch(batch.BatchID, len(batch.Events)),
			logging.LogAttrDuration(duration),
		)
	}()

	// Process each event in the batch
	_ = h.processBatch(batch)

	// Build the GateTree
	h.treeBuilder.buildGateTree()
	gatetree := h.treeBuilder.GetTree()
	// Enforce confirmed Service port holds before the ordinary status pass can
	// publish a preserved Programmed=True restored by a listener rebuild.
	h.enforcePortHolds(ctx, gatetree)

	// HAProxy Configuration building
	configStart := time.Now()
	err := h.haproxyConfBuilder.ComputeDiffs(ctx)
	metrics.ConfigGenerationDuration.Observe(time.Since(configStart).Seconds())
	if err != nil {
		metrics.EventBatchErrors.Inc()
		h.logger.LogAttrs(
			context.Background(), slog.LevelError,
			"error building HAProxy configuration",
			logging.LogAttrError(err),
		)
	}
	haproxyConfDiffs := h.haproxyConfBuilder.GetDiffs()
	h.recordDiffMetrics(haproxyConfDiffs)

	// -------------
	// Status updates
	// Note: status updates are performed asynchronously — they are prepared here
	// and dispatched to a background worker started by statusOnce.Do, so they
	// do not block the current reconciliation loop.
	// ---------------
	h.statusOnce.Do(func() { h.statusUpdater.Start(ctx) })
	h.applyResultsOnce.Do(func() { go h.collectApplyResults(ctx) })
	// Prepare the status updates from the Tree
	statusUpdates := h.statusUpdater.PrepareStatusUpdate(
		ctx,
		gatetree.GatewayClasses, gatetree.Gateways, gatetree.HTTPRoutes,
		gatetree.TLSRoutes, gatetree.TCPRoutes, gatetree.ListenerSets,
		gatetree.FrontendPolicies,
	)
	// Now process them
	h.statusUpdater.UpdateStatus(ctx, statusUpdates)

	// Ingress LoadBalancer status: advertise the controller addresses on managed
	// Ingresses (Ingresses have no tree node, so they are handled separately).
	if h.config.EnableIngress {
		ingressUpdates := h.statusUpdater.PrepareIngressStatusUpdate(ctx, h.ingressStatusItems())
		h.statusUpdater.UpdateStatus(ctx, ingressUpdates)
	}

	if !haproxyConfDiffs.IsConfigEmpty() || haproxyConfDiffs.ReloadNeed {
		if h.config.TransferHaproxyConfChannel != nil {
			h.logger.LogAttrs(context.Background(), slog.LevelInfo, "[sending] CONTROLLER => HUG: DIFFS")
			transferStart := time.Now()
			select {
			case h.config.TransferHaproxyConfChannel <- haproxyConfDiffs:
			case <-ctx.Done():
				h.logger.LogAttrs(context.Background(), slog.LevelInfo,
					"shutting down, discarding the computed diff set")
				return
			}
			metrics.ConfigTransferDuration.Observe(time.Since(transferStart).Seconds())
		}
	}

	// Reconcile Hug service Ports. A listener is only reported Programmed once
	// the Service backing its port carries that port, so the outcome gates the
	// feedback drained here; any apply result is status feedback only and
	// nothing above depends on it.
	h.syncServicePortsAndFeedback(ctx, gatetree)
}

// syncServicePortsAndFeedback runs the batch tail in order: reconcile the
// Service ports, drain apply results against the new publication state, and
// republish feedback when the unpublished-port map changed or a previous
// feedback status dispatch was dropped.
func (h *eventHandlerImpl) syncServicePortsAndFeedback(ctx context.Context, gatetree *tree.GateTree) {
	publicationChanged := h.reconcileServicePorts(ctx, gatetree)
	if h.feedbackPending {
		publicationChanged = true
	}
	h.applyBatchFeedback(ctx, publicationChanged)
}

// reconcileServicePorts reconciles the HUG Services against the VirtualListeners
// and records which ports could not be confirmed published. A retryable failure
// (failed publish, list failure, or a patch failure with no missing listener
// port) arms a retry that wakes the event loop; permanent failures do not. A
// change in the unpublished-port map returns true so the remembered apply
// outcomes are re-stamped and feedback republished.
func (h *eventHandlerImpl) reconcileServicePorts(ctx context.Context, gatetree *tree.GateTree) bool {
	h.pruneAppliedOutcomes(gatetree)
	publication, retryNeeded, verified := h.hugServiceReconciler.ReconcilePorts(ctx, gatetree.VirtualListeners)
	publication = retainConfirmedHolds(h.portPublication, publication, verified)
	changed := !h.portPublication.Equal(publication)
	h.portPublication = publication
	h.portRetryNeeded = retryNeeded || publication.RequiresRetry()
	h.updateRetryState(ctx)
	return changed
}

// retainConfirmedHolds keeps a previously confirmed (or permanent) port hold
// when the current reconcile could not verify the Service state, so an
// unconfirmed read cannot erase a confirmed absence and let a stale preserved
// Programmed=True come back. A verified reconcile replaces the state.
func retainConfirmedHolds(previous, current tree.UnpublishedPorts, verified bool) tree.UnpublishedPorts {
	if verified {
		return current
	}
	if len(current) == 0 {
		return previous
	}
	merged := make(tree.UnpublishedPorts, len(current))
	for name, port := range current {
		if port.Kind() == tree.UnpublishedUnconfirmed {
			if prev, ok := previous[name]; ok && prev.Kind() != tree.UnpublishedUnconfirmed {
				merged[name] = prev
				continue
			}
		}
		merged[name] = port
	}
	return merged
}

func (h *eventHandlerImpl) updateRetryState(ctx context.Context) {
	if h.portRetryNeeded || h.feedbackPending || h.policyFeedbackPending {
		h.schedulePortRetry(ctx)
		return
	}
	h.clearPortRetry()
}

// schedulePortRetry arms the retry wake-up. ctx is the EventLoop's long-lived
// context: cancelling it stops the pending timer through portRetryWatch.
func (h *eventHandlerImpl) schedulePortRetry(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	h.portRetryWatch.Do(func() { context.AfterFunc(ctx, h.clearPortRetry) })
	h.portRetry.mu.Lock()
	defer h.portRetry.mu.Unlock()
	if h.portRetry.timer != nil {
		return
	}
	delay := h.portRetry.delay
	if delay == 0 {
		delay = h.portRetry.initial()
	}
	h.portRetry.delay = min(delay*2, h.portRetry.max())
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		h.portRetry.mu.Lock()
		current := h.portRetry.timer == timer
		if current {
			h.portRetry.timer = nil
		}
		h.portRetry.mu.Unlock()
		if !current || ctx.Err() != nil {
			return
		}
		select {
		case h.resultsReady <- struct{}{}:
		default:
		}
	})
	h.portRetry.timer = timer
}

func (h *eventHandlerImpl) clearPortRetry() {
	h.portRetry.mu.Lock()
	defer h.portRetry.mu.Unlock()
	if h.portRetry.timer != nil {
		h.portRetry.timer.Stop()
		h.portRetry.timer = nil
	}
	h.portRetry.delay = 0
}

// ownerResource returns the current API object of the resource declaring an
// owner's listeners, or nil when it is absent from the tree.
func ownerResource(gatetree *tree.GateTree, owner tree.ObservedOwner) client.Object {
	switch owner.Kind {
	case tree.OwnerKindGateway:
		if gw := gatetree.Gateways[owner.Key]; gw != nil && gw.K8sResource != nil {
			return gw.K8sResource
		}
	case tree.OwnerKindListenerSet:
		if ls := gatetree.ListenerSets[owner.Key]; ls != nil && ls.K8sResource != nil {
			return ls.K8sResource
		}
	}
	return nil
}

// enforcePortHolds applies confirmed Service port holds to the freshly built
// tree before the ordinary status pass can publish a preserved Programmed=True
// restored by a listener rebuild, and remembers the preserved success for
// recovery.
func (h *eventHandlerImpl) enforcePortHolds(ctx context.Context, gatetree *tree.GateTree) {
	held := gatetree.ApplyConfirmedPortHolds(ctx, h.logger, h.portPublication)
	h.recordPreservedOutcomes(gatetree, held)
}

func (h *eventHandlerImpl) recordPreservedOutcomes(gatetree *tree.GateTree, held diffs.ObservedGenerationsByOwner) {
	for owner, generation := range held {
		if _, recorded := h.appliedOutcomes[owner]; recorded {
			continue
		}
		res := ownerResource(gatetree, owner)
		if res == nil {
			continue
		}
		if h.appliedOutcomes == nil {
			h.appliedOutcomes = make(map[tree.ObservedOwner]appliedOwnerOutcome)
		}
		h.appliedOutcomes[owner] = appliedOwnerOutcome{generation: generation, uid: res.GetUID()}
	}
}

// filterObservedOwners keeps only owners whose live resource still exists, is
// not older than the result generation, and (when the result carries a UID)
// has the same UID. This prevents an in-flight result for a deleted or
// recreated resource from stamping its replacement.
func (h *eventHandlerImpl) filterObservedOwners(ctx context.Context, gatetree *tree.GateTree, result diffs.HaproxyConfResult) diffs.ObservedGenerationsByOwner {
	accepted := make(diffs.ObservedGenerationsByOwner, len(result.ObservedGenerationsByOwner))
	for owner, generation := range result.ObservedGenerationsByOwner {
		res := ownerResource(gatetree, owner)
		if res == nil {
			h.logDroppedOutcome(ctx, owner, generation, "Dropping apply result for an owner absent from the tree", nil)
			continue
		}
		if generation > res.GetGeneration() {
			h.logDroppedOutcome(ctx, owner, generation, "Dropping apply result from an earlier resource instance", res)
			continue
		}
		if uid, ok := result.ObservedUIDsByOwner[owner]; ok && uid != res.GetUID() {
			h.logDroppedOutcome(ctx, owner, generation, "Dropping apply result from a previous resource instance", res)
			continue
		}
		accepted[owner] = generation
	}
	return accepted
}

func (h *eventHandlerImpl) logDroppedOutcome(ctx context.Context, owner tree.ObservedOwner, generation int64, msg string, res client.Object) {
	attrs := []slog.Attr{
		logging.LogAttrKey(owner.Key),
		slog.Any("ownerKind", owner.Kind),
		slog.Int64("generation", generation),
	}
	if res != nil {
		attrs = append(attrs,
			slog.Int64("resourceGeneration", res.GetGeneration()),
			slog.String("resourceUID", string(res.GetUID())),
		)
	}
	h.logger.LogAttrs(ctx, slog.LevelWarn, msg, attrs...)
}

// pruneAppliedOutcomes drops remembered outcomes whose declaring resource was
// deleted, recreated (different UID), or reset to a lower generation.
func (h *eventHandlerImpl) pruneAppliedOutcomes(gatetree *tree.GateTree) {
	for owner, outcome := range h.appliedOutcomes {
		res := ownerResource(gatetree, owner)
		if res == nil || res.GetUID() != outcome.uid || res.GetGeneration() < outcome.generation {
			delete(h.appliedOutcomes, owner)
		}
	}
}

func (h *eventHandlerImpl) recordAppliedOutcome(ctx context.Context, gatetree *tree.GateTree, owner tree.ObservedOwner, generation int64, applyErr error) bool {
	res := ownerResource(gatetree, owner)
	if res == nil {
		h.logDroppedOutcome(ctx, owner, generation, "Dropping apply outcome for an owner absent from the tree", nil)
		return false
	}
	// A result whose generation is ahead of the live resource belongs to an
	// earlier instance of the same name (its generation counter reset).
	if generation > res.GetGeneration() {
		h.logDroppedOutcome(ctx, owner, generation, "Dropping apply outcome from an earlier resource instance", res)
		return false
	}
	uid := res.GetUID()
	if existing, recorded := h.appliedOutcomes[owner]; recorded {
		if existing.uid != uid {
			delete(h.appliedOutcomes, owner)
		} else if generation < existing.generation {
			return false
		}
	}
	if h.appliedOutcomes == nil {
		h.appliedOutcomes = make(map[tree.ObservedOwner]appliedOwnerOutcome)
	}
	h.appliedOutcomes[owner] = appliedOwnerOutcome{generation: generation, err: applyErr, uid: uid}
	return true
}

// ingressStatusItems snapshots the watched Ingresses with their current
// eligibility, for the LoadBalancer status update. Ingresses are not tree nodes,
// so they are read straight from the cluster store.
func (h *eventHandlerImpl) ingressStatusItems() []status.IngressStatus {
	ingresses := h.treeBuilder.ClusterStore.Ingresses
	items := make([]status.IngressStatus, 0, len(ingresses))
	for _, ing := range ingresses {
		if ing == nil {
			continue
		}
		items = append(items, status.IngressStatus{
			Ingress:  ing,
			Eligible: h.treeBuilder.IsIngressEligible(ing),
		})
	}
	return items
}

func (h *eventHandlerImpl) processBatch(batch events.EventBatch) bool {
	ownercheck.Check(ownercheck.GateTree)
	h.clusterStoreUpdater.ResetUpdates()

	for _, e := range batch.Events {
		h.updateClusterStore(e)
	}
	return true
}

func (h *eventHandlerImpl) updateClusterStore(event any) {
	switch obj := event.(type) {
	case *events.UpsertEvent:
		gvk := h.config.ExtractGVK(obj.Resource)
		h.logger.LogAttrs(
			context.Background(), slog.LevelDebug,
			"Processing event in batch",
			logging.LogAttrEventType("upsert"),
			logging.LogAttrResource(obj.Resource, gvk),
		)
		metrics.EventsProcessed.WithLabelValues("upsert").Inc()
		h.clusterStoreUpdater.Upsert(obj.Resource)

	case *events.DeleteEvent:
		gvk := h.config.ExtractGVK(obj.Type)

		h.logger.LogAttrs(
			context.Background(), slog.LevelDebug,
			"Processing event in batch",
			logging.LogAttrEventType("delete"),
			logging.LogAttrResource(obj.Type, gvk),
		)
		metrics.EventsProcessed.WithLabelValues("delete").Inc()
		h.clusterStoreUpdater.Delete(obj.Type, obj.NamespacedName)
	}
}

func (*eventHandlerImpl) recordDiffMetrics(d diffs.HaproxyConfDiffs) {
	metrics.ConfigDiffs.WithLabelValues("created", "frontend").Add(float64(len(d.Created.Frontends)))
	metrics.ConfigDiffs.WithLabelValues("updated", "frontend").Add(float64(len(d.Updated.Frontends)))
	metrics.ConfigDiffs.WithLabelValues("deleted", "frontend").Add(float64(len(d.Deleted.Frontends)))
	metrics.ConfigDiffs.WithLabelValues("created", "backend").Add(float64(len(d.Created.Backends)))
	metrics.ConfigDiffs.WithLabelValues("updated", "backend").Add(float64(len(d.Updated.Backends)))
	metrics.ConfigDiffs.WithLabelValues("deleted", "backend").Add(float64(len(d.Deleted.Backends)))
	metrics.ConfigDiffs.WithLabelValues("created", "global").Add(float64(len(d.Created.Globals)))
	metrics.ConfigDiffs.WithLabelValues("updated", "global").Add(float64(len(d.Updated.Globals)))
	metrics.ConfigDiffs.WithLabelValues("deleted", "global").Add(float64(len(d.Deleted.Globals)))
	metrics.ConfigDiffs.WithLabelValues("created", "defaults").Add(float64(len(d.Created.Defaults)))
	metrics.ConfigDiffs.WithLabelValues("updated", "defaults").Add(float64(len(d.Updated.Defaults)))
	metrics.ConfigDiffs.WithLabelValues("deleted", "defaults").Add(float64(len(d.Deleted.Defaults)))
}
