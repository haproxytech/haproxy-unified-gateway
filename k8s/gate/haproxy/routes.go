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
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"
	k8stypes "k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func (b *RouteMgrImpl) processRoutes() error {
	b.fillMaps()
	// The applier owns delivery: write the changed entries and push them. Gate
	// only describes what changed and moves on.
	b.topManager.configuration.diffs.Maps = b.buildMapDiffs()
	b.ResetMapFiles()
	return nil
}

// buildMapDiffs converts the map files this cycle changed into entry diffs. The
// payload is proportional to what changed: unchanged keys never travel.
func (b *RouteMgrImpl) buildMapDiffs() map[diffs.MapKey]diffs.MapFileDiff {
	mapDiffs := make(map[diffs.MapKey]diffs.MapFileDiff)
	// The bucket is the frontend name in the flat layout and
	// "<base>/<frontend>" in the nested one; its base is the frontend either way.
	for bucket, mapFiles := range b.topManager.params.mapsStorage.GetMaps() {
		frontendName := filepath.Base(bucket)
		for _, mapFile := range mapFiles {
			if !mapFileNeedsDelivery(mapFile, b.topManager.params.StoreMapsOnDisk, b.topManager.logger) {
				continue
			}
			key := diffs.MapKey{Frontend: frontendName, File: mapFile.Path.FileName}
			mapDiffs[key] = buildMapFileDiff(mapFile, b.topManager.logger)
		}
	}
	if !b.topManager.params.StoreMapsOnDisk {
		return mapDiffs
	}
	// A frontend this set creates or updates must find every map file the
	// configuration loads for it, including the empty placeholders no route
	// touched. An earlier set may have removed the directory of a frontend whose
	// name this one reuses, and the commit would then refuse a missing pattern
	// file. The getters create the states the storage no longer holds.
	declared := make(map[string]struct{},
		len(b.topManager.configuration.diffs.Created.Frontends)+len(b.topManager.configuration.diffs.Updated.Frontends))
	for frontendName := range b.topManager.configuration.diffs.Created.Frontends {
		declared[frontendName] = struct{}{}
	}
	for frontendName := range b.topManager.configuration.diffs.Updated.Frontends {
		declared[frontendName] = struct{}{}
	}
	for frontendName := range declared {
		b.addFrontendMapDiffs(mapDiffs, frontendName)
	}
	return mapDiffs
}

func (b *RouteMgrImpl) addFrontendMapDiffs(mapDiffs map[diffs.MapKey]diffs.MapFileDiff, frontendName string) {
	mapsStorage := b.topManager.params.mapsStorage
	for _, mapFile := range []*maps.MapFileState{
		mapsStorage.GetPathExactMapFile(frontendName),
		mapsStorage.GetPathPrefixMapFile(frontendName),
		mapsStorage.GetPathRegexMapFile(frontendName),
		mapsStorage.GetSniMapFile(frontendName),
		mapsStorage.GetTCPRouteMapFile(frontendName),
		mapsStorage.GetListenerExactMatchMapFile(frontendName),
		mapsStorage.GetListenerWildcardMatchMapFile(frontendName),
		mapsStorage.GetListenerRouteExactMatchMapFile(frontendName),
		mapsStorage.GetListenerRouteWildcardMatchMapFile(frontendName),
	} {
		if mapFile == nil {
			continue
		}
		key := diffs.MapKey{Frontend: frontendName, File: mapFile.Path.FileName}
		if _, alreadyDelivered := mapDiffs[key]; alreadyDelivered {
			continue
		}
		mapDiffs[key] = diffs.MapFileDiff{}
	}
}

