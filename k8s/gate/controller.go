//
// Copyright 2025 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//    http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package controller

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/go-logr/logr"
	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	hapi "github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/api"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/config"
	constant "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/constants"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/handler"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/index"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	objtypes "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/object-types"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/predicate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"
	utilsk8s "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils-k8s"

	apiv1 "k8s.io/api/core/v1"
	discoveryV1 "k8s.io/api/discovery/v1"
	apiext "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	meta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	runtimelog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	k8spredicate "sigs.k8s.io/controller-runtime/pkg/predicate"
)

type Controller struct {
	// HAProxyClient is set if Configuration.UpdateHaproxyThroughRuntime is true
	HaproxyClient hapi.HAProxyClient
	Configuration config.Configuration
}

func New(options config.GateConfigOptions) (Controller, error) {
	ctrl := Controller{Configuration: config.Configuration{}}
	for _, o := range options {
		err := o(&ctrl.Configuration)
		if err != nil {
			return Controller{}, err
		}
	}

	// --------------
	// Apply Defaults
	if err := ctrl.Configuration.ApplyDefaults(); err != nil {
		return Controller{}, err
	}

	// Logs inits
	logrLoggerFromSlog := logr.FromSlogHandler(ctrl.Configuration.LogHandler)
	runtimelog.SetLogger(logrLoggerFromSlog)

	return ctrl, nil
}

func (c *Controller) Run(ctx context.Context, wg *sync.WaitGroup, mapsStorage storage.MapsStorage) error {
	wg.Add(1)
	defer wg.Done()

	mgr, err := createManager(c.Configuration)
	if err != nil {
		return fmt.Errorf("cannot build runtime manager: %w", err)
	}

	if err := Add(ctx, c.Configuration, c.HaproxyClient, mgr, mapsStorage); err != nil {
		return err
	}

	if err := mgr.Start(ctx); err != nil {
		return fmt.Errorf("cannot start runtime manager: %w", err)
	}

	return nil
}

func Add(
	ctx context.Context,
	cfg config.Configuration,
	haproxyClient hapi.HAProxyClient,
	mgr manager.Manager,
	mapsStorage storage.MapsStorage,
) error {
	// Check if the controller configuration is valid
	if err := cfg.Check(); err != nil {
		return fmt.Errorf("invalid controller configuration: %w", err)
	}

	eventCh := make(chan any)
	extractGVK := utilsk8s.NewExtractGKV(scheme, cfg.Logger)

	if err := registerControllers(ctx, extractGVK, cfg, mgr, eventCh); err != nil {
		return fmt.Errorf("cannot register controllers: %w", err)
	}

	clusterStore := store.NewClusterStore()

	var certificateStorage storage.CertificateStorage
	var err error

	certificateStorage, err = storage.NewCertificateStorage(cfg.Logger, cfg.HaproxyParams.StoreCertificateStructureType, cfg.HaproxyParams.LinkID, cfg.HaproxyParams.CertsDir,
		cfg.HaproxyParams.CertListDir)
	if err != nil {
		return err
	}

	gateTreeConfig := handler.GateTreeConfig{
		BaseLogger:                 cfg.Logger,
		LogCategoryFilterHandler:   cfg.LogHandler,
		ExtractGVK:                 extractGVK,
		ControllerConfNsName:       cfg.HugConfCRD,
		TransferHaproxyConfChannel: cfg.TransferHaproxyConfChannel,
		ApplyResultChannel:         cfg.ApplyResultChannel,
		K8sClient:                  mgr.GetClient(),
		K8sReader:                  mgr.GetAPIReader(),
		StoreCertificateOnDisk:     cfg.HaproxyParams.StoreCertificateOnDisk,
		StoreMapsOnDisk:            cfg.HaproxyParams.StoreMapsOnDisk,
		RuntimeUpdateHaproxy:       cfg.HaproxyParams.RuntimeUpdateHaproxy,
		CertificateStorage:         certificateStorage,
		MapsStorage:                mapsStorage,
		ControllerName:             cfg.ControllerName,
		DisableIPv4:                cfg.HaproxyParams.DisableIPv4,
		DisableIPv6:                cfg.HaproxyParams.DisableIPv6,
		HugServiceLabelKey:         cfg.HugServiceLabelKey,
		HugServiceLabelVal:         cfg.HugServiceLabelVal,
		IngressClass:               cfg.IngressClass,
		EmptyIngressClass:          cfg.EmptyIngressClass,
		EnableIngress:              cfg.EnableIngress,
		DisableIngressStatusUpdate: cfg.DisableIngressStatusUpdate,
		HTTPIngressFrontendPort:    cfg.HTTPIngressFrontendPort,
		HTTPSIngressFrontendPort:   cfg.HTTPSIngressFrontendPort,
	}
	haproxyCfgMgrParams, err := haproxy.NewHaproxyConfMgrParams(extractGVK, cfg.HaproxyParams, certificateStorage, mapsStorage)
	if err != nil {
		return err
	}

	eventHandler := handler.NewEventHandlerImpl(
		clusterStore,
		gateTreeConfig,
		haproxyCfgMgrParams,
		cfg.InitialStructuredHaproxyConf,
		haproxyClient,
	)

	loopCfg := handler.EventLoopConfig{
		SyncPeriod:        cfg.SyncPeriod,
		StartupSyncPeriod: cfg.StartupSyncPeriod,
	}
	eventLoop := handler.NewEventLoop(
		loopCfg,
		eventCh,
		cfg.Logger,
		eventHandler,
		extractGVK,
	)

	if err := mgr.Add(eventLoop); err != nil {
		return fmt.Errorf("cannot register event loop: %w", err)
	}

	return nil
}

