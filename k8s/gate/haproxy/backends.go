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
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/haproxytech/client-native/v6/models"
	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/constants"
	haproxyfilters "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/filters"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/metadata"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/templates"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"
	utilsk8s "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils-k8s"
	"github.com/imdario/mergo"

	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	gatewayv1alpha2 "sigs.k8s.io/gateway-api/apis/v1alpha2"
)

type BackendOwnerType string

const (
	BackendOwnerTypeHTTPRoute BackendOwnerType = "HTTPRoute"
	BackendOwnerTypeTLSRoute  BackendOwnerType = "TLSRoute"
	BackendOwnerTypeTCPRoute  BackendOwnerType = "TCPRoute"
	cookieKey                                  = "ohph7OoGhong"
)

type BackendReferencedBy struct {
	owners map[string]map[BackendOwnerType]map[client.ObjectKey]int64 // map[backendName] -> map[ownerType] -> map[owner RouteKey] -> generation
}

type BackendImpactedInCycle struct {
	HTTPRouteKey client.ObjectKey
	Name         string
	// MatchPrefix is the first PathPrefix value found in the rule's matches,
	// used for URLRewrite/RequestRedirect ReplacePrefixMatch path modifiers.
	MatchPrefix string
	BackendRef  gatewayv1.HTTPBackendRef
	// RuleFilters holds the rule-level HTTPRoute filters that apply to this backend.
	RuleFilters       []gatewayv1.HTTPRouteFilter
	ResourceCandidate ResourceCandidate
	// IsRedirect indicates this is a redirect-only pseudo-backend with no servers.
	IsRedirect bool
	// Response-only pseudo-backend for a valid rule without backendRefs.
	IsNoBackendRefs bool
}

type BackendsImpactedInCycle struct {
	Upserted map[string]map[client.ObjectKey]BackendImpactedInCycle // map[backendName] -> map [routeKey]
	Deleted  map[string]struct{}                                    // map[backendName]
	// For unreferenced backends, just update the metadata
	Unreferenced map[string]struct{} // map[backendName]
}

func NewBackendOwners() BackendReferencedBy {
	return BackendReferencedBy{owners: make(map[string]map[BackendOwnerType]map[client.ObjectKey]int64)}
}

func (b *HaproxyConfMgrImpl) getBackendName(svcKey k8stypes.NamespacedName, svcPort int32, filterHash string) (string, error) {
	tmpl, err := template.New("backend").Parse(b.params.BackendNameTemplate)
	if err != nil {
		return "", fmt.Errorf("failed to parse backend name template: %w", err)
	}

	data := templates.TemplateData{
		SERVICE_NAMESPACE: svcKey.Namespace,
		SERVICE_NAME:      svcKey.Name,
		SERVICE_PORT:      svcPort,
		FILTER_HASH:       filterHash,
		LINK_ID:           b.params.LinkID,
	}

	var buf bytes.Buffer
	err = tmpl.Execute(&buf, data)
	if err != nil {
		return "", err
	}

	return buf.String(), nil
}

func (b *HaproxyConfMgrImpl) processHTTPRoutes() error {
	var errs utils.Errors
	// Managed HTTPRoutes => Create / update/ delete backends
	for routeKey, route := range b.controllerStore.GateTree.HTTPRoutes {
		switch route.TreeStatus.Status {
		case store.StatusUnchanged:
			continue
		case store.StatusUpserted:
			err := b.onUpsertedHTTPRoute(routeKey, route)
			errs.Add(err)
		case store.StatusDeleted:
			err := b.onDeletedHTTPRoute(routeKey, route)
			errs.Add(err)
		}
	}

	// Cleanup Backends that are not referenced anymore
	if err := b.cleanupUnreferencedBackends(); err != nil {
		b.logger.LogAttrs(
			context.Background(), slog.LevelError, "Failed to cleanup unreferenced backends",
			logging.LogAttrError(err),
		)
		errs.Add(err)
	}

	// Now we have the list of upserted + delete BE with the correct list of routes pointing to them
	if err := b.processBackendsModifiedInCycle(); err != nil {
		b.logger.LogAttrs(
			context.Background(), slog.LevelError, "Failed to process backends modified in cycle",
			logging.LogAttrError(err),
		)
		errs.Add(err)
	}

	return errs.Result()
}

func (b *HaproxyConfMgrImpl) onUpsertedHTTPRoute(routeKey k8stypes.NamespacedName, route *tree.HTTPRoute) error {
	if route.Valid {
		return b.onValidHTTPRouteUpserted(routeKey, route)
	}
	return b.onInvalidHTTPRouteUpserted(routeKey, route)
}

func (b *HaproxyConfMgrImpl) onValidHTTPRouteUpserted(routeKey k8stypes.NamespacedName, route *tree.HTTPRoute) error {
	b.logHTTPRouteUpdate("upserted", routeKey)
	err := b.upsertHTTPRouteBackends(routeKey, route)
	return err
}

func (b *HaproxyConfMgrImpl) onInvalidHTTPRouteUpserted(routeKey k8stypes.NamespacedName, _ *tree.HTTPRoute) error {
	b.logHTTPRouteUpdate("upserted-invalid", routeKey)
	b.dropHTTPRouteBackends(routeKey)
	return nil
}

func (b *HaproxyConfMgrImpl) onDeletedHTTPRoute(routeKey k8stypes.NamespacedName, _ *tree.HTTPRoute) error {
	b.logHTTPRouteUpdate("deleted", routeKey)
	b.dropHTTPRouteBackends(routeKey)
	return nil
}

func (b *HaproxyConfMgrImpl) onDeletedTLSRoute(routeKey k8stypes.NamespacedName, _ *tree.TLSRoute) error {
	b.logTLSRouteUpdate("deleted", routeKey)
	b.dropTLSRouteBackends(routeKey)
	return nil
}

// dropHTTPRouteBackends releases the route's ownership of its backends. A
// backend another route still owns -- a Gateway API route or a synthetic
// Ingress route sharing the Service port -- is refreshed, not deleted: deletion
// waits for the last owner.
func (b *HaproxyConfMgrImpl) dropHTTPRouteBackends(routeKey k8stypes.NamespacedName) {
	for beName := range b.backendOwners.getBackendsReferencedByHTTPRoute(routeKey) {
		b.backendOwners.removeHTTPRoute(beName, routeKey)
		if b.backendOwners.hasOwners(beName) {
			b.backendsImpactedInCycle.Unreferenced[beName] = struct{}{}
			continue
		}
		b.addImpactedBackendDeleted(beName)
	}
}

// dropTLSRouteBackends is dropHTTPRouteBackends for TLSRoutes. Ownership is
// counted across kinds, so the last owner may be of another type.
func (b *HaproxyConfMgrImpl) dropTLSRouteBackends(routeKey k8stypes.NamespacedName) {
	for beName := range b.backendOwners.getBackendsReferencedByTLSRoute(routeKey) {
		b.backendOwners.removeTLSRoute(beName, routeKey)
		if b.backendOwners.hasOwners(beName) {
			b.backendsImpactedInCycle.Unreferenced[beName] = struct{}{}
			continue
		}
		b.addImpactedBackendDeleted(beName)
	}
}

func (b *HaproxyConfMgrImpl) logHTTPRouteUpdate(action string, key k8stypes.NamespacedName) {
	b.logger.LogAttrs(
		context.Background(), slog.LevelDebug, "Processing HTTPRoute ["+action+"]",
		logging.LogAttrKey(key),
	)
}

func (b *HaproxyConfMgrImpl) logTLSRouteUpdate(action string, key k8stypes.NamespacedName) {
	b.logger.LogAttrs(
		context.Background(), slog.LevelDebug, "Processing TLSRoute ["+action+"]",
		logging.LogAttrKey(key),
	)
}

