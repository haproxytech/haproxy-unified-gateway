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
	"encoding/json"
	"log/slog"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/protocols"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func (b *HaproxyConfMgrImpl) getFrontendName(vListenerName string) string {
	return b.params.LinkID + "_" + vListenerName
}

func (b *HaproxyConfMgrImpl) processVirtualListener() error {
	var errors utils.Errors
	// VirtualListeners are mapped 1 to 1 with Frontends,
	// so we can directly create/update/delete Frontends while processing VirtualListeners
	for vlName, vListener := range b.controllerStore.GateTree.VirtualListeners {
		// An unchanged VirtualListener is processed too: one of its listeners
		// may only now be programmed, so the listener hostname maps filled when
		// the VirtualListener last changed did not include it, and nothing else
		// would refill them. The frontend upsert is a no-op when the model did
		// not change; the listener maps are applied idempotently.
		switch vListener.Status {
		case store.StatusDeleted:
			err := b.onDeletedVirtualListener(vlName, vListener)
			errors.Add(err)
		default:
			err := b.onUpsertedVirtualListener(vlName, vListener)
			errors.Add(err)
		}
	}

	return errors.Result()
}

func (b *HaproxyConfMgrImpl) onUpsertedVirtualListener(vlName string, vListener *tree.VirtualListener) error {
	b.logVirtualListenerUpdate("upserted", vlName)
	err := b.upsertFrontends(vlName, vListener)
	return err
}

func (b *HaproxyConfMgrImpl) onDeletedVirtualListener(vlName string, vListener *tree.VirtualListener) error {
	b.logVirtualListenerUpdate("deleted", vlName)
	b.clearListenerMaps(vlName, vListener)
	err := b.deleteFrontendForVirtualListener(vlName)
	return err
}

func (b *HaproxyConfMgrImpl) upsertFrontends(vListenerName string, vListener *tree.VirtualListener) error {
	newFe, err := b.newFrontend(vListenerName, vListener)
	if err != nil {
		b.controllerStore.GateTree.PrepareFrontendPolicyStatusForConfigurationBuildFailure(vListenerName, err)
		return err
	}
	if b.firstSync.flag {
		b.firstSync.frontends[newFe.Name] = struct{}{}
	}
	// if 1 of the Listeners has a Status Programmed Unknown, we consider the FE as being updated
	reprogram := false
	for _, l := range vListener.Listeners {
		progCond, exists := l.Conditions.GetCondition(generic.ConditionType(gatewayv1.ListenerConditionProgrammed))
		if !exists || progCond.Status == metav1.ConditionUnknown {
			reprogram = true
			b.logger.LogAttrs(
				context.Background(), slog.LevelDebug, "Reprogramming frontend due to unknown programmed condition on listener",
				logging.LogAttrFrontendName(newFe.Name),
				logging.LogAttrKey(l.Key().OwnerKey()),
			)
			break
		}
	}
	if err := b.configuration.upsertFrontend(b.logger, newFe, reprogram); err != nil {
		b.logger.LogAttrs(context.Background(), slog.LevelError, "Failed to upsert frontend",
			logging.LogAttrFrontendName(newFe.Name),
			logging.LogAttrError(err))
		// The configuration was composed and the transaction refused it: this is a
		// failed application, not an invalid Frontend CR, so the policy keeps its
		// selection and reports the failure on Programmed only.
		b.controllerStore.GateTree.PrepareFrontendPolicyProgrammedConditionsAfterApply([]string{vListenerName}, nil, err)
		return err
	}

	// A frontend rebuilt by this cycle can still have nothing to apply: upsertFrontend
	// records a diff only when the model differs from the applied base, or when a
	// listener of it asked to be reprogrammed. That is the ordinary case after a
	// controller restart: the configuration file still carries the model the previous
	// process applied, and each listener's Programmed condition, read back from the
	// resource status, is already true at the current generation -- so nothing asks to
	// reprogram it, and the rebuilt model equals the base.
	//
	// Such a frontend is absent from the submitted diff set, and GetDiffs derives the
	// names of the policy-configured listeners from that set alone. The policy resolution
	// republishes what the object already says for the current spec generation, so an
	// outcome the previous process recorded survives the restart; but a status that was
	// never written -- a crash between the commit and the status update -- or that was
	// written for an older generation says nothing, and Pending would then stand for
	// good.
	//
	// The absence of a diff is what proves nothing is left to apply: the running
	// configuration, which is the diff base, already is the desired model. Record that
	// outcome here. A frontend recorded as created or updated just above keeps waiting
	// for the apply result, which reports its real outcome, and the call does nothing
	// for a listener with no policy attachment.
	_, creationPending := b.configuration.diffs.Created.Frontends[newFe.Name]
	_, updatePending := b.configuration.diffs.Updated.Frontends[newFe.Name]
	if !creationPending && !updatePending {
		b.controllerStore.GateTree.PrepareFrontendPolicyProgrammedConditionsAfterApply([]string{vListenerName}, nil, nil)
	}

	// Drop what a listener this frontend used to serve wrote and it no longer serves,
	// before refilling: the frontend survives the loss (other listeners share its port),
	// so nothing else purges those entries.
	b.clearGoneListenerMaps(vListenerName, vListener)
	b.fillListenerMaps(vListenerName, vListener)

	return nil
}

