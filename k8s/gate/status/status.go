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
package status

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"

	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	objtypes "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/object-types"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"
	utilsk8s "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils-k8s"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

const (
	updateStatusChanSize = 50
)

// PreparedStatusUpdates holds status write operations prepared from a tree
// snapshot. It is produced synchronously by PrepareStatusUpdate and consumed
// asynchronously by UpdateStatus.
type PreparedStatusUpdates []func(context.Context)

type StatusUpdater interface {
	// Start launches the background goroutine that processes status writes.
	// It must be called once before UpdateStatus.
	Start(ctx context.Context)
	// PrepareStatusUpdate must be called synchronously in the batch loop while
	// the tree is still valid. It snapshots all relevant state from the tree
	// nodes into self-contained write operations and returns them, including the
	// FrontendPolicy reports the cycle's policy resolution concluded.
	PrepareStatusUpdate(ctx context.Context,
		gatewayClasses map[types.NamespacedName]*tree.GatewayClass,
		gateways map[types.NamespacedName]*tree.Gateway,
		httpRoutes map[types.NamespacedName]*tree.HTTPRoute,
		tlsRoutes map[types.NamespacedName]*tree.TLSRoute,
		tcpRoutes map[types.NamespacedName]*tree.TCPRoute,
		listenerSets map[types.NamespacedName]*tree.ListenerSet,
		frontendPolicies map[types.NamespacedName]*v3.FrontendPolicy) PreparedStatusUpdates
	// UpdateStatus dispatches a previously prepared batch of writes to the
	// background goroutine. Any stale pending batch is replaced by the new one.
	// It returns ErrStatusQueueFull when the queue is full and ctx.Err() when
	// the context is done.
	UpdateStatus(ctx context.Context, updates PreparedStatusUpdates) error
	// PrepareFeedbackStatusUpdate builds status updates for the Programmed conditions of the
	// listeners the apply reported (already updated by UpdateListenerProgrammedConditions
	// or ApplyConfirmedPortHolds):
	// the Gateway's own listeners on the Gateway, the entries on their ListenerSet. Only the
	// resources present in result.ObservedGenerationsByOwner are updated.
	PrepareFeedbackStatusUpdate(
		ctx context.Context,
		result diffs.HaproxyConfResult,
		gateways map[types.NamespacedName]*tree.Gateway,
		listenerSets map[types.NamespacedName]*tree.ListenerSet,
	) PreparedStatusUpdates
	// PrepareIngressStatusUpdate builds status writes that set each eligible
	// Ingress's status.loadBalancer.ingress to the controller addresses, and
	// clears it for ineligible ones. It is a no-op when Ingress status updates
	// are disabled.
	PrepareIngressStatusUpdate(ctx context.Context, ingresses []IngressStatus) PreparedStatusUpdates
	PrepareFrontendPolicyStatusUpdate(frontendPolicies map[types.NamespacedName]*v3.FrontendPolicy) PreparedStatusUpdates
}

type StatusUpdaterConf struct {
	logger                     *slog.Logger
	client                     client.Client
	extractGVK                 utilsk8s.ExtractGVK
	controllerName             string
	hugServiceLabelKey         string
	hugServiceLabelVal         string
	disableIPv4                bool
	disableIPv6                bool
	disableIngressStatusUpdate bool
}

type StatusUpdaterImpl struct {
	updates chan PreparedStatusUpdates
	// failedWrites remembers the objects whose last status write failed, keyed by
	// kind and namespaced name. Preparation is not skipped for them while the
	// write is outstanding: an unchanged object is otherwise left alone, and the
	// failed value would never be retried.
	failedWrites sync.Map
	config       StatusUpdaterConf
}

// statusWriteKey identifies one object's status across kinds: a route and a
// Gateway may share a namespace and name.
type statusWriteKey struct {
	Kind string
	types.NamespacedName
}