func (b *HaproxyConfMgrImpl) upsertHTTPRouteBackends(routeKey k8stypes.NamespacedName, route *tree.HTTPRoute) error {
	var errs utils.Errors
	upsertedBackendsReferencedByRoute := make(map[string]struct{})
	for ruleIndex, rule := range route.Rules {
		k8sRule := rule.K8sResource

		// Redirect-only: built as a pseudo-backend, before the Valid check since
		// such rules carry no backendRefs.
		if hasRedirectFilter(k8sRule.Filters) {
			// Same criteria as the route maps: invalid filters or matches
			// must not create a redirect pseudo-backend either.
			if !rule.CheckFilters.Valid || !rule.CheckMatches.Valid {
				continue
			}
			b.registerRedirectRuleBackend(routeKey, route, k8sRule, upsertedBackendsReferencedByRoute, &errs)
			continue
		}

		// Unprogrammable filters or matches drop the rule. Invalid backendRefs
		// do not under compatibility: their traffic share is answered by the
		// response-only backend instead of falling through to another rule.
		if !rule.CheckFilters.Valid || !rule.CheckMatches.Valid {
			continue
		}
		if !rule.Valid && !b.params.GWAPICompat {
			continue
		}

		// Extract the first PathPrefix match value for URLRewrite prefix rewriting.
		matchPrefix := extractFirstPathPrefix(k8sRule.Matches)

		// A valid backendless rule terminates matching traffic itself.
		if len(k8sRule.BackendRefs) == 0 {
			b.registerResponseOnlyBackend(routeKey, route, k8sRule, matchPrefix, upsertedBackendsReferencedByRoute, &errs)
			continue
		}

		// Iterate now on each referenced Backend.
		for backendRefIndex, backendRef := range k8sRule.BackendRefs {
			filterHash := getFilterHash(k8sRule.Filters, backendRef.Filters)
			var svcPort int32
			svcNsName := tree.ServiceNsNameKey(route.K8sResource.Namespace, backendRef.BackendObjectReference)
			if backendRef.Port != nil {
				svcPort = int32(*backendRef.Port)
			}
			beName, err := b.getBackendName(svcNsName, svcPort, filterHash)
			if err != nil {
				b.logger.LogAttrs(context.Background(), slog.LevelError, "Failed to compute backendName",
					logging.LogAttrError(err))
				errs.Add(err)
				continue
			}

			// Check if backendRef is valid
			checkResult, ok := rule.CheckBackendRef.Get(backendRef.BackendObjectReference)
			if !ok {
				b.logger.LogAttrs(context.Background(), slog.LevelError, "Failed to check backendRef")
				continue
			}
			// If the specific backendCheck result is ok, add the BE
			if !checkResult.Valid {
				if !b.params.GWAPICompat {
					continue
				}
				// Gateway API: the invalid ref's traffic share must still be
				// answered, so the route also owns the response-only backend.
				b.registerResponseOnlyBackend(routeKey, route, k8sRule, matchPrefix, upsertedBackendsReferencedByRoute, &errs)
				continue
			}
			err = b.backendOwners.addHTTPRoute(beName, routeKey, route.K8sResource)
			if err != nil {
				errs.Add(err)
				continue
			}
			persistenceCandidate := ResourceCandidate{
				CreationTimestamp:  route.K8sResource.CreationTimestamp.Time,
				Namespace:          route.K8sResource.Namespace,
				RouteName:          route.K8sResource.Name,
				RuleIndex:          ruleIndex,
				BackendIndex:       backendRefIndex,
				SessionPersistence: k8sRule.SessionPersistence, //lint:ignore SA1019 deprecated upstream, kept for existing users
				HTTPTimeouts:       k8sRule.Timeouts,
			}
			b.addImpactedHTTPBackendUpserted(beName, routeKey, backendRef, k8sRule.Filters, matchPrefix, persistenceCandidate)
			upsertedBackendsReferencedByRoute[beName] = struct{}{}
		}
	}

	// Now cleanup the referenced Backends
	// For example:
	// Scenario:
	// Step1: Route1 references BE1, BE2, BE3
	// Step2: Update Route1 references BE1, BE2
	// Action: We have to remove BE3 from Backends referenced by Route1
	backendsReferencedByRoute := b.backendOwners.getBackendsReferencedByHTTPRoute(routeKey)
	unreferenced := utils.SetDifference(backendsReferencedByRoute, upsertedBackendsReferencedByRoute)
	for unreferencedBeName := range unreferenced {
		b.backendOwners.removeHTTPRoute(unreferencedBeName, routeKey)
		b.backendsImpactedInCycle.Unreferenced[unreferencedBeName] = struct{}{}
	}
	return errs.Result()
}

func (b *HaproxyConfMgrImpl) upsertTLSRouteBackends(routeKey k8stypes.NamespacedName, route *tree.TLSRoute) error {
	var errs utils.Errors
	upsertedBackendsReferencedByRoute := make(map[string]struct{})
	for _, rule := range route.Rules {
		if rule.Valid {
			k8sRule := rule.K8sResource
			// Iterate now on each referenced Backend
			for _, backendRef := range k8sRule.BackendRefs {
				var svcPort int32
				svcNsName := tree.ServiceNsNameKey(route.K8sResource.Namespace, backendRef.BackendObjectReference)
				if backendRef.Port != nil {
					svcPort = int32(*backendRef.Port)
				}
				beName, err := b.getBackendName(svcNsName, svcPort, "")
				if err != nil {
					b.logger.LogAttrs(context.Background(), slog.LevelError, "Failed to compute backendName",
						logging.LogAttrError(err))
					errs.Add(err)
					continue
				}

				// Check if backendRef is valid
				checkResult, ok := rule.CheckBackendRef.Get(backendRef.BackendObjectReference)
				if !ok {
					b.logger.LogAttrs(context.Background(), slog.LevelError, "Failed to check backendRef")
					continue
				}
				// If the specific backendCheck result is ok, add the BE
				if checkResult.Valid {
					err := b.backendOwners.addTLSRoute(beName, routeKey, route.K8sResource)
					if err != nil {
						errs.Add(err)
						continue
					}
					b.addImpactedLTSBackendUpserted(beName, routeKey, backendRef.BackendObjectReference)
					upsertedBackendsReferencedByRoute[beName] = struct{}{}
				}
			}
		}
	}

	// Now cleanup the referenced Backends
	// For example:
	// Scenario:
	// Step1: Route1 references BE1, BE2, BE3
	// Step2: Update Route1 references BE1, BE2
	// Action: We have to remove BE3 from Backends referenced by Route1
	backendsReferencedByRoute := b.backendOwners.getBackendsReferencedByTLSRoute(routeKey)
	unreferenced := utils.SetDifference(backendsReferencedByRoute, upsertedBackendsReferencedByRoute)
	for unreferencedBeName := range unreferenced {
		b.backendOwners.removeTLSRoute(unreferencedBeName, routeKey)
		b.backendsImpactedInCycle.Unreferenced[unreferencedBeName] = struct{}{}
	}
	return errs.Result()
}

func (b *HaproxyConfMgrImpl) processTLSRoutes() error {
	var errs utils.Errors
	// Managed HTTPRoutes => Create / update/ delete backends
	for routeKey, tlsRoute := range b.controllerStore.GateTree.TLSRoutes {
		switch tlsRoute.TreeStatus.Status {
		case store.StatusUnchanged:
			continue
		case store.StatusUpserted:
			err := b.onUpsertedTLSRoute(routeKey, tlsRoute)
			errs.Add(err)
		case store.StatusDeleted:
			err := b.onDeletedTLSRoute(routeKey, tlsRoute)
			errs.Add(err)
		}
	}

	// Cleanup Backends that are not referenced anymore
	if err := b.cleanupUnreferencedBackends(); err != nil {
		b.logger.LogAttrs(
			context.Background(), slog.LevelError, "Failed to cleanup unreferenced backends",
			logging.LogAttrError(err),
		)
		errs.Add(err)
	}

	// Now we have the list of upserted + delete BE with the correct list of routes pointing to them
	if err := b.processBackendsModifiedInCycle(); err != nil {
		b.logger.LogAttrs(
			context.Background(), slog.LevelError, "Failed to process backends modified in cycle",
			logging.LogAttrError(err),
		)
		errs.Add(err)
	}

	return errs.Result()
}

func (b *HaproxyConfMgrImpl) onUpsertedTLSRoute(routeKey k8stypes.NamespacedName, tlsRoute *tree.TLSRoute) error {
	switch tlsRoute.Valid {
	case true:
		err := b.onValidTLSRouteUpserted(routeKey, tlsRoute)
		if err != nil {
			return err
		}
	case false:
		err := b.onInvalidTLSRouteUpserted(routeKey, tlsRoute)
		if err != nil {
			return err
		}
	}
	return nil
}