// ingressChangePredicate fires for an Ingress in a watched namespace when its
// spec changes (generation) or when its cr-backend annotation changes. The
// annotation is watched under every accepted prefix (bare, haproxy.org, …) since
// they are equivalent. The class comes from spec.ingressClassName only (the
// ingress.class annotation is no longer used for Ingress eligibility upstream).
func ingressChangePredicate(namespaces []string) k8spredicate.Predicate {
	changePredicates := []k8spredicate.Predicate{k8spredicate.GenerationChangedPredicate{}}
	for _, key := range utils.AnnotationKeys("cr-backend") {
		changePredicates = append(changePredicates, predicate.AnnotationPredicate{Annotation: key})
	}
	return k8spredicate.And(
		predicate.NewNamespacePredicate(namespaces),
		k8spredicate.Or(changePredicates...),
	)
}

type ctlrCfg struct {
	name       string
	objectType ctrlruntimeclient.Object
	options    []Option
}

// ingressControllerCfgs returns the controller registrations for Ingress
// support: the Ingress and IngressClass controllers, plus the foreign
// kubernetes-ingress Backend CR controller when its CRD is installed. It is only
// called when Ingress support is enabled (--enable-ingress).
//
// The foreign Backend CR is watched generically (unstructured); its CRD ships
// with the kubernetes-ingress project, not with HUG, so it may be absent.
// Watching a Kind whose CRD is not installed leaves the informer permanently
// unsynced, which stalls the whole controller (including the Ingress controller
// that references it as an enqueue source). The RESTMapper is probed once here
// and the watch is wired only when the CRD is present.
func ingressControllerCfgs(ctx context.Context, cfg config.Configuration, mgr manager.Manager) []ctlrCfg {
	ingressBackendGVK := objtypes.ObjectTypeIngressBackendCR.GroupVersionKind()
	ingressBackendCRDInstalled, ingressBackendMapErr := crdInstalled(mgr.GetRESTMapper(), ingressBackendGVK)
	if !ingressBackendCRDInstalled {
		logCRDUnavailable(ctx, cfg, ingressBackendGVK,
			"Foreign Ingress Backend CRD", "cr-backend references to it are disabled", ingressBackendMapErr)
	}

	ingressOptions := []Option{
		WithK8sPredicate(ingressChangePredicate(cfg.Namespaces)),
		WithEnqueueFor([]enqueueForParams{{
			watchSource: objtypes.ObjectTypeService,
			enqueueFunc: enqueueIngressesForService,
			predicate: k8spredicate.And(
				k8spredicate.ResourceVersionChangedPredicate{},
				predicate.NewNamespacePredicate(cfg.Namespaces),
			),
		}}),
		WithEnqueueFor([]enqueueForParams{{
			watchSource: objtypes.ObjectTypeBackend,
			enqueueFunc: enqueueIngressForBackendCR,
			predicate: k8spredicate.And(
				k8spredicate.ResourceVersionChangedPredicate{},
				predicate.NewNamespacePredicate(cfg.Namespaces),
			),
		}}),
	}
	if ingressBackendCRDInstalled {
		// Re-reconcile Ingresses when the foreign Backend CR they reference changes.
		ingressOptions = append(ingressOptions, WithEnqueueFor([]enqueueForParams{{
			watchSource: objtypes.ObjectTypeIngressBackendCR,
			enqueueFunc: enqueueIngressForBackendCR,
			predicate: k8spredicate.And(
				k8spredicate.ResourceVersionChangedPredicate{},
				predicate.NewNamespacePredicate(cfg.Namespaces),
			),
		}}))
	}

	cfgs := []ctlrCfg{
		{
			name:       "Ingress",
			objectType: objtypes.ObjectTypeIngress,
			options:    ingressOptions,
		},
		{
			name:       "IngressClass",
			objectType: objtypes.ObjectTypeIngressClass,
			options: []Option{
				// IngressClass is cluster-scoped: it has no namespace, so a
				// namespace predicate would filter every event out. Only react to
				// spec (generation) changes.
				WithK8sPredicate(
					k8spredicate.GenerationChangedPredicate{},
				),
				WithEnqueueFor([]enqueueForParams{
					{
						watchSource: objtypes.ObjectTypeIngressClass,
						enqueueFunc: enqueueIngressesForIngressClass,
					},
				}),
			},
		},
	}
	if ingressBackendCRDInstalled {
		cfgs = append(cfgs, ctlrCfg{
			name:       "Ingress BackendCR",
			objectType: objtypes.ObjectTypeIngressBackendCR,
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				),
			},
		})
	}
	return cfgs
}