func NewStatusUpdater(cfg StatusUpdaterConf) StatusUpdater {
	cfg.logger = cfg.logger.With(logging.LogAttrCategory(logging.LogCategoryStatus))
	return &StatusUpdaterImpl{
		config:  cfg,
		updates: make(chan PreparedStatusUpdates, updateStatusChanSize),
	}
}

func NewStatusUpdaterConf(
	k8sClient client.Client,
	extractGVK utilsk8s.ExtractGVK,
	controllerName string,
	hugServiceLabelKey string,
	hugServiceLabelVal string,
	logger *slog.Logger,
	disableIPv4 bool,
	disableIPv6 bool,
	disableIngressStatusUpdate bool,
) StatusUpdaterConf {
	return StatusUpdaterConf{
		logger:                     logger,
		extractGVK:                 extractGVK,
		client:                     k8sClient,
		controllerName:             controllerName,
		hugServiceLabelKey:         hugServiceLabelKey,
		hugServiceLabelVal:         hugServiceLabelVal,
		disableIPv4:                disableIPv4,
		disableIPv6:                disableIPv6,
		disableIngressStatusUpdate: disableIngressStatusUpdate,
	}
}

var _ StatusUpdater = &StatusUpdaterImpl{}

// Start launches a background goroutine that drains the updates channel and
// executes each write using the provided context for its lifetime.
func (s *StatusUpdaterImpl) Start(ctx context.Context) {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case writes, ok := <-s.updates:
				if !ok {
					return
				}
				for _, write := range writes {
					write(ctx)
				}
			}
		}
	}()
}

// PrepareStatusUpdate must be called synchronously in the batch loop while the
// tree is still valid. It snapshots all relevant state from the tree nodes into
// self-contained write operations and returns them as a PreparedStatusUpdates
// batch ready to be dispatched via UpdateStatus.
//
// frontendPolicies carries what the cycle's policy resolution
// concluded, which is not a tree node: a FrontendPolicy reports per rule, and the
// map also holds the policies whose acceptance must be cleared. It is prepared
// here so the cycle has one entry point for every status it publishes; the
// post-apply feedback calls PrepareFrontendPolicyStatusUpdate on its own, for the
// Programmed result only.
func (s *StatusUpdaterImpl) PrepareStatusUpdate(ctx context.Context,
	gatewayClasses map[types.NamespacedName]*tree.GatewayClass,
	gateways map[types.NamespacedName]*tree.Gateway,
	httpRoutes map[types.NamespacedName]*tree.HTTPRoute,
	tlsRoutes map[types.NamespacedName]*tree.TLSRoute,
	tcpRoutes map[types.NamespacedName]*tree.TCPRoute,
	listenerSets map[types.NamespacedName]*tree.ListenerSet,
	frontendPolicies map[types.NamespacedName]*v3.FrontendPolicy,
) PreparedStatusUpdates {
	var writes PreparedStatusUpdates
	writes = append(writes, s.prepareGatewayClassUpdates(gatewayClasses)...)
	writes = append(writes, s.prepareGatewayUpdates(ctx, gateways)...)
	writes = append(writes, s.prepareListenerSetUpdates(ctx, listenerSets)...)
	writes = append(writes, s.prepareHTTPRouteUpdates(httpRoutes)...)
	writes = append(writes, s.prepareTLSRouteUpdates(tlsRoutes)...)
	writes = append(writes, s.prepareTCPRouteUpdates(tcpRoutes)...)
	writes = append(writes, s.PrepareFrontendPolicyStatusUpdate(frontendPolicies)...)
	return writes
}

