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
package tree

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	genericconditions "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	rc "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/routes"
	haproxyfilters "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/filters"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"k8s.io/apimachinery/pkg/types"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

type HTTPRouteRule struct {
	K8sResource gatewayv1.HTTPRouteRule
	// CheckBackendRef contains the result of the BackendRef checks for each BackendRef
	CheckBackendRef utils.KeyMap[gatewayv1.BackendObjectReference, CheckResult]
	// CheckFilters holds the result of filter validation for this rule.
	// An invalid result prevents backend creation and surfaces a status condition.
	CheckFilters CheckResult
	// CheckMatches holds the result of match-condition validation (method,
	// headers, query params). An invalid result prevents the rule from being
	// programmed and surfaces a status condition.
	CheckMatches CheckResult
	// Check retry holds the result of retry validation for this rule.
	// An invalid result prevents backend creation and surfaces a status condition.
	CheckRetry CheckResult
	Valid      bool
}

// retryOnCodes lists the status codes HAProxy's retry-on accepts.
// The Gateway API schema allows any value from 400 to 599.
var retryOnCodes = []gatewayv1.HTTPRouteRetryStatusCode{401, 403, 404, 408, 421, 425, 429, 500, 501, 502, 503, 504}

// maxRetryAttempts is the largest count HAProxy keeps for one request.
const maxRetryAttempts = 65535

func (r *HTTPRouteRule) checkBackendRef(httpRoute *HTTPRoute, controllerStore ControllerStore,
	referenceGrantManager *ReferenceGrantManager,
) {
	routeValid := true
	for _, backendRef := range r.K8sResource.BackendRefs {
		// 1- Check is the Kind/Group is supported
		if !isBackendRefGroupKindSupported(backendRef.BackendObjectReference, controllerStore.ExtractGVK) {
			cond := rc.ConditionKOResolvedRefInvalidKind(utils.BackendObjectReferenceToKey(backendRef.BackendObjectReference))
			r.CheckBackendRef.Set(backendRef.BackendObjectReference, CheckResult{
				Valid:      false,
				Conditions: cond,
			})
			routeValid = false
			continue
		}

		// 2- Check if the Service does exists
		serviceKey := ServiceNsNameKey(httpRoute.K8sResource.Namespace, backendRef.BackendObjectReference)
		service, ok := controllerStore.GateTree.Services[serviceKey]
		if !ok || service.TreeStatus.Status == store.StatusDeleted {
			cond := rc.ConditionKOResolvedRefNotFound(utils.BackendObjectReferenceToKey(backendRef.BackendObjectReference))
			r.CheckBackendRef.Set(backendRef.BackendObjectReference, CheckResult{
				Valid:      false,
				Conditions: cond,
			})
			routeValid = false
			continue
		}

		// 3- Check if a ReferenceGrant is needed and if so is it valid
		backendNs := getNamespace(backendRef.BackendObjectReference.Namespace, httpRoute.K8sResource.Namespace)
		accessGranted := backendNs == httpRoute.K8sResource.Namespace ||
			referenceGrantManager.IsAccessGranted(
				GrantFrom{Group: gatewayv1.GroupName, Kind: "HTTPRoute", Namespace: httpRoute.K8sResource.Namespace},
				GrantTo{Group: "", Kind: "Service", Namespace: backendNs, Name: string(backendRef.BackendObjectReference.Name)},
			)
		if !accessGranted {
			cond := rc.ConditionKORefNotPermitted(utils.BackendObjectReferenceToKey(backendRef.BackendObjectReference))
			r.CheckBackendRef.Set(backendRef.BackendObjectReference, CheckResult{
				Valid:      false,
				Conditions: cond,
			})
			routeValid = false
			continue
		}
		// All checks done
		r.CheckBackendRef.Set(backendRef.BackendObjectReference, CheckResult{
			Valid:      true,
			Conditions: rc.ConditionOKResolvedRef(),
		})
	}
	r.Valid = routeValid
}