// clearListenerMaps removes all entries from MAP_LISTENER_EXACT_MATCH, MAP_LISTENER_WILDCARD_MATCH,
// MAP_LISTENER_ROUTE_EXACT_MATCH, and MAP_LISTENER_ROUTE_WILDCARD_MATCH
// that were added for each listener in the VirtualListener.
func (b *HaproxyConfMgrImpl) clearListenerMaps(vlName string, vListener *tree.VirtualListener) {
	for _, l := range vListener.Listeners {
		b.clearListenerMapOrigins(vlName, l)
	}
}

// clearGoneListenerMaps removes the entries a frontend's previous listeners wrote and its
// current ones do not replace.
//
// The frontend survives the loss of a listener -- the others share its port -- so its
// per-VirtualListener purge never runs, and a ListenerSet deletion, or an entry removed
// from one, would otherwise leave that listener's hostname and route entries in the maps,
// still serving traffic for something that no longer exists.
func (b *HaproxyConfMgrImpl) clearGoneListenerMaps(vlName string, vListener *tree.VirtualListener) {
	previous, existed := b.controllerStore.GateTree.PreviousVirtualListeners[vlName]
	if !existed {
		return
	}
	for _, l := range vListener.GoneListeners(previous) {
		b.clearListenerMapOrigins(vlName, l)
	}
}

// clearListenerMapOrigins removes every entry one listener wrote: its own hostname match,
// and the routing entries of the routes it carried.
func (b *HaproxyConfMgrImpl) clearListenerMapOrigins(vlName string, l *tree.Listener) {
	frontendName := b.getFrontendName(vlName)
	listenerExactMatchMap := b.params.mapsStorage.GetListenerExactMatchMapFile(frontendName)
	listenerWildcardMatchMap := b.params.mapsStorage.GetListenerWildcardMatchMapFile(frontendName)
	listenerRouteExactMatchMap := b.params.mapsStorage.GetListenerRouteExactMatchMapFile(frontendName)
	listenerRouteWildcardMatchMap := b.params.mapsStorage.GetListenerRouteWildcardMatchMapFile(frontendName)

	listenerKeyName := l.Key().String()
	resourceOrigin := maps.ResourceOrigin{
		Namespace: l.Key().OwnerKey().Namespace,
		Name:      listenerKeyName,
	}
	listenerExactMatchMap.RemoveEntriesFrom(resourceOrigin)
	listenerWildcardMatchMap.RemoveEntriesFrom(resourceOrigin)

	for routeKey := range l.AttachedRoutes {
		for _, kind := range []string{"HTTPRoute", "TLSRoute"} {
			routeOrigin := maps.NewRouteOrigin(kind, listenerKeyName, routeKey)
			listenerRouteExactMatchMap.RemoveEntriesFrom(routeOrigin)
			listenerRouteWildcardMatchMap.RemoveEntriesFrom(routeOrigin)
		}
		// TCPRoute map entries are keyed by the port's virtual listener, not
		// the listener: selection has no hostname to tell listeners apart.
		tcpRouteOrigin := maps.NewRouteOrigin("TCPRoute", vlName, routeKey)
		b.params.mapsStorage.GetTCPRouteMapFile(frontendName).RemoveEntriesFrom(tcpRouteOrigin)
	}
}