func (b *HaproxyConfMgrImpl) processTCPRoutes() error {
	var errs utils.Errors
	for routeKey, tcpRoute := range b.controllerStore.GateTree.TCPRoutes {
		switch tcpRoute.TreeStatus.Status {
		case store.StatusUnchanged:
			continue
		case store.StatusUpserted:
			err := b.onUpsertedTCPRoute(routeKey, tcpRoute)
			errs.Add(err)
		case store.StatusDeleted:
			err := b.onDeletedTCPRoute(routeKey, tcpRoute)
			errs.Add(err)
		}
	}
	// A route that moved to a parent this controller does not manage keeps no
	// ownership: nothing may keep serving it after the move.
	if unmanaged := b.controllerStore.UnmanagedGateTree; unmanaged != nil {
		for routeKey, tcpRoute := range unmanaged.TCPRoutes {
			if tcpRoute.TreeStatus.Status != store.StatusUpserted {
				continue
			}
			b.dropTCPRouteBackends(routeKey)
		}
	}

	// Cleanup Backends that are not referenced anymore
	if err := b.cleanupUnreferencedBackends(); err != nil {
		b.logger.LogAttrs(
			context.Background(), slog.LevelError, "Failed to cleanup unreferenced backends",
			logging.LogAttrError(err),
		)
		errs.Add(err)
	}

	if err := b.processBackendsModifiedInCycle(); err != nil {
		b.logger.LogAttrs(
			context.Background(), slog.LevelError, "Failed to process backends modified in cycle",
			logging.LogAttrError(err),
		)
		errs.Add(err)
	}

	return errs.Result()
}

func (b *HaproxyConfMgrImpl) onUpsertedTCPRoute(routeKey k8stypes.NamespacedName, tcpRoute *tree.TCPRoute) error {
	if tcpRoute.Valid {
		b.logTCPRouteUpdate("upserted", routeKey)
		return b.upsertTCPRouteBackends(routeKey, tcpRoute)
	}
	b.logTCPRouteUpdate("upserted-invalid", routeKey)
	b.dropTCPRouteBackends(routeKey)
	return nil
}

func (b *HaproxyConfMgrImpl) onDeletedTCPRoute(routeKey k8stypes.NamespacedName, _ *tree.TCPRoute) error {
	b.logTCPRouteUpdate("deleted", routeKey)
	b.dropTCPRouteBackends(routeKey)
	return nil
}

// dropTCPRouteBackends releases the route's ownership of its backends. A
// backend another route still owns is refreshed, not deleted: deletion waits
// for the last owner.
func (b *HaproxyConfMgrImpl) dropTCPRouteBackends(routeKey k8stypes.NamespacedName) {
	for beName := range b.backendOwners.getBackendsReferencedByTCPRoute(routeKey) {
		b.backendOwners.removeTCPRoute(beName, routeKey)
		if b.backendOwners.hasOwners(beName) {
			b.backendsImpactedInCycle.Unreferenced[beName] = struct{}{}
			continue
		}
		b.addImpactedBackendDeleted(beName)
	}
}

func (b *HaproxyConfMgrImpl) logTCPRouteUpdate(action string, key k8stypes.NamespacedName) {
	b.logger.LogAttrs(
		context.Background(), slog.LevelDebug, "Processing TCPRoute ["+action+"]",
		logging.LogAttrKey(key),
	)
}

func (b *HaproxyConfMgrImpl) upsertTCPRouteBackends(routeKey k8stypes.NamespacedName, route *tree.TCPRoute) error {
	var errs utils.Errors
	upsertedBackendsReferencedByRoute := make(map[string]struct{})
	for _, rule := range route.Rules {
		for _, backendRef := range rule.K8sResource.BackendRefs {
			// Only valid refs own a backend. Under compatibility the invalid
			// refs' share is rejected at connection time by the map value, not
			// by a backend.
			checkResult, ok := rule.CheckBackendRef.Get(backendRef.BackendObjectReference)
			if !ok || !checkResult.Valid {
				continue
			}
			var svcPort int32
			svcNsName := tree.ServiceNsNameKey(route.K8sResource.Namespace, backendRef.BackendObjectReference)
			if backendRef.Port != nil {
				svcPort = int32(*backendRef.Port)
			}
			beName, err := b.getBackendName(svcNsName, svcPort, "")
			if err != nil {
				b.logger.LogAttrs(context.Background(), slog.LevelError, "Failed to compute backendName",
					logging.LogAttrError(err))
				errs.Add(err)
				continue
			}
			if err := b.backendOwners.addTCPRoute(beName, routeKey, route.K8sResource); err != nil {
				errs.Add(err)
				continue
			}
			b.addImpactedLTSBackendUpserted(beName, routeKey, backendRef.BackendObjectReference)
			upsertedBackendsReferencedByRoute[beName] = struct{}{}
		}
	}

	// Drop ownership of the backends the route no longer references
	backendsReferencedByRoute := b.backendOwners.getBackendsReferencedByTCPRoute(routeKey)
	unreferenced := utils.SetDifference(backendsReferencedByRoute, upsertedBackendsReferencedByRoute)
	for unreferencedBeName := range unreferenced {
		b.backendOwners.removeTCPRoute(unreferencedBeName, routeKey)
		b.backendsImpactedInCycle.Unreferenced[unreferencedBeName] = struct{}{}
	}
	return errs.Result()
}

func (b *HaproxyConfMgrImpl) onValidTLSRouteUpserted(routeKey k8stypes.NamespacedName, route *tree.TLSRoute) error {
	b.logTLSRouteUpdate("upserted", routeKey)
	err := b.upsertTLSRouteBackends(routeKey, route)
	return err
}

func (b *HaproxyConfMgrImpl) onInvalidTLSRouteUpserted(routeKey k8stypes.NamespacedName, _ *tree.TLSRoute) error {
	b.logTLSRouteUpdate("upserted-invalid", routeKey)
	b.dropTLSRouteBackends(routeKey)
	return nil
}

func (b *HaproxyConfMgrImpl) addImpactedHTTPBackendUpserted(backendName string, routeKey client.ObjectKey,
	httpBackendRef gatewayv1.HTTPBackendRef, ruleFilters []gatewayv1.HTTPRouteFilter,
	matchPrefix string, resourceCandidate ResourceCandidate,
) {
	impactedBe := BackendImpactedInCycle{
		Name:              backendName,
		HTTPRouteKey:      routeKey,
		BackendRef:        httpBackendRef,
		RuleFilters:       ruleFilters,
		MatchPrefix:       matchPrefix,
		ResourceCandidate: resourceCandidate,
	}

	if _, ok := b.backendsImpactedInCycle.Upserted[backendName]; !ok {
		b.backendsImpactedInCycle.Upserted[backendName] = make(map[client.ObjectKey]BackendImpactedInCycle)
	}
	b.backendsImpactedInCycle.Upserted[backendName][routeKey] = impactedBe
}

func (b *HaproxyConfMgrImpl) addImpactedHTTPRedirectBackendUpserted(backendName string, routeKey client.ObjectKey,
	ruleFilters []gatewayv1.HTTPRouteFilter, matchPrefix string,
) {
	impactedBe := BackendImpactedInCycle{
		Name:         backendName,
		HTTPRouteKey: routeKey,
		RuleFilters:  ruleFilters,
		MatchPrefix:  matchPrefix,
		IsRedirect:   true,
	}
	if _, ok := b.backendsImpactedInCycle.Upserted[backendName]; !ok {
		b.backendsImpactedInCycle.Upserted[backendName] = make(map[client.ObjectKey]BackendImpactedInCycle)
	}
	b.backendsImpactedInCycle.Upserted[backendName][routeKey] = impactedBe
}

func (b *HaproxyConfMgrImpl) getRedirectBackendName(filters []gatewayv1.HTTPRouteFilter) string {
	return fmt.Sprintf("%s_redirect_%s", b.params.LinkID, getRedirectFilterHash(filters))
}

func (b *HaproxyConfMgrImpl) getNoBackendRefsBackendName(filters []gatewayv1.HTTPRouteFilter, matchPrefix string) string {
	return fmt.Sprintf("%s_no_backend_refs_%s", b.params.LinkID, getNoBackendRefsFilterHash(filters, matchPrefix))
}

func (b *HaproxyConfMgrImpl) addImpactedNoBackendRefsBackendUpserted(backendName string, routeKey client.ObjectKey,
	ruleFilters []gatewayv1.HTTPRouteFilter, matchPrefix string,
) {
	impactedBe := BackendImpactedInCycle{
		Name:            backendName,
		HTTPRouteKey:    routeKey,
		RuleFilters:     ruleFilters,
		MatchPrefix:     matchPrefix,
		IsNoBackendRefs: true,
	}
	if _, ok := b.backendsImpactedInCycle.Upserted[backendName]; !ok {
		b.backendsImpactedInCycle.Upserted[backendName] = make(map[client.ObjectKey]BackendImpactedInCycle)
	}
	b.backendsImpactedInCycle.Upserted[backendName][routeKey] = impactedBe
}