// checkFilters validates the HTTPRoute filters at both rule and backendRef level.
// Incompatible filter combinations are recorded in CheckFilters and cause Valid
// to be set to false so that no HAProxy backend is created for the rule.
// Unsupported Extended filters (e.g. RequestMirror) are silently ignored: the
// route rule remains valid and all supported filters still apply.
func (r *HTTPRouteRule) checkFilters() {
	// Filter values are written into the shared configuration as text.
	var prefixes []string
	for _, match := range r.K8sResource.Matches {
		isPrefix := match.Path == nil || match.Path.Type == nil || *match.Path.Type == gatewayv1.PathMatchPathPrefix
		if isPrefix && match.Path != nil && match.Path.Value != nil {
			prefixes = append(prefixes, *match.Path.Value)
		}
	}
	filterLists := [][]gatewayv1.HTTPRouteFilter{r.K8sResource.Filters}
	for _, backendRef := range r.K8sResource.BackendRefs {
		filterLists = append(filterLists, backendRef.Filters)
	}
	for _, filterList := range filterLists {
		if err := haproxyfilters.ValidateFilters(filterList, prefixes...); err != nil {
			r.CheckFilters = CheckResult{Valid: false, Conditions: rc.ConditionKOAcceptedUnsupportedValue(err.Error())}
			r.Valid = false
			return
		}
	}

	// Rule-level filter checks.
	if cond, ok := validateFilterList(r.K8sResource.Filters, "rule"); !ok {
		r.CheckFilters = CheckResult{Valid: false, Conditions: cond}
		r.Valid = false
		return
	}

	// BackendRef-level filter checks, including cross-level incompatibility.
	ruleHasURLRewrite := filterListContains(r.K8sResource.Filters, gatewayv1.HTTPRouteFilterURLRewrite)
	for _, backendRef := range r.K8sResource.BackendRefs {
		if cond, ok := validateFilterList(backendRef.Filters, "backendRef"); !ok {
			r.CheckFilters = CheckResult{Valid: false, Conditions: cond}
			r.Valid = false
			return
		}
		// Cross-level: rule URLRewrite + backendRef RequestRedirect is contradictory.
		// The reverse (rule RequestRedirect + backendRef URLRewrite) cannot occur because
		// the Gateway API CEL validation prevents backendRefs when RequestRedirect is present at rule level.
		if ruleHasURLRewrite && filterListContains(backendRef.Filters, gatewayv1.HTTPRouteFilterRequestRedirect) {
			r.CheckFilters = CheckResult{
				Valid: false,
				Conditions: rc.ConditionKOAcceptedIncompatibleFilters(
					"rule URLRewrite and backendRef RequestRedirect cannot be used together",
				),
			}
			r.Valid = false
			return
		}
	}

	r.CheckFilters = CheckResult{Valid: true}
}

// checkMatches validates the rule's match conditions (method, headers, query
// params): regex values must compile, and the encoded conditions must stay
// under the map-value size caps (HAProxy truncates values above ~16KB, which
// would silently drop candidates). An invalid rule is not programmed and gets
// a status condition explaining why.
func (r *HTTPRouteRule) checkMatches(checkRegex maps.RegexValidator) {
	perRuleSize := 0
	for _, match := range r.K8sResource.Matches {
		// The path becomes a map key, and map keys cannot hold separators.
		if match.Path != nil && match.Path.Value != nil && maps.HasSpaceOrControl(*match.Path.Value) {
			r.CheckMatches = CheckResult{
				Valid: false,
				Conditions: rc.ConditionKOAcceptedUnsupportedValue(fmt.Sprintf(
					"invalid path %q: whitespace and control characters are not allowed, percent-encode them (a space is %%20)",
					*match.Path.Value)),
			}
			r.Valid = false
			return
		}
		if match.Path != nil && match.Path.Value != nil && match.Path.Type != nil &&
			*match.Path.Type == gatewayv1.PathMatchRegularExpression {
			if err := maps.ValidateRegexPath(*match.Path.Value, checkRegex); err != nil {
				r.CheckMatches = CheckResult{
					Valid: false,
					Conditions: rc.ConditionKOAcceptedUnsupportedValue(fmt.Sprintf(
						"invalid path regex %q: %v", *match.Path.Value, err)),
				}
				r.Valid = false
				return
			}
		}
		conds, err := maps.NormalizeHTTPRouteMatch(match)
		if err != nil {
			r.CheckMatches = CheckResult{
				Valid:      false,
				Conditions: rc.ConditionKOAcceptedUnsupportedValue(err.Error()),
			}
			r.Valid = false
			return
		}
		perRuleSize += len(conds.Encode())
	}
	if perRuleSize > maps.MaxEncodedMatchSizePerRule {
		r.CheckMatches = CheckResult{
			Valid: false,
			Conditions: rc.ConditionKOAcceptedUnsupportedValue(fmt.Sprintf(
				"rule matches encode to %d bytes, above the %d-byte limit", perRuleSize, maps.MaxEncodedMatchSizePerRule)),
		}
		r.Valid = false
		return
	}
	r.CheckMatches = CheckResult{Valid: true}
}