// buildMapFileDiff renders the changed entries of one map file. An entry with
// no pending intent is absent; an unsafe key or value is skipped, exactly as the
// file writer skips it.
func buildMapFileDiff(mapFile *maps.MapFileState, logger *slog.Logger) diffs.MapFileDiff {
	entries := make([]diffs.MapEntryDiff, 0, len(mapFile.Entries))
	for entryKey, entryValue := range mapFile.Entries {
		if entryValue == nil || len(entryValue.DiffValue) == 0 {
			continue
		}
		key := entryKey.Hostname + entryKey.Path
		value := mapFile.BuildValue(entryValue.DesiredValue)
		if maps.IsUnsafeEntry(key, value) {
			logger.LogAttrs(context.Background(), slog.LevelError,
				"Map file entry skipped: separator in key or value",
				slog.String("key", key), slog.String("value", value))
			continue
		}
		operation := diffs.MapCreate
		switch {
		case value == "":
			operation = diffs.MapDelete
		case len(entryValue.CurrentValue) > 0:
			operation = diffs.MapUpdate
		}
		entries = append(entries, diffs.MapEntryDiff{Key: key, Op: operation, Value: value})
	}
	slices.SortFunc(entries, func(a, b diffs.MapEntryDiff) int {
		return strings.Compare(a.Key, b.Key)
	})
	return diffs.MapFileDiff{Entries: entries}
}

// mapFileNeedsDelivery reports whether the applier must see this file: it changed,
// or it does not exist yet. The configuration references every map at load time,
// including the empty ones, so a missing placeholder must be written too.
func mapFileNeedsDelivery(mapFile *maps.MapFileState, storeOnDisk bool, logger *slog.Logger) bool {
	if hasPendingMapDiff(mapFile) {
		return true
	}
	if !storeOnDisk {
		return false
	}
	_, err := os.Stat(mapFile.Path.FullPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		logger.LogAttrs(context.Background(), slog.LevelWarn,
			"cannot stat a map file, delivering it",
			logging.LogAttrMapFilePath(mapFile.Path.FileName),
			logging.LogAttrError(err))
		return true
	}
	return errors.Is(err, fs.ErrNotExist)
}

func hasPendingMapDiff(mapFile *maps.MapFileState) bool {
	for _, entry := range mapFile.Entries {
		if entry != nil && len(entry.DiffValue) > 0 {
			return true
		}
	}
	return false
}

func (b *RouteMgrImpl) ResetMapFiles() {
	mapsStorage := b.topManager.params.mapsStorage
	for _, mapDir := range mapsStorage.GetMaps() {
		if mapDir == nil {
			continue
		}
		for _, mapFile := range mapDir {
			mapFile.Reset()
		}
	}
}

type RouteMgrImpl struct {
	topManager *HaproxyConfMgrImpl
}

func (b *RouteMgrImpl) onUpsertedHTTPRoute(origin maps.ResourceOrigin, routeValueName string, route *tree.HTTPRoute,
	mapExact, mapPrefix, mapRegex *maps.MapFileState,
) error {
	if route.Valid {
		return b.onValidHTTPRouteUpserted(origin, routeValueName, route, mapExact, mapPrefix, mapRegex)
	}
	return b.onInvalidHTTPRouteUpserted(origin, route, mapExact, mapPrefix, mapRegex)
}

func (b *RouteMgrImpl) onUpsertedTLSRoute(routeOrigin maps.ResourceOrigin, routeValueName string, route *tree.TLSRoute,
	mapSNI *maps.MapFileState,
) error {
	if route.Valid {
		return b.onValidTLSRouteUpserted(routeOrigin, routeValueName, route, mapSNI)
	}
	return b.onInvalidTLSRouteUpserted(routeOrigin, route, mapSNI)
}