// registerRedirectRuleBackend registers the redirect pseudo-backend of a
// redirect-only rule as owned by the route and upserted for the cycle.
func (b *HaproxyConfMgrImpl) registerRedirectRuleBackend(routeKey k8stypes.NamespacedName, route *tree.HTTPRoute,
	rule gatewayv1.HTTPRouteRule, upserted map[string]struct{}, errs *utils.Errors,
) {
	beName := b.getRedirectBackendName(rule.Filters)
	if err := b.backendOwners.addHTTPRoute(beName, routeKey, route.K8sResource); err != nil {
		errs.Add(err)
		return
	}
	b.addImpactedHTTPRedirectBackendUpserted(beName, routeKey, rule.Filters,
		extractFirstPathPrefix(rule.Matches))
	upserted[beName] = struct{}{}
}

// registerResponseOnlyBackend registers the response-only backend answering a
// rule that cannot forward — no backendRefs, or invalid ones under
// compatibility — as owned by the route and upserted for the cycle.
func (b *HaproxyConfMgrImpl) registerResponseOnlyBackend(routeKey k8stypes.NamespacedName, route *tree.HTTPRoute,
	rule gatewayv1.HTTPRouteRule, matchPrefix string, upserted map[string]struct{}, errs *utils.Errors,
) {
	beName, err := b.registerNoBackendRefsBackend(routeKey, route, rule, matchPrefix)
	if err != nil {
		errs.Add(err)
		return
	}
	upserted[beName] = struct{}{}
}

// registerNoBackendRefsBackend registers ownership and the impacted-pseudo-backend
// entry for a valid rule without backendRefs, and returns its backend name.
func (b *HaproxyConfMgrImpl) registerNoBackendRefsBackend(routeKey k8stypes.NamespacedName, route *tree.HTTPRoute,
	rule gatewayv1.HTTPRouteRule, matchPrefix string,
) (string, error) {
	beName := b.getNoBackendRefsBackendName(rule.Filters, matchPrefix)
	if err := b.backendOwners.addHTTPRoute(beName, routeKey, route.K8sResource); err != nil {
		return "", err
	}
	b.addImpactedNoBackendRefsBackendUpserted(beName, routeKey, rule.Filters, matchPrefix)
	return beName, nil
}

func (b *HaproxyConfMgrImpl) addImpactedLTSBackendUpserted(backendName string, routeKey client.ObjectKey,
	backendRef gatewayv1.BackendObjectReference,
) {
	// TLSRoute and TCPRoute carry no route-level filters, but the
	// BackendObjectReference is needed so the Service-level Backend CR merge
	// (mergeServiceBackendCR) can resolve the target Service from this backend.
	impactedBe := BackendImpactedInCycle{
		Name:         backendName,
		HTTPRouteKey: routeKey,
		BackendRef: gatewayv1.HTTPBackendRef{
			BackendRef: gatewayv1.BackendRef{
				BackendObjectReference: backendRef,
			},
		},
	}

	if _, ok := b.backendsImpactedInCycle.Upserted[backendName]; !ok {
		b.backendsImpactedInCycle.Upserted[backendName] = make(map[client.ObjectKey]BackendImpactedInCycle)
	}
	b.backendsImpactedInCycle.Upserted[backendName][routeKey] = impactedBe
}

func (b *HaproxyConfMgrImpl) addImpactedBackendDeleted(backendName string) {
	b.backendsImpactedInCycle.Deleted[backendName] = struct{}{}
}

func (bo *BackendReferencedBy) addHTTPRoute(backendName string, routeKey k8stypes.NamespacedName, route *gatewayv1.HTTPRoute) error {
	if route == nil {
		return errors.New("nil route")
	}
	bo.add(backendName, BackendOwnerTypeHTTPRoute, routeKey, route.Generation)
	return nil
}

func (bo *BackendReferencedBy) addTLSRoute(backendName string, routeKey k8stypes.NamespacedName, route *gatewayv1alpha2.TLSRoute) error {
	if route == nil {
		return errors.New("nil route")
	}
	bo.add(backendName, BackendOwnerTypeTLSRoute, routeKey, route.Generation)
	return nil
}

func (bo *BackendReferencedBy) addTCPRoute(backendName string, routeKey k8stypes.NamespacedName, route *gatewayv1.TCPRoute) error {
	if route == nil {
		return errors.New("nil route")
	}
	bo.add(backendName, BackendOwnerTypeTCPRoute, routeKey, route.Generation)
	return nil
}

func (bo *BackendReferencedBy) add(backendName string, ownerType BackendOwnerType, ownerKey client.ObjectKey, generation int64) {
	if _, ok := bo.owners[backendName]; !ok {
		bo.owners[backendName] = make(map[BackendOwnerType]map[client.ObjectKey]int64)
	}
	if _, ok := bo.owners[backendName][ownerType]; !ok {
		bo.owners[backendName][ownerType] = make(map[client.ObjectKey]int64)
	}
	bo.owners[backendName][ownerType][ownerKey] = generation
}

func (bo *BackendReferencedBy) removeHTTPRoute(backendName string, routeKey k8stypes.NamespacedName) {
	bo.remove(backendName, BackendOwnerTypeHTTPRoute, routeKey)
}

func (bo *BackendReferencedBy) removeTLSRoute(backendName string, routeKey k8stypes.NamespacedName) {
	bo.remove(backendName, BackendOwnerTypeTLSRoute, routeKey)
}

func (bo *BackendReferencedBy) removeTCPRoute(backendName string, routeKey k8stypes.NamespacedName) {
	bo.remove(backendName, BackendOwnerTypeTCPRoute, routeKey)
}

func (bo *BackendReferencedBy) remove(backendName string, ownerType BackendOwnerType, ownerKey client.ObjectKey) {
	ownersForBackend, ok := bo.owners[backendName]
	if !ok {
		return
	}
	ownersForType, ok := ownersForBackend[ownerType]
	if !ok {
		return
	}
	delete(ownersForType, ownerKey)
}

func (bo *BackendReferencedBy) getBackendsReferencedByHTTPRoute(ownerKey client.ObjectKey) map[string]struct{} { // map[beName] -> struct{}
	return bo.getBackendsReferencedBy(BackendOwnerTypeHTTPRoute, ownerKey)
}

func (bo *BackendReferencedBy) getBackendsReferencedByTLSRoute(ownerKey client.ObjectKey) map[string]struct{} { // map[beName] -> struct{}
	return bo.getBackendsReferencedBy(BackendOwnerTypeTLSRoute, ownerKey)
}

func (bo *BackendReferencedBy) getBackendsReferencedByTCPRoute(ownerKey client.ObjectKey) map[string]struct{} { // map[beName] -> struct{}
	return bo.getBackendsReferencedBy(BackendOwnerTypeTCPRoute, ownerKey)
}

// hasOwners reports whether any route of any kind still owns the backend.
func (bo *BackendReferencedBy) hasOwners(backendName string) bool {
	for _, ownersByRoute := range bo.owners[backendName] {
		if len(ownersByRoute) > 0 {
			return true
		}
	}
	return false
}

func (bo *BackendReferencedBy) getBackendsReferencedBy(ownerType BackendOwnerType, ownerKey client.ObjectKey) map[string]struct{} { // map[beName] -> struct{}
	backends := make(map[string]struct{})
	for backendName, ownersForBackend := range bo.owners {
		ownersForType, ok := ownersForBackend[ownerType]
		if !ok {
			continue
		}
		if _, ok := ownersForType[ownerKey]; ok {
			backends[backendName] = struct{}{}
		}
	}
	return backends
}

func (b *HaproxyConfMgrImpl) cleanupUnreferencedBackends() error {
	var err utils.Errors
	err.Add(b.cleanupUnreferencedBackendsForHTTPRoutes(BackendOwnerTypeHTTPRoute),
		b.cleanupUnreferencedBackendsForHTTPRoutes(BackendOwnerTypeTLSRoute),
		b.cleanupUnreferencedBackendsForHTTPRoutes(BackendOwnerTypeTCPRoute))
	return err.Result()
}

func (b *HaproxyConfMgrImpl) cleanupUnreferencedBackendsForHTTPRoutes(ownerType BackendOwnerType) error {
	for beName, ownersForBackend := range b.backendOwners.owners {
		ownersForType, ok := ownersForBackend[ownerType]
		if !ok {
			continue
		}
		if len(ownersForType) == 0 {
			delete(ownersForBackend, ownerType)
		}
		if len(ownersForBackend) == 0 {
			delete(b.backendOwners.owners, beName)
			b.addImpactedBackendDeleted(beName)
		}
	}
	return nil
}