// listenerSetControllerCfgs returns the ListenerSet controller registration, or none
// when the cluster does not serve its CRD.
//
// ListenerSet is v1 (gateway-api v1.5, standard channel), while a cluster may be
// serving older Gateway API CRDs that do not include it. Registering a controller for
// a Kind the cluster does not serve leaves its informer permanently unsynced, which
// stalls the whole controller -- the same reason ingressControllerCfgs probes the
// foreign Backend CR before watching it. Registration happens once at startup, so the
// probe does too: a CRD installed later needs a restart, which is also when the watch
// would be wired.
func listenerSetControllerCfgs(ctx context.Context, cfg config.Configuration, mgr manager.Manager, extractGVK utilsk8s.ExtractGVK) []ctlrCfg {
	// The GVK comes from the scheme, not from the object's own GroupVersionKind: a
	// typed client.Object carries no TypeMeta, so ObjectTypeListenerSet.GroupVersionKind()
	// is the zero GVK, and probing the RESTMapper with it reports "not installed" for a
	// cluster that serves the CRD -- disabling the controller with a reason that names
	// the wrong cause.
	gvk := extractGVK(objtypes.ObjectTypeListenerSet)
	installed, err := crdInstalled(mgr.GetRESTMapper(), gvk)
	if !installed {
		logCRDUnavailable(ctx, cfg, gvk, "ListenerSet CRD", "the ListenerSet controller is disabled", err)
		return nil
	}

	return []ctlrCfg{{
		name:       "ListenerSet",
		objectType: objtypes.ObjectTypeListenerSet,
		options: []Option{
			WithK8sPredicate(
				k8spredicate.And(
					k8spredicate.GenerationChangedPredicate{},
					predicate.NewNamespacePredicate(cfg.Namespaces),
				),
			),
			// The two objects an entry's certificateRef depends on. The third edge a
			// ListenerSet owes -- towards its parent Gateway, without which nothing is
			// served -- is not a watch: the contribution builder relays a changed
			// ListenerSet to its parent itself (reprocessGatewaysOfChangedListenerSets),
			// so no second controller has to enqueue it.
			WithFieldIndices(index.ListenerSetCertificateRefFieldIndices(cfg.Logger)),
			WithEnqueueFor([]enqueueForParams{
				{
					watchSource: objtypes.ObjectTypeSecret,
					enqueueFunc: enqueueListenerSetsForSecret(utils.NewDedicatedNamespaces(cfg.Namespaces)),
					predicate: k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				},
				{
					watchSource: objtypes.ObjectTypeRefGrant,
					enqueueFunc: enqueueListenerSetsForReferenceGrant(utils.NewDedicatedNamespaces(cfg.Namespaces)),
					predicate: k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
						// A grant whose shape cannot permit a certificateRef is dropped here,
						// before the map func: no List, no enqueue, no rebuild.
						listenerSetReferenceGrantPredicate(),
					),
				},
			}),
		},
	}}
}