func (s *StatusUpdaterImpl) prepareGatewayClassUpdates(gatewayClasses map[types.NamespacedName]*tree.GatewayClass) PreparedStatusUpdates {
	var writes PreparedStatusUpdates
	for gwcKey, gwc := range gatewayClasses {
		if gwc.TreeStatus.Status == store.StatusDeleted {
			continue
		}
		// An unchanged object is skipped unless its last write is still owed.
		if gwc.TreeStatus.Status == "" && !s.statusWriteFailed("GatewayClass", gwcKey) {
			continue
		}
		if !gwc.Managed {
			continue
		}
		s.config.logger.LogAttrs(
			context.Background(), slog.LevelDebug,
			"Preparing status update",
			logging.LogAttrResource(gwc.K8sResource, s.config.extractGVK(gwc.K8sResource)),
		)
		params := StatusUpdateParams[*gatewayv1.GatewayClass]{
			Object:        objtypes.ObjectTypeGatewayClass,
			NsName:        types.NamespacedName{Name: gwc.K8sResource.Name, Namespace: gwc.K8sResource.Namespace},
			StatusPatcher: newGatewayClassStatusPatcher(gwc, s.config.logger),
			Getter:        s.config.client,
			StatusUpdater: s.config.client.Status(),
			Logger:        s.config.logger,
			extractGVK:    s.config.extractGVK,
		}
		writes = append(writes, func(ctx context.Context) {
			s.writeGatewayClassStatus(ctx, params)
		})
	}
	return writes
}

func (s *StatusUpdaterImpl) prepareGatewayUpdates(ctx context.Context, gateways map[types.NamespacedName]*tree.Gateway) PreparedStatusUpdates {
	controllerAddresses := s.fetchControllerAddresses(ctx)
	var writes PreparedStatusUpdates
	for _, gw := range gateways {
		if gw.TreeStatus.Status == store.StatusDeleted {
			continue
		}
		// The synthetic ingress gateway is controller-owned and has no API object,
		// so there is no cluster resource to patch a status on.
		if gw.GatewayForIngress {
			continue
		}
		gwKey := types.NamespacedName{Name: gw.K8sResource.Name, Namespace: gw.K8sResource.Namespace}
		// An unchanged Gateway is skipped on purpose: rewriting it costs a read and a
		// comparison for a status that did not move. Its attachedListenerSets count is
		// the exception, and it is a claim of another kind: it counts the ListenerSets
		// attached to the Gateway, so it moves when one of them changes while the
		// Gateway itself receives no event -- and nothing else would ever republish it,
		// leaving a count that describes a past cycle on the resource for good.
		// A write that failed is not skipped either: the published status may still
		// carry the value this write was meant to replace, and no later event would
		// bring the Gateway back through this pass.
		if gw.TreeStatus.Status == "" && listenerSetCountIsPublished(gw) && !s.statusWriteFailed("Gateway", gwKey) {
			continue
		}
		s.config.logger.LogAttrs(
			context.Background(), slog.LevelDebug,
			"Preparing status update",
			logging.LogAttrResource(gw.K8sResource, s.config.extractGVK(gw.K8sResource)),
		)
		var gwAddresses []gatewayv1.GatewayStatusAddress
		if gw.Valid {
			gwAddresses = controllerAddresses
		}

		s.config.logger.LogAttrs(ctx, slog.LevelDebug, "[PREPARE] Gateway Status update",
			logging.LogAttrResource(gw.K8sResource, s.config.extractGVK(gw.K8sResource)))

		for _, lc := range gw.Listeners {
			s.config.logger.LogAttrs(ctx, slog.LevelDebug, "[PREPARE] conditions",
				slog.Any("listener", lc.Name()),
				slog.Any("conditions", lc.Conditions))
		}

		params := StatusUpdateParams[*gatewayv1.Gateway]{
			Object:        objtypes.ObjectTypeGateway,
			NsName:        gwKey,
			StatusPatcher: newGatewayStatusPatcher(gw, gwAddresses, s.config.extractGVK, s.config.logger),
			Getter:        s.config.client,
			StatusUpdater: s.config.client.Status(),
			Logger:        s.config.logger,
			extractGVK:    s.config.extractGVK,
		}
		writes = append(writes, func(ctx context.Context) {
			s.writeGatewayStatus(ctx, params)
		})
	}
	return writes
}

// statusWriteFailed reports whether the last status write for this object kind
// failed and still needs a retry.
func (s *StatusUpdaterImpl) statusWriteFailed(kind string, key types.NamespacedName) bool {
	_, failed := s.failedWrites.Load(statusWriteKey{Kind: kind, NamespacedName: key})
	return failed
}