//revive:disable:flag-parameter
func (b *HaproxyConfMgrImpl) newBackend(backendName string, md metadata.MetaData,
	backendRef gatewayv1.HTTPBackendRef, ruleFilters []gatewayv1.HTTPRouteFilter, matchPrefix string,
	sessionPersistence *gatewayv1.SessionPersistence,
	httpTimeouts *gatewayv1.HTTPRouteTimeouts, namespace string, isHTTPBackend bool, isIngressBackend bool,
) (*models.Backend, error) {
	// First, we merge the Backend CRDs from filters, if there are some
	// Backend CRDs are defined in the Filters of type: ExtensionRef
	// We gather all those filters, merge them and apply them
	var optionForwardFor *models.Forwardfor
	if isHTTPBackend {
		optionForwardFor = &models.Forwardfor{
			Enabled: new("enabled"),
		}
	}

	newBackend := &models.Backend{
		Metadata: md,
		Name:     backendName,
		Mode: func() string {
			if isHTTPBackend {
				return "http"
			}
			return "tcp"
		}(),
		From:          b.params.DefaultsSectionName,
		Balance:       &models.Balance{Algorithm: new("roundrobin")},
		Abortonclose:  "disabled",
		ServerTimeout: new(int64(50000)),
		Forwardfor:    optionForwardFor,
		DefaultServer: &models.DefaultServer{
			Check: "enabled",
		},
	}

	// Now Merge with the Backend CRs
	errs := b.mergeWithBackendCRs(backendRef, newBackend, namespace, isIngressBackend)
	// Handling session persistence with cookie
	if sessionPersistence != nil &&
		utils.PointerDefaultValueIfNil(sessionPersistence.Type) == gatewayv1.CookieBasedSessionPersistence {
		var sessionName string
		if sessionPersistence.Cookie != nil {
			sessionName = string(utils.PointerDefaultValueIfNil(sessionPersistence.Cookie.Name))
		}
		if sessionName == "" {
			sessionName = fmt.Sprintf("gwapi-%s", strings.ToLower(backendName))
		}

		// We need to create a cookie for the backend
		cookie := &models.Cookie{
			Name:     &sessionName,
			Type:     "insert",
			Nocache:  true,
			Indirect: true,
			Dynamic:  true,
			Domains:  []*models.Domain{},
		}

		if sessionPersistence.AbsoluteTimeout != nil {
			absoluteTimeout, err := time.ParseDuration(string(*sessionPersistence.AbsoluteTimeout))
			if err != nil {
				errs.Add(err)
			} else {
				cookie.Maxlife = int64(absoluteTimeout.Seconds())
			}
		}

		newBackend.Cookie = cookie
		newBackend.BackendBase.DynamicCookieKey = cookieKey
	}

	if httpTimeouts != nil {
		// At this time, HAProxy does not provide a way to configure the timeout for the request
		// So we will only configure the timeout for the backend request
		if httpTimeouts.BackendRequest != nil {
			backendRequestTimeout, err := time.ParseDuration(string(*httpTimeouts.BackendRequest))
			if err == nil {
				v := int64(backendRequestTimeout.Seconds() * 1000)
				newBackend.ServerTimeout = &v
			}
		}
	}

	// Apply HTTP rules derived from rule-level and backendRef-level filters.
	// Rule-level filters are applied first so that backendRef filters can override them.
	allFilters := make([]gatewayv1.HTTPRouteFilter, 0, len(ruleFilters)+len(backendRef.Filters))
	allFilters = append(allFilters, ruleFilters...)
	allFilters = append(allFilters, backendRef.Filters...)
	filterResult := haproxyfilters.ToHAProxyRules(allFilters, matchPrefix)
	newBackend.HTTPRequestRuleList = append(newBackend.HTTPRequestRuleList, filterResult.HTTPRequestRules...)
	newBackend.HTTPResponseRuleList = append(newBackend.HTTPResponseRuleList, filterResult.HTTPResponseRules...)

	return newBackend, errs.Result()
}

// newRedirectBackend creates a backend that only issues an HTTP redirect with
// no real servers.  HAProxy executes the http-request redirect rule before any
// server selection, so an empty server list is valid here.
func (b *HaproxyConfMgrImpl) newRedirectBackend(backendName string, md metadata.MetaData,
	ruleFilters []gatewayv1.HTTPRouteFilter, matchPrefix string,
) (*models.Backend, error) {
	filterResult := haproxyfilters.ToHAProxyRules(ruleFilters, matchPrefix)
	if !filterResult.IsRedirect || len(filterResult.RedirectRules) == 0 {
		return nil, fmt.Errorf("redirect backend %q has no redirect rule", backendName)
	}
	be := &models.Backend{
		Metadata:            md,
		Name:                backendName,
		Mode:                "http",
		From:                b.params.DefaultsSectionName,
		HTTPRequestRuleList: filterResult.RedirectRules,
	}
	return be, nil
}

// newNoBackendRefsBackend creates a response-only backend for rules without
// backendRefs. Rule filters run first, then a terminal http-request return, so
// filter direct responses (e.g. CORS preflight 204) still fire.
func (b *HaproxyConfMgrImpl) newNoBackendRefsBackend(backendName string, md metadata.MetaData,
	ruleFilters []gatewayv1.HTTPRouteFilter, matchPrefix string,
) *models.Backend {
	filterResult := haproxyfilters.ToHAProxyRules(ruleFilters, matchPrefix)
	statusCode := int64(404)
	if b.params.GWAPICompat {
		statusCode = 500
	}
	be := &models.Backend{
		Metadata:             md,
		Name:                 backendName,
		Mode:                 "http",
		From:                 b.params.DefaultsSectionName,
		HTTPRequestRuleList:  filterResult.HTTPRequestRules,
		HTTPResponseRuleList: filterResult.HTTPResponseRules,
	}
	be.HTTPRequestRuleList = append(be.HTTPRequestRuleList, &models.HTTPRequestRule{
		Type:             "return",
		ReturnStatusCode: &statusCode,
	})
	return be
}

// upsertResponseOnlyBackend creates and applies a response-only backend: a
// redirect pseudo-backend, or the 404/500 backend of a rule without backendRefs.
func (b *HaproxyConfMgrImpl) upsertResponseOnlyBackend(backendName string, md metadata.MetaData,
	ruleFilters []gatewayv1.HTTPRouteFilter, matchPrefix string, isRedirect bool,
) error {
	var be *models.Backend
	var err error
	if isRedirect {
		be, err = b.newRedirectBackend(backendName, md, ruleFilters, matchPrefix)
		if err != nil {
			return err
		}
	} else {
		be = b.newNoBackendRefsBackend(backendName, md, ruleFilters, matchPrefix)
	}
	if err := b.configuration.upsertBackend(b.logger, be); err != nil {
		return err
	}
	if b.firstSync.flag {
		b.firstSync.backends[be.Name] = struct{}{}
	}
	return nil
}

func (b *HaproxyConfMgrImpl) mergeWithBackendCRs(backendRef gatewayv1.HTTPBackendRef, newBackend *models.Backend,
	namespace string, isIngressBackend bool,
) utils.Errors {
	var errs utils.Errors

	// Now Merge with the Backend CRs
	// Default Merge options is : Append
	opts := []func(*mergo.Config){mergo.WithOverride, mergo.WithAppendSlice}

	for _, filter := range backendRef.Filters {
		if filter.Type != gatewayv1.HTTPRouteFilterExtensionRef {
			continue
		}
		// We only accept v3.Backend or MergeType
		// Note that MergeType is not a real CRD, it's only a way to configure how the merge behaves.
		// There is no:
		// - Group: gate.v3.haproxy.org
		// - Kind: MergeType CRDs
		// Name can only have 2 values:
		// - Name: Override || Append
		isFilterExtensionRefKindSupported := utilsk8s.IsFilterExtensionRefKindSupported(filter.ExtensionRef, b.params.extractGVK)
		isFilterExtensionRefKindMergeType := utilsk8s.IsFilterExtensionRefKindMergeType(filter.ExtensionRef, b.params.extractGVK)

		if !(isFilterExtensionRefKindSupported || isFilterExtensionRefKindMergeType) {
			continue
		}

		// MergeType is set if present
		if isFilterExtensionRefKindMergeType {
			// If it's a MergeType, then we just set the correct merge type for next Merges
			switch filter.ExtensionRef.Name {
			case "Override":
				opts = []func(*mergo.Config){mergo.WithOverride, mergo.WithOverrideEmptySlice}
				continue
			case "Append":
				opts = []func(*mergo.Config){mergo.WithOverride, mergo.WithAppendSlice}
				continue
			}
		}

		nsName := k8stypes.NamespacedName{
			Namespace: namespace,
			Name:      string(filter.ExtensionRef.Name),
		}
		beCR, ok := b.resolveBackendCR(nsName, isIngressBackend)
		if !ok {
			continue
		}
		// At this point we have or a Backend custom ExtensionRef or a MergType
		spec, ok := b.mergeableBackendCRSpec(beCR, nsName)
		if !ok {
			continue
		}

		err := mergo.Merge(newBackend, spec, opts...)
		if err != nil {
			errs.Add(err)
			continue
		}
	}

	// Finally, a Service-level Backend CR (gate.v3.haproxy.org/cr-backend) is
	// applied last, by override, so it takes precedence over the route-level
	// cr-backend result (service > httproute).
	if err := b.mergeServiceBackendCR(newBackend, backendRef, namespace); err != nil {
		errs.Add(err)
	}
	return errs
}