// fillListenerMaps fills MAP_LISTENER_EXACT_MATCH and MAP_LISTENER_WILDCARD_MATCH for each listener in the VirtualListener.
// For every listener whose hostname is set and is not a wildcard, one entry is added to the exact-match map:
//
//	key:   hostname
//	value: the listener's encoded key (see listenerKey.String)
//
// For every listener whose hostname is a wildcard (e.g. "*.example.com"), one entry is added to the wildcard-match map:
//
//	key:   hostname with the leading "*" stripped (e.g. ".example.com"), for use with map_end
//	value: the listener's encoded key (see listenerKey.String)
func (b *HaproxyConfMgrImpl) fillListenerMaps(vListenerName string, vListener *tree.VirtualListener) {
	frontendName := b.getFrontendName(vListenerName)
	listenerExactMatchMap := b.params.mapsStorage.GetListenerExactMatchMapFile(frontendName)
	listenerWildcardMatchMap := b.params.mapsStorage.GetListenerWildcardMatchMapFile(frontendName)

	for _, l := range vListener.Listeners {
		if !protocols.CarriesHostname(l.Protocol()) {
			// A TCP or UDP listener claims no hostname, so there is nothing
			// for the hostname maps to select on; its frontend routes by
			// port alone.
			continue
		}
		hostname := l.Hostname()
		hostnameStr := ""
		if hostname != nil {
			hostnameStr = string(*hostname)
		}
		if hostnameStr == "" {
			hostnameStr = "*."
		}
		listenerKeyName := l.Key().String()
		resourceOrigin := maps.ResourceOrigin{
			Namespace: l.Key().OwnerKey().Namespace,
			Name:      listenerKeyName,
		}
		if isDomainWildcard(hostnameStr) {
			// Clear exact match for this listener (in case hostname type changed from exact to wildcard)
			listenerExactMatchMap.RemoveEntriesFrom(resourceOrigin)
			// Strip the leading "*" so that map_end can match against the suffix (e.g. ".example.com")
			wildcardKey := removeDomainWildcard(hostnameStr)
			// Here reverse the domain string (because map_end does not take the longest string)
			// so we want to use a key that has the most significant part at the end of the string (e.g. "com.example.")
			reverseDomainKey := reverseDomain(wildcardKey)
			listenerWildcardMatchMap.ApplyRoute(resourceOrigin,
				map[maps.EntryKey]map[string]*maps.WeightedValue{
					{Hostname: reverseDomainKey}: {
						listenerKeyName: &maps.WeightedValue{ValueName: listenerKeyName},
					},
				})
		} else {
			// Clear wildcard match for this listener (in case hostname type changed from wildcard to exact)
			listenerWildcardMatchMap.RemoveEntriesFrom(resourceOrigin)
			listenerExactMatchMap.ApplyRoute(resourceOrigin,
				map[maps.EntryKey]map[string]*maps.WeightedValue{
					{Hostname: hostnameStr}: {
						listenerKeyName: &maps.WeightedValue{ValueName: listenerKeyName},
					},
				})
		}
	}
}

func (b *HaproxyConfMgrImpl) newFrontend(vListenerName string, vListener *tree.VirtualListener) (*models.Frontend, error) { //revive:disable:function-length
	// Create a frontend for each listener
	frontendName := b.getFrontendName(vListenerName)

	md := b.metadataManager.FrontendMetaData(vListener)

	pathExactMap := b.params.mapsStorage.GetPathExactMapFile(frontendName)
	pathPrefixMap := b.params.mapsStorage.GetPathPrefixMapFile(frontendName)
	pathRegexMap := b.params.mapsStorage.GetPathRegexMapFile(frontendName)
	sniMap := b.params.mapsStorage.GetSniMapFile(frontendName)

	listenerExactMatchMap := b.params.mapsStorage.GetListenerExactMatchMapFile(frontendName)
	listenerWildcardMatchMap := b.params.mapsStorage.GetListenerWildcardMatchMapFile(frontendName)
	listenerRouteExactMatchMap := b.params.mapsStorage.GetListenerRouteExactMatchMapFile(frontendName)
	listenerRouteWildcardMatchMap := b.params.mapsStorage.GetListenerRouteWildcardMatchMapFile(frontendName)

	var tcpRules []*models.TCPRequestRule
	var httpRules []*models.HTTPRequestRule
	var backendSwitchingRules []*models.BackendSwitchingRule
	var aclList []*models.ACL
	switch {
	case vListener.ProtocolCategory == protocols.ProtocolCategoryTLS:
		tcpRules, backendSwitchingRules, aclList = tlsPassthroughRules(
			listenerExactMatchMap.Path.FullPath(),
			listenerWildcardMatchMap.Path.FullPath(),
			listenerRouteExactMatchMap.Path.FullPath(),
			listenerRouteWildcardMatchMap.Path.FullPath(),
			sniMap.Path.FullPath(),
		)

	case vListener.ProtocolCategory == protocols.ProcotolCategoryTCP:
		tcpRules, backendSwitchingRules, aclList = tcpFrontendRules(
			vListenerName,
			b.params.mapsStorage.GetTCPRouteMapFile(frontendName).Path.FullPath(),
		)

	default:
		httpRules, aclList = httpFrontendRules(
			listenerExactMatchMap.Path.FullPath(),
			listenerWildcardMatchMap.Path.FullPath(),
			listenerRouteExactMatchMap.Path.FullPath(),
			listenerRouteWildcardMatchMap.Path.FullPath(),
			pathExactMap.Path.FullPath(),
			pathPrefixMap.Path.FullPath(),
			pathRegexMap.Path.FullPath(),
			b.params.mapsStorage.MapPathPrefix(frontendName),
		)
		backendSwitchingRules = []*models.BackendSwitchingRule{
			{
				Name:     "%[var(txn.backend)]",
				Cond:     "if",
				CondTest: "route_is_json",
			},
			{
				Name: "%[var(txn.route)]",
			},
		}
	}

	fe := &models.Frontend{
		Name:     frontendName,
		From:     b.params.DefaultsSectionName,
		Metadata: md,
		DefaultBackend: func() string {
			// A TCP client must never be answered by the http backend_not_found
			// in cleartext; the tcp-mode fallback has no server, so the
			// connection is closed instead.
			if vListener.ProtocolCategory == protocols.ProcotolCategoryTCP {
				return TCPBackendNotFound
			}
			return "backend_not_found"
		}(),
		Mode: func() string {
			if vListener.ProtocolCategory == protocols.ProtocolCategorySecure || vListener.ProtocolCategory == protocols.ProtocolCategoryInsecure {
				return "http"
			}
			if vListener.ProtocolCategory == protocols.ProtocolCategoryTLS {
				return "tcp"
			}
			if vListener.ProtocolCategory == protocols.ProcotolCategoryTCP {
				return "tcp"
			}
			return ""
		}(),
		ACLList:                  aclList,
		TCPRequestRuleList:       tcpRules,
		HTTPRequestRuleList:      httpRules,
		BackendSwitchingRuleList: backendSwitchingRules,
	}

	// Set other frontend properties based on the listener
	port := int64(vListener.Port)
	if !b.params.DisableIPv4 {
		bind := models.Bind{
			Port: &port,
			Name: "v4",
			Address: func() string {
				if b.params.IPv4BindAddress != "" {
					return b.params.IPv4BindAddress
				}
				return "0.0.0.0"
			}(),
			BindParams: b.bindParams(frontendName, vListenerName, vListener),
		}
		if fe.Binds == nil {
			fe.Binds = make(map[string]models.Bind)
		}
		fe.Binds[bind.Name] = bind
	}
	if !b.params.DisableIPv6 {
		bind := models.Bind{
			Port: &port,
			Name: "v6",
			Address: func() string {
				if b.params.IPv6BindAddress != "" {
					return b.params.IPv6BindAddress
				}
				return "::"
			}(),
			BindParams: b.bindParams(frontendName, vListenerName, vListener),
		}
		if fe.Binds == nil {
			fe.Binds = make(map[string]models.Bind)
		}
		fe.Binds[bind.Name] = bind
	}
	if vListener.FrontendPolicyAttachment != nil {
		return mergeSelectedFrontendCR(fe, vListener.FrontendPolicyAttachment.FrontendCR)
	}
	return fe, nil
}