// noteStatusWrite records the outcome of one object's status write: a failure
// is retried by the next preparation pass, a success clears the retry.
func (s *StatusUpdaterImpl) noteStatusWrite(object client.Object, key types.NamespacedName, err error) {
	writeKey := statusWriteKey{Kind: s.config.extractGVK(object).Kind, NamespacedName: key}
	if err != nil {
		s.failedWrites.Store(writeKey, struct{}{})
		return
	}
	s.failedWrites.Delete(writeKey)
}

func (s *StatusUpdaterImpl) prepareListenerSetUpdates(ctx context.Context, listenerSets map[types.NamespacedName]*tree.ListenerSet) PreparedStatusUpdates {
	var writes PreparedStatusUpdates
	// Every ListenerSet of the tree, not only those this batch received an event
	// for: a status is a conclusion about the whole tree, and the verdict pass has
	// already recomputed it for all of them. The write itself is skipped by
	// StatusEqual when nothing moved, which is cheaper than deciding here which
	// events could have changed a conclusion.
	for _, ls := range listenerSets {
		if ls == nil || ls.K8sResource == nil || ls.TreeStatus.Status == store.StatusDeleted {
			continue
		}
		// The attachment names a resource of another controller, or none of ours:
		// nothing is contributed and nothing is said. Publishing the empty
		// conditions the silent cases leave behind would clear a status that is not
		// ours to comment on.
		if !ls.IsAttachmentReported() {
			continue
		}

		nsName := types.NamespacedName{Name: ls.K8sResource.Name, Namespace: ls.K8sResource.Namespace}
		params := StatusUpdateParams[*gatewayv1.ListenerSet]{
			Object:        objtypes.ObjectTypeListenerSet,
			NsName:        nsName,
			StatusPatcher: newListenerSetStatusPatcher(ls, s.config.extractGVK, s.config.logger),
			Getter:        s.config.client,
			StatusUpdater: s.config.client.Status(),
			Logger:        s.config.logger,
			extractGVK:    s.config.extractGVK,
		}
		s.config.logger.LogAttrs(ctx, slog.LevelDebug, "[PREPARE] ListenerSet Status update",
			logging.LogAttrKeyGVK(nsName, s.config.extractGVK(objtypes.ObjectTypeListenerSet)))

		writes = append(writes, func(ctx context.Context) {
			s.writeListenerSetStatus(ctx, params)
		})
	}
	return writes
}

// listenerSetCountIsPublished reports whether the Gateway's published status already
// carries the count its tree node holds.
//
// The comparison is against the resource the tree was built from, which is the last
// version this controller read: no extra read is needed to decide whether the count is
// worth republishing. An absent field is not the same claim as a zero count, so it is
// republished too -- attachedListenerSetsEqual says why.
func listenerSetCountIsPublished(gw *tree.Gateway) bool {
	if gw == nil || gw.K8sResource == nil {
		return true
	}
	return attachedListenerSetsEqual(gw.K8sResource.Status.AttachedListenerSets, gw.AttachedListenerSets)
}

func (s *StatusUpdaterImpl) prepareHTTPRouteUpdates(httpRoutes map[types.NamespacedName]*tree.HTTPRoute) PreparedStatusUpdates {
	var writes PreparedStatusUpdates
	for routeKey, route := range httpRoutes {
		if route.TreeStatus.Status == store.StatusDeleted {
			continue
		}
		// An unchanged object is skipped unless its last write is still owed.
		if route.TreeStatus.Status == "" && !s.statusWriteFailed("HTTPRoute", routeKey) {
			continue
		}
		// Ingress-derived synthetic routes have no API object to patch a status on.
		if utils.IsSyntheticName(route.K8sResource.Name) {
			continue
		}
		s.config.logger.LogAttrs(
			context.Background(), slog.LevelDebug,
			"Preparing status update",
			logging.LogAttrResource(route.K8sResource, s.config.extractGVK(route.K8sResource)),
		)
		params := StatusUpdateParams[*gatewayv1.HTTPRoute]{
			Object:        objtypes.ObjectTypeHTTPRoute,
			NsName:        types.NamespacedName{Name: route.K8sResource.Name, Namespace: route.K8sResource.Namespace},
			StatusPatcher: newHTTPRouteStatusPatcher(route),
			Getter:        s.config.client,
			StatusUpdater: s.config.client.Status(),
			Logger:        s.config.logger,
			extractGVK:    s.config.extractGVK,
		}
		writes = append(writes, func(ctx context.Context) {
			s.writeHTTPRouteStatus(ctx, params)
		})
	}
	return writes
}