// mergeServiceBackendCR resolves the Backend CR named by the target Service's
// backend-cr annotation and merges it (override) into newBackend. The annotation
// value is "name" or "namespace/name"; a cross-namespace reference is not yet
// supported (it will require a ReferenceGrant) and is skipped with a log. A
// missing or unresolved reference is logged and ignored so one bad annotation
// cannot break the backend build.
func (b *HaproxyConfMgrImpl) mergeServiceBackendCR(newBackend *models.Backend, backendRef gatewayv1.HTTPBackendRef, routeNamespace string) error {
	svcKey := tree.ServiceNsNameKey(routeNamespace, backendRef.BackendObjectReference)
	service, ok := b.controllerStore.ClusterStore.Services[svcKey]
	if !ok || service == nil {
		return nil
	}
	value := service.Annotations[constants.ServiceBackendCRAnnotation]
	if value == "" {
		return nil
	}

	crNamespace := svcKey.Namespace
	crName := value
	if ns, name, found := strings.Cut(value, "/"); found {
		crNamespace, crName = ns, name
	}
	// A cross-namespace reference must be permitted by a ReferenceGrant
	// (from the Service, to the Backend CR); same-namespace is always allowed.
	if crNamespace != svcKey.Namespace {
		rgm := b.controllerStore.ReferenceGrantManager
		granted := rgm != nil && rgm.IsAccessGranted(
			tree.GrantFrom{Group: "", Kind: "Service", Namespace: svcKey.Namespace},
			tree.GrantTo{Group: v3.GroupName, Kind: "Backend", Namespace: crNamespace, Name: crName},
		)
		if !granted {
			b.logger.LogAttrs(
				context.Background(), slog.LevelError,
				"Service backend-cr annotation references a cross-namespace Backend CR not permitted by any ReferenceGrant",
				logging.LogAttrCategory(logging.LogCategoryHaproxyCfgMgr),
				slog.String("service", svcKey.String()),
				slog.String("backendCR", crNamespace+"/"+crName),
			)
			return nil
		}
	}

	beCR, ok := b.controllerStore.ClusterStore.BackendCRs[k8stypes.NamespacedName{Namespace: crNamespace, Name: crName}]
	if !ok || beCR == nil {
		b.logger.LogAttrs(
			context.Background(), slog.LevelError,
			"Service backend-cr annotation references a Backend CR that does not exist",
			logging.LogAttrCategory(logging.LogCategoryHaproxyCfgMgr),
			slog.String("service", svcKey.String()),
			slog.String("backendCR", crNamespace+"/"+crName),
		)
		return nil
	}

	spec, ok := b.mergeableBackendCRSpec(beCR, k8stypes.NamespacedName{Namespace: crNamespace, Name: crName})
	if !ok {
		return nil
	}
	// Override (no AppendSlice) so the Service CR replaces, not appends to, the route result.
	return mergo.Merge(newBackend, spec, mergo.WithOverride)
}

// mergeableBackendCRSpec returns the part of a Backend CR that may be merged
// into a generated backend, as a copy so the store object is never mutated.
// A CR from a trusted namespace is returned in full. Any other CR is reduced
// to tuning fields, because the full model can read files and rewrite shared
// state. It returns false when the CR must be ignored.
func (b *HaproxyConfMgrImpl) mergeableBackendCRSpec(cr *v3.Backend, nsName k8stypes.NamespacedName) (*models.Backend, bool) {
	if b.controllerStore.IsBackendCRNamespaceTrusted(nsName.Namespace) {
		spec := &cr.DeepCopy().Spec.Backend
		spec.Name = ""
		return spec, true
	}
	spec, dropped, err := restrictBackendCR(&cr.Spec.Backend)
	if err != nil {
		b.logger.LogAttrs(
			context.Background(), slog.LevelError,
			"Backend CR ignored: unsafe value from a namespace not listed in HugConf trustedBackendCRNamespaces",
			logging.LogAttrCategory(logging.LogCategoryHaproxyCfgMgr),
			logging.LogAttrKey(nsName),
			logging.LogAttrError(err),
		)
		return nil, false
	}
	if len(dropped) > 0 {
		b.logger.LogAttrs(
			context.Background(), slog.LevelWarn,
			"Backend CR fields dropped: namespace not listed in HugConf trustedBackendCRNamespaces",
			logging.LogAttrCategory(logging.LogCategoryHaproxyCfgMgr),
			logging.LogAttrKey(nsName),
			slog.Any("fields", dropped),
		)
	}
	return spec, true
}

// resolveBackendCR resolves the Backend CR referenced by nsName. The reference
// is resolved strictly by origin: a Gateway API HTTPRoute (isIngressBackend
// false) may only reference HUG's own Backend CR (group gate.v3.haproxy.org),
// and an Ingress (isIngressBackend true) may only reference the foreign
// kubernetes-ingress Backend CR. Without this separation, resolving by name
// alone would let an Ingress borrow a HUG Backend CR (or vice versa) since both
// stores are keyed by namespaced name.
//
// The foreign Backend CR is watched and stored generically as an
// *unstructured.Unstructured so HUG carries no build-time dependency on the
// kubernetes-ingress project. The two CRDs are structurally identical and differ
// only by API group, so the unstructured payload is converted into a *v3.Backend
// on the fly. A conversion failure is logged and treated as "not found" so a
// single malformed CR cannot break the whole backend build.
func (b *HaproxyConfMgrImpl) resolveBackendCR(nsName k8stypes.NamespacedName, isIngressBackend bool) (*v3.Backend, bool) {
	if !isIngressBackend {
		beCR, ok := b.controllerStore.ClusterStore.BackendCRs[nsName]
		return beCR, ok
	}

	u, ok := b.controllerStore.ClusterStore.IngressBackendCRs[nsName]
	if !ok {
		return nil, false
	}

	// Round-trip through JSON rather than runtime.DefaultUnstructuredConverter:
	// v3.BackendSpec inlines client-native's models.Backend, whose fields rely on
	// custom JSON (un)marshalling. JSON decoding takes the exact same path the API
	// server uses to decode HUG's own Backend CR, so the two stay consistent; the
	// reflection-based converter would silently skip those custom hooks.
	data, err := json.Marshal(u.Object)
	if err != nil {
		b.logger.LogAttrs(
			context.Background(), slog.LevelError,
			"Failed to marshal foreign Ingress Backend CR",
			logging.LogAttrKey(nsName),
			logging.LogAttrError(err),
		)
		return nil, false
	}

	beCR := &v3.Backend{}
	if err := json.Unmarshal(data, beCR); err != nil {
		b.logger.LogAttrs(
			context.Background(), slog.LevelError,
			"Failed to convert foreign Ingress Backend CR",
			logging.LogAttrKey(nsName),
			logging.LogAttrError(err),
		)
		return nil, false
	}
	return beCR, true
}

// getRedirectFilterHash produces a hash identifying a redirect-only backend.
// JSON marshalling of Gateway API types should never fail in practice; if it
// does all failed redirect rules would share the same "unknown" backend name,
// which would cause them to overwrite each other. This is acceptable given the
// extreme unlikelihood of the error.
func getRedirectFilterHash(filters []gatewayv1.HTTPRouteFilter) string {
	jsonData, err := json.Marshal(filters)
	if err != nil {
		return "unknown"
	}
	hash := md5.Sum(jsonData)
	return hex.EncodeToString(hash[:])
}