func (b *HaproxyConfMgrImpl) deleteFrontendForVirtualListener(virtualListenerName string) error {
	// Frontend for each listener
	feName := b.getFrontendName(virtualListenerName)
	if err := b.deleteFrontend(feName); err != nil {
		b.logger.LogAttrs(context.Background(), slog.LevelError, "Failed to delete frontend",
			logging.LogAttrFrontendName(feName),
			logging.LogAttrError(err))
		return err
	}
	if b.firstSync.flag {
		delete(b.firstSync.frontends, feName)
	}
	return nil
}

// httpFrontendRules returns the HTTP request rules and ACLs implementing host,
// listener, listener-route and path selection for HTTP(S) frontends.
//
// Selection of listener and listener-route is fully native (map/map_beg).
// Path lookup has two tiers:
//
//   - fast path: when exactly one candidate listener-route exists (single
//     entry, no comma, from either the exact- or wildcard-host source), the
//     lookup reduces to native map/map_beg/map_reg on the concatenated
//     candidate+path key. Orders of magnitude cheaper than the Lua scans.
//   - fallback: lua.find_route scores every candidate from both sources
//     (path specificity first: exact > longest prefix > regex; exact-host
//     beats wildcard-host as tiebreaker).
func httpFrontendRules(
	listenerExactMatch, listenerWildcardMatch,
	listenerRouteExactMatch, listenerRouteWildcardMatch,
	pathExactMap, pathPrefixMap, pathRegexMap, mapsPrefix string,
) ([]*models.HTTPRequestRule, []*models.ACL) {
	httpRules := []*models.HTTPRequestRule{
		{ // http-request set-var(txn.path) path
			Type:     "set-var",
			VarName:  "path",
			VarScope: "txn",
			VarExpr:  "path",
		},
		{ // http-request set-var(txn.host) req.hdr(Host),host_only
			Type:     "set-var",
			VarName:  "host",
			VarScope: "txn",
			VarExpr:  "req.hdr(Host),host_only",
		},
		{
			// http-request set-var(txn.hostreversed) req.hdr(Host),host_only,lua.reverse_host
			Type:     "set-var",
			VarName:  "hostreversed",
			VarScope: "txn",
			VarExpr:  "req.hdr(Host),host_only,lua.reverse_host",
		},
		{ // http-request set-var(txn.base) var(txn.host),concat("",txn.path)
			Type:     "set-var",
			VarName:  "base",
			VarScope: "txn",
			VarExpr:  "var(txn.host),concat(\"\",txn.path)",
		},
		// -------------------
		// Look for listener name: selected_listener_name
		{
			// listener-name exact match
			// http-request set-var(txn.selected-listener-name) var(txn.host),map(listener_exact_match)
			Type:     "set-var",
			VarName:  "selected_listener_name",
			VarScope: "txn",
			VarExpr:  "var(txn.host),map(" + listenerExactMatch + ")",
			Metadata: map[string]any{"hug": "listener exact match selection"},
		},
		{
			// http-request set-var(txn.selected-listener-name,ifnotexists) var(txn.hostreversed),map_beg(listener_wildcard_match)
			Type:     "set-var",
			VarName:  "selected_listener_name,ifnotexists",
			VarScope: "txn",
			VarExpr:  "var(txn.hostreversed),map_beg(" + listenerWildcardMatch + ")",
			Metadata: map[string]any{"hug": "listener wildcard match selection"},
		},
		// -------------------
		// Look for route name: selected_listener_route
		{
			//  listener-route-name exact match
			// http-request set-var(txn.tmp_exact)                   var(txn.selected_listener_name),concat("/",txn.host)
			// http-request set-var(txn.selected_listener_route)    var(txn.tmp_exact),map(listener_route_exact_match)
			Type:     "set-var",
			VarName:  "tmp_exact",
			VarScope: "txn",
			VarExpr:  "var(txn.selected_listener_name),concat(\"/\",txn.host)",
		},
		{
			Type:     "set-var",
			VarName:  "selected_listener_route",
			VarScope: "txn",
			VarExpr:  "var(txn.tmp_exact),map(" + listenerRouteExactMatch + ")",
			Metadata: map[string]any{"hug": "listener-route exact match selection"},
		},
		{
			//  listener-route-name wildcard match
			// http-request set-var(txn.tmp_wild)                            var(txn.selected_listener_name),concat("/",txn.hostreversed)
			// http-request set-var(txn.selected_listener_route_wildcard)   var(txn.tmp_wild),map_beg(listener_route_wildcard_match)
			Type:     "set-var",
			VarName:  "tmp_wild",
			VarScope: "txn",
			VarExpr:  "var(txn.selected_listener_name),concat(\"/\",txn.hostreversed)",
		},
		{
			Type:     "set-var",
			VarName:  "selected_listener_route_wildcard",
			VarScope: "txn",
			VarExpr:  "var(txn.tmp_wild),map_beg(" + listenerRouteWildcardMatch + ")",
			Metadata: map[string]any{"hug": "listener-route wildcard match selection"},
		},
		// -------------------
		// Fast path: pick the single candidate and resolve it with native
		// map converters. The two lr rules are mutually exclusive, so
		// txn.lr being set marks the fast path as active.
		{
			// http-request set-var(txn.lr) var(txn.selected_listener_route) if lr_exact_single !lr_wild_found
			Type:     "set-var",
			VarName:  "lr",
			VarScope: "txn",
			VarExpr:  "var(txn.selected_listener_route)",
			Cond:     "if",
			CondTest: "lr_exact_single !lr_wild_found",
			Metadata: map[string]any{"hug": "fast path: single exact-host candidate"},
		},
		{
			// http-request set-var(txn.lr) var(txn.selected_listener_route_wildcard) if lr_wild_single !lr_exact_found
			Type:     "set-var",
			VarName:  "lr",
			VarScope: "txn",
			VarExpr:  "var(txn.selected_listener_route_wildcard)",
			Cond:     "if",
			CondTest: "lr_wild_single !lr_exact_found",
			Metadata: map[string]any{"hug": "fast path: single wildcard-host candidate"},
		},
		{
			// http-request set-var(txn.blr) var(txn.lr),concat("",txn.path)
			Type:     "set-var",
			VarName:  "blr",
			VarScope: "txn",
			VarExpr:  "var(txn.lr),concat(\"\",txn.path)",
			Cond:     "if",
			CondTest: "fast_path",
			Metadata: map[string]any{"hug": "fast path: BLR computation"},
		},
		{
			Type:     "set-var",
			VarName:  "base_listener_route",
			VarScope: "txn",
			VarExpr:  "var(txn.blr)",
			Cond:     "if",
			CondTest: "fast_path",
			Metadata: map[string]any{"hug": "fast path: base listener route for logs"},
		},
		{
			// Specificity order mirrors lua find_route: exact beats any
			// prefix, which beats regex (map_beg is longest-prefix).
			Type:     "set-var",
			VarName:  "route",
			VarScope: "txn",
			VarExpr:  "var(txn.blr),map(" + pathExactMap + ")",
			Cond:     "if",
			CondTest: "fast_path",
			Metadata: map[string]any{"hug": "fast path: exact path match"},
		},
		{
			// http-request set-var(txn.route,ifnotexists) var(txn.blr),concat("/"),map_beg(<prefix>)
			// Prefix keys are element-terminated, so the lookup input gains a
			// trailing "/": /v2 must not match /v2example.
			Type:     "set-var",
			VarName:  "route,ifnotexists",
			VarScope: "txn",
			VarExpr:  "var(txn.blr),concat(\"/\"),map_beg(" + pathPrefixMap + ")",
			Cond:     "if",
			CondTest: "fast_path",
			Metadata: map[string]any{"hug": "fast path: longest prefix match"},
		},
		{
			Type:     "set-var",
			VarName:  "route,ifnotexists",
			VarScope: "txn",
			VarExpr:  "var(txn.blr),map_reg(" + pathRegexMap + ")",
			Cond:     "if",
			CondTest: "fast_path",
			Metadata: map[string]any{"hug": "fast path: regex match"},
		},
		// -------------------
		// Multi-candidate fallback: find_route loops over every candidate
		// from both sources, appends txn.path, and picks the best match.
		{
			// http-request lua.find_route <maps_prefix> if !fast_path
			Type:      "lua",
			LuaAction: "find_route",
			LuaParams: mapsPrefix,
			Cond:      "if",
			CondTest:  "!fast_path",
			Metadata:  map[string]any{"hug": "lua find_route: multi-candidate scoring + path map lookup"},
		},
		{
			// http-request lua.select_route <maps_prefix> if route_is_cond
			// Resolves conditional map values (headers, method, query params).
			// Runs after find_route so both lookup paths share the evaluator.
			Type:      "lua",
			LuaAction: "select_route",
			LuaParams: mapsPrefix,
			Cond:      "if",
			CondTest:  "route_is_cond",
			Metadata:  map[string]any{"hug": "lua select_route: conditional match evaluation"},
		},
		{
			// http-request lua.route if route_is_json
			Type:      "lua",
			LuaAction: "route",
			Cond:      "if",
			CondTest:  "route_is_json",
			Metadata: map[string]any{
				"hug": "lua routing",
			},
		},
	}
	aclList := []*models.ACL{
		{ // acl route_is_json var(txn.route),bytes(0,1) -m str {
			ACLName:   "route_is_json",
			Criterion: "var(txn.route),bytes(0,1)",
			Value:     "-m str {",
			Metadata: map[string]any{
				"hug": "for lua routing",
			},
		},
		{ // acl route_is_cond var(txn.route),bytes(0,1) -m str ~
			// Conditional values start with "~1;"; backend names and JSON
			// targets never start with "~".
			ACLName:   "route_is_cond",
			Criterion: "var(txn.route),bytes(0,1)",
			Value:     "-m str ~",
			Metadata: map[string]any{
				"hug": "conditional route value",
			},
		},
		// Fast-path detection: a candidate list without commas is a single
		// candidate (route names cannot contain commas).
		{
			// acl lr_exact_single var(txn.selected_listener_route) -m reg ^[^,]+$
			ACLName:   "lr_exact_single",
			Criterion: "var(txn.selected_listener_route)",
			Value:     "-m reg ^[^,]+$",
			Metadata:  map[string]any{"hug": "single exact-host candidate"},
		},
		{
			ACLName:   "lr_wild_single",
			Criterion: "var(txn.selected_listener_route_wildcard)",
			Value:     "-m reg ^[^,]+$",
			Metadata:  map[string]any{"hug": "single wildcard-host candidate"},
		},
		{
			ACLName:   "lr_exact_found",
			Criterion: "var(txn.selected_listener_route)",
			Value:     "-m found",
			Metadata:  map[string]any{"hug": "exact-host candidates present"},
		},
		{
			ACLName:   "lr_wild_found",
			Criterion: "var(txn.selected_listener_route_wildcard)",
			Value:     "-m found",
			Metadata:  map[string]any{"hug": "wildcard-host candidates present"},
		},
		{
			ACLName:   "fast_path",
			Criterion: "var(txn.lr)",
			Value:     "-m found",
			Metadata:  map[string]any{"hug": "native fast-path lookup active"},
		},
		// Preload path maps at config-parse time so lua.find_route can
		// reach them via core.get_patref. These ACLs are never evaluated.
		{
			ACLName:   "_preload_path_exact",
			Criterion: "str(_),map(" + pathExactMap + ")",
			Value:     "-m found",
			Metadata:  map[string]any{"hug": "preload path_exact.map for lua.find_route"},
		},
		{
			ACLName:   "_preload_path_prefix",
			Criterion: "str(_),map_beg(" + pathPrefixMap + ")",
			Value:     "-m found",
			Metadata:  map[string]any{"hug": "preload path_prefix.map for lua.find_route"},
		},
		{
			ACLName:   "_preload_path_regex",
			Criterion: "str(_),map_reg(" + pathRegexMap + ")",
			Value:     "-m found",
			Metadata:  map[string]any{"hug": "preload path_regex.map for lua.find_route"},
		},
	}
	return httpRules, aclList
}