func (s *StatusUpdaterImpl) prepareTLSRouteUpdates(tlsRoutes map[types.NamespacedName]*tree.TLSRoute) PreparedStatusUpdates {
	var writes PreparedStatusUpdates
	for tlsRouteKey, tlsRoute := range tlsRoutes {
		if tlsRoute.TreeStatus.Status == store.StatusDeleted {
			continue
		}
		// An unchanged object is skipped unless its last write is still owed.
		if tlsRoute.TreeStatus.Status == "" && !s.statusWriteFailed("TLSRoute", tlsRouteKey) {
			continue
		}
		s.config.logger.LogAttrs(
			context.Background(), slog.LevelDebug,
			"Preparing status update",
			logging.LogAttrResource(tlsRoute.K8sResource, s.config.extractGVK(tlsRoute.K8sResource)),
		)
		params := StatusUpdateParams[*gatewayv1.TLSRoute]{
			Object:        objtypes.ObjectTypeTLSRoute,
			NsName:        types.NamespacedName{Name: tlsRoute.K8sResource.Name, Namespace: tlsRoute.K8sResource.Namespace},
			StatusPatcher: newTLSRouteStatusPatcher(tlsRoute),
			Getter:        s.config.client,
			StatusUpdater: s.config.client.Status(),
			Logger:        s.config.logger,
			extractGVK:    s.config.extractGVK,
		}
		writes = append(writes, func(ctx context.Context) {
			s.writeTLSRouteStatus(ctx, params)
		})
	}
	return writes
}

func (s *StatusUpdaterImpl) prepareTCPRouteUpdates(tcpRoutes map[types.NamespacedName]*tree.TCPRoute) PreparedStatusUpdates {
	var writes PreparedStatusUpdates
	for tcpRouteKey, tcpRoute := range tcpRoutes {
		if tcpRoute.TreeStatus.Status == store.StatusDeleted {
			continue
		}
		// An unchanged object is skipped unless its last write is still owed.
		if tcpRoute.TreeStatus.Status == "" && !s.statusWriteFailed("TCPRoute", tcpRouteKey) {
			continue
		}
		s.config.logger.LogAttrs(
			context.Background(), slog.LevelDebug,
			"Preparing status update",
			logging.LogAttrResource(tcpRoute.K8sResource, s.config.extractGVK(tcpRoute.K8sResource)),
		)
		params := StatusUpdateParams[*gatewayv1.TCPRoute]{
			Object:        objtypes.ObjectTypeTCPRoute,
			NsName:        types.NamespacedName{Name: tcpRoute.K8sResource.Name, Namespace: tcpRoute.K8sResource.Namespace},
			StatusPatcher: newTCPRouteStatusPatcher(tcpRoute),
			Getter:        s.config.client,
			StatusUpdater: s.config.client.Status(),
			Logger:        s.config.logger,
			extractGVK:    s.config.extractGVK,
		}
		writes = append(writes, func(ctx context.Context) {
			s.writeTCPRouteStatus(ctx, params)
		})
	}
	return writes
}

// UpdateStatus dispatches a previously prepared batch of writes to the
// background goroutine. If the channel buffer is full the batch is discarded
// and a warning is logged so the reconciler never blocks on status writes.
var ErrStatusQueueFull = errors.New("status update queue full")