// getNoBackendRefsFilterHash identifies a backendless rule by its filters and
// match prefix: both shape the generated rules (e.g. ReplacePrefixMatch rewrites),
// so they must be part of the name to avoid cross-rule collisions.
func getNoBackendRefsFilterHash(filters []gatewayv1.HTTPRouteFilter, matchPrefix string) string {
	jsonData, err := json.Marshal(struct {
		Filters     []gatewayv1.HTTPRouteFilter `json:"filters"`
		MatchPrefix string                      `json:"matchPrefix"`
	}{Filters: filters, MatchPrefix: matchPrefix})
	if err != nil {
		return "unknown"
	}
	hash := md5.Sum(jsonData)
	return hex.EncodeToString(hash[:])
}

// hasRedirectFilter reports whether any filter in the slice is a RequestRedirect.
func hasRedirectFilter(filters []gatewayv1.HTTPRouteFilter) bool {
	for _, f := range filters {
		if f.Type == gatewayv1.HTTPRouteFilterRequestRedirect {
			return true
		}
	}
	return false
}

// getFilterHash produces a hash that uniquely identifies the backend
// configuration derived from rule-level and backendRef-level filters.
// Rule-level RequestHeaderModifier filters are combined with backendRef filters;
// RequestRedirect and RequestMirror are excluded because they are handled separately.
func getFilterHash(ruleFilters, backendRefFilters []gatewayv1.HTTPRouteFilter) string {
	var combined []gatewayv1.HTTPRouteFilter
	for _, f := range ruleFilters {
		switch f.Type {
		case gatewayv1.HTTPRouteFilterRequestHeaderModifier,
			gatewayv1.HTTPRouteFilterResponseHeaderModifier,
			gatewayv1.HTTPRouteFilterURLRewrite,
			gatewayv1.HTTPRouteFilterCORS:
			combined = append(combined, f)
		}
	}
	combined = append(combined, backendRefFilters...)

	if len(combined) == 0 {
		return "_"
	}
	// JSON marshalling of Gateway API types should never fail in practice; if it
	// does the hash falls back to "_" (same as no-filter), which may cause two
	// different filter configurations to share a backend name.
	jsonData, err := json.Marshal(combined)
	if err != nil {
		return "_"
	}
	hash := md5.Sum(jsonData)
	return hex.EncodeToString(hash[:])
}

// extractFirstPathPrefix returns the Value of the first PathPrefix match found,
// or an empty string if none exists.  This is used by URLRewrite and
// RequestRedirect filters that operate on the matched prefix.
func extractFirstPathPrefix(matches []gatewayv1.HTTPRouteMatch) string {
	for _, m := range matches {
		if m.Path == nil || m.Path.Type == nil || m.Path.Value == nil {
			continue
		}
		if *m.Path.Type == gatewayv1.PathMatchPathPrefix {
			return *m.Path.Value
		}
	}
	return ""
}

func DeepCopyBackend(original *models.Backend) (*models.Backend, error) {
	if original == nil {
		return nil, nil
	}
	var copied models.Backend
	data, err := json.Marshal(original) // Serialize to JSON
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(data, &copied) // Deserialize to a new struct
	return &copied, nil
}

//revive:disable:function-length
func (b *HaproxyConfMgrImpl) processBackendsModifiedInCycle() error {
	var errs utils.Errors
	// UPSERTED
	errsUpserted := b.processBackendsUpsertedInCycle()
	errs.AddErrors(errsUpserted)

	// UNREFERENCED
	errsUnreferenced := b.processBackendsUnreferencedInCycle()
	errs.AddErrors(errsUnreferenced)

	// DELETED
	errsDel := b.processBackendsDeletedInCycle()
	errs.AddErrors(errsDel)

	return errs.Result()
}

// backendOwnersOrigin inspects the routes that own a backend to derive their
// common namespace and its origin. A backend name is derived from
// service+port+filterHash, so a regular HTTPRoute and the synthetic Ingress
// route can share one backend (same service, port and filters). The origin is
// therefore decided over ALL owners, not an arbitrary one: isIngressBackend is
// true only when every owner route is synthetic (ing:...); isMixed is true when
// synthetic and regular routes both own the backend.
func backendOwnersOrigin(ownersForRoute map[client.ObjectKey]int64) (namespace string, isIngressBackend, isMixed bool) {
	syntheticOwners, totalOwners := 0, 0
	for owner := range ownersForRoute {
		namespace = owner.Namespace
		totalOwners++
		if utils.IsSyntheticName(owner.Name) {
			syntheticOwners++
		}
	}
	isIngressBackend = totalOwners > 0 && syntheticOwners == totalOwners
	isMixed = syntheticOwners > 0 && syntheticOwners < totalOwners
	return namespace, isIngressBackend, isMixed
}

// backendOrigin returns the backend's common namespace and whether it is an
// Ingress backend, constraining a cr-backend ExtensionRef to resolve against the
// foreign Ingress Backend CR store. A mixed set is a genuine misconfiguration
// (an Ingress and a Gateway API route referencing the same cr-backend name,
// which may denote different CRs across API groups); it resolves against HUG
// Backend CRs — the native meaning of the gate.v3.haproxy.org group — and warns.
func (b *HaproxyConfMgrImpl) backendOrigin(ownersForRoute map[client.ObjectKey]int64, backendName string) (string, bool) {
	namespace, isIngressBackend, isMixed := backendOwnersOrigin(ownersForRoute)
	if isMixed {
		b.logger.LogAttrs(
			context.Background(), slog.LevelWarn,
			"Backend shared by Ingress and Gateway API routes; cr-backend resolves against HUG Backend CRs",
			logging.LogAttrCategory(logging.LogCategoryHaproxyCfgMgr),
			slog.String("backend", backendName),
		)
	}
	return namespace, isIngressBackend
}

// warnMistypedIngressBackends logs, for every Ingress-origin backend whose
// cr-backend ExtensionRef points to a HUG Backend CR (group gate.v3.haproxy.org)
// instead of a foreign Ingress Backend CR, that the reference is not allowed. An
// Ingress may only reference an ingress.v3.haproxy.org Backend; referencing a HUG
// one is a type error.
//
// The reference is simply ignored during the build (it does not resolve in the
// Ingress store, so mergeWithBackendCRs skips it), while the backend itself is
// still created with defaults. This matches the behaviour of a Gateway API route
// carrying a wrong-type cr-backend, where only the CR merge is skipped and the
// backend is still built. Only the misconfiguration is surfaced here; the backend
// is not set aside.
func (b *HaproxyConfMgrImpl) warnMistypedIngressBackends() {
	for backendName, mapImpactedBEs := range b.backendsImpactedInCycle.Upserted {
		owners, ok := b.backendOwners.owners[backendName]
		if !ok {
			continue
		}
		// Only HTTPRoute-owned backends can originate from an Ingress.
		ownersForRoute, ok := owners[BackendOwnerTypeHTTPRoute]
		if !ok {
			continue
		}
		namespace, isIngressBackend, _ := backendOwnersOrigin(ownersForRoute)
		if !isIngressBackend {
			continue
		}

		var first BackendImpactedInCycle
		for _, impactedBE := range mapImpactedBEs {
			first = impactedBE
			break
		}
		crName, mismatch := b.ingressCRBackendReferencesHugCR(first.BackendRef, namespace)
		if !mismatch {
			continue
		}
		b.logger.LogAttrs(
			context.Background(), slog.LevelError,
			"Ingress cr-backend references a HUG Backend CR, which is not allowed; ignoring the reference",
			logging.LogAttrCategory(logging.LogCategoryHaproxyCfgMgr),
			slog.String("backend", backendName),
			slog.String("crBackend", namespace+"/"+crName),
		)
	}
}

// ingressCRBackendReferencesHugCR reports whether a backendRef's cr-backend
// ExtensionRef resolves to a HUG Backend CR but not to a foreign Ingress Backend
// CR — i.e. an Ingress referencing the wrong CR type. It returns the offending
// CR name when so.
func (b *HaproxyConfMgrImpl) ingressCRBackendReferencesHugCR(backendRef gatewayv1.HTTPBackendRef, namespace string) (string, bool) {
	for _, filter := range backendRef.Filters {
		if filter.Type != gatewayv1.HTTPRouteFilterExtensionRef {
			continue
		}
		if !utilsk8s.IsFilterExtensionRefKindSupported(filter.ExtensionRef, b.params.extractGVK) {
			continue
		}
		nsName := k8stypes.NamespacedName{Namespace: namespace, Name: string(filter.ExtensionRef.Name)}
		if _, inIngress := b.controllerStore.ClusterStore.IngressBackendCRs[nsName]; inIngress {
			continue
		}
		if _, inHug := b.controllerStore.ClusterStore.BackendCRs[nsName]; inHug {
			return nsName.Name, true
		}
	}
	return "", false
}