func (b *HaproxyConfMgrImpl) deleteFrontend(feName string) error {
	return b.configuration.deleteFrontend(b.logger, feName)
}

func (b *HaproxyConfMgrImpl) logVirtualListenerUpdate(action string, virtualListenerName string) {
	b.logger.LogAttrs(
		context.Background(), slog.LevelDebug, "Processing VirtualListener ["+action+"]",
		logging.LogAttrVirtualListenerName(virtualListenerName),
	)
}

func DeepCopyFrontend(original *models.Frontend) (*models.Frontend, error) {
	if original == nil {
		return nil, nil
	}
	var copied models.Frontend
	data, err := json.Marshal(original) // Serialize to JSON
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(data, &copied) // Deserialize to a new struct
	return &copied, nil
}

func (b *HaproxyConfMgrImpl) bindParams(_, vListenerName string, vListener *tree.VirtualListener) models.BindParams {
	params := models.BindParams{
		// The PROXY protocol header comes from the load balancer in front of
		// HAProxy, which every listener bind sits behind whatever its protocol,
		// so the option applies to all of them (see opt.AcceptProxy).
		AcceptProxy: b.params.AcceptProxy,
	}

	// If no TLS
	if vListener.ProtocolCategory == protocols.ProtocolCategoryInsecure || vListener.ProtocolCategory == protocols.ProtocolCategoryTLS {
		return params
	}

	// TLS terminate
	if vListener.ProtocolCategory == protocols.ProtocolCategorySecure {
		certFileDir := b.params.certificateStorage.CertListPath(vListenerName)
		params.CrtList = certFileDir.FullPath()
		params.Ssl = true
	}
	return params
}