func (b *RouteMgrImpl) onValidTLSRouteUpserted(routeOrigin maps.ResourceOrigin, routeValueName string,
	tlsRoute *tree.TLSRoute, mapSNI *maps.MapFileState,
) error {
	desiredBackends := map[maps.EntryKey]map[string]*maps.WeightedValue{}
	entryKey := maps.EntryKey{Hostname: routeValueName}
	backends := map[string]*maps.WeightedValue{}

	for _, tlsRouteRule := range tlsRoute.Rules {
		if !tlsRouteRule.Valid {
			continue
		}
		for _, backend := range tlsRouteRule.K8sResource.BackendRefs {
			checkResult, ok := tlsRouteRule.CheckBackendRef.Get(backend.BackendObjectReference)
			if !ok || !checkResult.Valid {
				b.topManager.logger.LogAttrs(
					context.Background(), slog.LevelDebug, "Processing TLSRoute [map update] - backend not valid",
					logging.LogAttrBackendName(string(backend.Name)),
				)
				continue
			}

			svckey := k8stypes.NamespacedName{
				Name: string(backend.Name),
			}
			if backend.Namespace == nil {
				svckey.Namespace = tlsRoute.K8sResource.Namespace
			} else {
				svckey.Namespace = string(*backend.Namespace)
			}
			svcPort := int32(0)
			if backend.Port != nil {
				svcPort = int32(*backend.Port)
			}

			backendName, err := b.topManager.getBackendName(svckey, int32(svcPort), "")
			if err != nil {
				b.topManager.logger.LogAttrs(
					context.Background(), slog.LevelError, "Processing TLSRoute [map update]",
					logging.LogAttrError(err),
				)
				continue
			}
			backends[backendName] = &maps.WeightedValue{ValueName: backendName, Weight: backend.Weight}
		}
	}

	if len(backends) > 0 {
		desiredBackends[entryKey] = backends
	}

	mapSNI.ApplyRoute(routeOrigin, desiredBackends)
	return nil
}

func (RouteMgrImpl) onInvalidTLSRouteUpserted(routeOrigin maps.ResourceOrigin, _ *tree.TLSRoute, mapSNI *maps.MapFileState) error {
	mapSNI.RemoveEntriesFrom(routeOrigin)
	return nil
}

func (b *RouteMgrImpl) onDeletedTLSRoute(routeOrigin maps.ResourceOrigin, route *tree.TLSRoute,
	mapSNI *maps.MapFileState,
) error {
	return b.onInvalidTLSRouteUpserted(routeOrigin, route, mapSNI)
}

func (b *RouteMgrImpl) onDeletedHTTPRoute(origin maps.ResourceOrigin, route *tree.HTTPRoute,
	mapExact, mapPrefix, mapRegex *maps.MapFileState,
) error {
	return b.onInvalidHTTPRouteUpserted(origin, route, mapExact, mapPrefix, mapRegex)
}