func (s *StatusUpdaterImpl) UpdateStatus(ctx context.Context, updates PreparedStatusUpdates) error {
	if len(updates) == 0 {
		return nil
	}

	select {
	case s.updates <- updates:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	default:
		s.config.logger.LogAttrs(
			ctx, slog.LevelWarn,
			"Status update channel full, discarding update batch",
		)
		return ErrStatusQueueFull
	}
}

func (s *StatusUpdaterImpl) fetchControllerAddresses(ctx context.Context) []gatewayv1.GatewayStatusAddress {
	if s.config.hugServiceLabelKey == "" {
		s.config.logger.LogAttrs(ctx, slog.LevelDebug, "HUG service label key is empty, skipping address fetch")
		return nil
	}
	svcList := &corev1.ServiceList{}
	if err := s.config.client.List(ctx, svcList, client.MatchingLabels{
		s.config.hugServiceLabelKey: s.config.hugServiceLabelVal,
	}); err != nil {
		s.config.logger.LogAttrs(
			ctx, slog.LevelError,
			"Failed to list controller service",
			logging.LogAttrError(err),
		)
		return nil
	}
	if len(svcList.Items) == 0 {
		s.config.logger.LogAttrs(
			ctx, slog.LevelWarn,
			"No controller service found",
			slog.String("label", s.config.hugServiceLabelKey+"="+s.config.hugServiceLabelVal),
		)
		return nil
	}

	var addresses []gatewayv1.GatewayStatusAddress
	for i := range svcList.Items {
		svc := &svcList.Items[i]
		switch svc.Spec.Type {
		case corev1.ServiceTypeLoadBalancer:
			addresses = append(addresses, s.addressesFromLoadBalancer(ctx, svc)...)
		case corev1.ServiceTypeNodePort:
			addresses = append(addresses, s.addressesFromNodePort(ctx)...)
		case corev1.ServiceTypeExternalName:
			addresses = append(addresses, s.addressesFromExternalName(svc)...)
		default: // ClusterIP (and unset, which defaults to ClusterIP)
			addresses = append(addresses, s.addressesFromClusterIP(svc)...)
		}
	}
	return addresses
}

// addressesFromLoadBalancer returns addresses from a LoadBalancer service.
// If the ingress list is still empty (provisioning pending), it returns nil so
// callers know the gateway is not yet reachable.
func (s *StatusUpdaterImpl) addressesFromLoadBalancer(_ context.Context, svc *corev1.Service) []gatewayv1.GatewayStatusAddress {
	if len(svc.Status.LoadBalancer.Ingress) == 0 {
		return nil
	}
	ipType := gatewayv1.IPAddressType
	hostnameType := gatewayv1.HostnameAddressType
	var addresses []gatewayv1.GatewayStatusAddress
	for _, ingress := range svc.Status.LoadBalancer.Ingress {
		if ingress.IP != "" {
			if !s.isIPAllowed(ingress.IP) {
				continue
			}
			addresses = append(addresses, gatewayv1.GatewayStatusAddress{
				Type:  &ipType,
				Value: ingress.IP,
			})
		}
		if ingress.Hostname != "" {
			addresses = append(addresses, gatewayv1.GatewayStatusAddress{
				Type:  &hostnameType,
				Value: ingress.Hostname,
			})
		}
	}
	return addresses
}