// checkRetry validates the rule's retry settings.
// An invalid result prevents backend creation and surfaces a status condition.
// Backoff rejects the whole route; other invalid values only drop the rule.
func (r *HTTPRouteRule) checkRetry() {
	if r.K8sResource.Retry == nil {
		r.CheckRetry = CheckResult{Valid: true}
		return
	}

	// The Gateway API requires a refused route when backoff is unsupported.
	if r.K8sResource.Retry.Backoff != nil {
		r.CheckRetry = CheckResult{
			Valid:       false,
			RejectRoute: true,
			Conditions:  rc.ConditionKOAcceptedUnsupportedValue("backoff is not supported"),
		}
		r.Valid = false
		return
	}

	// The Gateway API schema forbids negative values.
	if r.K8sResource.Retry.Attempts != nil && *r.K8sResource.Retry.Attempts < 0 {
		r.CheckRetry = CheckResult{
			Valid: false,
			Conditions: rc.ConditionKOAcceptedUnsupportedValue(fmt.Sprintf(
				"retry attempts %d is negative, only nonnegative values are supported", *r.K8sResource.Retry.Attempts)),
		}
		r.Valid = false
		return
	}

	// HAProxy keeps the retry count in a 16-bit field, so a larger value wraps.
	if r.K8sResource.Retry.Attempts != nil && *r.K8sResource.Retry.Attempts > maxRetryAttempts {
		r.CheckRetry = CheckResult{
			Valid: false,
			Conditions: rc.ConditionKOAcceptedUnsupportedValue(fmt.Sprintf(
				"retry attempts %d is above the maximum %d", *r.K8sResource.Retry.Attempts, maxRetryAttempts)),
		}
		r.Valid = false
		return
	}

	// HAProxy's retry-on accepts only these codes.
	for _, code := range r.K8sResource.Retry.Codes {
		if !slices.Contains(retryOnCodes, code) {
			r.CheckRetry = CheckResult{
				Valid: false,
				Conditions: rc.ConditionKOAcceptedUnsupportedValue(fmt.Sprintf(
					"retry status code %d is not one of %s", code, joinRetryCodes(retryOnCodes))),
			}
			r.Valid = false
			return
		}
	}

	r.CheckRetry = CheckResult{Valid: true}
}

// validateFilterList checks a single filter slice for incompatible combinations.
// Returns the failing Conditions and false on error.
// Unsupported Extended filters (e.g. RequestMirror) are silently skipped.
func validateFilterList(filters []gatewayv1.HTTPRouteFilter, scope string) (genericconditions.Conditions, bool) {
	hasURLRewrite := false
	hasRedirect := false
	for _, f := range filters {
		switch f.Type {
		case gatewayv1.HTTPRouteFilterURLRewrite:
			hasURLRewrite = true
		case gatewayv1.HTTPRouteFilterRequestRedirect:
			hasRedirect = true
		}
	}
	if hasURLRewrite && hasRedirect {
		return rc.ConditionKOAcceptedIncompatibleFilters(
			scope + " URLRewrite and RequestRedirect filters cannot be used together",
		), false
	}
	return nil, true
}

// filterListContains reports whether a filter slice contains a filter of the given type.
func filterListContains(filters []gatewayv1.HTTPRouteFilter, t gatewayv1.HTTPRouteFilterType) bool {
	for _, f := range filters {
		if f.Type == t {
			return true
		}
	}
	return false
}

// joinRetryCodes renders retry codes for a status message.
func joinRetryCodes(codes []gatewayv1.HTTPRouteRetryStatusCode) string {
	codesStr := make([]string, len(codes))
	for i, code := range codes {
		codesStr[i] = strconv.Itoa(int(code))
	}
	return strings.Join(codesStr, ", ")
}

// ServiceNsNameKey returns the service Ns/Name
// If the backendRef namespace is empty or nil, fills with the Route Namesapce
func ServiceNsNameKey(routeNs string, backendRef gatewayv1.BackendObjectReference) client.ObjectKey {
	if backendRef.Namespace == nil || *backendRef.Namespace == "" {
		return types.NamespacedName{
			Namespace: routeNs,
			Name:      string(backendRef.Name),
		}
	}
	return types.NamespacedName{
		Namespace: string(*backendRef.Namespace),
		Name:      string(backendRef.Name),
	}
}