func (b *RouteMgrImpl) onValidHTTPRouteUpserted(origin maps.ResourceOrigin, routeValueName string, route *tree.HTTPRoute,
	mapExact, mapPrefix, mapRegex *maps.MapFileState,
) error {
	desired := newDesiredBackendsMaps()

	for ruleIdx, rule := range route.Rules {
		// Redirect responses take precedence over backendless error responses.
		if hasRedirectFilter(rule.K8sResource.Filters) {
			// Invalid filters or unprogrammable matches drop the rule with a status condition.
			if !rule.CheckFilters.Valid || !rule.CheckMatches.Valid {
				continue
			}
			redirectBeName := b.topManager.getRedirectBackendName(rule.K8sResource.Filters)
			desired.addHTTPRouteTarget(routeValueName, rule.K8sResource.Matches, ruleIdx, redirectBeName)
			continue
		}

		// Unprogrammable filters or matches drop the rule. Invalid backendRefs
		// do not under compatibility: their traffic share is answered by the
		// response-only backend instead of falling through to another rule.
		if !rule.CheckFilters.Valid || !rule.CheckMatches.Valid {
			continue
		}
		if !rule.Valid && !b.topManager.params.GWAPICompat {
			continue
		}

		if len(rule.K8sResource.BackendRefs) == 0 {
			// Matching backendless rules must terminate instead of falling through.
			backendName := b.topManager.getNoBackendRefsBackendName(rule.K8sResource.Filters,
				extractFirstPathPrefix(rule.K8sResource.Matches))
			desired.addHTTPRouteTarget(routeValueName, rule.K8sResource.Matches, ruleIdx, backendName)
			continue
		}

		matchPrefix := extractFirstPathPrefix(rule.K8sResource.Matches)

		for _, backend := range rule.K8sResource.BackendRefs {
			checkResult, ok := rule.CheckBackendRef.Get(backend.BackendObjectReference)
			var backendName string
			if ok && checkResult.Valid {
				svckey := k8stypes.NamespacedName{
					Name: string(backend.Name),
				}
				if backend.Namespace == nil {
					svckey.Namespace = route.K8sResource.Namespace
				} else {
					svckey.Namespace = string(*backend.Namespace)
				}
				svcPort := int32(0)
				if backend.Port != nil {
					svcPort = int32(*backend.Port)
				}
				filterHash := getFilterHash(rule.K8sResource.Filters, backend.Filters)
				var err error
				backendName, err = b.topManager.getBackendName(svckey, svcPort, filterHash)
				if err != nil {
					b.topManager.logger.LogAttrs(
						context.Background(), slog.LevelError, "Processing HTTPRoute [map update]",
						logging.LogAttrError(err),
					)
					continue
				}
			} else if b.topManager.params.GWAPICompat {
				// Gateway API: traffic bound for an invalid backendRef must
				// receive a 500 instead of falling through to another rule.
				backendName = b.topManager.getNoBackendRefsBackendName(rule.K8sResource.Filters, matchPrefix)
			} else {
				b.topManager.logger.LogAttrs(
					context.Background(), slog.LevelDebug, "Processing HTTPRoute [map update] - backend not valid",
					logging.LogAttrBackendName(string(backend.Name)),
				)
				continue
			}
			for _, match := range rule.K8sResource.Matches {
				bucket, _ := desired.resolveEntry(routeValueName, match)
				conds, err := maps.NormalizeHTTPRouteMatch(match)
				if err != nil {
					continue
				}
				key := desiredValueKey(conds, ruleIdx, backendName)
				existing := bucket[key]
				if existing == nil {
					bucket[key] = &maps.WeightedValue{
						ValueName:  backendName,
						Weight:     backend.Weight,
						Conditions: conditionsOrNil(conds),
						RuleIdx:    ruleIdx,
					}
					continue
				}
				newWeight := utils.PointerDefaultValueIfNil(existing.Weight) +
					utils.PointerDefaultValueIfNil(backend.Weight)
				existing.Weight = &newWeight
			}
		}
	}

	mapExact.ApplyRoute(origin, desired.exact)
	mapPrefix.ApplyRoute(origin, desired.prefix)
	mapRegex.ApplyRoute(origin, desired.regex)
	return nil
}

// desiredValueKey identifies a candidate within a map entry bucket: several
// rules of the same route share one entry key, so the encoded conditions and
// the rule index keep their candidates apart. The backend name is kept last
// so ValueName stays clean for output.
func desiredValueKey(conds maps.MatchConditions, ruleIdx int, backendName string) string {
	return conds.Encode() + "\x00" + strconv.Itoa(ruleIdx) + "\x00" + backendName
}

// conditionsOrNil drops the empty value so unconditional candidates keep the
// legacy map-value format.
func conditionsOrNil(conds maps.MatchConditions) *maps.MatchConditions {
	if conds.IsEmpty() {
		return nil
	}
	return &conds
}

// desiredBackendsMaps groups the three (hostname, path) → backends maps that
// correspond to the HAProxy path-match map files (exact, prefix, regex).
// Wildcard-host matching is handled upstream by the listener/listener-route
// map pipeline, not by a dedicated bucket here.
type desiredBackendsMaps struct {
	exact  map[maps.EntryKey]map[string]*maps.WeightedValue
	prefix map[maps.EntryKey]map[string]*maps.WeightedValue
	regex  map[maps.EntryKey]map[string]*maps.WeightedValue
}