// A revocation can make the new grant irrelevant while its old consumers still
// need rechecking. The map handler visits both versions once this predicate lets
// the update through.
func listenerSetReferenceGrantPredicate() k8spredicate.Predicate {
	p := k8spredicate.NewPredicateFuncs(referenceGrantCouldCoverListenerSet)
	p.UpdateFunc = func(e event.UpdateEvent) bool {
		return referenceGrantCouldCoverListenerSet(e.ObjectOld) || referenceGrantCouldCoverListenerSet(e.ObjectNew)
	}
	return p
}

// tlsRouteControllerCfgs returns the TLSRoute controller registration, or none
// when the cluster does not serve its CRD. Same probe rationale as ListenerSet.
func tlsRouteControllerCfgs(ctx context.Context, cfg config.Configuration, mgr manager.Manager, extractGVK utilsk8s.ExtractGVK) []ctlrCfg {
	gvk := extractGVK(objtypes.ObjectTypeTLSRoute)
	installed, err := crdInstalled(mgr.GetRESTMapper(), gvk)
	if !installed {
		logCRDUnavailable(ctx, cfg, gvk, "TLSRoute CRD", "the TLSRoute controller is disabled", err)
		return nil
	}

	dedicatedNs := utils.NewDedicatedNamespaces(cfg.Namespaces)
	return []ctlrCfg{{
		name:       "TLSRoute",
		objectType: objtypes.ObjectTypeTLSRoute,
		options: []Option{
			WithK8sPredicate(
				k8spredicate.And(
					k8spredicate.GenerationChangedPredicate{},
					predicate.NewNamespacePredicate(cfg.Namespaces),
				),
			),
			// Watch Gateway
			WithEnqueueFor([]enqueueForParams{
				{
					watchSource: objtypes.ObjectTypeGateway,
					enqueueFunc: enqueueTLSRouteForGateway(dedicatedNs),
					predicate: k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				},
				// Watch Services
				{
					watchSource: objtypes.ObjectTypeService,
					enqueueFunc: enqueueTLSRouteForService(dedicatedNs),
					predicate: k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				},
				// Watch Backend CRs — a Service-level backend-cr annotation may
				// point a TLSRoute's target Service at this CR.
				{
					watchSource: objtypes.ObjectTypeBackend,
					enqueueFunc: enqueueTLSRouteForBackendCR(dedicatedNs),
					predicate: k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				},
				// Watch ReferenceGrants — cross-namespace backendRef access may change
				{
					watchSource: objtypes.ObjectTypeRefGrant,
					enqueueFunc: enqueueTLSRouteForReferenceGrant,
					predicate: k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				},
			}),
		},
	}}
}