// addressesFromNodePort returns node ExternalIPs for a NodePort service,
// falling back to InternalIPs if no external addresses are found.
func (s *StatusUpdaterImpl) addressesFromNodePort(ctx context.Context) []gatewayv1.GatewayStatusAddress {
	nodeList := &corev1.NodeList{}
	if err := s.config.client.List(ctx, nodeList); err != nil {
		s.config.logger.LogAttrs(
			ctx, slog.LevelError,
			"Failed to list nodes for NodePort service address",
			logging.LogAttrError(err),
		)
		return nil
	}
	ipType := gatewayv1.IPAddressType
	var externalIPs, internalIPs []gatewayv1.GatewayStatusAddress
	if len(nodeList.Items) > 0 {
		for _, addr := range nodeList.Items[0].Status.Addresses {
			switch addr.Type {
			case corev1.NodeExternalIP:
				if !s.isIPAllowed(addr.Address) {
					continue
				}
				externalIPs = append(externalIPs, gatewayv1.GatewayStatusAddress{
					Type:  &ipType,
					Value: addr.Address,
				})
			case corev1.NodeInternalIP:
				if !s.isIPAllowed(addr.Address) {
					continue
				}
				internalIPs = append(internalIPs, gatewayv1.GatewayStatusAddress{
					Type:  &ipType,
					Value: addr.Address,
				})
			}
		}
	}
	if len(externalIPs) > 0 {
		return externalIPs
	}
	return internalIPs
}

// addressesFromClusterIP returns ClusterIPs from a ClusterIP service,
// filtering out headless ("None") entries and respecting IPv4/IPv6 disable flags.
func (s *StatusUpdaterImpl) addressesFromClusterIP(svc *corev1.Service) []gatewayv1.GatewayStatusAddress {
	ipType := gatewayv1.IPAddressType
	var addresses []gatewayv1.GatewayStatusAddress
	for _, ip := range svc.Spec.ClusterIPs {
		if ip == "" || ip == "None" {
			continue
		}
		if !s.isIPAllowed(ip) {
			continue
		}
		addresses = append(addresses, gatewayv1.GatewayStatusAddress{
			Type:  &ipType,
			Value: ip,
		})
	}
	return addresses
}

// addressesFromExternalName returns the externalName of an ExternalName service as a Hostname address.
func (*StatusUpdaterImpl) addressesFromExternalName(svc *corev1.Service) []gatewayv1.GatewayStatusAddress {
	if svc.Spec.ExternalName == "" {
		return nil
	}
	hostnameType := gatewayv1.HostnameAddressType
	return []gatewayv1.GatewayStatusAddress{{
		Type:  &hostnameType,
		Value: svc.Spec.ExternalName,
	}}
}

// isIPAllowed returns true if the IP address is permitted by the IPv4/IPv6 disable flags.
func (s *StatusUpdaterImpl) isIPAllowed(ip string) bool {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return false
	}
	if parsed.To4() != nil && s.config.disableIPv4 {
		return false
	}
	if parsed.To4() == nil && s.config.disableIPv6 {
		return false
	}
	return true
}

type StatusUpdateParams[T client.Object] struct {
	Object        T
	StatusPatcher StatusPatcher
	Getter        client.Client
	StatusUpdater client.SubResourceWriter
	Logger        *slog.Logger
	extractGVK    utilsk8s.ExtractGVK
	NsName        types.NamespacedName
	// OptimisticLock makes the patch refuse to overwrite an object written since it
	// was read. It is for the statuses several controllers write into, where a merge
	// built from a stale read would drop the other writer's entries: a JSON merge
	// patch replaces a list, so nothing else catches that.
	OptimisticLock bool
}

func TryUpdateStatusFunc[T client.Object](param StatusUpdateParams[T]) func(ctx context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		objAttr := logging.LogAttrKeyGVK(param.NsName, param.extractGVK(param.Object))

		clusterObj, err := getClusterObj(ctx, param)
		if err != nil {
			return false, err
		}

		statusAlreadyUpToDate, err := param.StatusPatcher.StatusEqual(clusterObj)
		if err != nil {
			param.Logger.LogAttrs(context.Background(), slog.LevelError,
				"Encountered error when checking status equality",
				objAttr)
			return false, err
		}

		if statusAlreadyUpToDate {
			param.Logger.LogAttrs(context.Background(), slog.LevelDebug,
				"Status already up to date",
				objAttr)
			return true, nil
		}

		// Status update
		if err := param.StatusPatcher.SetStatus(clusterObj); err != nil {
			param.Logger.LogAttrs(context.Background(), slog.LevelError,
				"Encountered error when setting status",
				objAttr)
			return false, nil
		}
		if err := param.StatusUpdater.Update(ctx, clusterObj); err != nil {
			param.Logger.LogAttrs(context.Background(), slog.LevelError,
				"Encountered error when updating status",
				objAttr,
				logging.LogAttrError(err))
			return false, nil
		}

		param.Logger.LogAttrs(
			context.Background(), slog.LevelDebug,
			"Successfully updated status",
			objAttr,
		)
		return true, nil
	}
}