// tlsPassthroughRules returns the TCP request rules, backend-switching rules
// and ACLs used by the TLS-passthrough frontend. All variables referenced in
// this rule set live in the sess scope — keep it that way: the route_is_json
// ACL reads var(sess.sni_match), matching the scope in which sni_match is
// written. Mixing sess and txn leaves the ACL branch permanently dead.
// TCPBackendNotFound is the static tcp-mode, no-server backend a TCP frontend
// falls back to: no route for the port, no backend for the chosen share. A
// backend with no server closes the connection, which is the API's required
// "actively reject" for unroutable traffic.
const TCPBackendNotFound = "backend_tcp_not_found"

// tcpFrontendRules returns the connection-time rules implementing TCPRoute
// selection. The only selection input is the port, so the map key is the
// virtual listener name -- a literal stable for the frontend's whole life,
// which keeps the rules static: route changes only rewrite the map file,
// runtime-updatable with no reprogram of the frontend.
//
// The value formats are the HTTP frontend's: a bare backend name, or the
// weighted-random JSON answered by the shared lua.route action, here in a
// tcp-request content rule. Rules without an entry, or a share picked from an
// invalid backendRef under compatibility, resolve to no backend and fall to
// TCPBackendNotFound.
func tcpFrontendRules(vListenerName, tcpRouteMap string) ([]*models.TCPRequestRule, []*models.BackendSwitchingRule, []*models.ACL) {
	tcpRules := []*models.TCPRequestRule{
		{ // tcp-request inspect-delay 1000
			// None of the rules below reads the payload, but a content ruleset
			// only completes once data arrives or the delay expires: without it
			// a server-first protocol (no client hello) would never be routed.
			// 1ms lets those connections through without slowing client-first
			// ones, whose data arrives first.
			Type:    "inspect-delay",
			Timeout: new(int64(1000)),
		},
		{ // tcp-request content set-var(txn.route) str(<virtual listener>),map(tcp_route.map)
			Type:     "content",
			Action:   "set-var",
			VarName:  "route",
			VarScope: "txn",
			Expr:     "str(" + vListenerName + "),map(" + tcpRouteMap + ")",
			Metadata: map[string]any{"hug": "TCPRoute selection for the port"},
		},
		{ // tcp-request content lua.route if route_is_json
			Type:      "content",
			Action:    "lua",
			LuaAction: "route",
			Cond:      "if",
			CondTest:  "route_is_json",
			Metadata:  map[string]any{"hug": "for lua routing"},
		},
	}
	backendSwitchingRules := []*models.BackendSwitchingRule{
		{
			Name:     "%[var(txn.backend)]",
			Cond:     "if",
			CondTest: "route_is_json",
		},
		{
			Name: "%[var(txn.route)]",
		},
	}
	aclList := []*models.ACL{
		{ // acl route_is_json var(txn.route),bytes(0,1) -m str {
			ACLName:   "route_is_json",
			Criterion: "var(txn.route),bytes(0,1)",
			Value:     "-m str {",
			Metadata: map[string]any{
				"hug": "for lua routing",
			},
		},
	}
	return tcpRules, backendSwitchingRules, aclList
}