// tcpRouteControllerCfgs returns the TCPRoute controller registration, or none
// when the cluster does not serve its CRD. Same probe rationale as ListenerSet:
// watching a Kind the cluster does not serve stalls the informer.
func tcpRouteControllerCfgs(ctx context.Context, cfg config.Configuration, mgr manager.Manager, extractGVK utilsk8s.ExtractGVK) []ctlrCfg {
	gvk := extractGVK(objtypes.ObjectTypeTCPRoute)
	installed, err := crdInstalled(mgr.GetRESTMapper(), gvk)
	if !installed {
		logCRDUnavailable(ctx, cfg, gvk, "TCPRoute CRD", "the TCPRoute controller is disabled", err)
		return nil
	}

	dedicatedNs := utils.NewDedicatedNamespaces(cfg.Namespaces)
	return []ctlrCfg{{
		name:       "TCPRoute",
		objectType: objtypes.ObjectTypeTCPRoute,
		options: []Option{
			WithK8sPredicate(
				k8spredicate.And(
					k8spredicate.GenerationChangedPredicate{},
					predicate.NewNamespacePredicate(cfg.Namespaces),
				),
			),
			// Same dependency edges as TLSRoute: the parents, the target
			// Services, the Service-level Backend CRs, and the grants.
			WithEnqueueFor([]enqueueForParams{
				{
					watchSource: objtypes.ObjectTypeGateway,
					enqueueFunc: enqueueTCPRouteForGateway(dedicatedNs),
					predicate: k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				},
				{
					watchSource: objtypes.ObjectTypeService,
					enqueueFunc: enqueueTCPRouteForService(dedicatedNs),
					predicate: k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				},
				{
					watchSource: objtypes.ObjectTypeBackend,
					enqueueFunc: enqueueTCPRouteForBackendCR(dedicatedNs),
					predicate: k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				},
				{
					watchSource: objtypes.ObjectTypeRefGrant,
					enqueueFunc: enqueueTCPRouteForReferenceGrant(dedicatedNs),
					predicate: k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				},
				{
					// A listener's allowedRoutes selector reads namespace
					// labels: a label change can admit or revoke attachments.
					watchSource: &apiv1.Namespace{},
					enqueueFunc: enqueueTCPRoutesForNamespace(dedicatedNs),
					predicate: k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				},
			}),
		},
	}}
}

// crdInstalled reports whether the cluster serves the given Kind. The resolution
// error is returned rather than swallowed: "not installed" and "the RESTMapper is
// unusable" are different claims, and only the first is expected.
func crdInstalled(rm meta.RESTMapper, gvk schema.GroupVersionKind) (bool, error) {
	if _, err := rm.RESTMapping(gvk.GroupKind(), gvk.Version); err != nil {
		return false, err
	}
	return true, nil
}

// logCRDUnavailable records why a Kind is not watched, telling the two cases apart:
// a CRD the cluster does not serve is an expected configuration and is logged at
// info, while a RESTMapper that cannot answer at all is a failure to look into, and
// passing it off as the first would disable a watch silently.
func logCRDUnavailable(ctx context.Context, cfg config.Configuration, gvk schema.GroupVersionKind, what, disabled string, err error) {
	level, msg := slog.LevelInfo, what+" not installed; "+disabled
	if !meta.IsNoMatchError(err) {
		level, msg = slog.LevelWarn, "could not resolve "+what+"; "+disabled
	}
	cfg.Logger.LogAttrs(ctx, level, msg,
		logging.LogAttrCategory(logging.LogCategoryK8s),
		slog.String("gvk", gvk.String()),
		logging.LogAttrError(err))
}