func TryPatchStatusFunc[T client.Object](param StatusUpdateParams[T]) func(ctx context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		objAttr := logging.LogAttrKeyGVK(param.NsName, param.extractGVK(param.Object))

		clusterObj, err := getClusterObj(ctx, param)
		if err != nil {
			return false, err
		}

		statusAlreadyUpToDate, err := param.StatusPatcher.StatusEqual(clusterObj)
		if err != nil {
			param.Logger.LogAttrs(context.Background(), slog.LevelError,
				"Encountered error when checking status equality",
				objAttr)
			return false, nil
		}

		if statusAlreadyUpToDate {
			param.Logger.LogAttrs(context.Background(), slog.LevelDebug,
				"Status [patch] already up to date",
				objAttr)
			return true, nil
		}

		// Status patch
		originalObj, ok := clusterObj.DeepCopyObject().(T) // Create a copy before modification
		if err := param.StatusPatcher.SetStatus(clusterObj); err != nil {
			param.Logger.LogAttrs(context.Background(), slog.LevelError,
				"Encountered error when setting status",
				objAttr)
			return false, nil
		}

		if !ok {
			param.Logger.LogAttrs(context.Background(), slog.LevelError,
				"Encountered error when copying object",
				objAttr)
			return false, nil
		}
		client.MergeFrom(clusterObj)
		patch := client.MergeFrom(originalObj)
		if param.OptimisticLock {
			// The retry that follows a conflict reads the object again and rebuilds
			// the merge from it, which is what makes the precondition useful.
			patch = client.MergeFromWithOptions(originalObj, client.MergeFromWithOptimisticLock{})
		}
		if data, err := patch.Data(clusterObj); err == nil {
			param.Logger.LogAttrs(
				context.Background(), slog.LevelDebug,
				fmt.Sprintf("Status patch for %s: %s", objAttr, string(data)),
			)
		}
		if err := param.StatusUpdater.Patch(ctx, clusterObj, patch); err != nil {
			param.Logger.LogAttrs(context.Background(), slog.LevelDebug, // Debug is OK as we will retry- Proper error logged if all retry fail
				"Encountered error when setting status [patch]",
				objAttr,
				logging.LogAttrError(err))
			return false, nil
		}

		param.Logger.LogAttrs(
			context.Background(), slog.LevelDebug,
			"Successfully updating status [patch]",
			objAttr,
		)
		return true, nil
	}
}

func getClusterObj[T client.Object](ctx context.Context, param StatusUpdateParams[T]) (T, error) {
	objAttr := logging.LogAttrKeyGVK(param.NsName, param.extractGVK(param.Object))

	// Create a fresh empty object of type T
	clusterObj, ok := param.Object.DeepCopyObject().(T)
	if !ok {
		param.Logger.LogAttrs(context.Background(), slog.LevelError,
			"Encountered error when copying object",
			objAttr)
		return clusterObj, errors.New("failed to copy object")
	}
	err := param.Getter.Get(ctx, types.NamespacedName{
		Namespace: param.NsName.Namespace,
		Name:      param.NsName.Name,
	}, clusterObj)
	if err != nil {
		// if apierrors.IsNotFound(err) {
		// 	return clusterObj, nil
		// }
		param.Logger.LogAttrs(context.Background(), slog.LevelError,
			"Encountered error when getting resource to update status",
			objAttr)
		return clusterObj, errors.New("failed to get cluster object")
	}
	return clusterObj, nil
}