func (d *desiredBackendsMaps) addHTTPRouteTarget(hostname string, matches []gatewayv1.HTTPRouteMatch, ruleIdx int, backendName string) {
	for _, match := range matches {
		bucket, _ := d.resolveEntry(hostname, match)
		conds, err := maps.NormalizeHTTPRouteMatch(match)
		if err != nil {
			continue
		}
		bucket[desiredValueKey(conds, ruleIdx, backendName)] = &maps.WeightedValue{
			ValueName:  backendName,
			Conditions: conditionsOrNil(conds),
			RuleIdx:    ruleIdx,
		}
	}
}

func newDesiredBackendsMaps() desiredBackendsMaps {
	return desiredBackendsMaps{
		exact:  map[maps.EntryKey]map[string]*maps.WeightedValue{},
		prefix: map[maps.EntryKey]map[string]*maps.WeightedValue{},
		regex:  map[maps.EntryKey]map[string]*maps.WeightedValue{},
	}
}

// resolveEntry selects the correct bucket map and entry key for the given
// hostname and HTTPRouteMatch, normalising hostname and path according to
// the path-type routing rules.  The inner map is lazily initialised so the
// caller can write to the returned map directly.
func (d *desiredBackendsMaps) resolveEntry(hostname string, match gatewayv1.HTTPRouteMatch) (map[string]*maps.WeightedValue, maps.EntryKey) {
	path := "/"
	if match.Path != nil && match.Path.Value != nil {
		path = *match.Path.Value
	}
	pathType := gatewayv1.PathMatchPathPrefix
	if match.Path != nil && match.Path.Type != nil {
		pathType = *match.Path.Type
	}
	hostname = sanitizeHostname(hostname, pathType)
	selected := d.exact
	switch pathType {
	case gatewayv1.PathMatchExact:
		// Wildcard-host + exact-path is routed via the listener/listener-route
		// map pipeline upstream; the path bucket remains d.exact here.
	case gatewayv1.PathMatchPathPrefix:
		// Element-terminated keys: lookups append "/" (native and Lua), so
		// /v2 matches /v2 and /v2/... but never /v2example.
		selected = d.prefix
		path = strings.TrimRight(path, "/") + "/"
	case gatewayv1.PathMatchRegularExpression:
		selected = d.regex
		// Grouped so an alternation in the path cannot split the key and
		// match without the route identity in front of it.
		// The path is the user's regex and is kept as written: only the
		// hostname is literal text that needs its dots escaped.
		path = "(" + strings.TrimPrefix(path, "^") + ")"
		hostname = sanitizeRegexp(hostname)
	}
	key := maps.EntryKey{Hostname: hostname, Path: path}
	if selected[key] == nil {
		selected[key] = map[string]*maps.WeightedValue{}
	}
	return selected[key], key
}

func (RouteMgrImpl) onInvalidHTTPRouteUpserted(origin maps.ResourceOrigin, _ *tree.HTTPRoute,
	mapExact, mapPrefix, mapRegex *maps.MapFileState,
) error {
	mapExact.RemoveEntriesFrom(origin)
	mapPrefix.RemoveEntriesFrom(origin)
	mapRegex.RemoveEntriesFrom(origin)
	return nil
}

func sanitizeHostname(hostname string, pathType gatewayv1.PathMatchType) string {
	var result string
	switch pathType {
	case gatewayv1.PathMatchExact, gatewayv1.PathMatchPathPrefix:
		if isDomainWildcard(hostname) {
			result = removeDomainWildcard(hostname)
		} else {
			result = hostname
		}
	case gatewayv1.PathMatchRegularExpression:
		if !isDomainWildcard(hostname) {
			result = "^" + hostname
		} else {
			result = removeDomainWildcard(hostname)
		}
	}
	return result
}

func sanitizeRegexp(s string) string {
	// This regex finds either ".*" OR a "."
	re := regexp.MustCompile(`(\.\*)|(\.)`)

	result := re.ReplaceAllStringFunc(s, func(match string) string {
		// If the match is ".*", return it unchanged
		if match == ".*" {
			return match
		}
		// Otherwise, it's a single ".", so escape it
		return `\.`
	})
	return result
}