func (b *HaproxyConfMgrImpl) processBackendsUpsertedInCycle() utils.Errors {
	var errs utils.Errors

	// Surface Ingress backends whose cr-backend references a HUG Backend CR
	// (wrong type). The reference is ignored while building, but the backend is
	// still created, matching the Gateway API route behaviour.
	b.warnMistypedIngressBackends()

	for backendName, mapImpactedBEs := range b.backendsImpactedInCycle.Upserted {
		routesInfo := make(map[string]metadata.RouteMetadaInfo)
		owners, ok := b.backendOwners.owners[backendName]
		if !ok {
			err := fmt.Errorf("could not find owner for backend %s", backendName)
			errs.Add(err)
			continue
		}
		isHTTPBackend := true
		ownerType := BackendOwnerTypeHTTPRoute
		ownersForRoute, ok := owners[BackendOwnerTypeHTTPRoute]
		if !ok {
			ownersForRoute, ok = owners[BackendOwnerTypeTLSRoute]
			if ok {
				isHTTPBackend = false
				ownerType = BackendOwnerTypeTLSRoute
			}
		}
		if !ok {
			ownersForRoute, ok = owners[BackendOwnerTypeTCPRoute]
			if ok {
				isHTTPBackend = false
				ownerType = BackendOwnerTypeTCPRoute
			}
		}
		if !ok {
			err := fmt.Errorf("could not find owners for type %s/%s/%s", BackendOwnerTypeHTTPRoute, BackendOwnerTypeTLSRoute, BackendOwnerTypeTCPRoute)
			errs.Add(err)
			continue
		}
		for routeKey, generation := range ownersForRoute {
			routesInfo[routeKey.String()] = metadata.RouteMetadaInfo{
				OwnerType:  string(ownerType),
				Generation: generation,
			}
		}
		beMd := b.metadataManager.BackendMetaData(routesInfo)

		// All entries for a given backend name share the same filters, because the
		// name is derived from their filter hash (see getFilterHash). So backendRef
		// and ruleFilters are safe to take from any one entry.
		//
		// The match prefix is NOT part of that hash, so co-owners may in principle
		// differ on it. This only bites URLRewrite/RequestRedirect ReplacePrefixMatch:
		// two rules with an identical rewrite filter but different matched prefixes on
		// the same service collide onto one backend and get an arbitrary prefix. That
		// is a pre-existing limitation, independent of the Ingress feature.
		var first BackendImpactedInCycle
		for _, impactedBE := range mapImpactedBEs {
			first = impactedBE
			break
		}
		backendRef := first.BackendRef
		ruleFilters := first.RuleFilters
		matchPrefix := first.MatchPrefix
		isRedirect := first.IsRedirect
		isNoBackendRefs := first.IsNoBackendRefs

		if isRedirect || isNoBackendRefs {
			if err := b.upsertResponseOnlyBackend(backendName, beMd, ruleFilters, matchPrefix, isRedirect); err != nil {
				errs.Add(err)
			}
			continue
		}

		var persistenceCandidates []ResourceCandidate
		for _, impactedBE := range mapImpactedBEs {
			persistenceCandidates = append(persistenceCandidates, impactedBE.ResourceCandidate)
		}
		var sessionPersistence *gatewayv1.SessionPersistence
		var httpTimeouts *gatewayv1.HTTPRouteTimeouts
		if len(persistenceCandidates) > 0 {
			slices.SortFunc(persistenceCandidates, persistenceCandidateSort)
			for _, persistenceCandidate := range persistenceCandidates {
				if sessionPersistence == nil && persistenceCandidate.SessionPersistence != nil {
					sessionPersistence = persistenceCandidate.SessionPersistence
				}
				if httpTimeouts == nil && persistenceCandidate.HTTPTimeouts != nil {
					httpTimeouts = persistenceCandidate.HTTPTimeouts
				}
				if httpTimeouts != nil && sessionPersistence != nil {
					break
				}
			}
		}
		namespace, isIngressBackend := b.backendOrigin(ownersForRoute, backendName)

		be, err := b.newBackend(backendName, beMd, backendRef, ruleFilters, matchPrefix,
			sessionPersistence, httpTimeouts, namespace, isHTTPBackend, isIngressBackend)
		if err != nil {
			errs.Add(err)
			continue
		}

		if err := b.configuration.upsertBackend(b.logger, be); err != nil {
			errs.Add(err)
			continue
		}
		if b.firstSync.flag {
			b.firstSync.backends[be.Name] = struct{}{}
		}
	}
	return errs
}

func (b *HaproxyConfMgrImpl) processBackendsUnreferencedInCycle() utils.Errors {
	var errs utils.Errors

	for backendName := range b.backendsImpactedInCycle.Unreferenced {
		// Recompute Metadata and update BE
		routesInfo := make(map[string]metadata.RouteMetadaInfo)
		owners, ok := b.backendOwners.owners[backendName]
		if !ok {
			// This is not an error, this can happen, especially if unreferenced
			// If there are still some routes that reference this backend, it would lead to
			// metadata updates only just below
			// if no route references it anymore, it would lead to backend deletion done previously in cleanupUnreferencedBackendsForHTTPRoutes
			//
			continue
		}
		ownerType := BackendOwnerTypeHTTPRoute
		ownersForRoute, ok := owners[BackendOwnerTypeHTTPRoute]
		if !ok {
			ownersForRoute, ok = owners[BackendOwnerTypeTLSRoute]
			ownerType = BackendOwnerTypeTLSRoute
		}
		if !ok {
			ownersForRoute, ok = owners[BackendOwnerTypeTCPRoute]
			ownerType = BackendOwnerTypeTCPRoute
		}
		if !ok {
			// No more owners, delete it
			if err := b.configuration.deleteBackend(b.logger, backendName); err != nil {
				errs.Add(err)
				continue
			}
			if b.firstSync.flag {
				delete(b.firstSync.backends, backendName)
			}
			continue
		}

		for routeKey, generation := range ownersForRoute {
			routesInfo[routeKey.String()] = metadata.RouteMetadaInfo{
				OwnerType:  string(ownerType),
				Generation: generation,
			}
		}
		beMd := b.metadataManager.BackendMetaData(routesInfo)
		if err := b.configuration.upsertBackendMetadata(b.logger, backendName, beMd); err != nil {
			errs.Add(err)
			continue
		}
		if b.firstSync.flag {
			b.firstSync.backends[backendName] = struct{}{}
		}
	}
	return errs
}

func (b *HaproxyConfMgrImpl) processBackendsDeletedInCycle() utils.Errors {
	var errs utils.Errors

	for backendName := range b.backendsImpactedInCycle.Deleted {
		if _, alsoUpserted := b.backendsImpactedInCycle.Upserted[backendName]; alsoUpserted {
			// Another route upserted this backend in the same cycle: keep it.
			continue
		}
		if err := b.configuration.deleteBackend(b.logger, backendName); err != nil {
			errs.Add(err)
			continue
		}
		if b.firstSync.flag {
			delete(b.firstSync.backends, backendName)
		}
	}
	return errs
}

type ResourceCandidate struct {
	CreationTimestamp  time.Time
	SessionPersistence *gatewayv1.SessionPersistence
	HTTPTimeouts       *gatewayv1.HTTPRouteTimeouts
	Namespace          string
	RouteName          string
	RuleIndex          int
	BackendIndex       int
}

func persistenceCandidateSort(a, b ResourceCandidate) int {
	if !a.CreationTimestamp.Equal(b.CreationTimestamp) {
		if a.CreationTimestamp.Before(b.CreationTimestamp) {
			return -1
		}
		return 1
	}

	if a.Namespace != b.Namespace {
		if a.Namespace < b.Namespace {
			return -1
		}
		return 1
	}

	if a.RouteName != b.RouteName {
		if a.RouteName < b.RouteName {
			return -1
		}
		return 1
	}

	if d := a.RuleIndex - b.RuleIndex; d != 0 {
		return d
	}

	return a.BackendIndex - b.BackendIndex
}