func tlsPassthroughRules(
	listenerExactMatch, listenerWildcardMatch,
	listenerRouteExactMatch, listenerRouteWildcardMatch,
	sniMapPath string,
) ([]*models.TCPRequestRule, []*models.BackendSwitchingRule, []*models.ACL) {
	tcpRules := []*models.TCPRequestRule{
		{ // tcp-request content reject if !{ req.ssl_hello_type 1 }
			Type:     "content",
			Action:   "reject",
			Cond:     "if",
			CondTest: "!{ req.ssl_hello_type 1 }",
		},
		{
			// tcp-request inspect-delay 50000
			Type:    "inspect-delay",
			Timeout: new(int64(50000)),
		},
		{
			// tcp-request content set-var(sess.sni) req.ssl_sni
			Type:     "content",
			Action:   "set-var",
			VarName:  "sni",
			VarScope: "sess",
			Expr:     "req.ssl_sni",
		},
		{
			// tcp-request content set-var(sess.snireversed) var(sess.sni),lua.reverse_host
			Type:     "content",
			Action:   "set-var",
			VarName:  "snireversed",
			VarScope: "sess",
			Expr:     "var(sess.sni),lua.reverse_host",
		},
		{
			// tcp-request content set-var(sess.selected_listener_name) var(sess.sni),map(listener_exact_match)
			Type:     "content",
			Action:   "set-var",
			VarName:  "selected_listener_name",
			VarScope: "sess",
			Expr:     "var(sess.sni),map(" + listenerExactMatch + ")",
			Metadata: map[string]any{"hug": "listener exact match selection"},
		},
		{
			// tcp-request content set-var(sess.selected_listener_name,ifnotexists) var(sess.snireversed),map_beg(listener_wildcard_match)
			Type:     "content",
			Action:   "set-var",
			VarName:  "selected_listener_name,ifnotexists",
			VarScope: "sess",
			Expr:     "var(sess.snireversed),map_beg(" + listenerWildcardMatch + ")",
			Metadata: map[string]any{"hug": "listener wildcard match selection"},
		},
		{
			// tcp-request content set-var(sess.tmp_exact) var(sess.selected_listener_name),concat("/",sess.sni)
			Type:     "content",
			Action:   "set-var",
			VarName:  "tmp_exact",
			VarScope: "sess",
			Expr:     "var(sess.selected_listener_name),concat(\"/\",sess.sni)",
		},
		{
			Type:     "content",
			Action:   "set-var",
			VarName:  "selected_listener_route",
			VarScope: "sess",
			Expr:     "var(sess.tmp_exact),map(" + listenerRouteExactMatch + ")",
			Metadata: map[string]any{"hug": "listener-route exact match selection"},
		},
		{
			// tcp-request content set-var(sess.tmp_wild) var(sess.selected_listener_name),concat("/",sess.snireversed)
			Type:     "content",
			Action:   "set-var",
			VarName:  "tmp_wild",
			VarScope: "sess",
			Expr:     "var(sess.selected_listener_name),concat(\"/\",sess.snireversed)",
		},
		{
			Type:     "content",
			Action:   "set-var",
			VarName:  "selected_listener_route,ifnotexists",
			VarScope: "sess",
			Expr:     "var(sess.tmp_wild),map_beg(" + listenerRouteWildcardMatch + ")",
			Metadata: map[string]any{"hug": "listener-route wildcard match selection"},
		},
		{
			// tcp-request content set-var(sess.sni_match) var(sess.selected_listener_route),map(sni.map)
			Type:     "content",
			Action:   "set-var",
			VarName:  "sni_match",
			VarScope: "sess",
			Expr:     "var(sess.selected_listener_route),map(" + sniMapPath + ")",
		},
		{
			// tcp-request content reject if !{ var(sess.sni_match) -m found }
			// No route matches this SNI, so the connection must be closed. Falling
			// through to backend_not_found would answer the TLS client in
			// cleartext, since that backend is an http one returning a 404 page.
			Type:     "content",
			Action:   "reject",
			Cond:     "if",
			CondTest: "!{ var(sess.sni_match) -m found }",
			Metadata: map[string]any{"hug": "no route matches the SNI"},
		},
	}
	backendSwitchingRules := []*models.BackendSwitchingRule{
		{
			Name:     "%[var(txn.backend)]",
			Cond:     "if",
			CondTest: "route_is_json",
		},
		{
			Name: "%[var(sess.sni_match),field(1,.)]",
		},
	}
	aclList := []*models.ACL{
		{ // acl route_is_json var(sess.sni_match),bytes(0,1) -m str {
			ACLName:   "route_is_json",
			Criterion: "var(sess.sni_match),bytes(0,1)",
			Value:     "-m str {",
			Metadata: map[string]any{
				"hug": "for lua routing",
			},
		},
	}
	return tcpRules, backendSwitchingRules, aclList
}
