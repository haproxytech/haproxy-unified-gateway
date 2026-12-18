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
	// ResultsReady is pinged when an apply result is queued. It lets the event
	// loop run a batch that carries no event so statuses are patched without
	// waiting for the sync period.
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
	treeBuilder          GateTreeBuilder
	pendingResults       []diffs.HaproxyConfResult
	config               GateTreeConfig
	statusOnce           sync.Once
	applyResultsOnce     sync.Once
	resultsMu            sync.Mutex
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

// ResultsReady is pinged when an apply result is queued. The event loop runs a
// batch on it so statuses are patched without waiting for the sync period.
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
//
// Applying each result to the tree in order keeps the latest outcome per owner
// and preserves owners only an older result named. Dispatching once matters to
// the API server: every dispatch makes the status worker read each target before
// it can decide nothing changed.
func (h *eventHandlerImpl) drainApplyResults(ctx context.Context) {
	ownercheck.Check(ownercheck.GateTree)
	h.resultsMu.Lock()
	results := h.pendingResults
	h.pendingResults = nil
	h.resultsMu.Unlock()
	if len(results) == 0 {
		return
	}

	observedOwners := make(diffs.ObservedGenerationsByOwner)
	policyTouched := false
	for _, result := range results {
		h.logger.LogAttrs(ctx, slog.LevelInfo, "[received] HUG => CONTROLLER: haproxy conf update result", slog.Any("result", result))
		gatetree := h.treeBuilder.GetTree()
		gatetree.UpdateListenerProgrammedConditions(h.logger, result.ObservedGenerationsByOwner, result.Err)
		gatetree.PrepareFrontendPolicyProgrammedConditionsAfterApply(
			result.VirtualListenerNamesWithFrontendPolicy, result.FrontendPolicyGenerations, result.Err)
		for owner, generation := range result.ObservedGenerationsByOwner {
			if previous, recorded := observedOwners[owner]; !recorded || generation > previous {
				observedOwners[owner] = generation
			}
		}
		if len(result.VirtualListenerNamesWithFrontendPolicy) > 0 {
			policyTouched = true
		}
	}

	gatetree := h.treeBuilder.GetTree()
	if policyTouched {
		h.statusUpdater.UpdateStatus(ctx, h.statusUpdater.PrepareFrontendPolicyStatusUpdate(gatetree.FrontendPolicies))
	}
	gateways, listenerSets := gatetree.RLockFeedbackView()
	updates := h.statusUpdater.PrepareFeedbackStatusUpdate(ctx,
		diffs.HaproxyConfResult{ObservedGenerationsByOwner: observedOwners}, gateways, listenerSets)
	gatetree.RUnlockFeedbackView()
	h.statusUpdater.UpdateStatus(ctx, updates)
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

	// Reconcile Hug service Ports
	h.hugServiceReconciler.ReconcilePorts(ctx, gatetree.VirtualListeners)

	// Apply the results that arrived while this batch ran. The result is only
	// status feedback; nothing above depends on it.
	h.drainApplyResults(ctx)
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