//revive:disable:function-length
func registerControllers(ctx context.Context, extractGVK utilsk8s.ExtractGVK, cfg config.Configuration, mgr manager.Manager, eventCh chan any) error {
	crdWithGVK := apiext.CustomResourceDefinition{}
	crdWithGVK.SetGroupVersionKind(
		schema.GroupVersionKind{Group: apiext.GroupName, Version: "v1", Kind: "CustomResourceDefinition"},
	)

	dedicatedNs := utils.NewDedicatedNamespaces(cfg.Namespaces)

	controllerRegisterCfgs := []ctlrCfg{
		{
			// watch metadata of Gateway API CRDs
			// Gateway API CRDs are filtered with the predicate: AnnotationPredicate
			// on
			name:       "GatewayApiCRD",
			objectType: &crdWithGVK,
			options: []Option{
				WithOnlyMetadata(),
				WithK8sPredicate(
					k8spredicate.And(
						predicate.AnnotationPredicate{Annotation: constant.BundleVersionAnnotation},
					),
				),
			},
		},
		{
			name:       "GatewayClass",
			objectType: objtypes.ObjectTypeGatewayClass,
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.GenerationChangedPredicate{},
						predicate.GatewayClassPredicate{ControllerName: cfg.ControllerName},
					),
				),
				// Watch HugGate
				WithEnqueueFor(
					[]enqueueForParams{
						{
							watchSource: objtypes.ObjectTypeHugGate,
							enqueueFunc: enqueueGatewayClassForHugGate,
							predicate: k8spredicate.And(
								k8spredicate.ResourceVersionChangedPredicate{},
								predicate.NewNamespacePredicate(cfg.Namespaces),
							),
						},
					},
				),
			},
		},
		{
			name:       "Gateway",
			objectType: objtypes.ObjectTypeGateway,
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.GenerationChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
						predicate.NewGatewayPredicate(cfg.GatewayNsName),
					),
				),
				WithEnqueueFor(
					[]enqueueForParams{
						// Watch HugGate
						{
							watchSource: objtypes.ObjectTypeHugGate,
							enqueueFunc: enqueueGatewayForHugGate(utils.NewDedicatedGateway(cfg.GatewayNsName), dedicatedNs),
							predicate:   predicate.NewNamespacePredicate(cfg.Namespaces),
						},
						// Watch GatewayClass
						{
							watchSource: objtypes.ObjectTypeGatewayClass,
							enqueueFunc: enqueueGatewayForGatewayClass(utils.NewDedicatedGateway(cfg.GatewayNsName), dedicatedNs),
							predicate: k8spredicate.And(
								k8spredicate.GenerationChangedPredicate{},
								predicate.GatewayClassPredicate{ControllerName: cfg.ControllerName},
							),
						},
						// Watch Secrets
						{
							watchSource: objtypes.ObjectTypeSecret,
							enqueueFunc: enqueueGatewayForSecret(utils.NewDedicatedGateway(cfg.GatewayNsName), dedicatedNs),
							predicate: k8spredicate.And(
								k8spredicate.ResourceVersionChangedPredicate{},
								predicate.NewNamespacePredicate(cfg.Namespaces),
							),
						},
						// Watch HUG service â refresh Gateway.Status.Addresses when the
						// controller service (LoadBalancer IP assignment, type change, â¦) changes.
						{
							watchSource: objtypes.ObjectTypeService,
							enqueueFunc: enqueueGatewayForHugService(utils.NewDedicatedGateway(cfg.GatewayNsName), dedicatedNs),
							predicate: k8spredicate.And(
								k8spredicate.ResourceVersionChangedPredicate{},
								k8spredicate.NewPredicateFuncs(func(obj ctrlruntimeclient.Object) bool {
									return obj.GetLabels()[cfg.HugServiceLabelKey] == cfg.HugServiceLabelVal
								}),
							),
						},
						// Watch ReferenceGrants — cross-namespace certificateRefs access may change
						{
							watchSource: objtypes.ObjectTypeRefGrant,
							enqueueFunc: enqueueGatewayForReferenceGrant(utils.NewDedicatedGateway(cfg.GatewayNsName)),
							predicate: k8spredicate.And(
								k8spredicate.ResourceVersionChangedPredicate{},
								predicate.NewNamespacePredicate(cfg.Namespaces),
							),
						},
					},
				),
			},
		},
		{
			name:       "HTTPRoute",
			objectType: objtypes.ObjectTypeHTTPRoute,
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.GenerationChangedPredicate{},
						// predicate.GatewayPredicate{GatewayClassNames: cfg.GatewayClasses},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				),
				// Watch Gateway
				WithEnqueueFor(
					[]enqueueForParams{
						{
							watchSource: objtypes.ObjectTypeGateway,
							enqueueFunc: enqueueHTTPRouteForGateway(dedicatedNs),
							predicate: k8spredicate.And(
								k8spredicate.ResourceVersionChangedPredicate{},
								predicate.NewNamespacePredicate(cfg.Namespaces),
							),
						},
						// Watch Services
						{
							watchSource: objtypes.ObjectTypeService,
							enqueueFunc: enqueueHTTPRouteForService(dedicatedNs),
							predicate: k8spredicate.And(
								k8spredicate.ResourceVersionChangedPredicate{},
								predicate.NewNamespacePredicate(cfg.Namespaces),
							),
						},
						// Watch Backend CRs
						{
							watchSource: objtypes.ObjectTypeBackend,
							enqueueFunc: enqueueHTTPRouteForBackendCR(dedicatedNs),
							predicate: k8spredicate.And(
								k8spredicate.ResourceVersionChangedPredicate{},
								predicate.NewNamespacePredicate(cfg.Namespaces),
							),
						},
						// Watch ReferenceGrants — cross-namespace backendRef access may change
						{
							watchSource: objtypes.ObjectTypeRefGrant,
							enqueueFunc: enqueueHTTPRouteForReferenceGrant,
							predicate: k8spredicate.And(
								k8spredicate.ResourceVersionChangedPredicate{},
								predicate.NewNamespacePredicate(cfg.Namespaces),
							),
						},
					},
				),
			},
		},
		{
			name:       "Service",
			objectType: objtypes.ObjectTypeService,
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				),
			},
		},
		{
			name:       "Secret",
			objectType: objtypes.ObjectTypeSecret,
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				),
			},
		},
		{
			name:       "EndpointSlice",
			objectType: &discoveryV1.EndpointSlice{},
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				),
				WithFieldIndices(index.CreateEndpointSliceFieldIndices(cfg.Logger)),
			},
		},
		{
			name:       "Namespace",
			objectType: &apiv1.Namespace{},
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				),
			},
		},
		{
			name:       "ConfigMap",
			objectType: &apiv1.ConfigMap{},
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.GenerationChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				),
			},
		},
		{
			name:       "HugGate",
			objectType: objtypes.ObjectTypeHugGate,
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				),
			},
		},
		{
			name:       "HugConf",
			objectType: &v3.HugConf{},
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
						predicate.HugConfPredicate{
							ControllerConfName: cfg.HugConfCRD,
						},
					),
				),
				WithEnqueueFor([]enqueueForParams{
					{
						// Watch GlobalCR
						watchSource: objtypes.ObjectTypeGlobal,
						enqueueFunc: enqueueHugConfForGlobalCR,
						predicate: k8spredicate.And(
							k8spredicate.ResourceVersionChangedPredicate{},
							predicate.NewNamespacePredicate(cfg.Namespaces),
						),
					},
					{
						// Watch DefaultsCR
						watchSource: objtypes.ObjectTypeDefaults,
						enqueueFunc: enqueueHugConfForDefaultsCR,
						predicate: k8spredicate.And(
							k8spredicate.ResourceVersionChangedPredicate{},
							predicate.NewNamespacePredicate(cfg.Namespaces),
							predicate.DefaultsPredicate{},
						),
					},
				}),
			},
		},
		{
			name:       "FrontendCR",
			objectType: objtypes.ObjectTypeFrontend,
			options: []Option{WithK8sPredicate(k8spredicate.And(
				k8spredicate.GenerationChangedPredicate{}, predicate.NewNamespacePredicate(cfg.Namespaces),
			))},
		},
		{
			name:       "FrontendPolicy",
			objectType: objtypes.ObjectTypeFrontendPolicy,
			options: []Option{WithK8sPredicate(k8spredicate.And(
				k8spredicate.GenerationChangedPredicate{}, predicate.NewNamespacePredicate(cfg.Namespaces),
			))},
		},
		{
			name:       "BackendCR",
			objectType: objtypes.ObjectTypeBackend,
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				),
			},
		},
		{
			name:       "GlobalCR",
			objectType: objtypes.ObjectTypeGlobal,
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				),
			},
		},
		{
			name:       "DefaultsCR",
			objectType: objtypes.ObjectTypeDefaults,
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.ResourceVersionChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
						predicate.DefaultsPredicate{},
					),
				),
			},
		},
		{
			name:       "ReferenceGrant",
			objectType: objtypes.ObjectTypeRefGrant,
			options: []Option{
				WithK8sPredicate(
					k8spredicate.And(
						k8spredicate.GenerationChangedPredicate{},
						predicate.NewNamespacePredicate(cfg.Namespaces),
					),
				),
				// No WithEnqueueFor: this controller's primary object is the grant itself,
				// and a consumer re-enqueues on a grant change from its own config. The
				// ListenerSet controller does, a few blocks above.
			},
		},
	}

	// Ingress support is opt-in (--enable-ingress). When disabled, the Ingress,
	// IngressClass and foreign Backend controllers are never registered, so a pure
	// Gateway API deployment is untouched. The matching tree builders are gated the
	// same way in handler.NewGateTreeBuilder.
	if cfg.EnableIngress {
		controllerRegisterCfgs = append(controllerRegisterCfgs, ingressControllerCfgs(ctx, cfg, mgr)...)
	} else {
		cfg.Logger.LogAttrs(ctx, slog.LevelInfo,
			"Ingress support disabled; set --enable-ingress to watch Ingress resources",
			logging.LogAttrCategory(logging.LogCategoryK8s))
	}

	// ListenerSet has no feature flag: it is part of the Gateway API standard channel,
	// so it is watched whenever the cluster serves its CRD, and skipped -- with a
	// reason -- when it does not.
	controllerRegisterCfgs = append(controllerRegisterCfgs, listenerSetControllerCfgs(ctx, cfg, mgr, extractGVK)...)

	// TCPRoute is part of the Gateway API standard channel as well, with the same
	// CRD-served-or-skip rule as ListenerSet.
	controllerRegisterCfgs = append(controllerRegisterCfgs, tcpRouteControllerCfgs(ctx, cfg, mgr, extractGVK)...)

	// TLSRoute is v1 since gateway-api v1.5, same CRD-served-or-skip rule.
	controllerRegisterCfgs = append(controllerRegisterCfgs, tlsRouteControllerCfgs(ctx, cfg, mgr, extractGVK)...)

	for _, registerConfig := range controllerRegisterCfgs {
		params := registerParams{
			ctx:        ctx,
			logger:     cfg.Logger,
			objectType: registerConfig.objectType,
			name:       cfg.WithInstanceID(registerConfig.name), // prefix name of the controller with instance ID if defined. needed for multi-instance deployments (eg fusion)
			mgr:        mgr,
			eventCh:    eventCh,
			options:    registerConfig.options,
			extractGVK: extractGVK,
		}
		if err := Register(params); err != nil {
			return fmt.Errorf("cannot register controller for %T: %w", registerConfig.objectType, err)
		}
	}
	return nil
}
